package otel

import (
	"strings"
	"testing"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/otel/dialect"
	"github.com/speakeasy-api/gram/server/internal/otel/enrich"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	otelattr "go.opentelemetry.io/otel/attribute"
	"google.golang.org/protobuf/proto"
)

func TestLogTransformHandlerNormalizesEnrichesAndPublishes(t *testing.T) {
	t.Parallel()

	inbound := (&otelv1.InboundLogRecord_builder{
		RecordId: new("record-id"),
		Body:     (&otelv1.InboundLogRecord_AnyValue_builder{StringValue: new("inference details")}).Build(),
		Scope: (&otelv1.InboundLogRecord_InstrumentationScope_builder{
			Name: new("producer.scope"),
		}).Build(),
		Provenance: (&otelv1.InboundLogRecord_Provenance_builder{
			Source:         new("speakeasy"),
			OrganizationId: new(testLogOrganizationID),
			ProjectId:      new(testLogProjectID),
		}).Build(),
		Attributes: []*otelv1.InboundLogRecord_KeyValue{
			logStringAttribute("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"hello"}]}]`),
		},
	}).Build()

	var published *otelv1.LogRecord
	publisher := gcp.NewMockPublisher[*otelv1.LogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		record, ok := args.Get(1).(*otelv1.LogRecord)
		require.True(t, ok)
		published = record
	}).Return(gcp.NewSuccessPublishResult()).Once()
	handler := NewLogTransformHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), publisher, newTestDatabase(t), cache.NoopCache, aivendorstest.NewStore())

	err := handler.Handle(t.Context(), inbound, gcp.MessageMetadata{})

	require.NoError(t, err)
	publisher.AssertExpectations(t)
	require.NotNil(t, published)
	require.Equal(t, "record-id", published.GetRecordId())
	require.Equal(t, "inference details", published.GetBody().GetStringValue())
	require.Equal(t, normalizedLogInstrumentationScopeName, published.GetScope().GetName())

	attributes := make(map[string]*otelv1.LogRecord_AnyValue, len(published.GetAttributes()))
	for _, item := range published.GetAttributes() {
		attributes[item.GetKey()] = item.GetValue()
	}
	require.Equal(t, "producer.scope", attributes[string(enrich.OriginalInstrumentationScopeNameKey)].GetStringValue())
	require.Equal(t, testLogOrganizationID, attributes[string(enrich.OrganizationIDKey)].GetStringValue())
	require.Equal(t, testLogProjectID, attributes[string(enrich.ProjectIDKey)].GetStringValue())
	require.Positive(t, attributes[string(enrich.TokensCountKey)].GetIntValue())
	require.NotEmpty(t, attributes[string(enrich.TokensCodecKey)].GetStringValue())
	require.Contains(t, attributes, "gen_ai.input.messages")

	// The column enrichers classified the record on the way through: a
	// resource without a service name is the unknown source, and a record
	// no dialect classifies carries no type key at all.
	require.Equal(t, enrich.SourceUnknown, attributes[string(enrich.AgentSourceKey)].GetStringValue())
	require.NotContains(t, attributes, string(enrich.AgentEventTypeKey))
	require.NotContains(t, attributes, string(enrich.AgentRawEventNameKey))
}

func TestLogAnyValueConvertsHeterogeneousSlice(t *testing.T) {
	t.Parallel()

	value := otelattr.SliceValue(
		otelattr.StringValue("text"),
		otelattr.Int64Value(42),
		otelattr.SliceValue(
			otelattr.BoolValue(true),
			otelattr.ByteSliceValue([]byte{0xde, 0xad}),
		),
	)

	converted, err := logAnyValue(value)

	require.NoError(t, err)
	values := converted.GetArrayValue().GetValues()
	require.Len(t, values, 3)
	require.Equal(t, "text", values[0].GetStringValue())
	require.Equal(t, int64(42), values[1].GetIntValue())
	nested := values[2].GetArrayValue().GetValues()
	require.Len(t, nested, 2)
	require.True(t, nested[0].GetBoolValue())
	require.Equal(t, []byte{0xde, 0xad}, nested[1].GetBytesValue())
}

func TestLogAnyValuePreservesEmptyValue(t *testing.T) {
	t.Parallel()

	converted, err := logAnyValue(otelattr.Value{})

	require.NoError(t, err)
	require.Equal(t, otelv1.LogRecord_AnyValue_Value_not_set_case, converted.WhichValue())
}

func TestMaxSizeLogRecordFitsRelayExportAfterFullEnrichment(t *testing.T) {
	t.Parallel()

	originalScopeName := strings.Repeat("producer.scope.", 1024)
	resourceSchemaURL := "https://opentelemetry.io/schemas/1.27.0"
	scopeSchemaURL := "https://opentelemetry.io/schemas/1.28.0"
	inbound := (&otelv1.InboundLogRecord_builder{
		RecordId: new("record-id"),
		Body:     (&otelv1.InboundLogRecord_AnyValue_builder{BytesValue: []byte{}}).Build(),
		Resource: (&otelv1.InboundLogRecord_Resource_builder{
			Attributes: []*otelv1.InboundLogRecord_KeyValue{
				logStringAttribute("service.name", "pathological-size-test"),
			},
		}).Build(),
		ResourceSchemaUrl: &resourceSchemaURL,
		Scope: (&otelv1.InboundLogRecord_InstrumentationScope_builder{
			Name: new(originalScopeName),
			Attributes: []*otelv1.InboundLogRecord_KeyValue{
				logStringAttribute("scope.attribute", "scope-value"),
			},
		}).Build(),
		ScopeSchemaUrl: &scopeSchemaURL,
		Provenance: (&otelv1.InboundLogRecord_Provenance_builder{
			Source:         new("speakeasy"),
			OrganizationId: new(testLogOrganizationID),
			ProjectId:      new(testLogProjectID),
		}).Build(),
		Attributes: []*otelv1.InboundLogRecord_KeyValue{
			logStringAttribute("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"hello"}]}]`),
			logStringAttribute("gen_ai.output.messages", `[{"role":"assistant","parts":[{"type":"text","content":"done"}],"finish_reason":"stop"}]`),
		},
	}).Build()
	padInboundLogRecordToSize(t, inbound, maxOTLPLogRecordBytes)
	require.Equal(t, maxOTLPLogRecordBytes, proto.Size(inbound))
	require.NoError(t, ValidateInboundLogRecord(inbound))

	var published *otelv1.LogRecord
	publisher := gcp.NewMockPublisher[*otelv1.LogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		record, ok := args.Get(1).(*otelv1.LogRecord)
		require.True(t, ok)
		published = record
	}).Return(gcp.NewSuccessPublishResult()).Once()
	handler := NewLogTransformHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), publisher, newTestDatabase(t), cache.NoopCache, aivendorstest.NewStore())

	err := handler.Handle(t.Context(), inbound, gcp.MessageMetadata{})

	require.NoError(t, err)
	publisher.AssertExpectations(t)
	require.NotNil(t, published)
	attributes := make(map[string]*otelv1.LogRecord_AnyValue, len(published.GetAttributes()))
	for _, item := range published.GetAttributes() {
		attributes[item.GetKey()] = item.GetValue()
	}
	require.Equal(t, originalScopeName, attributes[string(enrich.OriginalInstrumentationScopeNameKey)].GetStringValue())
	require.Equal(t, testLogOrganizationID, attributes[string(enrich.OrganizationIDKey)].GetStringValue())
	require.Equal(t, testLogProjectID, attributes[string(enrich.ProjectIDKey)].GetStringValue())
	require.Positive(t, attributes[string(enrich.TokensCountKey)].GetIntValue())
	require.NotEmpty(t, attributes[string(enrich.TokensCodecKey)].GetStringValue())
	require.Equal(t, "pathological-size-test", attributes[string(enrich.AgentSourceKey)].GetStringValue())

	request, err := newLogRelayExportRequest([]*otelv1.LogRecord{published}, true)
	require.NoError(t, err)
	require.LessOrEqual(t, proto.Size(request), maxLogRelayExportBytes)
}

func padInboundLogRecordToSize(t *testing.T, record *otelv1.InboundLogRecord, target int) {
	t.Helper()

	body := record.GetBody()
	require.NotNil(t, body)
	bodyBytes := len(body.GetBytesValue())
	for range 4 {
		delta := target - proto.Size(record)
		if delta == 0 {
			return
		}
		bodyBytes += delta
		require.GreaterOrEqual(t, bodyBytes, 0)
		body.SetBytesValue(make([]byte, bodyBytes))
	}
	require.Equal(t, target, proto.Size(record))
}

func logStringAttribute(key, value string) *otelv1.InboundLogRecord_KeyValue {
	return (&otelv1.InboundLogRecord_KeyValue_builder{
		Key:   &key,
		Value: (&otelv1.InboundLogRecord_AnyValue_builder{StringValue: &value}).Build(),
	}).Build()
}

// A producer may not classify its own record: anything it sends under the
// reserved speakeasy.agent namespace is dropped, and only what the agent
// attribute enrichers wrote reaches a consumer.
func TestLogTransformHandlerDropsForgedCanonicalColumns(t *testing.T) {
	t.Parallel()

	// publish runs one record through the handler and returns what reached
	// the topic.
	publish := func(t *testing.T, inbound *otelv1.InboundLogRecord) map[string]*otelv1.LogRecord_AnyValue {
		t.Helper()
		var published *otelv1.LogRecord
		publisher := gcp.NewMockPublisher[*otelv1.LogRecord]()
		publisher.On("Publish", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
			record, ok := args.Get(1).(*otelv1.LogRecord)
			require.True(t, ok)
			published = record
		}).Return(gcp.NewSuccessPublishResult()).Once()
		meterProvider := testenv.NewMeterProvider(t)
		handler := NewLogTransformHandler(testenv.NewLogger(t), meterProvider, publisher, newTestDatabase(t), cache.NoopCache, aivendorstest.NewStore())
		require.NoError(t, handler.Handle(t.Context(), inbound, gcp.MessageMetadata{}))
		require.NotNil(t, published)
		attributes := make(map[string]*otelv1.LogRecord_AnyValue, len(published.GetAttributes()))
		for _, item := range published.GetAttributes() {
			attributes[item.GetKey()] = item.GetValue()
		}
		return attributes
	}

	t.Run("a classified record keeps the enricher's classification, not the producer's", func(t *testing.T) {
		t.Parallel()
		inbound := (&otelv1.InboundLogRecord_builder{
			RecordId:  new("record-id"),
			EventName: new("api_request"),
			Scope:     (&otelv1.InboundLogRecord_InstrumentationScope_builder{Name: new(claudeCodeScopeName)}).Build(),
			Provenance: (&otelv1.InboundLogRecord_Provenance_builder{
				Source:         new("speakeasy"),
				OrganizationId: new(testLogOrganizationID),
				ProjectId:      new(testLogProjectID),
			}).Build(),
			Attributes: []*otelv1.InboundLogRecord_KeyValue{
				logStringAttribute(string(enrich.AgentEventTypeKey), "tool_call"),
				logStringAttribute(string(enrich.AgentProviderKey), "forged"),
				logStringAttribute(string(enrich.AgentTextKey), "forged words"),
			},
		}).Build()

		attributes := publish(t, inbound)
		require.Equal(t, "api_request", attributes[string(enrich.AgentEventTypeKey)].GetStringValue())
		require.Equal(t, "anthropic", attributes[string(enrich.AgentProviderKey)].GetStringValue())
		require.NotContains(t, attributes, string(enrich.AgentTextKey), "a key no enricher writes is gone, not kept")
	})

	t.Run("an unclassified record gets no type key however hard the producer tries", func(t *testing.T) {
		t.Parallel()
		inbound := (&otelv1.InboundLogRecord_builder{
			RecordId: new("record-id"),
			Scope:    (&otelv1.InboundLogRecord_InstrumentationScope_builder{Name: new("producer.scope")}).Build(),
			Provenance: (&otelv1.InboundLogRecord_Provenance_builder{
				Source:         new("speakeasy"),
				OrganizationId: new(testLogOrganizationID),
				ProjectId:      new(testLogProjectID),
			}).Build(),
			Attributes: []*otelv1.InboundLogRecord_KeyValue{
				logStringAttribute(string(enrich.AgentEventTypeKey), "api_request"),
				logStringAttribute("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"hello"}]}]`),
			},
		}).Build()

		attributes := publish(t, inbound)
		require.NotContains(t, attributes, string(enrich.AgentEventTypeKey))
		require.Equal(t, enrich.SourceUnknown, attributes[string(enrich.AgentSourceKey)].GetStringValue())
		require.Contains(t, attributes, "gen_ai.input.messages", "the producer's own attributes stay")
	})

	t.Run("a record that sends nothing reserved keeps its own attributes", func(t *testing.T) {
		t.Parallel()
		inbound := (&otelv1.InboundLogRecord_builder{
			RecordId:  new("record-id"),
			EventName: new("api_request"),
			Scope:     (&otelv1.InboundLogRecord_InstrumentationScope_builder{Name: new(claudeCodeScopeName)}).Build(),
			Provenance: (&otelv1.InboundLogRecord_Provenance_builder{
				Source:         new("speakeasy"),
				OrganizationId: new(testLogOrganizationID),
				ProjectId:      new(testLogProjectID),
			}).Build(),
			Attributes: []*otelv1.InboundLogRecord_KeyValue{logStringAttribute("model", "claude-sonnet-4")},
		}).Build()

		require.Equal(t, "claude-sonnet-4", publish(t, inbound)["model"].GetStringValue())
	})
}

// The pipeline owns the whole speakeasy namespace, not only the column
// keys: a producer that sends the pipeline's own keys could claim another
// tenant or pose as another producer's scope, which is how the relays tell
// a gateway record from a customer's. Every such key is dropped before the
// transform writes its own, so exactly one copy of each is left.
func TestLogTransformHandlerDropsProducerSentPipelineKeys(t *testing.T) {
	t.Parallel()

	inbound := (&otelv1.InboundLogRecord_builder{
		RecordId:  new("record-id"),
		EventName: new("api_request"),
		Scope:     (&otelv1.InboundLogRecord_InstrumentationScope_builder{Name: new(claudeCodeScopeName)}).Build(),
		Provenance: (&otelv1.InboundLogRecord_Provenance_builder{
			Source:         new("speakeasy"),
			OrganizationId: new(testLogOrganizationID),
			ProjectId:      new(testLogProjectID),
		}).Build(),
		Attributes: []*otelv1.InboundLogRecord_KeyValue{
			logStringAttribute(string(enrich.OriginalInstrumentationScopeNameKey), "com.example.forged"),
			logStringAttribute(string(enrich.OrganizationIDKey), "forged-org"),
			logStringAttribute(string(enrich.ProjectIDKey), "forged-project"),
			logStringAttribute(string(enrich.DirectoryGroupNamesKey), "forged-group"),
			logStringAttribute("model", "claude-sonnet-4"),
		},
	}).Build()

	var published *otelv1.LogRecord
	publisher := gcp.NewMockPublisher[*otelv1.LogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		record, ok := args.Get(1).(*otelv1.LogRecord)
		require.True(t, ok)
		published = record
	}).Return(gcp.NewSuccessPublishResult()).Once()
	meterProvider := testenv.NewMeterProvider(t)
	handler := NewLogTransformHandler(testenv.NewLogger(t), meterProvider, publisher, newTestDatabase(t), cache.NoopCache, aivendorstest.NewStore())

	require.NoError(t, handler.Handle(t.Context(), inbound, gcp.MessageMetadata{}))
	require.NotNil(t, published)

	values := make(map[string][]string)
	for _, item := range published.GetAttributes() {
		values[item.GetKey()] = append(values[item.GetKey()], item.GetValue().GetStringValue())
	}
	require.Equal(t, []string{claudeCodeScopeName}, values[string(enrich.OriginalInstrumentationScopeNameKey)], "the transform's copy of the scope is the only one")
	require.Equal(t, []string{testLogOrganizationID}, values[string(enrich.OrganizationIDKey)], "tenancy comes from provenance, not from the producer")
	require.Equal(t, []string{testLogProjectID}, values[string(enrich.ProjectIDKey)])
	require.Empty(t, values[string(enrich.DirectoryGroupNamesKey)], "a group the directory lookup did not find stays empty rather than taking the producer's")
	require.Equal(t, []string{"claude-sonnet-4"}, values["model"], "the producer's own attributes stay")
}

// The relay and the CH writers tell a connection log by its provenance
// source, so the transform has to carry the source through, and keep the
// connection keys only for the recorder's source.
func TestLogTransformHandlerCarriesProvenanceSourceAndGatesConnectionKeys(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		source   string
		keepKeys bool
	}{
		{source: dialect.ConnectionLogSource, keepKeys: true},
		{source: ProvenanceSource, keepKeys: false},
	} {
		t.Run(tc.source, func(t *testing.T) {
			t.Parallel()

			inbound := (&otelv1.InboundLogRecord_builder{
				RecordId: new("record-id"),
				Scope:    (&otelv1.InboundLogRecord_InstrumentationScope_builder{Name: new(dialect.ConnectionLogScope)}).Build(),
				Provenance: (&otelv1.InboundLogRecord_Provenance_builder{
					Source:         new(tc.source),
					OrganizationId: new(testLogOrganizationID),
					ProjectId:      new(testLogProjectID),
				}).Build(),
				Attributes: []*otelv1.InboundLogRecord_KeyValue{
					logStringAttribute("speakeasy.mcp_connection.outcome", "failed"),
					logStringAttribute(string(enrich.ProjectIDKey), "forged-project"),
				},
			}).Build()

			var published *otelv1.LogRecord
			publisher := gcp.NewMockPublisher[*otelv1.LogRecord]()
			publisher.On("Publish", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
				record, ok := args.Get(1).(*otelv1.LogRecord)
				require.True(t, ok)
				published = record
			}).Return(gcp.NewSuccessPublishResult()).Once()
			handler := NewLogTransformHandler(testenv.NewLogger(t), testenv.NewMeterProvider(t), publisher, newTestDatabase(t), cache.NoopCache, aivendorstest.NewStore())

			require.NoError(t, handler.Handle(t.Context(), inbound, gcp.MessageMetadata{}))
			require.NotNil(t, published)
			require.Equal(t, tc.source, published.GetProvenance().GetSource())
			require.Equal(t, tc.keepKeys, isConnectionLogRecord(published))

			values := make(map[string][]string)
			for _, item := range published.GetAttributes() {
				values[item.GetKey()] = append(values[item.GetKey()], item.GetValue().GetStringValue())
			}
			if tc.keepKeys {
				require.Equal(t, []string{"failed"}, values["speakeasy.mcp_connection.outcome"])
			} else {
				require.Empty(t, values["speakeasy.mcp_connection.outcome"])
			}
			require.Equal(t, []string{testLogProjectID}, values[string(enrich.ProjectIDKey)], "no source may claim a tenant")
		})
	}
}

// A record may arrive at the size limit with its whole budget spent on an
// opted-in prompt. The transform copies the words onto the canonical text
// key beside the original, so without a cap the copy would double them and
// the record would no longer fit a relay export. The copy is cut to the
// cap and the enriched record still fits.
func TestNearLimitPromptStillFitsRelayExportAfterEnrichment(t *testing.T) {
	t.Parallel()

	// Leave room for the record's own fields and the enrichments other
	// than the words, which the headroom covers. The words are ordinary
	// text: the tokens enricher counts a prompt's tokens, and one word of
	// several megabytes would keep its merge loop busy for an hour.
	sentence := "the quick brown fox jumps over the lazy dog. "
	prompt := strings.Repeat(sentence, (maxOTLPLogRecordBytes-16*constants.KiB)/len(sentence))
	inbound := (&otelv1.InboundLogRecord_builder{
		RecordId:  new("record-id"),
		EventName: new("user_prompt"),
		Resource: (&otelv1.InboundLogRecord_Resource_builder{
			Attributes: []*otelv1.InboundLogRecord_KeyValue{logStringAttribute("service.name", "claude-code")},
		}).Build(),
		Scope: (&otelv1.InboundLogRecord_InstrumentationScope_builder{Name: new(claudeCodeScopeName)}).Build(),
		Provenance: (&otelv1.InboundLogRecord_Provenance_builder{
			Source:         new("speakeasy"),
			OrganizationId: new(testLogOrganizationID),
			ProjectId:      new(testLogProjectID),
		}).Build(),
		Attributes: []*otelv1.InboundLogRecord_KeyValue{
			logStringAttribute("prompt", prompt),
			logStringAttribute("message.uuid", "m1"),
		},
	}).Build()
	require.LessOrEqual(t, proto.Size(inbound), maxOTLPLogRecordBytes)
	require.NoError(t, ValidateInboundLogRecord(inbound))

	var published *otelv1.LogRecord
	publisher := gcp.NewMockPublisher[*otelv1.LogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		record, ok := args.Get(1).(*otelv1.LogRecord)
		require.True(t, ok)
		published = record
	}).Return(gcp.NewSuccessPublishResult()).Once()
	meterProvider := testenv.NewMeterProvider(t)
	handler := NewLogTransformHandler(testenv.NewLogger(t), meterProvider, publisher, newTestDatabase(t), cache.NoopCache, aivendorstest.NewStore())

	require.NoError(t, handler.Handle(t.Context(), inbound, gcp.MessageMetadata{}))
	require.NotNil(t, published)

	attributes := make(map[string]*otelv1.LogRecord_AnyValue, len(published.GetAttributes()))
	for _, item := range published.GetAttributes() {
		attributes[item.GetKey()] = item.GetValue()
	}
	require.Equal(t, "prompt", attributes[string(enrich.AgentEventTypeKey)].GetStringValue())
	require.Len(t, attributes["prompt"].GetStringValue(), len(prompt), "the producer's own words are untouched")
	require.Len(t, attributes[string(enrich.AgentTextKey)].GetStringValue(), 64*constants.KiB, "the copy is cut to the cap")

	request, err := newLogRelayExportRequest([]*otelv1.LogRecord{published}, true)
	require.NoError(t, err)
	require.LessOrEqual(t, proto.Size(request), maxLogRelayExportBytes)
}
