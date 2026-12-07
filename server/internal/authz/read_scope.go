package authz

import (
	"context"

	"github.com/google/uuid"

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
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return ReadScope{}, oops.C(oops.CodeUnauthorized)
	}
	contentScope := isContentReadScope(scope)
	if contentScope {
		if err := CheckSensitiveContentAccess(ctx); err != nil {
			return ReadScope{}, err
		}
		enforced, err := e.ShouldEnforce(ctx)
		if err != nil {
			return ReadScope{}, err
		}
		if !enforced {
			return ReadScope{}, oops.E(oops.CodeForbidden, nil, "reading sensitive content requires an enforced RBAC grant")
		}
	}
	check := Check{Scope: scope, ResourceKind: "", ResourceID: projectID, Dimensions: nil, exact: false, representedUser: "", probe: false, group: nil, operation: operationDefault}
	_, isAssistantCall := contextvalues.GetAssistantPrincipal(ctx)
	humanMember := authCtx.UserID != "" && authCtx.ExternalUserID == "" && authCtx.APIKeyID == "" && !isAssistantCall
	if !contentScope || !humanMember {
		if err := e.Require(ctx, check); err != nil {
			return ReadScope{}, err
		}
		return ReadScope{Kind: ReadScopeUnrestricted, UserID: "", UserEmail: "", AgentIDs: nil}, nil
	}
	// Decide, not Require: a member without the grant is expected, not a
	// denial to record.
	allowed, err := e.Decide(WithoutChallenges(ctx), check)
	if err != nil {
		return ReadScope{}, oops.E(oops.CodeUnexpected, err, "evaluate read scope")
	}
	if allowed.AllAllowed {
		return ReadScope{Kind: ReadScopeUnrestricted, UserID: "", UserEmail: "", AgentIDs: nil}, nil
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
		Kind:      ReadScopeOwn,
		UserID:    authCtx.UserID,
		UserEmail: email,
		AgentIDs:  agentIDs,
	}, nil
}
