package mcpservers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
)

// Only public servers over a toolset that uses a stored secret are listed,
// with the server's project. Secret names are never returned. The list does
// not depend on whether the block is on, so admins can see the impact before
// turning it on.
func TestListPublicSecretServers_ListsOnlyPublicServersWithStoredSecrets(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)
	allowPublicSecretServers(t, ctx, ti.conn, orgID)

	publicServer := func(name string) (mcpserversrepo.McpServer, uuid.UUID) {
		t.Helper()
		toolset := seedSummaryToolset(t, ctx, ti, orgID, projectID)
		server, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
			ID: uuid.New(), ProjectID: projectID, Name: conv.ToPGText(name), Slug: conv.ToPGText(name + "-" + uuid.NewString()[:8]),
			ToolsetID: uuid.NullUUID{UUID: toolset.ID, Valid: true}, Visibility: "public",
		})
		require.NoError(t, err)
		return server, toolset.ID
	}
	linkSecret := func(toolsetID uuid.UUID, secretName string) {
		t.Helper()
		envID := storeSecretEnvironment(t, ctx, ti.conn, orgID, projectID, secretName)
		_, err := environmentsrepo.New(ti.conn).SetToolsetEnvironment(ctx, environmentsrepo.SetToolsetEnvironmentParams{
			ToolsetID: toolsetID, ProjectID: projectID, EnvironmentID: envID,
		})
		require.NoError(t, err)
	}

	withSecret, withSecretToolset := publicServer("b-public-with-secret")
	linkSecret(withSecretToolset, "UPSTREAM_TOKEN")
	publicServer("a-public-without-secret")

	privateToolset := seedSummaryToolset(t, ctx, ti, orgID, projectID)
	seedSummaryServer(t, ctx, ti, projectID, privateToolset.ID)
	linkSecret(privateToolset.ID, "PRIVATE_TOKEN")

	result, err := ti.service.ListPublicSecretServers(ctx, &gen.ListPublicSecretServersPayload{OrganizationID: orgID})
	require.NoError(t, err)
	require.Len(t, result.Servers, 1)
	got := result.Servers[0]
	require.Equal(t, withSecret.ID.String(), got.ID)
	require.Equal(t, "b-public-with-secret", got.Name)
	require.Equal(t, projectID.String(), got.ProjectID)
	project, err := projectsrepo.New(ti.conn).GetProjectByID(ctx, projectID)
	require.NoError(t, err)
	require.Equal(t, project.Slug, got.ProjectSlug)
	require.Equal(t, project.Name, got.ProjectName)

	servers, err := publicsecrets.ListPublicServers(ctx, ti.conn, orgID)
	require.NoError(t, err)
	require.Len(t, servers, 1)
	require.Equal(t, []string{"UPSTREAM_TOKEN"}, servers[0].SecretNames, "the list is judged on the secret the calls use")
}

// An organization reader who is not an admin cannot list the servers.
func TestListPublicSecretServers_RequiresOrgAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, _ := summaryAuth(t, ctx)

	reader := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeOrgRead, orgID))
	_, err := ti.service.ListPublicSecretServers(reader, &gen.ListPublicSecretServersPayload{OrganizationID: orgID})
	requireOopsCode(t, err, oops.CodeForbidden)
}

// A page for one organization is never answered with another organization's
// servers: when the session's active organization differs from the one the
// page names, the request is refused.
func TestListPublicSecretServers_RefusesAnotherOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	summaryAuth(t, ctx)

	_, err := ti.service.ListPublicSecretServers(ctx, &gen.ListPublicSecretServersPayload{OrganizationID: "org-" + uuid.NewString()})
	requireOopsCode(t, err, oops.CodeConflict)
}

// A public server over a remote MCP server is listed when it sends a stored
// credential header. Plain headers don't count.
func TestListPublicSecretServers_ListsRemoteServersWithStoredCredentials(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)
	allowPublicSecretServers(t, ctx, ti.conn, orgID)

	withCredential := seedRemoteMcpServer(t, ctx, ti.conn, projectID)
	storeRemoteHeader(t, ctx, ti, projectID, withCredential, "X-Api-Key", "not-a-real-secret", "", true)
	storeRemoteHeader(t, ctx, ti, projectID, withCredential, "X-Region", "eu", "", false)
	listed, err := createRemoteServer(ctx, ti, withCredential, "public")
	require.NoError(t, err)

	plain := seedRemoteMcpServer(t, ctx, ti.conn, projectID)
	storeRemoteHeader(t, ctx, ti, projectID, plain, "X-Region", "eu", "", false)
	_, err = createRemoteServer(ctx, ti, plain, "public")
	require.NoError(t, err)

	result, err := ti.service.ListPublicSecretServers(ctx, &gen.ListPublicSecretServersPayload{OrganizationID: orgID})
	require.NoError(t, err)
	require.Len(t, result.Servers, 1)
	require.Equal(t, listed.ID, result.Servers[0].ID)

	servers, err := publicsecrets.ListPublicServers(ctx, ti.conn, orgID)
	require.NoError(t, err)
	require.Len(t, servers, 1)
	require.Equal(t, []string{"X-Api-Key"}, servers[0].SecretNames)
}
