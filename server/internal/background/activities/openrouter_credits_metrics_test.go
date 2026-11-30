package activities_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestFireOpenRouterCreditsMetrics_EmitsUsedRemainingAndRatio(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, meterProvider.Shutdown(context.Background())) })

	activity := activities.NewFireOpenRouterCreditsMetrics(testenv.NewLogger(t), meterProvider)
	err := activity.Do(ctx, []activities.OpenRouterCreditsMetric{
		{
			OrganizationID:   "org_1",
			OrganizationSlug: "acme",
			AccountType:      "payg",
			KeyType:          "chat",
			CreditsUsed:      12.5,
			CreditLimit:      50,
		},
		{
			OrganizationID:   "org_2",
			OrganizationSlug: "beta",
			AccountType:      "enterprise",
			KeyType:          "internal",
			CreditsUsed:      0,
			CreditLimit:      0,
		},
	})
	require.NoError(t, err)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))

	type key struct {
		metric      string
		orgID       string
		accountType string
		keyType     string
	}
	values := map[key]float64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			gauge, ok := m.Data.(metricdata.Gauge[float64])
			require.True(t, ok, "metric %s should be a float64 gauge", m.Name)
			for _, pt := range gauge.DataPoints {
				orgID, _ := pt.Attributes.Value(attr.OrganizationIDKey)
				accountType, _ := pt.Attributes.Value(attr.OrganizationAccountTypeKey)
				keyType, _ := pt.Attributes.Value(attr.OpenRouterKeyTypeKey)
				values[key{
					metric:      m.Name,
					orgID:       orgID.AsString(),
					accountType: accountType.AsString(),
					keyType:     keyType.AsString(),
				}] = pt.Value
			}
		}
	}

	require.InDelta(t, 37.5, values[key{"gram.openrouter.credits_remaining", "org_1", "payg", "chat"}], 1e-9)
	require.InDelta(t, 12.5, values[key{"gram.openrouter.credits_used", "org_1", "payg", "chat"}], 1e-9)
	require.InDelta(t, 0.25, values[key{"gram.openrouter.credits_used_ratio", "org_1", "payg", "chat"}], 1e-9)

	require.InDelta(t, 0, values[key{"gram.openrouter.credits_remaining", "org_2", "enterprise", "internal"}], 1e-9)
	require.InDelta(t, 0, values[key{"gram.openrouter.credits_used", "org_2", "enterprise", "internal"}], 1e-9)
	_, hasZeroLimitRatio := values[key{"gram.openrouter.credits_used_ratio", "org_2", "enterprise", "internal"}]
	require.False(t, hasZeroLimitRatio, "zero-limit key must not emit credits_used_ratio")
}
