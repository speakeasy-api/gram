package wellknown

import (
	"context"
	"net/url"
	"strconv"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

// meterIssuerDiscoveryProbe counts issuer discovery probes. Its attributes
// carry no URL or host, so it stays low-cardinality and free of tenant data;
// the info log for a found document carries the host.
const meterIssuerDiscoveryProbe = "gram.oauth.issuer_discovery.probe"

// issuerProbeOutcome is what one probe of a well-known URL established.
type issuerProbeOutcome string

const (
	// issuerProbeFound is a document for the requested issuer, with both an
	// authorization and a token endpoint, that discovery adopted or merged.
	issuerProbeFound issuerProbeOutcome = "found"

	// issuerProbeNothingPublished is a definitive miss under the mode's
	// failure rule, or a document discovery would not adopt: another issuer's,
	// one naming no issuer, or one without both endpoints.
	issuerProbeNothingPublished issuerProbeOutcome = "nothing_published"

	// issuerProbeFailed is a probe that says nothing about what is published,
	// under the mode's failure rule.
	issuerProbeFailed issuerProbeOutcome = "probe_failed"
)

// issuerProbeContribution is what a probe's document did for the discovery
// result, so dependence on a second specification's document can be measured
// apart from the document discovery selected.
type issuerProbeContribution string

const (
	// issuerProbeContributedNothing is a probe that found no usable document.
	issuerProbeContributedNothing issuerProbeContribution = "none"

	// issuerProbePrimary is the document discovery selected. Its URL family
	// is the location the issuer's metadata was found at.
	issuerProbePrimary issuerProbeContribution = "primary"

	// issuerProbeSupplementChanged is a same-issuer document of the other
	// specification whose members the primary lacked, so merging it changed
	// the result.
	issuerProbeSupplementChanged issuerProbeContribution = "supplement_changed"

	// issuerProbeSupplementUnchanged is a same-issuer document of the other
	// specification that added nothing the primary did not already state.
	issuerProbeSupplementUnchanged issuerProbeContribution = "supplement_unchanged"
)

var (
	issuerDiscoveryProbeOnce    sync.Once
	issuerDiscoveryProbeCounter metric.Int64Counter
)

// issuerDiscoveryProbes returns the probe counter, or nil when the meter
// could not create it.
func issuerDiscoveryProbes() metric.Int64Counter {
	issuerDiscoveryProbeOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter("github.com/speakeasy-api/gram/server/internal/oauth/wellknown")
		counter, err := meter.Int64Counter(
			meterIssuerDiscoveryProbe,
			metric.WithDescription("Issuer metadata discovery probes, by caller, mode, well-known URL family, outcome and contribution to the result."),
			metric.WithUnit("{probe}"),
		)
		if err == nil {
			issuerDiscoveryProbeCounter = counter
		}
	})
	return issuerDiscoveryProbeCounter
}

// httpStatusClass buckets an HTTP status for metrics: "2xx", "4xx" and so
// on, or "none" when no response arrived.
func httpStatusClass(status int) string {
	if status <= 0 {
		return "none"
	}
	return strconv.Itoa(status/100) + "xx"
}

// probeOutcome classifies a probe error under the mode's failure rule.
func probeOutcome(err *IssuerDiscoveryError) issuerProbeOutcome {
	if err.Transient() {
		return issuerProbeFailed
	}
	return issuerProbeNothingPublished
}

// recordProbe counts one probe and, when it found the issuer's document,
// logs the probed host at info level so the issuers behind each URL family
// can be looked up.
func (d IssuerDiscoverer) recordProbe(ctx context.Context, probeURL string, family IssuerURLFamily, outcome issuerProbeOutcome, contribution issuerProbeContribution, status int) {
	host := ""
	loopbackHTTP := false
	if u, err := url.Parse(probeURL); err == nil {
		host = u.Host
		loopbackHTTP = u.Scheme == "http"
	}
	statusClass := httpStatusClass(status)

	if counter := issuerDiscoveryProbes(); counter != nil {
		counter.Add(ctx, 1, metric.WithAttributes(
			attr.OAuthIssuerDiscoveryCaller(d.Caller),
			attr.OAuthIssuerDiscoveryMode(d.Mode.Name),
			attr.OAuthIssuerDiscoveryURLFamily(family),
			attr.OAuthIssuerDiscoveryLoopbackHTTP(loopbackHTTP),
			attr.OAuthIssuerDiscoveryOutcome(outcome),
			attr.OAuthIssuerDiscoveryStatusClass(statusClass),
			attr.OAuthIssuerDiscoveryContribution(contribution),
		))
	}

	if outcome != issuerProbeFound || d.Logger == nil {
		return
	}
	d.Logger.InfoContext(ctx, "issuer metadata found",
		attr.SlogOAuthIssuerDiscoveryCaller(d.Caller),
		attr.SlogOAuthIssuerDiscoveryMode(d.Mode.Name),
		attr.SlogOAuthIssuerDiscoveryURLFamily(family),
		attr.SlogOAuthIssuerDiscoveryLoopbackHTTP(loopbackHTTP),
		attr.SlogOAuthIssuerDiscoveryOutcome(outcome),
		attr.SlogOAuthIssuerDiscoveryStatusClass(statusClass),
		attr.SlogOAuthIssuerDiscoveryContribution(contribution),
		attr.SlogServerAddress(host),
	)
}
