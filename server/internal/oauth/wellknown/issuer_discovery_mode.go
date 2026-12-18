package wellknown

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"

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
	AllowLoopbackHTTP: true,
	IssuerMatch:       IssuerMatchExact,
	ProbeFailure:      IssuerProbeFailedOnNoResponseServerErrorOrRateLimit,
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
	return IssuerDiscoveryHTTPClient(d.Policy, d.Mode), nil
}

// IssuerDiscoveryHTTPClient is the Guardian client issuer discovery uses when
// the caller has no transport of its own. Redirects must stay inside the
// mode's URL policy.
func IssuerDiscoveryHTTPClient(policy *guardian.Policy, mode IssuerDiscoveryMode) *guardian.HTTPClient {
	client := policy.Client()
	// Guardian owns the transport and its SSRF protections. Keep redirect policy
	// narrow here without changing TLS verification or the transport itself.
	client.CheckRedirect = func(req *http.Request, _ []*http.Request) error {
		if !mode.allowsURL(req.URL) {
			return errIssuerDiscoveryRedirectRefused
		}
		return nil
	}
	return client
}
