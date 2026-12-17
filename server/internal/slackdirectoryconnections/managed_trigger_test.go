package slackdirectoryconnections_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	gen "github.com/speakeasy-api/gram/server/gen/slack_directory_connections"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	identityrepo "github.com/speakeasy-api/gram/server/internal/assistantidentity/repo"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/stretchr/testify/require"
)

func TestExplicitSlackSetupReplacesRetiredTrigger(t *testing.T) {
	t.Parallel()
	ctx, f := newService(t)
	connection := authorize(t, ctx, f, begin(t, ctx, f, nil), "TEXAMPLE01")
	project := createProject(t, f, f.auth.ActiveOrganizationID)
	projectID := uuid.MustParse(project)
	tx := testenv.BeginTx(t, ctx, f.db)
	assistant, err := assistantrepo.New(tx).CreateAssistant(ctx, assistantrepo.CreateAssistantParams{ProjectID: projectID, OrganizationID: f.auth.ActiveOrganizationID, CreatedByUserID: pgtype.Text{String: f.auth.UserID, Valid: true}, Name: "Managed assistant", Model: "openai/gpt-4o-mini", WarmTtlSeconds: 300, MaxConcurrency: 1, Status: "active"})
	require.NoError(t, err)
	require.NoError(t, assistantrepo.New(tx).CreateProjectManagedAssistant(ctx, assistantrepo.CreateProjectManagedAssistantParams{ProjectID: projectID, AssistantID: assistant.ID}))
	identities := assistantidentity.New("https://issuer.example.invalid", audit.NewLogger())
	require.NoError(t, identities.Provision(ctx, tx, assistantidentity.ProvisionParams{OrganizationID: f.auth.ActiveOrganizationID, ProjectID: projectID, AssistantID: assistant.ID, ActorUserID: f.auth.UserID}))
	require.NoError(t, tx.Commit(ctx))
	setup := &gen.SetDefaultProjectPayload{ID: connection.ID, ProjectID: &project}
	_, err = f.service.SetDefaultProject(ctx, setup)
	require.NoError(t, err)
	q := triggerrepo.New(f.db)
	original, err := q.GetSpeakeasySlackTriggerInstance(ctx, triggerrepo.GetSpeakeasySlackTriggerInstanceParams{ProjectID: projectID, TargetKind: "assistant", TargetRef: assistant.ID.String()})
	require.NoError(t, err)
	require.NoError(t, q.SuspendOrganizationTriggerInstances(ctx, f.auth.ActiveOrganizationID))
	for range 2 {
		_, err = f.service.SetDefaultProject(ctx, setup)
		require.NoError(t, err)
	}
	replacement, err := q.GetSpeakeasySlackTriggerInstance(ctx, triggerrepo.GetSpeakeasySlackTriggerInstanceParams{ProjectID: projectID, TargetKind: "assistant", TargetRef: assistant.ID.String()})
	require.NoError(t, err)
	require.NotEqual(t, original.ID, replacement.ID)
	_, err = identityrepo.New(f.db).GetTriggerBinding(ctx, identityrepo.GetTriggerBindingParams{ProjectID: projectID, TriggerID: replacement.ID})
	require.NoError(t, err)
	retired, err := q.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ProjectID: projectID, ID: original.ID})
	require.NoError(t, err)
	require.Equal(t, "suspended", retired.Status)
	rows, err := q.ListTriggerInstances(ctx, projectID)
	require.NoError(t, err)
	require.Len(t, rows, 2, "repeated explicit setup is idempotent")
	_, err = adminrepo.New(f.db).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: f.auth.ActiveOrganizationID, Enabled: false})
	require.NoError(t, err)
	_, err = f.service.SetDefaultProject(ctx, setup)
	require.Error(t, err, "explicit setup cannot bypass organization admission")

}
