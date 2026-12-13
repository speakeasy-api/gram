package triggers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

type recordingDispatcher struct {
	tasks []triggers.Task
}

func (d *recordingDispatcher) Kind() string { return triggers.TargetKindNoop }

func (d *recordingDispatcher) Dispatch(_ context.Context, input triggers.Task) error {
	d.tasks = append(d.tasks, input)
	return nil
}

// A task queued before its organization was disabled is dropped when it is
// dispatched, and dispatched again once the organization is enabled.
func TestDispatchDropsTaskForDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	fixture := newIdentityFixture(t)
	dispatcher := &recordingDispatcher{tasks: nil}
	app := triggers.NewApp(testenv.NewLogger(t), fixture.db, nil, identityEnvironmentLoader{}, nil, nil, nil, nil, nil, nil, cache.NoopCache, testIdentityService, dispatcher)

	instance, err := triggerrepo.New(fixture.db).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: "org-trigger-test",
		ProjectID:      fixture.projectID,
		DefinitionSlug: triggers.DefinitionSlugCron,
		Name:           "dispatch-" + uuid.NewString()[:8],
		EnvironmentID:  uuid.NullUUID{UUID: fixture.environmentID, Valid: true},
		AuthClientID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TargetKind:     triggers.TargetKindNoop,
		TargetRef:      "noop-ref",
		TargetDisplay:  "Noop",
		ConfigJson:     []byte(`{"schedule":"0 * * * *"}`),
		Status:         triggers.StatusActive,
	})
	require.NoError(t, err)

	task := triggers.Task{
		TriggerInstanceID: instance.ID.String(),
		DefinitionSlug:    triggers.DefinitionSlugCron,
		TargetKind:        triggers.TargetKindNoop,
		TargetRef:         "noop-ref",
		TargetDisplay:     "Noop",
		EventID:           "event-123",
		CorrelationID:     "corr-123",
		EventJSON:         nil,
		RawPayload:        []byte(`{"ok":true}`),
		ThreadBackfill:    nil,
	}

	require.NoError(t, app.Dispatch(ctx, task))
	require.Equal(t, []triggers.Task{task}, dispatcher.tasks)

	rows, err := adminrepo.New(fixture.db).AdminDisableOrganization(ctx, "org-trigger-test")
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)

	require.NoError(t, app.Dispatch(ctx, task), "a dropped task must not be retried")
	require.Len(t, dispatcher.tasks, 1, "a disabled organization's task must not be dispatched")

	rows, err = adminrepo.New(fixture.db).AdminEnableOrganization(ctx, "org-trigger-test")
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)

	require.NoError(t, app.Dispatch(ctx, task))
	require.Len(t, dispatcher.tasks, 2)

	// A queued event of a trigger deleted since is still delivered, and still
	// dropped while its organization is disabled.
	_, err = triggerrepo.New(fixture.db).DeleteTriggerInstance(ctx, triggerrepo.DeleteTriggerInstanceParams{ID: instance.ID, ProjectID: fixture.projectID})
	require.NoError(t, err)

	require.NoError(t, app.Dispatch(ctx, task))
	require.Len(t, dispatcher.tasks, 3, "a deleted trigger's queued event must still be delivered")

	rows, err = adminrepo.New(fixture.db).AdminDisableOrganization(ctx, "org-trigger-test")
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)

	require.NoError(t, app.Dispatch(ctx, task))
	require.Len(t, dispatcher.tasks, 3)
}
