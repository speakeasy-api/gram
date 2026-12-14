package mcpservers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/conv"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	mcpmetadatarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	featurerepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// storeSecretEnvironment creates an environment holding one stored secret
// named name and returns its id.
func storeSecretEnvironment(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, projectID uuid.UUID, name string) uuid.UUID {
	t.Helper()
	envRepo := environmentsrepo.New(conn)
	slug := "secrets-" + uuid.NewString()[:8]
	env, err := envRepo.CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: organizationID, ProjectID: projectID, Name: slug, Slug: slug,
	})
	require.NoError(t, err)
	sealed, err := testenv.NewEncryptionClient(t).Encrypt([]byte("not-a-real-secret"))
	require.NoError(t, err)
	_, err = envRepo.UpsertEnvironmentEntry(ctx, environmentsrepo.UpsertEnvironmentEntryParams{
		Name: name, Value: sealed, IsSecret: true, EnvironmentID: env.ID, ProjectID: projectID,
	})
	require.NoError(t, err)
	return env.ID
}

// allowPublicSecretServers records the organization's choice to allow public
// servers that use stored secrets, as the backfill does for existing
// organizations: a soft-deleted feature row.
func allowPublicSecretServers(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) {
	t.Helper()
	q := featurerepo.New(conn)
	params := featurerepo.EnableFeatureParams{OrganizationID: organizationID, FeatureName: string(productfeatures.FeaturePublicSecretServersBlocked)}
	_, err := q.EnableFeature(ctx, params)
	require.NoError(t, err)
	_, err = q.DeleteFeature(ctx, featurerepo.DeleteFeatureParams(params))
	require.NoError(t, err)
}

// requirePublicSecretRefusal requires the publish refusal. It names the
// setting, and never the secret: managing a server does not grant
// environment:read.
func requirePublicSecretRefusal(t *testing.T, err error, secretName string) {
	t.Helper()
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorIs(t, err, publicsecrets.ErrNotPublishable)
	require.Contains(t, err.Error(), publicsecrets.SettingName)
	require.NotContains(t, err.Error(), secretName)
}

// linkSourceEntry stores an entry named name in a new environment, as a
// secret or as a plain value, and links that environment to the tool's source.
func linkSourceEntry(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, projectID uuid.UUID, tool urn.Tool, name string, secret bool) {
	t.Helper()
	envRepo := environmentsrepo.New(conn)
	envID := storeSecretEnvironment(t, ctx, conn, organizationID, projectID, name)
	if !secret {
		_, err := envRepo.UpsertEnvironmentEntry(ctx, environmentsrepo.UpsertEnvironmentEntryParams{
			Name: name, Value: "plain-value", IsSecret: false, EnvironmentID: envID, ProjectID: projectID,
		})
		require.NoError(t, err)
	}
	_, err := envRepo.SetSourceEnvironment(ctx, environmentsrepo.SetSourceEnvironmentParams{
		SourceKind: string(tool.Kind), SourceSlug: tool.Source, ProjectID: projectID, EnvironmentID: envID,
	})
	require.NoError(t, err)
}

// A new organization blocks by default: a server over a toolset whose tool
// source environment holds a stored secret cannot be created as public.
// Allowing it in the organization lets the same request through.
func TestPublicSecrets_CreatePublicServerRefusedUntilAllowed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)

	tool := urn.NewTool(urn.ToolKindHTTP, "petstore", "list_pets")
	toolset := seedSummaryToolset(t, ctx, ti, orgID, projectID, []urn.Tool{tool})
	envID := storeSecretEnvironment(t, ctx, ti.conn, orgID, projectID, "PETSTORE_API_KEY")
	_, err := environmentsrepo.New(ti.conn).SetSourceEnvironment(ctx, environmentsrepo.SetSourceEnvironmentParams{
		SourceKind: string(tool.Kind), SourceSlug: tool.Source, ProjectID: projectID, EnvironmentID: envID,
	})
	require.NoError(t, err)

	payload := &gen.CreateMcpServerPayload{Name: "public secrets", ToolsetID: conv.PtrEmpty(toolset.ID.String()), Visibility: types.McpServerVisibility("public")}
	_, err = ti.service.CreateMcpServer(ctx, payload)
	requirePublicSecretRefusal(t, err, "PETSTORE_API_KEY")

	allowPublicSecretServers(t, ctx, ti.conn, orgID)
	created, err := ti.service.CreateMcpServer(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, "public", string(created.Visibility))
}

// A call runs with its own source's environment. A secret behind one source
// still blocks publishing when another source stores a plain value under the
// same name, whichever order the sources come in.
func TestPublicSecrets_SecretBehindOneSourceBlocksPublishing(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)

	for _, secretSource := range []string{"first", "second"} {
		suffix := uuid.NewString()[:8]
		first := urn.NewTool(urn.ToolKindHTTP, "a-"+suffix, "list")
		second := urn.NewTool(urn.ToolKindHTTP, "b-"+suffix, "list")
		linkSourceEntry(t, ctx, ti.conn, orgID, projectID, first, "SHARED_TOKEN", secretSource == "first")
		linkSourceEntry(t, ctx, ti.conn, orgID, projectID, second, "SHARED_TOKEN", secretSource == "second")
		toolset := seedSummaryToolset(t, ctx, ti, orgID, projectID, []urn.Tool{first, second})

		names, err := publicsecrets.ToolsetSecretNames(ctx, ti.conn, projectID, toolset.ID)
		require.NoError(t, err, "secret behind the %s source", secretSource)
		require.Equal(t, []string{"SHARED_TOKEN"}, names, "secret behind the %s source", secretSource)

		_, err = ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
			Name: "two sources " + suffix, ToolsetID: conv.PtrEmpty(toolset.ID.String()), Visibility: types.McpServerVisibility("public"),
		})
		requirePublicSecretRefusal(t, err, "SHARED_TOKEN")
	}
}

// A toolset from another project is refused as an invalid reference before
// the secret policy reads anything about it, even when its tools share a
// source name with a secret-backed source in the caller's project.
func TestPublicSecrets_CreateChecksProjectOwnershipFirst(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)

	tool := urn.NewTool(urn.ToolKindHTTP, "shared-"+uuid.NewString()[:8], "list")
	linkSourceEntry(t, ctx, ti.conn, orgID, projectID, tool, "LOCAL_SECRET", true)

	slug := "other-" + uuid.NewString()[:8]
	otherProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: slug, Slug: slug, OrganizationID: orgID,
	})
	require.NoError(t, err)
	foreign := seedSummaryToolset(t, ctx, ti, orgID, otherProject.ID, []urn.Tool{tool})

	_, err = ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name: "foreign toolset", ToolsetID: conv.PtrEmpty(foreign.ID.String()), Visibility: types.McpServerVisibility("public"),
	})
	requireOopsCode(t, err, oops.CodeInvalid)
	require.NotErrorIs(t, err, publicsecrets.ErrNotPublishable)
}

// Making an existing server public is refused while its toolset's linked
// environment holds a stored secret. Staying private is not affected.
func TestPublicSecrets_UpdateToPublicRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)

	toolset := seedSummaryToolset(t, ctx, ti, orgID, projectID)
	server := seedSummaryServer(t, ctx, ti, projectID, toolset.ID)
	envID := storeSecretEnvironment(t, ctx, ti.conn, orgID, projectID, "LINKED_TOKEN")
	_, err := environmentsrepo.New(ti.conn).SetToolsetEnvironment(ctx, environmentsrepo.SetToolsetEnvironmentParams{
		ToolsetID: toolset.ID, ProjectID: projectID, EnvironmentID: envID,
	})
	require.NoError(t, err)

	update := func(visibility string) error {
		_, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
			ID: server.ID.String(), ToolsetID: conv.PtrEmpty(toolset.ID.String()), Visibility: types.McpServerVisibility(visibility),
		})
		return err //nolint:wrapcheck // test helper
	}
	require.NoError(t, update("private"))
	requirePublicSecretRefusal(t, update("public"), "LINKED_TOKEN")
}

// The hosted server of a toolset is refused the same way.
func TestPublicSecrets_HostedServerPublicFlipRefused(t *testing.T) {
	t.Parallel()
	ctx, f := newHostedFixture(t)
	orgID, _ := summaryAuth(t, ctx)

	envID := storeSecretEnvironment(t, ctx, f.ti.conn, orgID, f.projectID, "HOSTED_SECRET")
	_, err := environmentsrepo.New(f.ti.conn).SetToolsetEnvironment(ctx, environmentsrepo.SetToolsetEnvironmentParams{
		ToolsetID: f.toolset.ID, ProjectID: f.projectID, EnvironmentID: envID,
	})
	require.NoError(t, err)

	_, err = f.ti.service.UpdateMcpServer(ctx, f.payload(types.McpServerVisibility("public"), nil))
	requirePublicSecretRefusal(t, err, "HOSTED_SECRET")

	allowPublicSecretServers(t, ctx, f.ti.conn, orgID)
	view, err := f.ti.service.UpdateMcpServer(ctx, f.payload(types.McpServerVisibility("public"), nil))
	require.NoError(t, err)
	require.Equal(t, "public", string(view.Visibility))
}

// A server with variable settings sends only the variables it marks as
// provided by the system. A stored secret the server takes from the caller, or
// does not use at all, is dropped from every call, so it does not block
// publishing. One the server provides itself does.
func TestPublicSecrets_VariableSettingsDecidePublishing(t *testing.T) {
	t.Parallel()
	ctx, f := newHostedFixture(t)
	orgID, _ := summaryAuth(t, ctx)

	envID := storeSecretEnvironment(t, ctx, f.ti.conn, orgID, f.projectID, "HOSTED_SECRET")
	_, err := environmentsrepo.New(f.ti.conn).SetToolsetEnvironment(ctx, environmentsrepo.SetToolsetEnvironmentParams{
		ToolsetID: f.toolset.ID, ProjectID: f.projectID, EnvironmentID: envID,
	})
	require.NoError(t, err)

	// Attaching an environment makes the server's variable settings complete.
	metadataRepo := mcpmetadatarepo.New(f.ti.conn)
	metadata, err := metadataRepo.UpsertMetadataByMcpServerID(ctx, mcpmetadatarepo.UpsertMetadataByMcpServerIDParams{
		McpServerID: f.toolset.ID, ProjectID: f.projectID, DefaultEnvironmentID: uuid.NullUUID{UUID: envID, Valid: true},
	})
	require.NoError(t, err)
	secretNames := func(providedBy string) []string {
		t.Helper()
		_, err := metadataRepo.UpsertEnvironmentConfig(ctx, mcpmetadatarepo.UpsertEnvironmentConfigParams{
			ProjectID: f.projectID, McpMetadataID: metadata.ID, VariableName: "HOSTED_SECRET", ProvidedBy: providedBy,
		})
		require.NoError(t, err)
		names, err := publicsecrets.ToolsetSecretNames(ctx, f.ti.conn, f.projectID, f.toolset.ID)
		require.NoError(t, err)
		return names
	}

	// With no setting for the variable, no call sends it.
	names, err := publicsecrets.ToolsetSecretNames(ctx, f.ti.conn, f.projectID, f.toolset.ID)
	require.NoError(t, err)
	require.Empty(t, names)

	require.Equal(t, []string{"HOSTED_SECRET"}, secretNames("system"))
	_, err = f.ti.service.UpdateMcpServer(ctx, f.payload(types.McpServerVisibility("public"), nil))
	requirePublicSecretRefusal(t, err, "HOSTED_SECRET")

	require.Empty(t, secretNames("none"))
	require.Empty(t, secretNames("user"))
	view, err := f.ti.service.UpdateMcpServer(ctx, f.payload(types.McpServerVisibility("public"), nil))
	require.NoError(t, err)
	require.Equal(t, "public", string(view.Visibility))
}
