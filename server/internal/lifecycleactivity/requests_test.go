package lifecycleactivity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type requestLogBackendFunc func(context.Context, Window, int) (RequestLogPage, error)

func (f requestLogBackendFunc) ReadRequestLogs(ctx context.Context, window Window, limit int) (RequestLogPage, error) {
	return f(ctx, window, limit)
}

func requestTestWindow() Window {
	from := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	return Window{OrganizationID: "org-example", From: from, To: from.Add(24 * time.Hour)}
}

func TestAuthenticatedRequestsClassification(t *testing.T) {
	t.Parallel()
	window := requestTestWindow()
	at := window.From.Add(time.Hour)
	for _, tt := range []struct {
		name     string
		log      RequestLog
		latest   time.Time
		staff    time.Time
		complete bool
	}{
		{name: "admitted read-only dashboard", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: true, Actor: RequestActorCustomer}, latest: at, staff: time.Time{}, complete: true},
		{name: "admitted operation later fails", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: true, Actor: RequestActorCustomer}, latest: at, staff: time.Time{}, complete: true},
		{name: "failed authentication", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: false, Actor: RequestActorCustomer}, latest: time.Time{}, staff: time.Time{}, complete: true},
		{name: "anonymous", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: false, Actor: RequestActorUnknown}, latest: time.Time{}, staff: time.Time{}, complete: true},
		{name: "maintenance", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: true, Actor: RequestActorPlatform}, latest: time.Time{}, staff: time.Time{}, complete: true},
		{name: "staff support", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: true, Actor: RequestActorStaffSupport}, latest: time.Time{}, staff: at, complete: true},
		{name: "unknown staff classification", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: true, Actor: RequestActorUnknown}, latest: time.Time{}, staff: time.Time{}, complete: false},
		{name: "unknown actor value", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: true, Actor: RequestActor(255)}, latest: time.Time{}, staff: time.Time{}, complete: false},
		{name: "different tenant", log: RequestLog{OrganizationID: "org-other", ObservedAt: at, Admitted: true, Actor: RequestActorCustomer}, latest: time.Time{}, staff: time.Time{}, complete: false},
		{name: "missing tenant", log: RequestLog{OrganizationID: "", ObservedAt: at, Admitted: true, Actor: RequestActorCustomer}, latest: time.Time{}, staff: time.Time{}, complete: false},
		{name: "missing timestamp", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: time.Time{}, Admitted: true, Actor: RequestActorCustomer}, latest: time.Time{}, staff: time.Time{}, complete: false},
		{name: "stale timestamp", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: window.From.Add(-time.Second), Admitted: true, Actor: RequestActorCustomer}, latest: time.Time{}, staff: time.Time{}, complete: false},
		{name: "inclusive start", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: window.From, Admitted: true, Actor: RequestActorCustomer}, latest: window.From, staff: time.Time{}, complete: true},
		{name: "exclusive end", log: RequestLog{OrganizationID: window.OrganizationID, ObservedAt: window.To, Admitted: true, Actor: RequestActorCustomer}, latest: time.Time{}, staff: time.Time{}, complete: false},
	} {
		source := AuthenticatedRequests{Backend: requestLogBackendFunc(func(ctx context.Context, got Window, limit int) (RequestLogPage, error) {
			require.Equal(t, window, got, tt.name)
			require.Equal(t, RequestLogLimit, limit, tt.name)
			deadline, ok := ctx.Deadline()
			require.True(t, ok, tt.name)
			require.LessOrEqual(t, time.Until(deadline), SourceTimeout, tt.name)
			return RequestLogPage{Logs: []RequestLog{tt.log}, Complete: true}, nil
		})}
		got, err := source.Read(t.Context(), window)
		require.NoError(t, err, tt.name)
		require.Equal(t, tt.latest, got.Latest, tt.name)
		require.Equal(t, tt.staff, got.StaffSupportLatest, tt.name)
		require.Equal(t, tt.complete, got.Complete, tt.name)
	}
}

func TestAuthenticatedRequestsPartialEvidence(t *testing.T) {
	t.Parallel()
	window := requestTestWindow()
	first := window.From.Add(time.Hour)
	latest := first.Add(time.Hour)
	failure := errors.New("query failed")
	for _, tt := range []struct {
		name     string
		complete bool
		err      error
	}{
		{name: "complete", complete: true, err: nil},
		{name: "truncated", complete: false, err: nil},
		{name: "query failure with rows", complete: true, err: failure},
	} {
		source := AuthenticatedRequests{Backend: requestLogBackendFunc(func(context.Context, Window, int) (RequestLogPage, error) {
			// There is no project or user selector: all trusted rows for the
			// organization contribute, regardless of the originating user/project.
			return RequestLogPage{Logs: []RequestLog{
				{OrganizationID: window.OrganizationID, ObservedAt: latest, Admitted: true, Actor: RequestActorCustomer},
				{OrganizationID: window.OrganizationID, ObservedAt: first, Admitted: true, Actor: RequestActorCustomer},
				{OrganizationID: window.OrganizationID, ObservedAt: latest.Add(time.Hour), Admitted: true, Actor: RequestActorStaffSupport},
			}, Complete: tt.complete}, tt.err
		})}
		got, err := source.Read(t.Context(), window)
		require.ErrorIs(t, err, tt.err, tt.name)
		require.Equal(t, latest, got.Latest, tt.name)
		require.Equal(t, latest.Add(time.Hour), got.StaffSupportLatest, tt.name)
		require.Equal(t, tt.complete && tt.err == nil, got.Complete, tt.name)
	}
}

func TestAuthenticatedRequestsAvailability(t *testing.T) {
	t.Parallel()
	window := requestTestWindow()
	for _, tt := range []struct {
		name   string
		source AuthenticatedRequests
		state  State
	}{
		{name: "unconfigured", source: AuthenticatedRequests{Backend: nil}, state: Unavailable},
		{name: "empty exhausted query regardless of historical retention", source: AuthenticatedRequests{Backend: requestLogBackendFunc(func(context.Context, Window, int) (RequestLogPage, error) {
			return RequestLogPage{Logs: nil, Complete: true}, nil
		})}, state: SuccessfulEmpty},
		{name: "query error", source: AuthenticatedRequests{Backend: requestLogBackendFunc(func(context.Context, Window, int) (RequestLogPage, error) {
			return RequestLogPage{}, errors.New("backend error")
		})}, state: Unavailable},
		{name: "query not exhausted", source: AuthenticatedRequests{Backend: requestLogBackendFunc(func(context.Context, Window, int) (RequestLogPage, error) {
			return RequestLogPage{}, nil
		})}, state: Unavailable},
	} {
		report, err := Read(t.Context(), window, tt.source)
		require.NoError(t, err, tt.name)
		require.Len(t, report.Sources, 1, tt.name)
		require.Equal(t, tt.state, report.Sources[0].State, tt.name)
		require.Equal(t, "authenticated_requests", report.Sources[0].Source, tt.name)
	}
	_, err := (AuthenticatedRequests{}).Read(t.Context(), window)
	require.ErrorIs(t, err, ErrRequestLogsUnavailable)
}

func TestAuthenticatedRequestsBounds(t *testing.T) {
	t.Parallel()
	window := requestTestWindow()
	calls := 0
	source := AuthenticatedRequests{Backend: requestLogBackendFunc(func(context.Context, Window, int) (RequestLogPage, error) {
		calls++
		logs := make([]RequestLog, RequestLogLimit+1)
		for i := range logs {
			logs[i] = RequestLog{OrganizationID: window.OrganizationID, ObservedAt: window.From, Admitted: true, Actor: RequestActorCustomer}
		}
		logs[RequestLogLimit].ObservedAt = window.From.Add(time.Hour)
		return RequestLogPage{Logs: logs, Complete: true}, nil
	})}
	got, err := source.Read(t.Context(), window)
	require.NoError(t, err)
	require.False(t, got.Complete, "over-limit page must be incomplete")
	require.Equal(t, window.From, got.Latest, "over-limit rows must not contribute")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = source.Read(ctx, window)
	require.ErrorIs(t, err, context.Canceled)
	for _, invalid := range []Window{
		{},
		{OrganizationID: window.OrganizationID, From: window.From, To: window.From},
		{OrganizationID: window.OrganizationID, From: window.From, To: window.From.Add(MaxWindow + time.Second)},
	} {
		_, err := source.Read(t.Context(), invalid)
		require.Error(t, err, "invalid window: %#v", invalid)
	}
	require.Equal(t, 1, calls, "invalid/canceled reads must not reach backend")
}

func TestAuthenticatedRequestsUnclassifiedEvidence(t *testing.T) {
	t.Parallel()
	window := requestTestWindow()
	at := window.From.Add(time.Hour)
	for _, actor := range []RequestActor{RequestActorUnknown, RequestActor(255)} {
		for _, positive := range []bool{false, true} {
			source := AuthenticatedRequests{Backend: requestLogBackendFunc(func(context.Context, Window, int) (RequestLogPage, error) {
				logs := []RequestLog{
					{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: true, Actor: actor},
					{OrganizationID: window.OrganizationID, ObservedAt: window.From, Admitted: true, Actor: actor},
				}
				if positive {
					logs = append(logs, RequestLog{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: true, Actor: RequestActorCustomer})
				}
				return RequestLogPage{Logs: logs, Complete: true}, nil
			})}
			report, err := Read(t.Context(), window, source)
			require.NoError(t, err)
			got := report.Sources[0]
			require.Equal(t, at, got.UnclassifiedLatest)
			require.False(t, got.Complete)
			require.Zero(t, got.StaffSupportLatest)
			if positive {
				require.Equal(t, Positive, got.State)
				require.Equal(t, at, got.Latest)
			} else {
				require.Equal(t, Unavailable, got.State)
				require.Zero(t, got.Latest)
			}
		}
	}
}

func TestAuthenticatedRequestsValidatesExcludedTimestamps(t *testing.T) {
	t.Parallel()
	window := requestTestWindow()
	for _, actor := range []RequestActor{RequestActorCustomer, RequestActorPlatform, RequestActorUnknown} {
		for _, at := range []time.Time{{}, window.From.Add(-time.Second), window.To} {
			source := AuthenticatedRequests{Backend: requestLogBackendFunc(func(context.Context, Window, int) (RequestLogPage, error) {
				return RequestLogPage{Logs: []RequestLog{{OrganizationID: window.OrganizationID, ObservedAt: at, Admitted: actor != RequestActorCustomer, Actor: actor}}, Complete: true}, nil
			})}
			report, err := Read(t.Context(), window, source)
			require.NoError(t, err)
			require.Equal(t, Result{Source: source.Name(), State: Unavailable}, report.Sources[0])
		}
	}
}

func TestAuthenticatedRequestsTypedNilBackend(t *testing.T) {
	t.Parallel()
	var pointer *requestLogBackendFunc
	var function requestLogBackendFunc
	for _, backend := range []RequestLogBackend{pointer, function} {
		require.NotPanics(t, func() {
			got, err := (AuthenticatedRequests{Backend: backend}).Read(t.Context(), requestTestWindow())
			require.ErrorIs(t, err, ErrRequestLogsUnavailable)
			require.False(t, got.Complete)
		})
	}
}
