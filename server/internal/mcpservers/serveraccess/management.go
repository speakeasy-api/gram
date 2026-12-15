package serveraccess

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
)

// ServerOrToolsetCheck builds the check one permission takes on an MCP server
// in a project, for routes that manage the server: a grant on the server's own
// id passes, and so does a grant on the toolset that backs it, the id role
// grants and approved access requests name for a hosted server. An effective
// block on either id refuses, by the precedence authz.Either applies.
//
// The toolset counts only when the database shows it backs this server: the
// server is live in the project, and the toolset is live in the same project.
// Otherwise, including for a server that does not exist in the project, the
// check names the server id alone. The check is a group when it names both
// ids, so pass it to authz.Engine.Require on its own.
//
// toolsetID is the backing toolset the check names, if any. A caller that
// writes under the check later locks the server and refuses the write when the
// row no longer names that toolset.
func ServerOrToolsetCheck(ctx context.Context, db repo.DBTX, projectID, serverID uuid.UUID, permission func(authz.MCPServerRef) authz.Check) (check authz.Check, toolsetID uuid.NullUUID, err error) {
	project := authz.ProjectIDOf(projectID)
	own := permission(authz.MCPServer(authz.MCPServerIDOf(serverID), project))
	toolset, err := repo.New(db).GetMCPServerBackingToolset(ctx, repo.GetMCPServerBackingToolsetParams{ID: serverID, ProjectID: projectID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return own, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	case err != nil:
		return authz.Check{}, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, fmt.Errorf("read backing toolset of mcp server: %w", err)
	case !toolset.Valid || toolset.UUID == serverID:
		return own, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	return authz.Either(own, permission(authz.MCPServer(authz.MCPServerIDOf(toolset.UUID), project))), toolset, nil
}
