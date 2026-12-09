package otel

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
)

// Helpers shared by the ClickHouse agent_events writers
// (agent_event_row.go and handler_agent_event_ch_writer.go).

// hexEventID hex-encodes an OTLP trace or span id. OTLP treats both empty and
// all-zero ids as absent, so both encode as the empty string.
func hexEventID(id []byte) string {
	for _, b := range id {
		if b != 0 {
			return hex.EncodeToString(id)
		}
	}
	return ""
}

// eventUnixNano converts an OTLP fixed64 nanosecond timestamp to the Int64
// agent_events stores, clamping the (practically unreachable)
// overflow instead of wrapping negative.
func eventUnixNano(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// maxEventAnyValueDepth bounds the recursive OTLP AnyValue -> JSON mapping in
// the agent_events writers. OTLP attribute values are practically shallow;
// anything nested deeper is attacker-shaped and encoded as null past the cap.
const maxEventAnyValueDepth = 32

// logEventAttributesJSON flattens a key/value list into a stringified JSON
// object for a ClickHouse JSON column. Duplicate keys keep the last value.
// Dotted keys are stored as-is: ClickHouse unflattens them into nested paths.
func logEventAttributesJSON(attributes []*otelv1.LogRecord_KeyValue) (string, error) {
	if len(attributes) == 0 {
		return "{}", nil
	}

	values := make(map[string]any, len(attributes))
	for _, kv := range attributes {
		values[kv.GetKey()] = logEventAnyValue(kv.GetValue())
	}

	encoded, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("encode log attributes: %w", err)
	}
	return string(encoded), nil
}

func logEventAnyValue(value *otelv1.LogRecord_AnyValue) any {
	return logEventAnyValueAtDepth(value, 0)
}

func logEventAnyValueAtDepth(value *otelv1.LogRecord_AnyValue, depth int) any {
	if depth >= maxEventAnyValueDepth {
		return nil
	}
	switch value.WhichValue() {
	case otelv1.LogRecord_AnyValue_Value_not_set_case:
		return nil
	case otelv1.LogRecord_AnyValue_StringValue_case:
		return value.GetStringValue()
	case otelv1.LogRecord_AnyValue_BoolValue_case:
		return value.GetBoolValue()
	case otelv1.LogRecord_AnyValue_IntValue_case:
		return value.GetIntValue()
	case otelv1.LogRecord_AnyValue_DoubleValue_case:
		return value.GetDoubleValue()
	case otelv1.LogRecord_AnyValue_ArrayValue_case:
		values := value.GetArrayValue().GetValues()
		result := make([]any, len(values))
		for i, item := range values {
			result[i] = logEventAnyValueAtDepth(item, depth+1)
		}
		return result
	case otelv1.LogRecord_AnyValue_KvlistValue_case:
		values := value.GetKvlistValue().GetValues()
		result := make(map[string]any, len(values))
		for _, item := range values {
			result[item.GetKey()] = logEventAnyValueAtDepth(item.GetValue(), depth+1)
		}
		return result
	case otelv1.LogRecord_AnyValue_BytesValue_case:
		return value.GetBytesValue()
	}
	return nil
}

// spanEventAttributesJSON flattens a key/value list into a stringified JSON
// object for a ClickHouse JSON column. Duplicate keys keep the last value.
// Dotted keys are stored as-is: ClickHouse unflattens them into nested paths.
func spanEventAttributesJSON(attributes []*otelv1.Span_KeyValue) (string, error) {
	if len(attributes) == 0 {
		return "{}", nil
	}

	values := make(map[string]any, len(attributes))
	for _, kv := range attributes {
		values[kv.GetKey()] = spanEventAnyValue(kv.GetValue())
	}

	encoded, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("encode span attributes: %w", err)
	}
	return string(encoded), nil
}

func spanEventAnyValue(value *otelv1.Span_AnyValue) any {
	return spanEventAnyValueAtDepth(value, 0)
}

func spanEventAnyValueAtDepth(value *otelv1.Span_AnyValue, depth int) any {
	if depth >= maxEventAnyValueDepth {
		return nil
	}
	switch value.WhichValue() {
	case otelv1.Span_AnyValue_Value_not_set_case:
		return nil
	case otelv1.Span_AnyValue_StringValue_case:
		return value.GetStringValue()
	case otelv1.Span_AnyValue_BoolValue_case:
		return value.GetBoolValue()
	case otelv1.Span_AnyValue_IntValue_case:
		return value.GetIntValue()
	case otelv1.Span_AnyValue_DoubleValue_case:
		return value.GetDoubleValue()
	case otelv1.Span_AnyValue_ArrayValue_case:
		values := value.GetArrayValue().GetValues()
		result := make([]any, len(values))
		for i, item := range values {
			result[i] = spanEventAnyValueAtDepth(item, depth+1)
		}
		return result
	case otelv1.Span_AnyValue_KvlistValue_case:
		values := value.GetKvlistValue().GetValues()
		result := make(map[string]any, len(values))
		for _, item := range values {
			result[item.GetKey()] = spanEventAnyValueAtDepth(item.GetValue(), depth+1)
		}
		return result
	case otelv1.Span_AnyValue_BytesValue_case:
		return value.GetBytesValue()
	}
	return nil
}
