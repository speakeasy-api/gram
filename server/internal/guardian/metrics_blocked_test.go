package guardian_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

type blockedIPLabels struct {
	cidrClass string
	site      string
}

func collectBlockedIPMetric(t *testing.T, ctx context.Context, reader *sdkmetric.ManualReader) map[blockedIPLabels]int64 {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))

	counts := map[blockedIPLabels]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "gram.guardian.blocked_ip" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			require.True(t, sum.IsMonotonic)
			require.Equal(t, "{attempt}", m.Unit)
			for _, pt := range sum.DataPoints {
				require.Equal(t, 2, pt.Attributes.Len(), "counter must carry only low-cardinality labels")
				cidrClass, _ := pt.Attributes.Value(attr.GuardianBlockedIPCIDRClassKey)
				site, _ := pt.Attributes.Value(attr.GuardianBlockedIPSiteKey)
				counts[blockedIPLabels{cidrClass: cidrClass.AsString(), site: site.AsString()}] += pt.Value
			}
		}
	}
	return counts
}

func TestPolicy_BlockedIPTelemetry_ClassifiesAndRecordsMetric(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, meterProvider.Shutdown(context.Background())) })

	policy := guardian.NewDefaultPolicy(
		testenv.NewTracerProvider(t),
		guardian.WithBlockedIPTelemetry(testenv.NewLogger(t), meterProvider),
	)
	dialer := policy.Dialer()

	require.ErrorIs(t, dialer.ControlContext(ctx, "tcp4", "169.254.169.254:80", nil), guardian.ErrBlockedIP)
	require.ErrorIs(t, dialer.ControlContext(ctx, "tcp6", "[fe80::1]:80", nil), guardian.ErrBlockedIP)
	require.ErrorIs(t, dialer.ControlContext(ctx, "tcp4", "127.0.0.1:8080", nil), guardian.ErrBlockedIP)
	require.ErrorIs(t, dialer.ControlContext(ctx, "tcp6", "[::1]:8080", nil), guardian.ErrBlockedIP)
	require.ErrorIs(t, policy.ValidateHost(ctx, "10.0.0.5"), guardian.ErrBlockedIP)
	require.ErrorIs(t, policy.ValidateHost(ctx, "fc00::1"), guardian.ErrBlockedIP)
	require.ErrorIs(t, policy.ValidateHost(ctx, "100.64.0.1"), guardian.ErrBlockedIP)
	require.NoError(t, policy.ValidateHost(ctx, "8.8.8.8"))

	require.Equal(t, map[blockedIPLabels]int64{
		{cidrClass: string(guardian.CIDRClassLinkLocalMetadata), site: string(guardian.CheckSiteDial)}: 2,
		{cidrClass: string(guardian.CIDRClassLoopback), site: string(guardian.CheckSiteDial)}:          2,
		{cidrClass: string(guardian.CIDRClassPrivate), site: string(guardian.CheckSiteValidate)}:       2,
		{cidrClass: string(guardian.CIDRClassOther), site: string(guardian.CheckSiteValidate)}:         1,
	}, collectBlockedIPMetric(t, ctx, reader))
}

func TestPolicy_BlockedIPTelemetry_LogsContextAndBlockedIP(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	policy := guardian.NewDefaultPolicy(
		testenv.NewTracerProvider(t),
		guardian.WithBlockedIPTelemetry(logger, testenv.NewMeterProvider(t)),
	)

	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID: "org_test_123",
		UserID:               "user_test_456",
	})

	err := policy.ValidateHost(ctx, "169.254.169.254")
	require.ErrorIs(t, err, guardian.ErrBlockedIP)

	var entry map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
	require.Equal(t, "WARN", entry["level"])
	require.Equal(t, "outbound IP blocked by egress policy", entry["msg"])
	require.Equal(t, "guardian", entry["gram.component"])
	require.Equal(t, "link_local_metadata", entry["cidr_class"])
	require.Equal(t, "validate", entry["site"])
	require.Equal(t, "169.254.169.254", entry["gram.guardian.blocked_ip"])
	require.Equal(t, "org_test_123", entry["gram.org.id"])
	require.Equal(t, "user_test_456", entry["user.id"])
}
