package mcpservers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// storeRemoteHeader stores a header on the remote MCP server as the
// management API does: a secret value is encrypted.
func storeRemoteHeader(t *testing.T, ctx context.Context, ti *testInstance, projectID, remoteID uuid.UUID, name, value, fromRequest string, secret bool) {
	t.Helper()
	_, err := remotemcp.NewHeaders(testenv.NewLogger(t), ti.conn, testenv.NewEncryptionClient(t)).CreateServerHeader(ctx, remotemcprepo.CreateServerHeaderParams{
		RemoteMcpServerID:      remoteID,
		ProjectID:              projectID,
		Name:                   name,
		Description:            conv.PtrToPGText(nil),
		IsRequired:             false,
		IsSecret:               secret,
		Value:                  conv.PtrToPGTextEmpty(&value),
		ValueFromRequestHeader: conv.PtrToPGTextEmpty(&fromRequest),
	})
	require.NoError(t, err)
}

func createRemoteServer(ctx context.Context, ti *testInstance, remoteID uuid.UUID, visibility string) (*types.McpServer, error) {
	//nolint:wrapcheck // tests inspect the handler's own error
	return ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:              "remote " + uuid.NewString()[:8],
		RemoteMcpServerID: conv.PtrEmpty(remoteID.String()),
		Visibility:        types.McpServerVisibility(visibility),
	})
}

// A new organization blocks by default: a server over a remote MCP server
// that sends a stored secret header cannot be created as public. Allowing it
// in the organization lets the same request through.
func TestPublicSecrets_CreatePublicRemoteServerRefusedUntilAllowed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)

	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, projectID)
	storeRemoteHeader(t, ctx, ti, projectID, remoteID, "X-Api-Key", "not-a-real-secret", "", true)

	_, err := createRemoteServer(ctx, ti, remoteID, "public")
	requirePublicSecretRefusal(t, err, "X-Api-Key")

	allowPublicSecretServers(t, ctx, ti.conn, orgID)
	created, err := createRemoteServer(ctx, ti, remoteID, "public")
	require.NoError(t, err)
	require.Equal(t, "public", string(created.Visibility))
}

// Making an existing remote-backed server public is refused while it sends a
// fixed Authorization header. Staying private is not affected.
func TestPublicSecrets_UpdateRemoteServerToPublicRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	_, projectID := summaryAuth(t, ctx)

	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, projectID)
	storeRemoteHeader(t, ctx, ti, projectID, remoteID, "Authorization", "Bearer not-a-real-token", "", false)
	created, err := createRemoteServer(ctx, ti, remoteID, "disabled")
	require.NoError(t, err)

	update := func(visibility string) error {
		_, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
			ID: created.ID, RemoteMcpServerID: conv.PtrEmpty(remoteID.String()), Visibility: types.McpServerVisibility(visibility),
		})
		return err //nolint:wrapcheck // test helper
	}
	require.NoError(t, update("private"))
	requirePublicSecretRefusal(t, update("public"), "Authorization")
}

// Only a header that sends a credential the organization stored blocks
// publishing. A plain header, and a header whose value the caller supplies,
// do not.
func TestPublicSecrets_RemoteHeadersWithoutStoredCredentialPublish(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	_, projectID := summaryAuth(t, ctx)

	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, projectID)
	storeRemoteHeader(t, ctx, ti, projectID, remoteID, "X-Region", "eu", "", false)
	storeRemoteHeader(t, ctx, ti, projectID, remoteID, "X-Api-Key", "", "X-Caller-Key", true)

	names, err := publicsecrets.RemoteSecretNames(ctx, ti.conn, projectID, remoteID)
	require.NoError(t, err)
	require.Empty(t, names)

	created, err := createRemoteServer(ctx, ti, remoteID, "public")
	require.NoError(t, err)
	require.Equal(t, "public", string(created.Visibility))
}
