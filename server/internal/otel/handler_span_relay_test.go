package otel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	collectortracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

type capturedRelayRequest struct {
	customer    string
	path        string
	contentType string
	bodySize    int
	request     *collectortracev1.ExportTraceServiceRequest
	err         error
}

type relayRequestCapture struct {
	mu       sync.Mutex
	requests []capturedRelayRequest
}

func (c *relayRequestCapture) handler(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	request := &collectortracev1.ExportTraceServiceRequest{}
	if err == nil {
		err = proto.Unmarshal(body, request)
	}

	c.mu.Lock()
	c.requests = append(c.requests, capturedRelayRequest{
		customer:    r.Header.Get("X-Customer"),
		path:        r.URL.Path,
		contentType: r.Header.Get("Content-Type"),
		bodySize:    len(body),
		request:     request,
		err:         err,
	})
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (c *relayRequestCapture) snapshot() []capturedRelayRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

func TestSpanRelayHandlerGroupsByProvenanceAndCachesDestinations(t *testing.T) {
	t.Parallel()

	capture := &relayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)
	handler := newRelayTestHandler(t, testenv.NewMeterProvider(t))
	destinationA := cacheRelayTestDestination(t, handler, "org-a", testLogProjectID, server.URL, map[string]string{"X-Customer": "a"})
	cacheRelayTestDestination(t, handler, "org-a", testLogOtherProjectID, server.URL, map[string]string{"X-Customer": "a"})
	cacheRelayTestDestination(t, handler, "org-b", testLogProjectID, server.URL, map[string]string{"X-Customer": "b"})
	require.Equal(t, 10*time.Second, destinationA.httpClient.Timeout)

	messages, failures := relayTestMessages(
		relayTestSpan("a-1", "org-a", testLogProjectID),
		relayTestSpan("a-2", "org-a", testLogProjectID),
		relayTestSpan("a-3", "org-a", testLogOtherProjectID),
		relayTestSpan("b-1", "org-b", testLogProjectID),
	)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}

	// A second batch must stay on the in-memory destination cache: this handler
	// has no database connection, so a miss would fail the test.
	messages, failures = relayTestMessages(relayTestSpan("a-4", "org-a", testLogProjectID))
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.NoError(t, failures[0])

	requests := capture.snapshot()
	require.Len(t, requests, 4)
	groupedNames := make(map[string][]string)
	for _, captured := range requests {
		require.NoError(t, captured.err)
		require.Equal(t, "/v1/traces", captured.path)
		require.Equal(t, "application/x-protobuf", captured.contentType)

		names := relayRequestSpanNames(captured.request)
		slices.Sort(names)
		groupedNames[captured.customer] = append(groupedNames[captured.customer], names...)
		if slices.Equal(names, []string{"a-1", "a-2"}) {
			require.Len(t, captured.request.GetResourceSpans(), 1)
			require.Len(t, captured.request.GetResourceSpans()[0].GetScopeSpans(), 1)
			require.Len(t, captured.request.GetResourceSpans()[0].GetScopeSpans()[0].GetSpans(), 2)
		}
	}
	slices.Sort(groupedNames["a"])
	slices.Sort(groupedNames["b"])
	require.Equal(t, []string{"a-1", "a-2", "a-3", "a-4"}, groupedNames["a"])
	require.Equal(t, []string{"b-1"}, groupedNames["b"])
}

func TestNewRelayExportRequestDiscardsGramOnlySpanFields(t *testing.T) {
	t.Parallel()

	organizationID := "internal-organization-id"
	projectID := "internal-project-id"
	span := relayTestSpan("test-span", organizationID, projectID)
	provenance := span.GetProvenance()
	provenance.SetOrganizationSlug("internal-organization-slug")
	provenance.SetProjectSlug("internal-project-slug")
	provenance.SetApiKeyId("internal-api-key-id")
	provenance.SetApiKeyName("internal-api-key-name")

	futureOTLPField := protowire.AppendTag(nil, 17, protowire.BytesType)
	futureOTLPField = protowire.AppendString(futureOTLPField, "future-otlp-value")
	futureGramField := protowire.AppendTag(nil, 1006, protowire.BytesType)
	futureGramField = protowire.AppendString(futureGramField, "internal-future-value")
	span.ProtoReflect().SetUnknown(append(futureOTLPField, futureGramField...))

	request, err := newRelayExportRequest([]*otelv1.Span{span}, true)
	require.NoError(t, err)
	require.Len(t, request.GetResourceSpans(), 1)
	require.Len(t, request.GetResourceSpans()[0].GetScopeSpans(), 1)
	require.Len(t, request.GetResourceSpans()[0].GetScopeSpans()[0].GetSpans(), 1)

	converted := request.GetResourceSpans()[0].GetScopeSpans()[0].GetSpans()[0]
	require.Equal(t, futureOTLPField, []byte(converted.ProtoReflect().GetUnknown()))

	encoded, err := proto.Marshal(request)
	require.NoError(t, err)
	for _, internalValue := range []string{
		organizationID,
		projectID,
		"internal-organization-slug",
		"internal-project-slug",
		"internal-api-key-id",
		"internal-api-key-name",
		"internal-future-value",
	} {
		require.NotContains(t, string(encoded), internalValue)
	}
}

func TestSpanRelayExportRedactsSensitiveContentWithoutMutatingSource(t *testing.T) {
	t.Parallel()

	span := relayTestSpan("redacted", testLogOrganizationID, testLogProjectID)
	span.SetAttributes([]*otelv1.Span_KeyValue{
		relayTestSpanAttribute("gen_ai.input.messages", "input"),
		relayTestSpanAttribute("gen_ai.output.messages", "output"),
		relayTestSpanAttribute("user_prompt", "user"),
		relayTestSpanAttribute("prompt", "prompt"),
		relayTestSpanAttribute("model", "preserved"),
	})
	before := proto.Clone(span)

	request, err := newRelayExportRequest([]*otelv1.Span{span}, false)
	require.NoError(t, err)
	require.True(t, proto.Equal(before, span))

	converted := request.GetResourceSpans()[0].GetScopeSpans()[0].GetSpans()[0]
	require.Len(t, converted.GetAttributes(), 5)
	for _, attribute := range converted.GetAttributes()[:4] {
		require.Equal(t, redactedSensitiveDataValue, attribute.GetValue().GetStringValue())
	}
	require.Equal(t, "model", converted.GetAttributes()[4].GetKey())
	require.Equal(t, "preserved", converted.GetAttributes()[4].GetValue().GetStringValue())
}

func TestSpanRelayExportIncludesSensitiveContent(t *testing.T) {
	t.Parallel()

	span := relayTestSpan("included", testLogOrganizationID, testLogProjectID)
	span.SetAttributes([]*otelv1.Span_KeyValue{
		relayTestSpanAttribute("gen_ai.input.messages", "input"),
		relayTestSpanAttribute("gen_ai.output.messages", "output"),
		relayTestSpanAttribute("user_prompt", "user"),
		relayTestSpanAttribute("prompt", "prompt"),
		relayTestSpanAttribute("model", "preserved"),
	})

	request, err := newRelayExportRequest([]*otelv1.Span{span}, true)
	require.NoError(t, err)

	converted := request.GetResourceSpans()[0].GetScopeSpans()[0].GetSpans()[0]
	require.Len(t, converted.GetAttributes(), 5)
}

func TestSpanRelayHandlerMetricRecordersIgnoreUnavailableCounters(t *testing.T) {
	t.Parallel()

	handler := &SpanRelayHandler{
		logger:       nil,
		spansDropped: nil,
		spansFailed:  nil,
		relay:        nil,
	}
	require.NotPanics(t, func() {
		handler.recordDroppedSpans(t.Context(), 1, relayReasonInvalid)
	})
	require.NotPanics(t, func() {
		handler.recordFailedSpans(t.Context(), 1, relayReasonNetworkError)
	})
}

func TestSpanRelayHandlerCountsInvalidAndMissingDestinationDrops(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, meterProvider.Shutdown(context.Background())) })
	handler := newRelayTestHandler(t, meterProvider)
	missingKey := relayTestRouteKey("org-a", testLogProjectID)
	handler.relay.destinationCache[missingKey] = cachedRelayDestination{
		destination: nil,
		expiresAt:   time.Now().Add(time.Hour),
	}

	messages, failures := relayTestMessages(
		nil,
		(&otelv1.Span_builder{}).Build(),
		relayTestSpan("empty-org", "", testLogProjectID),
		relayTestSpan("missing-project", "org-a", ""),
		relayTestSpan("malformed", "org-a", "malformed"),
		relayTestSpan("missing-1", "org-a", testLogProjectID),
		relayTestSpan("missing-2", "org-a", testLogProjectID),
	)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}

	require.Equal(t, int64(5), relaySpanCount(t, reader, meterSpanRelaySpansDropped, relayReasonInvalid))
	require.Equal(t, int64(2), relaySpanCount(t, reader, meterSpanRelaySpansDropped, relayReasonNoDestination))
}

func TestSpanRelayHandlerFailsOnlyMessagesForFailedDestination(t *testing.T) {
	t.Parallel()

	var failedRequests atomic.Int64
	failedServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		failedRequests.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(failedServer.Close)
	successCapture := &relayRequestCapture{mu: sync.Mutex{}, requests: nil}
	successServer := httptest.NewServer(http.HandlerFunc(successCapture.handler))
	t.Cleanup(successServer.Close)

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, meterProvider.Shutdown(context.Background())) })
	handler := newRelayTestHandler(t, meterProvider)
	cacheRelayTestDestination(t, handler, "org-a", testLogProjectID, failedServer.URL, nil)
	cacheRelayTestDestination(t, handler, "org-a", testLogOtherProjectID, successServer.URL, nil)

	messages, failures := relayTestMessages(
		relayTestSpan("failed", "org-a", testLogProjectID),
		relayTestSpan("delivered", "org-a", testLogOtherProjectID),
	)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.ErrorContains(t, failures[0], "503 Service Unavailable")
	require.NoError(t, failures[1])
	require.Len(t, successCapture.snapshot(), 1)
	require.Equal(t, int64(2), failedRequests.Load(), "Guardian should make one retry before Pub/Sub stages redelivery")
	require.Equal(t, int64(1), relaySpanCount(t, reader, meterSpanRelaySpansFailed, relayReasonHTTP5xx))
}

func TestSpanRelayHandlerDropsPermanentHTTPFailureWithoutRetry(t *testing.T) {
	t.Parallel()

	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, meterProvider.Shutdown(context.Background())) })
	handler := newRelayTestHandler(t, meterProvider)
	cacheRelayTestDestination(t, handler, "org-a", testLogProjectID, server.URL, nil)

	messages, failures := relayTestMessages(relayTestSpan("rejected", "org-a", testLogProjectID))
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.NoError(t, failures[0])
	require.Equal(t, int64(1), requests.Load())
	require.Equal(
		t,
		int64(1),
		relaySpanCount(t, reader, meterSpanRelaySpansDropped, relayReasonPermanentHTTPError),
	)
}

func TestSpanRelayHandlerRetriesRateLimitFailure(t *testing.T) {
	t.Parallel()

	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, meterProvider.Shutdown(context.Background())) })
	handler := newRelayTestHandler(t, meterProvider)
	cacheRelayTestDestination(t, handler, "org-a", testLogProjectID, server.URL, nil)

	messages, failures := relayTestMessages(relayTestSpan("rate-limited", "org-a", testLogProjectID))
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.ErrorContains(t, failures[0], "429 Too Many Requests")
	require.Equal(t, int64(2), requests.Load())
	require.Equal(
		t,
		int64(1),
		relaySpanCount(t, reader, meterSpanRelaySpansFailed, relayReasonHTTP4xx),
	)
}

func relayTestMessages(spans ...*otelv1.Span) ([]spanRelayMessage, []error) {
	failures := make([]error, len(spans))
	messages := make([]spanRelayMessage, len(spans))
	for i, span := range spans {
		index := i
		messages[i] = spanRelayMessage{
			span: span,
			fail: func(err error) {
				failures[index] = err
			},
		}
	}
	return messages, failures
}
func newRelayTestHandler(t *testing.T, meterProvider metric.MeterProvider) *SpanRelayHandler {
	t.Helper()
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	return NewSpanRelayHandler(
		testenv.NewLogger(t),
		meterProvider,
		nil,
		testenv.NewEncryptionClient(t),
		policy,
	)
}

func cacheRelayTestDestination(
	t *testing.T,
	handler *SpanRelayHandler,
	organizationID string,
	projectID string,
	baseURL string,
	headers map[string]string,
) *relayDestination {
	t.Helper()
	key := relayTestRouteKey(organizationID, projectID)
	destination, err := handler.relay.newDestination(key, baseURL, headers, true)
	require.NoError(t, err)
	handler.relay.destinationCache[key] = cachedRelayDestination{
		destination: destination,
		expiresAt:   time.Now().Add(time.Hour),
	}
	return destination
}

func relaySpanCount(
	t *testing.T,
	reader *sdkmetric.ManualReader,
	metricName string,
	reason relayReason,
) int64 {
	t.Helper()
	var resourceMetrics metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &resourceMetrics))
	for _, scopeMetrics := range resourceMetrics.ScopeMetrics {
		for _, candidate := range scopeMetrics.Metrics {
			if candidate.Name != metricName {
				continue
			}
			sum, ok := candidate.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, point := range sum.DataPoints {
				value, ok := point.Attributes.Value(attr.ReasonKey)
				if ok && value.AsString() == string(reason) {
					return point.Value
				}
			}
		}
	}
	return 0
}

func relayTestSpanAttribute(key, value string) *otelv1.Span_KeyValue {
	return (&otelv1.Span_KeyValue_builder{
		Key:   &key,
		Value: (&otelv1.Span_AnyValue_builder{StringValue: &value}).Build(),
	}).Build()
}

func relayTestSpan(name, organizationID, projectID string) *otelv1.Span {
	resourceSchemaURL := "https://opentelemetry.io/schemas/1.27.0"
	scopeSchemaURL := "https://opentelemetry.io/schemas/1.28.0"
	return (&otelv1.Span_builder{
		TraceId:           []byte{1},
		SpanId:            []byte(name),
		Name:              &name,
		StartTimeUnixNano: new(uint64(1)),
		EndTimeUnixNano:   new(uint64(2)),
		Resource:          (&otelv1.Span_Resource_builder{Attributes: nil}).Build(),
		ResourceSchemaUrl: &resourceSchemaURL,
		Scope: (&otelv1.Span_InstrumentationScope_builder{
			Name: new("test-scope"),
		}).Build(),
		ScopeSchemaUrl: &scopeSchemaURL,
		Provenance: (&otelv1.Span_Provenance_builder{
			Source:         new("test"),
			OrganizationId: &organizationID,
			ProjectId:      &projectID,
		}).Build(),
	}).Build()
}

func TestSpanRelayHandlerSplitsOversizedBatchesBySerializedSize(t *testing.T) {
	t.Parallel()

	capture := &relayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)
	handler := newRelayTestHandler(t, testenv.NewMeterProvider(t))
	cacheRelayTestDestination(t, handler, "org-a", testLogProjectID, server.URL, nil)

	payloadBytes := maxOTLPSpanBytes / 2
	spans := make([]*otelv1.Span, 3)
	for i := range spans {
		span := relayTestSpan("span-"+string(rune('a'+i)), "org-a", testLogProjectID)
		span.SetAttributes([]*otelv1.Span_KeyValue{
			relayTestSpanAttribute("payload", strings.Repeat("x", payloadBytes)),
		})
		require.LessOrEqual(t, proto.Size(span), maxOTLPSpanBytes)
		spans[i] = span
	}

	messages, failures := relayTestMessages(spans...)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}

	requests := capture.snapshot()
	require.Greater(t, len(requests), 1)
	var delivered []string
	for _, captured := range requests {
		require.NoError(t, captured.err)
		require.LessOrEqual(t, captured.bodySize, maxSpanRelayExportBytes)
		delivered = append(delivered, relayRequestSpanNames(captured.request)...)
	}
	slices.Sort(delivered)
	require.Equal(t, []string{"span-a", "span-b", "span-c"}, delivered)
}

func TestSpanRelayHandlerKeepsNeighborsOfOversizedSpan(t *testing.T) {
	t.Parallel()

	capture := &relayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)
	reader := sdkmetric.NewManualReader()
	handler := newRelayTestHandler(t, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	cacheRelayTestDestination(t, handler, "org-a", testLogProjectID, server.URL, nil)

	oversized := relayTestSpan("oversized", "org-a", testLogProjectID)
	oversized.SetAttributes([]*otelv1.Span_KeyValue{
		relayTestSpanAttribute("payload", strings.Repeat("x", maxSpanRelayExportBytes)),
	})
	messages, failures := relayTestMessages(
		relayTestSpan("before", "org-a", testLogProjectID),
		oversized,
		relayTestSpan("after", "org-a", testLogProjectID),
	)

	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}

	requests := capture.snapshot()
	var delivered []string
	for _, captured := range requests {
		require.NoError(t, captured.err)
		require.LessOrEqual(t, captured.bodySize, maxSpanRelayExportBytes)
		delivered = append(delivered, relayRequestSpanNames(captured.request)...)
	}
	slices.Sort(delivered)
	require.Equal(t, []string{"after", "before"}, delivered)
	require.Equal(t, int64(1), relaySpanCount(t, reader, meterSpanRelaySpansDropped, relayReasonInvalid))
}

func relayRequestSpanNames(request *collectortracev1.ExportTraceServiceRequest) []string {
	var names []string
	for _, resourceSpans := range request.GetResourceSpans() {
		for _, scopeSpans := range resourceSpans.GetScopeSpans() {
			for _, span := range scopeSpans.GetSpans() {
				names = append(names, span.GetName())
			}
		}
	}
	return names
}
