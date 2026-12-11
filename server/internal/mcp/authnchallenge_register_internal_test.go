package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

// A resolution failure is counted by who caused it: a caller that went away
// is canceled, a fault on Speakeasy's side is internal, even when it surfaces
// as a cancellation or a deadline, and any other refusal is not a
// registration attempt at all.
func TestRecordRegistrationResolutionFailure(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		canceled bool
		deadline bool
		err      error
		scope    dcr.IssuerAttachmentScope
		reason   string
	}{
		{name: "request context canceled", canceled: true, deadline: false, err: errors.New("query failed"), scope: "", reason: "canceled"},
		{name: "client closed request", canceled: false, deadline: false, err: oops.C(oops.CodeCanceled), scope: "", reason: "canceled"},
		{name: "backend cancellation under a live request", canceled: false, deadline: false, err: context.Canceled, scope: "", reason: "internal"},
		{name: "backend cancellation wrapped as unexpected", canceled: false, deadline: false, err: oops.E(oops.CodeUnexpected, context.Canceled, "load organization"), scope: "", reason: "internal"},
		{name: "request deadline exceeded", canceled: false, deadline: true, err: oops.E(oops.CodeUnexpected, context.DeadlineExceeded, "load organization"), scope: "", reason: "internal"},
		{name: "server fault", canceled: false, deadline: false, err: oops.E(oops.CodeUnexpected, errors.New("pool closed"), "load organization"), scope: "", reason: "internal"},
		{name: "unclassified error", canceled: false, deadline: false, err: errors.New("pool closed"), scope: "", reason: "internal"},
		{name: "server fault on a resolved issuer", canceled: false, deadline: false, err: oops.E(oops.CodeUnavailable, errors.New("pool closed"), "load organization"), scope: dcr.IssuerAttachmentScopeOrganization, reason: "internal"},
		{name: "not found", canceled: false, deadline: false, err: oops.C(oops.CodeNotFound), scope: "", reason: ""},
		{name: "bad request", canceled: false, deadline: false, err: oops.C(oops.CodeBadRequest), scope: "", reason: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reader := sdkmetric.NewManualReader()
			s := &Service{dcrMetrics: dcr.NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), testenv.NewLogger(t))}
			ctx := t.Context()
			if tc.canceled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if tc.deadline {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			}
			s.recordRegistrationResolutionFailure(ctx, tc.err, tc.scope)

			var rm metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &rm))
			points := map[attribute.Set]int64{}
			for _, scope := range rm.ScopeMetrics {
				for _, m := range scope.Metrics {
					sum, ok := m.Data.(metricdata.Sum[int64])
					require.True(t, ok)
					for _, dp := range sum.DataPoints {
						points[dp.Attributes] = dp.Value
					}
				}
			}
			if tc.reason == "" {
				require.Empty(t, points)
				return
			}
			want := []attribute.KeyValue{
				attribute.String("gram.dcr.registration_outcome", "error"),
				attribute.String("gram.dcr.registration_reason", tc.reason),
			}
			if tc.scope != "" {
				want = append(want, attribute.String("gram.inbound_session_issuer.attachment_scope", string(tc.scope)))
			}
			require.Equal(t, map[attribute.Set]int64{attribute.NewSet(want...): 1}, points)
		})
	}
}

func TestRegister_RequiresIssuerBudget(t *testing.T) {
	t.Parallel()

	client := redis.NewClient(&redis.Options{})
	require.NoError(t, client.Close())
	for name, backend := range map[string]*redis.Client{"missing Redis": nil, "unavailable Redis": client} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			service := &Service{registrationIssuerLimiter: newRegistrationIssuerLimiter(backend, testenv.NewMeterProvider(t))}
			target := registrationTarget{
				issuerID:           uuid.New(),
				issuerPolicyLoaded: true,
				logger:             testenv.NewLogger(t),
			}
			handler := oops.AuthErrHandle(target.logger, func(w http.ResponseWriter, r *http.Request) error {
				return service.serveRegister(w, r, target)
			})
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/register", nil))
			require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
		})
	}
}

func TestRegister_SharesDeadlineAcrossBudgetChecks(t *testing.T) {
	t.Parallel()

	client := redis.NewClient(&redis.Options{})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	var deadlines []time.Time
	client.AddHook(registrationRedisHook{process: func(ctx context.Context, _ redis.Cmder) error {
		deadline, ok := ctx.Deadline()
		require.True(t, ok, "registration budget check needs a deadline")
		deadlines = append(deadlines, deadline)
		if len(deadlines) == 1 {
			return errors.New("caller budget check failed")
		}
		<-ctx.Done()
		return ctx.Err()
	}})
	service := &Service{}
	service.SetRegistrationBudgetRedis(t, client)
	target := registrationTarget{issuerID: uuid.New(), issuerPolicyLoaded: true, logger: testenv.NewLogger(t)}
	ctx := requestip.WithContext(t.Context(), requestip.Result{Addr: netip.MustParseAddr("192.0.2.1"), Source: requestip.SourceHeader})
	callerDeadline := time.Now().Add(250 * time.Millisecond)
	ctx, cancel := context.WithDeadline(ctx, callerDeadline)
	defer cancel()
	w := httptest.NewRecorder()
	handler := oops.AuthErrHandle(target.logger, func(w http.ResponseWriter, r *http.Request) error {
		return service.serveRegister(w, r, target)
	})
	handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/register", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Len(t, deadlines, 2)
	require.Equal(t, deadlines[0], deadlines[1])
	require.Equal(t, callerDeadline, deadlines[0])
}

type registrationRedisHook struct {
	process redis.ProcessHook
}

func (h registrationRedisHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h registrationRedisHook) ProcessHook(redis.ProcessHook) redis.ProcessHook { return h.process }

func (h registrationRedisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
