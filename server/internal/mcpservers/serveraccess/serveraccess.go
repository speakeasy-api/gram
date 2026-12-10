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

// Backend is one remote, tunneled or unproxied backend in a project, which MCP
// servers can sit in front of.
type Backend struct {
	projectID uuid.UUID
	remote    uuid.NullUUID
	tunneled  uuid.NullUUID
	unproxied uuid.NullUUID
}

// RemoteBackend names a remote backend.
func RemoteBackend(projectID, id uuid.UUID) Backend {
	return Backend{projectID: projectID, remote: uuid.NullUUID{UUID: id, Valid: true}, tunneled: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, unproxied: uuid.NullUUID{UUID: uuid.Nil, Valid: false}}
}

// TunneledBackend names a tunneled backend.
func TunneledBackend(projectID, id uuid.UUID) Backend {
	return Backend{projectID: projectID, remote: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, tunneled: uuid.NullUUID{UUID: id, Valid: true}, unproxied: uuid.NullUUID{UUID: uuid.Nil, Valid: false}}
}

// UnproxiedBackend names an unproxied backend.
func UnproxiedBackend(projectID, id uuid.UUID) Backend {
	return Backend{projectID: projectID, remote: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, tunneled: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, unproxied: uuid.NullUUID{UUID: id, Valid: true}}
}

// ReadCheck is the read check for the backend: read on one of the MCP servers
// in front of it, the rule FilterReadableBackends lists by. A backend no server
// uses needs read on every server in the project.
func (backend Backend) ReadCheck(ctx context.Context, db repo.DBTX) (authz.Check, error) {
	servers, err := backend.serversInFront(ctx, db)
	if err != nil {
		return authz.Check{}, err
	}
	fronting := make([]authz.Check, len(servers))
	for i, server := range servers {
		fronting[i] = ReadCheck(backend.projectID, server.ID, server.ToolsetID)
	}
	return BackendReadCheck(backend.projectID, fronting), nil
}

// ManageChecks are the checks for changing or deleting the backend, all of
// which must pass: Manage on each MCP server in front of it, since the change
// reaches each of them. A backend no server uses needs Manage on every server
// in the project.
func (backend Backend) ManageChecks(ctx context.Context, db repo.DBTX) ([]authz.Check, error) {
	servers, err := backend.serversInFront(ctx, db)
	if err != nil {
		return nil, err
	}
	return WriteChecks(backend.projectID, writeChecks(backend.projectID, servers)), nil
}

// WriteChecks are the checks for changing something every server in perServer
// shares, each to be required on its own: Manage on that server, which a grant
// on every server in the project also passes. With perServer empty, only
// Manage on every server passes.
func WriteChecks(projectID uuid.UUID, perServer []authz.Check) []authz.Check {
	if len(perServer) == 0 {
		return []authz.Check{authz.MCPServers(authz.ProjectIDOf(projectID)).Write()}
	}
	return perServer
}

func writeChecks(projectID uuid.UUID, servers []repo.McpServer) []authz.Check {
	checks := make([]authz.Check, len(servers))
	for i, server := range servers {
		checks[i] = authz.MCPServer(ResourceID(server.ID, server.ToolsetID), authz.ProjectIDOf(projectID)).Write()
	}
	return checks
}

// serversInFront lists the MCP servers, not deleted, that sit in front of the
// backend: every check on the backend is built from them.
func (backend Backend) serversInFront(ctx context.Context, db repo.DBTX) ([]repo.McpServer, error) {
	servers, err := repo.New(db).ListMCPServersByProjectID(ctx, repo.ListMCPServersByProjectIDParams{
		ProjectID:            backend.projectID,
		RemoteMcpServerID:    backend.remote,
		TunneledMcpServerID:  backend.tunneled,
		ToolsetID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID: backend.unproxied,
	})
	if err != nil {
		return nil, fmt.Errorf("list mcp servers in front of backend: %w", err)
	}
	return servers, nil
}
