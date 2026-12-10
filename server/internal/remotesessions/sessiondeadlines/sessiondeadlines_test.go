package sessiondeadlines_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
)

func ts(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, InfinityModifier: pgtype.Finite, Valid: true}
}

func secs(n int32) pgtype.Int4 { return pgtype.Int4{Int32: n, Valid: true} }

func TestCompute(t *testing.T) {
	t.Parallel()

	created := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	authorized := created.Add(time.Minute)
	used := authorized.Add(3 * time.Hour)
	none := pgtype.Timestamptz{}

	for name, tc := range map[string]struct {
		limits     sessiondeadlines.Limits
		grant      sessiondeadlines.Grant
		wantExpiry pgtype.Timestamptz
		wantIdle   pgtype.Timestamptz
	}{
		"no limits": {
			limits: sessiondeadlines.Limits{}, grant: sessiondeadlines.Grant{CreatedAt: ts(created), AuthorizedAt: ts(authorized), LastUsedAt: ts(used)},
			wantExpiry: none, wantIdle: none,
		},
		"maximum from authorization": {
			limits: sessiondeadlines.Limits{MaximumSeconds: secs(8 * 3600)}, grant: sessiondeadlines.Grant{CreatedAt: ts(created), AuthorizedAt: ts(authorized), LastUsedAt: ts(used)},
			wantExpiry: ts(authorized.Add(8 * time.Hour)), wantIdle: none,
		},
		"legacy grant counts from creation": {
			limits: sessiondeadlines.Limits{InactivitySeconds: secs(3600), MaximumSeconds: secs(8 * 3600)}, grant: sessiondeadlines.Grant{CreatedAt: ts(created)},
			wantExpiry: ts(created.Add(8 * time.Hour)), wantIdle: ts(created.Add(time.Hour)),
		},
		"inactivity from last use": {
			limits: sessiondeadlines.Limits{InactivitySeconds: secs(2 * 3600)}, grant: sessiondeadlines.Grant{CreatedAt: ts(created), AuthorizedAt: ts(authorized), LastUsedAt: ts(used)},
			wantExpiry: none, wantIdle: ts(used.Add(2 * time.Hour)),
		},
		"sub-hour timeout is floored at an hour": {
			limits: sessiondeadlines.Limits{InactivitySeconds: secs(1800)}, grant: sessiondeadlines.Grant{CreatedAt: ts(created), AuthorizedAt: ts(authorized), LastUsedAt: ts(used)},
			wantExpiry: none, wantIdle: ts(used.Add(time.Hour)),
		},
		"inactivity never past the maximum": {
			limits: sessiondeadlines.Limits{InactivitySeconds: secs(3600), MaximumSeconds: secs(3 * 3600)}, grant: sessiondeadlines.Grant{CreatedAt: ts(created), AuthorizedAt: ts(authorized), LastUsedAt: ts(used)},
			wantExpiry: ts(authorized.Add(3 * time.Hour)), wantIdle: ts(authorized.Add(3 * time.Hour)),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := sessiondeadlines.Compute(tc.limits, tc.grant)
			require.True(t, got.Equal(sessiondeadlines.Deadlines{Expires: tc.wantExpiry, IdleExpires: tc.wantIdle}), "got %+v", got)
		})
	}
}

func TestDeadlines(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	d := sessiondeadlines.Deadlines{Expires: ts(now.Add(time.Hour)), IdleExpires: ts(now)}
	require.Equal(t, ts(now), d.Earliest())
	require.True(t, d.PassedBy(now), "a deadline at now has passed")
	require.False(t, d.PassedBy(now.Add(-time.Nanosecond)))
	require.False(t, sessiondeadlines.Deadlines{}.PassedBy(now), "no deadline never passes")
	require.True(t, d.Equal(sessiondeadlines.Deadlines{Expires: ts(now.Add(time.Hour).In(time.FixedZone("x", 3600))), IdleExpires: ts(now)}), "equality is by instant")
	require.False(t, d.Equal(sessiondeadlines.Deadlines{Expires: ts(now.Add(time.Hour))}))
}
