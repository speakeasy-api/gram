package otel

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"go.opentelemetry.io/otel/metric"
	collectorlogsv1 "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/dataexports"
	dataexportsrepo "github.com/speakeasy-api/gram/server/internal/dataexports/repo"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/otel/dialect"
	"github.com/speakeasy-api/gram/server/internal/otel/enrich"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type capturedLogRelayRequest struct {
	customer    string
	path        string
	contentType string
	bodySize    int
	request     *collectorlogsv1.ExportLogsServiceRequest
	err         error
}

type logRelayRequestCapture struct {
	mu       sync.Mutex
	requests []capturedLogRelayRequest
}

func (c *logRelayRequestCapture) handler(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	request := &collectorlogsv1.ExportLogsServiceRequest{}
	if err == nil {
		err = proto.Unmarshal(body, request)
	}

	c.mu.Lock()
	c.requests = append(c.requests, capturedLogRelayRequest{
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

func (c *logRelayRequestCapture) snapshot() []capturedLogRelayRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

func TestGroupLogsByProvenanceRejectsInvalidProjectIDs(t *testing.T) {
	t.Parallel()

	messages, _ := logRelayTestMessages(
		nil,
		(&otelv1.LogRecord_builder{}).Build(),
		relayTestLogRecord("empty-org", "", testLogProjectID, 0),
		relayTestLogRecord("missing-project", testLogOrganizationID, "", 0),
		relayTestLogRecord("malformed-project", testLogOrganizationID, "malformed", 0),
		relayTestLogRecord("valid", testLogOrganizationID, testLogProjectID, 0),
	)

	groups, invalid := groupLogsByProvenance(messages)
	require.Equal(t, 5, invalid)
	require.Len(t, groups, 1)
	require.Equal(t, uuid.MustParse(testLogProjectID), groups[0].key.projectID)
}

func TestLogRelayHandlerFailsOnlyProjectWithMalformedDestinationHeaders(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)

	db, enc, _ := newRelayRouteTest(t, "/v1/logs")
	malformedProjectID := createRelayTestProject(t, db, "org-test")
	healthyProjectID := createRelayTestProject(t, db, "org-test")
	malformedDestination := createRelayTestDestination(
		t,
		db,
		"org-test",
		malformedProjectID,
		"https://collector.example.test",
		pgtype.Text{String: "not-valid-ciphertext", Valid: true},
		"exclude",
	)
	healthyDestination := createRelayTestDestination(
		t,
		db,
		"org-test",
		healthyProjectID,
		server.URL,
		encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "healthy"}),
		"include",
	)
	createRelayTestRoute(t, db, "org-test", malformedProjectID, dataexports.DataSourceProductTelemetry, true, uuid.NullUUID{UUID: malformedDestination.ID, Valid: true})
	createRelayTestRoute(t, db, "org-test", healthyProjectID, dataexports.DataSourceProductTelemetry, true, uuid.NullUUID{UUID: healthyDestination.ID, Valid: true})

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	handler := NewLogRelayHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), db, enc, policy)
	messages, failures := logRelayTestMessages(
		relayTestLogRecord("malformed", "org-test", malformedProjectID.String(), 0),
		relayTestLogRecord("healthy", "org-test", healthyProjectID.String(), 0),
	)

	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.ErrorContains(t, failures[0], "decrypt destination headers")
	require.NoError(t, failures[1])
	requests := capture.snapshot()
	require.Len(t, requests, 1)
	require.Equal(t, "healthy", requests[0].customer)
	require.Equal(t, []string{"healthy"}, relayRequestLogBodies(requests[0].request))
}

func TestLogRelayHandlerGroupsByProvenanceAndCachesDestinations(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)
	handler := newLogRelayTestHandler(t, testenv.NewMeterProvider(t))
	destinationA := cacheLogRelayTestDestination(t, handler, testLogOrganizationID, testLogProjectID, server.URL, map[string]string{"X-Customer": "a"}, true)
	cacheLogRelayTestDestination(t, handler, testLogOrganizationID, testLogOtherProjectID, server.URL, map[string]string{"X-Customer": "a"}, true)
	cacheLogRelayTestDestination(t, handler, testLogOtherOrganizationID, testLogProjectID, server.URL, map[string]string{"X-Customer": "b"}, true)
	require.Equal(t, 10*time.Second, destinationA.httpClient.Timeout)

	messages, failures := logRelayTestMessages(
		relayTestLogRecord("a-1", testLogOrganizationID, testLogProjectID, 0),
		relayTestLogRecord("a-2", testLogOrganizationID, testLogProjectID, 0),
		relayTestLogRecord("a-3", testLogOrganizationID, testLogOtherProjectID, 0),
		relayTestLogRecord("b-1", testLogOtherOrganizationID, testLogProjectID, 0),
	)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}

	messages, failures = logRelayTestMessages(relayTestLogRecord("a-4", testLogOrganizationID, testLogProjectID, 0))
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.NoError(t, failures[0])

	requests := capture.snapshot()
	require.Len(t, requests, 4)
	groupedBodies := make(map[string][]string)
	for _, captured := range requests {
		require.NoError(t, captured.err)
		require.Equal(t, "/v1/logs", captured.path)
		require.Equal(t, "application/x-protobuf", captured.contentType)

		bodies := relayRequestLogBodies(captured.request)
		slices.Sort(bodies)
		groupedBodies[captured.customer] = append(groupedBodies[captured.customer], bodies...)
		if slices.Equal(bodies, []string{"a-1", "a-2"}) {
			require.Len(t, captured.request.GetResourceLogs(), 1)
			require.Len(t, captured.request.GetResourceLogs()[0].GetScopeLogs(), 1)
			require.Len(t, captured.request.GetResourceLogs()[0].GetScopeLogs()[0].GetLogRecords(), 2)
		}
	}
	slices.Sort(groupedBodies["a"])
	slices.Sort(groupedBodies["b"])
	require.Equal(t, []string{"a-1", "a-2", "a-3", "a-4"}, groupedBodies["a"])
	require.Equal(t, []string{"b-1"}, groupedBodies["b"])
}

func TestLogRelayHandlerRightSizesLargeBatchWithoutMixingOrganizations(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)
	handler := newLogRelayTestHandler(t, testenv.NewMeterProvider(t))

	type organizationSpec struct {
		customer       string
		organizationID string
		projectID      string
		recordCount    int
	}
	specs := []organizationSpec{
		{customer: "a", organizationID: testLogOrganizationID, projectID: testLogProjectID, recordCount: 5},
		{customer: "b", organizationID: testLogOtherOrganizationID, projectID: testLogOtherProjectID, recordCount: 4},
		{customer: "c", organizationID: testLogThirdOrganizationID, projectID: testLogThirdProjectID, recordCount: 7},
	}

	recordBodyBytes := maxOTLPLogRecordBytes / 3
	expectedNames := make(map[string][]string, len(specs))
	records := make([]*otelv1.LogRecord, 0, 16)
	for _, spec := range specs {
		cacheLogRelayTestDestination(t, handler, spec.organizationID, spec.projectID, server.URL, map[string]string{"X-Customer": spec.customer}, true)
		for index := range spec.recordCount {
			name := fmt.Sprintf("%s-%d", spec.customer, index)
			record := relayTestLogRecord(name, spec.organizationID, spec.projectID, recordBodyBytes)
			require.LessOrEqual(t, proto.Size(record), maxOTLPLogRecordBytes)
			records = append(records, record)
			expectedNames[spec.customer] = append(expectedNames[spec.customer], name)
		}
	}

	messages, failures := logRelayTestMessages(records...)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}

	deliveredNames := make(map[string][]string, len(specs))
	batchSizes := make(map[string][]int, len(specs))
	requests := capture.snapshot()
	require.Len(t, requests, 7)
	for _, captured := range requests {
		require.NoError(t, captured.err)
		require.LessOrEqual(t, captured.bodySize, maxLogRelayExportBytes)
		names := relayRequestLogEventNames(captured.request)
		require.NotEmpty(t, names)
		for _, name := range names {
			require.Contains(t, expectedNames[captured.customer], name)
		}
		deliveredNames[captured.customer] = append(deliveredNames[captured.customer], names...)
		batchSizes[captured.customer] = append(batchSizes[captured.customer], len(names))
	}

	for customer, expected := range expectedNames {
		slices.Sort(expected)
		slices.Sort(deliveredNames[customer])
		slices.Sort(batchSizes[customer])
		require.Equal(t, expected, deliveredNames[customer])
	}
	require.Equal(t, []int{2, 3}, batchSizes["a"])
	require.Equal(t, []int{1, 3}, batchSizes["b"])
	require.Equal(t, []int{1, 3, 3}, batchSizes["c"])
}

func TestLogRelayHandlerLimitsDestinationRequestsToFourMiB(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)
	handler := newLogRelayTestHandler(t, testenv.NewMeterProvider(t))
	cacheLogRelayTestDestination(t, handler, testLogOrganizationID, testLogProjectID, server.URL, nil, true)

	recordBodyBytes := maxOTLPLogRecordBytes / 2
	records := []*otelv1.LogRecord{
		relayTestLogRecord("large-1", testLogOrganizationID, testLogProjectID, recordBodyBytes),
		relayTestLogRecord("large-2", testLogOrganizationID, testLogProjectID, recordBodyBytes),
		relayTestLogRecord("large-3", testLogOrganizationID, testLogProjectID, recordBodyBytes),
		relayTestLogRecord("large-4", testLogOrganizationID, testLogProjectID, recordBodyBytes),
		relayTestLogRecord("large-5", testLogOrganizationID, testLogProjectID, recordBodyBytes),
	}
	for _, record := range records {
		record.SetAttributes([]*otelv1.LogRecord_KeyValue{
			relayTestLogAttribute("prompt", "filtered"),
		})
	}
	for _, record := range records {
		require.LessOrEqual(t, proto.Size(record), maxOTLPLogRecordBytes)
	}
	messages, failures := logRelayTestMessages(records...)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}

	requests := capture.snapshot()
	require.Len(t, requests, 3)
	deliveredRecords := 0
	for _, captured := range requests {
		require.NoError(t, captured.err)
		require.LessOrEqual(t, captured.bodySize, maxLogRelayExportBytes)
		for _, resourceLogs := range captured.request.GetResourceLogs() {
			for _, scopeLogs := range resourceLogs.GetScopeLogs() {
				for _, record := range scopeLogs.GetLogRecords() {
					require.Len(t, record.GetAttributes(), 1)
					require.Equal(t, "prompt", record.GetAttributes()[0].GetKey())
					require.Equal(t, "filtered", record.GetAttributes()[0].GetValue().GetStringValue())
					deliveredRecords++
				}
			}
		}
	}
	require.Equal(t, len(records), deliveredRecords)
}

func TestLogRelayDestinationRejectsRequestOverFourMiB(t *testing.T) {
	t.Parallel()

	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	handler := newLogRelayTestHandler(t, testenv.NewMeterProvider(t))
	destination := cacheLogRelayTestDestination(t, handler, testLogOrganizationID, testLogProjectID, server.URL, nil, true)
	request, err := newLogRelayExportRequest([]*otelv1.LogRecord{
		relayTestLogRecord("oversized", testLogOrganizationID, testLogProjectID, maxLogRelayExportBytes),
	}, true)
	require.NoError(t, err)

	_, err = destination.export(t.Context(), request, maxLogRelayExportBytes)

	require.ErrorContains(t, err, "limit is 4194304")
	require.Zero(t, requests.Load())
}

func TestLogRelayHandlerFailsMessagesForRetryableDestination(t *testing.T) {
	t.Parallel()

	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	handler := newLogRelayTestHandler(t, testenv.NewMeterProvider(t))
	cacheLogRelayTestDestination(t, handler, testLogOrganizationID, testLogProjectID, server.URL, nil, true)

	messages, failures := logRelayTestMessages(
		relayTestLogRecord("failed", testLogOrganizationID, testLogProjectID, 0),
	)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.ErrorContains(t, failures[0], "503 Service Unavailable")
	require.Equal(t, int64(2), requests.Load(), "Guardian should make one retry before Pub/Sub stages redelivery")
}

func TestNewLogRelayExportRequestDiscardsGramOnlyFields(t *testing.T) {
	t.Parallel()

	record := relayTestLogRecord("visible", testLogOrganizationID, testLogProjectID, 0)
	futureOTLPField := protowire.AppendTag(nil, 13, protowire.BytesType)
	futureOTLPField = protowire.AppendString(futureOTLPField, "future-otlp-value")
	futureGramField := protowire.AppendTag(nil, 1006, protowire.BytesType)
	futureGramField = protowire.AppendString(futureGramField, "internal-future-value")
	record.ProtoReflect().SetUnknown(append(futureOTLPField, futureGramField...))

	request, err := newLogRelayExportRequest([]*otelv1.LogRecord{record}, true)
	require.NoError(t, err)
	require.Len(t, request.GetResourceLogs(), 1)
	require.Len(t, request.GetResourceLogs()[0].GetScopeLogs(), 1)
	require.Len(t, request.GetResourceLogs()[0].GetScopeLogs()[0].GetLogRecords(), 1)

	converted := request.GetResourceLogs()[0].GetScopeLogs()[0].GetLogRecords()[0]
	require.Equal(t, futureOTLPField, []byte(converted.ProtoReflect().GetUnknown()))

	encoded, err := proto.Marshal(request)
	require.NoError(t, err)
	for _, internalValue := range []string{
		"record-visible",
		testLogOrganizationID,
		testLogProjectID,
		"internal-future-value",
	} {
		require.NotContains(t, string(encoded), internalValue)
	}
}

func TestLogRelayExportRedactsSensitiveContentWithoutMutatingSource(t *testing.T) {
	t.Parallel()

	record := relayTestLogRecord("redacted", testLogOrganizationID, testLogProjectID, 0)
	record.SetAttributes([]*otelv1.LogRecord_KeyValue{
		relayTestLogAttribute("gen_ai.input.messages", "input"),
		relayTestLogAttribute("gen_ai.output.messages", "output"),
		relayTestLogAttribute("user_prompt", "user"),
		relayTestLogAttribute("prompt", "prompt"),
		// The column enrichers' copies of the words and the person are
		// redacted with their sources, so an exclude destination gets
		// neither spelling.
		relayTestLogAttribute(string(enrich.AgentTextKey), "prompt"),
		relayTestLogAttribute(string(enrich.AgentUserEmailKey), "person@example.com"),
		relayTestLogAttribute(string(enrich.AgentExternalUserIDKey), "user-1"),
		relayTestLogAttribute("model", "preserved"),
		relayTestLogAttribute(string(enrich.AgentModelKey), "preserved"),
	})
	before := proto.Clone(record)

	request, err := newLogRelayExportRequest([]*otelv1.LogRecord{record}, false)
	require.NoError(t, err)
	require.True(t, proto.Equal(before, record))

	converted := request.GetResourceLogs()[0].GetScopeLogs()[0].GetLogRecords()[0]
	require.Len(t, converted.GetAttributes(), 9)
	for _, attribute := range converted.GetAttributes()[:7] {
		require.Equal(t, redactedSensitiveDataValue, attribute.GetValue().GetStringValue(), attribute.GetKey())
	}
	require.Equal(t, redactedSensitiveDataValue, converted.GetBody().GetStringValue())
	for _, attribute := range converted.GetAttributes()[7:] {
		require.Equal(t, "preserved", attribute.GetValue().GetStringValue(), attribute.GetKey())
	}
}

func TestLogRelayExportIncludesSensitiveContent(t *testing.T) {
	t.Parallel()

	record := relayTestLogRecord("included", testLogOrganizationID, testLogProjectID, 0)
	record.SetAttributes([]*otelv1.LogRecord_KeyValue{
		relayTestLogAttribute("gen_ai.input.messages", "input"),
		relayTestLogAttribute("gen_ai.output.messages", "output"),
		relayTestLogAttribute("user_prompt", "user"),
		relayTestLogAttribute("prompt", "prompt"),
		relayTestLogAttribute("model", "preserved"),
	})

	request, err := newLogRelayExportRequest([]*otelv1.LogRecord{record}, true)
	require.NoError(t, err)

	converted := request.GetResourceLogs()[0].GetScopeLogs()[0].GetLogRecords()[0]
	require.Len(t, converted.GetAttributes(), 5)
}

func logRelayTestMessages(records ...*otelv1.LogRecord) ([]logRelayMessage, []error) {
	failures := make([]error, len(records))
	messages := make([]logRelayMessage, len(records))
	for i, record := range records {
		index := i
		messages[i] = logRelayMessage{
			record: record,
			fail: func(err error) {
				failures[index] = err
			},
		}
	}
	return messages, failures
}

func newLogRelayTestHandler(t *testing.T, meterProvider metric.MeterProvider) *LogRelayHandler {
	t.Helper()
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	return NewLogRelayHandler(
		testenv.NewLogger(t),
		meterProvider,
		nil,
		testenv.NewEncryptionClient(t),
		policy,
	)
}

func cacheLogRelayTestDestination(
	t *testing.T,
	handler *LogRelayHandler,
	organizationID string,
	projectID string,
	baseURL string,
	headers map[string]string,
	includeSensitiveData bool,
) *relayDestination {
	t.Helper()
	key := relayTestRouteKey(organizationID, projectID)
	destination, err := handler.relay.newDestination(key, baseURL, headers, includeSensitiveData)
	require.NoError(t, err)
	handler.relay.destinationCache[key] = cachedRelayDestination{
		destination: destination,
		expiresAt:   time.Now().Add(time.Hour),
	}
	return destination
}

func relayTestLogAttribute(key, value string) *otelv1.LogRecord_KeyValue {
	return (&otelv1.LogRecord_KeyValue_builder{
		Key:   &key,
		Value: (&otelv1.LogRecord_AnyValue_builder{StringValue: &value}).Build(),
	}).Build()
}

func relayTestLogRecord(body, organizationID, projectID string, bodyBytes int) *otelv1.LogRecord {
	resourceSchemaURL := "https://opentelemetry.io/schemas/1.27.0"
	scopeSchemaURL := "https://opentelemetry.io/schemas/1.28.0"
	var recordBody *otelv1.LogRecord_AnyValue
	if bodyBytes > 0 {
		recordBody = (&otelv1.LogRecord_AnyValue_builder{BytesValue: make([]byte, bodyBytes)}).Build()
	} else {
		recordBody = (&otelv1.LogRecord_AnyValue_builder{StringValue: &body}).Build()
	}
	recordID := "record-" + body
	return (&otelv1.LogRecord_builder{
		RecordId:          &recordID,
		Body:              recordBody,
		EventName:         &body,
		Resource:          (&otelv1.LogRecord_Resource_builder{Attributes: nil}).Build(),
		ResourceSchemaUrl: &resourceSchemaURL,
		Scope: (&otelv1.LogRecord_InstrumentationScope_builder{
			Name: new("com.speakeasy.ai.logging"),
		}).Build(),
		ScopeSchemaUrl: &scopeSchemaURL,
		Provenance: (&otelv1.LogRecord_Provenance_builder{
			Source:         new("test"),
			OrganizationId: &organizationID,
			ProjectId:      &projectID,
		}).Build(),
	}).Build()
}

func relayRequestLogBodies(request *collectorlogsv1.ExportLogsServiceRequest) []string {
	var bodies []string
	for _, resourceLogs := range request.GetResourceLogs() {
		for _, scopeLogs := range resourceLogs.GetScopeLogs() {
			for _, record := range scopeLogs.GetLogRecords() {
				bodies = append(bodies, record.GetBody().GetStringValue())
			}
		}
	}
	return bodies
}

func relayRequestLogEventNames(request *collectorlogsv1.ExportLogsServiceRequest) []string {
	var names []string
	for _, resourceLogs := range request.GetResourceLogs() {
		for _, scopeLogs := range resourceLogs.GetScopeLogs() {
			for _, record := range scopeLogs.GetLogRecords() {
				names = append(names, record.GetEventName())
			}
		}
	}
	return names
}

func TestLogRelayHandlerLeavesGatewayToolCallRecordsToTheToolCallRelay(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)
	reader, meterProvider := readableMeter(t)
	handler := newLogRelayTestHandler(t, meterProvider)
	cacheLogRelayTestDestination(t, handler, testLogOrganizationID, testLogProjectID, server.URL, nil, true)

	gatewayScope := relayTestLogAttribute(string(enrich.OriginalInstrumentationScopeNameKey), dialect.GatewayLogScope)
	gateway := relayTestLogRecord("execute_tool", testLogOrganizationID, testLogProjectID, 0)
	gateway.SetAttributes([]*otelv1.LogRecord_KeyValue{gatewayScope})
	producer := relayTestLogRecord("api_request", testLogOrganizationID, testLogProjectID, 0)
	producer.SetAttributes([]*otelv1.LogRecord_KeyValue{
		relayTestLogAttribute(string(enrich.OriginalInstrumentationScopeNameKey), "com.anthropic.claude_code.events"),
	})

	messages, failures := logRelayTestMessages(gateway, producer)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}

	requests := capture.snapshot()
	require.Len(t, requests, 1)
	require.Equal(t, []string{"api_request"}, relayRequestLogBodies(requests[0].request))
	require.Equal(t, int64(1), agentEventCount(t, reader, meterLogRelayRecordsDropped, attr.ReasonKey, string(relayReasonExcluded)))
}

func connectionLogRelayRecord(body, organizationID, projectID string) *otelv1.LogRecord {
	record := relayTestLogRecord(body, organizationID, projectID, 0)
	record.SetAttributes([]*otelv1.LogRecord_KeyValue{logEventTestKV(string(enrich.OriginalInstrumentationScopeNameKey), dialect.ConnectionLogScope)})
	record.GetProvenance().SetSource(dialect.ConnectionLogSource)
	record.SetSeverityNumber(otelv1.LogRecord_SEVERITY_NUMBER_ERROR)
	return record
}

func TestLogRelayHandlerSendsConnectionLogsAtOrAboveTheRouteLevel(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		level string
		want  []string
	}{
		{name: "default is error", level: "", want: []string{"error"}},
		{name: "error drops warn and info", level: dataexports.MinSeverityError, want: []string{"error"}},
		{name: "warn keeps warn and drops info", level: dataexports.MinSeverityWarn, want: []string{"warn", "error"}},
		{name: "info keeps all", level: dataexports.MinSeverityInfo, want: []string{"warn", "info", "error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
			server := httptest.NewServer(http.HandlerFunc(capture.handler))
			t.Cleanup(server.Close)

			db, enc, _ := newRelayRouteTest(t, "/v1/logs")
			projectID := createRelayTestProject(t, db, "org-test")
			telemetryDestination := createRelayTestDestination(t, db, "org-test", projectID, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "telemetry"}), "include")
			connectionDestination := createRelayTestDestination(t, db, "org-test", projectID, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "connection"}), "include")
			createRelayTestRoute(t, db, "org-test", projectID, dataexports.DataSourceProductTelemetry, true, uuid.NullUUID{UUID: telemetryDestination.ID, Valid: true})
			route := createRelayTestRoute(t, db, "org-test", projectID, dataexports.DataSourceMCPConnectionLogs, true, uuid.NullUUID{UUID: connectionDestination.ID, Valid: true})
			if tc.level != "" {
				_, err := dataexportsrepo.New(db).UpsertMCPConnectionLogRouteSettings(t.Context(), dataexportsrepo.UpsertMCPConnectionLogRouteSettingsParams{
					OrganizationID:    "org-test",
					ProjectID:         projectID,
					MinSeverity:       tc.level,
					DataExportRouteID: route.ID,
				})
				require.NoError(t, err)
			}

			policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
			require.NoError(t, err)
			reader, meterProvider := readableMeter(t)
			handler := NewLogRelayHandler(testenv.NewLogger(t), meterProvider, db, enc, policy)

			warn := connectionLogRelayRecord("warn", "org-test", projectID.String())
			warn.SetSeverityNumber(otelv1.LogRecord_SEVERITY_NUMBER_WARN)
			info := connectionLogRelayRecord("info", "org-test", projectID.String())
			info.SetSeverityNumber(otelv1.LogRecord_SEVERITY_NUMBER_INFO)
			telemetryInfo := relayTestLogRecord("telemetry-info", "org-test", projectID.String(), 0)
			telemetryInfo.SetSeverityNumber(otelv1.LogRecord_SEVERITY_NUMBER_INFO)
			messages, failures := logRelayTestMessages(warn, info, connectionLogRelayRecord("error", "org-test", projectID.String()), telemetryInfo)

			require.NoError(t, handler.handleBatch(t.Context(), messages))
			for _, failure := range failures {
				require.NoError(t, failure)
			}
			bodiesByCustomer := make(map[string][]string)
			for _, request := range capture.snapshot() {
				bodiesByCustomer[request.customer] = append(bodiesByCustomer[request.customer], relayRequestLogBodies(request.request)...)
			}
			require.ElementsMatch(t, tc.want, bodiesByCustomer["connection"])
			require.Equal(t, []string{"telemetry-info"}, bodiesByCustomer["telemetry"], "product telemetry has no level")
			require.Equal(t, int64(3-len(tc.want)), agentEventCount(t, reader, meterLogRelayRecordsDropped, attr.ReasonKey, string(relayReasonBelowSeverity)))
		})
	}
}

func TestConnectionLogMinSeverity(t *testing.T) {
	t.Parallel()

	require.Equal(t, otelv1.LogRecord_SEVERITY_NUMBER_INFO, connectionLogMinSeverity(dataexports.MinSeverityInfo))
	require.Equal(t, otelv1.LogRecord_SEVERITY_NUMBER_WARN, connectionLogMinSeverity(dataexports.MinSeverityWarn))
	require.Equal(t, otelv1.LogRecord_SEVERITY_NUMBER_ERROR, connectionLogMinSeverity(dataexports.MinSeverityError))
	require.Equal(t, otelv1.LogRecord_SEVERITY_NUMBER_ERROR, connectionLogMinSeverity("verbose"), "an unknown level is the most restrictive")
}

func TestLogRelayHandlerSendsConnectionLogsOnlyToTheirRoute(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)

	db, enc, _ := newRelayRouteTest(t, "/v1/logs")
	projectID := createRelayTestProject(t, db, "org-test")
	telemetryDestination := createRelayTestDestination(t, db, "org-test", projectID, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "telemetry"}), "include")
	connectionDestination := createRelayTestDestination(t, db, "org-test", projectID, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "connection"}), "include")
	createRelayTestRoute(t, db, "org-test", projectID, dataexports.DataSourceProductTelemetry, true, uuid.NullUUID{UUID: telemetryDestination.ID, Valid: true})
	createRelayTestRoute(t, db, "org-test", projectID, dataexports.DataSourceMCPConnectionLogs, true, uuid.NullUUID{UUID: connectionDestination.ID, Valid: true})

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	handler := NewLogRelayHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), db, enc, policy)
	messages, failures := logRelayTestMessages(
		connectionLogRelayRecord("attempt", "org-test", projectID.String()),
		relayTestLogRecord("telemetry", "org-test", projectID.String(), 0),
	)

	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}
	bodiesByCustomer := make(map[string][]string)
	for _, request := range capture.snapshot() {
		bodiesByCustomer[request.customer] = append(bodiesByCustomer[request.customer], relayRequestLogBodies(request.request)...)
	}
	require.Equal(t, map[string][]string{"telemetry": {"telemetry"}, "connection": {"attempt"}}, bodiesByCustomer)
}

func TestLogRelayHandlerNeverSendsConnectionLogsToProductTelemetry(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)

	db, enc, _ := newRelayRouteTest(t, "/v1/logs")
	projectID := createRelayTestProject(t, db, "org-test")
	destination := createRelayTestDestination(t, db, "org-test", projectID, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "telemetry"}), "include")
	createRelayTestRoute(t, db, "org-test", projectID, dataexports.DataSourceProductTelemetry, true, uuid.NullUUID{UUID: destination.ID, Valid: true})

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	handler := NewLogRelayHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), db, enc, policy)
	messages, failures := logRelayTestMessages(connectionLogRelayRecord("attempt", "org-test", projectID.String()))

	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.NoError(t, failures[0])
	require.Empty(t, capture.snapshot())
}

func TestLogRelayHandlerKeepsConnectionLogsToEachProject(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)

	db, enc, _ := newRelayRouteTest(t, "/v1/logs")
	projectA := createRelayTestProject(t, db, "org-a")
	projectB := createRelayTestProject(t, db, "org-b")
	destinationA := createRelayTestDestination(t, db, "org-a", projectA, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "a"}), "include")
	destinationB := createRelayTestDestination(t, db, "org-b", projectB, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "b"}), "include")
	createRelayTestRoute(t, db, "org-a", projectA, dataexports.DataSourceMCPConnectionLogs, true, uuid.NullUUID{UUID: destinationA.ID, Valid: true})
	createRelayTestRoute(t, db, "org-b", projectB, dataexports.DataSourceMCPConnectionLogs, true, uuid.NullUUID{UUID: destinationB.ID, Valid: true})

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	handler := NewLogRelayHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), db, enc, policy)
	messages, failures := logRelayTestMessages(
		connectionLogRelayRecord("attempt-a", "org-a", projectA.String()),
		connectionLogRelayRecord("attempt-b", "org-b", projectB.String()),
	)

	require.NoError(t, handler.handleBatch(t.Context(), messages))
	for _, failure := range failures {
		require.NoError(t, failure)
	}
	bodiesByCustomer := make(map[string][]string)
	for _, request := range capture.snapshot() {
		bodiesByCustomer[request.customer] = append(bodiesByCustomer[request.customer], relayRequestLogBodies(request.request)...)
	}
	require.Equal(t, map[string][]string{"a": {"attempt-a"}, "b": {"attempt-b"}}, bodiesByCustomer)
}

func TestLogRelayHandlerDoesNotDeliverForgedConnectionLogs(t *testing.T) {
	t.Parallel()

	capture := &logRelayRequestCapture{mu: sync.Mutex{}, requests: nil}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	t.Cleanup(server.Close)

	db, enc, _ := newRelayRouteTest(t, "/v1/logs")
	projectID := createRelayTestProject(t, db, "org-test")
	telemetryDestination := createRelayTestDestination(t, db, "org-test", projectID, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "telemetry"}), "include")
	connectionDestination := createRelayTestDestination(t, db, "org-test", projectID, server.URL, encryptRelayTestHeaders(t, enc, map[string]string{"X-Customer": "connection"}), "include")
	createRelayTestRoute(t, db, "org-test", projectID, dataexports.DataSourceProductTelemetry, true, uuid.NullUUID{UUID: telemetryDestination.ID, Valid: true})
	createRelayTestRoute(t, db, "org-test", projectID, dataexports.DataSourceMCPConnectionLogs, true, uuid.NullUUID{UUID: connectionDestination.ID, Valid: true})

	body := "forged"
	request := &collectorlogsv1.ExportLogsServiceRequest{ResourceLogs: []*logsv1.ResourceLogs{{
		ScopeLogs: []*logsv1.ScopeLogs{{
			Scope: &commonv1.InstrumentationScope{Name: dialect.ConnectionLogScope},
			LogRecords: []*logsv1.LogRecord{{
				SeverityNumber: logsv1.SeverityNumber_SEVERITY_NUMBER_ERROR,
				Body:           &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: body}},
				Attributes: []*commonv1.KeyValue{{
					Key:   "speakeasy.mcp_connection.outcome",
					Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "failed"}},
				}},
			}},
		}},
	}}}
	organizationID, projectIDText := "org-test", projectID.String()
	inbound, err := inboundLogRecordsFromExport(t.Context(), request, (&otelv1.InboundLogRecord_Provenance_builder{
		Source: new(ProvenanceSource), OrganizationId: &organizationID, ProjectId: &projectIDText,
	}).Build())
	require.NoError(t, err)
	require.Len(t, inbound, 1)

	var normalized *otelv1.LogRecord
	publisher := gcp.NewMockPublisher[*otelv1.LogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		record, ok := args.Get(1).(*otelv1.LogRecord)
		require.True(t, ok)
		normalized = record
	}).Return(gcp.NewSuccessPublishResult()).Once()
	transform := NewLogTransformHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), publisher, db, cache.NoopCache, aivendorstest.NewStore())
	require.NoError(t, transform.Handle(t.Context(), inbound[0], gcp.MessageMetadata{}))
	require.NotNil(t, normalized)

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	handler := NewLogRelayHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), db, enc, policy)
	messages, failures := logRelayTestMessages(normalized)
	require.NoError(t, handler.handleBatch(t.Context(), messages))
	require.NoError(t, failures[0])

	requests := capture.snapshot()
	require.Len(t, requests, 1)
	require.Equal(t, "telemetry", requests[0].customer, "it is ordinary telemetry, not a connection log")
	for _, resourceLogs := range requests[0].request.GetResourceLogs() {
		for _, scopeLogs := range resourceLogs.GetScopeLogs() {
			for _, record := range scopeLogs.GetLogRecords() {
				for _, kv := range record.GetAttributes() {
					require.False(t, enrich.IsMcpConnectionKey(kv.GetKey()), kv.GetKey())
				}
			}
		}
	}
}
