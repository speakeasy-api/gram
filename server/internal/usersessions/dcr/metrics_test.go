// External test package on purpose: the instrument name and attribute values
// below are asserted as literals rather than read from the package, because
// they are a wire contract. Dashboards and monitors over DCR registrations are
// written against these strings, so a rename has to fail here.
package dcr_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

const instrumentRegistrations = "dcr.registrations"

func newObservedMetrics(t *testing.T) (*dcr.Metrics, *sdkmetric.ManualReader) {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	return dcr.NewMetrics(provider, testenv.NewLogger(t)), reader
}

func registrationPoints(t *testing.T, reader *sdkmetric.ManualReader) map[attribute.Set]int64 {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))

	points := map[attribute.Set]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != instrumentRegistrations {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok, "the registrations instrument must be an int64 counter")
			require.True(t, sum.IsMonotonic, "the registrations instrument must be a counter")
			for _, dp := range sum.DataPoints {
				points[dp.Attributes] = dp.Value
			}
		}
	}
	return points
}

func TestMetrics_RecordsRegisteredWithAuthMethod(t *testing.T) {
	t.Parallel()

	metrics, reader := newObservedMetrics(t)
	metrics.Record(t.Context(), dcr.Registration{
		Outcome:         dcr.OutcomeRegistered,
		Reason:          dcr.ReasonNone,
		AuthMethod:      "client_secret_basic",
		AttachmentScope: dcr.IssuerAttachmentScopeProject,
	})

	require.Equal(t, map[attribute.Set]int64{
		attribute.NewSet(
			attribute.String("gram.dcr.registration_outcome", "registered"),
			attribute.String("gram.inbound_session_issuer.attachment_scope", "project"),
			attribute.String("gram.oauth.registered_auth_method", "client_secret_basic"),
		): 1,
	}, registrationPoints(t, reader))
}

// The auth method of a refused request is whatever the caller sent, so it
// would make the dimension unbounded.
func TestMetrics_OmitsAuthMethodFromRefusals(t *testing.T) {
	t.Parallel()

	metrics, reader := newObservedMetrics(t)
	metrics.Record(t.Context(), dcr.Registration{
		Outcome:         dcr.OutcomeInvalid,
		Reason:          dcr.ReasonInvalidClientMetadata,
		AuthMethod:      "anything-the-caller-sent",
		AttachmentScope: dcr.IssuerAttachmentScopeOrganization,
	})

	require.Equal(t, map[attribute.Set]int64{
		attribute.NewSet(
			attribute.String("gram.dcr.registration_outcome", "invalid"),
			attribute.String("gram.dcr.registration_reason", "invalid_client_metadata"),
			attribute.String("gram.inbound_session_issuer.attachment_scope", "organization"),
		): 1,
	}, registrationPoints(t, reader))
}

func TestMetrics_RecordsEveryOutcomeAndReason(t *testing.T) {
	t.Parallel()

	cases := []struct {
		outcome dcr.Outcome
		reason  dcr.Reason
		want    [2]string
	}{
		{dcr.OutcomeMalformed, dcr.ReasonContentType, [2]string{"malformed", "content_type"}},
		{dcr.OutcomeMalformed, dcr.ReasonBodyTooLarge, [2]string{"malformed", "body_too_large"}},
		{dcr.OutcomeMalformed, dcr.ReasonInvalidJSON, [2]string{"malformed", "invalid_json"}},
		{dcr.OutcomeInvalid, dcr.ReasonInvalidRedirectURI, [2]string{"invalid", "invalid_redirect_uri"}},
		{dcr.OutcomeInvalid, dcr.ReasonInvalidOther, [2]string{"invalid", "other"}},
		{dcr.OutcomeError, dcr.ReasonInternal, [2]string{"error", "internal"}},
		{dcr.OutcomeError, dcr.ReasonCanceled, [2]string{"error", "canceled"}},
		{dcr.OutcomeDeniedDisabled, dcr.ReasonDisabled, [2]string{"denied_disabled", "disabled"}},
		{dcr.OutcomeDeniedRedirectHost, dcr.ReasonRedirectHost, [2]string{"denied_redirect_host", "redirect_host"}},
	}
	for _, tc := range cases {
		t.Run(tc.want[0]+"/"+tc.want[1], func(t *testing.T) {
			t.Parallel()

			metrics, reader := newObservedMetrics(t)
			metrics.Record(t.Context(), dcr.Registration{Outcome: tc.outcome, Reason: tc.reason, AuthMethod: "", AttachmentScope: dcr.IssuerAttachmentScopeGlobal})

			require.Equal(t, map[attribute.Set]int64{
				attribute.NewSet(
					attribute.String("gram.dcr.registration_outcome", tc.want[0]),
					attribute.String("gram.dcr.registration_reason", tc.want[1]),
					attribute.String("gram.inbound_session_issuer.attachment_scope", "global"),
				): 1,
			}, registrationPoints(t, reader))
		})
	}
}

// A rate-limited request carries no reason.
func TestMetrics_RecordsRateLimitedWithoutAReason(t *testing.T) {
	t.Parallel()

	metrics, reader := newObservedMetrics(t)
	metrics.Record(t.Context(), dcr.Registration{Outcome: dcr.OutcomeRateLimited, Reason: dcr.ReasonNone, AuthMethod: "", AttachmentScope: dcr.IssuerAttachmentScopeProject})

	require.Equal(t, map[attribute.Set]int64{
		attribute.NewSet(
			attribute.String("gram.dcr.registration_outcome", "rate_limited"),
			attribute.String("gram.inbound_session_issuer.attachment_scope", "project"),
		): 1,
	}, registrationPoints(t, reader))
}

// An issuer whose configuration was never loaded has no scope, which is left
// off rather than charted as a scope of its own.
func TestMetrics_OmitsAnEmptyAttachmentScope(t *testing.T) {
	t.Parallel()

	metrics, reader := newObservedMetrics(t)
	metrics.Record(t.Context(), dcr.Registration{Outcome: dcr.OutcomeError, Reason: dcr.ReasonInternal, AuthMethod: "", AttachmentScope: ""})

	require.Equal(t, map[attribute.Set]int64{
		attribute.NewSet(
			attribute.String("gram.dcr.registration_outcome", "error"),
			attribute.String("gram.dcr.registration_reason", "internal"),
		): 1,
	}, registrationPoints(t, reader))
}

func TestMetrics_NilRecordsNothing(t *testing.T) {
	t.Parallel()

	var metrics *dcr.Metrics
	require.NotPanics(t, func() {
		metrics.Record(t.Context(), dcr.Registration{Outcome: dcr.OutcomeRegistered, Reason: dcr.ReasonNone, AuthMethod: "none", AttachmentScope: dcr.IssuerAttachmentScopeProject})
	})
}
