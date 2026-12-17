package triggers_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/cache"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// Unimplemented client operations panic: suspension must not enumerate or cancel
// global/shared workflows, nor create/resume any customer schedule.
type suspensionTemporalClient struct {
	client.Client
	schedules     *suspensionScheduleClient
	wakes         []string
	liveWakes     map[string]bool
	fail          bool
	beforeCleanup func()
}

func (c *suspensionTemporalClient) ScheduleClient() client.ScheduleClient { return c.schedules }
func (c *suspensionTemporalClient) CancelWorkflow(_ context.Context, workflowID, runID string) error {
	c.beforeCleanup()
	c.wakes = append(c.wakes, workflowID)
	if c.fail {
		return errSuspensionUnavailable
	}
	if c.liveWakes[workflowID] {
		delete(c.liveWakes, workflowID)
		return nil
	}
	return fmt.Errorf("cancel fixture wake: %w", serviceerror.NewNotFound("already completed"))
}

type suspensionScheduleClient struct {
	client.ScheduleClient
	stalledID     string
	stalledIDs    map[string]bool
	deleted       []string
	liveSchedules map[string]bool
	fail          bool
	beforeCleanup func()
}

func (c *suspensionScheduleClient) GetHandle(_ context.Context, id string) client.ScheduleHandle {
	return &suspensionScheduleHandle{owner: c, id: id}
}

type suspensionScheduleHandle struct {
	client.ScheduleHandle
	owner *suspensionScheduleClient
	id    string
}

var errSuspensionUnavailable = errors.New("schedule service unavailable")

func (h *suspensionScheduleHandle) Delete(ctx context.Context) error {
	h.owner.beforeCleanup()
	h.owner.deleted = append(h.owner.deleted, h.id)
	if h.id == h.owner.stalledID || h.owner.stalledIDs[h.id] {
		<-ctx.Done()
		return fmt.Errorf("stalled schedule deletion: %w", ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete schedule: %w", err)
	}
	if h.owner.fail {
		return errSuspensionUnavailable
	}
	if h.owner.liveSchedules[h.id] {
		delete(h.owner.liveSchedules, h.id)
		return nil
	}
	return fmt.Errorf("delete fixture schedule: %w", serviceerror.NewNotFound("already deleted"))
}

func TestSuspendOrganizationScopesCleanupAndRetries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newIdentityFixture(t)
	q := triggerrepo.New(f.db)
	const org = "org-trigger-test"
	const otherOrg = "org-suspension-other"
	_, err := orgrepo.New(f.db).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{ID: otherOrg, Name: "Other organization", Slug: "suspension-other"})
	require.NoError(t, err)
	otherProject, err := projectsrepo.New(f.db).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "Other project", Slug: "suspension-other", OrganizationID: otherOrg})
	require.NoError(t, err)
	create := func(orgID string, projectID uuid.UUID, slug, status string) triggerrepo.TriggerInstance {
		row, err := q.CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{OrganizationID: orgID, ProjectID: projectID, DefinitionSlug: slug, Name: "Suspension fixture", TargetKind: triggers.TargetKindNoop, TargetRef: uuid.NewString(), TargetDisplay: "Fixture", ConfigJson: []byte(`{}`), Status: status})
		require.NoError(t, err)
		return row
	}
	cron := create(org, f.projectID, triggers.DefinitionSlugCron, triggers.StatusActive)
	wake := create(org, f.projectID, triggers.DefinitionSlugWake, triggers.StatusActive)
	webhook := create(org, f.projectID, triggers.DefinitionSlugGithub, triggers.StatusActive)
	paused := create(org, f.projectID, triggers.DefinitionSlugCron, triggers.StatusPaused)
	fired := create(org, f.projectID, triggers.DefinitionSlugWake, triggers.StatusFired)
	deleted := create(org, f.projectID, triggers.DefinitionSlugCron, triggers.StatusActive)
	_, err = q.DeleteTriggerInstance(ctx, triggerrepo.DeleteTriggerInstanceParams{ID: deleted.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	otherCron := create(otherOrg, otherProject.ID, triggers.DefinitionSlugCron, triggers.StatusActive)
	otherWake := create(otherOrg, otherProject.ID, triggers.DefinitionSlugWake, triggers.StatusActive)

	// Disable writers commit suspension before remote cleanup begins.
	require.NoError(t, q.SuspendOrganizationTriggerInstances(ctx, org))
	checkPaused := func() {
		for _, row := range []triggerrepo.TriggerInstance{cron, wake, webhook, paused} {
			got, err := q.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ID: row.ID, ProjectID: f.projectID})
			require.NoError(t, err)
			require.Equal(t, triggers.StatusSuspended, got.Status, "records must be terminal before remote cleanup")
		}
	}
	schedules := &suspensionScheduleClient{fail: true, beforeCleanup: checkPaused}
	temporalClient := &suspensionTemporalClient{schedules: schedules, beforeCleanup: checkPaused}
	baseURL, err := url.Parse("https://example.invalid")
	require.NoError(t, err)
	app := triggers.NewApp(testenv.NewLogger(t), f.db, tenv.NewEnvironment(temporalClient, "test", "test"), identityEnvironmentLoader{}, nil, nil, baseURL, baseURL, nil, nil, cache.NoopCache, testIdentityService)
	require.ErrorIs(t, app.SuspendOrganization(ctx, org), errSuspensionUnavailable)
	expectedSchedules := []string{"v1:trigger-cron-workflow/schedule:" + cron.ID.String(), "v1:trigger-cron-workflow/schedule:" + paused.ID.String(), "v1:trigger-cron-workflow/schedule:" + deleted.ID.String()}
	expectedWakes := []string{triggers.TriggerWakeWorkflowID(wake.ID)}
	preserved, err := q.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ID: fired.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.Equal(t, triggers.StatusFired, preserved.Status)
	require.ElementsMatch(t, expectedSchedules, schedules.deleted)
	require.ElementsMatch(t, expectedWakes, temporalClient.wakes, "a cron failure must not skip wake cancellation")
	schedules.fail = false
	schedules.deleted = nil
	temporalClient.wakes = nil
	require.NoError(t, app.SuspendOrganization(ctx, org))
	require.ElementsMatch(t, expectedSchedules, schedules.deleted)
	require.Empty(t, temporalClient.wakes, "completed wake cleanup must not repeat")
	checkPaused()
	for _, row := range []triggerrepo.TriggerInstance{otherCron, otherWake} {
		got, err := q.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ID: row.ID, ProjectID: row.ProjectID})
		require.NoError(t, err)
		require.Equal(t, row.Status, got.Status)
	}
	// An empty/unknown organization never turns into a global cleanup.
	schedules.deleted = nil
	temporalClient.wakes = nil
	require.NoError(t, app.SuspendOrganization(ctx, "org-does-not-exist"))
	require.ErrorIs(t, app.SuspendOrganization(ctx, " "), triggers.ErrBadRequest)
	require.Empty(t, schedules.deleted)
	require.Empty(t, temporalClient.wakes)
}

func TestSuspendOrganizationWithoutTemporalLeavesRecordsSuspended(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	q := triggerrepo.New(f.db)
	instance, err := q.CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{OrganizationID: "org-trigger-test", ProjectID: f.projectID, DefinitionSlug: triggers.DefinitionSlugCron, Name: "Cron", TargetKind: triggers.TargetKindNoop, TargetRef: "fixture", TargetDisplay: "Fixture", ConfigJson: []byte(`{}`), Status: triggers.StatusActive})
	require.NoError(t, err)
	access, err := adminrepo.New(f.db).SetOrganizationAccess(t.Context(), adminrepo.SetOrganizationAccessParams{ID: "org-trigger-test", Enabled: false, ExpectedDisabledAt: pgtype.Timestamptz{}})
	require.NoError(t, err)
	require.NoError(t, q.SuspendOrganizationTriggerInstances(t.Context(), "org-trigger-test"))
	for range 2 {
		require.ErrorIs(t, f.app.SuspendOrganization(t.Context(), "org-trigger-test"), tenv.ErrNotConfigured)
		got, err := q.GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: instance.ID, ProjectID: f.projectID})
		require.NoError(t, err)
		require.Equal(t, triggers.StatusSuspended, got.Status)
	}
	// Restoring organization access alone must not mutate trigger status.
	_, err = adminrepo.New(f.db).SetOrganizationAccess(t.Context(), adminrepo.SetOrganizationAccessParams{ID: "org-trigger-test", Enabled: true, ExpectedDisabledAt: access.DisabledAt})
	require.NoError(t, err)
	got, err := q.GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: instance.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.Equal(t, triggers.StatusSuspended, got.Status)
}

// Even an ambiguous Temporal cleanup must never be able to target a restored
// trigger: all mutations preserve the old identity's terminal state.
func TestSuspendedTriggerRequiresNewIdentity(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	ctx := t.Context()
	q := triggerrepo.New(f.db)
	params := f.createParams()
	old, err := f.app.Create(ctx, params)
	require.NoError(t, err)
	require.NoError(t, q.SuspendOrganizationTriggerInstances(ctx, params.OrganizationID))
	for _, status := range []string{triggers.StatusActive, triggers.StatusPaused, triggers.StatusCancelled} {
		_, err = f.app.SetStatus(ctx, f.projectID, old.ID, status)
		require.ErrorIs(t, err, triggers.ErrBadRequest)
		require.ErrorContains(t, err, "must be recreated")
		_, err = q.SetTriggerInstanceStatus(ctx, triggerrepo.SetTriggerInstanceStatusParams{ID: old.ID, ProjectID: f.projectID, Status: status})
		require.ErrorIs(t, err, pgx.ErrNoRows)
	}
	_, err = f.app.Update(ctx, triggers.UpdateParams{ID: old.ID, OrganizationID: params.OrganizationID, ProjectID: f.projectID, DefinitionSlug: params.DefinitionSlug, Name: params.Name, EnvironmentID: params.EnvironmentID, TargetKind: params.TargetKind, TargetRef: params.TargetRef, TargetDisplay: params.TargetDisplay, Config: params.Config, Status: triggers.StatusActive})
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.ErrorContains(t, err, "must be recreated")
	_, err = q.UpdateTriggerInstance(ctx, triggerrepo.UpdateTriggerInstanceParams{ID: old.ID, ProjectID: f.projectID, Status: pgtype.Text{String: triggers.StatusActive, Valid: true}})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = q.SetTriggerInstanceStatusByID(ctx, triggerrepo.SetTriggerInstanceStatusByIDParams{ID: old.ID, Status: triggers.StatusActive, ExpectedStatus: triggers.StatusSuspended})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	replacement, err := f.app.Create(ctx, params)
	require.NoError(t, err)
	require.NotEqual(t, old.ID, replacement.ID)
	require.NotEqual(t, triggers.TriggerWakeWorkflowID(old.ID), triggers.TriggerWakeWorkflowID(replacement.ID))
	got, err := q.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ID: old.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.Equal(t, triggers.StatusSuspended, got.Status)
}

func TestSuspendedWakeCannotResetThroughTerminalTransitions(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	ctx := t.Context()
	q := triggerrepo.New(f.db)
	wake, err := q.CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{OrganizationID: "org-trigger-test", ProjectID: f.projectID, DefinitionSlug: triggers.DefinitionSlugWake, Name: "Wake", TargetKind: triggers.TargetKindNoop, TargetRef: "fixture", TargetDisplay: "Fixture", ConfigJson: []byte(`{}`), Status: triggers.StatusActive})
	require.NoError(t, err)
	require.NoError(t, q.SuspendOrganizationTriggerInstances(ctx, wake.OrganizationID))
	cancelled, err := f.app.CancelWakeInstance(ctx, f.projectID, wake.ID)
	require.NoError(t, err)
	require.Equal(t, triggers.StatusSuspended, cancelled.Status)
	require.NoError(t, f.app.MarkInstanceFired(ctx, wake.ID.String()))
	_, err = f.app.SetStatus(ctx, f.projectID, wake.ID, triggers.StatusActive)
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	got, err := q.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ID: wake.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.Equal(t, triggers.StatusSuspended, got.Status)
}

func TestSuspendOrganizationCheckpointsAcrossDeadlineAndRetry(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	ctx := t.Context()
	q := triggerrepo.New(f.db)
	const org = "org-trigger-test"
	create := func() triggerrepo.TriggerInstance {
		row, err := q.CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
			OrganizationID: org, ProjectID: f.projectID, DefinitionSlug: triggers.DefinitionSlugCron,
			Name: "Cleanup progress fixture", TargetKind: triggers.TargetKindNoop,
			TargetRef: uuid.NewString(), TargetDisplay: "Fixture", ConfigJson: []byte(`{}`), Status: triggers.StatusActive,
		})
		require.NoError(t, err)
		return row
	}
	// More than two pages: progress must cross the page boundary even when
	// an early row fails, then survive exhaustion of the delivery deadline.
	for range 205 {
		create()
	}
	require.NoError(t, q.SuspendOrganizationTriggerInstances(ctx, org))
	replacement := create()
	deliveryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	schedules := &suspensionScheduleClient{}
	calls := 0
	schedules.beforeCleanup = func() {
		calls++
		schedules.fail = calls == 1
		if calls == 106 {
			<-deliveryCtx.Done()
		}
	}
	temporalClient := &suspensionTemporalClient{schedules: schedules}
	baseURL, err := url.Parse("https://example.invalid")
	require.NoError(t, err)
	newApp := func() *triggers.App {
		return triggers.NewApp(testenv.NewLogger(t), f.db, tenv.NewEnvironment(temporalClient, "test", "test"), identityEnvironmentLoader{}, nil, nil, baseURL, baseURL, nil, nil, cache.NoopCache, testIdentityService)
	}
	err = newApp().SuspendOrganization(deliveryCtx, org)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorIs(t, err, errSuspensionUnavailable)
	require.Len(t, schedules.deleted, 106)
	firstAttempt := append([]string(nil), schedules.deleted...)
	schedules.deleted = nil
	schedules.beforeCleanup = func() {}
	schedules.fail = false
	// A new app has no in-memory cursor: only database receipts can prevent
	// the 104 completed identities from consuming the next delivery budget.
	require.NoError(t, newApp().SuspendOrganization(ctx, org))
	require.Len(t, schedules.deleted, 101)
	require.Contains(t, schedules.deleted, firstAttempt[0], "failed work must remain pending")
	require.Contains(t, schedules.deleted, firstAttempt[105], "deadline-interrupted work must remain pending")
	for _, completed := range firstAttempt[1:105] {
		require.NotContains(t, schedules.deleted, completed, "successful cleanup must not repeat")
	}
	require.NotContains(t, schedules.deleted, "v1:trigger-cron-workflow/schedule:"+replacement.ID.String())
	got, err := q.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ID: replacement.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.Equal(t, triggers.StatusActive, got.Status)
	require.False(t, got.SuspensionCleanupCompletedAt.Valid)
	schedules.deleted = nil
	require.NoError(t, newApp().SuspendOrganization(ctx, org))
	require.Empty(t, schedules.deleted)
}

func TestSuspendOrganizationBoundsStalledIdentity(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	stalled := f.seedTrigger(t, triggers.DefinitionSlugCron, triggers.StatusSuspended, `{}`)
	healthy := f.seedTrigger(t, triggers.DefinitionSlugCron, triggers.StatusSuspended, `{}`)
	schedules := &suspensionScheduleClient{stalledID: "v1:trigger-cron-workflow/schedule:" + stalled.ID.String(), beforeCleanup: func() {}}
	temporalClient := &suspensionTemporalClient{schedules: schedules}
	baseURL, err := url.Parse("https://example.invalid")
	require.NoError(t, err)
	app := triggers.NewApp(testenv.NewLogger(t), f.db, tenv.NewEnvironment(temporalClient, "test", "test"), identityEnvironmentLoader{}, nil, nil, baseURL, baseURL, nil, nil, cache.NoopCache, testIdentityService)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.ErrorIs(t, app.SuspendOrganization(ctx, "org-trigger-test"), context.DeadlineExceeded)
	require.NoError(t, ctx.Err(), "one stalled identity must not consume the delivery deadline")
	q := triggerrepo.New(f.db)
	got, err := q.GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: healthy.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.True(t, got.SuspensionCleanupCompletedAt.Valid)
	got, err = q.GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: stalled.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.False(t, got.SuspensionCleanupCompletedAt.Valid)
}

func TestSuspendOrganizationPreservesTerminalWakeOutcomes(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	fired := f.seedTrigger(t, triggers.DefinitionSlugWake, "fired", `{}`)
	cancelled := f.seedTrigger(t, triggers.DefinitionSlugWake, "cancelled", `{}`)
	pending := f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusActive, `{}`)
	q := triggerrepo.New(f.db)
	require.NoError(t, q.SuspendOrganizationTriggerInstances(t.Context(), "org-trigger-test"))
	for _, want := range []triggerrepo.TriggerInstance{fired, cancelled} {
		got, err := q.GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: want.ID, ProjectID: f.projectID})
		require.NoError(t, err)
		require.Equal(t, want.Status, got.Status)
	}
	got, err := q.GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: pending.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.Equal(t, triggers.StatusSuspended, got.Status)
}

func TestFailedWakeCancellationRemainsRetryable(t *testing.T) {
	t.Parallel()
	for _, reconcile := range []bool{false, true} {
		t.Run(fmt.Sprintf("reconcile=%t", reconcile), func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			ctx := t.Context()
			wake := f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusActive, `{}`)
			workflowID := triggers.TriggerWakeWorkflowID(wake.ID)
			temporalClient := &suspensionTemporalClient{beforeCleanup: func() {}, liveWakes: map[string]bool{workflowID: true}, fail: true}
			env := tenv.NewEnvironment(temporalClient, "test", "test")
			app := triggers.NewApp(testenv.NewLogger(t), f.db, env, identityEnvironmentLoader{}, nil, nil, nil, nil, nil, nil, cache.NoopCache, testIdentityService)
			_, err := app.CancelWakeInstance(ctx, f.projectID, wake.ID)
			require.ErrorIs(t, err, errSuspensionUnavailable)
			require.Equal(t, triggers.StatusCancelled, f.storedTrigger(t, wake.ID).Status)
			require.True(t, temporalClient.liveWakes[workflowID])
			temporalClient.fail = false
			if reconcile {
				// Retirement preserves terminal status, but cleanup must still find it.
				require.NoError(t, triggerrepo.New(f.db).SuspendOrganizationTriggerInstances(ctx, wake.OrganizationID))
				handler := triggers.NewOrganizationSuspensionHandler(testenv.NewLogger(t), f.db, env)
				_, err = handler.ReconcileSuspensions(ctx, "")
			} else {
				_, err = app.CancelWakeInstance(ctx, f.projectID, wake.ID)
			}
			require.NoError(t, err)
			require.Empty(t, temporalClient.liveWakes)
			require.Equal(t, triggers.StatusCancelled, f.storedTrigger(t, wake.ID).Status)
		})
	}
}

func TestPendingCleanupIncludesCancelledWakesUntilReceipt(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	ctx := t.Context()
	wake := f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusCancelled, `{}`)
	f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusActive, `{}`)
	q := triggerrepo.New(f.db)
	pendingParams := triggerrepo.ListPendingOrganizationTriggerSchedulesParams{OrganizationID: wake.OrganizationID, AfterID: uuid.Nil}
	pending, err := q.ListPendingOrganizationTriggerSchedules(ctx, pendingParams)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, wake.ID, pending[0].ID)
	require.NoError(t, q.CompleteTriggerSuspensionCleanup(ctx, triggerrepo.CompleteTriggerSuspensionCleanupParams{ID: wake.ID, ProjectID: f.projectID, OrganizationID: wake.OrganizationID}))
	pending, err = q.ListPendingOrganizationTriggerSchedules(ctx, pendingParams)
	require.NoError(t, err)
	require.Empty(t, pending)
	all, err := q.ListOrganizationTriggerSchedules(ctx, triggerrepo.ListOrganizationTriggerSchedulesParams{OrganizationID: wake.OrganizationID, AfterID: uuid.Nil})
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, wake.ID, all[0].ID, "periodic verification must retain receipted identities")
}
