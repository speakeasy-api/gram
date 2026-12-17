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

func TestOrganizationLifecyclePurgeCompletionRetainsMetadataAnchor(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	const org = "org_lifecycle_purge_anchor_placeholder"
	disabled := time.Now().UTC().Add(-31 * 24 * time.Hour).Truncate(time.Microsecond)
	restore, retrieve := disabled.Add(15*24*time.Hour), disabled.Add(30*24*time.Hour)
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Retained Purge Anchor", slug: "retained-purge-anchor", disabledAt: &disabled})
	state := OrganizationLifecycleState{State: "disabled_retrievable", Generation: 4, Eligible: true, DisabledAt: &disabled, RestoreUntil: &restore, RetrieveUntil: &retrieve}
	encoded, err := json.Marshal(state)
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: state.Generation, State: encoded})
	require.NoError(t, err)
	actor := urn.NewSystemPrincipal("lifecycle-purge-test")
	for _, operation := range []struct{ action, step string }{
		{action: "begin_purge"},
		{action: "step", step: "purge_database"},
		{action: "step", step: "purge_objects"},
		{action: "step", step: "purge_analytics"},
		{action: "step", step: "purge_cache"},
		{action: "step", step: "purge_external"},
		{action: "step", step: "anonymize_history"},
		{action: "step", step: "verify_purge"},
		{action: "finish_purge"},
	} {
		tx := testenv.BeginTx(t, ctx, db)
		if operation.action != "begin_purge" {
			_, err := CheckOrganizationLifecycleWorkTx(ctx, tx, org, state.Generation, "purge")
			require.NoError(t, err)
		}
		// These are synthetic completion receipts, not an implementation of cleanup.
		state, err = MutateOrganizationLifecycleTx(ctx, tx, svc.audit, OrganizationLifecycleRequest{
			OrganizationID: org, ExpectedGeneration: state.Generation,
			OperationID: operation.action + operation.step, Action: operation.action,
			Reason: "inactivity", Actor: actor, OutcomeKey: operation.step, Outcome: LifecycleOutcomeSucceeded,
		})
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
		require.WithinDuration(t, disabled, *state.DisabledAt, 0)
		require.WithinDuration(t, restore, *state.RestoreUntil, 0)
		require.WithinDuration(t, retrieve, *state.RetrieveUntil, 0)
	}
	require.Equal(t, "purged", state.State)
	require.NotNil(t, state.PurgedAt)
	require.Equal(t, LifecycleOutcomeSucceeded, state.Steps["verify_purge"])
	tx := testenv.BeginTx(t, ctx, db)
	access, err := LockOrganizationAccessTx(ctx, tx, org)
	require.NoError(t, err)
	require.WithinDuration(t, disabled, *access.DisabledAt, 0)
	persisted, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	requireLifecycleStateRoundTrip(t, state, persisted)
	_, err = CheckOrganizationLifecycleWorkTx(ctx, tx, org, state.Generation, "restore")
	require.ErrorIs(t, err, ErrLifecycleTransition)
}
