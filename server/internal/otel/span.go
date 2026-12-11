package otel

import (
	"context"
	"fmt"
	"strings"
	"sync"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"google.golang.org/protobuf/proto"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/otel/enrich"
)

const (
	otlpTraceIDSize = 16
	otlpSpanIDSize  = 8

	// maxSpanRelayExportBytes bounds a single relayed OTLP trace export.
	maxSpanRelayExportBytes = 4 * constants.MiB

	// spanRelayEnvelopeHeadroom reserves space for OTLP export wrappers and
	// fixed enrichments added between ingestion and destination delivery.
	spanRelayEnvelopeHeadroom = 256 * constants.KiB

	// maxOTLPSpanBytes bounds a single serialized InboundSpan including its
	// attached resource, scope, provenance, and copied agent enrichments.
	maxOTLPSpanBytes = maxSpanRelayExportBytes - spanRelayEnvelopeHeadroom
)

// spanBudgetEnrichers are the agent enrichers used to measure a span. They run
// over an empty catalog: a catalog identity only adds short product and client
// ids, which spanRelayEnvelopeHeadroom covers.
var spanBudgetEnrichers = sync.OnceValue(func() []enrich.SpanEnricher {
	return enrich.SpanAgentAttributes(aivendors.NewStore(aivendors.NewSnapshot(nil)))
})

type spanLike interface {
	GetTraceId() []byte
	GetSpanId() []byte
	GetName() string
	GetStartTimeUnixNano() uint64
	GetEndTimeUnixNano() uint64
}

func inboundSpanRelayBudgetSize(ctx context.Context, span *otelv1.InboundSpan) (int, error) {
	baseSize := proto.Size(span)
	if baseSize > maxOTLPSpanBytes {
		return baseSize, nil
	}

	enrichment := new(otelv1.Span)
	for _, enricher := range spanBudgetEnrichers() {
		attrs, err := enricher.Enrich(ctx, span)
		if err != nil {
			return 0, fmt.Errorf("measure span enrichment %s: %w", enricher.Name(), err)
		}
		if err := applySpanEnrichments(enrichment, attrs); err != nil {
			return 0, fmt.Errorf("measure span enrichment %s: %w", enricher.Name(), err)
		}
	}
	return baseSize + proto.Size(enrichment), nil
}

func validateInboundSpan(span *otelv1.InboundSpan) error {
	if span == nil {
		return oops.E(oops.CodeBadRequest, nil, "span is nil")
	}
	size, err := inboundSpanRelayBudgetSize(context.Background(), span)
	if err != nil {
		return err
	}
	if size > maxOTLPSpanBytes {
		return fmt.Errorf("span exceeds maximum size of %d bytes: got %d bytes", maxOTLPSpanBytes, size)
	}
	return validateSpan(span)
}

func validateSpan(span spanLike) error {
	if span == nil {
		return oops.E(oops.CodeBadRequest, nil, "span is nil")
	}
	if len(span.GetTraceId()) == 0 {
		return oops.E(oops.CodeBadRequest, nil, "span trace_id is empty")
	}
	if len(span.GetTraceId()) != otlpTraceIDSize {
		return oops.E(oops.CodeBadRequest, nil, "span trace_id must be %d bytes", otlpTraceIDSize)
	}
	if len(span.GetSpanId()) == 0 {
		return oops.E(oops.CodeBadRequest, nil, "span span_id is empty")
	}
	if len(span.GetSpanId()) != otlpSpanIDSize {
		return oops.E(oops.CodeBadRequest, nil, "span span_id must be %d bytes", otlpSpanIDSize)
	}
	if len(span.GetName()) == 0 || strings.TrimSpace(span.GetName()) == "" {
		return oops.E(oops.CodeBadRequest, nil, "span name is empty")
	}
	if span.GetStartTimeUnixNano() == 0 {
		return oops.E(oops.CodeBadRequest, nil, "span start_time_unix_nano is zero")
	}
	if span.GetEndTimeUnixNano() == 0 {
		return oops.E(oops.CodeBadRequest, nil, "span end_time_unix_nano is zero")
	}
	if span.GetEndTimeUnixNano() < span.GetStartTimeUnixNano() {
		return oops.E(oops.CodeBadRequest, nil, "span end_time_unix_nano is before start_time_unix_nano")
	}
	return nil
}
