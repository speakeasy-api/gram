package tunneledmcp

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/tunneled_mcp"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
)

func TestListAndGetServersAllowProjectScopedMCPReadGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthContext(t, ctx)
	server := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)

	unreadable, err := ti.service.ListServers(authztest.WithExactGrants(t, ctx), &gen.ListServersPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Empty(t, unreadable.TunneledMcpServers)

	readCtx := authztest.WithExactGrants(t, ctx, projectScopedMCPGrant(authz.ScopeMCPRead, *authCtx.ProjectID))
	listResult, err := ti.service.ListServers(readCtx, &gen.ListServersPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, listResult.TunneledMcpServers, 1)
	require.Equal(t, server.ID.String(), listResult.TunneledMcpServers[0].ID)

	getResult, err := ti.service.GetServer(readCtx, &gen.GetServerPayload{
		ID:               server.ID.String(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, server.ID.String(), getResult.ID)
}

func TestCreateServerAllowsProjectScopedMCPWriteGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthContext(t, ctx)

	_, err := ti.service.CreateServer(authztest.WithExactGrants(t, ctx), &gen.CreateServerPayload{
		SessionToken:       nil,
		ApikeyToken:        nil,
		ProjectSlugInput:   nil,
		Name:               "created",
		ResourceIdentifier: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	writeCtx := authztest.WithExactGrants(t, ctx, projectScopedMCPGrant(authz.ScopeMCPWrite, *authCtx.ProjectID))
	result, err := ti.service.CreateServer(writeCtx, &gen.CreateServerPayload{
		SessionToken:       nil,
		ApikeyToken:        nil,
		ProjectSlugInput:   nil,
		Name:               "created",
		ResourceIdentifier: nil,
	})
	require.NoError(t, err)
	require.NotNil(t, result.Server)
	require.NotEmpty(t, result.TunnelKey)
	require.Equal(t, "created", result.Server.Name)
}

func TestMutatingServerMethodsAllowProjectScopedMCPWriteGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthContext(t, ctx)
	server := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)

	_, err := ti.service.UpdateServer(authztest.WithExactGrants(t, ctx), &gen.UpdateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               server.ID.String(),
		Name:             new("renamed"),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	writeCtx := authztest.WithExactGrants(t, ctx, projectScopedMCPGrant(authz.ScopeMCPWrite, *authCtx.ProjectID))
	updated, err := ti.service.UpdateServer(writeCtx, &gen.UpdateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               server.ID.String(),
		Name:             new("renamed"),
	})
	require.NoError(t, err)
	require.Equal(t, "renamed", updated.Name)

	// Omitting name is fine (tri-state), but a provided blank one is not.
	_, err = ti.service.UpdateServer(writeCtx, &gen.UpdateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               server.ID.String(),
		Name:             new("   "),
	})
	requireOopsCode(t, err, oops.CodeBadRequest)

	// An update carrying no fields at all is rejected, not a silent no-op.
	_, err = ti.service.UpdateServer(writeCtx, &gen.UpdateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               server.ID.String(),
	})
	requireOopsCode(t, err, oops.CodeBadRequest)

	rotated, err := ti.service.RotateServerKey(writeCtx, &gen.RotateServerKeyPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               server.ID.String(),
	})
	require.NoError(t, err)
	require.NotNil(t, rotated.Server)
	require.NotEmpty(t, rotated.TunnelKey)

	require.NoError(t, ti.service.DeleteServer(writeCtx, &gen.DeleteServerPayload{
		ID:               server.ID.String(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	}))
}

func seedTunneledMcpServer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID) repo.TunneledMcpServer {
	t.Helper()

	server, err := repo.New(conn).CreateServer(ctx, repo.CreateServerParams{
		ID:        uuid.New(),
		ProjectID: projectID,
		Name:      "tunnel-" + uuid.NewString(),
		KeyHash:   "hash-" + uuid.NewString(),
		KeyPrefix: "gram_test_" + uuid.NewString()[:8],
	})
	require.NoError(t, err)
	return server
}

func TestReadOnAServerUsingTheTunnelShowsTheTunnel(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthContext(t, ctx)
	tunnel := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	fronting := seedMcpServerUsingTunnel(t, ctx, ti.conn, *authCtx.ProjectID, tunnel.ID)
	otherTunnel := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)

	readCtx := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   fronting.String(),
		authz.SelectorKeyProjectID:    authCtx.ProjectID.String(),
	}))

	got, err := ti.service.GetServer(readCtx, &gen.GetServerPayload{
		ID:               tunnel.ID.String(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, tunnel.ID.String(), got.ID)

	_, err = ti.service.ListServerConnections(readCtx, &gen.ListServerConnectionsPayload{
		ID:               tunnel.ID.String(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	_, err = ti.service.GetServerMetrics(readCtx, &gen.GetServerMetricsPayload{ID: tunnel.ID.String(), Window: "hour"})
	require.NoError(t, err)

	_, err = ti.service.GetServerMetrics(readCtx, &gen.GetServerMetricsPayload{ID: otherTunnel.ID.String(), Window: "hour"})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.GetServer(readCtx, &gen.GetServerPayload{
		ID:               otherTunnel.ID.String(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	listed, err := ti.service.ListServers(readCtx, &gen.ListServersPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, listed.TunneledMcpServers, 1)
	require.Equal(t, tunnel.ID.String(), listed.TunneledMcpServers[0].ID)
}

func seedMcpServerUsingTunnel(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, tunnelID uuid.UUID) uuid.UUID {
	t.Helper()

	server, err := mcpserversrepo.New(conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    uuid.New(),
		ProjectID:             projectID,
		Name:                  pgtype.Text{String: "tunneled server", Valid: true},
		Slug:                  pgtype.Text{String: "tunneled-server-" + uuid.NewString(), Valid: true},
		EnvironmentID:         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		RemoteMcpServerID:     uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TunneledMcpServerID:   uuid.NullUUID{UUID: tunnelID, Valid: true},
		ToolsetID:             uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolVariationsGroupID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:            "disabled",
		NetworkAccessMode:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	return server.ID
}

func TestTunnelReadsHonourABlockOnAServerUsingTheTunnel(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthContext(t, ctx)
	projectID := *authCtx.ProjectID

	blockedOnly := seedTunneledMcpServer(t, ctx, ti.conn, projectID)
	blocked := seedMcpServerUsingTunnel(t, ctx, ti.conn, projectID, blockedOnly.ID)
	shared := seedTunneledMcpServer(t, ctx, ti.conn, projectID)
	blockedOnShared := seedMcpServerUsingTunnel(t, ctx, ti.conn, projectID, shared.ID)
	seedMcpServerUsingTunnel(t, ctx, ti.conn, projectID, shared.ID)
	unused := seedTunneledMcpServer(t, ctx, ti.conn, projectID)

	readCtx := authztest.WithExactGrants(t, ctx,
		projectScopedMCPGrant(authz.ScopeMCPRead, projectID),
		authz.NewGrant(authz.ScopeMCPBlockedRead, blocked.String()),
		authz.NewGrant(authz.ScopeMCPBlockedRead, blockedOnShared.String()),
	)

	// A block on any server in front of a tunnel refuses reading it, even when
	// another server in front of it is readable.
	for _, tunnel := range []repo.TunneledMcpServer{blockedOnly, shared} {
		_, err := ti.service.GetServer(readCtx, &gen.GetServerPayload{
			ID:               tunnel.ID.String(),
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
		})
		requireOopsCode(t, err, oops.CodeForbidden)

		_, err = ti.service.ListServerConnections(readCtx, &gen.ListServerConnectionsPayload{
			ID:               tunnel.ID.String(),
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
		})
		requireOopsCode(t, err, oops.CodeForbidden)
	}

	got, err := ti.service.GetServer(readCtx, &gen.GetServerPayload{
		ID:               unused.ID.String(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, unused.ID.String(), got.ID)

	// The list applies the same rule, so it never shows a tunnel the caller
	// cannot open.
	listed, err := ti.service.ListServers(readCtx, &gen.ListServersPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	ids := make([]string, 0, len(listed.TunneledMcpServers))
	for _, server := range listed.TunneledMcpServers {
		ids = append(ids, server.ID)
	}
	require.ElementsMatch(t, []string{unused.ID.String()}, ids)
}

func TestManagerOfTheServerUsingTheTunnelCanChangeIt(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthContext(t, ctx)
	tunnel := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	fronting := seedMcpServerUsingTunnel(t, ctx, ti.conn, *authCtx.ProjectID, tunnel.ID)
	manageIt := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, fronting.String()))

	renamed, err := ti.service.UpdateServer(manageIt, &gen.UpdateServerPayload{
		SessionToken:       nil,
		ApikeyToken:        nil,
		ProjectSlugInput:   nil,
		ID:                 tunnel.ID.String(),
		Name:               new("renamed"),
		ResourceIdentifier: new("https://mcp.example.com/mcp"),
	})
	require.NoError(t, err)
	require.Equal(t, "renamed", renamed.Name)

	rotated, err := ti.service.RotateServerKey(manageIt, &gen.RotateServerKeyPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               tunnel.ID.String(),
	})
	require.NoError(t, err)
	require.NotEmpty(t, rotated.TunnelKey)

	_, err = ti.service.RotateServerKey(authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, uuid.NewString())), &gen.RotateServerKeyPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               tunnel.ID.String(),
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestManagerOfOneOfTwoServersUsingTheTunnelCannotChangeIt(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthContext(t, ctx)
	tunnel := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	mine := seedMcpServerUsingTunnel(t, ctx, ti.conn, *authCtx.ProjectID, tunnel.ID)
	seedMcpServerUsingTunnel(t, ctx, ti.conn, *authCtx.ProjectID, tunnel.ID)
	manageMine := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, mine.String()))

	_, err := ti.service.UpdateServer(manageMine, &gen.UpdateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               tunnel.ID.String(),
		AllowPublic:      new(true),
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	err = ti.service.DeleteServer(manageMine, &gen.DeleteServerPayload{
		ID:               tunnel.ID.String(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestBlockOnAServerUsingTheTunnelRefusesAnAllServersManager(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthContext(t, ctx)
	tunnel := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	blocked := seedMcpServerUsingTunnel(t, ctx, ti.conn, *authCtx.ProjectID, tunnel.ID)
	blockedOnOne := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeMCPWrite, authz.WildcardResource),
		authz.NewGrant(authz.ScopeMCPBlockedWrite, blocked.String()),
	)

	_, err := ti.service.RotateServerKey(blockedOnOne, &gen.RotateServerKeyPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               tunnel.ID.String(),
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}
