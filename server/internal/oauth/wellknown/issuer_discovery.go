package wellknown

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/urls"
)

// issuerDiscoveryTimeout caps the whole issuer discovery sequence — every
// candidate probe shares this single budget — so a slow upstream cannot tie up
// the request handler.
const issuerDiscoveryTimeout = 10 * time.Second

// issuerDiscoveryMaxBodyBytes caps discovery documents at 1 MiB: ample room for
// provider metadata while bounding memory consumed by an untrusted response.
const issuerDiscoveryMaxBodyBytes = 1 << 20

// IssuerDocument is a discovery document as Speakeasy reads it: the RFC 8414
// members, the OpenID Connect Discovery members it enriches sessions with,
// and the served (or merged) document verbatim, from which every typed field
// is derived.
type IssuerDocument struct {
	Issuer                              string   `json:"issuer"`
	AuthorizationEndpoint               string   `json:"authorization_endpoint"`
	TokenEndpoint                       string   `json:"token_endpoint"`
	RevocationEndpoint                  string   `json:"revocation_endpoint"`
	RegistrationEndpoint                string   `json:"registration_endpoint"`
	JwksURI                             string   `json:"jwks_uri"`
	ServiceDocumentation                string   `json:"service_documentation"`
	OpPolicyURI                         string   `json:"op_policy_uri"`
	OpTosURI                            string   `json:"op_tos_uri"`
	ScopesSupported                     []string `json:"scopes_supported"`
	GrantTypesSupported                 []string `json:"grant_types_supported"`
	AuthorizationGrantProfilesSupported []string `json:"authorization_grant_profiles_supported"`
	ResponseTypesSupported              []string `json:"response_types_supported"`
	TokenEndpointAuthMethodsSupported   []string `json:"token_endpoint_auth_methods_supported"`

	// CodeChallengeMethodsSupported stays nil when the document omits the
	// field, and only here: persistence collapses it to an empty array
	// ("captured; the upstream advertises nothing", RFC 8414's stated meaning
	// for absence) while the column's NULL is reserved for rows discovery has
	// not captured at all. The nil/empty split survives just long enough for
	// collectDiscoveryWarnings to word the two cases differently.
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`

	// ClientIDMetadataDocumentSupported comes from the OAuth CIMD draft
	// (draft-ietf-oauth-client-id-metadata-document), not base RFC 8414: whether
	// the issuer accepts a Client ID Metadata Document URL as client_id. Used to
	// pre-flight outbound CIMD opt-in.
	ClientIDMetadataDocumentSupported bool `json:"client_id_metadata_document_supported"`

	// UserinfoEndpoint is the OpenID Connect Discovery userinfo endpoint.
	UserinfoEndpoint string `json:"userinfo_endpoint"`

	// IntrospectionEndpoint is the RFC 7662 token introspection endpoint.
	IntrospectionEndpoint string `json:"introspection_endpoint"`

	// IntrospectionEndpointAuthMethodsSupported lists the client
	// authentication methods the introspection endpoint accepts. Nil when
	// the document omits the field.
	IntrospectionEndpointAuthMethodsSupported []string `json:"introspection_endpoint_auth_methods_supported"`

	// IDTokenSigningAlgValuesSupported lists the JWS algorithms the issuer
	// signs ID tokens with. Nil when the document omits the field.
	IDTokenSigningAlgValuesSupported []string `json:"id_token_signing_alg_values_supported"`

	// ClaimsSupported lists the claims the issuer can return in ID tokens and
	// from the userinfo endpoint. Nil when the document omits the field.
	ClaimsSupported []string `json:"claims_supported"`

	// BackchannelLogoutSupported reports whether the issuer supports OpenID
	// Connect Back-Channel Logout.
	BackchannelLogoutSupported bool `json:"backchannel_logout_supported"`

	// AuthorizationResponseIssParameterSupported is RFC 9207 support: the
	// issuer includes iss in authorization responses.
	AuthorizationResponseIssParameterSupported bool `json:"authorization_response_iss_parameter_supported"`

	// raw is the document as the issuer served it, or, when discovery merged
	// several, the union of their members re-serialized. The typed fields
	// above are always derived from it, and it is persisted so fields they
	// omit are not lost.
	raw json.RawMessage

	// dropped names the members sanitizeIssuerDocument blanked because Speakeasy
	// would not act on their values, so warnings can say what was not
	// captured. raw still carries the members as served.
	dropped []string
}

// IssuerDiscoveryResult is what one discovery run produced: the merged document,
// the advisory warnings about it, and which candidate the run could not read.
type IssuerDiscoveryResult struct {
	// Document is the primary document, merged with what a same-issuer
	// document of the other family added.
	Document IssuerDocument

	// Warnings are the advisory RFC 8414 deviations found in Document.
	Warnings []string

	// UnreadableURL identifies a transiently failed well-known candidate for
	// incomplete-discovery diagnostics; "" when every candidate answered
	// definitively. Refresh persists only fresh discovery evidence.
	UnreadableURL string

	// UnreadableErr retains the upstream status and cause for refresh failures.
	UnreadableErr *IssuerDiscoveryError

	// OriginFallback reports that an origin-root candidate supplied any adopted member.
	OriginFallback bool
}

// metadataFamily is the discovery specification a well-known URL follows.
type metadataFamily int

const (
	familyOAuthAuthorizationServer metadataFamily = iota
	familyOpenIDConfiguration
)

// other returns the family that is not f. Discovery probes exactly two, so
// after a primary is found the other one is the only one left to merge.
func (f metadataFamily) other() metadataFamily {
	switch f {
	case familyOAuthAuthorizationServer:
		return familyOpenIDConfiguration
	case familyOpenIDConfiguration:
		return familyOAuthAuthorizationServer
	default:
		return f
	}
}

// issuerProbeCandidate is one well-known URL to probe and the family it
// follows, so the discovery loop never has to infer the family from the URL.
type issuerProbeCandidate struct {
	url    string
	family metadataFamily

	// urlFamily is the well-known location the URL follows.
	urlFamily IssuerURLFamily

	// fallback marks an origin-root location probed only because the
	// path-form issuer's own locations had no document. Such a document may
	// describe the whole host rather than this issuer, so it is adopted only
	// when every path-form candidate answered definitively.
	fallback bool
}

// IssuerDiscoveryError captures enough context about a failed RFC 8414 fetch that
// the handler can compose a user-facing message naming the well-known URL and,
// when available, the upstream HTTP status. Status is zero when no HTTP
// response was received (transport error, malformed URL, etc.).
type IssuerDiscoveryError struct {
	WellKnownURL string
	Status       int
	cause        error

	// definitive marks a refusal Speakeasy itself made (a candidate or redirect
	// target outside the URL policy), which says as much about the
	// candidate as a 404 would and must not be mistaken for an outage.
	definitive bool

	// rule is the failure rule of the mode the probe ran under; Transient
	// applies it.
	rule IssuerProbeFailureRule

	// responseStatus is the status of a response the probe received but did
	// not follow, such as a refused redirect, when Status is zero. Only
	// telemetry reads it.
	responseStatus int
}

// telemetryStatus is the HTTP status the probe metric reports: the status
// that decided the outcome, or else the one of a response that was refused.
func (e *IssuerDiscoveryError) telemetryStatus() int {
	if e.Status == 0 {
		return e.responseStatus
	}
	return e.Status
}

// errIssuerDiscoveryRedirectRefused is the CheckRedirect refusal, unwrapped from
// the transport's url.Error so a probe can tell it from a network failure.
var errIssuerDiscoveryRedirectRefused = errors.New("issuer discovery redirect target must use HTTPS outside local loopback")

// ErrInvalidIssuerDocument distinguishes a fully received but invalid document
// from a transport or body-read failure.
var ErrInvalidIssuerDocument = errors.New("invalid issuer discovery document")

func (e *IssuerDiscoveryError) Error() string {
	switch {
	case e.WellKnownURL == "":
		return e.cause.Error()
	case e.Status > 0:
		return fmt.Sprintf("discover %s: HTTP %d: %s", e.WellKnownURL, e.Status, e.cause)
	default:
		return fmt.Sprintf("discover %s: %s", e.WellKnownURL, e.cause)
	}
}

func (e *IssuerDiscoveryError) Unwrap() error {
	return e.cause
}

// UserMessage produces the public, user-facing summary surfaced through the
// management API. Callers wrap it in an oops.E to attach the gateway error
// code and id.
func (e *IssuerDiscoveryError) UserMessage() string {
	switch {
	case e.Status == http.StatusNotFound:
		return fmt.Sprintf("OAuth metadata not found at %s", e.WellKnownURL)
	case e.Status >= 400:
		return fmt.Sprintf("Unexpected HTTP %d from %s", e.Status, e.WellKnownURL)
	case e.Status == http.StatusOK:
		// 200 made it back but the body was unreadable or malformed.
		return fmt.Sprintf("OAuth metadata at %s was not a valid RFC 8414 document", e.WellKnownURL)
	case e.WellKnownURL != "":
		return fmt.Sprintf("Could not reach OAuth metadata at %s", e.WellKnownURL)
	default:
		return "Could not compute OAuth metadata URL for the supplied issuer"
	}
}

// DiscoveredIssuerMetadata is the whole discovery document as Speakeasy persists
// it: the OAuth core, the OpenID Connect session-enrichment members, the
// merged document verbatim, and which candidate the run could not read. It is
// deliberately an internal application return type rather than an API
// payload: callers must not reflect upstream endpoints or registration
// material to untrusted clients.
type DiscoveredIssuerMetadata struct {
	Issuer                              string
	AuthorizationEndpoint               string
	TokenEndpoint                       string
	RegistrationEndpoint                string
	ScopesSupported                     []string
	GrantTypesSupported                 []string
	AuthorizationGrantProfilesSupported []string
	ResponseTypesSupported              []string
	TokenEndpointAuthMethodsSupported   []string

	// CodeChallengeMethodsSupported is never nil: discovery ran, so a document
	// that omits the field yields an empty slice — the persisted
	// "captured; the upstream advertises nothing" state — rather than the nil
	// that the nullable column would store as "never captured".
	CodeChallengeMethodsSupported []string

	ClientIDMetadataDocumentSupported bool

	// UserinfoEndpoint is the OpenID Connect userinfo endpoint, or "" when
	// the issuer advertises none or advertises one that is not HTTPS.
	UserinfoEndpoint string

	// IntrospectionEndpoint is the RFC 7662 introspection endpoint, or ""
	// when the issuer advertises none or advertises one that is not HTTPS.
	IntrospectionEndpoint string

	// IntrospectionEndpointAuthMethodsSupported is never nil: discovery ran,
	// so an omitted field yields an empty slice, the persisted "captured;
	// the upstream advertises nothing" state.
	IntrospectionEndpointAuthMethodsSupported []string

	// IDTokenSigningAlgValuesSupported is never nil, for the same reason.
	IDTokenSigningAlgValuesSupported []string

	// ClaimsSupported is never nil, for the same reason.
	ClaimsSupported []string

	// BackchannelLogoutSupported is false when the document omits the field,
	// which is the value OpenID Back-Channel Logout defines for absence.
	BackchannelLogoutSupported bool

	// AuthorizationResponseIssParameterSupported is false when the document
	// omits the field, which is the value RFC 9207 defines for absence.
	AuthorizationResponseIssParameterSupported bool

	// Metadata is the merged discovery document for the issuer's metadata
	// column: the primary document's members plus any a same-issuer document
	// added.
	Metadata []byte

	// UnreadableURL is the well-known URL of a candidate discovery could not
	// read, for the issuer's metadata_last_error_url column; "" when every
	// candidate answered definitively.
	UnreadableURL string

	// UnreadableMessage is the public-safe text for the metadata_last_error
	// column when UnreadableURL is set; "" otherwise.
	UnreadableMessage string
}

// Discovered projects the run onto the persisted shape. It is available to
// trusted server-side composition such as Platform MCP provider attachment;
// browser and MCP callers must never supply the issuer URL that produced it.
func (r IssuerDiscoveryResult) Discovered() DiscoveredIssuerMetadata {
	doc := r.Document
	return DiscoveredIssuerMetadata{
		Issuer:                              doc.Issuer,
		AuthorizationEndpoint:               doc.AuthorizationEndpoint,
		TokenEndpoint:                       doc.TokenEndpoint,
		RegistrationEndpoint:                doc.RegistrationEndpoint,
		ScopesSupported:                     append([]string(nil), doc.ScopesSupported...),
		GrantTypesSupported:                 slices.Clone(doc.GrantTypesSupported),
		AuthorizationGrantProfilesSupported: orEmptySlice(slices.Clone(doc.AuthorizationGrantProfilesSupported)),
		ResponseTypesSupported:              append([]string(nil), doc.ResponseTypesSupported...),
		TokenEndpointAuthMethodsSupported:   append([]string(nil), doc.TokenEndpointAuthMethodsSupported...),

		// An empty advertised list must survive as empty here, because nil and
		// empty persist differently for this field (NULL "never captured" vs
		// {} "captured, advertises nothing"); slices.Clone preserves that and
		// orEmptySlice turns omission into the captured-empty state.
		CodeChallengeMethodsSupported: orEmptySlice(slices.Clone(doc.CodeChallengeMethodsSupported)),

		ClientIDMetadataDocumentSupported: doc.ClientIDMetadataDocumentSupported,

		UserinfoEndpoint:                           doc.UserinfoEndpoint,
		IntrospectionEndpoint:                      doc.IntrospectionEndpoint,
		IntrospectionEndpointAuthMethodsSupported:  orEmptySlice(slices.Clone(doc.IntrospectionEndpointAuthMethodsSupported)),
		IDTokenSigningAlgValuesSupported:           orEmptySlice(slices.Clone(doc.IDTokenSigningAlgValuesSupported)),
		ClaimsSupported:                            orEmptySlice(slices.Clone(doc.ClaimsSupported)),
		BackchannelLogoutSupported:                 doc.BackchannelLogoutSupported,
		AuthorizationResponseIssParameterSupported: doc.AuthorizationResponseIssParameterSupported,
		Metadata:          RetainableIssuerDocument(doc.raw),
		UnreadableURL:     r.UnreadableURL,
		UnreadableMessage: UnreadableCandidateMessage(r.UnreadableURL, r.UnreadableErr),
	}
}

// Discover fetches an issuer's RFC 8414 and OpenID Connect Discovery
// documents and merges them into one, reporting the advisory warnings about
// the result and the candidate it could not read.
//
// It probes the well-known locations the mode allows, in the order
// issuerProbeCandidates gives them. The
// first document carrying both an authorization_endpoint and a token_endpoint
// is the primary; one same-issuer document of the other family then fills in
// the members the primary omits, except RFC 9207 iss support, which only the
// primary decides. A 200 that parses but lacks those endpoints
// is almost always a catch-all answering a speculative candidate, so it is
// returned only when no candidate yields a usable document. A candidate that
// fails transiently is unreadable: the run still succeeds when another
// candidate was usable and names the URL without borrowing stored
// members from earlier discovery, but an origin-root fallback is never adopted and an
// endpoint-less document is never returned while one is unreadable, since
// the outage may be hiding the real document. When nothing usable was read
// the error is a *IssuerDiscoveryError naming the failed URL and upstream status.
func (d IssuerDiscoverer) Discover(ctx context.Context, issuerURL string) (IssuerDiscoveryResult, error) {
	candidates, err := issuerProbeCandidates(issuerURL, d.Mode)
	if err != nil {
		return IssuerDiscoveryResult{}, &IssuerDiscoveryError{
			WellKnownURL:   "",
			Status:         0,
			cause:          fmt.Errorf("compute well-known url: %w", err),
			definitive:     false,
			rule:           d.Mode.ProbeFailure,
			responseStatus: 0,
		}
	}
	client, err := d.client()
	if err != nil {
		return IssuerDiscoveryResult{}, &IssuerDiscoveryError{WellKnownURL: "", Status: 0, cause: err, definitive: true, rule: d.Mode.ProbeFailure, responseStatus: 0}
	}

	reqCtx, cancel := context.WithTimeout(ctx, issuerDiscoveryTimeout)
	defer cancel()

	// The first usable document is the primary and wins every member it
	// states. RFC 8414 and OpenID Connect Discovery serve overlapping
	// documents, and several providers publish jwks_uri, claims_supported, and
	// the ID token signing algorithms only in the OpenID one, so after the
	// primary the other family is probed and one same-issuer document fills
	// in what the primary left out, except RFC 9207 iss support. There are
	// only two families, so the loop ends as soon as the second has contributed.
	var firstErr *IssuerDiscoveryError
	var untrustedErr *UntrustedIssuerDocumentError
	var primary, fallback *IssuerDocument
	var primaryFamily metadataFamily
	originFallback, fallbackFromOrigin := false, false
	// unreadable records, per family, the first candidate that could not be
	// read at all rather than one that definitively has no document. Such a
	// candidate may be hiding fields the merge would have captured, whichever
	// order the probes ran in and even when a later candidate of its family
	// merged, and a refresh must not mistake their absence for withdrawal.
	unreadable := make(map[metadataFamily]*IssuerDiscoveryError, 2)
	// unreadableErr is the first transient failure, returned whenever an
	// unreadable candidate leaves the run unable to say what the issuer
	// serves: the caller must retry rather than act on a guess.
	var unreadableErr *IssuerDiscoveryError
	for _, candidate := range candidates {
		if primary != nil && candidate.family == primaryFamily {
			continue
		}
		// An origin-root document may describe a sibling tenant or the whole
		// host. While one of the issuer's own locations is unreadable it is
		// not known to be the issuer's document, so it must not become the
		// primary; only definitive misses on the path candidates reach it.
		if candidate.fallback && primary == nil && unreadableErr != nil {
			return IssuerDiscoveryResult{}, unreadableErr
		}
		doc, attemptErr := fetchIssuerDocument(reqCtx, client, d.Mode, candidate.url)
		if attemptErr != nil {
			d.recordProbe(ctx, candidate.url, candidate.urlFamily, probeOutcome(attemptErr), issuerProbeContributedNothing, attemptErr.telemetryStatus())
			if firstErr == nil {
				firstErr = attemptErr
			}
			if attemptErr.Transient() {
				if unreadableErr == nil {
					unreadableErr = attemptErr
				}
				if _, seen := unreadable[candidate.family]; !seen {
					unreadable[candidate.family] = attemptErr
				}
			}
			continue
		}

		// Discovery location is not issuer identity. Even an origin fallback
		// must name the requested issuer byte-for-byte.
		if doc.Issuer == "" {
			d.recordProbe(ctx, candidate.url, candidate.urlFamily, issuerProbeNothingPublished, issuerProbeContributedNothing, http.StatusOK)
			untrustedErr = &UntrustedIssuerDocumentError{Reason: fmt.Sprintf("metadata document at %s advertises no issuer", issuerURL)}
			continue
		}
		if !d.Mode.issuerMatches(doc.Issuer, issuerURL) {
			d.recordProbe(ctx, candidate.url, candidate.urlFamily, issuerProbeNothingPublished, issuerProbeContributedNothing, http.StatusOK)
			untrustedErr = &UntrustedIssuerDocumentError{Reason: fmt.Sprintf("metadata document advertises issuer %q, but the requested issuer is %q; refusing to adopt another authorization server's metadata; verify the configured issuer exactly, including its path and trailing slash", truncateForMessage(doc.Issuer), issuerURL)}
			continue
		}

		// A 200 that parses but advertises no usable OAuth endpoints is almost
		// always a catch-all answering our speculative candidate, not real
		// metadata. Remember the first such document but keep probing — a later
		// candidate (e.g. the origin-style fallback) may carry the real one.
		if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
			d.recordProbe(ctx, candidate.url, candidate.urlFamily, issuerProbeNothingPublished, issuerProbeContributedNothing, http.StatusOK)
			if primary == nil && fallback == nil {
				fallback = &doc
				fallbackFromOrigin = candidate.fallback
			}
			continue
		}

		if primary == nil {
			d.recordProbe(ctx, candidate.url, candidate.urlFamily, issuerProbeFound, issuerProbePrimary, http.StatusOK)
			primary = &doc
			primaryFamily = candidate.family
			originFallback = candidate.fallback
			continue
		}
		// Only a document naming the same issuer may contribute: an
		// origin-root fallback on a multi-tenant host can describe a sibling
		// tenant, and one naming no issuer cannot be tied to this one.
		if doc.Issuer != "" && doc.Issuer == primary.Issuer {
			union := MergeIssuerMetadata(*primary, doc)
			changed := !bytes.Equal(union.raw, primary.raw)
			contribution := issuerProbeSupplementUnchanged
			if changed {
				contribution = issuerProbeSupplementChanged
			}
			d.recordProbe(ctx, candidate.url, candidate.urlFamily, issuerProbeFound, contribution, http.StatusOK)
			originFallback = originFallback || (candidate.fallback && changed)
			primary = &union
			break
		}
	}

	if primary != nil {
		partialErr := unreadable[primaryFamily.other()]
		if partialErr == nil {
			partialErr = unreadable[primaryFamily]
		}
		partialURL := ""
		if partialErr != nil {
			partialURL = partialErr.WellKnownURL
		}
		result := IssuerDiscoveryResult{
			Document:       *primary,
			Warnings:       collectDiscoveryWarnings(issuerURL, *primary),
			UnreadableURL:  partialURL,
			UnreadableErr:  partialErr,
			OriginFallback: originFallback,
		}
		if result.UnreadableURL != "" {
			result.Warnings = append(result.Warnings, UnreadableCandidateMessage(result.UnreadableURL, result.UnreadableErr))
		}
		return result, nil
	}

	// Reject unusable identity evidence only after every candidate was tried.
	// An unread candidate still takes transient precedence so it can be retried.
	if untrustedErr != nil && unreadableErr == nil {
		return IssuerDiscoveryResult{}, untrustedErr
	}

	// An endpoint-less document is only worth returning when it is all the
	// issuer has. With a candidate unread, the real document may be behind
	// the outage, so the run is transient rather than a verdict on the issuer.
	if fallback != nil && unreadableErr == nil {
		return IssuerDiscoveryResult{Document: *fallback, Warnings: collectDiscoveryWarnings(issuerURL, *fallback), UnreadableURL: "", UnreadableErr: nil, OriginFallback: fallbackFromOrigin}, nil
	}
	if unreadableErr != nil {
		return IssuerDiscoveryResult{}, unreadableErr
	}

	return IssuerDiscoveryResult{}, firstErr
}

// MergeIssuerMetadata returns base with every top-level member of extra's
// document that base's document does not state, then re-derives the typed
// fields from the union so the two never disagree. A member base states,
// even as false or empty, is kept: the primary document is authoritative for
// flags such as CIMD support that Speakeasy acts on. Either side without a JSON
// object leaves base unchanged.
//
// RFC 9207 iss support never comes from extra. A primary document that omits it
// declares no support (RFC 9207 §3), and turning the flag on makes the login
// callback reject every response without iss, so another document's claim
// cannot enable that check.
func MergeIssuerMetadata(base, extra IssuerDocument) IssuerDocument {
	var baseMembers, extraMembers map[string]json.RawMessage
	if err := json.Unmarshal(base.raw, &baseMembers); err != nil || baseMembers == nil {
		return base
	}
	if err := json.Unmarshal(extra.raw, &extraMembers); err != nil || extraMembers == nil {
		return base
	}
	merged := maps.Clone(extraMembers)
	delete(merged, oauthwire.MetadataAuthorizationResponseIssParameterSupported)
	maps.Copy(merged, baseMembers)
	if len(merged) == len(baseMembers) {
		return base
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return base
	}
	out := base
	if err := json.Unmarshal(raw, &out); err != nil {
		return base
	}
	out.raw = raw
	out.dropped = sanitizeIssuerDocument(&out)
	return out
}

// IssuerDocumentFromRaw wraps a stored discovery document so it can be merged; the
// typed fields stay unset because a merge derives them from raw.
func IssuerDocumentFromRaw(raw []byte) IssuerDocument {
	var doc IssuerDocument
	doc.raw = raw
	return doc
}

// UnreadableCandidateMessage is the public-safe statement, for warnings and
// the metadata_last_error column, that a well-known candidate could not be
// read; "" when url is empty.
func UnreadableCandidateMessage(url string, discoveryErr *IssuerDiscoveryError) string {
	if url == "" {
		return ""
	}
	message := fmt.Sprintf("metadata document at %s was unreadable; members only it advertises were not merged", url)
	if discoveryErr != nil && discoveryErr.WellKnownURL == url {
		// UserMessage preserves status without exposing response bodies or causes.
		message += "; " + discoveryErr.UserMessage()
	}
	return message
}

// MaxRetainedIssuerDocumentBytes caps the discovery document a row keeps verbatim.
// Larger documents are still projected onto the typed columns.
const MaxRetainedIssuerDocumentBytes = 256 << 10

// RetainableIssuerDocument returns raw when a jsonb column can hold it: within the
// size cap, valid UTF-8, and free of the \u0000 escape Go's decoder accepts
// and Postgres rejects. Otherwise nil, which the writes store as NULL.
func RetainableIssuerDocument(raw []byte) []byte {
	if len(raw) == 0 || len(raw) > MaxRetainedIssuerDocumentBytes || !utf8.Valid(raw) || bytes.Contains(raw, []byte(`\u0000`)) {
		return nil
	}
	return raw
}

// TransientMetadataStatus reports whether an HTTP status answering a metadata
// probe says the upstream is overloaded or failing, so a retry may succeed: 429
// and every 5xx.
func TransientMetadataStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

// Transient reports whether the probe failed in a way that says nothing about
// whether a document exists there, under the failure rule of the mode it ran
// with. A false result means nothing usable is published at that location.
// An unknown rule reports every error as transient, so a misconfigured mode
// retries rather than concluding the issuer publishes nothing.
func (e *IssuerDiscoveryError) Transient() bool {
	switch e.rule {
	case IssuerProbeFailedOnNoResponseServerErrorOrRateLimit:
		// A 4xx is a definitive miss, and a document that parsed but was
		// rejected keeps its 200 status and is definitive too.
		if e.definitive {
			return false
		}
		return e.Status == 0 || TransientMetadataStatus(e.Status)
	default:
		return true
	}
}

// fetchIssuerDocument issues a single GET against an issuer well-known URL and
// returns either the parsed RFC 8414 / OIDC document or a typed error annotated
// with the probed URL, upstream status and the mode's failure rule.
func fetchIssuerDocument(ctx context.Context, client HTTPDoer, mode IssuerDiscoveryMode, wellKnown string) (IssuerDocument, *IssuerDiscoveryError) {
	requestURL, err := url.Parse(wellKnown)
	if err != nil || !mode.allowsURL(requestURL) {
		return IssuerDocument{}, &IssuerDiscoveryError{
			WellKnownURL:   wellKnown,
			Status:         0,
			cause:          errors.New("issuer discovery URL must use HTTPS outside local loopback"),
			definitive:     true,
			rule:           mode.ProbeFailure,
			responseStatus: 0,
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, wellKnown, nil)
	if err != nil {
		return IssuerDocument{}, &IssuerDiscoveryError{
			WellKnownURL:   wellKnown,
			Status:         0,
			cause:          fmt.Errorf("build discovery request: %w", err),
			definitive:     true,
			rule:           mode.ProbeFailure,
			responseStatus: 0,
		}
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		// A refused redirect still hands back the 3xx response it refused,
		// with its body already closed.
		received := 0
		if resp != nil {
			received = resp.StatusCode
		}
		return IssuerDocument{}, &IssuerDiscoveryError{
			WellKnownURL:   wellKnown,
			Status:         0,
			cause:          fmt.Errorf("fetch discovery document: %w", err),
			definitive:     errors.Is(err, errIssuerDiscoveryRedirectRefused),
			rule:           mode.ProbeFailure,
			responseStatus: received,
		}
	}
	defer o11y.NoLogDefer(func() error {
		return resp.Body.Close()
	})

	if !mode.SuccessStatus.accepts(resp.StatusCode) {
		return IssuerDocument{}, &IssuerDiscoveryError{
			WellKnownURL:   wellKnown,
			Status:         resp.StatusCode,
			cause:          fmt.Errorf("discovery returned status %d", resp.StatusCode),
			definitive:     false,
			rule:           mode.ProbeFailure,
			responseStatus: 0,
		}
	}

	// Some providers serve valid JSON with missing or inaccurate media types.
	// Validate the bounded body itself rather than trusting Content-Type.
	body, err := io.ReadAll(io.LimitReader(resp.Body, issuerDiscoveryMaxBodyBytes+1))
	if len(body) > issuerDiscoveryMaxBodyBytes {
		return IssuerDocument{}, &IssuerDiscoveryError{WellKnownURL: wellKnown, Status: resp.StatusCode, cause: errors.New("discovery document exceeds body limit"), definitive: true, rule: mode.ProbeFailure, responseStatus: 0}
	}
	if err != nil {
		return IssuerDocument{}, &IssuerDiscoveryError{
			WellKnownURL:   wellKnown,
			Status:         resp.StatusCode,
			cause:          fmt.Errorf("read discovery body: %w", err),
			definitive:     false,
			rule:           mode.ProbeFailure,
			responseStatus: 0,
		}
	}

	doc, err := DecodeIssuerDocument(body, requestURL)
	if err == nil {
		err = mode.checkEndpoints(doc)
	}
	if err != nil {
		return IssuerDocument{}, &IssuerDiscoveryError{
			WellKnownURL:   wellKnown,
			Status:         resp.StatusCode,
			cause:          errors.Join(ErrInvalidIssuerDocument, err),
			definitive:     false,
			rule:           mode.ProbeFailure,
			responseStatus: 0,
		}
	}

	return doc, nil
}

// DecodeIssuerDocument projects a discovery document body onto its typed
// fields: it rejects endpoints that would weaken the transport guarantee,
// keeps the body verbatim as raw, and blanks the members Speakeasy would not act
// on. requested is the well-known URL the body came from, which is what the
// loopback exception for endpoints is measured against. A stored document is
// re-projected the same way, without a fetch.
func DecodeIssuerDocument(body []byte, requested *url.URL) (IssuerDocument, error) {
	return decodeIssuerDocumentWithLegacyNulls(body, requested, false)
}

// DecodeStoredIssuerDocument re-projects a persisted document. Documents
// captured before strict array validation may contain null arrays, which are
// treated as absent here without relaxing discovery.
func DecodeStoredIssuerDocument(body []byte, requested *url.URL) (IssuerDocument, error) {
	return decodeIssuerDocumentWithLegacyNulls(body, requested, true)
}

func decodeIssuerDocumentWithLegacyNulls(body []byte, requested *url.URL, legacyNulls bool) (IssuerDocument, error) {
	// JSON null is accepted by Go's []string decoder, even as an element.
	// Metadata arrays must actually be arrays containing only strings.
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil || members == nil {
		return IssuerDocument{}, errors.New("discovery document must be a JSON object")
	}
	for _, name := range []string{"scopes_supported", "grant_types_supported", "authorization_grant_profiles_supported", "response_types_supported", "token_endpoint_auth_methods_supported", "code_challenge_methods_supported", "introspection_endpoint_auth_methods_supported", "id_token_signing_alg_values_supported", "claims_supported"} {
		raw, present := members[name]
		if !present || (legacyNulls && bytes.Equal(bytes.TrimSpace(raw), []byte("null"))) {
			continue
		}
		var values []json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil || values == nil {
			return IssuerDocument{}, fmt.Errorf("%s must be an array of strings", name)
		}
		for _, value := range values {
			var entry any
			if err := json.Unmarshal(value, &entry); err != nil {
				return IssuerDocument{}, fmt.Errorf("decode %s entry: %w", name, err)
			}
			if _, ok := entry.(string); !ok {
				return IssuerDocument{}, fmt.Errorf("%s must contain only strings", name)
			}
		}
	}
	var doc IssuerDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return IssuerDocument{}, fmt.Errorf("decode discovery document: %w", err)
	}
	if err := ValidateIssuerMetadataEndpoints(doc, requested); err != nil {
		return IssuerDocument{}, err
	}
	doc.raw = body
	doc.dropped = sanitizeIssuerDocument(&doc)
	return doc, nil
}

// IssuerMetadataProbeCandidates returns the ordered list of well-known
// metadata URLs mode probes for an issuer. The first candidate is the
// canonical RFC 8414 location when the mode allows it; the rest broaden
// coverage to OpenID Connect Discovery and to non-compliant upstreams that
// only serve metadata at the origin root.
//
// RFC 8414 §3 inserts the well-known path between the host and the issuer path;
// OpenID Connect Discovery appends "/.well-known/openid-configuration" after the
// issuer. Many authorization servers (Auth0, Okta, Google, Azure AD, Keycloak)
// serve only the OIDC document. When the issuer has a path, the origin-style
// locations are a last resort, since some gateways and SPA catch-alls serve
// metadata at the root regardless of the issuer path. Duplicate URLs (e.g.
// when the issuer has no path) are collapsed.
func IssuerMetadataProbeCandidates(issuerURL string, mode IssuerDiscoveryMode) ([]string, error) {
	candidates, err := issuerProbeCandidates(issuerURL, mode)
	if err != nil {
		return nil, err
	}
	urls := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		urls = append(urls, candidate.url)
	}
	return urls, nil
}

// issuerProbeCandidates lists the well-known URLs mode probes for an issuer,
// each tagged by the discovery specification and URL family it follows.
// IssuerMetadataProbeCandidates is its URL-only projection.
func issuerProbeCandidates(issuerURL string, mode IssuerDiscoveryMode) ([]issuerProbeCandidate, error) {
	u, err := url.Parse(issuerURL)
	if err != nil {
		return nil, fmt.Errorf("parse issuer url: %w", err)
	}
	if !mode.allowsURL(u) {
		if mode.AllowLoopbackHTTP {
			return nil, fmt.Errorf("issuer url must use HTTPS outside local loopback")
		}
		return nil, fmt.Errorf("issuer url must use HTTPS")
	}
	if err := mode.checkIssuerURL(issuerURL, u); err != nil {
		return nil, err
	}

	origin := (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
	// The escaped path keeps percent-encoded characters, such as %2F, as the
	// issuer wrote them.
	path := strings.TrimSuffix(u.EscapedPath(), "/")

	seen := make(map[string]struct{})
	candidates := make([]issuerProbeCandidate, 0, 5)
	add := func(raw string, family metadataFamily, urlFamily IssuerURLFamily) {
		if !mode.allows(urlFamily) {
			return
		}
		if _, ok := seen[raw]; ok {
			return
		}
		seen[raw] = struct{}{}
		candidates = append(candidates, issuerProbeCandidate{url: raw, family: family, urlFamily: urlFamily, fallback: urlFamily == IssuerURLOriginRoot})
	}

	add(origin+"/.well-known/oauth-authorization-server"+path, familyOAuthAuthorizationServer, IssuerURLRFC8414PathInserted)
	add(origin+"/.well-known/openid-configuration"+path, familyOpenIDConfiguration, IssuerURLOIDCPathInserted)
	add(origin+path+"/.well-known/openid-configuration", familyOpenIDConfiguration, IssuerURLOIDCAppended)
	if path != "" {
		// Origin-style fallback: strip the issuer path entirely.
		add(origin+"/.well-known/oauth-authorization-server", familyOAuthAuthorizationServer, IssuerURLOriginRoot)
		add(origin+"/.well-known/openid-configuration", familyOpenIDConfiguration, IssuerURLOriginRoot)
	}

	return candidates, nil
}

// ValidIssuerDiscoveryURL permits HTTPS issuers and the explicit HTTP loopback
// exception used by local development and deterministic tests. It is applied to
// every initial probe and redirect before a request leaves the process.
func ValidIssuerDiscoveryURL(u *url.URL) bool {
	if u == nil || u.Host == "" || u.User != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ValidateIssuerMetadataEndpoints rejects endpoints that would weaken the
// transport guarantee after a valid metadata document has been discovered.
// Authorization and token endpoints retain the explicit local-loopback
// exception used by discovery. JWKs and DCR endpoints are fetched server-side,
// so they require HTTPS except for an endpoint on the exact same explicit
// loopback origin as a local HTTP issuer.
func ValidateIssuerMetadataEndpoints(doc IssuerDocument, requestedIssuer *url.URL) error {
	for _, endpoint := range []struct {
		name         string
		raw          string
		requireHTTPS bool
	}{
		{name: "authorization_endpoint", raw: doc.AuthorizationEndpoint, requireHTTPS: false},
		{name: "token_endpoint", raw: doc.TokenEndpoint, requireHTTPS: true},
		{name: "jwks_uri", raw: doc.JwksURI, requireHTTPS: true},
		{name: "registration_endpoint", raw: doc.RegistrationEndpoint, requireHTTPS: true},
	} {
		if endpoint.raw == "" {
			continue
		}
		parsed, err := url.Parse(endpoint.raw)
		if err != nil || !validIssuerMetadataEndpointURL(parsed, requestedIssuer, endpoint.requireHTTPS) {
			if endpoint.requireHTTPS {
				return fmt.Errorf("issuer metadata %s must use HTTPS or the same local loopback origin", endpoint.name)
			}
			return fmt.Errorf("issuer metadata %s must use HTTPS outside local loopback", endpoint.name)
		}
	}
	return nil
}

// sanitizeIssuerDocument blanks the advertised URLs that Speakeasy never dials
// during discovery but would render or send a token to later, when they are
// not acceptable: the revocation, userinfo, and introspection endpoints must
// be HTTPS or local loopback, and the documentation, policy, and terms links
// must be absolute http(s) URLs. Dropping rather than rejecting keeps an
// otherwise usable document usable. raw keeps the original members. It
// returns the JSON names of the members it blanked, in document order.
func sanitizeIssuerDocument(doc *IssuerDocument) []string {
	var dropped []string
	sanitize := func(name string, field *string, accept func(string) string) {
		if *field == "" {
			return
		}
		if *field = accept(*field); *field == "" {
			dropped = append(dropped, name)
		}
	}
	sanitize("revocation_endpoint", &doc.RevocationEndpoint, urls.HTTPSOrLoopbackOrEmpty)
	sanitize("userinfo_endpoint", &doc.UserinfoEndpoint, urls.HTTPSOrLoopbackOrEmpty)
	sanitize("introspection_endpoint", &doc.IntrospectionEndpoint, urls.HTTPSOrLoopbackOrEmpty)
	sanitize("service_documentation", &doc.ServiceDocumentation, urls.HTTPOrEmpty)
	sanitize("op_policy_uri", &doc.OpPolicyURI, urls.HTTPOrEmpty)
	sanitize("op_tos_uri", &doc.OpTosURI, urls.HTTPOrEmpty)
	return dropped
}

func validIssuerMetadataEndpointURL(parsed, requestedIssuer *url.URL, requireHTTPS bool) bool {
	if parsed == nil || !parsed.IsAbs() || parsed.User != nil || parsed.Host == "" {
		return false
	}
	if !requireHTTPS {
		return ValidIssuerDiscoveryURL(parsed)
	}
	if parsed.Scheme == "https" {
		return true
	}
	return parsed.Scheme == "http" && ValidIssuerDiscoveryURL(parsed) && ValidIssuerDiscoveryURL(requestedIssuer) && parsed.Host == requestedIssuer.Host
}

// collectDiscoveryWarnings reports RFC 8414 deviations on the parsed metadata
// document. The list is informational; discover never fails on these.
func collectDiscoveryWarnings(requestedIssuer string, doc IssuerDocument) []string {
	warnings := []string{}
	if doc.Issuer == "" {
		warnings = append(warnings, "issuer field missing from discovery document")
	} else if doc.Issuer != requestedIssuer {
		warnings = append(warnings, fmt.Sprintf("discovery issuer %q does not match requested %q", truncateForMessage(doc.Issuer), requestedIssuer))
	}
	if doc.AuthorizationEndpoint == "" {
		warnings = append(warnings, "authorization_endpoint missing from discovery document")
	}
	if doc.TokenEndpoint == "" {
		warnings = append(warnings, "token_endpoint missing from discovery document")
	}
	if doc.JwksURI == "" {
		warnings = append(warnings, "jwks_uri missing from discovery document")
	}
	for _, member := range doc.dropped {
		switch member {
		case "service_documentation", "op_policy_uri", "op_tos_uri":
			warnings = append(warnings, fmt.Sprintf("%s is not an absolute http(s) URL and was not captured", member))
		default:
			warnings = append(warnings, fmt.Sprintf("%s is not an https URL and was not captured", member))
		}
	}
	if len(doc.raw) > 0 && RetainableIssuerDocument(doc.raw) == nil {
		warnings = append(warnings, "discovery document could not be retained verbatim (size or encoding); typed fields were still captured")
	}
	// Advisory rather than a defect report: RFC 8414 makes the field OPTIONAL,
	// but MCP requires clients to refuse authorization servers that do not
	// advertise PKCE support, so a future change may enforce it. The
	// absent and empty cases read differently because only the wording here
	// can distinguish them — persistence collapses both to an empty array.
	switch {
	case doc.CodeChallengeMethodsSupported == nil:
		warnings = append(warnings, "code_challenge_methods_supported missing from discovery document; the MCP specification requires verifying that the Authorization Server advertises PKCE S256 support, and a future change may enforce this")
	case !slices.Contains(doc.CodeChallengeMethodsSupported, "S256"):
		warnings = append(warnings, "discovery document does not list S256 in code_challenge_methods_supported; the MCP specification requires verifying that the Authorization Server advertises PKCE S256 support, and a future change may enforce this")
	}
	return warnings
}

// maxMessageValueBytes caps an upstream-controlled string quoted in a warning
// or error, so a hostile document cannot pad what is stored and shown.
const maxMessageValueBytes = 200

// truncateForMessage shortens s to maxMessageValueBytes on a rune boundary,
// marking the cut with an ellipsis.
func truncateForMessage(s string) string {
	if len(s) <= maxMessageValueBytes {
		return s
	}
	cut := maxMessageValueBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// pageLimit clamps the user-supplied limit into the documented range and

// Definitive reports a refusal Speakeasy itself made, such as a candidate or
// redirect outside the URL policy or an oversized body.
func (e *IssuerDiscoveryError) Definitive() bool {
	return e.definitive
}

// NewIssuerDiscoveryError reports a discovery failure that happened before
// any response, such as selecting the transport. It is transient under every
// failure rule.
func NewIssuerDiscoveryError(wellKnownURL string, mode IssuerDiscoveryMode, cause error) *IssuerDiscoveryError {
	return &IssuerDiscoveryError{WellKnownURL: wellKnownURL, Status: 0, cause: cause, definitive: false, rule: mode.ProbeFailure, responseStatus: 0}
}

// Raw is the document as the issuer served it, or the merged union when
// discovery combined several.
func (d IssuerDocument) Raw() json.RawMessage {
	return d.raw
}

// UntrustedIssuerDocumentError marks a discovery document that parsed but that
// Speakeasy refuses to adopt or persist over an issuer's stored metadata. It is
// distinct from *IssuerDiscoveryError, which means the document could not be
// fetched or read at all: here the upstream answered, and what it said is the
// problem.
//
// Both map to a 4xx. The upstream is the customer's own authorization server, so
// a document Speakeasy will not act on is a fact about their configuration to
// surface, not a Speakeasy fault to page on.
type UntrustedIssuerDocumentError struct {
	// Reason is the public-safe explanation shown to the administrator.
	Reason string
}

func (e *UntrustedIssuerDocumentError) Error() string { return e.Reason }

// HTTPDoer is the request/response surface shared by Guardian HTTP clients
// and caller-owned transports such as MCP tunnels.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// orEmptySlice turns an omitted array into the persisted "captured; the
// upstream advertises nothing" state, keeping NULL for never-captured rows.
func orEmptySlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
