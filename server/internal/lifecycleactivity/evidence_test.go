package lifecycleactivity

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fixtureSource struct {
	name        string
	observation Observation
	err         error
	seen        *Window
}

func (s fixtureSource) Name() string { return s.name }
func (s fixtureSource) Read(_ context.Context, w Window) (Observation, error) {
	if s.seen != nil {
		*s.seen = w
	}
	return s.observation, s.err
}

func fixtureWindow() Window {
	return Window{OrganizationID: "org_synthetic", From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)}
}

func TestReadPreservesPositiveAcrossSourceFailures(t *testing.T) {
	t.Parallel()
	w := fixtureWindow()
	latest := w.To.Add(-time.Hour)
	report, err := Read(t.Context(), w,
		fixtureSource{name: "audit", observation: Observation{Latest: latest, Complete: true}},
		fixtureSource{name: "requests", err: errors.New("sensitive backend error")},
		fixtureSource{name: "keys", observation: Observation{Complete: true}},
	)
	require.NoError(t, err)
	require.Equal(t, Positive, report.Sources[0].State)
	require.Equal(t, latest, report.Sources[0].Latest)
	require.Equal(t, Unavailable, report.Sources[1].State)
	require.False(t, report.Sources[1].Complete)
	require.Equal(t, SuccessfulEmpty, report.Sources[2].State)
	require.NotContains(t, fmt.Sprintf("%+v", report), "sensitive backend error")
}

func TestReadPreservesPositiveFromIncompleteSource(t *testing.T) {
	t.Parallel()
	w := fixtureWindow()
	latest := w.From
	report, err := Read(t.Context(), w, fixtureSource{name: "audit", observation: Observation{Latest: latest}, err: errors.New("later page unavailable")})
	require.NoError(t, err)
	require.Equal(t, Positive, report.Sources[0].State)
	require.Equal(t, latest, report.Sources[0].Latest)
	require.False(t, report.Sources[0].Complete)
}

func TestReadMissingAndStaleTimestamps(t *testing.T) {
	t.Parallel()
	w := fixtureWindow()
	report, err := Read(t.Context(), w,
		fixtureSource{name: "missing", observation: Observation{Complete: true}},
		fixtureSource{name: "stale", observation: Observation{Latest: w.From.Add(-time.Second), Complete: true}},
		fixtureSource{name: "future", observation: Observation{Latest: w.To, Complete: true}},
		fixtureSource{name: "truncated"},
	)
	require.NoError(t, err)
	require.Equal(t, SuccessfulEmpty, report.Sources[0].State)
	for _, result := range report.Sources[1:] {
		require.Equal(t, Unavailable, result.State)
		require.True(t, result.Latest.IsZero())
	}
}

func TestReadSeparatesStaffSupport(t *testing.T) {
	t.Parallel()
	w := fixtureWindow()
	report, err := Read(t.Context(), w, fixtureSource{name: "audit", observation: Observation{StaffSupportLatest: w.From, Complete: true}})
	require.NoError(t, err)
	require.Equal(t, SuccessfulEmpty, report.Sources[0].State)
	require.Equal(t, w.From, report.Sources[0].StaffSupportLatest)
	require.True(t, report.Sources[0].Latest.IsZero())
}

func TestReadPassesWholeOrganizationWindow(t *testing.T) {
	t.Parallel()
	w := fixtureWindow()
	var seen Window
	_, err := Read(t.Context(), w, fixtureSource{name: "workload", observation: Observation{Complete: true}, seen: &seen})
	require.NoError(t, err)
	require.Equal(t, w, seen)
}

func TestReadRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()
	w := fixtureWindow()
	source := fixtureSource{name: "audit"}
	_, err := Read(t.Context(), w)
	require.Error(t, err)
	_, err = Read(t.Context(), w, source, source)
	require.Error(t, err)
	_, err = Read(t.Context(), w, nil)
	require.Error(t, err)
	w.To = w.From.Add(MaxWindow + time.Second)
	_, err = Read(t.Context(), w, source)
	require.Error(t, err)
	w.To = w.From
	_, err = Read(t.Context(), w, source)
	require.Error(t, err)
}

func TestReadCancellationCannotEstablishEmpty(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	report, err := Read(ctx, fixtureWindow(), fixtureSource{name: "audit", observation: Observation{Complete: true}})
	require.NoError(t, err)
	require.Equal(t, Unavailable, report.Sources[0].State)
}

func TestReadRetainsUnclassifiedActivityWithoutClaimingCustomerUse(t *testing.T) {
	t.Parallel()
	window := fixtureWindow()
	observed := window.From.Add(time.Hour)
	report, err := Read(t.Context(), window, fixtureSource{name: "audit", observation: Observation{UnclassifiedLatest: observed, Complete: true}})
	require.NoError(t, err)
	require.Equal(t, observed, report.Sources[0].UnclassifiedLatest)
	require.Equal(t, Unavailable, report.Sources[0].State)
	require.False(t, report.Sources[0].Complete)
	require.True(t, report.Sources[0].Latest.IsZero())
	require.True(t, report.Sources[0].StaffSupportLatest.IsZero())
}

func TestReadUnclassifiedActivitySurvivesPartialFailure(t *testing.T) {
	t.Parallel()
	window := fixtureWindow()
	customer := window.From.Add(time.Hour)
	unclassified := customer.Add(time.Hour)
	report, err := Read(t.Context(), window, fixtureSource{name: "audit", observation: Observation{Latest: customer, UnclassifiedLatest: unclassified}, err: errors.New("later page unavailable")})
	require.NoError(t, err)
	require.Equal(t, Positive, report.Sources[0].State)
	require.Equal(t, customer, report.Sources[0].Latest)
	require.Equal(t, unclassified, report.Sources[0].UnclassifiedLatest)
	require.False(t, report.Sources[0].Complete)
}

func TestReadBoundsUnclassifiedActivity(t *testing.T) {
	t.Parallel()
	window := fixtureWindow()
	for _, tc := range []struct {
		name     string
		at, want time.Time
	}{
		{name: "before window", at: window.From.Add(-time.Second), want: time.Time{}},
		{name: "inclusive start", at: window.From, want: window.From},
		{name: "exclusive end", at: window.To, want: time.Time{}},
	} {
		report, err := Read(t.Context(), window, fixtureSource{name: "audit", observation: Observation{UnclassifiedLatest: tc.at, Complete: true}})
		require.NoError(t, err, tc.name)
		require.Equal(t, Unavailable, report.Sources[0].State, tc.name)
		require.Equal(t, tc.want, report.Sources[0].UnclassifiedLatest, tc.name)
		require.False(t, report.Sources[0].Complete, tc.name)
	}
}

func TestReadRejectsTypedNilSource(t *testing.T) {
	t.Parallel()
	var source *AuthenticatedRequests
	require.NotPanics(t, func() {
		_, err := Read(t.Context(), fixtureWindow(), fixtureSource{name: "healthy"}, source)
		require.Error(t, err)
	})
}
