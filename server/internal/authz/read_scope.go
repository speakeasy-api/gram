package authz

import (
	"context"

	"github.com/google/uuid"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// ReadScopeKind says how much of a project's rows a caller may read.
type ReadScopeKind uint8

const (
	// ReadScopeUnrestricted means the caller reads the whole project.
	ReadScopeUnrestricted ReadScopeKind = iota
	// ReadScopeOwn means the caller reads only rows attributed to them.
	ReadScopeOwn
)

// ReadScope is the authorization answer for a project read: everything, or
// only rows attributed to UserID, UserEmail or one of AgentIDs. Callers turn
// it into query predicates; they do not decide access themselves.
type ReadScope struct {
	Kind      ReadScopeKind
	UserID    string
	UserEmail string
	// AgentIDs are the agents the caller currently owns. Latched, deleted and
	// transferred agents are not theirs and never appear here.
	AgentIDs []uuid.UUID
	// PeopleHidden is set only by ResolveConnectionReadScope, for a support or
	// impersonated session outside the demo organization: the caller may read
	// connection activity, but no person or network may be returned to it.
	PeopleHidden bool
}

// Unrestricted reports whether the caller may read the whole project.
func (s ReadScope) Unrestricted() bool { return s.Kind == ReadScopeUnrestricted }

// isContentReadScope reports whether scope governs sensitive customer content
// (tool logs or chat sessions) rather than aggregate metadata. Content read
// scopes enforce CheckSensitiveContentAccess, require active RBAC enforcement,
// and fall back to a human member's own share of the project when the caller
// lacks the project-wide grant.
func isContentReadScope(scope Scope) bool {
	return scope == ScopeLogRead || scope == ScopeChatRead
}

// ResolveReadScope decides how much of projectID the caller reads under scope.
// Content read scopes (log:read and chat:read) require passing
// CheckSensitiveContentAccess and active RBAC enforcement (ShouldEnforce).
// Holding the grant gives ReadScopeUnrestricted; a human member reading as
// themselves without it gets ReadScopeOwn. API keys, the assistant runtime,
// embedded chat-session callers, and non-content scopes never fall back and
// go through Require.
func (e *Engine) ResolveReadScope(ctx context.Context, scope Scope, projectID string) (ReadScope, error) {
	check := Check{Scope: scope, ResourceKind: "", ResourceID: projectID, Dimensions: nil, exact: false, representedUser: "", probe: false, group: nil, operation: operationDefault}
	return e.resolveReadScope(ctx, isContentReadScope(scope), false, check, check, false)
}

// ConnectionActivityRead is the check for reading every member's MCP
// connection activity in a project: mcp:write covering every server there, or
// log:read. It asks about a fresh server id rather than the project
// collection, so only a grant on all servers of the project matches, never one
// stored on the project id itself.
func ConnectionActivityRead(project ProjectID) Check {
	return Either(MCPServer(MCPServerIDOf(uuid.New()), project).Write(), Project(project).LogRead())
}

// ResolveConnectionReadScope decides how much MCP connection activity the
// caller reads, in the whole project (server nil) or on one server, gateway or
// toolset: ConnectionActivityRead, or mcp:write on that server or log:read,
// for a human member, who otherwise reads their own, and for a person-delegated
// Project Assistant turn. Every other caller (API keys, agent policies,
// embedded sessions) needs log:read, as before. It is a content read:
// unenforced callers are refused. A support or impersonated session reading as
// a member is not refused: it gets the scope its grants give, marked
// PeopleHidden, and the caller must strip every person and network from what
// it returns.
//
// Exceptions match a server exactly, so the project-wide check would not see
// one. A caller holding an mcp:write exception on any server of the project
// therefore reads the whole project only with log:read.
func (e *Engine) ResolveConnectionReadScope(ctx context.Context, project ProjectID, server *MCPServerID) (ReadScope, error) {
	logRead := Project(project).LogRead()
	check := ConnectionActivityRead(project)
	if server != nil {
		// Not an Either: an exception on the server would refuse the group
		// although log:read alone reads everything.
		check = MCPServer(*server, project).Write()
		if read, err := e.Decide(WithoutChallenges(ctx), logRead); err == nil && read.AllAllowed {
			check = logRead
		}
	} else {
		excepted, err := e.holdsServerWriteException(ctx, project)
		if err != nil {
			return ReadScope{}, err
		}
		if excepted {
			check = logRead
		}
	}
	return e.resolveReadScope(ctx, true, true, check, logRead, true)
}

// holdsServerWriteException reports whether the caller's loaded grants hold an
// exception that takes away mcp:write on some server of project (a write or
// read exception; a read exception also removes write). An exception that names
// no project is looked up by its server; one that cannot be resolved counts.
func (e *Engine) holdsServerWriteException(ctx context.Context, project ProjectID) (bool, error) {
	grants, ok := GrantsFromContext(ctx)
	if !ok {
		return false, nil
	}
	var lookup []uuid.UUID
	for _, grant := range grants {
		if grant.Scope != ScopeMCPBlockedWrite && grant.Scope != ScopeMCPBlockedRead {
			continue
		}
		switch p := grant.Selector[SelectorKeyProjectID]; {
		case p == project.String():
			return true, nil
		case p != "" && p != WildcardResource:
			continue
		}
		id, err := uuid.Parse(grant.Selector[SelectorKeyResourceID])
		if err != nil || id == uuid.Nil {
			return true, nil
		}
		lookup = append(lookup, id)
	}
	if len(lookup) == 0 {
		return false, nil
	}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || e.db == nil {
		return true, nil
	}
	rows, err := accessrepo.New(e.db).ListMCPResourceProjects(ctx, accessrepo.ListMCPResourceProjectsParams{Ids: lookup, OrganizationID: authCtx.ActiveOrganizationID})
	if err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "resolve exception servers").LogError(ctx, e.logger)
	}
	resolved := make(map[uuid.UUID]bool, len(rows))
	for _, row := range rows {
		if row.ProjectID.String() == project.String() {
			return true, nil
		}
		resolved[row.ResourceID] = true
	}
	for _, id := range lookup {
		if !resolved[id] {
			return true, nil
		}
	}
	return false, nil
}

// IsPersonDelegatedAssistantTurn reports whether ctx is a Project Assistant
// turn marked by WithPersonDelegatedAssistantTurn.
func IsPersonDelegatedAssistantTurn(ctx context.Context) bool {
	return isPersonDelegatedAssistantTurn(ctx)
}

// resolveReadScope decides the read. hidePeople lets a support or impersonated
// session reading as a member through with PeopleHidden set, where every other
// content read refuses it.
func (e *Engine) resolveReadScope(ctx context.Context, content, hidePeople bool, memberCheck, otherCheck Check, delegatedAsMember bool) (ReadScope, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return ReadScope{}, oops.C(oops.CodeUnauthorized)
	}
	_, isAssistantCall := contextvalues.GetAssistantPrincipal(ctx)
	personal := authCtx.UserID != "" && authCtx.ExternalUserID == "" && authCtx.APIKeyID == ""
	humanMember := personal && !isAssistantCall
	peopleHidden := false
	if content {
		if err := CheckSensitiveContentAccess(ctx); err != nil {
			if !hidePeople || !humanMember {
				return ReadScope{}, err
			}
			peopleHidden = true
		}
		enforced, err := e.ShouldEnforce(ctx)
		if err != nil {
			return ReadScope{}, err
		}
		if !enforced {
			return ReadScope{}, oops.E(oops.CodeForbidden, nil, "reading sensitive content requires an enforced RBAC grant")
		}
	}
	if delegatedAsMember && personal && isAssistantCall && isPersonDelegatedAssistantTurn(ctx) {
		if err := e.Require(ctx, memberCheck); err != nil {
			return ReadScope{}, err
		}
		return ReadScope{Kind: ReadScopeUnrestricted, UserID: "", UserEmail: "", AgentIDs: nil, PeopleHidden: peopleHidden}, nil
	}
	if !content || !humanMember {
		if err := e.Require(ctx, otherCheck); err != nil {
			return ReadScope{}, err
		}
		return ReadScope{Kind: ReadScopeUnrestricted, UserID: "", UserEmail: "", AgentIDs: nil, PeopleHidden: peopleHidden}, nil
	}
	check := memberCheck
	// Decide, not Require: a member without the grant is expected, not a
	// denial to record.
	allowed, err := e.Decide(WithoutChallenges(ctx), check)
	if err != nil {
		return ReadScope{}, oops.E(oops.CodeUnexpected, err, "evaluate read scope")
	}
	if allowed.AllAllowed {
		return ReadScope{Kind: ReadScopeUnrestricted, UserID: "", UserEmail: "", AgentIDs: nil, PeopleHidden: peopleHidden}, nil
	}
	if e.db == nil {
		return ReadScope{}, oops.E(oops.CodeUnexpected, nil, "resolve owned agents: engine has no database")
	}
	agentIDs, err := agentsrepo.New(e.db).ListOwnedAgentIDs(ctx, agentsrepo.ListOwnedAgentIDsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		OwnerUserID:    authCtx.UserID,
	})
	if err != nil {
		return ReadScope{}, oops.E(oops.CodeUnexpected, err, "resolve owned agents").LogError(ctx, e.logger)
	}
	// Hook rows are keyed by email. Some surfaces (the Platform MCP) carry none
	// in their auth context, so the member's address is read from the user row.
	email := conv.PtrValOr(authCtx.Email, "")
	if email == "" {
		user, err := usersrepo.New(e.db).GetUser(ctx, authCtx.UserID)
		if err != nil {
			return ReadScope{}, oops.E(oops.CodeUnexpected, err, "resolve member email").LogError(ctx, e.logger)
		}
		email = user.Email
	}
	return ReadScope{
		Kind:         ReadScopeOwn,
		UserID:       authCtx.UserID,
		UserEmail:    email,
		AgentIDs:     agentIDs,
		PeopleHidden: peopleHidden,
	}, nil
}
