package admin

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
)

func TestOrganizationLifecycleCapPreservesInactivityDisable(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	const org = "org_lifecycle_cap_disabled_placeholder"
	workosID := "org_workos_lifecycle_placeholder"
	disabled := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	restore, retrieve := disabled.Add(15*24*time.Hour), disabled.Add(30*24*time.Hour)
	seedOrg(t, ctx, db, orgFixture{id: org, name: "WorkOS Lifecycle", slug: "workos-lifecycle", workosID: &workosID, disabledAt: &disabled})
	before := OrganizationLifecycleState{State: "disabled_restorable", Generation: 7, Eligible: true, DisabledAt: &disabled, RestoreUntil: &restore, RetrieveUntil: &retrieve, Steps: map[string]LifecycleOutcome{"revoke_credentials": LifecycleOutcomeSucceeded}}
	encoded, err := json.Marshal(before)
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
	require.NoError(t, err)
	_, err = orgrepo.New(db).DisableOrganizationOverUserCap(ctx, orgrepo.DisableOrganizationOverUserCapParams{OrganizationID: org, WorkosUserID: conv.ToPGText("user_placeholder"), MaxOrganizations: 0})
	require.NoError(t, err)
	tx := testenv.BeginTx(t, ctx, db)
	after, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	require.EqualValues(t, 8, after.Generation)
	require.True(t, after.SuspensionCauses["membership_cap"])
	event, err := audittest.LatestAuditLogByAction(ctx, tx, audit.ActionOrganizationLifecycleChanged)
	require.NoError(t, err)
	var snapshot audit.OrganizationLifecycleSnapshot
	require.NoError(t, json.Unmarshal(event.AfterSnapshot, &snapshot))
	require.True(t, snapshot.SuspensionCauses["membership_cap"])
	_, err = CheckOrganizationLifecycleWorkTx(ctx, tx, org, after.Generation, "restore")
	require.ErrorIs(t, err, ErrLifecycleTransition)
	require.False(t, after.Eligible)
	require.Equal(t, before.DisabledAt, after.DisabledAt)
	require.Equal(t, before.RestoreUntil, after.RestoreUntil)
	require.Equal(t, before.RetrieveUntil, after.RetrieveUntil)
	access, err := LockOrganizationAccessTx(ctx, tx, org)
	require.NoError(t, err)
	require.Equal(t, disabled, access.DisabledAt.UTC())
	req := OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: 7, OperationID: "restore-stale", Action: "restore", Reason: "support_recovery", Actor: urn.NewSystemPrincipal("test"), FreshAuthority: true}
	_, err = MutateOrganizationLifecycleTx(ctx, tx, svc.audit, req)
	require.ErrorIs(t, err, ErrLifecycleConflict)
	req.ExpectedGeneration = after.Generation
	req.OperationID = "restore-current"
	_, err = MutateOrganizationLifecycleTx(ctx, tx, svc.audit, req)
	require.ErrorIs(t, err, ErrLifecycleTransition)
	access, err = LockOrganizationAccessTx(ctx, tx, org)
	require.NoError(t, err)
	require.Equal(t, disabled, access.DisabledAt.UTC())
	persisted, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	requireLifecycleStateRoundTrip(t, after, persisted)
}

func TestOrganizationLifecycleRestoreRequiresResolvedMembershipCap(t *testing.T) {
	t.Parallel()
	before := organizationLifecyclePolicyDisabledState(t)
	before.Steps["revoke_credentials"] = LifecycleOutcomeSucceeded
	before.SuspensionCauses = map[string]bool{"membership_cap": true}
	now := before.RestoreUntil.Add(-time.Hour)
	req := OrganizationLifecycleRequest{Action: "restore", ExpectedGeneration: before.Generation, FreshAuthority: true}
	_, err := transitionOrganizationLifecycle(before, OrganizationAccessState{DisabledAt: before.DisabledAt}, req, now)
	require.ErrorIs(t, err, ErrLifecycleTransition)
	// Resolving the independent cap cause makes the same recovery eligible.
	delete(before.SuspensionCauses, "membership_cap")
	after, err := transitionOrganizationLifecycle(before, OrganizationAccessState{DisabledAt: before.DisabledAt}, req, now)
	require.NoError(t, err)
	require.Equal(t, "active", after.State)
}
