package triggers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	assistantsrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	platformtriggers "github.com/speakeasy-api/gram/server/internal/platformtools/triggers"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
		os.Exit(1)
	}
	infra = res
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
		os.Exit(1)
	}
	os.Exit(code)
}

type stubEnvLoader struct {
	values map[string]string
}

func (s stubEnvLoader) Load(_ context.Context, _ uuid.UUID, _ toolconfig.SlugOrID) (map[string]string, error) {
	return s.values, nil
}

type triggerToolFixture struct {
	conn           *pgxpool.Pool
	app            *bgtriggers.App
	audit          *audit.Logger
	authz          *authz.Engine
	organizationID string
	projectID      uuid.UUID
	environment    environmentsrepo.Environment
	assistantID    uuid.UUID
}

func newTriggerToolFixture(t *testing.T) (context.Context, *triggerToolFixture) {
	t.Helper()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)
	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	envRow, err := environmentsrepo.New(conn).CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           "trigger-tool-env",
		Slug:           "trigger-tool-env-" + uuid.NewString()[:8],
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	assistant, err := assistantsrepo.New(conn).CreateAssistant(ctx, assistantsrepo.CreateAssistantParams{
		ProjectID:       *authCtx.ProjectID,
		OrganizationID:  authCtx.ActiveOrganizationID,
		CreatedByUserID: pgtype.Text{String: "", Valid: false},
		Name:            "Trigger Tool Assistant",
		Model:           "openai/gpt-4o-mini",
		Instructions:    "",
		WarmTtlSeconds:  300,
		MaxConcurrency:  1,
		Status:          "active",
	})
	require.NoError(t, err)

	serverURL, err := url.Parse("https://gram.test.local")
	require.NoError(t, err)

	auditLogger := audit.NewLogger()
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	app := bgtriggers.NewApp(
		logger,
		conn,
		nil,
		stubEnvLoader{values: map[string]string{"SLACK_SIGNING_SECRET": "test-secret"}},
		bgtriggers.NewTriggerDeliveryLogger(func(_ context.Context, _ bgtriggers.TriggerDeliveryLog) {}),
		auditLogger,
		serverURL,
		nil,
		nil,
		nil,
		cache.NoopCache,
		assistantidentity.New("https://platform.example.invalid", auditLogger),
	)

	return ctx, &triggerToolFixture{
		conn:           conn,
		app:            app,
		audit:          auditLogger,
		authz:          authzEngine,
		organizationID: authCtx.ActiveOrganizationID,
		projectID:      *authCtx.ProjectID,
		environment:    envRow,
		assistantID:    assistant.ID,
	}
}

func asLegacyProducerKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil
	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

func callConfigureTrigger(t *testing.T, ctx context.Context, tool *platformtriggers.ConfigureTrigger, input map[string]any) error {
	t.Helper()

	body, err := json.Marshal(map[string]any{"input": input})
	require.NoError(t, err)
	var out bytes.Buffer
	if err := tool.Call(ctx, toolconfig.ToolCallEnv{}, bytes.NewReader(body), &out); err != nil {
		return fmt.Errorf("call configure_trigger: %w", err)
	}
	return nil
}

func TestConfigureTriggerTool_EnvironmentAttachmentAuthorization(t *testing.T) {
	t.Parallel()

	ctx, f := newTriggerToolFixture(t)
	tool := platformtriggers.NewConfigureTriggerTool(testenv.NewLogger(t), f.conn, f.app, f.audit, f.authz)

	input := map[string]any{
		"definition_slug":  bgtriggers.DefinitionSlugSlack,
		"name":             "Slack trigger",
		"environment_slug": f.environment.Slug,
		"target_kind":      bgtriggers.TargetKindAssistant,
		"target_ref":       f.assistantID.String(),
		"target_display":   "Trigger Tool Assistant",
		"config":           map[string]any{},
	}

	projectWrite := authz.NewGrant(authz.ScopeProjectWrite, f.projectID.String())
	assistantWrite := authz.NewGrant(authz.ScopeAssistantWrite, f.assistantID.String())
	envRead := authz.NewGrant(authz.ScopeEnvironmentRead, f.environment.ID.String())

	// Caller with project:write and assistant:write but no environment:read must be refused.
	writerNoEnv := authztest.WithExactGrants(t, ctx, projectWrite, assistantWrite)
	err := callConfigureTrigger(t, writerNoEnv, tool, input)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	// Caller with environment:read but no project:write/assistant:write must be refused.
	envOnly := authztest.WithExactGrants(t, ctx, envRead)
	err = callConfigureTrigger(t, envOnly, tool, input)
	oopsErr = nil
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	// Legacy producer key must be refused.
	err = callConfigureTrigger(t, asLegacyProducerKey(t, ctx), tool, input)
	oopsErr = nil
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	items, err := f.app.ListInstances(ctx, f.projectID)
	require.NoError(t, err)
	require.Empty(t, items)

	// Caller with project:write, assistant:write, and environment:read succeeds.
	allowed := authztest.WithExactGrants(t, ctx, projectWrite, assistantWrite, envRead)
	require.NoError(t, callConfigureTrigger(t, allowed, tool, input))
}

func TestAssistantConfigureTriggerTool_EnvironmentAttachmentAuthorization(t *testing.T) {
	t.Parallel()

	ctx, f := newTriggerToolFixture(t)
	tool := platformtriggers.NewAssistantConfigureTriggerTool(testenv.NewLogger(t), f.conn, f.app, f.audit, f.authz)
	principal := contextvalues.AssistantPrincipal{AssistantID: f.assistantID, ThreadID: uuid.New()}
	baseCtx := contextvalues.SetAssistantToolTarget(ctx, principal)

	input := map[string]any{
		"definition_slug":  bgtriggers.DefinitionSlugSlack,
		"name":             "Self Slack trigger",
		"environment_slug": f.environment.Slug,
		"config":           map[string]any{},
	}

	projectWrite := authz.NewGrant(authz.ScopeProjectWrite, f.projectID.String())
	assistantWrite := authz.NewGrant(authz.ScopeAssistantWrite, f.assistantID.String())
	envRead := authz.NewGrant(authz.ScopeEnvironmentRead, f.environment.ID.String())

	// Without environment:read, attaching an environment is refused.
	writerNoEnv := authztest.WithExactGrants(t, baseCtx, projectWrite, assistantWrite)
	err := callConfigureTrigger(t, writerNoEnv, tool, input)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	// Legacy producer key is refused.
	legacyCtx := contextvalues.SetAssistantToolTarget(asLegacyProducerKey(t, ctx), principal)
	err = callConfigureTrigger(t, legacyCtx, tool, input)
	oopsErr = nil
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	items, err := f.app.ListInstances(ctx, f.projectID)
	require.NoError(t, err)
	require.Empty(t, items)

	// With project:write, assistant:write, and environment:read, creation succeeds.
	allowed := authztest.WithExactGrants(t, baseCtx, projectWrite, assistantWrite, envRead)
	require.NoError(t, callConfigureTrigger(t, allowed, tool, input))
}
