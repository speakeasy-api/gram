package ratelimit

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// metrics counts store decisions, and requests Check let through without a
// store decision, tagged by limiter name.
type metrics struct {
	decisions  metric.Int64Counter
	unenforced metric.Int64Counter
}

// unenforcedReason is why Check let a request through without a store decision.
type unenforcedReason string

const (
	// unenforcedStoreError is a store outage, which fails open.
	unenforcedStoreError unenforcedReason = "store_error"

	// unenforcedUnattributedCaller is a public request with no usable caller address.
	unenforcedUnattributedCaller unenforcedReason = "unattributed_caller"

	// unenforcedNoKeyFunc is a limiter wired without WithKey.
	unenforcedNoKeyFunc unenforcedReason = "no_key_func"
)

// WithMetrics makes the Limiter emit a decision counter tagged by limiter name
// and outcome. Callers that already record richer (e.g. per-org) metrics can
// omit it.
func WithMetrics(meterProvider metric.MeterProvider) Option {
	return func(l *Limiter) {
		meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/ratelimit")
		decisions, err := meter.Int64Counter(
			"ratelimit.decisions",
			metric.WithDescription("Rate limiter decisions, tagged by limiter name and whether the request was allowed"),
			metric.WithUnit("{decision}"),
		)
		if err != nil {
			// A static instrument name does not fail in practice; if it ever
			// does, run without metrics rather than break rate limiting.
			return
		}
		unenforced, err := meter.Int64Counter(
			"ratelimit.unenforced",
			metric.WithDescription("Requests Check let through without a rate limiter decision, tagged by limiter name and reason"),
			metric.WithUnit("{request}"),
		)
		if err != nil {
			return
		}
		l.metrics = &metrics{decisions: decisions, unenforced: unenforced}
	}
}

func (m *metrics) recordDecision(ctx context.Context, name string, allowed bool) {
	m.decisions.Add(ctx, 1, metric.WithAttributes(
		attribute.String("ratelimit.name", name),
		attribute.Bool("ratelimit.allowed", allowed),
	))
}

func (l *Limiter) recordUnenforced(ctx context.Context, reason unenforcedReason) {
	if l.metrics == nil {
		return
	}
	l.metrics.unenforced.Add(ctx, 1, metric.WithAttributes(
		attribute.String("ratelimit.name", l.name),
		attribute.String("ratelimit.reason", string(reason)),
	))
}
