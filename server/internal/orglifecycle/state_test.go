package orglifecycle

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEndEpisodePreservesRecoveryHistory(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	restore, retrieve := now.Add(15*24*time.Hour), now.Add(30*24*time.Hour)
	state := State{State: "disabled_restorable", EpisodeID: "episode", WarningStartedAt: &now, PlannedDisableAt: &now, Generation: 8, Eligible: true, DisabledAt: &now, RestoreUntil: &restore, RetrieveUntil: &retrieve, Reminders: map[string]Outcome{"day76": OutcomeSucceeded}, Steps: map[string]Outcome{"revoke_credentials": OutcomeFailed}}
	expected := state
	expected.State = "active"
	expected.CancelledEpisodeID = "episode"
	expected.EpisodeID = ""
	expected.WarningStartedAt = nil
	expected.PlannedDisableAt = nil
	state.EndEpisode()
	require.Equal(t, expected, state)
}
