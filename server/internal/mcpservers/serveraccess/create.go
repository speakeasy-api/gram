package serveraccess

import (
	"context"
	"fmt"
	"log/slog"
	"maps"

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
// a signed-in creator is granted mcp:write on what they add. Connects says
// the creator asked to use what they add as well.
type Creator struct {
	ProjectID       uuid.UUID
	WritesAll       bool
	WritesNewServer bool
	Connects        bool
}

// CreatorOf describes a caller allowed to add MCP servers to the project, and
// refuses one who would be blocked from mcp:write on what they add, or from
// mcp:connect when connects asks for it: the creator's own grant would
// otherwise outrank a role's block. Connects is ignored for callers who are
// not a signed-in user, since nothing is granted to them. A handler
// first requires Either(mcp:create, mcp:write) on the project's servers.
// WritesNewServer is asked about a server that does not exist yet, not the
// project row: an old grant naming the project id passes the project check but
// reaches no server, so its holder still needs the creator grant.
func CreatorOf(ctx context.Context, engine *authz.Engine, projectID uuid.UUID, connects bool) (Creator, error) {
	creator, err := ManagerOf(ctx, engine, projectID)
	if err != nil {
		return Creator{}, err
	}
	blocked, err := BlockedFromCreating(ctx, projectID)
	if err != nil {
		return Creator{}, err
	}
	if blocked.Manage {
		return Creator{}, oops.E(oops.CodeForbidden, nil, "you are blocked from managing MCP servers in this project, so you can't create one")
	}
	if connects && blocked.Connect {
		return Creator{}, oops.E(oops.CodeForbidden, nil, "you are blocked from connecting to MCP servers in this project, so you can't give yourself Use on a new one")
	}
	_, signedIn := signedInUser(ctx)
	creator.Connects = connects && signedIn
	return creator, nil
}

// ManagerOf describes a caller pointing a server they already manage at
// another backend: what RequireUnusedBackends needs, without CreatorOf's
// blocks on a new server. Their own grant on the server may outrank a block
// on every server, and nothing is granted to them.
func ManagerOf(ctx context.Context, engine *authz.Engine, projectID uuid.UUID) (Creator, error) {
	project := authz.ProjectIDOf(projectID)
	decisions, err := engine.Decide(authz.WithoutChallenges(ctx),
		authz.MCPServers(project).Write(),
		authz.MCPServer(authz.MCPServerIDOf(uuid.New()), project).Write(),
	)
	if err != nil {
		return Creator{}, err
	}
	return Creator{ProjectID: projectID, WritesAll: decisions.Each[0].Allowed, WritesNewServer: decisions.Each[1].Allowed, Connects: false}, nil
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

// CreatorBlocks says which blocks would cover a server the caller adds.
type CreatorBlocks struct {
	Manage  bool
	Connect bool
}

// BlockedFromCreating reports which blocks would cover a server the signed-in
// user adds to the project. Only a block that covers a server nobody has named
// yet counts, such as one on every server in the project; a block on some
// existing servers does not. Every block counts, a role's as much as the
// caller's own, and mcp:write on every server does not lift it. API keys and
// support sessions are never blocked here: they get no grant on what they add.
func BlockedFromCreating(ctx context.Context, projectID uuid.UUID) (CreatorBlocks, error) {
	if _, ok := signedInUser(ctx); !ok {
		return CreatorBlocks{Manage: false, Connect: false}, nil
	}
	grants, ok := authz.GrantsFromContext(ctx)
	if !ok {
		return CreatorBlocks{Manage: false, Connect: false}, oops.E(oops.CodeUnexpected, nil, "no grants on the request")
	}
	newServer := authz.MCPServer(authz.MCPServerIDOf(uuid.New()), authz.ProjectIDOf(projectID))
	return CreatorBlocks{
		Manage:  authz.CoveredByBlock(grants, newServer.Write()),
		Connect: authz.CoveredByBlock(wholeServerConnectBlocks(grants), newServer.Connect()),
	}, nil
}

// wholeServerConnectBlocks widens connect blocks narrowed to some tools or
// dispositions to the whole server. The creator's Connect grant names the
// server without narrowing, so it would outrank such a block for the very
// tools the block was written for; asking for Use is refused instead.
func wholeServerConnectBlocks(grants []authz.Grant) []authz.Grant {
	widened := make([]authz.Grant, 0, len(grants))
	for _, grant := range grants {
		if grant.Scope == authz.ScopeMCPBlockedConnect {
			selector := maps.Clone(grant.Selector)
			delete(selector, authz.SelectorKeyTool)
			delete(selector, authz.SelectorKeyDisposition)
			grant.Selector = selector
		}
		widened = append(widened, grant)
	}
	return widened
}

// Grant gives a signed-in user who added a server what they hold on it:
// mcp:write unless mcp:write on every server in the project already reaches
// it, and mcp:connect only when they asked for it, since managing a server
// never includes using it. API keys and support sessions get nothing.
func (c Creator) Grant(ctx context.Context, db accessrepo.DBTX, server authz.MCPServerID) error {
	creator, ok := signedInUser(ctx)
	if !ok {
		return nil
	}
	grants := make([]*authz.RoleGrant, 0, 2)
	if !c.WritesNewServer {
		grants = append(grants, serverGrant(authz.ScopeMCPWrite, server))
	}
	if c.Connects {
		grants = append(grants, serverGrant(authz.ScopeMCPConnect, server))
	}
	if len(grants) == 0 {
		return nil
	}
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	if _, err := authz.InsertPrincipalGrantsIfAbsentTx(ctx, db, authCtx.ActiveOrganizationID, creator, grants); err != nil {
		return fmt.Errorf("grant creator access on mcp server: %w", err)
	}
	return nil
}

func serverGrant(scope authz.Scope, server authz.MCPServerID) *authz.RoleGrant {
	return &authz.RoleGrant{
		Scope:     string(scope),
		Selectors: []authz.Selector{authz.NewSelector(scope, server.String())},
	}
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
