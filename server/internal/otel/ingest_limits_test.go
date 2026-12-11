package otel

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	collectorlogsv1 "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetricsv1 "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	tracev1 "go.opentelemetry.io/proto/otlp/trace/v1"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"
	"google.golang.org/protobuf/proto"

	hooksgen "github.com/speakeasy-api/gram/server/gen/hooks"
	srv "github.com/speakeasy-api/gram/server/gen/http/otel/server"
	gen "github.com/speakeasy-api/gram/server/gen/otel"
	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/otel/enrich"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

type authedOTELTestService struct {
	*Service
	projectID uuid.UUID
}

func (a *authedOTELTestService) APIKeyAuth(ctx context.Context, _ string, _ *security.APIKeyScheme) (context.Context, error) {
	return contextvalues.SetAuthContext(ctx, testOTELAuthContext(a.projectID)), nil
}

func newOTELTestHTTPServer(
	t *testing.T,
	logPublisher gcp.Publisher[*otelv1.InboundLogRecord],
	metricPublisher gcp.Publisher[*otelv1.InboundMetric],
	spanPublisher gcp.Publisher[*otelv1.InboundSpan],
) *httptest.Server {
	t.Helper()

	service := &Service{
		logger:          testenv.NewLogger(t),
		tracer:          testenv.NewTracerProvider(t).Tracer("test"),
		auth:            nil,
		authz:           nil,
		chRepo:          nil,
		logsEnabled:     nil,
		logPublisher:    logPublisher,
		metricPublisher: metricPublisher,
		spanPublisher:   spanPublisher,
		hooksSink:       nil,
	}
	authed := &authedOTELTestService{
		Service:   service,
		projectID: uuid.MustParse(testLogProjectID),
	}

	mux := goahttp.NewMuxer()
	endpoints := gen.NewEndpoints(authed)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(mux, srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, otelErrorFormatter))

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func gzipOTLPBytes(t *testing.T, raw []byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err := writer.Write(raw)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buf.Bytes()
}

func postOTLPExport(t *testing.T, server *httptest.Server, path string, body []byte, contentEncoding string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-protobuf")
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

func validTestSpan(name string) *tracev1.Span {
	traceID := make([]byte, otlpTraceIDSize)
	traceID[0] = 1
	spanID := make([]byte, otlpSpanIDSize)
	spanID[0] = 2
	return &tracev1.Span{
		TraceId:           traceID,
		SpanId:            spanID,
		Name:              name,
		StartTimeUnixNano: 100,
		EndTimeUnixNano:   200,
	}
}

func largeTestResource(valueBytes int) *resourcev1.Resource {
	return &resourcev1.Resource{
		Attributes: []*commonv1.KeyValue{{
			Key: "resource.padding",
			Value: &commonv1.AnyValue{
				Value: &commonv1.AnyValue_StringValue{StringValue: strings.Repeat("x", valueBytes)},
			},
		}},
	}
}

func TestLogsRejectsCompressedExportOverRecordLimit(t *testing.T) {
	t.Parallel()

	records := make([]*logsv1.LogRecord, 10_001)
	for i := range records {
		records[i] = &logsv1.LogRecord{}
	}
	request := &collectorlogsv1.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			Resource: largeTestResource(64 * constants.KiB),
			ScopeLogs: []*logsv1.ScopeLogs{{
				LogRecords: records,
			}},
		}},
	}
	raw, err := proto.Marshal(request)
	require.NoError(t, err)
	require.Less(t, len(raw), MaxOTLPExportBytes)
	compressed := gzipOTLPBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server := newOTELTestHTTPServer(t, publisher, nil, nil)

	status := postOTLPExport(t, server, "/otel/v1/logs", compressed, "gzip")

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestLogsRejectsExpandedNormalizedExportBeforePublishing(t *testing.T) {
	t.Parallel()

	records := make([]*logsv1.LogRecord, 200)
	for i := range records {
		records[i] = &logsv1.LogRecord{}
	}
	request := &collectorlogsv1.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			Resource: largeTestResource(128 * constants.KiB),
			ScopeLogs: []*logsv1.ScopeLogs{{
				LogRecords: records,
			}},
		}},
	}
	raw, err := proto.Marshal(request)
	require.NoError(t, err)
	require.Less(t, len(raw), MaxOTLPExportBytes)
	compressed := gzipOTLPBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server := newOTELTestHTTPServer(t, publisher, nil, nil)

	status := postOTLPExport(t, server, "/otel/v1/logs", compressed, "gzip")

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestTracesRejectsCompressedExportOverSpanLimit(t *testing.T) {
	t.Parallel()

	spans := make([]*tracev1.Span, 10_001)
	for i := range spans {
		spans[i] = validTestSpan("op")
	}
	request := &collectortracev1.ExportTraceServiceRequest{
		ResourceSpans: []*tracev1.ResourceSpans{{
			Resource: largeTestResource(64 * constants.KiB),
			ScopeSpans: []*tracev1.ScopeSpans{{
				Spans: spans,
			}},
		}},
	}
	raw, err := proto.Marshal(request)
	require.NoError(t, err)
	require.Less(t, len(raw), MaxOTLPExportBytes)
	compressed := gzipOTLPBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundSpan]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server := newOTELTestHTTPServer(t, nil, nil, publisher)

	status := postOTLPExport(t, server, "/otel/v1/traces", compressed, "gzip")

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestTracesRejectsExpandedNormalizedExportBeforePublishing(t *testing.T) {
	t.Parallel()

	spans := make([]*tracev1.Span, 200)
	for i := range spans {
		spans[i] = validTestSpan("op")
	}
	request := &collectortracev1.ExportTraceServiceRequest{
		ResourceSpans: []*tracev1.ResourceSpans{{
			Resource: largeTestResource(128 * constants.KiB),
			ScopeSpans: []*tracev1.ScopeSpans{{
				Spans: spans,
			}},
		}},
	}
	raw, err := proto.Marshal(request)
	require.NoError(t, err)
	require.Less(t, len(raw), MaxOTLPExportBytes)
	compressed := gzipOTLPBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundSpan]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server := newOTELTestHTTPServer(t, nil, nil, publisher)

	status := postOTLPExport(t, server, "/otel/v1/traces", compressed, "gzip")

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestTracesRejectsSpanOverMaximumSizeBeforePublishing(t *testing.T) {
	t.Parallel()

	oversized := validTestSpan("oversized")
	oversized.Attributes = []*commonv1.KeyValue{{
		Key: "payload",
		Value: &commonv1.AnyValue{
			Value: &commonv1.AnyValue_BytesValue{BytesValue: make([]byte, 4*constants.MiB)},
		},
	}}
	request := &collectortracev1.ExportTraceServiceRequest{
		ResourceSpans: []*tracev1.ResourceSpans{{
			ScopeSpans: []*tracev1.ScopeSpans{{
				Spans: []*tracev1.Span{validTestSpan("small"), oversized},
			}},
		}},
	}
	raw, err := proto.Marshal(request)
	require.NoError(t, err)
	require.Less(t, len(raw), MaxOTLPExportBytes)

	publisher := gcp.NewMockPublisher[*otelv1.InboundSpan]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server := newOTELTestHTTPServer(t, nil, nil, publisher)

	status := postOTLPExport(t, server, "/otel/v1/traces", raw, "")

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestOTLPIngestRejectsDecompressionBomb(t *testing.T) {
	t.Parallel()

	bomb := gzipOTLPBytes(t, make([]byte, MaxOTLPExportBytes+1))
	require.Less(t, len(bomb), 64*constants.KiB)

	logPublisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	logPublisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	metricPublisher := gcp.NewMockPublisher[*otelv1.InboundMetric]()
	metricPublisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	spanPublisher := gcp.NewMockPublisher[*otelv1.InboundSpan]()
	spanPublisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server := newOTELTestHTTPServer(t, logPublisher, metricPublisher, spanPublisher)

	for _, path := range []string{"/otel/v1/logs", "/otel/v1/metrics", "/otel/v1/traces"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			status := postOTLPExport(t, server, path, bomb, "gzip")
			require.Equal(t, http.StatusRequestEntityTooLarge, status)
		})
	}

	logPublisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
	metricPublisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
	spanPublisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestLogsAcceptsNormalRelayBatch(t *testing.T) {
	t.Parallel()

	const batchSize = 512
	records := make([]*logsv1.LogRecord, batchSize)
	for i := range records {
		records[i] = &logsv1.LogRecord{
			TimeUnixNano:         123,
			ObservedTimeUnixNano: 456,
			Body:                 &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "event"}},
		}
	}
	request := &collectorlogsv1.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			Resource: &resourcev1.Resource{Attributes: []*commonv1.KeyValue{{
				Key:   "service.name",
				Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "relay"}},
			}}},
			ScopeLogs: []*logsv1.ScopeLogs{{
				LogRecords: records,
			}},
		}},
	}
	raw, err := proto.Marshal(request)
	require.NoError(t, err)
	compressed := gzipOTLPBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Times(batchSize)
	server := newOTELTestHTTPServer(t, publisher, nil, nil)

	status := postOTLPExport(t, server, "/otel/v1/logs", compressed, "gzip")

	require.Equal(t, http.StatusOK, status)
	publisher.AssertExpectations(t)
}

func TestTracesAcceptsNormalRelayBatch(t *testing.T) {
	t.Parallel()

	const batchSize = 512
	spans := make([]*tracev1.Span, batchSize)
	for i := range spans {
		spans[i] = validTestSpan("relay.span")
	}
	request := &collectortracev1.ExportTraceServiceRequest{
		ResourceSpans: []*tracev1.ResourceSpans{{
			Resource: &resourcev1.Resource{Attributes: []*commonv1.KeyValue{{
				Key:   "service.name",
				Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "relay"}},
			}}},
			ScopeSpans: []*tracev1.ScopeSpans{{
				Spans: spans,
			}},
		}},
	}
	raw, err := proto.Marshal(request)
	require.NoError(t, err)
	compressed := gzipOTLPBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundSpan]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Times(batchSize)
	server := newOTELTestHTTPServer(t, nil, nil, publisher)

	status := postOTLPExport(t, server, "/otel/v1/traces", compressed, "gzip")

	require.Equal(t, http.StatusOK, status)
	publisher.AssertExpectations(t)
}

func TestOTLPIngestRejectsUnsupportedContentEncoding(t *testing.T) {
	t.Parallel()

	logPublisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	metricPublisher := gcp.NewMockPublisher[*otelv1.InboundMetric]()
	spanPublisher := gcp.NewMockPublisher[*otelv1.InboundSpan]()
	server := newOTELTestHTTPServer(t, logPublisher, metricPublisher, spanPublisher)

	for _, path := range []string{"/otel/v1/logs", "/otel/v1/metrics", "/otel/v1/traces"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			status := postOTLPExport(t, server, path, []byte("{}"), "br")
			require.Equal(t, http.StatusUnsupportedMediaType, status)
		})
	}

	logPublisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
	metricPublisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
	spanPublisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestDecodeOTLPExportsStopOnCanceledContext(t *testing.T) {
	t.Parallel()

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	t.Run("logs", func(t *testing.T) {
		t.Parallel()

		export := &collectorlogsv1.ExportLogsServiceRequest{
			ResourceLogs: []*logsv1.ResourceLogs{{
				ScopeLogs: []*logsv1.ScopeLogs{{
					LogRecords: []*logsv1.LogRecord{{}},
				}},
			}},
		}
		_, err := inboundLogRecordsFromExport(canceledCtx, export, new(otelv1.InboundLogRecord_Provenance))
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("traces", func(t *testing.T) {
		t.Parallel()

		raw, err := proto.Marshal(&collectortracev1.ExportTraceServiceRequest{
			ResourceSpans: []*tracev1.ResourceSpans{{
				ScopeSpans: []*tracev1.ScopeSpans{{
					Spans: []*tracev1.Span{validTestSpan("op")},
				}},
			}},
		})
		require.NoError(t, err)
		_, err = decodeOTLPTraceExport(canceledCtx, raw, new(otelv1.InboundSpan_Provenance))
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("metrics", func(t *testing.T) {
		t.Parallel()

		_, err := inboundMetricsFromExport(canceledCtx, metricRelayTestExport(), new(otelv1.InboundMetric_Provenance))
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestDecodeOTLPExportsRejectExcessiveEmptyContainers(t *testing.T) {
	t.Parallel()

	t.Run("empty resource logs", func(t *testing.T) {
		t.Parallel()

		export := &collectorlogsv1.ExportLogsServiceRequest{
			ResourceLogs: make([]*logsv1.ResourceLogs, MaxOTLPLogRecordsPerExport+1),
		}
		_, err := inboundLogRecordsFromExport(t.Context(), export, new(otelv1.InboundLogRecord_Provenance))
		require.ErrorContains(t, err, "exceeds maximum count")
	})

	t.Run("empty spans", func(t *testing.T) {
		t.Parallel()

		spans := make([]*tracev1.Span, maxOTLPSpansPerExport+1)
		for i := range spans {
			spans[i] = &tracev1.Span{}
		}
		raw, err := proto.Marshal(&collectortracev1.ExportTraceServiceRequest{
			ResourceSpans: []*tracev1.ResourceSpans{{
				ScopeSpans: []*tracev1.ScopeSpans{{Spans: spans}},
			}},
		})
		require.NoError(t, err)
		_, err = decodeOTLPTraceExport(t.Context(), raw, new(otelv1.InboundSpan_Provenance))
		require.ErrorContains(t, err, "exceeds maximum count")
	})
}

func TestMetricsRejectsSumOverDataPointLimitBeforePublishing(t *testing.T) {
	t.Parallel()

	points := make([]*metricsv1.NumberDataPoint, MaxOTLPMetricsPerExport+1)
	for i := range points {
		points[i] = &metricsv1.NumberDataPoint{
			TimeUnixNano: 100,
			Value:        &metricsv1.NumberDataPoint_AsInt{AsInt: 1},
		}
	}
	request := &collectormetricsv1.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricsv1.ResourceMetrics{{
			Resource: &resourcev1.Resource{Attributes: []*commonv1.KeyValue{{
				Key:   "service.name",
				Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "codex_cli_rs"}},
			}}},
			ScopeMetrics: []*metricsv1.ScopeMetrics{{
				Metrics: []*metricsv1.Metric{{
					Name: "codex.tool.call",
					Data: &metricsv1.Metric_Sum{Sum: &metricsv1.Sum{
						AggregationTemporality: metricsv1.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
						DataPoints:             points,
					}},
				}},
			}},
		}},
	}
	raw, err := proto.Marshal(request)
	require.NoError(t, err)
	require.Less(t, len(raw), MaxOTLPExportBytes)
	compressed := gzipOTLPBytes(t, raw)

	publisher := gcp.NewMockPublisher[*otelv1.InboundMetric]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	server := newOTELTestHTTPServer(t, nil, publisher, nil)

	status := postOTLPExport(t, server, "/otel/v1/metrics", compressed, "gzip")

	require.Equal(t, http.StatusBadRequest, status)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestPreflightOTLPProtobufChecksCountsAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("rejects over-count log records", func(t *testing.T) {
		t.Parallel()

		records := make([]*logsv1.LogRecord, MaxOTLPLogRecordsPerExport+1)
		for i := range records {
			records[i] = &logsv1.LogRecord{}
		}
		raw, err := proto.Marshal(&collectorlogsv1.ExportLogsServiceRequest{
			ResourceLogs: []*logsv1.ResourceLogs{{
				ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: records}},
			}},
		})
		require.NoError(t, err)
		err = preflightOTLPProtobuf(t.Context(), raw, MaxOTLPLogRecordsPerExport, "log", "log records", false)
		require.ErrorContains(t, err, "exceeds maximum count")
	})

	t.Run("stops on canceled context", func(t *testing.T) {
		t.Parallel()

		raw, err := proto.Marshal(&collectortracev1.ExportTraceServiceRequest{
			ResourceSpans: []*tracev1.ResourceSpans{{
				ScopeSpans: []*tracev1.ScopeSpans{{Spans: []*tracev1.Span{validTestSpan("op")}}},
			}},
		})
		require.NoError(t, err)
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		err = preflightOTLPProtobuf(canceledCtx, raw, maxOTLPSpansPerExport, "trace", "spans", false)
		require.ErrorIs(t, err, context.Canceled)
	})
}

type validatingHooksSink struct {
	validateErr  error
	validateHits int
	ingestHits   int
}

func (*validatingHooksSink) IngestOTLPLogs(context.Context, *hooksgen.LogsPayload) {}

func (s *validatingHooksSink) IngestOTLPMetrics(context.Context, *hooksgen.MetricsPayload) {
	s.ingestHits++
}

func (s *validatingHooksSink) ValidateOTLPMetrics(context.Context, *hooksgen.MetricsPayload) error {
	s.validateHits++
	return s.validateErr
}

func TestMetricsChecksHooksSinkValidatorBeforePublishing(t *testing.T) {
	t.Parallel()

	request := metricRelayTestExport()
	raw, err := proto.Marshal(request)
	require.NoError(t, err)

	publisher := gcp.NewMockPublisher[*otelv1.InboundMetric]()
	publisher.On("Publish", mock.Anything, mock.Anything).Return(gcp.NewSuccessPublishResult()).Maybe()
	sink := &validatingHooksSink{
		validateErr:  io.ErrShortBuffer,
		validateHits: 0,
		ingestHits:   0,
	}
	service := &Service{
		logger:          testenv.NewLogger(t),
		tracer:          testenv.NewTracerProvider(t).Tracer("test"),
		auth:            nil,
		authz:           nil,
		chRepo:          nil,
		logsEnabled:     nil,
		logPublisher:    nil,
		metricPublisher: publisher,
		spanPublisher:   nil,
		hooksSink:       sink,
	}
	authed := &authedOTELTestService{
		Service:   service,
		projectID: uuid.MustParse(testLogProjectID),
	}

	mux := goahttp.NewMuxer()
	endpoints := gen.NewEndpoints(authed)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(mux, srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, otelErrorFormatter))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	status := postOTLPExport(t, server, "/otel/v1/metrics", raw, "")

	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, 1, sink.validateHits)
	require.Equal(t, 0, sink.ingestHits)
	publisher.AssertNotCalled(t, "Publish", mock.Anything, mock.Anything)
}

func TestAcceptedSpanFitsRelayAfterNormalization(t *testing.T) {
	t.Parallel()

	buildInbound := func(nameBytes int, attrPaddingBytes int) *otelv1.InboundSpan {
		t.Helper()

		name := strings.Repeat("n", nameBytes)
		paddingKey := "payload.padding"
		paddingVal := strings.Repeat("p", attrPaddingBytes)
		start := uint64(100)
		end := uint64(200)
		source := ProvenanceSource
		orgID := testLogOrganizationID
		projectID := testLogProjectID
		return (&otelv1.InboundSpan_builder{
			TraceId:           bytes.Repeat([]byte{1}, otlpTraceIDSize),
			SpanId:            bytes.Repeat([]byte{2}, otlpSpanIDSize),
			Name:              &name,
			StartTimeUnixNano: &start,
			EndTimeUnixNano:   &end,
			Attributes: []*otelv1.InboundSpan_KeyValue{
				(&otelv1.InboundSpan_KeyValue_builder{
					Key: &paddingKey,
					Value: (&otelv1.InboundSpan_AnyValue_builder{
						StringValue: &paddingVal,
					}).Build(),
				}).Build(),
			},
			Provenance: (&otelv1.InboundSpan_Provenance_builder{
				Source:         &source,
				OrganizationId: &orgID,
				ProjectId:      &projectID,
			}).Build(),
		}).Build()
	}

	t.Run("rejects span whose enriched copy exceeds budget", func(t *testing.T) {
		t.Parallel()

		// Raw size fits maxOTLPSpanBytes, while copying Name into
		// speakeasy.agent.raw_event_name pushes the normalized span over budget.
		inbound := buildInbound(300*constants.KiB, maxOTLPSpanBytes-310*constants.KiB)
		require.Less(t, proto.Size(inbound), maxOTLPSpanBytes)

		err := validateInboundSpan(inbound)
		require.ErrorContains(t, err, "size")
	})

	t.Run("accepted span with long name fits relay export after normalization", func(t *testing.T) {
		t.Parallel()

		inbound := buildInbound(300*constants.KiB, maxOTLPSpanBytes-620*constants.KiB)
		require.NoError(t, validateInboundSpan(inbound))

		enrichers := append([]enrich.SpanEnricher{
			enrich.NewSpanTenancy(),
			enrich.NewSpanTokens(),
		}, enrich.SpanAgentAttributes(aivendorstest.NewStore())...)
		normalized, err := transformInboundSpan(
			t.Context(),
			enrich.NewInstruments(testenv.NewLogger(t), testenv.NewMeterProvider(t)),
			inbound,
			enrichers,
		)
		require.NoError(t, err)

		request, err := newRelayExportRequest([]*otelv1.Span{normalized}, true)
		require.NoError(t, err)
		require.LessOrEqual(t, proto.Size(request), maxSpanRelayExportBytes)
	})
}
