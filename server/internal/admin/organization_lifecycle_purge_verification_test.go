package admin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOrganizationLifecyclePurgeVerificationRequiresCleanup(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	keys := []string{"purge_database", "purge_objects", "purge_analytics", "purge_cache", "purge_external", "anonymize_history"}
	for _, key := range keys {
		for _, outcome := range []LifecycleOutcome{"", LifecycleOutcomeFailed, "unknown"} {
			t.Run(key+"/"+string(outcome), func(t *testing.T) {
				t.Parallel()
				steps := map[string]LifecycleOutcome{}
				for _, cleanup := range keys {
					steps[cleanup] = LifecycleOutcomeSucceeded
				}
				if outcome == "" {
					delete(steps, key)
				} else {
					steps[key] = outcome
				}
				state := OrganizationLifecycleState{State: "purge_in_progress", Generation: 5, RetrieveUntil: &now, Steps: steps}
				verify := OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: 5, OutcomeKey: "verify_purge", Outcome: LifecycleOutcomeSucceeded}
				rejected, err := transitionOrganizationLifecycle(state, OrganizationAccessState{}, verify, now)
				require.ErrorIs(t, err, ErrLifecycleTransition)
				require.Equal(t, state, rejected)
				// A stale success receipt must not allow finishing incomplete cleanup.
				stale := state
				stale.Steps = copyLifecycleOutcomes(state.Steps)
				stale.Steps["verify_purge"] = LifecycleOutcomeSucceeded
				_, err = transitionOrganizationLifecycle(stale, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "finish_purge", ExpectedGeneration: 5}, now)
				require.ErrorIs(t, err, ErrLifecycleTransition)

				state, err = transitionOrganizationLifecycle(state, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: 5, OutcomeKey: key, Outcome: LifecycleOutcomeSucceeded}, now)
				require.NoError(t, err)
				state, err = transitionOrganizationLifecycle(state, OrganizationAccessState{}, verify, now)
				require.NoError(t, err)
				state, err = transitionOrganizationLifecycle(state, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "finish_purge", ExpectedGeneration: 5}, now)
				require.NoError(t, err)
				require.Equal(t, "purged", state.State)
			})
		}
	}
}

func TestOrganizationLifecyclePurgeVerificationOutcomesAndReceiptBinding(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, cleanupOutcome := range []LifecycleOutcome{LifecycleOutcomeSucceeded, LifecycleOutcomeSkipped} {
		t.Run(string(cleanupOutcome), func(t *testing.T) {
			t.Parallel()
			state := OrganizationLifecycleState{State: "purge_in_progress", Generation: 5, RetrieveUntil: &now, Steps: map[string]LifecycleOutcome{}}
			keys := []string{"purge_database", "purge_objects", "purge_analytics", "purge_cache", "purge_external", "anonymize_history"}
			for _, key := range keys {
				state.Steps[key] = cleanupOutcome
			}
			for _, outcome := range []LifecycleOutcome{LifecycleOutcomeSkipped, "unknown"} {
				rejected, err := transitionOrganizationLifecycle(state, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: 5, OutcomeKey: "verify_purge", Outcome: outcome}, now)
				require.ErrorIs(t, err, ErrLifecycleTransition)
				require.Equal(t, state, rejected)
			}
			failed, err := transitionOrganizationLifecycle(state, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: 5, OutcomeKey: "verify_purge", Outcome: LifecycleOutcomeFailed}, now)
			require.NoError(t, err)
			require.Equal(t, LifecycleOutcomeFailed, failed.Steps["verify_purge"])
			_, err = transitionOrganizationLifecycle(failed, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "finish_purge", ExpectedGeneration: 5}, now)
			require.ErrorIs(t, err, ErrLifecycleTransition)
			verified, err := transitionOrganizationLifecycle(failed, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: 5, OutcomeKey: "verify_purge", Outcome: LifecycleOutcomeSucceeded}, now)
			require.NoError(t, err)
			for _, key := range keys {
				unchanged, err := transitionOrganizationLifecycle(verified, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: 5, OutcomeKey: key, Outcome: LifecycleOutcomeFailed}, now)
				require.ErrorIs(t, err, ErrLifecycleConflict)
				require.Equal(t, verified, unchanged)
				unchanged, err = transitionOrganizationLifecycle(verified, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: 5, OutcomeKey: key, Outcome: cleanupOutcome}, now)
				require.NoError(t, err)
				require.Equal(t, verified, unchanged)
			}
			finished, err := transitionOrganizationLifecycle(verified, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "finish_purge", ExpectedGeneration: 5}, now)
			require.NoError(t, err)
			require.Equal(t, "purged", finished.State)
		})
	}
}
