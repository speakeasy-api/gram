package metamcp_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/meta_mcp"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
)

func TestListMetaMcpServersForOrg_AdminSeesGatewaysTheirOwnRoleHides(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	readable := seedMetaMcpServer(t, ctx, ti, "readable gateway")
	hidden := seedMetaMcpServer(t, ctx, ti, "hidden gateway")
	otherProjectID := seedOtherProject(t, ctx, ti.conn, authCtx.ActiveOrganizationID)
	otherProject := seedMetaMcpServer(t, inProject(ctx, otherProjectID), ti, "other project gateway")

	adminCtx := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeMCPRead, readable.ID),
	)

	result, err := listGatewaysForOrg(adminCtx, ti)
	require.NoError(t, err)
	require.ElementsMatch(t, []*types.MetaMcpServerName{
		{ID: readable.ID, ProjectID: readable.ProjectID, Name: "readable gateway"},
		{ID: hidden.ID, ProjectID: hidden.ProjectID, Name: "hidden gateway"},
		{ID: otherProject.ID, ProjectID: otherProjectID.String(), Name: "other project gateway"},
	}, result.MetaMcpServers)
}

func TestListMetaMcpServersForOrg_RequiresOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	seedMetaMcpServer(t, ctx, ti, "gateway")

	readerCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource))

	_, err := listGatewaysForOrg(readerCtx, ti)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestListMetaMcpServersForOrg_LeavesOutGatewaysOfDeletedProjects(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	live := seedMetaMcpServer(t, ctx, ti, "live gateway")
	deletedProjectID := seedOtherProject(t, ctx, ti.conn, authCtx.ActiveOrganizationID)
	seedMetaMcpServer(t, inProject(ctx, deletedProjectID), ti, "gateway of deleted project")
	_, err := projectsrepo.New(ti.conn).DeleteProject(ctx, deletedProjectID)
	require.NoError(t, err)

	adminCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID))

	result, err := listGatewaysForOrg(adminCtx, ti)
	require.NoError(t, err)
	require.Len(t, result.MetaMcpServers, 1)
	require.Equal(t, live.ID, result.MetaMcpServers[0].ID)
}

func TestListMetaMcpServersForOrg_LeavesOutDeletedAndOtherOrganizations(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	live := seedMetaMcpServer(t, ctx, ti, "live gateway")
	deleted := seedMetaMcpServer(t, ctx, ti, "deleted gateway")
	require.NoError(t, ti.service.DeleteMetaMcpServer(ctx, &gen.DeleteMetaMcpServerPayload{ID: deleted.ID}))

	otherOrgID := "other-org-" + uuid.NewString()
	otherOrgProjectID := seedOtherProject(t, ctx, ti.conn, otherOrgID)
	_, err := repo.New(ti.conn).CreateMetaMCPServer(ctx, repo.CreateMetaMCPServerParams{
		OrganizationID:      otherOrgID,
		ProjectID:           otherOrgProjectID,
		Name:                "other organization gateway",
		UserSessionIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:          "private",
		NetworkAccessMode:   pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	adminCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID))

	result, err := listGatewaysForOrg(adminCtx, ti)
	require.NoError(t, err)
	require.Len(t, result.MetaMcpServers, 1)
	require.Equal(t, live.ID, result.MetaMcpServers[0].ID)
}

func listGatewaysForOrg(ctx context.Context, ti *testInstance) (*gen.ListMetaMcpServersForOrgResult, error) {
	result, err := ti.service.ListMetaMcpServersForOrg(ctx, &gen.ListMetaMcpServersForOrgPayload{SessionToken: nil})
	if err != nil {
		return nil, fmt.Errorf("list gateways for organization: %w", err)
	}
	return result, nil
}

func inProject(ctx context.Context, projectID uuid.UUID) context.Context {
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	scoped := *authCtx
	scoped.ProjectID = &projectID
	return contextvalues.SetAuthContext(ctx, &scoped)
}
