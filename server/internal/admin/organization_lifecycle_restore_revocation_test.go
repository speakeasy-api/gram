package admin

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
)

func TestOrganizationLifecycleRestoreRequiresRevocation(t *testing.T) {
	t.Parallel()
	for _, outcome := range []LifecycleOutcome{"", LifecycleOutcomeFailed, LifecycleOutcomeSkipped, LifecycleOutcomeSucceeded} {
		name := string(outcome)
		if name == "" {
			name = "pending"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			disabled := organizationLifecyclePolicyDisabledState(t)
			if outcome != "" {
				disabled.Steps["revoke_credentials"] = outcome
			}
			now := disabled.RestoreUntil.Add(-time.Hour)
			allowed := outcome == LifecycleOutcomeSucceeded
			require.Equal(t, allowed, lifecycleWorkAllowed(disabled, "restore", now))
			after, err := transitionOrganizationLifecycle(disabled, OrganizationAccessState{DisabledAt: disabled.DisabledAt}, OrganizationLifecycleRequest{Action: "restore", ExpectedGeneration: disabled.Generation, FreshAuthority: true}, now)
			if allowed {
				require.NoError(t, err)
				require.Equal(t, "active", after.State)
				require.Equal(t, disabled.Generation+1, after.Generation)
			} else {
				require.ErrorIs(t, err, ErrLifecycleTransition)
				require.Equal(t, disabled, after)
			}
		})
	}
}

func TestOrganizationLifecycleRestoreRevocationReceiptTx(t *testing.T) {
	t.Parallel()
	for _, outcome := range []LifecycleOutcome{"", LifecycleOutcomeFailed, LifecycleOutcomeSkipped, LifecycleOutcomeSucceeded} {
		name := string(outcome)
		if name == "" {
			name = "pending"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, service, db := newTestAdminService(t)
			const org = "org_restore_revocation_placeholder"
			disabledAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
			restoreUntil, retrieveUntil := disabledAt.Add(15*24*time.Hour), disabledAt.Add(30*24*time.Hour)
			seedOrg(t, ctx, db, orgFixture{id: org, name: "Restore Revocation", slug: "restore-revocation", disabledAt: &disabledAt})
			before := OrganizationLifecycleState{State: "disabled_restorable", Generation: 7, EpisodeID: "episode", DisabledAt: &disabledAt, RestoreUntil: &restoreUntil, RetrieveUntil: &retrieveUntil, Steps: map[string]LifecycleOutcome{}}
			if outcome != "" {
				before.Steps["revoke_credentials"] = outcome
			}
			encoded, err := json.Marshal(before)
			require.NoError(t, err)
			_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: before.Generation, State: encoded})
			require.NoError(t, err)

			tx := testenv.BeginTx(t, ctx, db)
			_, admissionErr := CheckOrganizationLifecycleWorkTx(ctx, tx, org, before.Generation, "restore")
			after, mutationErr := MutateOrganizationLifecycleTx(ctx, tx, service.audit, OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: before.Generation, OperationID: "restore", Action: "restore", Reason: "support_recovery", Actor: urn.NewSystemPrincipal("test"), FreshAuthority: true})
			if outcome == LifecycleOutcomeSucceeded {
				require.NoError(t, admissionErr)
				require.NoError(t, mutationErr)
				require.Equal(t, "active", after.State)
				require.Equal(t, before.Generation+1, after.Generation)
			} else {
				require.ErrorIs(t, admissionErr, ErrLifecycleTransition)
				require.ErrorIs(t, mutationErr, ErrLifecycleTransition)
				require.Equal(t, before.Generation, after.Generation)
			}
			access, err := LockOrganizationAccessTx(ctx, tx, org)
			require.NoError(t, err)
			if outcome == LifecycleOutcomeSucceeded {
				require.Nil(t, access.DisabledAt)
			} else {
				require.Equal(t, disabledAt, access.DisabledAt.UTC())
				persisted, err := GetOrganizationLifecycleTx(ctx, tx, org)
				require.NoError(t, err)
				requireLifecycleStateRoundTrip(t, before, persisted)
			}
		})
	}
}

func TestOrganizationLifecycleRejectSkippedRevocationReceiptTx(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const org = "org_revocation_retry_placeholder"
	disabledAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	restoreUntil, retrieveUntil := disabledAt.Add(15*24*time.Hour), disabledAt.Add(30*24*time.Hour)
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Revocation Retry", slug: "revocation-retry", disabledAt: &disabledAt})
	before := OrganizationLifecycleState{State: "disabled_restorable", Generation: 7, DisabledAt: &disabledAt, RestoreUntil: &restoreUntil, RetrieveUntil: &retrieveUntil, Steps: map[string]LifecycleOutcome{}}
	encoded, err := json.Marshal(before)
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: before.Generation, State: encoded})
	require.NoError(t, err)
	tx := testenv.BeginTx(t, ctx, db)
	req := OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: before.Generation, OperationID: "revoke-skipped", Action: "step", Reason: "support_recovery", Actor: urn.NewSystemPrincipal("test"), OutcomeKey: "revoke_credentials", Outcome: LifecycleOutcomeSkipped}
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
	require.ErrorIs(t, err, ErrLifecycleTransition)
	persisted, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	requireLifecycleStateRoundTrip(t, before, persisted)
	// An invalid skipped receipt must not prevent a later genuine attempt.
	req.OperationID, req.Outcome = "revoke-failed", LifecycleOutcomeFailed
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
	require.NoError(t, err)
	_, err = CheckOrganizationLifecycleWorkTx(ctx, tx, org, before.Generation, "restore")
	require.ErrorIs(t, err, ErrLifecycleTransition)
	req.OperationID, req.Outcome = "revoke-succeeded", LifecycleOutcomeSucceeded
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
	require.NoError(t, err)
	_, err = CheckOrganizationLifecycleWorkTx(ctx, tx, org, before.Generation, "restore")
	require.NoError(t, err)
	req.OperationID, req.Outcome = "revoke-regression", LifecycleOutcomeFailed
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
	require.ErrorIs(t, err, ErrLifecycleConflict)
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: before.Generation, OperationID: "restore", Action: "restore", Reason: "support_recovery", Actor: urn.NewSystemPrincipal("test"), FreshAuthority: true})
	require.NoError(t, err)
	access, err := LockOrganizationAccessTx(ctx, tx, org)
	require.NoError(t, err)
	require.Nil(t, access.DisabledAt)
}
