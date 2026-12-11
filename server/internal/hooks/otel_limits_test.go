package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/hooks"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func newAuthedHooksOTELTestServer(
	t *testing.T,
	publisher gcp.Publisher[*otelv1.InboundLogRecord],
) (*httptest.Server, *testInstance) {
	t.Helper()

	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.service.auth = fixedHookAuthorizer{authCtx: authCtx}
	ti.service.otelLogPublisher = publisher

	mux := goahttp.NewMuxer()
	Attach(mux, ti.service)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, ti
}

func postAuthedHooksOTEL(t *testing.T, server *httptest.Server, path string, body []byte, contentEncoding string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(constants.APIKeyHeader, "test-key")
	req.Header.Set(constants.ProjectHeader, "test-project")
	if contentEncoding != "" {
		req.Header.Set("Content-Encoding", contentEncoding)
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}

func buildHooksOTELLogsJSON(t *testing.T, resourcePaddingBytes int, recordCount int) []byte {
	t.Helper()

	var buf bytes.Buffer
	buf.WriteString(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}`)
	if resourcePaddingBytes > 0 {
		buf.WriteString(`,{"key":"resource.padding","value":{"stringValue":"`)
		buf.WriteString(strings.Repeat("x", resourcePaddingBytes))
		buf.WriteString(`"}}`)
	}
	buf.WriteString(`]},"scopeLogs":[{"logRecords":[`)
	for i := range recordCount {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{}`)
	}
	buf.WriteString(`]}]}]}`)
	return buf.Bytes()
}

func TestHooksOTELLogsRejectsCompressedExportOverRecordLimit(t *testing.T) {
	t.Parallel()

	raw := buildHooksOTELLogsJSON(t, 64*constants.KiB, 10_001)
	require.Less(t, len(raw), maxHooksRequestBodyBytes)
	compressed := gzipBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server, ti := newAuthedHooksOTELTestServer(t, publisher)

	status := postAuthedHooksOTEL(t, server, "/rpc/hooks.otel/v1/logs", compressed, "gzip")
	ti.service.otelTeeDrains.Wait()

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestHooksOTELLogsRejectsExpandedNormalizedExportBeforePublishing(t *testing.T) {
	t.Parallel()

	raw := buildHooksOTELLogsJSON(t, 128*constants.KiB, 200)
	require.Less(t, len(raw), maxHooksRequestBodyBytes)
	compressed := gzipBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server, ti := newAuthedHooksOTELTestServer(t, publisher)

	status := postAuthedHooksOTEL(t, server, "/rpc/hooks.otel/v1/logs", compressed, "gzip")
	ti.service.otelTeeDrains.Wait()

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestHooksOTELLogsRejectsRecordOverMaximumSizeBeforePublishing(t *testing.T) {
	t.Parallel()

	oversizedBody, err := json.Marshal(strings.Repeat("a", 4*constants.MiB))
	require.NoError(t, err)
	raw := []byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeLogs":[{"logRecords":[{"body":{"stringValue":"ok"}},{"body":{"stringValue":` + string(oversizedBody) + `}}]}]}]}`)
	require.Less(t, len(raw), maxHooksRequestBodyBytes)

	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server, ti := newAuthedHooksOTELTestServer(t, publisher)

	status := postAuthedHooksOTEL(t, server, "/rpc/hooks.otel/v1/logs", raw, "")
	ti.service.otelTeeDrains.Wait()

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestHooksOTELMetricsRejectsCompressedExportOverPointLimit(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	buf.WriteString(`{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"codex_cli_rs"}}]},"scopeMetrics":[{"metrics":[{"name":"codex.tool.call","sum":{"aggregationTemporality":1,"dataPoints":[`)
	for i := range 10_001 {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{}`)
	}
	buf.WriteString(`]}}]}]}]}`)
	raw := buf.Bytes()
	require.Less(t, len(raw), maxHooksRequestBodyBytes)
	compressed := gzipBytes(t, raw)

	server, _ := newAuthedHooksOTELTestServer(t, nil)

	status := postAuthedHooksOTEL(t, server, "/rpc/hooks.otel/v1/metrics", compressed, "gzip")

	require.Equal(t, http.StatusBadRequest, status)
}

func TestHooksOTELLogsAcceptsNormalRelayBatch(t *testing.T) {
	t.Parallel()

	const batchSize = 512
	raw := buildHooksOTELLogsJSON(t, 0, batchSize)
	compressed := gzipBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Times(batchSize)
	server, ti := newAuthedHooksOTELTestServer(t, publisher)

	status := postAuthedHooksOTEL(t, server, "/rpc/hooks.otel/v1/logs", compressed, "gzip")
	ti.service.otelTeeDrains.Wait()

	require.Equal(t, http.StatusAccepted, status)
	publisher.AssertExpectations(t)
}

func TestHooksOTELRejectsUnsupportedContentEncoding(t *testing.T) {
	t.Parallel()

	raw := buildHooksOTELLogsJSON(t, 0, 1)
	server, _ := newAuthedHooksOTELTestServer(t, nil)

	status := postAuthedHooksOTEL(t, server, "/rpc/hooks.otel/v1/logs", raw, "br")

	require.Equal(t, http.StatusUnsupportedMediaType, status)
}

func TestHooksOTELRejectsRepeatedContentEncodingHeader(t *testing.T) {
	t.Parallel()

	raw := buildHooksOTELLogsJSON(t, 0, 1)
	server, _ := newAuthedHooksOTELTestServer(t, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/rpc/hooks.otel/v1/logs", bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(constants.APIKeyHeader, "test-key")
	req.Header.Set(constants.ProjectHeader, "test-project")
	req.Header.Add("Content-Encoding", "gzip")
	req.Header.Add("Content-Encoding", "gzip")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

func TestHooksOTELMetricsRejectsExpandedNormalizedExport(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	buf.WriteString(`{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"codex_cli_rs"}},{"key":"resource.padding","value":{"stringValue":"`)
	buf.WriteString(strings.Repeat("x", 128*constants.KiB))
	buf.WriteString(`"}}]},"scopeMetrics":[{"metrics":[{"name":"codex.tool.call","sum":{"aggregationTemporality":1,"dataPoints":[`)
	for i := range 200 {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{}`)
	}
	buf.WriteString(`]}}]}]}]}`)
	raw := buf.Bytes()
	require.Less(t, len(raw), maxHooksRequestBodyBytes)
	compressed := gzipBytes(t, raw)

	server, _ := newAuthedHooksOTELTestServer(t, nil)

	status := postAuthedHooksOTEL(t, server, "/rpc/hooks.otel/v1/metrics", compressed, "gzip")

	require.Equal(t, http.StatusBadRequest, status)
}

func TestHooksOTELMetricsBudgetIncludesRepeatedMetadata(t *testing.T) {
	t.Parallel()

	// Small resource, wire size well under 20 MiB, point count under 10,000,
	// with a large metric name repeated into every flattened Codex row.
	metricName := strings.Repeat("m", 64*constants.KiB)
	var buf bytes.Buffer
	buf.WriteString(`{"resourceMetrics":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"codex_cli_rs"}}]},"scopeMetrics":[{"metrics":[{"name":"`)
	buf.WriteString(metricName)
	buf.WriteString(`","sum":{"aggregationTemporality":1,"dataPoints":[`)
	for i := range 200 {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{}`)
	}
	buf.WriteString(`]}}]}]}]}`)
	raw := buf.Bytes()
	require.Less(t, len(raw), maxHooksRequestBodyBytes)
	compressed := gzipBytes(t, raw)

	server, _ := newAuthedHooksOTELTestServer(t, nil)

	status := postAuthedHooksOTEL(t, server, "/rpc/hooks.otel/v1/metrics", compressed, "gzip")

	require.Equal(t, http.StatusBadRequest, status)
}

func TestTeeOTELLogsToEventFeedStopsOnCanceledContext(t *testing.T) {
	t.Parallel()

	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	service := &Service{
		logger:           testenv.NewLogger(t),
		otelLogPublisher: publisher,
	}

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	payload := &gen.LogsPayload{}
	err := service.teeOTELLogsToEventFeed(canceledCtx, payload, "org-tee-1", "proj-tee-1")

	require.ErrorIs(t, err, context.Canceled)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestHooksOTELMetricsBudgetIncludesResourceJSONEscaping(t *testing.T) {
	t.Parallel()

	// Control characters expand up to 6x in JSON ("\u0000"), so measuring the
	// retained resource map as JSON catches flattened row expansion that raw
	// protobuf byte length undercounts.
	escapedValue := strings.Repeat("\x00", 20*constants.KiB)
	points := make([]*gen.OTELNumberDataPoint, 200)
	for i := range points {
		points[i] = &gen.OTELNumberDataPoint{}
	}
	payload := &gen.MetricsPayload{
		ResourceMetrics: []*gen.OTELResourceMetrics{{
			Resource: &gen.OTELResource{
				Attributes: []*gen.OTELResourceAttribute{
					resourceStrAttr("service.name", "codex_cli_rs"),
					resourceStrAttr("resource.control", escapedValue),
				},
			},
			ScopeMetrics: []*gen.OTELScopeMetrics{{
				Metrics: []*gen.OTELMetric{{
					Name: new("codex.tool.call"),
					Sum: &gen.OTELSum{
						AggregationTemporality: 1,
						DataPoints:             points,
					},
				}},
			}},
		}},
	}

	err := validateHooksMetricsPayload(t.Context(), payload)

	require.ErrorContains(t, err, "normalized metric export exceeds maximum size")
}

func TestHooksMetricsBudgetDoesNotRepeatClaudeResource(t *testing.T) {
	t.Parallel()

	points := make([]*gen.OTELNumberDataPoint, 200)
	for i := range points {
		points[i] = &gen.OTELNumberDataPoint{
			AsInt: 10,
			Attributes: []*gen.OTELAttribute{
				{Key: "session.id", Value: &gen.OTELAttributeValue{StringValue: new("session-1")}},
				{Key: "model", Value: &gen.OTELAttributeValue{StringValue: new("claude-sonnet-4")}},
				{Key: "type", Value: &gen.OTELAttributeValue{StringValue: new("input")}},
			},
		}
	}
	payload := &gen.MetricsPayload{
		ResourceMetrics: []*gen.OTELResourceMetrics{{
			Resource: &gen.OTELResource{
				Attributes: []*gen.OTELResourceAttribute{
					resourceStrAttr("service.name", "claude-code"),
					resourceStrAttr("resource.padding", strings.Repeat("x", 120*constants.KiB)),
				},
			},
			ScopeMetrics: []*gen.OTELScopeMetrics{{
				Metrics: []*gen.OTELMetric{{
					Name: new("claude_code.token.usage"),
					Sum: &gen.OTELSum{
						AggregationTemporality: 1,
						DataPoints:             points,
					},
				}},
			}},
		}},
	}

	require.NoError(t, validateHooksMetricsPayload(t.Context(), payload))
}

func TestClaudeMetricBudgetIncludesChatIDColumn(t *testing.T) {
	t.Parallel()

	const (
		metricCount    = 6
		pointsPerBatch = 20
		sessionIDBytes = 100 * constants.KiB
	)
	metrics := make([]*gen.OTELMetric, metricCount)
	prefix := strings.Repeat("s", sessionIDBytes)
	for m := range metricCount {
		points := make([]*gen.OTELNumberDataPoint, pointsPerBatch)
		for p := range pointsPerBatch {
			sessionID := prefix + "-" + string(rune('a'+m)) + "-" + string(rune('a'+p))
			points[p] = &gen.OTELNumberDataPoint{
				AsInt: 1,
				Attributes: []*gen.OTELAttribute{
					{Key: "session.id", Value: &gen.OTELAttributeValue{StringValue: &sessionID}},
					{Key: "model", Value: &gen.OTELAttributeValue{StringValue: new("claude-sonnet-4")}},
					{Key: "type", Value: &gen.OTELAttributeValue{StringValue: new("input")}},
				},
			}
		}
		metrics[m] = &gen.OTELMetric{
			Name: new("claude_code.token.usage"),
			Sum: &gen.OTELSum{
				AggregationTemporality: 1,
				DataPoints:             points,
			},
		}
	}
	payload := &gen.MetricsPayload{
		ResourceMetrics: []*gen.OTELResourceMetrics{{
			Resource: &gen.OTELResource{
				Attributes: []*gen.OTELResourceAttribute{
					resourceStrAttr("service.name", "claude-code"),
				},
			},
			ScopeMetrics: []*gen.OTELScopeMetrics{{Metrics: metrics}},
		}},
	}

	err := validateHooksMetricsPayload(t.Context(), payload)

	require.ErrorContains(t, err, "normalized metric export exceeds maximum size")
}

func TestCodexMetricBudgetIncludesServiceVersionColumn(t *testing.T) {
	t.Parallel()

	version := strings.Repeat("v", 5*constants.MiB+constants.KiB)
	point := func() *gen.OTELNumberDataPoint {
		return &gen.OTELNumberDataPoint{
			AsInt: 1,
			Attributes: []*gen.OTELAttribute{
				{Key: "service.version", Value: &gen.OTELAttributeValue{StringValue: &version}},
			},
		}
	}
	payload := &gen.MetricsPayload{
		ResourceMetrics: []*gen.OTELResourceMetrics{{
			Resource: &gen.OTELResource{
				Attributes: []*gen.OTELResourceAttribute{
					resourceStrAttr("service.name", "codex_cli_rs"),
				},
			},
			ScopeMetrics: []*gen.OTELScopeMetrics{{Metrics: []*gen.OTELMetric{{
				Name: new("codex.turn.count"),
				Sum: &gen.OTELSum{
					AggregationTemporality: 1,
					DataPoints:             []*gen.OTELNumberDataPoint{point(), point()},
				},
			}}}},
		}},
	}

	err := validateHooksMetricsPayload(t.Context(), payload)

	require.ErrorContains(t, err, "normalized metric export exceeds maximum size")
}
