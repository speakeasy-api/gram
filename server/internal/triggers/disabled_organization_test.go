package triggers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/triggers"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

func disableOrganization(t *testing.T, ti *testInstance) {
	t.Helper()

	rows, err := adminrepo.New(ti.conn).AdminDisableOrganization(t.Context(), ti.organizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization to be disabled")
}

func enableOrganization(t *testing.T, ti *testInstance) {
	t.Helper()

	rows, err := adminrepo.New(ti.conn).AdminEnableOrganization(t.Context(), ti.organizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization to be enabled")
}

// A disabled organization's webhook deliveries are acknowledged and discarded
// before they are authenticated, like those of a deleted trigger.
func TestWebhookDiscardsDeliveryForDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created, err := ti.service.CreateTriggerInstance(ctx, newCreatePayload(ti.environmentID, "disabled-org-webhook"))
	require.NoError(t, err)

	mux := goahttp.NewMuxer()
	triggers.Attach(mux, ti.service)
	deliver := func() *httptest.ResponseRecorder {
		body := strings.NewReader(`{"type":"event_callback","event_id":"Ev-test","event":{"type":"app_mention","channel":"C1","user":"U1","ts":"1.0"}}`)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/triggers/"+created.ID+"/webhook", body)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		return resp
	}

	// A live trigger requires a Slack signature.
	require.Equal(t, http.StatusUnauthorized, deliver().Code)

	disableOrganization(t, ti)

	resp := deliver()
	require.Equal(t, http.StatusOK, resp.Code)
	require.JSONEq(t, `{"ok":true}`, resp.Body.String())

	enableOrganization(t, ti)

	require.Equal(t, http.StatusUnauthorized, deliver().Code)
}

// seedTriggerInstance stores an active trigger instance for the test
// organization without going through the service, which would also need a
// Temporal schedule for it.
func seedTriggerInstance(t *testing.T, ctx context.Context, ti *testInstance, definitionSlug, config string) triggerrepo.TriggerInstance {
	t.Helper()

	instance, err := triggerrepo.New(ti.conn).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: ti.organizationID,
		ProjectID:      ti.projectID,
		DefinitionSlug: definitionSlug,
		Name:           "disabled-org-" + uuid.NewString()[:8],
		EnvironmentID:  uuid.NullUUID{UUID: ti.environmentID, Valid: true},
		AuthClientID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TargetKind:     bgtriggers.TargetKindNoop,
		TargetRef:      "noop-ref",
		TargetDisplay:  "Noop",
		ConfigJson:     []byte(config),
		Status:         bgtriggers.StatusActive,
	})
	require.NoError(t, err)

	return instance
}

// A disabled organization's schedules produce no task, without an error that
// would have the schedule retried, and produce tasks again once the
// organization is enabled.
func TestScheduledTriggerProducesNoTaskForDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	instance := seedTriggerInstance(t, ctx, ti, bgtriggers.DefinitionSlugCron, `{"schedule":"0 * * * *"}`)

	fire := func() (*bgtriggers.Task, error) {
		return ti.app.ProcessScheduled(ctx, bgtriggers.ProcessScheduledInput{
			TriggerInstanceID: instance.ID.String(),
			FiredAt:           time.Now().UTC().Format(time.RFC3339Nano),
		})
	}

	task, err := fire()
	require.NoError(t, err)
	require.NotNil(t, task, "an enabled organization's schedule must produce a task")

	disableOrganization(t, ti)

	task, err = fire()
	require.NoError(t, err)
	require.Nil(t, task, "a disabled organization's schedule must produce no task")

	enableOrganization(t, ti)

	task, err = fire()
	require.NoError(t, err)
	require.NotNil(t, task)
}

// The organization is checked before the instance is validated, so a disabled
// organization's schedule whose configuration no longer validates is skipped
// cleanly instead of failing on every tick.
func TestScheduledTriggerSkipsValidationForDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	instance := seedTriggerInstance(t, ctx, ti, bgtriggers.DefinitionSlugCron, `{}`)
	fire := func() (*bgtriggers.Task, error) {
		return ti.app.ProcessScheduled(ctx, bgtriggers.ProcessScheduledInput{
			TriggerInstanceID: instance.ID.String(),
			FiredAt:           time.Now().UTC().Format(time.RFC3339Nano),
		})
	}

	_, err := fire()
	require.Error(t, err, "a schedule with no cron expression must fail validation while its organization is enabled")

	disableOrganization(t, ti)

	task, err := fire()
	require.NoError(t, err)
	require.Nil(t, task)
}

// An event the Speakeasy Slack app routed just before its organization was
// disabled is dropped at the trigger boundary.
func TestSpeakeasySlackEventIsDroppedForDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	instance := seedTriggerInstance(t, ctx, ti, bgtriggers.DefinitionSlugSpeakeasySlack, `{}`)
	disableOrganization(t, ti)

	body := []byte(`{"type":"event_callback","event_id":"Ev-test","event":{"type":"app_mention","channel":"C1","user":"U1","ts":"1.0"}}`)
	result, err := ti.app.ProcessSpeakeasySlack(ctx, instance, body, http.Header{}, "synthetic-bot-token")
	require.NoError(t, err)
	require.Nil(t, result)
}

// A wake that comes due while its organization is disabled is cancelled, not
// fired: it never ran and is not re-armed, so it must neither count as pending
// work nor put a false wake:fired in the audit trail. The workflow still marks
// it fired afterwards, which leaves a cancelled wake alone.
func TestDisabledOrganizationWakeIsCancelledNotFired(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	instance := seedTriggerInstance(t, ctx, ti, bgtriggers.DefinitionSlugWake, `{}`)

	firedBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionWakeFired)
	require.NoError(t, err)
	cancelledBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionWakeCancelled)
	require.NoError(t, err)

	disableOrganization(t, ti)

	task, err := ti.app.ProcessScheduled(ctx, bgtriggers.ProcessScheduledInput{
		TriggerInstanceID: instance.ID.String(),
		FiredAt:           time.Now().UTC().Format(time.RFC3339Nano),
	})
	require.NoError(t, err)
	require.Nil(t, task)
	require.NoError(t, ti.app.MarkInstanceFired(ctx, instance.ID.String()))

	stored, err := triggerrepo.New(ti.conn).GetTriggerInstanceByIDPublic(ctx, instance.ID)
	require.NoError(t, err)
	require.Equal(t, bgtriggers.StatusCancelled, stored.Status)

	firedAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionWakeFired)
	require.NoError(t, err)
	require.Equal(t, firedBefore, firedAfter, "a dropped wake must not be recorded as fired")
	cancelledAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionWakeCancelled)
	require.NoError(t, err)
	require.Equal(t, cancelledBefore+1, cancelledAfter)
}
