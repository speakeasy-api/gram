package secretscanning

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/keys"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

const (
	// maxBodyBytes bounds one alert. A match is a few hundred bytes, so this
	// fits thousands of matches.
	maxBodyBytes = 4 << 20
	// revokeTimeout bounds revocation. It runs detached from the request so a
	// caller hanging up cannot stop a revocation half way.
	revokeTimeout = 30 * time.Second

	// maxLoggedFieldChars bounds each alert field copied into a log line.
	maxLoggedFieldChars = 2048
	// scheduleEmailTimeout bounds queueing the leaked-key emails for one
	// alert, all keys together. Only the request is made here; the email is
	// sent in the background.
	scheduleEmailTimeout = 5 * time.Second
)

var errInvalidAlertBody = errors.New("alert body is not a JSON array of matches")

// Revoker revokes the live keys whose hashes are given.
type Revoker interface {
	Revoke(ctx context.Context, keyHashes []string) ([]keys.RevokedLeakedAPIKey, error)
}

// EmailScheduler asks for the email that tells an organization a key was
// revoked. It only queues the email, so the alert never waits on delivery.
type EmailScheduler interface {
	ScheduleLeakedAPIKeyEmail(ctx context.Context, input keys.LeakedAPIKeyEmail) error
}

// Handler processes GitHub secret scanning alerts. The external service's
// receiveGitHubSecretScanningAlert method calls it.
type Handler struct {
	logger   *slog.Logger
	verifier *Verifier
	revoker  Revoker
	emails   EmailScheduler
}

// NewHandler returns a Handler. It serves a public route: the signature check
// is its only authentication.
func NewHandler(logger *slog.Logger, verifier *Verifier, revoker Revoker, emails EmailScheduler) *Handler {
	return &Handler{
		logger:   logger.With(attr.SlogComponent("secret-scanning")),
		verifier: verifier,
		revoker:  revoker,
		emails:   emails,
	}
}

// alertMatch is one item of an alert. Token is the secret itself: it is only
// classified and hashed, and never logged or stored.
type alertMatch struct {
	Token  string `json:"token"`
	Type   string `json:"type"`
	URL    string `json:"url"`
	Source string `json:"source"`
}

// matchContext is what is kept of a match once its token is hashed. URL is
// the location for the email to the organization (see emailLocation); it is
// never logged. Location is the part that is logged.
type matchContext struct {
	Type     string
	URL      string
	Location string
	Source   string
}

// Receive handles one alert. body is the raw request body: the signature is
// checked on these exact bytes before anything else. It returns nil once the
// alert is processed, and an oops error whose code maps to the HTTP status.
func (h *Handler) Receive(ctx context.Context, keyID, signature string, body io.Reader) error {
	raw, err := io.ReadAll(io.LimitReader(body, maxBodyBytes+1))
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid request body")
	}
	if len(raw) > maxBodyBytes {
		return oops.E(oops.CodeRequestTooLarge, nil, "request too large")
	}

	// The signature covers the raw bytes, so it is checked before the body is
	// parsed and before anything else happens.
	if err := h.verifier.Verify(ctx, keyID, signature, raw); err != nil {
		if errors.Is(err, ErrPublicKeysUnavailable) {
			h.logger.ErrorContext(ctx, "cannot verify secret scanning alert: github public keys unavailable", attr.SlogError(err))
			return oops.E(oops.CodeUnavailable, err, "signature keys unavailable")
		}
		h.logger.WarnContext(ctx, "rejected secret scanning alert with an invalid signature",
			attr.SlogSecretScanningPublicKeyID(conv.TruncateString(keyID, maxLoggedFieldChars)), attr.SlogReason(err.Error()))
		return oops.E(oops.CodeUnauthorized, err, "invalid signature")
	}

	var matches []alertMatch
	if err := json.Unmarshal(raw, &matches); err != nil {
		// The decode error is not logged or returned: it can quote the body.
		h.logger.WarnContext(ctx, "rejected signed secret scanning alert that is not a JSON array of matches")
		return oops.E(oops.CodeBadRequest, errInvalidAlertBody, "invalid alert body")
	}

	matchCount := len(matches)
	byHash := hashCandidates(matches)

	// Keys revoked before a failed batch are already committed. Log them
	// either way: a redelivery skips them, so this is the only record of where
	// they were found.
	revoked, err := h.revoke(ctx, byHash)
	// One budget for queueing every email of this alert, not tied to the
	// request, so a large batch cannot hold the response open.
	emailCtx, cancelEmails := context.WithTimeout(context.WithoutCancel(ctx), scheduleEmailTimeout)
	defer cancelEmails()
	for _, key := range revoked {
		for _, match := range byHash[key.KeyHash] {
			h.logger.WarnContext(ctx, "revoked api key found in public by secret scanning",
				attr.SlogAPIKeyID(key.ID.String()),
				attr.SlogOrganizationID(key.OrganizationID),
				attr.SlogSecretScanningType(conv.TruncateString(match.Type, maxLoggedFieldChars)),
				attr.SlogSecretScanningSource(conv.TruncateString(match.Source, maxLoggedFieldChars)),
				attr.SlogSecretScanningLocation(conv.TruncateString(match.Location, maxLoggedFieldChars)),
			)
		}
		h.scheduleEmail(emailCtx, key, byHash[key.KeyHash])
	}
	if err != nil {
		h.logger.ErrorContext(ctx, "revoke api keys from secret scanning alert", attr.SlogError(err),
			attr.SlogSecretScanningRevokedCount(len(revoked)))
		return oops.E(oops.CodeUnexpected, err, "could not process alert")
	}

	h.logger.InfoContext(ctx, "processed secret scanning alert",
		attr.SlogSecretScanningMatchCount(matchCount),
		attr.SlogSecretScanningLookupCount(len(byHash)),
		attr.SlogSecretScanningRevokedCount(len(revoked)),
	)
	return nil
}

// hashCandidates keeps the matches that can be our keys, keyed by the hash the
// key lookup uses. The key is read from the match with the registered pattern
// and boundary (auth.FindAPIKey), so a longer hex run is not one of our keys.
// A checksummed key with a wrong checksum was never minted and is dropped
// here, with no lookup. A legacy key has no checksum and goes to the lookup.
// Anything else is not one of our key shapes.
func hashCandidates(matches []alertMatch) map[string][]matchContext {
	byHash := make(map[string][]matchContext, len(matches))
	for _, match := range matches {
		token, ok := auth.FindAPIKey(match.Token)
		if !ok {
			continue
		}
		switch auth.ClassifyAPIKeyShape(token) {
		case auth.APIKeyShapeChecksummed:
			if !auth.HasValidAPIKeyChecksum(token) {
				continue
			}
		case auth.APIKeyShapeLegacy:
		case auth.APIKeyShapeUnknown:
			continue
		}
		hash, err := auth.GetAPIKeyHash(token)
		if err != nil {
			continue
		}
		byHash[hash] = append(byHash[hash], matchContext{
			Type:     match.Type,
			URL:      emailLocation(match.URL),
			Location: repositoryLocation(match.URL),
			Source:   match.Source,
		})
	}
	return byHash
}

// maxEmailLocationChars bounds the location queued for the email.
const maxEmailLocationChars = 500

// emailLocation is the match URL as the organization's email shows it: scheme,
// host and path only. User info, query and fragment are dropped, because the
// publisher controls them and they can hold other credentials. Every API key
// in the path is removed (see redactedPath). It returns "" when the URL is not
// an absolute http or https URL, or when its host holds an API key.
func emailLocation(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || apiKeyAnywhere.MatchString(parsed.Host) {
		return ""
	}
	return conv.TruncateString(parsed.Scheme+"://"+parsed.Host+redactedPath(parsed, 0), maxEmailLocationChars)
}

// repositoryLocation keeps only the scheme, host and first two path segments
// of a match URL, which on GitHub name the repository. The rest of the path,
// the query and the fragment are written by whoever published the file, so
// they can hold credentials. Every API key in the kept segments is removed.
// It returns "" when the URL does not parse or its host holds an API key.
func repositoryLocation(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || apiKeyAnywhere.MatchString(parsed.Host) {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host + redactedPath(parsed, 2)
}

// apiKeyAnywhere finds API keys of either shape with no boundary, so a key
// followed by more hex is still removed.
var apiKeyAnywhere = regexp.MustCompile(auth.APIKeyPattern)

// redactedPath returns the URL path with every API key replaced by
// [redacted]. It splits the escaped path on its literal slashes, so an
// encoded slash stays inside its segment, then decodes each kept segment, so
// a key with percent-encoded characters is found too, and escapes it again.
// keep limits the number of segments kept; 0 keeps them all.
func redactedPath(parsed *url.URL, keep int) string {
	segments := strings.Split(strings.TrimPrefix(parsed.EscapedPath(), "/"), "/")
	if keep > 0 && len(segments) > keep {
		segments = segments[:keep]
	}
	for i, escaped := range segments {
		segment, err := url.PathUnescape(escaped)
		if err != nil {
			segment = escaped
		}
		var b strings.Builder
		last := 0
		for _, span := range apiKeyAnywhere.FindAllStringIndex(segment, -1) {
			b.WriteString(url.PathEscape(segment[last:span[0]]))
			b.WriteString("[redacted]")
			last = span[1]
		}
		b.WriteString(url.PathEscape(segment[last:]))
		segments[i] = b.String()
	}
	return "/" + strings.Join(segments, "/")
}

func (h *Handler) revoke(ctx context.Context, byHash map[string][]matchContext) ([]keys.RevokedLeakedAPIKey, error) {
	if len(byHash) == 0 {
		return nil, nil
	}
	hashes := make([]string, 0, len(byHash))
	for hash := range byHash {
		hashes = append(hashes, hash)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	// On error, revoked still lists the keys committed before the failure.
	revoked, err := h.revoker.Revoke(ctx, hashes)
	return revoked, err //nolint:wrapcheck // the caller logs it as the revocation failure
}

// scheduleEmail asks for the email about one revoked key. A failure is logged
// and does not fail the alert: the key is already revoked and audit logged.
// The email names the first usable place the key was found. Once ctx's
// budget is spent, the remaining keys are logged as skipped.
func (h *Handler) scheduleEmail(ctx context.Context, key keys.RevokedLeakedAPIKey, matches []matchContext) {
	if h.emails == nil {
		return
	}
	foundURL := ""
	for _, match := range matches {
		if match.URL != "" {
			foundURL = match.URL
			break
		}
	}
	if ctx.Err() != nil {
		h.logger.ErrorContext(ctx, "skipped the email about a revoked leaked api key: queueing budget spent",
			attr.SlogAPIKeyID(key.ID.String()),
			attr.SlogOrganizationID(key.OrganizationID),
		)
		return
	}
	err := h.emails.ScheduleLeakedAPIKeyEmail(ctx, keys.LeakedAPIKeyEmail{
		OrganizationID: key.OrganizationID,
		KeyID:          key.ID.String(),
		FoundURL:       foundURL,
	})
	if err != nil {
		h.logger.ErrorContext(ctx, "could not queue the email about a revoked leaked api key",
			attr.SlogAPIKeyID(key.ID.String()),
			attr.SlogOrganizationID(key.OrganizationID),
			attr.SlogError(err),
		)
	}
}
