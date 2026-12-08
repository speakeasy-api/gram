package enrich

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/aivendors"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/otel/dialect"
	"go.opentelemetry.io/otel/attribute"
)

// logClassification resolves the record's identity against the served AI catalog.
type logClassification struct {
	catalog *aivendors.Store
}

func (*logClassification) Name() string {
	return classificationEnricherName
}

func (c *logClassification) Enrich(_ context.Context, record *otelv1.InboundLogRecord) ([]attribute.KeyValue, error) {
	d := dialect.ForLog(record)
	return classify(
		inboundLogSource(record),
		stated(d.EventName(record)),
		stated(d.EventType(record)),
		inboundLogAttributeString(record, string(attr.ProviderKey)),
		stated(d.Provider(record)),
		stated(d.Surface(record)),
		stated(d.Identity(c.catalog.Snapshot(), record)),
	), nil
}
