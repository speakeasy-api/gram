package remotemcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestCreateServerHeader_ManageOnTheServerInFrontIsEnough(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, *authCtx.ProjectID, backend.ID)

	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))
	_, err := ti.service.CreateServerHeader(manageIt, newCreateServerHeaderPayload(backend.ID, "X-Team", func(p *gen.CreateServerHeaderPayload) {
		p.Value = new("platform")
	}))
	require.NoError(t, err)
}

func TestCreateServerHeader_ManageOnAnotherServerIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	backend := createTestServer(t, ctx, ti)
	seedServerInFront(t, ctx, ti, *authCtx.ProjectID, backend.ID)
	other := createTestServer(t, ctx, ti)
	otherFronting := seedServerInFront(t, ctx, ti, *authCtx.ProjectID, other.ID)

	manageOther := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, otherFronting.String()))
	_, err := ti.service.CreateServerHeader(manageOther, newCreateServerHeaderPayload(backend.ID, "X-Team", func(p *gen.CreateServerHeaderPayload) {
		p.Value = new("platform")
	}))
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestCreateServerHeader_SharedBackendNeedsManageOnEveryServerInFront(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	backend := createTestServer(t, ctx, ti)
	mine := seedServerInFront(t, ctx, ti, *authCtx.ProjectID, backend.ID)
	seedServerInFront(t, ctx, ti, *authCtx.ProjectID, backend.ID)

	manageOne := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mine.String()))
	_, err := ti.service.CreateServerHeader(manageOne, newCreateServerHeaderPayload(backend.ID, "X-Team", func(p *gen.CreateServerHeaderPayload) {
		p.Value = new("platform")
	}))
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestCreateServerHeader_UnusedBackendNeedsManageOnEveryServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	backend := createTestServer(t, ctx, ti)

	createOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()))
	_, err := ti.service.CreateServerHeader(createOnly, newCreateServerHeaderPayload(backend.ID, "X-Team", func(p *gen.CreateServerHeaderPayload) {
		p.Value = new("platform")
	}))
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}
