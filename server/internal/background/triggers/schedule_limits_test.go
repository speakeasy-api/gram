package triggers_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/cache"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// seedTrigger inserts a trigger row directly, bypassing the create-time limits,
// to stand for a trigger saved under any schedule or count.
func (f identityFixture) seedTrigger(t *testing.T, slug string, status string, config string) triggerrepo.TriggerInstance {
	t.Helper()
	item, err := triggerrepo.New(f.db).CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: "org-trigger-test",
		ProjectID:      f.projectID,
		DefinitionSlug: slug,
		Name:           "Seeded " + slug,
		EnvironmentID:  uuid.NullUUID{UUID: f.environmentID, Valid: true},
		AuthClientID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TargetKind:     triggers.TargetKindAssistant,
		TargetRef:      f.assistantID.String(),
		TargetDisplay:  "Identity assistant",
		ConfigJson:     []byte(config),
		Status:         status,
	})
	require.NoError(t, err)
	return item
}

func (f identityFixture) seedTriggers(t *testing.T, n int) {
	t.Helper()
	for range n {
		f.seedTrigger(t, triggers.DefinitionSlugGithub, triggers.StatusActive, `{}`)
	}
}

func (f identityFixture) triggerCount(t *testing.T) int {
	t.Helper()
	items, err := f.app.ListInstances(t.Context(), f.projectID)
	require.NoError(t, err)
	return len(items)
}

func TestCreateRefusesTriggerPastProjectLimit(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	f.seedTriggers(t, triggers.MaxTriggersPerProject)

	_, err := f.app.Create(t.Context(), f.createParams())
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.ErrorIs(t, err, triggers.ErrTriggerLimitReached)
	require.ErrorContains(t, err, "100 triggers")
	require.Equal(t, triggers.MaxTriggersPerProject, f.triggerCount(t))
}

func TestCreateRefusesTriggerPastProjectLimitWhenPaused(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	f.seedTriggers(t, triggers.MaxTriggersPerProject-1)
	f.seedTrigger(t, triggers.DefinitionSlugGithub, triggers.StatusPaused, `{}`)

	_, err := f.app.Create(t.Context(), f.createParams())
	require.ErrorIs(t, err, triggers.ErrTriggerLimitReached)
}

func TestCreateCountsOnlyLiveTriggersAgainstProjectLimit(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	f.seedTriggers(t, triggers.MaxTriggersPerProject-1)

	deleted := f.seedTrigger(t, triggers.DefinitionSlugGithub, triggers.StatusActive, `{}`)
	_, err := triggerrepo.New(f.db).DeleteTriggerInstance(t.Context(), triggerrepo.DeleteTriggerInstanceParams{ID: deleted.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusFired, `{}`)
	f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusCancelled, `{}`)
	f.seedTrigger(t, triggers.DefinitionSlugDashboard, triggers.StatusActive, `{}`)
	f.seedTrigger(t, triggers.DefinitionSlugSpeakeasySlack, triggers.StatusActive, `{}`)

	_, err = f.app.Create(t.Context(), f.createParams())
	require.NoError(t, err, "deleted triggers, finished wakes and system-managed triggers do not count")

	_, err = f.app.Create(t.Context(), f.createParams())
	require.ErrorIs(t, err, triggers.ErrTriggerLimitReached)
}

func TestCreateCountsActiveWakesAgainstProjectLimit(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	f.seedTriggers(t, triggers.MaxTriggersPerProject-1)
	f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusActive, `{}`)

	_, err := f.app.Create(t.Context(), f.createParams())
	require.ErrorIs(t, err, triggers.ErrTriggerLimitReached)
}

func TestCreateWakeRefusedPastProjectLimit(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	f.seedTriggers(t, triggers.MaxTriggersPerProject)

	_, err := f.app.CreateWakeInstance(t.Context(), triggers.CreateWakeInstanceParams{OrganizationID: "org-trigger-test", ProjectID: f.projectID, Name: "Follow up", AssistantID: f.assistantID, TargetDisplay: "Assistant", FireAt: time.Now().Add(time.Hour), Note: nil, CorrelationID: "thread-limit"})
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.ErrorIs(t, err, triggers.ErrTriggerLimitReached)
	require.Equal(t, triggers.MaxTriggersPerProject, f.triggerCount(t))
}

func (f identityFixture) cronParams(schedule string) triggers.CreateParams {
	params := f.createParams()
	params.DefinitionSlug = triggers.DefinitionSlugCron
	params.Config = map[string]any{"schedule": schedule}
	return params
}

func TestCreateRefusesCronScheduleUnderMinimumInterval(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)

	_, err := f.app.Create(t.Context(), f.cronParams("* * * * *"))
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.ErrorContains(t, err, "5m0s")
	require.Zero(t, f.triggerCount(t))
}

func TestCreateAcceptsCronScheduleAtMinimumInterval(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)

	_, err := f.app.Create(t.Context(), f.cronParams("*/5 * * * *"))
	require.ErrorIs(t, err, tenv.ErrNotConfigured, "the schedule passes validation and reaches Temporal")
	require.NotErrorIs(t, err, triggers.ErrBadRequest)
}

func (f identityFixture) updateCron(t *testing.T, item triggerrepo.TriggerInstance, name string, schedule string) error {
	t.Helper()
	_, err := f.app.Update(t.Context(), triggers.UpdateParams{ID: item.ID, OrganizationID: "org-trigger-test", ProjectID: f.projectID, DefinitionSlug: item.DefinitionSlug, Name: name, EnvironmentID: item.EnvironmentID, AuthClientID: item.AuthClientID, TargetKind: item.TargetKind, TargetRef: item.TargetRef, TargetDisplay: item.TargetDisplay, Config: map[string]any{"schedule": schedule}, Status: item.Status})
	return err //nolint:wrapcheck // returned unwrapped so tests can match the App error chain
}

func (f identityFixture) storedTrigger(t *testing.T, id uuid.UUID) triggerrepo.TriggerInstance {
	t.Helper()
	item, err := f.app.GetInstance(t.Context(), f.projectID, id)
	require.NoError(t, err)
	return item
}

func TestUpdateRefusesNewCronScheduleUnderMinimumInterval(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	item := f.seedTrigger(t, triggers.DefinitionSlugCron, triggers.StatusActive, `{"schedule":"0 * * * *"}`)

	err := f.updateCron(t, item, "Renamed", "* * * * *")
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.ErrorContains(t, err, "5m0s")

	stored := f.storedTrigger(t, item.ID)
	require.Equal(t, item.Name, stored.Name)
	require.JSONEq(t, `{"schedule":"0 * * * *"}`, string(stored.ConfigJson))
}

func TestUpdateKeepsExistingCronScheduleUnderMinimumInterval(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	item := f.seedTrigger(t, triggers.DefinitionSlugCron, triggers.StatusActive, `{"schedule":"* * * * *"}`)

	err := f.updateCron(t, item, "Renamed", "* * * * *")
	require.ErrorIs(t, err, tenv.ErrNotConfigured, "the same schedule passes validation and reaches Temporal")
	require.NotErrorIs(t, err, triggers.ErrBadRequest)
	require.Equal(t, "Renamed", f.storedTrigger(t, item.ID).Name)

	err = f.updateCron(t, item, "Renamed again", "*/2 * * * *")
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.Equal(t, "Renamed", f.storedTrigger(t, item.ID).Name)
}

func TestSavedCronScheduleUnderMinimumIntervalFires(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	item := f.seedTrigger(t, triggers.DefinitionSlugCron, triggers.StatusActive, `{"schedule":"* * * * *"}`)

	baseURL, err := url.Parse("https://example.invalid")
	require.NoError(t, err)
	deliveries := triggers.NewTriggerDeliveryLogger(func(context.Context, triggers.TriggerDeliveryLog) {})
	app := triggers.NewApp(testenv.NewLogger(t), f.db, nil, identityEnvironmentLoader{}, deliveries, nil, baseURL, baseURL, nil, nil, cache.NoopCache, testIdentityService)

	task, err := app.ProcessScheduled(t.Context(), triggers.ProcessScheduledInput{TriggerInstanceID: item.ID.String(), FiredAt: time.Now().UTC().Format(time.RFC3339Nano)})
	require.NoError(t, err)
	require.NotNil(t, task)
	require.Equal(t, item.ID.String(), task.TriggerInstanceID)

	_, err = f.app.SetStatus(t.Context(), f.projectID, item.ID, triggers.StatusActive)
	require.ErrorIs(t, err, tenv.ErrNotConfigured, "resuming keeps the stored schedule and reaches Temporal")
	require.NotErrorIs(t, err, triggers.ErrBadRequest)
}

func TestConcurrentCreatesStopAtProjectLimit(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	f.seedTriggers(t, triggers.MaxTriggersPerProject-1)

	const attempts = 4
	errs := make([]error, attempts)
	var group errgroup.Group
	for i := range attempts {
		group.Go(func() error {
			_, errs[i] = f.app.Create(t.Context(), f.createParams())
			return nil
		})
	}
	require.NoError(t, group.Wait())

	created := 0
	for _, err := range errs {
		if err == nil {
			created++
			continue
		}
		require.ErrorIs(t, err, triggers.ErrTriggerLimitReached)
	}
	require.Equal(t, 1, created)
	require.Equal(t, triggers.MaxTriggersPerProject, f.triggerCount(t))
}

func TestSetStatusRefusesWakes(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	f.seedTriggers(t, triggers.MaxTriggersPerProject)
	cancelled := f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusCancelled, `{}`)
	active := f.seedTrigger(t, triggers.DefinitionSlugWake, triggers.StatusActive, `{}`)

	_, err := f.app.SetStatus(t.Context(), f.projectID, cancelled.ID, triggers.StatusActive)
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.Equal(t, triggers.StatusCancelled, f.storedTrigger(t, cancelled.ID).Status)

	_, err = f.app.SetStatus(t.Context(), f.projectID, active.ID, triggers.StatusPaused)
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.Equal(t, triggers.StatusActive, f.storedTrigger(t, active.ID).Status)
}
