package triggers_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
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

// A disabled organization's schedules produce no task, without an error that
// would have the schedule retried, and produce tasks again once the
// organization is enabled.
func TestScheduledTriggerProducesNoTaskForDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	instance, err := triggerrepo.New(ti.conn).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: ti.organizationID,
		ProjectID:      ti.projectID,
		DefinitionSlug: bgtriggers.DefinitionSlugCron,
		Name:           "disabled-org-schedule",
		EnvironmentID:  uuid.NullUUID{UUID: ti.environmentID, Valid: true},
		AuthClientID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TargetKind:     bgtriggers.TargetKindNoop,
		TargetRef:      "noop-ref",
		TargetDisplay:  "Noop",
		ConfigJson:     []byte(`{"schedule":"0 * * * *"}`),
		Status:         bgtriggers.StatusActive,
	})
	require.NoError(t, err)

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
