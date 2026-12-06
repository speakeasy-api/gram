package dcr

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

// meterRegistrations counts registration requests by outcome. Dashboards and
// monitors are written against this name, so it is a wire contract.
const meterRegistrations = "dcr.registrations"

// Registration is one registration request as dcr.registrations records it.
// Every field is low-cardinality. The issuer, organization, client, and user
// agent are deliberately absent: they belong on the registration log line.
type Registration struct {
	// Outcome is how the request ended.
	Outcome Outcome

	// Reason is the detail behind any outcome but OutcomeRegistered.
	Reason Reason

	// AuthMethod is the token_endpoint_auth_method the client registered
	// with. Recorded only with OutcomeRegistered: before validation passes it
	// is whatever the caller sent.
	AuthMethod string

	// AttachmentScope is the owner kind of the issuer the request targeted,
	// left off the point when empty.
	AttachmentScope IssuerAttachmentScope
}

// Metrics records registration requests. Safe for concurrent use, and a nil
// *Metrics records nothing; one instance should live for the process lifetime
// so the instrument is created once.
type Metrics struct {
	registrations metric.Int64Counter
}

func NewMetrics(meterProvider metric.MeterProvider, logger *slog.Logger) *Metrics {
	meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/usersessions/dcr")

	registrations, err := meter.Int64Counter(
		meterRegistrations,
		metric.WithDescription("Dynamic client registration requests on inbound session issuers, by outcome, reason, registered auth method, and issuer attachment scope"),
		metric.WithUnit("{registration}"),
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterRegistrations), attr.SlogError(err))
	}

	return &Metrics{registrations: registrations}
}

// Record counts one registration request.
func (m *Metrics) Record(ctx context.Context, registration Registration) {
	if m == nil || m.registrations == nil {
		return
	}
	attrs := []attribute.KeyValue{attr.DCRRegistrationOutcome(registration.Outcome)}
	// Empty only for an issuer whose configuration was never loaded, which
	// is better left out than charted as a scope of its own.
	if registration.AttachmentScope != "" {
		attrs = append(attrs, attr.InboundSessionIssuerAttachmentScope(registration.AttachmentScope))
	}
	if registration.Reason != ReasonNone {
		attrs = append(attrs, attr.DCRRegistrationReason(registration.Reason))
	}
	if registration.Outcome == OutcomeRegistered && registration.AuthMethod != "" {
		attrs = append(attrs, attr.OAuthRegisteredAuthMethod(registration.AuthMethod))
	}
	m.registrations.Add(ctx, 1, metric.WithAttributes(attrs...))
}
