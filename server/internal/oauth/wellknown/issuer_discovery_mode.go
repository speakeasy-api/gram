package wellknown

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/guardian"
)

// IssuerURLFamily names one well-known location issuer discovery can probe.
type IssuerURLFamily string

const (
	// IssuerURLRFC8414PathInserted is RFC 8414 §3: oauth-authorization-server
	// inserted between the host and the issuer path. It is the standard
	// location for authorization server metadata.
	IssuerURLRFC8414PathInserted IssuerURLFamily = "rfc8414_path_inserted"

	// IssuerURLOIDCPathInserted is the OpenID-compatible form RFC 8414 §5
	// describes: openid-configuration inserted between the host and the issuer
	// path.
	IssuerURLOIDCPathInserted IssuerURLFamily = "oidc_path_inserted"

	// IssuerURLOIDCAppended is OpenID Connect Discovery 1.0 §4:
	// openid-configuration appended after the issuer path. For an issuer
	// without a path it is the same URL as IssuerURLOIDCPathInserted.
	IssuerURLOIDCAppended IssuerURLFamily = "oidc_appended"

	// IssuerURLOriginRoot is either well-known document at the origin root of
	// an issuer that has a path, a location no specification defines for that
	// issuer. Some gateways and single-page-app catch-alls serve metadata only
	// there.
	IssuerURLOriginRoot IssuerURLFamily = "origin_root"
)

// IssuerMatch is how strictly a discovered document's issuer must match the
// issuer it was requested for.
type IssuerMatch string

const (
	// IssuerMatchExact requires the issuer member to equal the requested
	// issuer byte for byte, as RFC 8414 §3.3 and OpenID Connect Discovery §4.3
	// require. A trailing slash is significant.
	IssuerMatchExact IssuerMatch = "exact"
)

// IssuerProbeFailureRule decides which probe errors mean the probe failed and
// should be retried, rather than that nothing is published at that location.
type IssuerProbeFailureRule string

const (
	// IssuerProbeFailedOnNoResponseServerErrorOrRateLimit treats no response,
	// any 5xx and 429 as a failed probe. Every other status, 408 included, and
	// any refusal or invalid document is a clean "nothing published". It is
	// the remote session issuer rule.
	IssuerProbeFailedOnNoResponseServerErrorOrRateLimit IssuerProbeFailureRule = "no_response_5xx_429"
)

// IssuerSuccessStatus is which HTTP statuses count as a served discovery
// document.
type IssuerSuccessStatus string

const (
	// IssuerSuccessStatusOK accepts only 200 OK.
	IssuerSuccessStatusOK IssuerSuccessStatus = "200"

	// IssuerSuccessStatusAny2xx accepts any 2xx status. RFC 8414 §3.2 names
	// 200 OK; external OAuth issuer validation has always accepted the rest
	// of 2xx as well.
	IssuerSuccessStatusAny2xx IssuerSuccessStatus = "2xx"
)

// accepts reports whether status counts as a served document. An unknown
// rule accepts nothing, so a misconfigured mode refuses every document.
func (s IssuerSuccessStatus) accepts(status int) bool {
	switch s {
	case IssuerSuccessStatusOK:
		return status == http.StatusOK
	case IssuerSuccessStatusAny2xx:
		return status >= http.StatusOK && status < http.StatusMultipleChoices
	default:
		return false
	}
}

// IssuerDiscoveryMode is everything a caller allows issuer discovery to do.
// Every field is set by the caller; nothing falls back to a default.
type IssuerDiscoveryMode struct {
	// Name identifies the mode in telemetry. It must not contain tenant data.
	Name string

	// Families are the well-known locations to probe, in no particular
	// order: discovery always probes them in the order RFC 8414 §3 and
	// OpenID Connect Discovery imply, path forms before the origin root.
	Families []IssuerURLFamily

	// AllowLoopbackHTTP permits plain HTTP to localhost and loopback
	// addresses, for local development and deterministic tests. Every other
	// probe and redirect must use HTTPS.
	AllowLoopbackHTTP bool

	// IssuerMatch is how strictly the document's issuer must match.
	IssuerMatch IssuerMatch

	// ProbeFailure classifies probe errors.
	ProbeFailure IssuerProbeFailureRule

	// SuccessStatus is which HTTP statuses count as a served document.
	SuccessStatus IssuerSuccessStatus

	// RejectQueryAndFragment refuses an issuer with a query or fragment, and
	// a document whose authorization, token or registration endpoint has a
	// fragment, as RFC 8414 §2 requires.
	RejectQueryAndFragment bool

	// CheckEveryResolvedAddress makes the default Guardian client resolve
	// each probe and redirect host before sending the request, and refuse
	// the host if any of its addresses is blocked, not only the one dialed.
	// It has no effect on a caller-supplied Client.
	CheckEveryResolvedAddress bool
}

// MergedIssuerDiscoveryMode is the remote session issuer discovery mode: every
// URL family, merged across RFC 8414 and OpenID Connect documents, with loopback
// HTTP allowed and an exact issuer match.
var MergedIssuerDiscoveryMode = IssuerDiscoveryMode{
	Name: "merged",
	Families: []IssuerURLFamily{
		IssuerURLRFC8414PathInserted,
		IssuerURLOIDCPathInserted,
		IssuerURLOIDCAppended,
		IssuerURLOriginRoot,
	},
	AllowLoopbackHTTP:         true,
	IssuerMatch:               IssuerMatchExact,
	ProbeFailure:              IssuerProbeFailedOnNoResponseServerErrorOrRateLimit,
	SuccessStatus:             IssuerSuccessStatusOK,
	RejectQueryAndFragment:    false,
	CheckEveryResolvedAddress: false,
}

// StrictRFC8414DiscoveryMode checks an external OAuth issuer an admin
// attaches to a toolset: the single RFC 8414 path-inserted document over
// HTTPS, any 2xx status, an exact issuer match, no query or fragment, and
// HTTPS authorization, token and registration endpoints. Every address the
// metadata host and each redirect target resolve to must be allowed.
var StrictRFC8414DiscoveryMode = IssuerDiscoveryMode{
	Name:                      "strict_rfc8414",
	Families:                  []IssuerURLFamily{IssuerURLRFC8414PathInserted},
	AllowLoopbackHTTP:         false,
	IssuerMatch:               IssuerMatchExact,
	ProbeFailure:              IssuerProbeFailedOnNoResponseServerErrorOrRateLimit,
	SuccessStatus:             IssuerSuccessStatusAny2xx,
	RejectQueryAndFragment:    true,
	CheckEveryResolvedAddress: true,
}

// checkIssuerURL applies the mode's issuer shape rules beyond the scheme
// policy.
func (m IssuerDiscoveryMode) checkIssuerURL(raw string, u *url.URL) error {
	if !m.RejectQueryAndFragment {
		return nil
	}
	if u.ForceQuery || u.RawQuery != "" {
		return errors.New("issuer url must not contain a query")
	}
	if u.Fragment != "" || strings.HasSuffix(raw, "#") {
		return errors.New("issuer url must not contain a fragment")
	}
	return nil
}

// checkEndpoints applies the mode's rules to the endpoints Speakeasy sends
// users and tokens to, beyond the checks every document passes. A mode
// without loopback HTTP requires HTTPS for each of them.
func (m IssuerDiscoveryMode) checkEndpoints(doc IssuerDocument) error {
	for _, endpoint := range []struct {
		name string
		raw  string
	}{
		{name: "authorization_endpoint", raw: doc.AuthorizationEndpoint},
		{name: "token_endpoint", raw: doc.TokenEndpoint},
		{name: "registration_endpoint", raw: doc.RegistrationEndpoint},
	} {
		if endpoint.raw == "" {
			continue
		}
		u, err := url.Parse(endpoint.raw)
		if err != nil {
			return fmt.Errorf("invalid %s: %w", endpoint.name, err)
		}
		if !m.AllowLoopbackHTTP && u.Scheme != "https" {
			return fmt.Errorf("invalid %s: must be an absolute HTTPS URL", endpoint.name)
		}
		if m.RejectQueryAndFragment && (u.Fragment != "" || strings.HasSuffix(endpoint.raw, "#")) {
			return fmt.Errorf("invalid %s: must not contain a fragment", endpoint.name)
		}
	}
	return nil
}

// allows reports whether the mode probes family.
func (m IssuerDiscoveryMode) allows(family IssuerURLFamily) bool {
	return slices.Contains(m.Families, family)
}

// allowsURL applies the mode's scheme policy to a probe or redirect target.
func (m IssuerDiscoveryMode) allowsURL(u *url.URL) bool {
	if !ValidIssuerDiscoveryURL(u) {
		return false
	}
	return u.Scheme == "https" || m.AllowLoopbackHTTP
}

// issuerMatches applies the mode's issuer comparison. An unknown rule matches
// nothing, so a misconfigured mode refuses every document.
func (m IssuerDiscoveryMode) issuerMatches(advertised, requested string) bool {
	switch m.IssuerMatch {
	case IssuerMatchExact:
		return advertised == requested
	default:
		return false
	}
}

// IssuerDiscoveryCaller names the code path running discovery, for telemetry.
// Each caller declares its own constant.
type IssuerDiscoveryCaller string

// IssuerDiscoverer runs issuer metadata discovery for one caller under one
// mode.
type IssuerDiscoverer struct {
	// Caller names the code path, for telemetry.
	Caller IssuerDiscoveryCaller

	// Mode is what the caller allows.
	Mode IssuerDiscoveryMode

	// Client carries every request, such as an MCP tunnel or a client with
	// the caller's own budgets. When nil, discovery dials directly through
	// IssuerDiscoveryHTTPClient(Policy, Mode).
	Client HTTPDoer

	// Policy builds the default client when Client is nil.
	Policy *guardian.Policy

	// Logger receives an info record for each probe that found the issuer's
	// document, naming the probed host. Nil records only the metric.
	Logger *slog.Logger
}

// errIssuerDiscoveryNoTransport reports a discoverer given neither a client
// nor a policy to build one from.
var errIssuerDiscoveryNoTransport = errors.New("issuer discovery needs a client or a guardian policy")

// client returns the caller's transport or the Guardian default.
func (d IssuerDiscoverer) client() (HTTPDoer, error) {
	if d.Client != nil {
		return d.Client, nil
	}
	if d.Policy == nil {
		return nil, errIssuerDiscoveryNoTransport
	}
	client := IssuerDiscoveryHTTPClient(d.Policy, d.Mode)
	if d.Mode.CheckEveryResolvedAddress {
		return addressCheckingDoer{policy: d.Policy, next: client}, nil
	}
	return client, nil
}

// addressCheckingDoer refuses a request whose host resolves to any address
// the Guardian policy blocks, before sending it.
type addressCheckingDoer struct {
	policy *guardian.Policy
	next   HTTPDoer
}

func (d addressCheckingDoer) Do(req *http.Request) (*http.Response, error) {
	if _, err := d.policy.ValidateHTTPSURL(req.Context(), req.URL.String()); err != nil {
		return nil, fmt.Errorf("validate issuer discovery url: %w", err)
	}
	resp, err := d.next.Do(req)
	if err != nil {
		return resp, fmt.Errorf("send issuer discovery request: %w", err)
	}
	return resp, nil
}

// issuerDiscoveryMaxRedirects caps a redirect chain at ten requests, the
// net/http default that a custom CheckRedirect otherwise drops.
const issuerDiscoveryMaxRedirects = 10

// errIssuerDiscoveryTooManyRedirects stops a redirect chain at the cap.
var errIssuerDiscoveryTooManyRedirects = fmt.Errorf("issuer discovery stopped after %d redirects", issuerDiscoveryMaxRedirects)

// IssuerDiscoveryHTTPClient is the Guardian client issuer discovery uses when
// the caller has no transport of its own. Redirects must stay inside the
// mode's URL policy.
func IssuerDiscoveryHTTPClient(policy *guardian.Policy, mode IssuerDiscoveryMode) *guardian.HTTPClient {
	client := policy.Client()
	// Guardian owns the transport and its SSRF protections. Keep redirect policy
	// narrow here without changing TLS verification or the transport itself.
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= issuerDiscoveryMaxRedirects {
			return errIssuerDiscoveryTooManyRedirects
		}
		if !mode.allowsURL(req.URL) {
			return errIssuerDiscoveryRedirectRefused
		}
		if mode.CheckEveryResolvedAddress {
			if _, err := policy.ValidateHTTPSURL(req.Context(), req.URL.String()); err != nil {
				return fmt.Errorf("validate issuer discovery redirect: %w", err)
			}
		}
		return nil
	}
	return client
}
