package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	platformoauth "github.com/speakeasy-api/gram/server/internal/platformmcp/oauth"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

// platformDCRAdmissionMode is the RFC 7591 Dynamic Client Registration
// policy of this authorization server. Like platformCIMDAdmissionMode, it is
// a compile-time constant: Platform MCP has one first-party authorization
// server with no per-tenant configuration surface, and the organization is
// chosen only after identity provider login, long after registration and
// metadata discovery, so no per-organization switch is possible.
//
// Registration is disabled. A registered client is global, never expires,
// and names itself on the consent page with nothing but a self-asserted
// client_name, and unknown clients were registering. New clients connect
// through a Client ID Metadata Document listed in the AI catalog instead.
// Clients registered earlier keep authorizing and refreshing, because only
// the registration endpoint is refused. Setting ModeEnabled restores both
// the endpoint and its registration_endpoint metadata.
const platformDCRAdmissionMode = dcr.ModeDisabled

const (
	// registrationMaxBodyBytes bounds a registration request body. RFC 7591
	// client metadata is a few hundred bytes; 64 KiB leaves headroom for long
	// redirect URI lists without letting one anonymous request hold a large
	// buffer.
	registrationMaxBodyBytes = 64 << 10 // 64 KiB

	// registrationLogValueBytes bounds each caller-chosen value (User-Agent,
	// client_name) written to a registration log line. The endpoint is
	// unauthenticated; 256 bytes keeps every real client's product tokens
	// without letting one request write an arbitrarily long line.
	registrationLogValueBytes = 256

	// registrationDisabledDescription is the error_description of a refused
	// registration. RFC 7591 §3.2.2 defines no code for a closed registration
	// endpoint, so the response carries access_denied and this says why and
	// what works instead.
	registrationDisabledDescription = "this server does not accept dynamic client registration; connect with a client that supports client ID metadata documents"

	// registrationRateLimitedDescription is the error_description of a
	// registration refused by the per-address limit.
	registrationRateLimitedDescription = "too many client registrations from this address"
)

// RegisterHandler implements RFC 7591 Dynamic Client Registration, subject to
// the server's admission mode. Every request records exactly one outcome on
// platform_mcp.oauth.registrations and writes one log line naming the
// outcome, the caller's User-Agent, and the host it arrived on.
func (s *OAuthHTTP) RegisterHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		outcomeRecorded := false
		// recordOutcome counts the request's outcome and returns the logger
		// its log line is written with.
		recordOutcome := func(outcome dcr.Outcome, reason dcr.Reason, authMethod string) *slog.Logger {
			outcomeRecorded = true
			s.oauthTelemetry().RecordRegistration(ctx, ClientRegistration{Outcome: outcome, Reason: reason, AuthMethod: authMethod})
			logger := s.logger.With(
				attr.SlogDCRRegistrationOutcome(outcome),
				attr.SlogHTTPRequestHeaderUserAgent(truncateLogValue(r.UserAgent())),
				attr.SlogServerAddress(registrationHost(ctx, s.baseURL)),
			)
			if reason != dcr.ReasonNone {
				logger = logger.With(attr.SlogDCRRegistrationReason(reason))
			}
			return logger
		}
		// A request that ends without an outcome, such as one that panicked,
		// is counted and logged as an error so that it still shows up.
		defer func() {
			if outcomeRecorded {
				return
			}
			if errors.Is(ctx.Err(), context.Canceled) {
				recordOutcome(dcr.OutcomeError, dcr.ReasonCanceled, "").InfoContext(ctx, "platform mcp client registration canceled")
				return
			}
			recordOutcome(dcr.OutcomeError, dcr.ReasonInternal, "").ErrorContext(ctx, "platform mcp client registration ended without an outcome")
		}()
		// canceled records a request whose caller went away before it
		// finished. The response is written for completeness; nobody reads it.
		canceled := func(err error) {
			writeOAuthError(w, http.StatusBadRequest, oautherr.CodeInvalidRequest, "the request body could not be read")
			recordOutcome(dcr.OutcomeError, dcr.ReasonCanceled, "").InfoContext(ctx, "platform mcp client registration canceled", attr.SlogError(err))
		}
		fail := func(err error) {
			if errors.Is(ctx.Err(), context.Canceled) {
				canceled(err)
				return
			}
			writeOAuthError(w, http.StatusInternalServerError, oautherr.CodeServerError, "could not register client")
			recordOutcome(dcr.OutcomeError, dcr.ReasonInternal, "").ErrorContext(ctx, "platform mcp client registration failed", attr.SlogError(err))
		}

		// The policy is checked before anything is read from the request, so
		// a refused registration costs no parsing. Anything but an explicit
		// ModeEnabled refuses, so an unset mode fails closed.
		if s.dcrAdmissionMode != dcr.ModeEnabled {
			// Without Connection: close, the HTTP/1 server reads and discards
			// an unread body of up to 256 KiB before it sends response
			// headers, so a slow upload would delay the refusal. HTTP/2 resets
			// just the stream on its own, while Connection: close would retire
			// a connection other requests share.
			if r.ProtoMajor == 1 {
				w.Header().Set("Connection", "close")
			}
			writeOAuthError(w, http.StatusForbidden, oautherr.CodeAccessDenied, registrationDisabledDescription)
			recordOutcome(dcr.OutcomeDeniedDisabled, dcr.ReasonDisabled, "").InfoContext(ctx, "platform mcp client registration refused")
			return
		}

		// Charged before the body is read, in the bucket every client
		// registration endpoint shares. It follows the admission check only
		// because that check is a constant; a lookup there would come after it.
		_, limitErr := s.registrationLimiter.Check(ctx, attr.SlogHTTPRequestHeaderUserAgent(truncateLogValue(r.UserAgent())))
		if limited, ok := errors.AsType[*ratelimit.LimitedError](limitErr); ok {
			if r.ProtoMajor == 1 {
				w.Header().Set("Connection", "close")
			}
			w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(limited.RetryAfter))
			writeOAuthError(w, http.StatusTooManyRequests, oautherr.CodeTemporarilyUnavailable, registrationRateLimitedDescription)
			recordOutcome(dcr.OutcomeRateLimited, dcr.ReasonNone, "").InfoContext(ctx, "platform mcp client registration refused")
			return
		}

		if !requireJSON(w, r, registrationMaxBodyBytes) {
			recordOutcome(dcr.OutcomeMalformed, dcr.ReasonContentType, "").InfoContext(ctx, "platform mcp client registration refused")
			return
		}
		body := &registrationBody{body: r.Body, failed: nil}
		var request usersessions.RegistrationRequest
		if err := json.NewDecoder(body).Decode(&request); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeOAuthError(w, http.StatusBadRequest, oautherr.CodeInvalidClientMetadata, fmt.Sprintf("request body exceeds %d bytes", registrationMaxBodyBytes))
				recordOutcome(dcr.OutcomeMalformed, dcr.ReasonBodyTooLarge, "").InfoContext(ctx, "platform mcp client registration refused")
				return
			}
			// Only a body delivered in full is the client's metadata. The
			// decoder reports one that ends mid-value as io.ErrUnexpectedEOF,
			// the same error a transport gives for a body cut short, so the
			// body's own read result tells the two apart. A body that ended
			// without a read error once the request was done is classified
			// by the request's own error, so a deadline is not taken for the
			// caller going away.
			if readErr := body.failed; readErr != nil || ctx.Err() != nil {
				cause := fmt.Errorf("read registration request: %w", err)
				if readErr == nil {
					readErr = ctx.Err()
					cause = fmt.Errorf("read registration request: %w", errors.Join(readErr, err))
				}
				if dcr.ClientEndedBodyRead(ctx, readErr) {
					canceled(cause)
				} else {
					fail(cause)
				}
				return
			}
			writeOAuthError(w, http.StatusBadRequest, oautherr.CodeInvalidClientMetadata, "request body is not valid JSON")
			recordOutcome(dcr.OutcomeMalformed, dcr.ReasonInvalidJSON, "").InfoContext(ctx, "platform mcp client registration refused")
			return
		}
		request.SetDefaults()
		if err := request.Validate(supportedGrantTypes, supportedAuthMethods); err != nil {
			code := oautherr.CodeInvalidRequest
			if oauthError, ok := errors.AsType[*oauthwire.Error](err); ok {
				code = oauthError.Code
			}
			writeRequestOAuthError(w, http.StatusBadRequest, err)
			recordOutcome(dcr.OutcomeInvalid, dcr.InvalidReason(code), "").InfoContext(ctx, "platform mcp client registration refused")
			return
		}

		clientID := "client_" + uuid.NewString()
		var secret, secretHash string
		if request.TokenEndpointAuthMethod != oauthwire.AuthMethodNone {
			var err error
			secret, err = opaqueToken()
			if err != nil {
				fail(fmt.Errorf("generate client secret: %w", err))
				return
			}
			hash, err := bcrypt.GenerateFromPassword([]byte(secret), bcrypt.DefaultCost)
			if err != nil {
				fail(fmt.Errorf("hash client secret: %w", err))
				return
			}
			secretHash = string(hash)
		}
		if err := s.store.RegisterClient(ctx, platformoauth.Client{ID: clientID, SecretHash: secretHash, Name: request.ClientName, RedirectURIs: request.RedirectURIs, SecretExpiresAt: nil, RevokedAt: nil, MetadataURI: "", CacheExpiresAt: nil, ETag: ""}); err != nil {
			fail(fmt.Errorf("store registered client: %w", err))
			return
		}
		response := map[string]any{"client_id": clientID, "client_id_issued_at": time.Now().Unix(), "client_name": request.ClientName, "redirect_uris": request.RedirectURIs, "grant_types": request.GrantTypes, "response_types": request.ResponseTypes, "token_endpoint_auth_method": request.TokenEndpointAuthMethod}
		if secret != "" {
			response["client_secret"] = secret
			response["client_secret_expires_at"] = 0
		}
		if err := writeJSONResult(w, http.StatusCreated, response); err != nil {
			// The client exists but its caller may never learn its ID or
			// secret. The 201 status may already be on the wire, so no second
			// response is attempted.
			if errors.Is(ctx.Err(), context.Canceled) {
				recordOutcome(dcr.OutcomeError, dcr.ReasonCanceled, "").InfoContext(ctx, "platform mcp client registration response not delivered", attr.SlogOAuthClientID(clientID), attr.SlogError(err))
				return
			}
			recordOutcome(dcr.OutcomeError, dcr.ReasonInternal, "").ErrorContext(ctx, "platform mcp client registration response not delivered", attr.SlogOAuthClientID(clientID), attr.SlogError(err))
			return
		}
		recordOutcome(dcr.OutcomeRegistered, dcr.ReasonNone, request.TokenEndpointAuthMethod).InfoContext(ctx, "platform mcp client registered",
			attr.SlogOAuthClientID(clientID),
			attr.SlogOAuthClientName(truncateLogValue(request.ClientName)),
			attr.SlogOAuthRegisteredAuthMethod(request.TokenEndpointAuthMethod),
		)
	})
}

// registrationBody records the first error reading a registration body
// other than its end, so a body the transport cut short is told apart from
// one that arrived in full and is not JSON.
type registrationBody struct {
	// body is the request body being decoded.
	body io.Reader

	// failed is the first read error other than io.EOF, or nil.
	failed error
}

func (b *registrationBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && b.failed == nil {
		b.failed = err
	}
	return n, err //nolint:wrapcheck // io.Reader callers compare against io.EOF itself, so the error must pass through unwrapped.
}

// registrationHost is the host a registration request arrived on: the origin
// the custom-domains middleware stamped (a platform host, custom domain, or
// private network host), or the configured server URL's host when none was
// stamped. It never comes from the raw Host header.
func registrationHost(ctx context.Context, fallback *url.URL) string {
	origin, ok := requestorigin.FromContext(ctx)
	if !ok || origin.BaseURL == "" {
		return fallback.Host
	}
	base, err := url.Parse(origin.BaseURL)
	if err != nil || base.Host == "" {
		return fallback.Host
	}
	return base.Host
}

// truncateLogValue bounds a caller-chosen value for a log line, dropping any
// UTF-8 sequence the cut splits.
func truncateLogValue(value string) string {
	if len(value) <= registrationLogValueBytes {
		return value
	}
	return strings.ToValidUTF8(value[:registrationLogValueBytes], "")
}
