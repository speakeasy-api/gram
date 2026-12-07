package mcp_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// The listing must agree with what the served organization gateway lists for
// hosted servers: a hosted server whose toolset security a signed-in person
// can satisfy is listed, and one whose security needs an unset credential is
// not.
func TestOrganizationGatewayListingMatchesServingGatewayForHostedServers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := seedOrganizationGateway(t, ctx, ti)
	auth := requireProjectAuthContext(t, ctx)

	meta := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, "meta-"+uuid.NewString(), uuid.Nil)
	open := seedHostedMetaMember(t, ctx, ti, meta.ID, "open hosted", 0, mcpservers.VisibilityPublic, "open_tool")
	secured := seedHostedMetaMember(t, ctx, ti, meta.ID, "secured hosted", 1, mcpservers.VisibilityPublic)

	// Requires upstream sign-in but has no registration placed.
	unplaced := seedHostedMetaMember(t, ctx, ti, meta.ID, "unplaced hosted", 2, mcpservers.VisibilityPublic, "unplaced_tool")
	require.NoError(t, testrepo.New(ti.conn).SetMCPServerRequiresUpstreamAuthFixture(ctx, testrepo.SetMCPServerRequiresUpstreamAuthFixtureParams{RequiresUpstreamAuth: pgtype.Bool{Bool: true, Valid: true}, ID: unplaced.serverID}))

	// Its backing toolset is deleted.
	orphaned := seedHostedMetaMember(t, ctx, ti, meta.ID, "orphaned hosted", 3, mcpservers.VisibilityPublic, "orphaned_tool")
	backing, err := toolsetsrepo.New(ti.conn).GetToolsetByIDAndProject(ctx, toolsetsrepo.GetToolsetByIDAndProjectParams{ID: orphaned.toolsetID, ProjectID: *auth.ProjectID})
	require.NoError(t, err)
	_, err = toolsetsrepo.New(ti.conn).DeleteToolset(ctx, toolsetsrepo.DeleteToolsetParams{Slug: backing.Slug, ProjectID: *auth.ProjectID})
	require.NoError(t, err)

	// Added last: each tool deployment replaces the project's previous one.
	ti.addToolWithSecurity(ctx, t, secured.toolsetID, *auth.ProjectID, auth.ActiveOrganizationID)

	w, err := serveOrganizationGatewayHTTP(t, t.Context(), ti, fx.organizationSlug, mintOrganizationGatewayBearer(t, ti, fx), listServersBody(t))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	served := w.Body.String()

	for _, tc := range []struct {
		slug     string
		serverID uuid.UUID
		want     mcp.OrganizationGatewayListingReason
	}{
		{slug: open.slug, serverID: open.serverID, want: mcp.OrganizationGatewayListed},
		{slug: secured.slug, serverID: secured.serverID, want: mcp.OrganizationGatewayHostedAuthUnsatisfied},
		{slug: unplaced.slug, serverID: unplaced.serverID, want: mcp.OrganizationGatewayHostedSetupIncomplete},
		{slug: orphaned.slug, serverID: orphaned.serverID, want: mcp.OrganizationGatewayHostedUnavailable},
	} {
		reason, err := ti.service.OrganizationGatewayListing(t.Context(), auth.ActiveOrganizationID, *auth.ProjectID, tc.serverID)
		require.NoError(t, err)
		require.Equal(t, tc.want, reason, tc.slug)
		if reason == mcp.OrganizationGatewayListed {
			require.Contains(t, served, `"slug":"`+tc.slug+`"`, "a listed hosted server is served")
		} else {
			require.NotContains(t, served, tc.slug, "an unlisted hosted server is not served")
		}
	}
}
