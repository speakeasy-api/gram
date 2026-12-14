package mcp_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/environments"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	mcpmetadatarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// publicSecretsFixture is a public hosted server whose tool reads TEST_API_KEY
// from the toolset's linked environment.
type publicSecretsFixture struct {
	upstream *recordedUpstream
	toolset  hostedToolset
	orgID    string
	apiKey   string
}

// setupPublicSecretsFixture hosts a public server. When secret is true the
// API key is stored as a secret; otherwise it is a plain value.
func setupPublicSecretsFixture(t *testing.T, ctx context.Context, ti *testInstance, secret bool) *publicSecretsFixture {
	t.Helper()

	authCtx := requireProjectAuthContext(t, ctx)
	upstream := newRecordedUpstream(t)
	suffix := uuid.NewString()[:8]
	apiKey := "stored-key-" + suffix

	env := createTestEnvironmentWithVars(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "public-secrets-"+suffix, map[string]string{
		"TEST_SERVER_URL": upstream.server.URL,
	})
	entries := environments.NewEnvironmentEntries(ti.logger, ti.conn, ti.enc, mcpmetadatarepo.New(ti.conn))
	require.NoError(t, entries.UpdateEnvironmentEntry(ctx, environmentsrepo.UpsertEnvironmentEntryParams{
		Name:          "TEST_API_KEY",
		Value:         apiKey,
		IsSecret:      secret,
		EnvironmentID: env.ID,
		ProjectID:     *authCtx.ProjectID,
	}))

	slug := "public-secrets-" + suffix
	toolsetRow, err := toolsetsrepo.New(ti.conn).CreateToolset(ctx, toolsetsrepo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Public Secrets " + suffix,
		Slug:                   slug,
		Description:            conv.ToPGText("Toolset for public stored secret tests"),
		DefaultEnvironmentSlug: conv.PtrToPGText(nil),
	})
	require.NoError(t, err)
	ti.addToolWithSecurity(ctx, t, toolsetRow.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)
	toolset := hostToolset(t, ctx, ti, toolsetRow, slug, "public", noIssuer())

	_, err = environmentsrepo.New(ti.conn).SetToolsetEnvironment(ctx, environmentsrepo.SetToolsetEnvironmentParams{
		ToolsetID:     toolset.ID,
		ProjectID:     toolset.ProjectID,
		EnvironmentID: env.ID,
	})
	require.NoError(t, err)

	return &publicSecretsFixture{upstream: upstream, toolset: toolset, orgID: authCtx.ActiveOrganizationID, apiKey: apiKey}
}

func (f *publicSecretsFixture) callAnonymously(t *testing.T, ti *testInstance) (int, string) {
	t.Helper()
	resp := servePublicViaMCPErrHandle(t, ti, f.toolset.McpSlug.String, makeToolsCallBody("test_tool"), map[string]string{})
	return resp.Code, resp.Body.String()
}

func setPublicSecretsBlocked(t *testing.T, ctx context.Context, ti *testInstance, orgID string, blocked bool) {
	t.Helper()
	require.NoError(t, ti.productFeatures.SetFeatureEnabled(ctx, orgID, productfeatures.FeaturePublicSecretServersBlocked, blocked))
}

// An organization with no recorded choice blocks anonymous use of stored
// secrets: the call is refused and nothing reaches the upstream.
func TestPublicSecrets_NewOrganizationRefusesAnonymousCall(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicSecretsFixture(t, ctx, ti, true)

	code, body := fx.callAnonymously(t, ti)
	require.Contains(t, body, "blocks anonymous use", "status=%d", code)
	require.NotContains(t, body, "TEST_API_KEY", "an anonymous refusal must not name the secrets")
	require.NotContains(t, body, fx.apiKey)
	require.Empty(t, fx.upstream.takeKeys())
}

// An organization that allows public servers with stored secrets keeps
// today's behaviour, as existing organizations do after the backfill.
func TestPublicSecrets_AllowedOrganizationServesAnonymousCall(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicSecretsFixture(t, ctx, ti, true)
	setPublicSecretsBlocked(t, ctx, ti, fx.orgID, false)

	code, body := fx.callAnonymously(t, ti)
	require.Equal(t, http.StatusOK, code, "body=%s", body)
	require.NotContains(t, body, "blocks anonymous use")
	require.Equal(t, []string{fx.apiKey}, fx.upstream.takeKeys())
}

// Turning the block back on takes effect on the next call, without waiting
// for the feature cache to expire.
func TestPublicSecrets_TurningBlockOnAppliesAtOnce(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicSecretsFixture(t, ctx, ti, true)

	setPublicSecretsBlocked(t, ctx, ti, fx.orgID, false)
	_, body := fx.callAnonymously(t, ti)
	require.NotContains(t, body, "blocks anonymous use")
	require.Equal(t, []string{fx.apiKey}, fx.upstream.takeKeys())

	setPublicSecretsBlocked(t, ctx, ti, fx.orgID, true)
	_, body = fx.callAnonymously(t, ti)
	require.Contains(t, body, "blocks anonymous use")
	require.Empty(t, fx.upstream.takeKeys())
}

// One environment can hold two names that differ only by case. Whichever one
// the call resolves to, the check judges that same one: the call is either
// refused or runs with the plain value, and the stored secret never reaches
// the upstream.
func TestPublicSecrets_CaseVariantNameNeverSendsStoredSecret(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicSecretsFixture(t, ctx, ti, true)
	env, err := environmentsrepo.New(ti.conn).GetEnvironmentForToolset(ctx, environmentsrepo.GetEnvironmentForToolsetParams{
		ToolsetID: fx.toolset.ID, ProjectID: fx.toolset.ProjectID,
	})
	require.NoError(t, err)
	_, err = environmentsrepo.New(ti.conn).UpsertEnvironmentEntry(ctx, environmentsrepo.UpsertEnvironmentEntryParams{
		Name: "test_api_key", Value: "plain-key", IsSecret: false, EnvironmentID: env.ID, ProjectID: fx.toolset.ProjectID,
	})
	require.NoError(t, err)

	for range 10 {
		_, body := fx.callAnonymously(t, ti)
		keys := fx.upstream.takeKeys()
		require.NotContains(t, keys, fx.apiKey)
		if strings.Contains(body, "blocks anonymous use") {
			require.Empty(t, keys)
		} else {
			require.Equal(t, []string{"plain-key"}, keys)
		}
	}
}

// Callers from the server's own organization still use its stored secrets.
func TestPublicSecrets_OrganizationCallerUnaffected(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicSecretsFixture(t, ctx, ti, true)
	apiKey := ti.createTestAPIKey(ctx, t)

	resp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeToolsCallBody("test_tool"), map[string]string{
		"Authorization": "Bearer " + apiKey,
	})
	require.Equal(t, http.StatusOK, resp.Code, "body=%s", resp.Body.String())
	require.NotContains(t, resp.Body.String(), "blocks anonymous use")
	require.Equal(t, []string{fx.apiKey}, fx.upstream.takeKeys())
}

// A public server whose environment holds no secrets is not affected by the
// block.
func TestPublicSecrets_ServerWithoutSecretsUnaffected(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicSecretsFixture(t, ctx, ti, false)

	code, body := fx.callAnonymously(t, ti)
	require.Equal(t, http.StatusOK, code, "body=%s", body)
	require.NotContains(t, body, "blocks anonymous use")
	require.Equal(t, []string{fx.apiKey}, fx.upstream.takeKeys())
}

// A server with variable settings sends only the variables it marks as
// provided by the system. A stored secret the server takes from the caller is
// dropped before the call runs, so an anonymous caller who sends their own
// value is served with it. Once the server provides the secret itself, the
// call is refused. The publish check gives the same answer each time.
func TestPublicSecrets_VariableSettingsDecideRefusal(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicSecretsFixture(t, ctx, ti, true)
	env, err := environmentsrepo.New(ti.conn).GetEnvironmentForToolset(ctx, environmentsrepo.GetEnvironmentForToolsetParams{
		ToolsetID: fx.toolset.ID, ProjectID: fx.toolset.ProjectID,
	})
	require.NoError(t, err)

	// Attaching an environment makes the server's variable settings complete.
	metadataRepo := mcpmetadatarepo.New(ti.conn)
	metadata, err := metadataRepo.UpsertMetadataByMcpServerID(ctx, mcpmetadatarepo.UpsertMetadataByMcpServerIDParams{
		McpServerID: fx.toolset.ID, ProjectID: fx.toolset.ProjectID, DefaultEnvironmentID: uuid.NullUUID{UUID: env.ID, Valid: true},
	})
	require.NoError(t, err)
	provide := func(name string, providedBy string) {
		t.Helper()
		_, err := metadataRepo.UpsertEnvironmentConfig(ctx, mcpmetadatarepo.UpsertEnvironmentConfigParams{
			ProjectID: fx.toolset.ProjectID, McpMetadataID: metadata.ID, VariableName: name, ProvidedBy: providedBy,
		})
		require.NoError(t, err)
	}
	callWithOwnKey := func() (int, string) {
		t.Helper()
		resp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeToolsCallBody("test_tool"), map[string]string{
			"Mcp-Test-Api-Key": "caller-key",
		})
		return resp.Code, resp.Body.String()
	}
	publishSecretNames := func() []string {
		t.Helper()
		names, err := publicsecrets.ToolsetSecretNames(ctx, ti.conn, fx.toolset.ProjectID, fx.toolset.ID)
		require.NoError(t, err)
		return names
	}

	provide("TEST_SERVER_URL", "system")
	provide("TEST_API_KEY", "user")
	code, body := callWithOwnKey()
	require.Equal(t, http.StatusOK, code, "body=%s", body)
	require.NotContains(t, body, "blocks anonymous use")
	require.Equal(t, []string{"caller-key"}, fx.upstream.takeKeys())
	require.Empty(t, publishSecretNames())

	provide("TEST_API_KEY", "system")
	_, body = callWithOwnKey()
	require.Contains(t, body, "blocks anonymous use")
	require.Empty(t, fx.upstream.takeKeys())
	require.Equal(t, []string{"TEST_API_KEY"}, publishSecretNames())
}
