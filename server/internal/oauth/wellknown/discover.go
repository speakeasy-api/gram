package wellknown

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/urls"
)

const (
	// discoverProtectedResourceTimeout bounds the total time spent probing an
	// upstream resource server for RFC 9728 metadata so a slow upstream cannot
	// tie up a synchronous management API request.
	discoverProtectedResourceTimeout = 10 * time.Second

	// discoverProtectedResourceMaxBodyBytes caps how many response bytes are
	// read when decoding an upstream metadata document. Real-world documents
	// are well under this; the cap exists to bound allocations on a hostile
	// target. Bodies exceeding the cap will fail JSON decode and bucket as a
	// "malformed" failure. Set to 1MiB.
	discoverProtectedResourceMaxBodyBytes = 1 << 20
)

// DiscoveryMaxRedirects caps how many redirects one metadata probe follows.
// It matches the net/http default, which real metadata hosts stay well under.
const DiscoveryMaxRedirects = 10

// DiscoveryCodeTimeout is the ProtectedResourceDiscoveryError code for a probe
// whose deadline expired during the probe, before or while reading the response.
const DiscoveryCodeTimeout = "timeout"

// errReadProbeBody marks a probe failure that happened while consuming the
// response body of a 200 OK upstream. It exists so Code() can distinguish a
// connection that died mid-response (transport_error) from a body that was
// fully delivered but did not decode (malformed). Private — callers branch on
// Code(), not on the cause chain.
var errReadProbeBody = errors.New("read probe body")

// ProtectedResourceDiscoveryError carries the probe URL and optional upstream
// HTTP status alongside the wrapped cause, so callers can compose a typed
// failure code and a user-facing message describing what went wrong. Status is
// zero when no HTTP response was received (transport error, host blocked,
// timeout, malformed probe URL).
type ProtectedResourceDiscoveryError struct {
	ProbeURL string
	Status   int
	cause    error
	// earlierFault is set when an earlier probe failed with something other
	// than 404, so a final 404 alone does not establish absence.
	earlierFault bool
}

// Absent reports that every probe returned 404: the resource advertises no
// metadata. Code reports only the final probe, which may be a 404 after an
// earlier probe failed for another reason.
func (e *ProtectedResourceDiscoveryError) Absent() bool {
	return e.Code() == "not_found" && !e.earlierFault
}

func (e *ProtectedResourceDiscoveryError) Error() string {
	// The wrapped cause may contain a transport URL, including credentials.
	return e.UserMessage()
}

func (e *ProtectedResourceDiscoveryError) Unwrap() error { return e.cause }

// Code returns a short, machine-readable string identifying the failure mode.
// Dashboards and SDK callers branch on this; the vocabulary is intentionally
// string-typed (not an enum) so adding new codes does not require a SDK bump.
//
// Current vocabulary:
//
//   - "invalid_url"       — the supplied resource URL could not be parsed, was
//     missing a host, carried userinfo, or did not use https (plain http is
//     accepted only for loopback hosts). No probe was attempted.
//   - "host_blocked"      — the upstream host failed guardian.Policy
//     validation (private network, blocked CIDR, DNS rebinding).
//   - "timeout"           — the probe deadline expired before a response was
//     received.
//   - "transport_error"   — connection / TLS / generic transport failure
//     with no HTTP response, or a 200 OK whose body could not be read to
//     completion.
//   - "not_found"         — the upstream returned 404 at the well-known path.
//     The expected outcome for resource servers without OAuth.
//   - "http_error"        — any other non-2xx HTTP status.
//   - "malformed"         — 200 OK but the body was not valid JSON or could
//     not be decoded into the RFC 9728 shape.
func (e *ProtectedResourceDiscoveryError) Code() string {
	switch {
	case errors.Is(e.cause, guardian.ErrBlockedIP), errors.Is(e.cause, guardian.ErrBadHost):
		return "host_blocked"
	case errors.Is(e.cause, context.DeadlineExceeded):
		return DiscoveryCodeTimeout
	case e.ProbeURL == "":
		return "invalid_url"
	case e.Status == http.StatusNotFound:
		return "not_found"
	case errors.Is(e.cause, errReadProbeBody):
		// Reached the upstream and got 200 OK, but the body never finished
		// arriving — classify as transport, not malformed.
		return "transport_error"
	case e.Status == http.StatusOK:
		return "malformed"
	case e.Status >= 400:
		return "http_error"
	default:
		if netErr, ok := errors.AsType[net.Error](e.cause); ok && netErr.Timeout() {
			return DiscoveryCodeTimeout
		}
		return "transport_error"
	}
}

// UserMessage returns a public-facing summary suitable for surfacing in the
// dashboard. Callers should render it verbatim — it intentionally names the
// probed URL (without credentials, query, or fragment) and HTTP status.
func (e *ProtectedResourceDiscoveryError) UserMessage() string {
	probeURL := urls.DiagnosticURL(e.ProbeURL)
	switch e.Code() {
	case "invalid_url":
		return "Could not compute OAuth protected resource metadata URL for the remote MCP server"
	case "host_blocked":
		return "Host is not allowed by network policy"
	case DiscoveryCodeTimeout:
		return fmt.Sprintf("Timed out probing OAuth protected resource metadata at %s", probeURL)
	case "not_found":
		return fmt.Sprintf("OAuth protected resource metadata not advertised at %s", probeURL)
	case "malformed":
		return fmt.Sprintf("OAuth protected resource metadata at %s was not a valid RFC 9728 document", probeURL)
	case "http_error":
		return fmt.Sprintf("Unexpected HTTP %d from %s", e.Status, probeURL)
	default:
		if _, ok := errors.AsType[*tls.CertificateVerificationError](e.cause); ok {
			return fmt.Sprintf("TLS certificate verification failed probing %s", probeURL)
		}
		if _, ok := errors.AsType[*tls.RecordHeaderError](e.cause); ok {
			return fmt.Sprintf("TLS handshake failed probing %s", probeURL)
		}
		return fmt.Sprintf("Could not reach OAuth protected resource metadata at %s", probeURL)
	}
}

// DiscoverProtectedResourceMetadata fetches and decodes an RFC 9728
// .well-known/oauth-protected-resource document advertised by a remote
// resource server. The probe runs through the supplied [guardian.Policy] so
// SSRF blocklists, DNS rebinding checks, and OTel instrumentation all apply.
//
// On any failure, returns a *[ProtectedResourceDiscoveryError] carrying the
// probed URL plus enough context to render a typed code and message.
//
// Redirects are followed only to https URLs without userinfo whose host the
// policy accepts, up to [DiscoveryMaxRedirects] hops.
//
// The document may come from the origin-style fallback, so callers using its
// contents must check ValidForResource.
func DiscoverProtectedResourceMetadata(ctx context.Context, policy *guardian.Policy, resourceURL string) (OAuthProtectedResourceMetadata, []string, error) {
	return DiscoverProtectedResourceMetadataWithClient(ctx, policy.Client(
		guardian.WithInternalCatalog(),
		guardian.WithCheckRedirect(policy.HTTPSRedirectPolicy(DiscoveryMaxRedirects, guardian.WithInternalCatalog())),
	), resourceURL)
}

// DiscoverProtectedResourceMetadataWithClient is
// [DiscoverProtectedResourceMetadata] over a client the caller owns, such as
// one with its own request and byte budget. The client must enforce the
// outbound network policy and its own redirect rules on every request.
//
// RFC 9728 §3.1 derives the well-known URL from the resource identifier,
// inserting the well-known path before the resource path. For diagnostics,
// this helper also tries an origin-style fallback after any path-style failure.
// A fallback document is not necessarily valid for the requested resource:
// callers using its contents must check ValidForResource. The whole sequence
// shares a single
// discoverProtectedResourceTimeout budget.
func DiscoverProtectedResourceMetadataWithClient(ctx context.Context, client HTTPDoer, resourceURL string) (OAuthProtectedResourceMetadata, []string, error) {
	candidates, err := protectedResourceProbeCandidates(resourceURL)
	if err != nil {
		return OAuthProtectedResourceMetadata{}, nil, &ProtectedResourceDiscoveryError{
			ProbeURL:     "",
			Status:       0,
			cause:        fmt.Errorf("compute probe url: %w", err),
			earlierFault: false,
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, discoverProtectedResourceTimeout)
	defer cancel()

	var lastErr *ProtectedResourceDiscoveryError
	earlierFault := false
	for _, probeURL := range candidates {
		doc, attemptErr := attemptProtectedResourceProbe(reqCtx, client, probeURL)
		if attemptErr == nil {
			doc, displayWarnings := sanitizeDisplayMetadata(doc)
			return doc, append(collectProtectedResourceWarnings(resourceURL, doc), displayWarnings...), nil
		}

		// Non-final candidates are speculative; only the final candidate's
		// error survives the loop, so a genuine fault at the canonical
		// origin-style URL is never masked by a fallback probe.
		if lastErr != nil && lastErr.Code() != "not_found" {
			earlierFault = true
		}
		lastErr = attemptErr
	}
	if lastErr != nil {
		lastErr.earlierFault = earlierFault
	}

	return OAuthProtectedResourceMetadata{}, nil, lastErr
}

// attemptProtectedResourceProbe issues a single GET against probeURL and
// returns either the decoded metadata or a typed error annotated with the
// upstream URL and status. The caller is responsible for the timeout context
// and for any retry/fallback logic; this helper does one HTTP round trip.
func attemptProtectedResourceProbe(ctx context.Context, client HTTPDoer, probeURL string) (OAuthProtectedResourceMetadata, *ProtectedResourceDiscoveryError) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return OAuthProtectedResourceMetadata{}, &ProtectedResourceDiscoveryError{
			ProbeURL:     probeURL,
			Status:       0,
			cause:        fmt.Errorf("build probe request: %w", err),
			earlierFault: false,
		}
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return OAuthProtectedResourceMetadata{}, &ProtectedResourceDiscoveryError{
			ProbeURL:     probeURL,
			Status:       0,
			cause:        fmt.Errorf("fetch probe document: %w", err),
			earlierFault: false,
		}
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		return OAuthProtectedResourceMetadata{}, &ProtectedResourceDiscoveryError{
			ProbeURL:     probeURL,
			Status:       resp.StatusCode,
			cause:        fmt.Errorf("probe returned status %d", resp.StatusCode),
			earlierFault: false,
		}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, discoverProtectedResourceMaxBodyBytes+1))
	if err != nil {
		return OAuthProtectedResourceMetadata{}, &ProtectedResourceDiscoveryError{
			ProbeURL:     probeURL,
			Status:       resp.StatusCode,
			cause:        fmt.Errorf("%w: %w", errReadProbeBody, err),
			earlierFault: false,
		}
	}
	if len(body) > discoverProtectedResourceMaxBodyBytes {
		return OAuthProtectedResourceMetadata{}, &ProtectedResourceDiscoveryError{
			ProbeURL:     probeURL,
			Status:       resp.StatusCode,
			cause:        fmt.Errorf("probe document exceeds %d bytes", discoverProtectedResourceMaxBodyBytes),
			earlierFault: false,
		}
	}

	var doc OAuthProtectedResourceMetadata
	if err := json.Unmarshal(body, &doc); err != nil {
		return OAuthProtectedResourceMetadata{}, &ProtectedResourceDiscoveryError{
			ProbeURL:     probeURL,
			Status:       resp.StatusCode,
			cause:        fmt.Errorf("decode probe document: %w", err),
			earlierFault: false,
		}
	}
	doc.Raw = json.RawMessage(body)
	doc.MetadataURL = probeURL

	return doc, nil
}

// protectedResourceProbeCandidates returns the ordered list of RFC 9728
// well-known URLs to probe for a given resource URL.
//
// The first candidate is the RFC 9728 §3.1 location; the optional second
// candidate is a speculative origin fallback retained for diagnostics.
func protectedResourceProbeCandidates(resourceURL string) ([]string, error) {
	u, err := url.Parse(resourceURL)
	if err != nil {
		return nil, fmt.Errorf("parse resource url: %w", err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("resource url must include a host")
	}
	if u.User != nil {
		return nil, fmt.Errorf("resource url must not contain userinfo")
	}
	// Plain HTTP is accepted only for explicit loopback hosts, which the
	// default policy refuses at dial time; it serves local development.
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return nil, fmt.Errorf("resource url must use https")
	}

	originStyle := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: OAuthProtectedResourcePath}).String()

	// Only a slash immediately following the host is removed (§3.1).
	// Preserve path suffixes, escaped path bytes, and the query component.
	path := u.EscapedPath()
	if path == "/" {
		path = ""
	}
	pathStyle := originStyle + path
	if u.RawQuery != "" || u.ForceQuery {
		pathStyle += "?" + u.RawQuery
	}
	if pathStyle == originStyle {
		return []string{originStyle}, nil
	}

	return []string{pathStyle, originStyle}, nil
}

// isLoopbackHost reports whether host is localhost or a loopback IP literal.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// collectProtectedResourceWarnings reports RFC 9728 deviations on the parsed
// metadata document. Warnings are informational; discovery never fails on
// these — the caller still receives a "metadata available" result so the
// dashboard can render whichever fields the upstream did supply.
func collectProtectedResourceWarnings(requestedResource string, doc OAuthProtectedResourceMetadata) []string {
	warnings := []string{}
	if doc.Resource == "" {
		warnings = append(warnings, "resource field missing from protected resource metadata")
	} else if !resourceURLsEquivalent(doc.Resource, requestedResource) {
		warnings = append(warnings, fmt.Sprintf("protected resource metadata resource %q does not match requested %q", doc.Resource, requestedResource))
	}
	if len(doc.AuthorizationServers) == 0 {
		warnings = append(warnings, "authorization_servers missing or empty in protected resource metadata")
	}
	return warnings
}

// sanitizeDisplayMetadata clears display members unsafe to render: links
// that are not absolute http(s) URLs, and names that are over-long or carry
// control or bidi-format characters. Each drop adds a warning.
func sanitizeDisplayMetadata(doc OAuthProtectedResourceMetadata) (OAuthProtectedResourceMetadata, []string) {
	var warnings []string
	for _, member := range []struct {
		name  string
		value *string
	}{
		{name: "resource_documentation", value: &doc.ResourceDocumentation},
		{name: "resource_policy_uri", value: &doc.ResourcePolicyURI},
		{name: "resource_tos_uri", value: &doc.ResourceTosURI},
	} {
		if *member.value == "" || urls.IsAbsoluteHTTP(*member.value) {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("%s in protected resource metadata is not an absolute http(s) URL and was ignored", member.name))
		*member.value = ""
	}
	// Control characters are judged before trimming so none slip out as
	// whitespace; the length bound applies to what would be stored.
	switch {
	case strings.ContainsFunc(doc.ResourceName, unsafeDisplayRune):
		warnings = append(warnings, "resource_name in protected resource metadata contains control or bidi characters and was ignored")
		doc.ResourceName = ""
	case utf8.RuneCountInString(strings.TrimSpace(doc.ResourceName)) > maxResourceNameRunes:
		warnings = append(warnings, fmt.Sprintf("resource_name in protected resource metadata exceeds %d characters and was ignored", maxResourceNameRunes))
		doc.ResourceName = ""
	default:
		doc.ResourceName = strings.TrimSpace(doc.ResourceName)
	}
	return doc, warnings
}

// maxResourceNameRunes bounds a third-party resource_name before it is stored
// as an issuer name.
const maxResourceNameRunes = 128

// unsafeDisplayRune reports control characters and the Unicode bidi format
// characters that could reorder a card label to impersonate another provider.
func unsafeDisplayRune(r rune) bool {
	return unicode.IsControl(r) || r == 0x061C || r == 0x200E || r == 0x200F || (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

// resourceURLsEquivalent compares two resource URLs for RFC 9728 §3.3
// equivalence purposes, treating trailing slashes as insignificant. We don't
// canonicalise scheme case or host case because real upstreams already do; the
// trailing slash is the common deviation worth tolerating without a warning.
func resourceURLsEquivalent(a, b string) bool {
	au, aerr := url.Parse(a)
	bu, berr := url.Parse(b)
	if aerr != nil || berr != nil {
		return a == b
	}
	au.Path = strings.TrimSuffix(au.Path, "/")
	bu.Path = strings.TrimSuffix(bu.Path, "/")
	return au.String() == bu.String()
}
