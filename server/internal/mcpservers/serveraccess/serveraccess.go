// Package serveraccess answers which MCP servers, and which backends behind
// them, a caller may read. Role grants can name single servers, so a check on
// the whole project's servers refuses callers who can read some of them.
package serveraccess

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// ResourceID is the id role grants name for an MCP server: its backing toolset
// when it has one, else its own id. The serving path checks the same id.
func ResourceID(serverID uuid.UUID, toolsetID uuid.NullUUID) authz.MCPServerID {
	if toolsetID.Valid {
		return authz.MCPServerIDOf(toolsetID.UUID)
	}
	return authz.MCPServerIDOf(serverID)
}

// ReadCheck is the read check for one MCP server.
func ReadCheck(projectID uuid.UUID, serverID uuid.UUID, toolsetID uuid.NullUUID) authz.Check {
	return authz.MCPServer(ResourceID(serverID, toolsetID), authz.ProjectIDOf(projectID)).Read()
}

// FilterReadableBackends keeps the backends (remote, tunneled or unproxied) a
// caller may read, with the same rule as reading one: a backend an MCP server
// uses is readable when the caller can read one of those servers and no block
// names any of them. A backend no server uses needs read on every server in
// the project. Load items before calling this, so a backend created together
// with its server is never mistaken for an unused one.
func FilterReadableBackends[T any](
	ctx context.Context,
	logger *slog.Logger,
	db repo.DBTX,
	engine *authz.Engine,
	projectID uuid.UUID,
	items []T,
	idOf func(T) uuid.UUID,
	backendOf func(repo.McpServer) uuid.NullUUID,
) ([]T, error) {
	if len(items) == 0 {
		return items, nil
	}
	servers, err := repo.New(db).ListMCPServersByProjectID(ctx, repo.ListMCPServersByProjectIDParams{
		ProjectID:            projectID,
		RemoteMcpServerID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TunneledMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolsetID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list mcp servers").LogError(ctx, logger)
	}
	frontedBy := make(map[uuid.UUID][]authz.Check)
	for _, server := range servers {
		if backend := backendOf(server); backend.Valid {
			frontedBy[backend.UUID] = append(frontedBy[backend.UUID], ReadCheck(projectID, server.ID, server.ToolsetID))
		}
	}

	checks := make([]authz.Check, len(items))
	for i, item := range items {
		checks[i] = BackendReadCheck(projectID, frontedBy[idOf(item)])
	}
	decisions, err := engine.Decide(ctx, checks...)
	if err != nil {
		return nil, err
	}
	readable := make([]T, 0, len(items))
	for i, item := range items {
		if decisions.Each[i].Allowed {
			readable = append(readable, item)
		}
	}
	return readable, nil
}

// BackendReadCheck is the read check for one backend, given the read checks of
// the MCP servers that use it.
func BackendReadCheck(projectID uuid.UUID, fronting []authz.Check) authz.Check {
	if len(fronting) == 0 {
		return authz.MCPServers(authz.ProjectIDOf(projectID)).Read()
	}
	return authz.Either(fronting...)
}

// RemoteBackendWriteChecks are the write checks for one remote backend, all of
// which must pass: Manage on every MCP server in front of it, since a change to
// the backend reaches each of them, or Manage on every server in the project
// when none uses it yet.
func RemoteBackendWriteChecks(ctx context.Context, db repo.DBTX, projectID uuid.UUID, remoteID uuid.UUID) ([]authz.Check, error) {
	none := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	servers, err := repo.New(db).ListMCPServersByProjectID(ctx, repo.ListMCPServersByProjectIDParams{
		ProjectID:            projectID,
		RemoteMcpServerID:    uuid.NullUUID{UUID: remoteID, Valid: true},
		TunneledMcpServerID:  none,
		ToolsetID:            none,
		UnproxiedMcpServerID: none,
	})
	if err != nil {
		return nil, fmt.Errorf("list mcp servers in front of remote backend: %w", err)
	}
	if len(servers) == 0 {
		return []authz.Check{authz.MCPServers(authz.ProjectIDOf(projectID)).Write()}, nil
	}
	fronting := make([]authz.Check, len(servers))
	for i, server := range servers {
		fronting[i] = authz.MCPServer(ResourceID(server.ID, server.ToolsetID), authz.ProjectIDOf(projectID)).Write()
	}
	return fronting, nil
}
