package remotemcp_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

func TestDiscoverProtectedResourceMetadata_ManageOnTheServerInFrontIsEnough(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestServiceForProbe(t)
	upstream := oauthtest.LaunchProtectedResourceServer(t, oauthtest.ProtectedResourceServerOpts{
		Metadata:   nil,
		StatusCode: 0,
		Body:       nil,
	})
	backend := seedRemoteMcpServerWithURL(t, ctx, ti, upstream.URL)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID.String())

	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))
	_, err := ti.service.DiscoverProtectedResourceMetadata(manageIt, &gen.DiscoverProtectedResourceMetadataPayload{
		RemoteMcpServerID: backend.ID.String(),
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
	})
	require.NoError(t, err)
}

func TestDiscoverProtectedResourceMetadata_ManageOnAnotherServerIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestServiceForProbe(t)
	backend := seedRemoteMcpServerWithURL(t, ctx, ti, "https://mcp.example.com/mcp")
	seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID.String())
	other := seedRemoteMcpServerWithURL(t, ctx, ti, "https://other.example.com/mcp")
	otherFronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), other.ID.String())

	manageOther := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, otherFronting.String()))
	_, err := ti.service.DiscoverProtectedResourceMetadata(manageOther, &gen.DiscoverProtectedResourceMetadataPayload{
		RemoteMcpServerID: backend.ID.String(),
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
	})
	requireForbidden(t, err)
}

func TestListServerHeaders_ViewOnTheServerInFrontIsEnough(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	addHeader(t, ctx, ti, backend.ID, "X-Team")

	viewIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, fronting.String()))
	out, err := ti.service.ListServerHeaders(viewIt, &gen.ListServerHeadersPayload{
		RemoteMcpServerID: backend.ID,
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
	})
	require.NoError(t, err)
	require.Len(t, out.Headers, 1)
}

func TestListServerHeaders_ViewOnAnotherServerIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	other := createTestServer(t, ctx, ti)
	otherFronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), other.ID)

	viewOther := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, otherFronting.String()))
	_, err := ti.service.ListServerHeaders(viewOther, &gen.ListServerHeadersPayload{
		RemoteMcpServerID: backend.ID,
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
	})
	requireForbidden(t, err)
}

func TestGetServerHeader_ViewOnTheServerInFrontIsEnough(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	header := addHeader(t, ctx, ti, backend.ID, "X-Team")

	viewIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, fronting.String()))
	_, err := ti.service.GetServerHeader(viewIt, &gen.GetServerHeaderPayload{
		ID:               header.ID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestUpdateServerHeader_ManageOnTheServerInFrontIsEnough(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	header := addHeader(t, ctx, ti, backend.ID, "X-Team")

	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))
	_, err := ti.service.UpdateServerHeader(manageIt, &gen.UpdateServerHeaderPayload{
		SessionToken:           nil,
		ApikeyToken:            nil,
		ProjectSlugInput:       nil,
		ID:                     header.ID,
		Name:                   "X-Team",
		Description:            nil,
		IsRequired:             nil,
		IsSecret:               nil,
		Value:                  new("data"),
		ValueFromRequestHeader: nil,
	})
	require.NoError(t, err)
}

func TestUpdateServerHeader_SharedBackendNeedsManageOnEveryServerInFront(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	mine := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	header := addHeader(t, ctx, ti, backend.ID, "X-Team")

	manageOne := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mine.String()))
	_, err := ti.service.UpdateServerHeader(manageOne, &gen.UpdateServerHeaderPayload{
		SessionToken:           nil,
		ApikeyToken:            nil,
		ProjectSlugInput:       nil,
		ID:                     header.ID,
		Name:                   "X-Team",
		Description:            nil,
		IsRequired:             nil,
		IsSecret:               nil,
		Value:                  new("data"),
		ValueFromRequestHeader: nil,
	})
	requireForbidden(t, err)
}

func TestDeleteServerHeader_ManageOnTheServerInFrontIsEnough(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	header := addHeader(t, ctx, ti, backend.ID, "X-Team")

	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))
	err := ti.service.DeleteServerHeader(manageIt, &gen.DeleteServerHeaderPayload{
		ID:               header.ID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestDeleteServerHeader_UnknownHeaderIsRefusedWithoutManageOnEveryServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)

	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))
	err := ti.service.DeleteServerHeader(manageIt, &gen.DeleteServerHeaderPayload{
		ID:               uuid.NewString(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireForbidden(t, err)
}

func TestUpdateServer_ManageOnTheServerInFrontIsEnough(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)

	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))
	_, err := ti.service.UpdateServer(manageIt, &gen.UpdateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               backend.ID,
		Name:             new("Renamed"),
		URL:              nil,
		TransportType:    nil,
	})
	require.NoError(t, err)
}

func TestUpdateServer_ManageOnAnotherServerIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	other := createTestServer(t, ctx, ti)
	otherFronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), other.ID)

	manageOther := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, otherFronting.String()))
	_, err := ti.service.UpdateServer(manageOther, &gen.UpdateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               backend.ID,
		Name:             new("Renamed"),
		URL:              nil,
		TransportType:    nil,
	})
	requireForbidden(t, err)
}

func projectIDOf(t *testing.T, ctx context.Context) uuid.UUID {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	return *authCtx.ProjectID
}

func addHeader(t *testing.T, ctx context.Context, ti *testInstance, backendID string, name string) *types.RemoteMcpServerHeader {
	t.Helper()

	header, err := ti.service.CreateServerHeader(ctx, newCreateServerHeaderPayload(backendID, name, func(p *gen.CreateServerHeaderPayload) {
		p.Value = new("platform")
	}))
	require.NoError(t, err)
	return header
}

func requireForbidden(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestDiscoverProtectedResourceMetadata_SharedURLIsNotRecordedWithoutManagingEveryServerOnIt(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestServiceForProbe(t)
	upstream := oauthtest.LaunchProtectedResourceServer(t, oauthtest.ProtectedResourceServerOpts{
		Metadata:   nil,
		StatusCode: 0,
		Body:       nil,
	})
	mine := seedRemoteMcpServerWithURL(t, ctx, ti, upstream.URL)
	mineFronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), mine.ID.String())
	theirs := seedRemoteMcpServerWithURL(t, ctx, ti, upstream.URL)
	seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), theirs.ID.String())

	manageMine := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mineFronting.String()))
	out, err := ti.service.DiscoverProtectedResourceMetadata(manageMine, &gen.DiscoverProtectedResourceMetadataPayload{
		RemoteMcpServerID: mine.ID.String(),
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
	})
	require.NoError(t, err)
	require.False(t, out.Available)

	_, err = repo.New(ti.conn).GetRemoteProtectedResource(ctx, repo.GetRemoteProtectedResourceParams{
		ProjectID:          projectIDOf(t, ctx),
		ResourceIdentifier: upstream.URL,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestDiscoverProtectedResourceMetadata_SharedURLIsRecordedWhenManagingEveryServerOnIt(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestServiceForProbe(t)
	upstream := oauthtest.LaunchProtectedResourceServer(t, oauthtest.ProtectedResourceServerOpts{
		Metadata:   nil,
		StatusCode: 0,
		Body:       nil,
	})
	mine := seedRemoteMcpServerWithURL(t, ctx, ti, upstream.URL)
	mineFronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), mine.ID.String())
	other := seedRemoteMcpServerWithURL(t, ctx, ti, upstream.URL)
	otherFronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), other.ID.String())

	manageBoth := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeMCPWrite, mineFronting.String()),
		authz.NewGrant(authz.ScopeMCPWrite, otherFronting.String()),
	)
	_, err := ti.service.DiscoverProtectedResourceMetadata(manageBoth, &gen.DiscoverProtectedResourceMetadataPayload{
		RemoteMcpServerID: mine.ID.String(),
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
	})
	require.NoError(t, err)

	_, err = repo.New(ti.conn).GetRemoteProtectedResource(ctx, repo.GetRemoteProtectedResourceParams{
		ProjectID:          projectIDOf(t, ctx),
		ResourceIdentifier: upstream.URL,
	})
	require.NoError(t, err)
}

func TestUpdateServer_ManageOnTheServerInFrontCanMoveTheURL(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)

	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))
	out, err := ti.service.UpdateServer(manageIt, &gen.UpdateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               backend.ID,
		Name:             nil,
		URL:              new("https://mcp-v2.example.com"),
		TransportType:    nil,
	})
	require.NoError(t, err)
	require.Equal(t, "https://mcp-v2.example.com", out.URL)
}

func TestGetServer_ViewOnTheServerInFrontIsEnough(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)

	viewIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, fronting.String()))
	out, err := ti.service.GetServer(viewIt, &gen.GetServerPayload{
		ID:               new(backend.ID),
		Slug:             nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, backend.ID, out.ID)
}

func TestGetServer_ViewOnAnotherServerIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)
	other := createTestServer(t, ctx, ti)
	otherFronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), other.ID)

	viewOther := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, otherFronting.String()))
	_, err := ti.service.GetServer(viewOther, &gen.GetServerPayload{
		ID:               new(backend.ID),
		Slug:             nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireForbidden(t, err)
}

func TestGetServer_UnknownServerIsRefusedWithoutViewOnEveryServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	fronting := seedServerInFront(t, ctx, ti, projectIDOf(t, ctx), backend.ID)

	viewIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, fronting.String()))
	_, err := ti.service.GetServer(viewIt, &gen.GetServerPayload{
		ID:               new(uuid.NewString()),
		Slug:             nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireForbidden(t, err)
}

func TestGetServer_ProjectWideViewStillReadsABackendWithAServerInFront(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	backend := createTestServer(t, ctx, ti)
	projectID := projectIDOf(t, ctx)
	seedServerInFront(t, ctx, ti, projectID, backend.ID)

	viewProject := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.ProjectServersSelector(projectID.String())))
	out, err := ti.service.GetServer(viewProject, &gen.GetServerPayload{
		ID:               new(backend.ID),
		Slug:             nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, backend.ID, out.ID)

	headers, err := ti.service.ListServerHeaders(viewProject, &gen.ListServerHeadersPayload{
		RemoteMcpServerID: backend.ID,
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
	})
	require.NoError(t, err)
	require.Empty(t, headers.Headers)
}
