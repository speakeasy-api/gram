package mcpservers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func seedEnvironment(t *testing.T, ctx context.Context, ti *testInstance, slug string) string {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	env, err := environmentsrepo.New(ti.conn).CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           slug,
		Slug:           slug,
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	return env.ID.String()
}

func TestMcpServer_EnvironmentBindingRequiresEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	current := seedEnvironment(t, ctx, ti, "mcp-env-current")
	next := seedEnvironment(t, ctx, ti, "mcp-env-next")
	mcpWrite := authz.NewGrant(authz.ScopeMCPWrite, authz.WildcardResource)

	create := func(ctx context.Context, environmentID string) (*types.McpServer, error) {
		return ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
			Name: "environment bound", EnvironmentID: &environmentID, RemoteMcpServerID: &remoteID,
			Visibility: types.McpServerVisibility("disabled"),
		})
	}
	update := func(ctx context.Context, serverID, environmentID string) (*types.McpServer, error) {
		return ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
			ID: serverID, EnvironmentID: &environmentID, RemoteMcpServerID: &remoteID,
			Visibility: types.McpServerVisibility("disabled"),
		})
	}

	writer := withExactAuthzGrants(t, ctx, ti.conn, mcpWrite)
	_, err := create(writer, current)
	requireOopsCode(t, err, oops.CodeForbidden)

	reader := withExactAuthzGrants(t, ctx, ti.conn, mcpWrite, authz.NewGrant(authz.ScopeEnvironmentRead, current))
	created, err := create(reader, current)
	require.NoError(t, err)

	// Resubmitting the bound environment selects nothing new.
	_, err = update(writer, created.ID, current)
	require.NoError(t, err)

	_, err = update(writer, created.ID, next)
	requireOopsCode(t, err, oops.CodeForbidden)

	// Keeping the bound environment while pointing the server at another
	// backend hands its values to that backend, so it needs the same grant.
	otherRemoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	moveBackend := func(ctx context.Context) (*types.McpServer, error) {
		return ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
			ID: created.ID, EnvironmentID: &current, RemoteMcpServerID: &otherRemoteID,
			Visibility: types.McpServerVisibility("disabled"),
		})
	}
	_, err = moveBackend(writer)
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = moveBackend(reader)
	require.NoError(t, err)
}

func TestCreateMcpServer_CreateOnlyBindsReadableEnvironment(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	environmentID := seedEnvironment(t, ctx, ti, "create-only-env")
	mcpCreate := authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String())

	create := func(ctx context.Context) (*types.McpServer, error) {
		return ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
			Name: "create only", EnvironmentID: &environmentID, RemoteMcpServerID: &remoteID,
			Visibility: types.McpServerVisibility("disabled"),
		})
	}

	_, err := create(signedIn(withExactAuthzGrants(t, ctx, ti.conn, mcpCreate)))
	requireOopsCode(t, err, oops.CodeForbidden)

	created, err := create(signedIn(withExactAuthzGrants(t, ctx, ti.conn, mcpCreate, authz.NewGrant(authz.ScopeEnvironmentRead, environmentID))))
	require.NoError(t, err)
	require.NotNil(t, created.EnvironmentID)
	require.Equal(t, environmentID, *created.EnvironmentID)
}

func asLegacyProducerKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil
	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

func TestMcpServer_EnvironmentBinding_RefusesLegacyProducerKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	otherRemoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	current := seedEnvironment(t, ctx, ti, "legacy-mcp-env-current")
	next := seedEnvironment(t, ctx, ti, "legacy-mcp-env-next")
	legacyCtx := asLegacyProducerKey(t, ctx)

	// Legacy producer key must be refused when creating a server with an environment.
	_, err := ti.service.CreateMcpServer(legacyCtx, &gen.CreateMcpServerPayload{
		Name:              "legacy-env-server",
		EnvironmentID:     &current,
		RemoteMcpServerID: &remoteID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Admin creates the server with current environment.
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:              "admin-env-server",
		EnvironmentID:     &current,
		RemoteMcpServerID: &remoteID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	serverUUID := uuid.MustParse(created.ID)

	// Legacy producer key must be refused when changing the server's environment.
	_, err = ti.service.UpdateMcpServer(legacyCtx, &gen.UpdateMcpServerPayload{
		ID:                created.ID,
		EnvironmentID:     &next,
		RemoteMcpServerID: &remoteID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Legacy producer key must be refused when moving an environment-bound server to another backend.
	_, err = ti.service.UpdateMcpServer(legacyCtx, &gen.UpdateMcpServerPayload{
		ID:                created.ID,
		EnvironmentID:     &current,
		RemoteMcpServerID: &otherRemoteID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Stored server row retains its original environment and backend.
	stored, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{
		ID:        serverUUID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.Equal(t, current, stored.EnvironmentID.UUID.String())
	require.Equal(t, remoteID, stored.RemoteMcpServerID.UUID.String())
}
