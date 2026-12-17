package admin

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usagerepo "github.com/speakeasy-api/gram/server/internal/usage/repo"
	"github.com/stretchr/testify/require"
)

func TestOrganizationLifecycleWorkOSDeletionBlocksRestore(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	const org = "org_lifecycle_workos_deleted_placeholder"
	workosID := "org_workos_lifecycle_placeholder"
	disabled := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	restore, retrieve := disabled.Add(15*24*time.Hour), disabled.Add(30*24*time.Hour)
	seedOrg(t, ctx, db, orgFixture{id: org, name: "WorkOS Lifecycle", slug: "workos-lifecycle", workosID: &workosID, disabledAt: &disabled})
	before := OrganizationLifecycleState{State: "disabled_restorable", Generation: 7, Eligible: true, DisabledAt: &disabled, RestoreUntil: &restore, RetrieveUntil: &retrieve}
	encoded, err := json.Marshal(before)
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
	require.NoError(t, err)
	args := orgrepo.DisableOrganizationByWorkosIDParams{WorkosID: conv.ToPGText(workosID), WorkosLastEventID: conv.ToPGText("event_200")}
	count, err := orgrepo.New(db).DisableOrganizationByWorkosID(ctx, args)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	tx := testenv.BeginTx(t, ctx, db)
	after, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	require.EqualValues(t, 8, after.Generation)
	require.True(t, after.SuspensionCauses["workos_deleted"])
	event, err := audittest.LatestAuditLogByAction(ctx, tx, audit.ActionOrganizationLifecycleChanged)
	require.NoError(t, err)
	var snapshot audit.OrganizationLifecycleSnapshot
	require.NoError(t, json.Unmarshal(event.AfterSnapshot, &snapshot))
	require.True(t, snapshot.SuspensionCauses["workos_deleted"])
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
	count, err = orgrepo.New(tx).DisableOrganizationByWorkosID(ctx, args)
	require.NoError(t, err)
	require.Zero(t, count)
	unchanged, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	require.Equal(t, after, unchanged)
}

func TestOrganizationLifecycleSourceSuspensionCancelsWarningWorkOSDeleted(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleSourceSuspensionCancelsWarning(t, "workos_deleted")
}

func TestOrganizationLifecycleSourceSuspensionCancelsWarningMembershipCap(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleSourceSuspensionCancelsWarning(t, "membership_cap")
}

func testOrganizationLifecycleSourceSuspensionCancelsWarning(t *testing.T, source string) {
	t.Helper()
	ctx, svc, db := newTestAdminService(t)
	org := "org_lifecycle_warning_" + source
	workosID := "workos_" + source
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Source Warning", slug: source, workosID: &workosID})
	cutoff := time.Now().Add(-time.Hour)
	encoded, err := json.Marshal(OrganizationLifecycleState{State: "warning_pending", Generation: 7, Eligible: true, EpisodeID: "warning", PlannedDisableAt: &cutoff})
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
	require.NoError(t, err)
	if source == "workos_deleted" {
		_, err = orgrepo.New(db).DisableOrganizationByWorkosID(ctx, orgrepo.DisableOrganizationByWorkosIDParams{WorkosID: conv.ToPGText(workosID), WorkosLastEventID: conv.ToPGText("event_200")})
	} else {
		_, err = orgrepo.New(db).DisableOrganizationOverUserCap(ctx, orgrepo.DisableOrganizationOverUserCapParams{OrganizationID: org, UserID: pgtype.Text{}, WorkosUserID: conv.ToPGText("user_placeholder"), MaxOrganizations: 0})
	}
	require.NoError(t, err)
	tx := testenv.BeginTx(t, ctx, db)
	after, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	require.Equal(t, "active", after.State)
	require.EqualValues(t, 8, after.Generation)
	require.False(t, after.Eligible)
	require.Equal(t, "warning", after.CancelledEpisodeID)
	require.True(t, after.SuspensionCauses[source])
	require.Nil(t, after.RestoreUntil)
	require.Nil(t, after.RetrieveUntil)
	require.Nil(t, after.PlannedDisableAt)
	for _, action := range []string{"reminder", "disable"} {
		_, err = MutateOrganizationLifecycleTx(ctx, tx, svc.audit, OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: 7, OperationID: action, Action: action, Reason: "inactivity", Actor: urn.NewSystemPrincipal("test"), OutcomeKey: "day89", Outcome: LifecycleOutcomeSucceeded})
		require.ErrorIs(t, err, ErrLifecycleConflict)
	}
	if source == "membership_cap" {
		enabled, err := SetOrganizationAccessTx(ctx, tx, svc.audit, org, true, urn.NewSystemPrincipal("test"), nil)
		require.NoError(t, err)
		require.Nil(t, enabled.DisabledAt)
		cleared, err := GetOrganizationLifecycleTx(ctx, tx, org)
		require.NoError(t, err)
		require.False(t, cleared.SuspensionCauses["membership_cap"])

	}
}

func TestOrganizationLifecycleAccountTypeSourcesInvalidateEligibilityAdmin(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleAccountTypeSourcesInvalidateEligibility(t, "admin")
}

func TestOrganizationLifecycleAccountTypeSourcesInvalidateEligibilityUnconditional(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleAccountTypeSourcesInvalidateEligibility(t, "unconditional")
}

func TestOrganizationLifecycleAccountTypeSourcesInvalidateEligibilityConditional(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleAccountTypeSourcesInvalidateEligibility(t, "conditional")
}

func TestOrganizationLifecycleAccountTypeSourcesInvalidateEligibilityTrial(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleAccountTypeSourcesInvalidateEligibility(t, "trial")
}

func TestOrganizationLifecycleAccountTypeSourcesInvalidateEligibilityBilling(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleAccountTypeSourcesInvalidateEligibility(t, "billing")
}

func testOrganizationLifecycleAccountTypeSourcesInvalidateEligibility(t *testing.T, source string) {
	t.Helper()
	ctx, svc, db := newTestAdminService(t)
	org := "org_lifecycle_tier_" + source
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Tier Lifecycle", slug: source})
	cutoff := time.Now().Add(-time.Hour)
	encoded, err := json.Marshal(OrganizationLifecycleState{State: "warning_pending", Generation: 7, Eligible: true, EpisodeID: "warning", PlannedDisableAt: &cutoff})
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
	require.NoError(t, err)
	target := "enterprise"
	switch source {
	case "admin":
		_, err = svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: org, AccountType: &target})
	case "unconditional":
		err = orgrepo.New(db).SetAccountType(ctx, orgrepo.SetAccountTypeParams{ID: org, GramAccountType: target})
	case "conditional":
		_, err = orgrepo.New(db).SetAccountTypeIfUnchanged(ctx, orgrepo.SetAccountTypeIfUnchangedParams{ID: org, GramAccountType: target, PreviousAccountType: "free"})
	case "trial":
		_, err = trialsrepo.New(db).RestoreOrganizationFromTrial(ctx, trialsrepo.RestoreOrganizationFromTrialParams{OrganizationID: org, AccountType: target})
	case "billing":
		err = usagerepo.New(db).ActivatePaygOrganization(ctx, org)
	}
	require.NoError(t, err)
	tx := testenv.BeginTx(t, ctx, db)
	after, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	require.EqualValues(t, 8, after.Generation)
	require.False(t, after.Eligible)
	require.Equal(t, "active", after.State)
	require.Equal(t, "warning", after.CancelledEpisodeID)
	_, err = MutateOrganizationLifecycleTx(ctx, tx, svc.audit, OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: 7, OperationID: "disable", Action: "disable", Reason: "inactivity", Actor: urn.NewSystemPrincipal("test")})
	require.ErrorIs(t, err, ErrLifecycleConflict)
}

func TestOrganizationLifecycleAccountTypeRacesPurge(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	const org = "org_lifecycle_tier_purge_race"
	disabled := time.Now().Add(-31 * 24 * time.Hour)
	restore, retrieve := disabled.Add(15*24*time.Hour), disabled.Add(30*24*time.Hour)
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Tier Purge Race", slug: "tier-purge-race", disabledAt: &disabled})
	encoded, err := json.Marshal(OrganizationLifecycleState{State: "disabled_retrievable", Generation: 7, Eligible: true, DisabledAt: &disabled, RestoreUntil: &restore, RetrieveUntil: &retrieve})
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
	require.NoError(t, err)
	start := make(chan struct{})
	results := make(chan error, 2)
	var workers sync.WaitGroup
	workers.Go(func() {
		<-start
		results <- orgrepo.New(db).SetAccountType(ctx, orgrepo.SetAccountTypeParams{ID: org, GramAccountType: "enterprise"})
	})
	workers.Go(func() {
		<-start
		tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: racing transaction boundary; all queries use SQLc.
		if err != nil {
			results <- err
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = MutateOrganizationLifecycleTx(ctx, tx, svc.audit, OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: 7, OperationID: "purge", Action: "begin_purge", Reason: "retention_expired", Actor: urn.NewSystemPrincipal("test")})
		if err == nil {
			err = tx.Commit(ctx)
		}
		results <- err
	})
	close(start)
	workers.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
		} else {
			require.ErrorIs(t, err, ErrLifecycleConflict)
		}
	}
	require.Equal(t, 1, succeeded)
}
