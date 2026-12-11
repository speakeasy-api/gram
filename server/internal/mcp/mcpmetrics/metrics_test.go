package mcpmetrics

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcprequests"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/idjag"
)

func TestNewMetrics(t *testing.T) {
	t.Parallel()

	t.Run("creates_metrics_with_valid_meter", func(t *testing.T) {
		t.Parallel()
		meter := testenv.NewMeterProvider(t).Meter("test")
		logger := testenv.NewLogger(t)

		m := NewMetrics(meter, logger)
		require.NotNil(t, m)
		require.NotNil(t, m.mcpToolCallCounter)
		require.NotNil(t, m.mcpRequestDuration)
		require.NotNil(t, m.mcpProtocolVersionRejectedCounter)
		require.NotNil(t, m.identityCoverage)
	})
}

func TestMetrics_RecordMCPToolCall(t *testing.T) {
	t.Parallel()

	t.Run("records_tool_call_with_valid_counter", func(t *testing.T) {
		t.Parallel()
		meter := testenv.NewMeterProvider(t).Meter("test")
		logger := testenv.NewLogger(t)
		m := NewMetrics(meter, logger)

		// Should not panic
		m.RecordMCPToolCall(context.Background(), "org-123", "https://mcp.example.com", "", "test-tool")
	})

	t.Run("handles_nil_counter_gracefully", func(t *testing.T) {
		t.Parallel()
		m := &Metrics{
			mcpToolCallCounter: nil,
		}

		// Should not panic when counter is nil
		m.RecordMCPToolCall(context.Background(), "org-123", "https://mcp.example.com", "", "test-tool")
	})
}

func TestMetrics_RecordMCPRequestDuration(t *testing.T) {
	t.Parallel()

	t.Run("records_duration_with_valid_histogram", func(t *testing.T) {
		t.Parallel()
		meter := testenv.NewMeterProvider(t).Meter("test")
		logger := testenv.NewLogger(t)
		m := NewMetrics(meter, logger)

		// Should not panic
		m.RecordMCPRequestDuration(context.Background(), "tools/call", "https://mcp.example.com", "", 100*time.Millisecond)
	})

	t.Run("handles_nil_histogram_gracefully", func(t *testing.T) {
		t.Parallel()
		m := &Metrics{
			mcpRequestDuration: nil,
		}

		// Should not panic when histogram is nil
		m.RecordMCPRequestDuration(context.Background(), "tools/call", "https://mcp.example.com", "", 100*time.Millisecond)
	})
}

// testFlow is the flow the OAuth flow recording tests record against.
var testFlow = OAuthFlow{IssuerID: "issuer-1", MCPSlug: "mcp-slug-1", RegistrationKind: RegistrationKindDCR}

// The registration kind is the dimension that tells which issuers still have
// dynamically registered clients signing in, so every oauth.flow.* counter
// carries it next to the issuer and endpoint.
func TestMetrics_OAuthFlowCountersCarryRegistrationKind(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		kind RegistrationKind
		want string
	}{
		{kind: RegistrationKindDCR, want: "dcr"},
		{kind: RegistrationKindCIMD, want: "cimd"},
		{kind: RegistrationKindFirstParty, want: "first_party"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()

			reader := sdkmetric.NewManualReader()
			m := NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), testenv.NewLogger(t))
			flow := OAuthFlow{IssuerID: "issuer-1", MCPSlug: "mcp-slug-1", RegistrationKind: tc.kind}

			m.RecordOAuthFlowStarted(t.Context(), flow)
			m.RecordOAuthFlowCompleted(t.Context(), flow)
			m.RecordOAuthFlowFailed(t.Context(), flow, OAuthFlowStageToken)
			m.RecordOAuthFlowDeclined(t.Context(), flow, OAuthFlowStageConsent)

			var rm metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &rm))
			seen := map[string]bool{}
			for _, scope := range rm.ScopeMetrics {
				for _, metric := range scope.Metrics {
					sum, ok := metric.Data.(metricdata.Sum[int64])
					if !ok {
						continue
					}
					for _, dp := range sum.DataPoints {
						kind, ok := dp.Attributes.Value(attr.InboundSessionClientRegistrationKindKey)
						if !ok {
							continue
						}
						require.Equal(t, tc.want, kind.AsString(), metric.Name)
						issuer, ok := dp.Attributes.Value(attr.UserSessionIssuerIDKey)
						require.True(t, ok, metric.Name)
						require.Equal(t, "issuer-1", issuer.AsString(), metric.Name)
						seen[metric.Name] = true
					}
				}
			}
			require.Equal(t, map[string]bool{
				"oauth.flow.started":   true,
				"oauth.flow.completed": true,
				"oauth.flow.failed":    true,
				"oauth.flow.declined":  true,
			}, seen)
		})
	}
}

func TestNewMetrics_CreatesOAuthFlowCounters(t *testing.T) {
	t.Parallel()

	meter := testenv.NewMeterProvider(t).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))
	require.NotNil(t, m)
	require.NotNil(t, m.oauthFlowStartedCounter)
	require.NotNil(t, m.oauthFlowCompletedCounter)
	require.NotNil(t, m.oauthFlowFailedCounter)
	require.NotNil(t, m.oauthFlowDeclinedCounter)
	require.NotNil(t, m.oauthRefreshTokenReplayServedCounter)
}

func TestMetrics_RecordOAuthFlowStarted(t *testing.T) {
	t.Parallel()

	meter := testenv.NewMeterProvider(t).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))

	// Should not panic with a valid counter.
	m.RecordOAuthFlowStarted(t.Context(), testFlow)
}

func TestMetrics_RecordOAuthFlowCompleted(t *testing.T) {
	t.Parallel()

	meter := testenv.NewMeterProvider(t).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))

	m.RecordOAuthFlowCompleted(t.Context(), testFlow)
}

func TestMetrics_RecordOAuthFlowFailed(t *testing.T) {
	t.Parallel()

	meter := testenv.NewMeterProvider(t).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))

	m.RecordOAuthFlowFailed(t.Context(), testFlow, OAuthFlowStageToken)
}

func TestMetrics_RecordOAuthFlowDeclined(t *testing.T) {
	t.Parallel()

	meter := testenv.NewMeterProvider(t).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))

	m.RecordOAuthFlowDeclined(t.Context(), testFlow, OAuthFlowStageConsent)
}

func TestMetrics_RecordOAuthAuthorityUnavailable(t *testing.T) {
	t.Parallel()

	meter := testenv.NewMeterProvider(t).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))

	m.RecordOAuthAuthorityUnavailable(t.Context(), "issuer-1", "mcp-slug-1", OAuthFlowStageToken)
}

func TestMetrics_RecordOAuthRefreshTokenReplayServed(t *testing.T) {
	t.Parallel()

	meter := testenv.NewMeterProvider(t).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))

	m.RecordOAuthRefreshTokenReplayServed(t.Context(), "issuer-1", "mcp-slug-1")
}

func TestMetrics_RecordOAuthFlow_NilCountersDoNotPanic(t *testing.T) {
	t.Parallel()

	m := &Metrics{}

	// All four must be nil-safe (counter construction can fail at startup).
	m.RecordOAuthFlowStarted(t.Context(), testFlow)
	m.RecordOAuthFlowCompleted(t.Context(), testFlow)
	m.RecordOAuthFlowFailed(t.Context(), testFlow, OAuthFlowStageConsent)
	m.RecordOAuthFlowDeclined(t.Context(), testFlow, OAuthFlowStageIDPCallback)
	m.RecordOAuthAuthorityUnavailable(t.Context(), "issuer-1", "mcp-slug-1", OAuthFlowStageToken)
	m.RecordOAuthRefreshTokenReplayServed(t.Context(), "issuer-1", "mcp-slug-1")
}

// TestRequestCounterRecord_NilSafety pins the documented contract that a nil
// *RequestCounter, and one whose instrument failed to construct, are both
// safe to record against.
func TestRequestCounterRecord_NilSafety(t *testing.T) {
	t.Parallel()

	var c *RequestCounter
	c.Record(t.Context(), mcpversions.Version20260728, "tools/list", SurfaceHosting)
}

func TestRequestCounterRecord_RecordsWithoutError(t *testing.T) {
	t.Parallel()

	c := NewRequestCounter(testenv.NewMeterProvider(t).Meter("test"), testenv.NewLogger(t))
	c.Record(t.Context(), mcpversions.Version20260728, "tools/list", SurfaceHosting)
	c.Record(t.Context(), "", "initialize", SurfacePlatform)
	c.Record(t.Context(), "garbage-version", "tasks/create", SurfaceHosting)
}

// TestMetricsRecordMCPRequest_ForwardsToCensus pins that the service-side
// entry point records through the same census counter the proxy interceptor
// uses, and is nil-receiver safe.
func TestMetricsRecordMCPRequest_ForwardsToCensus(t *testing.T) {
	t.Parallel()

	m := NewMetrics(testenv.NewMeterProvider(t).Meter("test"), testenv.NewLogger(t))
	require.NotNil(t, m.requestCensus)
	m.RecordMCPRequest(t.Context(), mcpversions.Version20260728, "tools/list", SurfaceHosting)

	var nilMetrics *Metrics
	nilMetrics.RecordMCPRequest(t.Context(), mcpversions.Version20260728, "tools/list", SurfaceHosting)
}

func TestRecordMCPProtocolVersionRejected_PinsInstrumentAndDimensions(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordMCPProtocolVersionRejected(t.Context(), mcpversions.Version20260728, "tools/list", SurfaceMeta)

	got := collectMetric(t, reader, InstrumentMCPProtocolVersionRejected)
	metricdatatest.AssertHasAttributes(t, got,
		attr.MCPNegotiatedProtocolVersion(mcpversions.Version20260728),
		attr.McpMethod("tools/list"),
		attr.McpSurface(string(SurfaceMeta)),
		attr.NetworkSurface(NetworkSurfacePublic),
	)

	sum, ok := got.Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, sum.DataPoints, 1)
	require.Equal(t, int64(1), sum.DataPoints[0].Value)
}

func TestRecordMCPProtocolVersionRejected_ClampsAndIsNilSafe(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordMCPProtocolVersionRejected(t.Context(), "2031-01-01", "extension/unbounded", SurfaceHosting)

	metricdatatest.AssertHasAttributes(t, collectMetric(t, reader, InstrumentMCPProtocolVersionRejected),
		attr.MCPNegotiatedProtocolVersion(mcpversions.Other),
		attr.McpMethod(mcprequests.MethodOther),
		attr.McpSurface(string(SurfaceHosting)),
		attr.NetworkSurface(NetworkSurfacePublic),
	)

	var nilMetrics *Metrics
	nilMetrics.RecordMCPProtocolVersionRejected(t.Context(), mcpversions.Version20260728, "tools/list", SurfaceHosting)
	empty := &Metrics{}
	empty.RecordMCPProtocolVersionRejected(t.Context(), mcpversions.Version20260728, "tools/list", SurfaceHosting)
}

// TestRequestCounterRecord_PinsInstrumentAndDimensions pins the census wiring
// a noop meter cannot see: the instrument name, the three attribute keys, and
// that a known version passes through the clamp intact.
func TestRequestCounterRecord_PinsInstrumentAndDimensions(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	c := NewRequestCounter(meter, testenv.NewLogger(t))
	c.Record(t.Context(), mcpversions.Version20260728, "tools/list", SurfaceHosting)

	metricdatatest.AssertHasAttributes(t, collectMetric(t, reader, InstrumentMCPRequest),
		attr.MCPNegotiatedProtocolVersion(mcpversions.Version20260728),
		attr.McpMethod("tools/list"),
		attr.McpSurface(string(SurfaceHosting)),
		attr.NetworkSurface(NetworkSurfacePublic),
	)
}

// TestRequestCounterRecord_ClampsAtRecordSite pins that the clamps are
// applied inside Record rather than trusted to callers: an unknown method and
// an unknown version must land in their bounded buckets, so a hostile client
// cannot mint unbounded series.
func TestRequestCounterRecord_ClampsAtRecordSite(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	c := NewRequestCounter(meter, testenv.NewLogger(t))
	c.Record(t.Context(), "garbage-version", "rpc.discover", SurfacePlatform)

	metricdatatest.AssertHasAttributes(t, collectMetric(t, reader, InstrumentMCPRequest),
		attr.MCPNegotiatedProtocolVersion(mcpversions.Other),
		attr.McpMethod(mcprequests.MethodOther),
		attr.McpSurface(string(SurfacePlatform)),
		attr.NetworkSurface(NetworkSurfacePublic),
	)
}

func TestRequestCounterRecordUsesTrustedPrivateOrigin(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	ctx := requestorigin.WithContext(t.Context(), requestorigin.Origin{
		Surface:          requestorigin.SurfacePrivateNetwork,
		BaseURL:          "https://private.example",
		OrganizationID:   "<ORG_ID>",
		NetworkIngressID: uuid.New(),
	})

	NewRequestCounter(meter, testenv.NewLogger(t)).Record(ctx, mcpversions.Version20260728, "tools/list", SurfaceHosting)

	metricdatatest.AssertHasAttributes(t, collectMetric(t, reader, InstrumentMCPRequest),
		attr.MCPNegotiatedProtocolVersion(mcpversions.Version20260728),
		attr.McpMethod("tools/list"),
		attr.McpSurface(string(SurfaceHosting)),
		attr.NetworkSurface(NetworkSurfacePrivate),
	)
}

// TestRecordMCPRequestDuration_ClampsMethodLabel pins the cardinality fix on
// the pre-existing histogram: the method label is clamped at the record site.
func TestRecordMCPRequestDuration_ClampsMethodLabel(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordMCPRequestDuration(t.Context(), "rpc.discover", "mcp.example.com/mcp/demo", "", 100*time.Millisecond)

	metricdatatest.AssertHasAttributes(t, collectMetric(t, reader, "mcp.request.duration"),
		attr.McpMethod(mcprequests.MethodOther),
		attr.McpURL("mcp.example.com/mcp/demo"),
		attr.NetworkSurface(NetworkSurfacePublic),
	)
}

func TestRecordMCPServerID_OnlyWhenKnown(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))
	serverID := uuid.NewString()

	m.RecordMCPToolCall(t.Context(), "org-123", "mcp.example.com/mcp/demo", serverID, "test-tool")
	m.RecordMCPRequestDuration(t.Context(), "tools/call", "mcp.example.com/mcp/demo", serverID, 100*time.Millisecond)
	m.RecordMCPToolCall(t.Context(), "org-123", "mcp.example.com/mcp/legacy", "", "test-tool")
	m.RecordMCPRequestDuration(t.Context(), "tools/call", "mcp.example.com/mcp/legacy", "", 100*time.Millisecond)

	durations, ok := collectMetric(t, reader, "mcp.request.duration").Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, durations.DataPoints, 2)
	for _, dp := range durations.DataPoints {
		url, _ := dp.Attributes.Value(attr.McpURLKey)
		got, has := dp.Attributes.Value(attr.McpServerIDKey)
		if url.AsString() == "mcp.example.com/mcp/legacy" {
			require.False(t, has)
			continue
		}
		require.True(t, has)
		require.Equal(t, serverID, got.AsString())
	}

	toolCalls, ok := collectMetric(t, reader, "mcp.tool.call").Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, toolCalls.DataPoints, 2)
	for _, dp := range toolCalls.DataPoints {
		url, _ := dp.Attributes.Value(attr.McpURLKey)
		got, has := dp.Attributes.Value(attr.McpServerIDKey)
		if url.AsString() == "mcp.example.com/mcp/legacy" {
			require.False(t, has)
			continue
		}
		require.True(t, has)
		require.Equal(t, serverID, got.AsString())
	}
}

func TestRecordMCPRequestDuration_TracksPrivateTraffic(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))
	ctx := requestorigin.WithContext(t.Context(), requestorigin.Origin{
		Surface: requestorigin.SurfacePrivateNetwork,
		BaseURL: "https://private.example",
	})
	m.RecordMCPRequestDuration(ctx, "tools/call", "mcp.example.com/mcp/demo", "", 100*time.Millisecond)

	metricdatatest.AssertHasAttributes(t, collectMetric(t, reader, "mcp.request.duration"),
		attr.McpURL("mcp.example.com/mcp/demo"),
		attr.NetworkSurface(NetworkSurfacePrivate),
	)
}

// TestRecordMCPRequestRejected_PinsInstrumentAndDimensions pins the wiring a
// noop meter cannot see: the instrument name and the three attribute keys the
// dashboard and the AIS-618 monitors query by.
func TestRecordMCPRequestRejected_PinsInstrumentAndDimensions(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordMCPRequestRejected(t.Context(), "invalid_remote_session", "mcp.example.com/mcp/demo", SurfaceMeta)

	got := collectMetric(t, reader, InstrumentMCPRequestRejected)
	metricdatatest.AssertHasAttributes(t, got,
		attr.McpRejectionReason(RequestRejectionReasonAuthentication),
		attr.OAuthFailureReason("invalid_remote_session"),
		attr.McpURL("mcp.example.com/mcp/demo"),
		attr.McpSurface(string(SurfaceMeta)),
	)

	sum, ok := got.Data.(metricdata.Sum[int64])
	require.True(t, ok, "rejected instrument must be an int64 counter")
	require.Len(t, sum.DataPoints, 1)
	require.Equal(t, int64(1), sum.DataPoints[0].Value)
}

// TestRecordMCPRequestValidationRejected_SharesRejectedInstrument pins that
// request validation failures land on the same instrument as authentication
// rejections, distinguished by gram.mcp.rejection_reason alone.
func TestRecordMCPRequestValidationRejected_SharesRejectedInstrument(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordMCPRequestValidationRejected(t.Context(), RequestRejectionReasonHeaderMismatch, "mcp.example.com/mcp/demo", SurfaceHosting)

	got := collectMetric(t, reader, InstrumentMCPRequestRejected)
	metricdatatest.AssertHasAttributes(t, got,
		attr.McpRejectionReason(RequestRejectionReasonHeaderMismatch),
		attr.McpURL("mcp.example.com/mcp/demo"),
		attr.McpSurface(string(SurfaceHosting)),
	)

	sum, ok := got.Data.(metricdata.Sum[int64])
	require.True(t, ok, "rejected instrument must be an int64 counter")
	require.Len(t, sum.DataPoints, 1)
	require.Equal(t, int64(1), sum.DataPoints[0].Value)
	_, hasOAuthReason := sum.DataPoints[0].Attributes.Value(attr.OAuthFailureReasonKey)
	require.False(t, hasOAuthReason, "validation rejections carry no OAuth failure reason")
}

// TestRecordMCPRequestRejected_NilSafe pins the documented contract that a
// nil *Metrics, and one whose instrument failed to construct, are both safe
// to record against.
func TestRecordMCPRequestRejected_NilSafe(t *testing.T) {
	t.Parallel()

	var nilMetrics *Metrics
	nilMetrics.RecordMCPRequestRejected(t.Context(), "no_credentials", "mcp.example.com/mcp/demo", SurfaceHosting)

	empty := &Metrics{}
	empty.RecordMCPRequestRejected(t.Context(), "no_credentials", "mcp.example.com/mcp/demo", SurfaceHosting)
}

// collectMetric drains the reader and returns the named metric, failing the
// test when it was never recorded.
func collectMetric(t *testing.T, reader *sdkmetric.ManualReader, name string) metricdata.Metrics {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)

	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("metric %q not found", name)
	return metricdata.Metrics{}
}

func TestRecordIDJAGExchange_PinsInstrumentAndDimensions(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	issuerID := uuid.NewString()

	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordIDJAGExchange(t.Context(), issuerID, IDJAGExchangeRejected, IDJAGRejectionFromValidator(idjag.ReasonNotProvisioned))
	m.RecordIDJAGExchange(t.Context(), issuerID, IDJAGExchangeAccepted, IDJAGRejectionNone)

	got := collectMetric(t, reader, InstrumentOAuthIDJAGExchange)
	sum, ok := got.Data.(metricdata.Sum[int64])
	require.True(t, ok, "exchange instrument must be an int64 counter")
	require.Len(t, sum.DataPoints, 2)
	for _, point := range sum.DataPoints {
		require.Equal(t, int64(1), point.Value)
		issuer, _ := point.Attributes.Value(attr.UserSessionIssuerIDKey)
		require.Equal(t, issuerID, issuer.AsString())
		_, hasClient := point.Attributes.Value(attr.OAuthClientIDKey)
		require.False(t, hasClient, "client ids are unbounded and never a dimension")
		outcome, _ := point.Attributes.Value(attr.OAuthIDJAGOutcomeKey)
		reason, hasReason := point.Attributes.Value(attr.OAuthIDJAGRejectionReasonKey)
		switch IDJAGExchangeOutcome(outcome.AsString()) {
		case IDJAGExchangeRejected:
			require.True(t, hasReason)
			require.Equal(t, "subject_not_provisioned", reason.AsString())
		case IDJAGExchangeAccepted:
			require.False(t, hasReason, "accepted exchanges carry no rejection reason")
		case IDJAGExchangeError:
			t.Fatal("no exchange failed")
		default:
			t.Fatalf("unexpected outcome %q", outcome.AsString())
		}
	}
}

func TestRecordIDJAGExchange_NilSafe(t *testing.T) {
	t.Parallel()

	var nilMetrics *Metrics
	nilMetrics.RecordIDJAGExchange(t.Context(), uuid.NewString(), IDJAGExchangeRejected, IDJAGRejectionInvalidRequest)

	empty := &Metrics{}
	empty.RecordIDJAGExchange(t.Context(), uuid.NewString(), IDJAGExchangeError, IDJAGRejectionNone)
}

func TestIDJAGRejectionFromValidator_MapsUnknownReasonsGenerically(t *testing.T) {
	t.Parallel()

	require.Equal(t, IDJAGRejectionReason(idjag.ReasonAudienceMismatch), IDJAGRejectionFromValidator(idjag.ReasonAudienceMismatch))
	require.Equal(t, IDJAGRejectionReason(idjag.ReasonResourceNotIndicated), IDJAGRejectionFromValidator(idjag.ReasonResourceNotIndicated))
	require.Equal(t, IDJAGRejectionAssertionOther, IDJAGRejectionFromValidator(idjag.Reason("a_reason_added_later")))
	require.Equal(t, IDJAGRejectionAssertionOther, IDJAGRejectionFromValidator(""))
}

// TestRecordSkillRead_PinsInstrumentAndDimensions pins the wiring a noop
// meter cannot see: the instrument name and the three bounded attribute keys.
func TestRecordSkillRead_PinsInstrumentAndDimensions(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	m := NewMetrics(meter, testenv.NewLogger(t))
	require.NotNil(t, m.mcpSkillReadCounter)
	m.RecordSkillRead(t.Context(), SurfaceHosting, SkillOriginDistribution, SkillResourceManifest)
	m.RecordSkillRead(t.Context(), SurfaceHosting, SkillOriginDistribution, SkillResourceManifest)

	got := collectMetric(t, reader, InstrumentMCPSkillRead)
	metricdatatest.AssertHasAttributes(t, got,
		attr.McpSurface(string(SurfaceHosting)),
		attr.McpSkillOrigin(SkillOriginDistribution),
		attr.NetworkSurface(NetworkSurfacePublic),
	)

	sum, ok := got.Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, sum.DataPoints, 1)
	require.Equal(t, int64(2), sum.DataPoints[0].Value)
}

func TestRecordSkillRead_SeparatesSurfaceAndOrigin(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordSkillRead(t.Context(), SurfaceHosting, SkillOriginDistribution, SkillResourceManifest)
	m.RecordSkillRead(t.Context(), SurfaceHosting, SkillOriginEmbedded, SkillResourceManifest)
	m.RecordSkillRead(t.Context(), SurfacePlatform, SkillOriginEmbedded, SkillResourceManifest)

	sum, ok := collectMetric(t, reader, InstrumentMCPSkillRead).Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, sum.DataPoints, 3)
}

func TestRecordSkillRead_LabelsSupportingFilesOnly(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")

	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordSkillRead(t.Context(), SurfaceHosting, SkillOriginDistribution, SkillResourceManifest)
	m.RecordSkillRead(t.Context(), SurfaceHosting, SkillOriginDistribution, SkillResourceSupportingFile)
	m.RecordSkillRead(t.Context(), SurfaceHosting, SkillOriginDistribution, SkillResourceSupportingFile)

	sum, ok := collectMetric(t, reader, InstrumentMCPSkillRead).Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, sum.DataPoints, 2)
	for _, point := range sum.DataPoints {
		value, labeled := point.Attributes.Value(attr.McpSkillResourceKey)
		if labeled {
			require.Equal(t, string(SkillResourceSupportingFile), value.AsString())
			require.Equal(t, int64(2), point.Value)
			continue
		}
		require.Equal(t, int64(1), point.Value, "SKILL.md reads keep their unlabeled series")
	}
}

func TestRecordSkillRead_UsesTrustedPrivateOrigin(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	ctx := requestorigin.WithContext(t.Context(), requestorigin.Origin{
		Surface:          requestorigin.SurfacePrivateNetwork,
		BaseURL:          "https://private.example",
		OrganizationID:   "<ORG_ID>",
		NetworkIngressID: uuid.New(),
	})

	NewMetrics(meter, testenv.NewLogger(t)).RecordSkillRead(ctx, SurfaceHosting, SkillOriginDistribution, SkillResourceManifest)

	metricdatatest.AssertHasAttributes(t, collectMetric(t, reader, InstrumentMCPSkillRead),
		attr.McpSurface(string(SurfaceHosting)),
		attr.McpSkillOrigin(SkillOriginDistribution),
		attr.NetworkSurface(NetworkSurfacePrivate),
	)
}

func TestRecordSkillRead_IsNilSafe(t *testing.T) {
	t.Parallel()

	var nilMetrics *Metrics
	nilMetrics.RecordSkillRead(t.Context(), SurfaceHosting, SkillOriginDistribution, SkillResourceManifest)
	empty := &Metrics{}
	empty.RecordSkillRead(t.Context(), SurfacePlatform, SkillOriginEmbedded, SkillResourceManifest)
}

func TestRecordGatewayAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		admitted      bool
		refusalReason string
		wantOutcome   string
	}{
		{name: "refused", refusalReason: "project_scope_mismatch", wantOutcome: "refused"},
		{name: "admitted", admitted: true, wantOutcome: "admitted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reader := sdkmetric.NewManualReader()
			meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
			m := NewMetrics(meter, testenv.NewLogger(t))
			m.RecordGatewayAdmission(t.Context(), "workload", "project", tc.admitted, tc.refusalReason)
			got := collectMetric(t, reader, InstrumentMCPGatewayAdmission)
			sum, ok := got.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			require.Len(t, sum.DataPoints, 1)
			require.EqualValues(t, 1, sum.DataPoints[0].Value)
			metricdatatest.AssertHasAttributes(t, got,
				attr.McpGatewayCallerKind("workload"),
				attr.McpGatewayType("project"),
				attr.Outcome(tc.wantOutcome),
			)
			if tc.admitted {
				_, hasRefusalReason := sum.DataPoints[0].Attributes.Value(attr.McpGatewayRefusalReason("").Key)
				require.False(t, hasRefusalReason)
			} else {
				metricdatatest.AssertHasAttributes(t, got,
					attr.McpGatewayRefusalReason(tc.refusalReason),
				)
			}
		})
	}
}

func TestRecordAgentGatewayRequest(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	m := NewMetrics(meter, testenv.NewLogger(t))
	m.RecordAgentGatewayRequest(t.Context(), "org_test", "00000000-0000-0000-0000-000000000001")
	got := collectMetric(t, reader, InstrumentMCPAgentGatewayRequest)
	sum, ok := got.Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, sum.DataPoints, 1)
	require.EqualValues(t, 1, sum.DataPoints[0].Value)
	metricdatatest.AssertHasAttributes(t, got,
		attr.OrganizationID("org_test"),
		attr.AgentID("00000000-0000-0000-0000-000000000001"),
	)
}
