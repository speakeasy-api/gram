package mcp

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
)

func TestNewRefreshLifetime(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	far := now.Add(30 * 24 * time.Hour)
	unset := pgtype.Int4{Int32: 0, Valid: false}
	seconds := func(d time.Duration) pgtype.Int4 {
		return pgtype.Int4{Int32: int32(d / time.Second), Valid: true}
	}

	for _, tc := range []struct {
		name        string
		absolute    time.Time
		rotated     bool
		recorded    pgtype.Int4
		issuer      pgtype.Int4
		wantTimeout pgtype.Int4
		wantRefresh time.Time
	}{
		{name: "new sign-in takes the issuer's timeout", absolute: far, rotated: false, recorded: unset, issuer: seconds(2 * time.Hour), wantTimeout: seconds(2 * time.Hour), wantRefresh: now.Add(2 * time.Hour)},
		{name: "new sign-in without an issuer timeout", absolute: far, rotated: false, recorded: unset, issuer: unset, wantTimeout: unset, wantRefresh: far},
		{name: "short timeout raised to the minimum", absolute: far, rotated: false, recorded: unset, issuer: seconds(5 * time.Minute), wantTimeout: seconds(MinimumInactivityTimeout), wantRefresh: now.Add(MinimumInactivityTimeout)},
		{name: "non-positive issuer timeout is none", absolute: far, rotated: false, recorded: unset, issuer: seconds(0), wantTimeout: unset, wantRefresh: far},
		{name: "absolute deadline caps the refresh deadline", absolute: now.Add(30 * time.Minute), rotated: false, recorded: unset, issuer: seconds(2 * time.Hour), wantTimeout: seconds(2 * time.Hour), wantRefresh: now.Add(30 * time.Minute)},
		{name: "rotation keeps the recorded timeout", absolute: far, rotated: true, recorded: seconds(3 * time.Hour), issuer: seconds(3 * time.Hour), wantTimeout: seconds(3 * time.Hour), wantRefresh: now.Add(3 * time.Hour)},
		{name: "rotation applies a tighter issuer timeout", absolute: far, rotated: true, recorded: seconds(4 * time.Hour), issuer: seconds(2 * time.Hour), wantTimeout: seconds(2 * time.Hour), wantRefresh: now.Add(2 * time.Hour)},
		{name: "rotation ignores a looser issuer timeout", absolute: far, rotated: true, recorded: seconds(2 * time.Hour), issuer: seconds(8 * time.Hour), wantTimeout: seconds(2 * time.Hour), wantRefresh: now.Add(2 * time.Hour)},
		{name: "rotation keeps the timeout when the issuer clears it", absolute: far, rotated: true, recorded: seconds(2 * time.Hour), issuer: unset, wantTimeout: seconds(2 * time.Hour), wantRefresh: now.Add(2 * time.Hour)},
		{name: "rotation raises a tighter issuer timeout to the minimum", absolute: far, rotated: true, recorded: seconds(2 * time.Hour), issuer: seconds(10 * time.Minute), wantTimeout: seconds(MinimumInactivityTimeout), wantRefresh: now.Add(MinimumInactivityTimeout)},
		{name: "rotation without a recorded timeout never adopts one", absolute: far, rotated: true, recorded: unset, issuer: seconds(2 * time.Hour), wantTimeout: unset, wantRefresh: far},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := newRefreshLifetime(now, tc.absolute, tc.rotated, tc.recorded, tc.issuer)
			require.Equal(t, tc.wantTimeout, got.InactivityTimeoutSeconds)
			require.Equal(t, pgtype.Timestamptz{Time: tc.absolute, InfinityModifier: pgtype.Finite, Valid: true}, got.AbsoluteExpiresAt)
			require.Equal(t, tc.wantRefresh, got.RefreshExpiresAt)
		})
	}
}
