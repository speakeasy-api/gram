package remotemcp_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
)

func TestListServers_ReadOnOneServerListsItsBackendOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := *authCtx.ProjectID

	readable, err := ti.service.CreateServer(ctx, &gen.CreateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		Name:             nil,
		URL:              "https://readable.example.com/mcp",
		TransportType:    "streamable-http",
	})
	require.NoError(t, err)
	_, err = ti.service.CreateServer(ctx, &gen.CreateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		Name:             nil,
		URL:              "https://other.example.com/mcp",
		TransportType:    "streamable-http",
	})
	require.NoError(t, err)

	fronting, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    uuid.New(),
		ProjectID:             projectID,
		Name:                  pgtype.Text{String: "readable server", Valid: true},
		Slug:                  pgtype.Text{String: "readable-server-" + uuid.NewString(), Valid: true},
		EnvironmentID:         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		RemoteMcpServerID:     uuid.NullUUID{UUID: uuid.MustParse(readable.ID), Valid: true},
		TunneledMcpServerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolsetID:             uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolVariationsGroupID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:            "disabled",
		NetworkAccessMode:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	none, err := ti.service.ListServers(authztest.WithExactGrants(t, ctx), &gen.ListServersPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Empty(t, none.RemoteMcpServers)

	readCtx := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   fronting.ID.String(),
		authz.SelectorKeyProjectID:    projectID.String(),
	}))
	listed, err := ti.service.ListServers(readCtx, &gen.ListServersPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, listed.RemoteMcpServers, 1)
	require.Equal(t, readable.ID, listed.RemoteMcpServers[0].ID)
}

func TestListServers_BlockOnAFrontingServerHidesItsBackend(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := *authCtx.ProjectID

	hidden := createRemoteBackend(t, ctx, ti, "https://hidden.example.com/mcp")
	shared := createRemoteBackend(t, ctx, ti, "https://shared.example.com/mcp")
	unused := createRemoteBackend(t, ctx, ti, "https://unused.example.com/mcp")
	blockedOnHidden := seedServerInFront(t, ctx, ti, projectID, hidden)
	blockedOnShared := seedServerInFront(t, ctx, ti, projectID, shared)
	seedServerInFront(t, ctx, ti, projectID, shared)

	readCtx := authztest.WithExactGrants(t, ctx,
		authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.Selector{
			authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
			authz.SelectorKeyResourceID:   authz.WildcardResource,
			authz.SelectorKeyProjectID:    projectID.String(),
		}),
		authz.NewGrant(authz.ScopeMCPBlockedRead, blockedOnHidden.String()),
		authz.NewGrant(authz.ScopeMCPBlockedRead, blockedOnShared.String()),
	)

	listed, err := ti.service.ListServers(readCtx, &gen.ListServersPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	ids := make([]string, 0, len(listed.RemoteMcpServers))
	for _, server := range listed.RemoteMcpServers {
		ids = append(ids, server.ID)
	}
	// A block on any server using a backend hides it, as it refuses reading it.
	require.ElementsMatch(t, []string{unused}, ids)
}

func createRemoteBackend(t *testing.T, ctx context.Context, ti *testInstance, url string) string {
	t.Helper()

	server, err := ti.service.CreateServer(ctx, &gen.CreateServerPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		Name:             nil,
		URL:              url,
		TransportType:    "streamable-http",
	})
	require.NoError(t, err)
	return server.ID
}

func seedServerInFront(t *testing.T, ctx context.Context, ti *testInstance, projectID uuid.UUID, backendID string) uuid.UUID {
	t.Helper()

	server, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    uuid.New(),
		ProjectID:             projectID,
		Name:                  pgtype.Text{String: "fronting server", Valid: true},
		Slug:                  pgtype.Text{String: "fronting-server-" + uuid.NewString(), Valid: true},
		EnvironmentID:         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		RemoteMcpServerID:     uuid.NullUUID{UUID: uuid.MustParse(backendID), Valid: true},
		TunneledMcpServerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolsetID:             uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolVariationsGroupID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:            "disabled",
		NetworkAccessMode:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	return server.ID
}
