package remotemcp_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
)

func TestDeleteServer_SourceLeftByDeletedServersNeedsManageOnEveryServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	deleteServerInFront(t, ctx, ti, fronting)

	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))
	requireForbidden(t, ti.service.DeleteServer(manageIt, deleteServerByID(backend.ID)))

	manageAll := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeMCPWrite, authz.ProjectServersSelector(projectIDOf(t, ctx).String())))
	require.NoError(t, ti.service.DeleteServer(manageAll, deleteServerByID(backend.ID)))
}

func TestDeleteServer_SourceStillInUseByAnotherServerIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	mine := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	deleteServerInFront(t, ctx, ti, mine)

	manageMine := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mine.String()))
	requireForbidden(t, ti.service.DeleteServer(manageMine, deleteServerByID(backend.ID)))
}

func TestDeleteServer_ManageOnOneOfTwoLiveServersIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	mine := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)

	manageMine := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mine.String()))
	requireForbidden(t, ti.service.DeleteServer(manageMine, deleteServerByID(backend.ID)))
}

func TestDeleteServer_SourceNoServerEverUsedNeedsManageOnEveryServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	other := createTestServer(t, ctx, ti)
	otherFronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), other.ID)

	manageOther := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, otherFronting.String()))
	requireForbidden(t, ti.service.DeleteServer(manageOther, deleteServerByID(backend.ID)))
}

func deleteServerByID(id string) *gen.DeleteServerPayload {
	return &gen.DeleteServerPayload{ID: id, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}
}

func deleteServerInFront(t *testing.T, ctx context.Context, ti *testInstance, serverID uuid.UUID) {
	t.Helper()

	_, err := mcpserversrepo.New(ti.conn).DeleteMCPServer(ctx, mcpserversrepo.DeleteMCPServerParams{ID: serverID, ProjectID: projectIDOf(t, ctx)})
	require.NoError(t, err)
}
