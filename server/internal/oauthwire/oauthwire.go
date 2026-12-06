// Package oauthwire provides shared OAuth wire identifiers, errors, and
// redirect-URI validation for issuer and downstream client flows. It is a
// standard-library-only leaf so consumers can share protocol primitives
// without importing each other.
package oauthwire

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// OAuth identifiers as they appear in requests and authorization-server
// metadata.
const (
	// AuthMethodClientSecretBasic presents the client secret as HTTP Basic
	// credentials (RFC 6749 §2.3.1).
	AuthMethodClientSecretBasic = "client_secret_basic"

	// AuthMethodClientSecretPost presents the client secret in the request
	// body (RFC 6749 §2.3.1).
	AuthMethodClientSecretPost = "client_secret_post"

	// AuthMethodNone is a public client: no credential, with PKCE or
	// refresh-token possession as the integrity proof.
	AuthMethodNone = "none"

	// AuthMethodPrivateKeyJWT authenticates with an RFC 7523 §2.2 assertion
	// signed by a key the client publishes (RFC 7591 §2, OIDC Core §9). The
	// only method here that proves possession of something never sent to
	// the server.
	AuthMethodPrivateKeyJWT = "private_key_jwt"

	// ClientAssertionTypeJWTBearer is RFC 7523 §2.2's client_assertion_type
	// for JWT client authentication.
	ClientAssertionTypeJWTBearer = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" //nolint:gosec // standardized public assertion type identifier, not a credential

	// CodeChallengeMethodS256 is the SHA-256 PKCE transformation method
	// (RFC 7636 §4.2).
	CodeChallengeMethodS256 = "S256"

	// MetadataAuthorizationGrantProfilesSupported names the authorization-server
	// metadata member that advertises supported authorization grant profiles.
	MetadataAuthorizationGrantProfilesSupported = "authorization_grant_profiles_supported"

	// MetadataAuthorizationResponseIssParameterSupported names the
	// authorization-server metadata member that advertises RFC 9207 iss support.
	MetadataAuthorizationResponseIssParameterSupported = "authorization_response_iss_parameter_supported"

	// GrantProfileIDJAG identifies support for identity assertion JWT
	// authorization grants in authorization-server metadata.
	GrantProfileIDJAG = "urn:ietf:params:oauth:grant-profile:id-jag"

	// GrantTypeAuthorizationCode exchanges an authorization code at the token
	// endpoint (RFC 6749 §4.1.3).
	GrantTypeAuthorizationCode = "authorization_code"

	// GrantTypeClientCredentials mints a token for the client itself at the
	// token endpoint (RFC 6749 §4.4.2).
	GrantTypeClientCredentials = "client_credentials"

	// GrantTypeJWTBearer is RFC 7523's JWT authorization grant identifier.
	GrantTypeJWTBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer" //nolint:gosec // standardized public grant identifier, not a credential

	// GrantTypeRefreshToken exchanges a refresh token at the token endpoint
	// (RFC 6749 §6).
	GrantTypeRefreshToken = "refresh_token"

	// GrantTypeTokenExchange is RFC 8693 §2.1's token exchange grant.
	GrantTypeTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange" //nolint:gosec // standardized public grant identifier, not a credential

	// TokenTypeIDToken identifies an OpenID Connect ID token as an RFC 8693
	// subject or issued token (RFC 8693 §3).
	TokenTypeIDToken = "urn:ietf:params:oauth:token-type:id_token" //nolint:gosec // standardized public token type identifier, not a credential

	// TokenTypeJWT identifies a JSON Web Token as an RFC 8693 subject or
	// issued token (RFC 8693 §3).
	TokenTypeJWT = "urn:ietf:params:oauth:token-type:jwt" //nolint:gosec // standardized public token type identifier, not a credential

	// TokenTypeAccessToken identifies an OAuth 2.0 access token as an RFC 8693
	// subject or issued token (RFC 8693 §3).
	TokenTypeAccessToken = "urn:ietf:params:oauth:token-type:access_token" //nolint:gosec // standardized public token type identifier, not a credential

	// TokenTypeIDJAG identifies an identity assertion JWT authorization grant
	// (draft-ietf-oauth-identity-assertion-authz-grant §3).
	TokenTypeIDJAG = "urn:ietf:params:oauth:token-type:id-jag" //nolint:gosec // standardized public token type identifier, not a credential

	// ResponseTypeCode requests an authorization code from the authorization
	// endpoint (RFC 6749 §4.1.1).
	ResponseTypeCode = "code"

	// TokenTypeBearer is the bearer token_type value and Authorization scheme
	// (RFC 6750 §4, §2.1).
	TokenTypeBearer = "Bearer"
)

// Authorization response parameters shared with the requesting client.
const (
	// ParamState binds the authorization response to the client's request
	// (RFC 6749 §4.1.1, §4.1.2).
	ParamState = "state"

	// ParamError identifies an OAuth error response (RFC 6749 §4.1.2.1).
	ParamError = "error"

	// ParamErrorDescription explains an OAuth error (RFC 6749 §4.1.2.1).
	ParamErrorDescription = "error_description"
)

// Client authentication parameters as they appear in a token or revocation
// request body.
const (
	// ParamClientID identifies the client (RFC 6749 §2.3.1).
	ParamClientID = "client_id"

	// ParamClientSecret carries the client secret in the request body (RFC
	// 6749 §2.3.1).
	ParamClientSecret = "client_secret"

	// ParamClientAssertion carries a client authentication assertion (RFC
	// 7521 §4.2).
	ParamClientAssertion = "client_assertion"

	// ParamClientAssertionType names the format of ParamClientAssertion (RFC
	// 7521 §4.2).
	ParamClientAssertionType = "client_assertion_type"
)

// Token request parameters: the grant type, and the parameters of the
// authorization code, refresh token, assertion, and token exchange grants.
const (
	// ParamGrantType selects the token endpoint grant (RFC 6749 §4.1.3).
	ParamGrantType = "grant_type"

	// ParamAssertion carries an RFC 7521 §4.1 authorization grant assertion.
	ParamAssertion = "assertion"

	// ParamSubjectToken carries the token that represents the subject (RFC
	// 8693 §2.1).
	ParamSubjectToken = "subject_token"

	// ParamSubjectTokenType names the format of ParamSubjectToken (RFC 8693
	// §2.1).
	ParamSubjectTokenType = "subject_token_type"

	// ParamRequestedTokenType names the token type the client wants issued
	// (RFC 8693 §2.1).
	ParamRequestedTokenType = "requested_token_type"

	// ParamAudience names the logical target of the requested token (RFC 8693
	// §2.1).
	ParamAudience = "audience"

	// ParamResource names the target resource of the requested token (RFC
	// 8707 §2).
	ParamResource = "resource"

	// ParamScope requests a space-delimited scope set (RFC 6749 §3.3).
	ParamScope = "scope"

	// ParamCode carries the authorization code of an authorization_code grant
	// (RFC 6749 §4.1.3).
	ParamCode = "code"

	// ParamRefreshToken carries the refresh token of a refresh_token grant
	// (RFC 6749 §6).
	ParamRefreshToken = "refresh_token"

	// ParamToken carries the token a revocation request revokes (RFC 7009
	// §2.1).
	ParamToken = "token"

	// ParamTokenTypeHint carries a revocation request's hint about the type
	// of the token it revokes (RFC 7009 §2.1).
	ParamTokenTypeHint = "token_type_hint"
)

// Scope values OpenID Connect reserves (OIDC Core §5.4, §11).
const (
	// ScopeOpenID marks an OpenID Connect request.
	ScopeOpenID = "openid"

	// ScopeProfile requests the default profile claims.
	ScopeProfile = "profile"

	// ScopeEmail requests the email and email_verified claims.
	ScopeEmail = "email"

	// ScopeAddress requests the address claim.
	ScopeAddress = "address"

	// ScopePhone requests the phone_number and phone_number_verified claims.
	ScopePhone = "phone"

	// ScopeOfflineAccess requests a refresh token.
	ScopeOfflineAccess = "offline_access"
)

// IsOIDCReservedScope reports whether scope is one OpenID Connect reserves.
func IsOIDCReservedScope(scope string) bool {
	switch scope {
	case ScopeOpenID, ScopeProfile, ScopeEmail, ScopeAddress, ScopePhone, ScopeOfflineAccess:
		return true
	default:
		return false
	}
}

// Error carries an OAuth wire error: the shared shape used across the
// issuer-gated endpoints (RFC 6749 / RFC 7591 / RFC 7009). The structure is
// identical everywhere — error code plus human-readable description — so
// request validation can return a uniform error and let each handler decide
// how to write it (redirect for /authorize, JSON for /token + /register,
// status 200 for /revoke).
type Error struct {
	Code        string
	Description string

	redirectHostDenied bool
}

// IsRedirectHostDenied distinguishes issuer policy from invalid client metadata.
func (e *Error) IsRedirectHostDenied() bool { return e.redirectHostDenied }

func (e *Error) Error() string { return e.Code + ": " + e.Description }

// ValidateRedirectURI enforces the OAuth 2.1 / RFC 8252 redirect-URI scheme
// rules:
//
//   - https://... for web + confidential clients.
//   - http://... only when the host is a loopback literal (127.0.0.1, ::1,
//     localhost) per RFC 8252 §7.3.
//   - custom-scheme://... for native apps. RFC 8252 §7.1 recommends
//     reverse-DNS form (com.example.app) to make collisions between
//     independent apps unlikely, but that is NOT enforced here: any scheme
//     outside the blocklist below is accepted, dotted or not. See AIS-434.
//
// Dangerous schemes (javascript:, data:, vbscript:, file:, blob:, etc.)
// are rejected unconditionally — they would let a registered redirect_uri
// turn the AS's 302 Location into an XSS or local-file fetch vector.
func ValidateRedirectURI(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return &Error{redirectHostDenied: false, Code: "invalid_redirect_uri", Description: "redirect_uri must be an absolute URL"}
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "https":
		if parsed.Host == "" {
			return &Error{redirectHostDenied: false, Code: "invalid_redirect_uri", Description: "redirect_uri must include a host"}
		}
		if IsCaptureHost(parsed.Hostname()) {
			return &Error{Code: "invalid_redirect_uri", Description: "redirect_uri host is not permitted", redirectHostDenied: false}
		}
		return nil
	case "http":
		// RFC 8252 §7.3 loopback hosts only. parsed.Hostname() strips any
		// :port suffix.
		host := strings.ToLower(parsed.Hostname())
		switch host {
		case "127.0.0.1", "::1", "localhost":
			return nil
		default:
			return &Error{redirectHostDenied: false, Code: "invalid_redirect_uri", Description: "http redirect_uri is only allowed for loopback hosts (127.0.0.1, ::1, localhost)"}
		}
	default:
		// Native-app custom scheme. Only the well-known dangerous schemes
		// are rejected. The RFC 8252 §7.1 reverse-DNS recommendation is
		// deliberately not enforced (AIS-434): adding it would change which
		// already-registered clients validate, so it is tracked separately
		// rather than folded into an unrelated change.
		switch scheme {
		case "javascript", "data", "vbscript", "file", "blob", "view-source":
			return &Error{redirectHostDenied: false, Code: "invalid_redirect_uri", Description: fmt.Sprintf("redirect_uri scheme %q is not permitted", scheme)}
		}
		return nil
	}
}

// captureHostSuffixes are public request-capture services. Their only use as
// an OAuth redirect_uri is to collect another person's authorization code, so
// a client may not register one or be sent to one.
var captureHostSuffixes = []string{
	"webhook.site",
	"oastify.com",
	"burpcollaborator.net",
	"interact.sh",
	"oast.fun",
	"oast.live",
	"oast.me",
	"oast.online",
	"oast.pro",
	"oast.site",
	"pipedream.net",
	"requestbin.com",
	"requestbin.net",
	"requestcatcher.com",
}

// extraCaptureHosts holds the host suffixes SetExtraCaptureHosts adds to
// captureHostSuffixes. It is set once at startup and read on every check.
var extraCaptureHosts atomic.Pointer[[]string]

// SetExtraCaptureHosts replaces the hosts added to the built-in capture host
// list and returns them normalized. An invalid entry changes nothing.
func SetExtraCaptureHosts(hosts []string) ([]string, error) {
	normalized := make([]string, 0, len(hosts))
	for _, raw := range hosts {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		host, err := normalizeCaptureHost(raw)
		if err != nil {
			return nil, err
		}
		normalized = append(normalized, host)
	}

	if len(normalized) == 0 {
		extraCaptureHosts.Store(nil)
		return nil, nil
	}
	stored := slices.Clone(normalized)
	extraCaptureHosts.Store(&stored)
	return normalized, nil
}

// normalizeCaptureHost accepts a hostname already in the form IsCaptureHost
// compares against: lowercase, no wildcard or trailing dot. The registration
// profile refuses any input that lookup mapping would rewrite, enforces DNS
// label and name lengths, and refuses empty labels and non-LDH characters, so
// a configured entry cannot canonicalize differently from the host it names.
func normalizeCaptureHost(raw string) (string, error) {
	ascii, err := idna.Registration.ToASCII(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("capture host %q must be a lowercase hostname, without a scheme, path, port or wildcard: %w", raw, err)
	}
	labels := strings.Split(ascii, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("capture host %q must contain a dot", raw)
	}
	// A URL parser reads a host whose last label is a number as an IPv4
	// literal (WHATWG "ends in a number": decimal, or hex with a 0x prefix).
	// Suffix matching would mangle it.
	if last := labels[len(labels)-1]; strings.Trim(last, "0123456789") == "" ||
		(strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == "") {
		return "", fmt.Errorf("capture host %q is an IP address, not a hostname", raw)
	}
	if suffix, icann := publicsuffix.PublicSuffix(ascii); icann && suffix == ascii {
		return "", fmt.Errorf("capture host %q is a public suffix", raw)
	}
	return ascii, nil
}

// browserHostProfile maps a host the way a WHATWG URL parser does before it
// resolves it: UTS #46 non-transitional mapping without the STD3 character
// rules or hyphen checks. idna.Lookup enforces STD3, so it fails on hosts a
// browser still resolves, such as one with an underscore label, and the raw
// spelling would then miss a configured IDN or a lookalike of a listed host.
var browserHostProfile = idna.New(
	idna.MapForLookup(),
	idna.BidiRule(),
	idna.CheckJoiners(true),
	idna.CheckHyphens(false),
	idna.StrictDomainName(false),
	idna.Transitional(false),
)

// IsCaptureHost reports whether host is, or is a subdomain of, a public
// request-capture service: one on the built-in list or one added by
// SetExtraCaptureHosts. The host is first mapped to the ASCII form a
// browser resolves (UTS #46 lookup mapping: width folding, case folding,
// ideographic full stops), so a lookalike spelling of a listed host is
// classified the same as the host it reaches.
func IsCaptureHost(host string) bool {
	if ascii, err := browserHostProfile.ToASCII(host); err == nil {
		host = ascii
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if hasCaptureHostSuffix(host, captureHostSuffixes) {
		return true
	}
	if extra := extraCaptureHosts.Load(); extra != nil {
		return hasCaptureHostSuffix(host, *extra)
	}
	return false
}

func hasCaptureHostSuffix(host string, suffixes []string) bool {
	for _, suffix := range suffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// IsCaptureRedirectURI reports whether raw is an http or https redirect URI
// whose host is a public request-capture service. It applies only the capture-host rule, so it
// can recheck a stored redirect URI without refusing one that predates other
// ValidateRedirectURI rules.
func IsCaptureRedirectURI(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	// A native-app custom scheme goes to the app's handler, not to the host in
	// its authority, so only http and https callbacks can reach a capture host.
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return IsCaptureHost(parsed.Hostname())
	default:
		return false
	}
}

// ParseLoopbackHTTPURL parses raw and verifies it is an absolute HTTP or HTTPS
// URL targeting a loopback host (127.0.0.1, ::1, or localhost), with no
// userinfo, fragment, or opaque form, and a valid port when specified.
func ParseLoopbackHTTPURL(raw string) (*url.URL, error) {
	uri, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse callback url: %w", err)
	}
	if uri.User != nil || uri.Fragment != "" || uri.Opaque != "" {
		return nil, fmt.Errorf("callback url must not include credentials, fragments, or opaque parts")
	}
	if uri.Scheme != "http" && uri.Scheme != "https" {
		return nil, fmt.Errorf("callback url scheme must be http or https")
	}
	switch strings.ToLower(uri.Hostname()) {
	case "127.0.0.1", "::1", "localhost":
	default:
		return nil, fmt.Errorf("callback url host must be 127.0.0.1, ::1, or localhost")
	}
	if rawPort := uri.Port(); rawPort != "" {
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("callback url port must be between 1 and 65535")
		}
	}
	return uri, nil
}

// MayAutoRedirectBeforeAuthentication permits automatic error callbacks only
// to HTTP(S) loopback destinations. Registration alone does not establish trust:
// DCR and CIMD clients can supply attacker-controlled callbacks (RFC 9700 §4.11.2).
// Callers must first resolve the client and match its registered redirect URIs;
// this predicate does not relax registration matching or port restrictions.
func MayAutoRedirectBeforeAuthentication(raw string) bool {
	_, err := ParseLoopbackHTTPURL(raw)
	return err == nil
}

// ResourceIndicatorsFrom extracts every RFC 8707 `resource` parameter from a
// query string or form body, in submission order. RFC 8707 §2 permits repeating
// the parameter to request a token usable at several resources, so reading only
// the first value would leave the rest unvalidated.
//
// The returned slice distinguishes the three cases that matter: empty when the
// parameter was absent, which is permitted; a single element for the ordinary
// request; and one element per submission when repeated. An explicitly empty
// `resource=` arrives as a one-element slice holding the empty string, which is
// a malformed value rather than an omission — the RFC requires an absolute URI —
// and is rejected as such by ValidateResourceIndicators.
func ResourceIndicatorsFrom(values url.Values) []string {
	return values["resource"]
}

// ValidateResourceIndicators checks every submitted RFC 8707 `resource` against
// canonical, the resource identifier for the address the request arrived on. No
// resources at all is accepted: RFC 8707 §2 leaves demanding the parameter to
// the authorization server's discretion, and clients predating MCP 2026-07-28 do
// not send one.
//
// Every value must match. This surface mints a token audienced to exactly one
// endpoint, so it cannot honour a request naming any other resource, and
// accepting a matching value alongside a mismatched one would confirm a binding
// that was never made.
//
// Comparison is byte equality. MCP 2026-07-28 asks implementations to accept
// uppercase scheme and host components for robustness; this surface
// deliberately declines, holding `resource` to the simple string comparison
// (RFC 3986 §6.2.1) that RFC 9207 §2.4 mandates for `iss`. The two identifiers
// are minted from one base URL and published in the same metadata documents,
// so a client echoing the value it read back matches on the first attempt.
//
// canonical is address-specific — one MCP server is reachable under several
// identifiers (custom domain or platform origin, each under two route bases).
// Callers must derive it from the request being validated, never from a stored
// or global URL.
func ValidateResourceIndicators(resources []string, canonical string) error {
	for _, resource := range resources {
		if resource != canonical {
			// The submitted value is deliberately not echoed: on the authorize
			// leg this description is carried in a redirect the client renders.
			// The expected value is already public in the protected-resource
			// metadata.
			return &Error{redirectHostDenied: false, Code: "invalid_target", Description: fmt.Sprintf("resource does not identify this MCP server (expected %q)", canonical)}
		}
	}
	return nil
}
