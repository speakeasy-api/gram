package platformmcp

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	platformoauth "github.com/speakeasy-api/gram/server/internal/platformmcp/oauth"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

func TestOAuthTelemetryUsesOnlyBoundedAttributes(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(t.Context())) })
	telemetry := NewOAuthTelemetry(testenv.NewLogger(t), provider)

	telemetry.Record(t.Context(), OAuthEvent{Operation: "refresh", Outcome: "invalid_grant", Reason: "refresh_reuse"})
	telemetry.Record(t.Context(), OAuthEvent{Operation: "refresh", Outcome: "invalid_grant", Reason: "https://untrusted.example/token"})
	telemetry.RecordRefreshSuccess(t.Context(), 250*time.Millisecond, 7*24*time.Hour)
	telemetry.RecordTerminalTransition(t.Context(), platformoauth.ReauthorizationReasonRefreshReuse)
	telemetry.RecordTerminalTransition(t.Context(), platformoauth.ReauthorizationReason("token-secret"))

	var metrics metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &metrics))

	events := oauthCounterPoints(t, metrics, platformMCPOAuthEventMetric)
	require.Len(t, events, 1)
	require.Equal(t, int64(1), events[0].Value)
	requireMetricAttribute(t, events[0].Attributes, "platform_mcp.operation", "refresh")
	requireMetricAttribute(t, events[0].Attributes, "platform_mcp.outcome", "invalid_grant")
	requireMetricAttribute(t, events[0].Attributes, "platform_mcp.reason", "refresh_reuse")
	for _, kv := range events[0].Attributes.ToSlice() {
		require.NotContains(t, kv.Value.AsString(), "token-secret")
		require.NotContains(t, kv.Value.AsString(), "untrusted.example")
	}

	refreshDuration := oauthHistogramPoints(t, metrics, platformMCPOAuthRefreshDurationMetric)
	require.Len(t, refreshDuration, 1)
	require.Equal(t, uint64(1), refreshDuration[0].Count)
	requireMetricAttribute(t, refreshDuration[0].Attributes, "platform_mcp.operation", "refresh")
	requireMetricAttribute(t, refreshDuration[0].Attributes, "platform_mcp.outcome", "succeeded")

	connectionAge := oauthHistogramPoints(t, metrics, platformMCPOAuthConnectionAgeMetric)
	require.Len(t, connectionAge, 1)
	require.Equal(t, uint64(1), connectionAge[0].Count)

	transitions := oauthCounterPoints(t, metrics, platformMCPOAuthReauthorizationRequiredMetric)
	require.Len(t, transitions, 1)
	require.Equal(t, int64(1), transitions[0].Value)
	requireMetricAttribute(t, transitions[0].Attributes, "platform_mcp.reason", "refresh_reuse")
}

func TestOAuthTelemetryRecordsOnlyKnownOrganizationSelections(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(t.Context())) })
	telemetry := NewOAuthTelemetry(testenv.NewLogger(t), provider)

	telemetry.Record(t.Context(), OAuthEvent{Operation: "interactive_authorization", Outcome: "succeeded", OrganizationSelection: organizationSelectionChanged})
	telemetry.Record(t.Context(), OAuthEvent{Operation: "interactive_authorization", Outcome: "access_denied", OrganizationSelection: "org-1"})

	var metrics metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &metrics))

	events := oauthCounterPoints(t, metrics, platformMCPOAuthEventMetric)
	require.Len(t, events, 2, "an unknown selection still counts its authorization")
	for _, event := range events {
		outcome, ok := event.Attributes.Value("platform_mcp.outcome")
		require.True(t, ok)
		selection, recorded := event.Attributes.Value("platform_mcp.organization_selection")
		if outcome.AsString() == "succeeded" {
			require.True(t, recorded)
			require.Equal(t, string(organizationSelectionChanged), selection.AsString())
			continue
		}
		require.False(t, recorded, "an unknown selection is not recorded")
	}
}

func TestOAuthResponseRecorderDoesNotRetainResponseBody(t *testing.T) {
	t.Parallel()

	recorder := &oauthResponseRecorder{ResponseWriter: testResponseWriter{}}
	_, err := recorder.Write([]byte("access-token refresh-token authorization-code"))

	require.NoError(t, err)
	require.Equal(t, "succeeded", recorder.outcome())
	require.NotContains(t, strings.Join([]string{recorder.oauthOutcome, recorder.reason}, " "), "token")
}

func TestOAuthResponseRecorderPrefersExplicitRedirectOutcome(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		outcome string
	}{
		{name: "success", outcome: "succeeded"},
		{name: "denied", outcome: "access_denied"},
		{name: "unavailable", outcome: "temporarily_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			recorder := &oauthResponseRecorder{ResponseWriter: testResponseWriter{}}
			recorder.setOAuthOutcome(tc.outcome)
			recorder.WriteHeader(http.StatusSeeOther)

			require.Equal(t, tc.outcome, recorder.outcome())
		})
	}
}

func TestOAuthTelemetryAcceptsOnlyBoundedDimensions(t *testing.T) {
	t.Parallel()

	require.True(t, validOAuthEvent(OAuthEvent{Operation: "runtime_auth", Outcome: "access_denied", Reason: "authorization_denied"}))
	require.True(t, validOAuthEvent(OAuthEvent{Operation: "runtime_auth", Outcome: "access_denied", Reason: "membership_denied"}))
	require.True(t, validOAuthEvent(OAuthEvent{Operation: "interactive_authorization", Outcome: "temporarily_unavailable", Reason: "authorization_unavailable"}))
	require.False(t, validOAuthEvent(OAuthEvent{Operation: "https://untrusted.example", Outcome: "succeeded"}))
	require.False(t, validOAuthEvent(OAuthEvent{Operation: "refresh", Outcome: "succeeded", Reason: "access-token"}))
}

func TestOAuthTelemetryRecordsRegistrationDimensions(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(t.Context())) })
	telemetry := NewOAuthTelemetry(testenv.NewLogger(t), provider)

	telemetry.RecordRegistration(t.Context(), ClientRegistration{Outcome: dcr.OutcomeRegistered, Reason: dcr.ReasonNone, AuthMethod: "none"})
	// A refused request's auth method is whatever the caller sent, so it is
	// left off the point.
	telemetry.RecordRegistration(t.Context(), ClientRegistration{Outcome: dcr.OutcomeDeniedDisabled, Reason: dcr.ReasonDisabled, AuthMethod: "client_secret_basic"})

	var metrics metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &metrics))

	// The literal name, not the constant: dashboards and monitors query it.
	points := oauthCounterPoints(t, metrics, "platform_mcp.oauth.registrations")
	require.Len(t, points, 2)
	byOutcome := map[string]metricdata.DataPoint[int64]{}
	for _, point := range points {
		outcome, ok := point.Attributes.Value("gram.dcr.registration_outcome")
		require.True(t, ok)
		byOutcome[outcome.AsString()] = point
	}

	registered := byOutcome["registered"]
	require.Equal(t, int64(1), registered.Value)
	requireMetricAttribute(t, registered.Attributes, "gram.oauth.registered_auth_method", "none")
	_, hasReason := registered.Attributes.Value("gram.dcr.registration_reason")
	require.False(t, hasReason)

	refused := byOutcome["denied_disabled"]
	require.Equal(t, int64(1), refused.Value)
	requireMetricAttribute(t, refused.Attributes, "gram.dcr.registration_reason", "disabled")
	_, hasAuthMethod := refused.Attributes.Value("gram.oauth.registered_auth_method")
	require.False(t, hasAuthMethod)
}

func oauthCounterPoints(t *testing.T, resourceMetrics metricdata.ResourceMetrics, name string) []metricdata.DataPoint[int64] {
	t.Helper()

	for _, scope := range resourceMetrics.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name != name {
				continue
			}
			sum, ok := metric.Data.(metricdata.Sum[int64])
			require.True(t, ok, "metric %q is not a counter", name)
			return sum.DataPoints
		}
	}
	t.Fatalf("missing metric %q", name)
	return nil
}

func oauthHistogramPoints(t *testing.T, resourceMetrics metricdata.ResourceMetrics, name string) []metricdata.HistogramDataPoint[float64] {
	t.Helper()

	for _, scope := range resourceMetrics.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name != name {
				continue
			}
			histogram, ok := metric.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "metric %q is not a histogram", name)
			return histogram.DataPoints
		}
	}
	t.Fatalf("missing metric %q", name)
	return nil
}

func requireMetricAttribute(t *testing.T, attributes attribute.Set, key, want string) {
	t.Helper()

	value, ok := attributes.Value(attribute.Key(key))
	require.True(t, ok, "missing attribute %q", key)
	require.Equal(t, want, value.AsString())
}

type testResponseWriter struct{}

func (testResponseWriter) Header() http.Header            { return http.Header{} }
func (testResponseWriter) Write(body []byte) (int, error) { return len(body), nil }
func (testResponseWriter) WriteHeader(int)                {}
