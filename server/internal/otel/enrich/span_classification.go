package enrich

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/aivendors"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/otel/dialect"
	"go.opentelemetry.io/otel/attribute"
)

// spanClassification resolves the record's identity against the served AI catalog.
type spanClassification struct {
	catalog *aivendors.Store
}

func (*spanClassification) Name() string {
	return classificationEnricherName
}

func (c *spanClassification) Enrich(_ context.Context, span *otelv1.InboundSpan) ([]attribute.KeyValue, error) {
	d := dialect.ForSpan(span)
	return classify(
		inboundSpanSource(span),
		stated(d.EventName(span)),
		stated(d.EventType(span)),
		inboundSpanAttributeString(span, string(attr.ProviderKey)),
		stated(d.Provider(span)),
		stated(d.Surface(span)),
		stated(d.Identity(c.catalog.Snapshot(), span)),
	), nil
}
