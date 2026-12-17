package admin

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
)

// Lifecycle receipts are JSON: compare every persisted field without comparing
// the process-local location metadata inside time.Time.
func requireLifecycleStateRoundTrip(t *testing.T, want, got OrganizationLifecycleState) {
	t.Helper()
	expected, err := json.Marshal(want)
	require.NoError(t, err)
	actual, err := json.Marshal(got)
	require.NoError(t, err)
	require.JSONEq(t, string(expected), string(actual))
}

func TestOrganizationLifecyclePolicy(t *testing.T) {
	t.Parallel()
	organizationLifecyclePolicyDisabledState(t)
}

func TestOrganizationLifecyclePolicyRestoreBeforeDeadline(t *testing.T) {
	t.Parallel()
	testOrganizationLifecyclePolicyDeadline(t, "restore", -time.Nanosecond, true)
}

func TestOrganizationLifecyclePolicyRestoreExactDeadline(t *testing.T) {
	t.Parallel()
	testOrganizationLifecyclePolicyDeadline(t, "restore", 0, false)
}

func TestOrganizationLifecyclePolicyExpireBeforeDeadline(t *testing.T) {
	t.Parallel()
	testOrganizationLifecyclePolicyDeadline(t, "expire_restoration", -time.Nanosecond, false)
}

func TestOrganizationLifecyclePolicyExpireExactDeadline(t *testing.T) {
	t.Parallel()
	testOrganizationLifecyclePolicyDeadline(t, "expire_restoration", 0, true)
}

func TestOrganizationLifecyclePolicyPurgeBeforeDeadline(t *testing.T) {
	t.Parallel()
	testOrganizationLifecyclePolicyDeadline(t, "begin_purge", -time.Nanosecond, false)
}

func TestOrganizationLifecyclePolicyPurgeExactDeadline(t *testing.T) {
	t.Parallel()
	testOrganizationLifecyclePolicyDeadline(t, "begin_purge", 0, true)
}

func testOrganizationLifecyclePolicyDeadline(t *testing.T, action string, offset time.Duration, allowed bool) {
	t.Helper()
	disabled := organizationLifecyclePolicyDisabledState(t)
	if action == "restore" {
		disabled.Steps["revoke_credentials"] = LifecycleOutcomeSucceeded
	}
	at := disabled.RestoreUntil.Add(offset)
	if action == "begin_purge" {
		at = disabled.RetrieveUntil.Add(offset)
	}
	result, err := transitionOrganizationLifecycle(disabled, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: action, ExpectedGeneration: disabled.Generation, FreshAuthority: true}, at)
	if allowed {
		require.NoError(t, err)
		require.Equal(t, disabled.RestoreUntil, result.RestoreUntil)
		require.Equal(t, disabled.RetrieveUntil, result.RetrieveUntil)
	} else {
		require.ErrorIs(t, err, ErrLifecycleTransition)
	}
}

func organizationLifecyclePolicyDisabledState(t *testing.T) OrganizationLifecycleState {
	t.Helper()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	activity := now.Add(-90 * 24 * time.Hour)
	active := OrganizationLifecycleState{State: "active", Eligible: true, LastActivityAt: &activity}
	warn, err := transitionOrganizationLifecycle(active, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "warn", OperationID: "episode"}, now)
	require.NoError(t, err)
	require.Equal(t, now, *warn.PlannedDisableAt)
	disabled, err := transitionOrganizationLifecycle(warn, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "disable", ExpectedGeneration: warn.Generation}, now.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, now.Add(time.Hour+15*24*time.Hour), *disabled.RestoreUntil)
	require.Equal(t, now.Add(time.Hour+30*24*time.Hour), *disabled.RetrieveUntil)
	// A missed warning does not gate disablement; failed revocation moves no clock.
	failed, err := transitionOrganizationLifecycle(disabled, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: disabled.Generation, OutcomeKey: "revoke_credentials", Outcome: LifecycleOutcomeFailed}, now.Add(2*time.Hour))
	require.NoError(t, err)
	require.Equal(t, disabled.RestoreUntil, failed.RestoreUntil)
	require.Equal(t, disabled.RetrieveUntil, failed.RetrieveUntil)
	require.Empty(t, disabled.Steps)
	return disabled
}

func TestOrganizationLifecycleCancellationActivity(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleCancellation(t, "activity")
}

func TestOrganizationLifecycleCancellationEligibility(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleCancellation(t, "eligibility")
}

func testOrganizationLifecycleCancellation(t *testing.T, action string) {
	t.Helper()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cutoff := now.Add(24 * time.Hour)
	warning := OrganizationLifecycleState{State: "warning_pending", Eligible: true, Generation: 8, EpisodeID: "episode", PlannedDisableAt: &cutoff}
	after, err := transitionOrganizationLifecycle(warning, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: action, ExpectedGeneration: 8, LastActivityAt: &now}, now)
	require.NoError(t, err)
	require.Equal(t, "active", after.State)
	require.Equal(t, "episode", after.CancelledEpisodeID)
	require.Nil(t, after.PlannedDisableAt)
	_, err = transitionOrganizationLifecycle(after, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "disable", ExpectedGeneration: 8}, cutoff)
	require.ErrorIs(t, err, ErrLifecycleConflict)
}

func TestOrganizationLifecycleCancellationAndOutcomes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cutoff := now.Add(24 * time.Hour)
	warning := OrganizationLifecycleState{State: "warning_pending", Eligible: true, Generation: 8, EpisodeID: "episode", PlannedDisableAt: &cutoff}
	current := warning
	for _, key := range []string{"day76", "day83", "day89"} {
		var err error
		current, err = transitionOrganizationLifecycle(current, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "reminder", ExpectedGeneration: 8, OutcomeKey: key, Outcome: LifecycleOutcomeSucceeded}, now)
		require.NoError(t, err)
	}
	require.Len(t, current.Reminders, 3)
	duplicate, err := transitionOrganizationLifecycle(current, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "reminder", ExpectedGeneration: 8, OutcomeKey: "day76", Outcome: LifecycleOutcomeSucceeded}, now)
	require.NoError(t, err)
	require.Equal(t, current, duplicate)
	_, err = transitionOrganizationLifecycle(current, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "reminder", ExpectedGeneration: 8, OutcomeKey: "day76", Outcome: LifecycleOutcomeFailed}, now)
	require.ErrorIs(t, err, ErrLifecycleConflict)
	_, err = transitionOrganizationLifecycle(warning, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: 8, OutcomeKey: "purge_database", Outcome: LifecycleOutcomeSucceeded}, now)
	require.ErrorIs(t, err, ErrLifecycleTransition)
}

func TestOrganizationLifecycleHistoricalAndIdempotent(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const org = "org_lifecycle_history_placeholder"
	historical := time.Now().Add(-400 * 24 * time.Hour).UTC().Truncate(time.Microsecond)
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Lifecycle Test", slug: "lifecycle-test", disabledAt: &historical})
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-placeholder")
	tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: caller-owned transaction boundary; all queries use SQLc.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	access, err := SetOrganizationAccessTx(ctx, tx, service.audit, org, false, actor, nil)
	require.NoError(t, err)
	require.NotNil(t, access.DisabledAt)
	require.Equal(t, historical, access.DisabledAt.UTC())
	_, err = repo.New(tx).GetOrganizationLifecycle(ctx, org)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	state, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	require.Nil(t, state.RestoreUntil)
	require.Nil(t, state.RetrieveUntil)
	_, err = SetOrganizationAccessTx(ctx, tx, service.audit, org, true, actor, nil)
	require.NoError(t, err)
	req := OrganizationLifecycleRequest{OrganizationID: org, OperationID: "eligible", Action: "eligibility", Eligible: true, Reason: "policy_eligible", Actor: actor}
	first, err := MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
	require.NoError(t, err)
	again, err := MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
	require.NoError(t, err)
	require.Equal(t, first, again)
	req.Eligible = false
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
	require.ErrorIs(t, err, ErrLifecycleConflict)
	require.NoError(t, tx.Commit(ctx))
}

func TestOrganizationLifecycleConcurrentTransitions(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const org = "org_lifecycle_concurrency_placeholder"
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Lifecycle Race", slug: "lifecycle-race"})
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-placeholder")
	cutoff := time.Now().Add(-time.Hour)
	state := OrganizationLifecycleState{State: "warning_pending", Generation: 3, Eligible: true, EpisodeID: "episode", PlannedDisableAt: &cutoff}
	encoded, err := json.Marshal(state)
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 3, State: encoded})
	require.NoError(t, err)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, action := range []string{"disable", "eligibility"} {
		wg.Go(func() {
			<-start
			tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: caller-owned transaction boundary; all queries use SQLc.
			if err != nil {
				results <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: 3, OperationID: action, Action: action, Reason: "policy_change", Actor: actor})
			if err == nil {
				err = tx.Commit(ctx)
			}
			results <- err
		})
	}
	close(start)
	wg.Wait()
	close(results)
	succeeded, conflicted := 0, 0
	for err := range results {
		if err == nil {
			succeeded++
		} else {
			require.ErrorIs(t, err, ErrLifecycleConflict)
			conflicted++
		}
	}
	require.Equal(t, 1, succeeded)
	require.Equal(t, 1, conflicted)
}

func TestOrganizationLifecycleManualBypassAndAutomation(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const org = "org_lifecycle_guard_placeholder"
	disabledAt := time.Now().UTC()
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Lifecycle Guard", slug: "lifecycle-guard", disabledAt: &disabledAt})
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-placeholder")
	tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: caller-owned transaction boundary; all queries use SQLc.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, OrganizationLifecycleRequest{Automated: true})
	require.ErrorIs(t, err, ErrLifecycleAutomationDisabled)
	for _, phase := range []string{"warning_pending", "disabled_restorable", "disabled_retrievable", "purge_in_progress", "purged"} {
		encoded, err := json.Marshal(OrganizationLifecycleState{State: phase})
		require.NoError(t, err)
		_, err = repo.New(tx).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, State: encoded})
		require.NoError(t, err)
		_, err = SetOrganizationAccessTx(ctx, tx, service.audit, org, true, actor, nil)
		require.ErrorIs(t, err, ErrLifecycleTransition)
	}
}

func TestOrganizationLifecycleDisableAndRestoreRoundTrip(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const org = "org_lifecycle_roundtrip_placeholder"
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Lifecycle Round Trip", slug: "lifecycle-round-trip"})
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-placeholder")
	tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: caller-owned transaction boundary; all queries use SQLc.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	mutate := func(req OrganizationLifecycleRequest) OrganizationLifecycleState {
		t.Helper()
		req.OrganizationID = org
		req.Actor = actor
		req.Reason = "inactivity"
		state, err := MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
		require.NoError(t, err)
		return state
	}
	eligible := mutate(OrganizationLifecycleRequest{OperationID: "eligible", Action: "eligibility", Eligible: true})
	activity := time.Now().Add(-91 * 24 * time.Hour)
	observed := mutate(OrganizationLifecycleRequest{OperationID: "activity", Action: "activity", ExpectedGeneration: eligible.Generation, LastActivityAt: &activity})
	activityAudit, err := audittest.LatestAuditLogByAction(ctx, tx, audit.ActionOrganizationLifecycleChanged)
	require.NoError(t, err)
	var activitySnapshot audit.OrganizationLifecycleSnapshot
	require.NoError(t, json.Unmarshal(activityAudit.AfterSnapshot, &activitySnapshot))
	require.Equal(t, activity.UTC(), activitySnapshot.LastActivityAt.UTC())
	warned := mutate(OrganizationLifecycleRequest{OperationID: "warn", Action: "warn", ExpectedGeneration: observed.Generation})
	req := OrganizationLifecycleRequest{OperationID: "disable", Action: "disable", ExpectedGeneration: warned.Generation}
	disabled := mutate(req)
	requireLifecycleStateRoundTrip(t, disabled, mutate(req))
	access, err := LockOrganizationAccessTx(ctx, tx, org)
	require.NoError(t, err)
	require.Equal(t, access.DisabledAt, disabled.DisabledAt)
	require.Equal(t, access.DisabledAt.Add(15*24*time.Hour), *disabled.RestoreUntil)
	require.Equal(t, access.DisabledAt.Add(30*24*time.Hour), *disabled.RetrieveUntil)
	_, err = SetOrganizationAccessTx(ctx, tx, service.audit, org, true, actor, nil)
	require.ErrorIs(t, err, ErrLifecycleTransition)
	_, err = CheckOrganizationLifecycleWorkTx(ctx, tx, org, disabled.Generation, "retrieve")
	require.NoError(t, err)
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, OrganizationLifecycleRequest{OrganizationID: org, Actor: actor, Reason: "support_recovery", OperationID: "restore-without-fresh-authority", Action: "restore", ExpectedGeneration: disabled.Generation})
	require.ErrorIs(t, err, ErrLifecycleTransition)
	unchanged, err := LockOrganizationAccessTx(ctx, tx, org)
	require.NoError(t, err)
	require.Equal(t, access.DisabledAt, unchanged.DisabledAt)
	mutate(OrganizationLifecycleRequest{OperationID: "revoke-failed", Action: "step", ExpectedGeneration: disabled.Generation, OutcomeKey: "revoke_credentials", Outcome: LifecycleOutcomeFailed})
	mutate(OrganizationLifecycleRequest{OperationID: "revoke-succeeded", Action: "step", ExpectedGeneration: disabled.Generation, OutcomeKey: "revoke_credentials", Outcome: LifecycleOutcomeSucceeded})
	outcomeAudit, err := audittest.LatestAuditLogByAction(ctx, tx, audit.ActionOrganizationLifecycleChanged)
	require.NoError(t, err)
	var beforeOutcome, afterOutcome audit.OrganizationLifecycleSnapshot
	require.NoError(t, json.Unmarshal(outcomeAudit.BeforeSnapshot, &beforeOutcome))
	require.NoError(t, json.Unmarshal(outcomeAudit.AfterSnapshot, &afterOutcome))
	require.Equal(t, "failed", beforeOutcome.Steps["revoke_credentials"])
	require.Equal(t, "succeeded", afterOutcome.Steps["revoke_credentials"])
	restored := mutate(OrganizationLifecycleRequest{OperationID: "restore", Action: "restore", ExpectedGeneration: disabled.Generation, FreshAuthority: true})
	require.Equal(t, "active", restored.State)
	replay := req
	replay.OrganizationID, replay.Actor, replay.Reason = org, actor, "inactivity"
	_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, replay)
	require.ErrorIs(t, err, ErrLifecycleConflict)
	access, err = LockOrganizationAccessTx(ctx, tx, org)
	require.NoError(t, err)
	require.Nil(t, access.DisabledAt)
	_, err = CheckOrganizationLifecycleWorkTx(ctx, tx, org, disabled.Generation, "revoke")
	require.ErrorIs(t, err, ErrLifecycleConflict)
	require.NoError(t, tx.Commit(ctx))
}

func TestOrganizationLifecycleRetrievalAndPurgeFence(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	restore, retrieve := now.Add(15*24*time.Hour), now.Add(30*24*time.Hour)
	s := OrganizationLifecycleState{State: "disabled_retrievable", DisabledAt: &now, RestoreUntil: &restore, RetrieveUntil: &retrieve, Eligible: true}
	require.True(t, lifecycleWorkAllowed(s, "retrieve", restore))
	require.True(t, lifecycleWorkAllowed(s, "retrieve", retrieve.Add(-time.Nanosecond)))
	require.False(t, lifecycleWorkAllowed(s, "retrieve", retrieve))
	require.False(t, lifecycleWorkAllowed(s, "restore", restore))
	purging, err := transitionOrganizationLifecycle(s, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "begin_purge"}, retrieve)
	require.NoError(t, err)
	require.True(t, lifecycleWorkAllowed(purging, "purge", retrieve))
	for _, action := range []string{"eligibility", "restore", "activity", "finish_purge"} {
		_, err = transitionOrganizationLifecycle(purging, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: action, ExpectedGeneration: purging.Generation, LastActivityAt: &retrieve}, retrieve)
		require.ErrorIs(t, err, ErrLifecycleTransition)
	}
	for _, key := range []string{"purge_database", "purge_objects", "purge_analytics", "purge_cache", "purge_external", "anonymize_history"} {
		purging, err = transitionOrganizationLifecycle(purging, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: purging.Generation, OutcomeKey: key, Outcome: LifecycleOutcomeSucceeded}, retrieve)
		require.NoError(t, err)
	}
	verified, err := transitionOrganizationLifecycle(purging, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "step", ExpectedGeneration: purging.Generation, OutcomeKey: "verify_purge", Outcome: LifecycleOutcomeSucceeded}, retrieve)
	require.NoError(t, err)
	purged, err := transitionOrganizationLifecycle(verified, OrganizationAccessState{}, OrganizationLifecycleRequest{Action: "finish_purge", ExpectedGeneration: verified.Generation}, retrieve)
	require.NoError(t, err)
	require.Equal(t, "purged", purged.State)
	require.False(t, lifecycleWorkAllowed(purged, "purge", retrieve))
}

func TestOrganizationLifecycleManualSuspensionCancelsWarning(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const org = "org_lifecycle_manual_warning_placeholder"
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Manual Warning", slug: "manual-warning"})
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-placeholder")
	cutoff := time.Now().Add(-time.Hour)
	encoded, err := json.Marshal(OrganizationLifecycleState{State: "warning_pending", Generation: 4, Eligible: true, EpisodeID: "warning", PlannedDisableAt: &cutoff})
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 4, State: encoded})
	require.NoError(t, err)
	tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: transaction boundary only; all queries use SQLc.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	access, err := SetOrganizationAccessTx(ctx, tx, service.audit, org, false, actor, nil)
	require.NoError(t, err)
	require.NotNil(t, access.DisabledAt)
	state, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	require.Equal(t, "active", state.State)
	require.EqualValues(t, 5, state.Generation)
	require.Equal(t, "warning", state.CancelledEpisodeID)
	require.Nil(t, state.PlannedDisableAt)
	require.Nil(t, state.RestoreUntil)
	require.Nil(t, state.RetrieveUntil)
	for _, action := range []string{"reminder", "disable"} {
		_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: 4, OperationID: action, Action: action, Reason: "inactivity", Actor: actor, OutcomeKey: "day89", Outcome: LifecycleOutcomeSucceeded})
		require.ErrorIs(t, err, ErrLifecycleConflict)
	}
	repeated, err := SetOrganizationAccessTx(ctx, tx, service.audit, org, false, actor, nil)
	require.NoError(t, err)
	require.Equal(t, access.DisabledAt, repeated.DisabledAt)
	enabled, err := SetOrganizationAccessTx(ctx, tx, service.audit, org, true, actor, nil)
	require.NoError(t, err)
	require.Nil(t, enabled.DisabledAt)
	require.NoError(t, tx.Commit(ctx))
}

func TestOrganizationLifecycleDashboardConflict(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const org = "org_lifecycle_dashboard_conflict_placeholder"
	disabled := time.Now().Add(-time.Hour)
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Dashboard Conflict", slug: "dashboard-conflict", disabledAt: &disabled})
	encoded, err := json.Marshal(OrganizationLifecycleState{State: "disabled_restorable"})
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, State: encoded})
	require.NoError(t, err)
	_, err = service.setOrganizationAccess(ctx, org, true, "enable")
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestOrganizationLifecycleCompetingTransitionsDisableActivity(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleCompetingTransitions(t, "disable_activity")
}

func TestOrganizationLifecycleCompetingTransitionsRestoreEligibility(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleCompetingTransitions(t, "restore_eligibility")
}

func TestOrganizationLifecycleCompetingTransitionsPurgeRestore(t *testing.T) {
	t.Parallel()
	testOrganizationLifecycleCompetingTransitions(t, "purge_restore")
}

func testOrganizationLifecycleCompetingTransitions(t *testing.T, scenario string) {
	t.Helper()
	ctx, service, db := newTestAdminService(t)
	org := "org_lifecycle_race_" + scenario
	now := time.Now()
	disabled := now.Add(-time.Hour)
	restore, retrieve := disabled.Add(15*24*time.Hour), disabled.Add(30*24*time.Hour)
	cutoff := now.Add(-time.Hour)
	state := OrganizationLifecycleState{State: "disabled_restorable", Generation: 3, Eligible: true, DisabledAt: &disabled, RestoreUntil: &restore, RetrieveUntil: &retrieve, Steps: map[string]LifecycleOutcome{"revoke_credentials": LifecycleOutcomeSucceeded}}
	actions := []string{"restore", "eligibility"}
	fixture := orgFixture{id: org, name: "Lifecycle Race", slug: scenario, disabledAt: &disabled}
	switch scenario {
	case "disable_activity":
		state = OrganizationLifecycleState{State: "warning_pending", Generation: 3, Eligible: true, EpisodeID: "warning", PlannedDisableAt: &cutoff}
		fixture.disabledAt = nil
		actions = []string{"disable", "activity"}
	case "purge_restore":
		disabled = now.Add(-31 * 24 * time.Hour)
		restore, retrieve = disabled.Add(15*24*time.Hour), disabled.Add(30*24*time.Hour)
		actions = []string{"begin_purge", "restore"}
	}
	seedOrg(t, ctx, db, fixture)
	encoded, err := json.Marshal(state)
	require.NoError(t, err)
	_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 3, State: encoded})
	require.NoError(t, err)
	type outcome struct {
		action string
		err    error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, action := range actions {
		workers.Go(func() {
			<-start
			tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: racing transaction boundary; all queries use SQLc.
			if err != nil {
				results <- outcome{action, err}
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, OrganizationLifecycleRequest{OrganizationID: org, ExpectedGeneration: 3, OperationID: action, Action: action, Reason: "policy_transition", Actor: urn.NewPrincipal(urn.PrincipalTypeUser, "staff-placeholder"), FreshAuthority: true, LastActivityAt: &now})
			if err == nil {
				err = tx.Commit(ctx)
			}
			results <- outcome{action, err}
		})
	}
	close(start)
	workers.Wait()
	close(results)
	succeeded := 0
	for result := range results {
		if result.err == nil {
			succeeded++
			if scenario == "purge_restore" {
				require.Equal(t, "begin_purge", result.action)
			}
			continue
		}
		if scenario == "purge_restore" && result.action == "restore" {
			require.True(t, errors.Is(result.err, ErrLifecycleConflict) || errors.Is(result.err, ErrLifecycleTransition))
		} else {
			require.ErrorIs(t, result.err, ErrLifecycleConflict)
		}
	}
	require.Equal(t, 1, succeeded)
}
