package serveraccess

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Creator is a caller allowed to add MCP servers to a project. WritesAll is
// false when the caller holds mcp:create but not mcp:write on every server
// there: such a caller may only build on backends nobody uses yet, and a
// hosted server they add stays out of the project's plugins. WritesNewServer
// says whether mcp:write already reaches a server added now; when it does not,
// a signed-in creator is granted mcp:write on what they add.
type Creator struct {
	ProjectID       uuid.UUID
	WritesAll       bool
	WritesNewServer bool
}

// CreatorOf describes a caller allowed to add MCP servers to the project. A
// handler first requires Either(mcp:create, mcp:write) on the project's
// servers. WritesNewServer is asked about a server that does not exist yet,
// not the project row: an old grant naming the project id passes the project
// check but reaches no server, so its holder still needs the creator grant.
func CreatorOf(ctx context.Context, engine *authz.Engine, projectID uuid.UUID) (Creator, error) {
	project := authz.ProjectIDOf(projectID)
	decisions, err := engine.Decide(authz.WithoutChallenges(ctx),
		authz.MCPServers(project).Write(),
		authz.MCPServer(authz.MCPServerIDOf(uuid.New()), project).Write(),
	)
	if err != nil {
		return Creator{}, err
	}
	return Creator{ProjectID: projectID, WritesAll: decisions.Each[0].Allowed, WritesNewServer: decisions.Each[1].Allowed}, nil
}

// Backends names the backends a new server would sit in front of.
type Backends struct {
	RemoteMCPServerID    uuid.NullUUID
	TunneledMCPServerID  uuid.NullUUID
	UnproxiedMCPServerID uuid.NullUUID
	ToolsetID            uuid.NullUUID
}

// RequireUnusedBackends refuses a caller without mcp:write on every server in
// the project from putting a server in front of a backend another server
// already uses: the new server would expose that backend, and its stored
// credentials, on terms the caller sets. A toolset may be fronted when the
// caller holds mcp:write on it, which the creator of the toolset does.
func (c Creator) RequireUnusedBackends(ctx context.Context, logger *slog.Logger, db repo.DBTX, engine *authz.Engine, backends Backends) error {
	if c.WritesAll {
		return nil
	}
	if backends.ToolsetID.Valid {
		if err := engine.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(backends.ToolsetID.UUID), authz.ProjectIDOf(c.ProjectID)).Write()); err != nil {
			return err
		}
	}
	if !backends.RemoteMCPServerID.Valid && !backends.TunneledMCPServerID.Valid && !backends.UnproxiedMCPServerID.Valid {
		return nil
	}
	none := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	servers, err := repo.New(db).ListMCPServersByProjectID(ctx, repo.ListMCPServersByProjectIDParams{
		ProjectID:            c.ProjectID,
		RemoteMcpServerID:    none,
		TunneledMcpServerID:  none,
		ToolsetID:            none,
		UnproxiedMcpServerID: none,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list mcp servers").LogError(ctx, logger)
	}
	for _, server := range servers {
		if sameBackend(server.RemoteMcpServerID, backends.RemoteMCPServerID) ||
			sameBackend(server.TunneledMcpServerID, backends.TunneledMCPServerID) ||
			sameBackend(server.UnproxiedMcpServerID, backends.UnproxiedMCPServerID) {
			return oops.E(oops.CodeForbidden, nil, "another MCP server already uses this source; ask someone who manages every server in the project to add this one")
		}
	}
	return nil
}

// RequireUnblocked refuses a caller who would be blocked from mcp:write on the
// server they add. Only a block that covers a server nobody has named yet
// refuses, such as one on every server in the project; a block on some
// existing servers does not. Every block counts, a role's as much as the
// caller's own, and mcp:write on every server does not lift it. API keys and
// support sessions are not asked: they never hold mcp:write on what they add.
func (c Creator) RequireUnblocked(ctx context.Context) error {
	if _, ok := signedInUser(ctx); !ok {
		return nil
	}
	grants, ok := authz.GrantsFromContext(ctx)
	if !ok {
		return oops.E(oops.CodeUnexpected, nil, "no grants on the request")
	}
	newServer := authz.MCPServer(authz.MCPServerIDOf(uuid.New()), authz.ProjectIDOf(c.ProjectID)).Write()
	if authz.CoveredByBlock(grants, newServer) {
		return oops.E(oops.CodeForbidden, nil, "you are blocked from managing MCP servers in this project, so you can't create one")
	}
	return nil
}

// GrantWrite gives a signed-in user who added a server, without mcp:write on
// every server in the project, mcp:write on the one they added. API keys,
// support sessions and callers who already write every server get no grant.
func (c Creator) GrantWrite(ctx context.Context, db accessrepo.DBTX, server authz.MCPServerID) error {
	creator, ok := c.grantee(ctx)
	if !ok {
		return nil
	}
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	grant := &authz.RoleGrant{
		Scope:     string(authz.ScopeMCPWrite),
		Selectors: []authz.Selector{authz.NewSelector(authz.ScopeMCPWrite, server.String())},
	}
	if _, err := authz.InsertPrincipalGrantsIfAbsentTx(ctx, db, authCtx.ActiveOrganizationID, creator, []*authz.RoleGrant{grant}); err != nil {
		return fmt.Errorf("grant creator write on mcp server: %w", err)
	}
	return nil
}

func (c Creator) grantee(ctx context.Context) (urn.Principal, bool) {
	if c.WritesNewServer {
		return urn.Principal{Type: "", ID: ""}, false
	}
	return signedInUser(ctx)
}

func signedInUser(ctx context.Context) (urn.Principal, bool) {
	if !contextvalues.HasValidatedGramSession(ctx) || contextvalues.IsSupportSession(ctx) || contextvalues.IsLegacyImpersonatedSession(ctx) {
		return urn.Principal{Type: "", ID: ""}, false
	}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.UserID == "" {
		return urn.Principal{Type: "", ID: ""}, false
	}
	return urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), true
}

func sameBackend(have, want uuid.NullUUID) bool {
	return have.Valid && want.Valid && have.UUID == want.UUID
}
