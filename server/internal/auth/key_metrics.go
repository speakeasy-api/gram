package auth

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

const (
	// meterAPIKeyAuthenticated counts admitted API keys by shape. It shows
	// how much legacy traffic is left, nothing more: a key that is rarely used
	// can still be valid when this shows no legacy logins. Before removing the
	// legacy path or the optional checksum group in APIKeyPattern, confirm
	// from the database that no live legacy key remains.
	meterAPIKeyAuthenticated = "auth.api_key.authenticated" //nolint:gosec // G101: a metric name, not a credential
	// meterAPIKeyChecksumMismatches counts keys refused before the lookup
	// because their checksum was wrong.
	meterAPIKeyChecksumMismatches = "auth.api_key.checksum_mismatches" //nolint:gosec // G101: a metric name, not a credential
)

type apiKeyInstruments struct {
	authenticated      metric.Int64Counter
	checksumMismatches metric.Int64Counter
}

var (
	apiKeyInstrumentsOnce sync.Once
	apiKeyMeters          apiKeyInstruments
)

func loadAPIKeyInstruments() apiKeyInstruments {
	apiKeyInstrumentsOnce.Do(func() {
		apiKeyMeters = newAPIKeyInstruments(otel.GetMeterProvider().Meter("github.com/speakeasy-api/gram/server/internal/auth"))
	})
	return apiKeyMeters
}

func newAPIKeyInstruments(meter metric.Meter) apiKeyInstruments {
	var instruments apiKeyInstruments
	if c, err := meter.Int64Counter(meterAPIKeyAuthenticated, metric.WithDescription("API keys admitted by key authentication, by key shape."), metric.WithUnit("{request}")); err == nil {
		instruments.authenticated = c
	}
	if c, err := meter.Int64Counter(meterAPIKeyChecksumMismatches, metric.WithDescription("API keys refused before the lookup because their checksum was wrong."), metric.WithUnit("{request}")); err == nil {
		instruments.checksumMismatches = c
	}
	return instruments
}

// recordAuthenticated counts an admitted key. Only the shape is recorded,
// never key material.
func (i apiKeyInstruments) recordAuthenticated(ctx context.Context, key string) {
	if i.authenticated != nil {
		i.authenticated.Add(ctx, 1, metric.WithAttributes(attr.APIKeyShape(ClassifyAPIKeyShape(key).String())))
	}
}

func (i apiKeyInstruments) recordChecksumMismatch(ctx context.Context) {
	if i.checksumMismatches != nil {
		i.checksumMismatches.Add(ctx, 1)
	}
}
