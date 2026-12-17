package triggers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/client"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/cache"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

//nolint:wrapcheck // Preserve the App error for admission assertions in these fixtures.
func createAdmissionFixture(ctx context.Context, f identityFixture, wake bool, organizationID string, hooks ...triggers.InstanceDBHook) error {
	if wake {
		_, err := f.app.CreateWakeInstance(ctx, triggers.CreateWakeInstanceParams{OrganizationID: organizationID, ProjectID: f.projectID, AssistantID: f.assistantID, Name: "Wake", TargetDisplay: "Fixture", CorrelationID: "fixture", FireAt: time.Now().Add(time.Hour)}, hooks...)
		return err
	}
	params := f.createParams()
	params.OrganizationID = organizationID
	_, err := f.app.Create(ctx, params, hooks...)
	return err
}

// admissionWorkerCleanup releases blocked workers before the fixture closes its
// database. Its independent deadline still permits joining after ctx expires.
func admissionWorkerCleanup(t *testing.T, cancel context.CancelFunc, release func(), exited <-chan struct{}) {
	t.Helper()
	t.Cleanup(func() {
		cancel()
		release()
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case <-exited:
		case <-timer.C:
			t.Error("admission worker did not exit after cancellation and release")
		}
	})
}

func awaitAdmissionResult(t *testing.T, ctx context.Context, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		t.Fatalf("waiting for admission result: %v", ctx.Err())
		return fmt.Errorf("waiting for admission result: %w", ctx.Err())
	}
}

func TestTriggerCreateAdmissionDisableWins(t *testing.T) {
	t.Parallel()
	for _, wake := range []bool{false, true} {
		t.Run(map[bool]string{false: "trigger", true: "wake"}[wake], func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			tx, err := f.db.Begin(ctx) //nolint:glint // notestingrawsql: transaction boundary only; all statements use generated queries.
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = adminrepo.New(tx).LockOrganizationAccess(ctx, "org-trigger-test")
			require.NoError(t, err)
			done := make(chan error, 1)
			exited := make(chan struct{})
			admissionWorkerCleanup(t, cancel, func() {}, exited)
			go func() {
				defer close(exited)
				done <- createAdmissionFixture(ctx, f, wake, "org-trigger-test")
			}()
			testenv.WaitForQueryBlockedBy(t, ctx, f.db, testenv.BackendPID(tx), "%LockOrganizationExecutionAdmission%")
			_, err = adminrepo.New(tx).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: "org-trigger-test", Enabled: false, ExpectedDisabledAt: pgtype.Timestamptz{}})
			require.NoError(t, err)
			require.NoError(t, triggerrepo.New(tx).SuspendOrganizationTriggerInstances(ctx, "org-trigger-test"))
			require.NoError(t, tx.Commit(ctx))
			require.ErrorIs(t, awaitAdmissionResult(t, ctx, done), triggers.ErrBadRequest)
			rows, err := triggerrepo.New(f.db).ListTriggerInstances(ctx, f.projectID)
			require.NoError(t, err)
			require.Empty(t, rows, "a pre-disable request cannot insert after suspension")
		})
	}
}

func TestTriggerCreateAdmissionChecksProjectOrganization(t *testing.T) {
	t.Parallel()
	for _, wake := range []bool{false, true} {
		f := newIdentityFixture(t)
		require.ErrorIs(t, createAdmissionFixture(t.Context(), f, wake, "another-organization"), triggers.ErrBadRequest)
	}
}

func TestTriggerCreateAdmissionCommitsBeforeDisable(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	created := make(chan pgx.Tx, 1)
	release := make(chan struct{})
	releaseCreate := sync.OnceFunc(func() { close(release) })
	done := make(chan error, 1)
	createExited := make(chan struct{})
	admissionWorkerCleanup(t, cancel, releaseCreate, createExited)
	go func() {
		defer close(createExited)
		done <- createAdmissionFixture(ctx, f, false, "org-trigger-test", func(ctx context.Context, tx pgx.Tx, _ triggerrepo.TriggerInstance) error {
			created <- tx
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return fmt.Errorf("waiting for admission result: %w", ctx.Err())
			}
		})
	}()
	var createTx pgx.Tx
	select {
	case createTx = <-created:
	case err := <-done:
		t.Fatalf("trigger creation exited before reaching its hook: %v", err)
	case <-ctx.Done():
		t.Fatalf("waiting for trigger creation hook: %v", ctx.Err())
	}
	disabled := make(chan error, 1)
	disableExited := make(chan struct{})
	admissionWorkerCleanup(t, cancel, releaseCreate, disableExited)
	go func() {
		defer close(disableExited)
		tx, err := f.db.Begin(ctx) //nolint:glint // notestingrawsql: transaction boundary only; all statements use generated queries.
		if err != nil {
			disabled <- err
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = adminrepo.New(tx).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: "org-trigger-test", Enabled: false, ExpectedDisabledAt: pgtype.Timestamptz{}})
		if err == nil {
			err = triggerrepo.New(tx).SuspendOrganizationTriggerInstances(ctx, "org-trigger-test")
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		disabled <- err
	}()
	testenv.WaitForBackendsBlockedBy(t, ctx, f.db, testenv.BackendPID(createTx), 1)
	releaseCreate()
	require.NoError(t, awaitAdmissionResult(t, ctx, done))
	require.NoError(t, awaitAdmissionResult(t, ctx, disabled))
	rows, err := triggerrepo.New(f.db).ListTriggerInstances(ctx, f.projectID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, triggers.StatusSuspended, rows[0].Status)
}

type admissionTemporalClient struct {
	client.Client
	schedules *admissionScheduleClient
	submit    func(context.Context)
}

func (c *admissionTemporalClient) ScheduleClient() client.ScheduleClient { return c.schedules }
func (c *admissionTemporalClient) ExecuteWorkflow(ctx context.Context, _ client.StartWorkflowOptions, _ any, _ ...any) (client.WorkflowRun, error) {
	c.submit(ctx)
	return nil, nil
}

type admissionScheduleClient struct {
	client.ScheduleClient
	submit func(context.Context)
}

func (c *admissionScheduleClient) GetHandle(context.Context, string) client.ScheduleHandle {
	return &admissionScheduleHandle{}
}

type admissionScheduleHandle struct{ client.ScheduleHandle }

func (*admissionScheduleHandle) Delete(context.Context) error { return nil }

func (c *admissionScheduleClient) Create(ctx context.Context, _ client.ScheduleOptions) (client.ScheduleHandle, error) {
	c.submit(ctx)
	return nil, nil
}

func admissionScheduleFixture(t *testing.T, f identityFixture, slug string, submit func(context.Context)) (triggerrepo.TriggerInstance, *triggers.App) {
	t.Helper()
	config := map[string]any{"schedule": "0 * * * *"}
	if slug == triggers.DefinitionSlugWake {
		config = map[string]any{"fire_at": time.Now().Add(time.Hour).Format(time.RFC3339Nano), "correlation_id": "fixture"}
	}
	raw, err := json.Marshal(config)
	require.NoError(t, err)
	row, err := triggerrepo.New(f.db).CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{OrganizationID: "org-trigger-test", ProjectID: f.projectID, DefinitionSlug: slug, Name: "Admission fixture", TargetKind: triggers.TargetKindNoop, TargetRef: uuid.NewString(), TargetDisplay: "Fixture", ConfigJson: raw, Status: triggers.StatusActive})
	require.NoError(t, err)
	remote := &admissionTemporalClient{schedules: &admissionScheduleClient{submit: submit}, submit: submit}
	baseURL, err := url.Parse("https://example.invalid")
	require.NoError(t, err)
	app := triggers.NewApp(testenv.NewLogger(t), f.db, tenv.NewEnvironment(remote, "test", "test"), identityEnvironmentLoader{}, nil, nil, baseURL, baseURL, nil, nil, cache.NoopCache, testIdentityService)
	return row, app
}

func TestTriggerDelayedPostcommitScheduleCannotRecreateAfterRestore(t *testing.T) {
	t.Parallel()
	for _, slug := range []string{triggers.DefinitionSlugCron, triggers.DefinitionSlugWake} {
		t.Run(slug, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			ctx := t.Context()
			stale, app := admissionScheduleFixture(t, f, slug, func(context.Context) { t.Error("stale postcommit submission reached Temporal") })
			tx, err := f.db.Begin(ctx) //nolint:glint // notestingrawsql: transaction boundary only; all statements use generated queries.
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			access, err := adminrepo.New(tx).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: stale.OrganizationID, Enabled: false, ExpectedDisabledAt: pgtype.Timestamptz{}})
			require.NoError(t, err)
			require.NoError(t, triggerrepo.New(tx).SuspendOrganizationTriggerInstances(ctx, stale.OrganizationID))
			require.NoError(t, tx.Commit(ctx))
			require.ErrorIs(t, app.ReconcileScheduleForTest(ctx, stale), triggers.ErrBadRequest)
			// Cleanup may have completed while this old postcommit call was delayed.
			_, err = adminrepo.New(f.db).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: stale.OrganizationID, Enabled: true, ExpectedDisabledAt: access.DisabledAt})
			require.NoError(t, err)
			require.ErrorIs(t, app.ReconcileScheduleForTest(ctx, stale), triggers.ErrBadRequest)
		})
	}
}

func TestTriggerScheduleSubmissionHoldsDisableFence(t *testing.T) {
	t.Parallel()
	for _, slug := range []string{triggers.DefinitionSlugCron, triggers.DefinitionSlugWake} {
		t.Run(slug, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			ctx := t.Context()
			submitted := false
			row, app := admissionScheduleFixture(t, f, slug, func(submitCtx context.Context) {
				submitted = true
				deadline, ok := submitCtx.Deadline()
				require.True(t, ok)
				require.LessOrEqual(t, time.Until(deadline), 30*time.Second)
				tx, err := f.db.Begin(ctx) //nolint:glint // notestingrawsql: transaction boundary only; all statements use generated queries.
				require.NoError(t, err)
				defer func() { _ = tx.Rollback(ctx) }()
				testenv.SetLockTimeout(t, ctx, tx, 50*time.Millisecond)
				_, err = adminrepo.New(tx).LockOrganizationAccess(ctx, "org-trigger-test")
				testenv.RequireLockNotAvailable(t, err)
			})
			require.NoError(t, app.ReconcileScheduleForTest(ctx, row))
			require.True(t, submitted)
			// Once submission returns, disablement can acquire the metadata lock.
			lockCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			_, err := adminrepo.New(f.db).LockOrganizationAccess(lockCtx, row.OrganizationID)
			require.NoError(t, err)
		})
	}
}

func TestTriggerScheduleAdmissionReleasesLockAfterCancellation(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	row, app := admissionScheduleFixture(t, f, triggers.DefinitionSlugWake, func(context.Context) { cancel() })
	require.NoError(t, app.ReconcileScheduleForTest(ctx, row))
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	lockCtx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	_, err := adminrepo.New(f.db).LockOrganizationAccess(lockCtx, row.OrganizationID)
	require.NoError(t, err, "cancelled caller must not strand the metadata lock")
}
