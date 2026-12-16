package wellknown

import (
	"context"
	"errors"
	"fmt"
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
// The callers that share this discoverer classify differently, and each keeps
// its own rule.
type IssuerProbeFailureRule string

const (
	// IssuerProbeFailedOnNoResponseServerErrorOrRateLimit treats no response,
	// any 5xx and 429 as a failed probe. Every other status, 408 included, and
	// any refusal or invalid document is a clean "nothing published". It is
	// the remote session issuer rule.
	IssuerProbeFailedOnNoResponseServerErrorOrRateLimit IssuerProbeFailureRule = "no_response_5xx_429"

	// IssuerProbeFailedUnlessRefusedOrClientError treats only Speakeasy's own
	// refusal, an invalid document, and a 4xx other than 408 and 429 as
	// "nothing published". Everything else, including a body that could not
	// be read, failed the probe. It is the federated sign-in rule.
	IssuerProbeFailedUnlessRefusedOrClientError IssuerProbeFailureRule = "unless_refused_or_4xx_except_408_429"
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

// FederatedOIDCDiscoveryMode is federated sign-in's mode: the single OpenID
// Connect Discovery document appended to the issuer, with loopback HTTP
// allowed and an exact issuer match.
var FederatedOIDCDiscoveryMode = IssuerDiscoveryMode{
	Name:              "federated_oidc",
	Families:          []IssuerURLFamily{IssuerURLOIDCAppended},
	AllowLoopbackHTTP: true,
	IssuerMatch:       IssuerMatchExact,
	ProbeFailure:      IssuerProbeFailedUnlessRefusedOrClientError,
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

// Fetch probes the one well-known URL of family for issuerURL and returns the
// parsed document. Callers that need exactly one document, such as federated
// sign-in, use it instead of Discover. The URL is derived from the issuer and
// family by the same rules Discover follows, so a caller cannot probe a
// location the mode does not allow. A family that is not exactly one URL for
// this issuer, such as origin_root, is refused. A document that does not name
// issuerURL under the mode's issuer match, or lacks an authorization or token
// endpoint, is a definitive miss: nothing usable is published there.
func (d IssuerDiscoverer) Fetch(ctx context.Context, issuerURL string, family IssuerURLFamily) (IssuerDocument, *IssuerDiscoveryError) {
	refuse := func(cause error) *IssuerDiscoveryError {
		return &IssuerDiscoveryError{WellKnownURL: "", Status: 0, cause: cause, definitive: true, rule: d.Mode.ProbeFailure, responseStatus: 0}
	}
	if !d.Mode.allows(family) {
		return IssuerDocument{}, refuse(fmt.Errorf("issuer discovery mode %q does not probe %s", d.Mode.Name, family))
	}
	single := d.Mode
	single.Families = []IssuerURLFamily{family}
	candidates, err := issuerProbeCandidates(issuerURL, single)
	if err != nil {
		return IssuerDocument{}, refuse(fmt.Errorf("compute well-known url: %w", err))
	}
	if len(candidates) != 1 {
		return IssuerDocument{}, refuse(fmt.Errorf("issuer has %d %s locations; fetch needs exactly one", len(candidates), family))
	}
	wellKnownURL := candidates[0].url

	client, err := d.client()
	if err != nil {
		return IssuerDocument{}, &IssuerDiscoveryError{WellKnownURL: wellKnownURL, Status: 0, cause: err, definitive: true, rule: d.Mode.ProbeFailure, responseStatus: 0}
	}
	doc, fetchErr := fetchIssuerDocument(ctx, client, d.Mode, wellKnownURL)
	if fetchErr != nil {
		d.recordProbe(ctx, wellKnownURL, family, probeOutcome(fetchErr), issuerProbeContributedNothing, fetchErr.telemetryStatus())
		return IssuerDocument{}, fetchErr
	}
	if doc.Issuer == "" || !d.Mode.issuerMatches(doc.Issuer, issuerURL) || doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
		d.recordProbe(ctx, wellKnownURL, family, issuerProbeNothingPublished, issuerProbeContributedNothing, http.StatusOK)
		return IssuerDocument{}, &IssuerDiscoveryError{
			WellKnownURL:   wellKnownURL,
			Status:         http.StatusOK,
			cause:          fmt.Errorf("%w: document does not describe issuer %q with authorization and token endpoints", ErrInvalidIssuerDocument, issuerURL),
			definitive:     true,
			rule:           d.Mode.ProbeFailure,
			responseStatus: 0,
		}
	}
	d.recordProbe(ctx, wellKnownURL, family, issuerProbeFound, issuerProbePrimary, http.StatusOK)
	return doc, nil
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
