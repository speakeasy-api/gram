package sessionlimits_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
)

func TestMinimumMatchesEnforcedFloor(t *testing.T) {
	t.Parallel()

	require.Equal(t, sessionlimits.MinimumSeconds, int(mcp.MinimumInactivityTimeout/time.Second))
}

func TestValidate(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		seconds *int
		wantErr string
	}{
		"omitted":       {seconds: nil, wantErr: ""},
		"no limit":      {seconds: new(0), wantErr: ""},
		"floor":         {seconds: new(3600), wantErr: ""},
		"maximum":       {seconds: new(sessionlimits.MaximumSeconds), wantErr: ""},
		"negative":      {seconds: new(-1), wantErr: "must be positive"},
		"below floor":   {seconds: new(3599), wantErr: "at least 3600 seconds"},
		"one second":    {seconds: new(1), wantErr: "at least 3600 seconds"},
		"above maximum": {seconds: new(sessionlimits.MaximumSeconds + 1), wantErr: "must not exceed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := sessionlimits.Validate("limit", tc.seconds)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestParamsAndChanges(t *testing.T) {
	t.Parallel()

	none := pgtype.Int4{Int32: 0, Valid: false}
	hour := pgtype.Int4{Int32: 3600, Valid: true}

	require.Equal(t, none, sessionlimits.CreateParam(nil))
	require.Equal(t, none, sessionlimits.CreateParam(new(0)))
	require.Equal(t, hour, sessionlimits.CreateParam(new(3600)))

	require.Equal(t, none, sessionlimits.UpdateParam(nil))
	require.Equal(t, pgtype.Int4{Int32: 0, Valid: true}, sessionlimits.UpdateParam(new(0)))
	require.Equal(t, hour, sessionlimits.UpdateParam(new(3600)))

	require.False(t, sessionlimits.Changes(hour, nil))
	require.False(t, sessionlimits.Changes(hour, new(3600)))
	require.True(t, sessionlimits.Changes(hour, new(7200)))
	require.True(t, sessionlimits.Changes(hour, new(0)))
	require.False(t, sessionlimits.Changes(none, new(0)))
	require.True(t, sessionlimits.Changes(none, new(3600)))

	require.Nil(t, sessionlimits.View(none))
	require.Equal(t, new(3600), sessionlimits.View(hour))
}
