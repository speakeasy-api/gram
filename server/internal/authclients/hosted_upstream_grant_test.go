package authclients_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auth_clients"
	"github.com/speakeasy-api/gram/server/internal/authclients"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
)

// An approved mcp:write access request for a hosted server grants on the
// toolset the server serves; setting the server's authentication accepts it.
func TestSetHostedNoUpstreamAcceptsTheBackingToolsetGrant(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	q := authclientbackfill.New(ti.conn)
	toolset, server := uuid.New(), uuid.New()
	require.NoError(t, q.SeedToolsetFixture(ctx, authclientbackfill.SeedToolsetFixtureParams{ID: toolset, OrganizationID: ti.organizationID, ProjectID: ti.projectID, Name: "hosted-canonical", Slug: "hosted-canonical"}))
	require.NoError(t, q.SeedHostedMCPServerFixture(ctx, authclientbackfill.SeedHostedMCPServerFixtureParams{ID: server, ProjectID: ti.projectID, Slug: conv.ToPGText("hosted-canonical"), ToolsetID: conv.ToNullUUID(toolset)}))
	payload := &gen.SetMcpServerUpstreamAuthRequirementPayload{McpServerID: server.String(), RequiresUpstreamAuth: false}

	blocked := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeOrgAdmin, ti.organizationID),
		authz.NewGrant(authz.ScopeMCPWrite, toolset.String()),
		authz.NewGrant(authz.ScopeMCPBlockedWrite, server.String()),
	)
	_, err := ti.service.SetMcpServerUpstreamAuthRequirement(blocked, payload)
	requireOopsCode(t, err, oops.CodeForbidden)

	admin := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeOrgAdmin, ti.organizationID),
		authz.NewGrant(authz.ScopeMCPWrite, toolset.String()),
	)
	got, err := ti.service.SetMcpServerUpstreamAuthRequirement(admin, payload)
	require.NoError(t, err)
	require.Equal(t, authclients.StatusNoAuthRequired, got.Status)
}

// A toolset counts as the server's only when it is in the server's project; a
// grant on a toolset elsewhere does not reach the server.
func TestSetHostedNoUpstreamIgnoresAToolsetFromAnotherProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Other Project",
		Slug:           "other-" + uuid.NewString()[:8],
		OrganizationID: ti.organizationID,
	})
	require.NoError(t, err)
	q := authclientbackfill.New(ti.conn)
	toolset, server := uuid.New(), uuid.New()
	require.NoError(t, q.SeedToolsetFixture(ctx, authclientbackfill.SeedToolsetFixtureParams{ID: toolset, OrganizationID: ti.organizationID, ProjectID: other.ID, Name: "elsewhere", Slug: "elsewhere"}))
	require.NoError(t, q.SeedHostedMCPServerFixture(ctx, authclientbackfill.SeedHostedMCPServerFixtureParams{ID: server, ProjectID: ti.projectID, Slug: conv.ToPGText("elsewhere"), ToolsetID: conv.ToNullUUID(toolset)}))

	admin := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeOrgAdmin, ti.organizationID),
		authz.NewGrant(authz.ScopeMCPWrite, toolset.String()),
	)
	_, err = ti.service.SetMcpServerUpstreamAuthRequirement(admin, &gen.SetMcpServerUpstreamAuthRequirementPayload{McpServerID: server.String(), RequiresUpstreamAuth: false})
	requireOopsCode(t, err, oops.CodeForbidden)
}
