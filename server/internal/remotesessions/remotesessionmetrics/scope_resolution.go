package remotesessionmetrics

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
)

const (
	meterScopeResolution = "gram.remote_session.scope_resolution"
	meterResourceProbe   = "gram.remote_session.resource_probe.duration"
)

// ScopeSource names the precedence step that produced a login's scope request.
type ScopeSource string

const (
	// ScopeSourceResourcePin: the operator's pin on the protected resource.
	ScopeSourceResourcePin ScopeSource = "resource_pin"

	// ScopeSourceClientScope: the client's stored scope.
	ScopeSourceClientScope ScopeSource = "client_scope"

	// ScopeSourceChallengeScope: the resource's last WWW-Authenticate scope param.
	ScopeSourceChallengeScope ScopeSource = "challenge_scope"

	// ScopeSourceLiveResource: the resource's scopes_supported read during this login.
	ScopeSourceLiveResource ScopeSource = "live_resource"

	// ScopeSourceCachedResource: the resource's scopes_supported from an earlier read.
	ScopeSourceCachedResource ScopeSource = "cached_resource"

	// ScopeSourceIssuerOverride: the operator's override on the issuer, sent verbatim.
	ScopeSourceIssuerOverride ScopeSource = "issuer_override"

	// ScopeSourceIssuerOmitted: the issuer is set to send no scope instead of its catalogue.
	ScopeSourceIssuerOmitted ScopeSource = "issuer_omitted"

	// ScopeSourceIssuerCatalogue: the issuer's whole scopes_supported.
	ScopeSourceIssuerCatalogue ScopeSource = "issuer_catalogue"

	// ScopeSourceNone: nothing named a scope, so none is sent.
	ScopeSourceNone ScopeSource = "none"

	// ScopeSourcePreparationRequest: the scopes an identity chaining
	// preparation request names, recorded when the binding has no server
	// connection to follow or the connection names no grantable scope.
	ScopeSourcePreparationRequest ScopeSource = "preparation_request"

	// ScopeSourceEMABinding: the scopes recorded on an identity chaining
	// binding, which every chained token request uses.
	ScopeSourceEMABinding ScopeSource = "ema_binding"
)

// ScopeResolution counts how logins decide their scope request, by the
// precedence step that won and how the resource's metadata was resolved,
// and times the live probes that ran.
type ScopeResolution struct {
	resolutions   metric.Int64Counter
	probeDuration metric.Float64Histogram
}

func NewScopeResolution(logger *slog.Logger, meterProvider metric.MeterProvider) *ScopeResolution {
	meter := meterProvider.Meter(meterScope)

	resolutions, err := meter.Int64Counter(
		meterScopeResolution,
		metric.WithDescription("Outbound session login scope requests, by the precedence step that produced them and the resource metadata probe outcome."),
		metric.WithUnit("{login}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterScopeResolution), attr.SlogError(err))
	}

	probeDuration, err := meter.Float64Histogram(
		meterResourceProbe,
		metric.WithDescription("Time an outbound session login spent probing its protected resource's metadata, by probe outcome."),
		metric.WithUnit("s"),
		// The login budget is 3s; the upper buckets catch probes that overran it.
		metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2, 3, 5),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterResourceProbe), attr.SlogError(err))
	}

	return &ScopeResolution{resolutions: resolutions, probeDuration: probeDuration}
}

// RecordProbe times one live probe a login waited on.
func (m *ScopeResolution) RecordProbe(ctx context.Context, outcome protectedresource.ProbeOutcome, duration time.Duration) {
	if m == nil || m.probeDuration == nil {
		return
	}
	m.probeDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attr.OAuthResourceProbeOutcome(outcome)))
}

// Record counts one login's scope resolution.
func (m *ScopeResolution) Record(ctx context.Context, source ScopeSource, outcome protectedresource.ProbeOutcome) {
	if m == nil || m.resolutions == nil {
		return
	}
	m.resolutions.Add(ctx, 1, metric.WithAttributes(
		attr.OAuthScopeSource(source),
		attr.OAuthResourceProbeOutcome(outcome),
	))
}
