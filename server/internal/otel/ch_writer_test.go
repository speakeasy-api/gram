package otel

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
)

func TestHexEventIDTreatsEmptyAndZeroAsAbsent(t *testing.T) {
	t.Parallel()

	require.Empty(t, hexEventID(nil))
	require.Empty(t, hexEventID([]byte{}))
	require.Empty(t, hexEventID(make([]byte, 16)))
	require.Equal(t, "0102030405060708", hexEventID([]byte{1, 2, 3, 4, 5, 6, 7, 8}))
}

func TestLogEventAttributesJSONCapsNestingDepth(t *testing.T) {
	t.Parallel()

	nested := (&otelv1.LogRecord_AnyValue_builder{StringValue: new("leaf")}).Build()
	for range 2 * maxEventAnyValueDepth {
		nested = (&otelv1.LogRecord_AnyValue_builder{
			ArrayValue: (&otelv1.LogRecord_ArrayValue_builder{
				Values: []*otelv1.LogRecord_AnyValue{nested},
			}).Build(),
		}).Build()
	}

	encoded, err := logEventAttributesJSON([]*otelv1.LogRecord_KeyValue{
		(&otelv1.LogRecord_KeyValue_builder{Key: new("deep"), Value: nested}).Build(),
	})
	require.NoError(t, err)
	requireNullPastDepthCap(t, encoded)
}

func TestSpanEventAttributesJSONCapsNestingDepth(t *testing.T) {
	t.Parallel()

	nested := (&otelv1.Span_AnyValue_builder{StringValue: new("leaf")}).Build()
	for range 2 * maxEventAnyValueDepth {
		nested = (&otelv1.Span_AnyValue_builder{
			ArrayValue: (&otelv1.Span_ArrayValue_builder{
				Values: []*otelv1.Span_AnyValue{nested},
			}).Build(),
		}).Build()
	}

	encoded, err := spanEventAttributesJSON([]*otelv1.Span_KeyValue{
		(&otelv1.Span_KeyValue_builder{Key: new("deep"), Value: nested}).Build(),
	})
	require.NoError(t, err)
	requireNullPastDepthCap(t, encoded)
}

// requireNullPastDepthCap checks that the "deep" array survives down to the
// cap and that the encoder emits null past it.
func requireNullPastDepthCap(t *testing.T, encoded string) {
	t.Helper()

	var attributes map[string]any
	require.NoError(t, json.Unmarshal([]byte(encoded), &attributes))
	require.Contains(t, attributes, "deep")

	value := attributes["deep"]
	for range maxEventAnyValueDepth {
		values, ok := value.([]any)
		require.True(t, ok)
		require.Len(t, values, 1)
		value = values[0]
	}
	require.Nil(t, value)
}

func logEventTestKV(key, value string) *otelv1.LogRecord_KeyValue {
	return (&otelv1.LogRecord_KeyValue_builder{
		Key:   &key,
		Value: (&otelv1.LogRecord_AnyValue_builder{StringValue: &value}).Build(),
	}).Build()
}

func logEventTestRecord(recordID, organizationID, serviceName string) *otelv1.LogRecord {
	var resourceAttributes []*otelv1.LogRecord_KeyValue
	if serviceName != "" {
		resourceAttributes = append(resourceAttributes, logEventTestKV("service.name", serviceName))
	}
	return (&otelv1.LogRecord_builder{
		RecordId:             &recordID,
		TimeUnixNano:         new(uint64(1_724_500_000_000_000_001)),
		ObservedTimeUnixNano: new(uint64(1_724_500_000_000_000_002)),
		SeverityNumber:       otelv1.LogRecord_SEVERITY_NUMBER_INFO.Enum(),
		SeverityText:         new("INFO"),
		EventName:            new("api_request"),
		Flags:                new(uint32(1)),
		TraceId:              bytes.Repeat([]byte{0xab}, 16),
		SpanId:               bytes.Repeat([]byte{0xcd}, 8),
		Body:                 (&otelv1.LogRecord_AnyValue_builder{StringValue: new("hello world")}).Build(),
		Attributes: []*otelv1.LogRecord_KeyValue{
			logEventTestKV("gen_ai.conversation.id", "session-1"),
			(&otelv1.LogRecord_KeyValue_builder{
				Key:   new("input_tokens"),
				Value: (&otelv1.LogRecord_AnyValue_builder{IntValue: new(int64(42))}).Build(),
			}).Build(),
		},
		Resource: (&otelv1.LogRecord_Resource_builder{
			Attributes: resourceAttributes,
		}).Build(),
		ResourceSchemaUrl: new("https://opentelemetry.io/schemas/1.27.0"),
		Scope: (&otelv1.LogRecord_InstrumentationScope_builder{
			Name:       new("com.speakeasy.ai.logging"),
			Version:    new("1.2.3"),
			Attributes: []*otelv1.LogRecord_KeyValue{logEventTestKV("scope.key", "scope-value")},
		}).Build(),
		ScopeSchemaUrl: new("https://opentelemetry.io/schemas/1.28.0"),
		Provenance: (&otelv1.LogRecord_Provenance_builder{
			Source:         new("speakeasy"),
			OrganizationId: &organizationID,
			ProjectId:      new("project-1"),
		}).Build(),
	}).Build()
}

func spanEventTestKV(key, value string) *otelv1.Span_KeyValue {
	return (&otelv1.Span_KeyValue_builder{
		Key:   &key,
		Value: (&otelv1.Span_AnyValue_builder{StringValue: &value}).Build(),
	}).Build()
}

func spanEventTestSpan(organizationID, serviceName string) *otelv1.Span {
	var resourceAttributes []*otelv1.Span_KeyValue
	if serviceName != "" {
		resourceAttributes = append(resourceAttributes, spanEventTestKV("service.name", serviceName))
	}
	return (&otelv1.Span_builder{
		TraceId:           bytes.Repeat([]byte{0xab}, 16),
		SpanId:            bytes.Repeat([]byte{0xcd}, 8),
		ParentSpanId:      bytes.Repeat([]byte{0xef}, 8),
		TraceState:        new("vendor=state"),
		Name:              new("claude_code.api_request"),
		Kind:              otelv1.Span_SPAN_KIND_CLIENT.Enum(),
		StartTimeUnixNano: new(uint64(1_724_500_000_000_000_001)),
		EndTimeUnixNano:   new(uint64(1_724_500_000_000_000_501)),
		Attributes: []*otelv1.Span_KeyValue{
			spanEventTestKV("session.id", "session-1"),
		},
		Status: (&otelv1.Span_Status_builder{
			Message: new("boom"),
			Code:    otelv1.Span_STATUS_CODE_ERROR.Enum(),
		}).Build(),
		Resource: (&otelv1.Span_Resource_builder{
			Attributes: resourceAttributes,
		}).Build(),
		ResourceSchemaUrl: new("https://opentelemetry.io/schemas/1.27.0"),
		Scope: (&otelv1.Span_InstrumentationScope_builder{
			Name:       new("com.speakeasy.ai.logging"),
			Version:    new("1.2.3"),
			Attributes: []*otelv1.Span_KeyValue{spanEventTestKV("scope.key", "scope-value")},
		}).Build(),
		ScopeSchemaUrl: new("https://opentelemetry.io/schemas/1.28.0"),
		Provenance: (&otelv1.Span_Provenance_builder{
			Source:         new("speakeasy"),
			OrganizationId: &organizationID,
			ProjectId:      new("project-1"),
		}).Build(),
	}).Build()
}
