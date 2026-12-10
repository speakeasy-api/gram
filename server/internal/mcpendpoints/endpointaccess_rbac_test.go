package mcpendpoints_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_endpoints"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestServerManagerCanReadChangeAndDeleteItsServersAddress(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	server := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	endpoint := createEndpointReturning(t, ctx, ti, server, "mine")
	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, server.String()), authz.NewGrant(authz.ScopeMCPRead, server.String()))

	got, err := ti.service.GetMcpEndpoint(manageIt, getEndpointByID(endpoint.ID))
	require.NoError(t, err)
	require.Equal(t, endpoint.ID, got.ID)

	slug := types.McpEndpointSlug(authCtx.OrganizationSlug + "-renamed-" + uuid.NewString()[:6])
	updated, err := ti.service.UpdateMcpEndpoint(manageIt, &gen.UpdateMcpEndpointPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               endpoint.ID,
		CustomDomainID:   nil,
		McpServerID:      new(server.String()),
		MetaMcpServerID:  nil,
		Slug:             slug,
	})
	require.NoError(t, err)
	require.Equal(t, slug, updated.Slug)

	require.NoError(t, ti.service.DeleteMcpEndpoint(manageIt, deleteEndpointByID(endpoint.ID)))
}

func TestServerManagerCannotTouchAnotherServersAddress(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	mine := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	theirs := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	endpoint := createEndpointReturning(t, ctx, ti, theirs, "theirs")
	manageMine := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mine.String()), authz.NewGrant(authz.ScopeMCPRead, mine.String()))

	_, err := ti.service.GetMcpEndpoint(manageMine, getEndpointByID(endpoint.ID))
	requireOopsCode(t, err, oops.CodeForbidden)

	requireOopsCode(t, ti.service.DeleteMcpEndpoint(manageMine, deleteEndpointByID(endpoint.ID)), oops.CodeForbidden)

	_, err = ti.service.UpdateMcpEndpoint(manageMine, &gen.UpdateMcpEndpointPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               endpoint.ID,
		CustomDomainID:   nil,
		McpServerID:      new(mine.String()),
		MetaMcpServerID:  nil,
		Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-moved-" + uuid.NewString()[:6]),
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestServerManagerCannotMoveItsAddressToAnotherServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	mine := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	theirs := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	endpoint := createEndpointReturning(t, ctx, ti, mine, "mine")
	manageMine := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mine.String()))

	_, err := ti.service.UpdateMcpEndpoint(manageMine, &gen.UpdateMcpEndpointPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               endpoint.ID,
		CustomDomainID:   nil,
		McpServerID:      new(theirs.String()),
		MetaMcpServerID:  nil,
		Slug:             endpoint.Slug,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestUnknownAddressIsRefusedRatherThanNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	mine := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	manageMine := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mine.String()), authz.NewGrant(authz.ScopeMCPRead, mine.String()))

	_, err := ti.service.GetMcpEndpoint(manageMine, getEndpointByID(uuid.NewString()))
	requireOopsCode(t, err, oops.CodeForbidden)
	requireOopsCode(t, ti.service.DeleteMcpEndpoint(manageMine, deleteEndpointByID(uuid.NewString())), oops.CodeForbidden)
}

func createEndpointReturning(t *testing.T, ctx context.Context, ti *testInstance, serverID uuid.UUID, suffix string) *types.McpEndpoint {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	created, err := ti.service.CreateMcpEndpoint(ctx, &gen.CreateMcpEndpointPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		CustomDomainID:   nil,
		McpServerID:      new(serverID.String()),
		MetaMcpServerID:  nil,
		Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-" + suffix + "-" + uuid.NewString()[:6]),
	})
	require.NoError(t, err)
	return created
}

func getEndpointByID(id string) *gen.GetMcpEndpointPayload {
	return &gen.GetMcpEndpointPayload{ID: &id, CustomDomainID: nil, Slug: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}
}

func deleteEndpointByID(id string) *gen.DeleteMcpEndpointPayload {
	return &gen.DeleteMcpEndpointPayload{ID: id, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}
}

func TestBlockOnAServerRefusesAnAllServersManagerOnItsAddress(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	server := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	endpoint := createEndpointReturning(t, ctx, ti, server, "blocked")
	blockedHere := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource),
		authz.NewGrant(authz.ScopeMCPWrite, authz.WildcardResource),
		authz.NewGrant(authz.ScopeMCPBlockedWrite, server.String()),
	)

	_, err := ti.service.UpdateMcpEndpoint(blockedHere, &gen.UpdateMcpEndpointPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               endpoint.ID,
		CustomDomainID:   nil,
		McpServerID:      new(server.String()),
		MetaMcpServerID:  nil,
		Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-renamed-" + uuid.NewString()[:6]),
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	requireOopsCode(t, ti.service.DeleteMcpEndpoint(blockedHere, deleteEndpointByID(endpoint.ID)), oops.CodeForbidden)
}
