package authz

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func serverWriteGrant(project, resource string) Grant {
	return NewGrantWithSelector(ScopeMCPWrite, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: resource, SelectorKeyProjectID: project})
}

func TestResolveConnectionReadScope_HumanMember(t *testing.T) {
	t.Parallel()
	conn := newTestDB(t)
	engine := NewEngine(testenv.NewLogger(t), conn, staticChallengeLogging(false), workos.NewStubClient())
	p := uuid.NewString()
	project := ProjectIDFrom(p)
	managed, other := MCPServerIDFrom(uuid.NewString()), MCPServerIDFrom(uuid.NewString())

	for _, tc := range []struct {
		name   string
		grants []Grant
		server *MCPServerID
		all    bool
	}{
		{"mcp:write on every server", []Grant{serverWriteGrant(p, WildcardResource)}, nil, true},
		{"log:read", []Grant{NewGrant(ScopeLogRead, p)}, nil, true},
		{"mcp:write on one server, project-wide read", []Grant{serverWriteGrant(p, managed.String())}, nil, false},
		{"mcp:write on one server, read of that server", []Grant{serverWriteGrant(p, managed.String())}, &managed, true},
		{"mcp:write on one server, read of another", []Grant{serverWriteGrant(p, managed.String())}, &other, false},
		{"mcp:write on every server of another project", []Grant{serverWriteGrant(uuid.NewString(), WildcardResource)}, nil, false},
		{"mcp:read on every server", []Grant{NewGrantWithSelector(ScopeMCPRead, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: WildcardResource, SelectorKeyProjectID: p})}, nil, false},
		{"mcp:write stored on the project id", []Grant{serverWriteGrant(p, p)}, nil, false},
		{"org:admin and project:write", []Grant{NewGrant(ScopeOrgAdmin, "org_conn"), NewGrant(ScopeProjectWrite, p)}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := GrantsToContext(readScopeMemberCtx(t, "org_conn", nil), tc.grants)
			got, err := engine.ResolveConnectionReadScope(ctx, project, tc.server)
			require.NoError(t, err)
			require.Equal(t, tc.all, got.Unrestricted())
		})
	}
}

// mcp:write never opens tool logs.
func TestResolveConnectionReadScope_ServerWriteNeverOpensToolLogs(t *testing.T) {
	t.Parallel()
	conn := newTestDB(t)
	engine := NewEngine(testenv.NewLogger(t), conn, staticChallengeLogging(false), workos.NewStubClient())
	p := uuid.NewString()
	ctx := GrantsToContext(readScopeMemberCtx(t, "org_conn_logs", nil), []Grant{serverWriteGrant(p, WildcardResource)})

	got, err := engine.ResolveReadScope(ctx, ScopeLogRead, p)
	require.NoError(t, err)
	require.Equal(t, ReadScopeOwn, got.Kind)
}

// Callers that are not a member reading as themselves keep the plain log:read
// check: mcp:write (which producer keys and agent policies can hold) opens
// nothing for them.
func TestResolveConnectionReadScope_NonHumanCallersNeedLogRead(t *testing.T) {
	t.Parallel()
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	p := uuid.NewString()
	project := ProjectIDFrom(p)
	write := []Grant{serverWriteGrant(p, WildcardResource)}

	embedded := func(grants []Grant) context.Context {
		return GrantsToContext(readScopeMemberCtx(t, "org_123", func(a *contextvalues.AuthContext) { a.ExternalUserID = "ext_1" }), grants)
	}
	assistantRuntime := func(grants []Grant) context.Context {
		ctx := GrantsToContext(readScopeMemberCtx(t, "org_123", nil), grants)
		return contextvalues.SetAssistantPrincipal(ctx, contextvalues.AssistantPrincipal{AssistantID: uuid.New(), ThreadID: uuid.New()})
	}
	for name, build := range map[string]func([]Grant) context.Context{"embedded session": embedded, "assistant runtime": assistantRuntime} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := engine.ResolveConnectionReadScope(build(write), project, nil)
			requireForbidden(t, err)
			got, err := engine.ResolveConnectionReadScope(build([]Grant{NewGrant(ScopeLogRead, p)}), project, nil)
			require.NoError(t, err)
			require.True(t, got.Unrestricted())
		})
	}
}

// A Project Assistant turn acting with its person's own grants reads as that
// person.
func TestResolveConnectionReadScope_PersonDelegatedAssistantTurn(t *testing.T) {
	t.Parallel()
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	p := uuid.NewString()
	project := ProjectIDFrom(p)
	turn := func(grants []Grant) context.Context {
		ctx := GrantsToContext(readScopeMemberCtx(t, "org_123", nil), grants)
		ctx = contextvalues.SetAssistantPrincipal(ctx, contextvalues.AssistantPrincipal{AssistantID: uuid.New(), ThreadID: uuid.New()})
		return WithPersonDelegatedAssistantTurn(WithoutAdmittedPolicies(ctx))
	}

	got, err := engine.ResolveConnectionReadScope(turn([]Grant{serverWriteGrant(p, WildcardResource)}), project, nil)
	require.NoError(t, err)
	require.True(t, got.Unrestricted())

	_, err = engine.ResolveConnectionReadScope(turn(nil), project, nil)
	requireForbidden(t, err)

	// Setting agent policy aside alone does not make a turn read as its person.
	undelegated := WithoutAdmittedPolicies(contextvalues.SetAssistantPrincipal(GrantsToContext(readScopeMemberCtx(t, "org_123", nil), []Grant{serverWriteGrant(p, WildcardResource)}), contextvalues.AssistantPrincipal{AssistantID: uuid.New(), ThreadID: uuid.New()}))
	_, err = engine.ResolveConnectionReadScope(undelegated, project, nil)
	requireForbidden(t, err)

	// Tool logs keep the plain check.
	_, err = engine.ResolveReadScope(turn([]Grant{serverWriteGrant(p, WildcardResource)}), ScopeLogRead, p)
	requireForbidden(t, err)
}

func TestResolveConnectionReadScope_ContentReadRefusals(t *testing.T) {
	t.Parallel()
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	p := uuid.NewString()
	project := ProjectIDFrom(p)
	everything := []Grant{serverWriteGrant(p, WildcardResource), NewGrant(ScopeLogRead, WildcardResource)}

	cases := map[string]func(t *testing.T) context.Context{
		"legacy api key": func(t *testing.T) context.Context {
			t.Helper()
			base := readScopeMemberCtx(t, "org_123", nil)
			authCtx, ok := contextvalues.GetAuthContext(base)
			require.True(t, ok)
			keyed := *authCtx
			keyed.APIKeyID = "key_123"
			keyed.APIKeyScopes = []string{"producer"}
			keyed.SessionID = nil
			return contextvalues.WithLegacyAPIKeyAuthorization(t.Context(), &keyed)
		},
		"sessionless": func(t *testing.T) context.Context {
			t.Helper()
			return GrantsToContext(readScopeMemberCtx(t, "org_123", func(a *contextvalues.AuthContext) { a.SessionID = nil }), everything)
		},
		"support session in an assistant turn": func(t *testing.T) context.Context {
			t.Helper()
			ctx := connectionSupportCtx(t, engine, "org_123")
			return contextvalues.SetAssistantPrincipal(ctx, contextvalues.AssistantPrincipal{AssistantID: uuid.New(), ThreadID: uuid.New()})
		},
		"support session as an embedded caller": func(t *testing.T) context.Context {
			t.Helper()
			ctx := connectionSupportCtx(t, engine, "org_123")
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			embedded := *authCtx
			embedded.ExternalUserID = "ext_1"
			return contextvalues.SetAuthContext(ctx, &embedded)
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := engine.ResolveConnectionReadScope(build(t), project, nil)
			requireForbidden(t, err)
		})
	}
}

// An exception on one server removes the project-wide reading mcp:write would
// give, while servers the caller still manages keep the server rule and
// log:read still reads everything.
func TestResolveConnectionReadScope_ServerWriteExceptionNarrowsProjectWideRead(t *testing.T) {
	t.Parallel()
	conn := newTestDB(t)
	engine := NewEngine(testenv.NewLogger(t), conn, staticChallengeLogging(false), workos.NewStubClient())
	p := uuid.NewString()
	project := ProjectIDFrom(p)
	excluded, kept := MCPServerIDFrom(uuid.NewString()), MCPServerIDFrom(uuid.NewString())
	for _, blocked := range []Scope{ScopeMCPBlockedWrite, ScopeMCPBlockedRead} {
		t.Run(string(blocked), func(t *testing.T) {
			t.Parallel()
			grants := []Grant{
				serverWriteGrant(p, WildcardResource),
				NewGrantWithSelector(blocked, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: excluded.String(), SelectorKeyProjectID: p}),
			}
			ctx := GrantsToContext(readScopeMemberCtx(t, "org_conn_exception", nil), grants)

			got, err := engine.ResolveConnectionReadScope(ctx, project, nil)
			require.NoError(t, err)
			require.Equal(t, ReadScopeOwn, got.Kind)
			got, err = engine.ResolveConnectionReadScope(ctx, project, &excluded)
			require.NoError(t, err)
			require.Equal(t, ReadScopeOwn, got.Kind)
			got, err = engine.ResolveConnectionReadScope(ctx, project, &kept)
			require.NoError(t, err)
			require.True(t, got.Unrestricted())

			withLogs := GrantsToContext(readScopeMemberCtx(t, "org_conn_exception", nil), append(grants, NewGrant(ScopeLogRead, p)))
			got, err = engine.ResolveConnectionReadScope(withLogs, project, nil)
			require.NoError(t, err)
			require.True(t, got.Unrestricted())
			got, err = engine.ResolveConnectionReadScope(withLogs, project, &excluded)
			require.NoError(t, err)
			require.True(t, got.Unrestricted())
		})
	}

	// An exception in another project changes nothing here.
	ctx := GrantsToContext(readScopeMemberCtx(t, "org_conn_exception", nil), []Grant{
		serverWriteGrant(p, WildcardResource),
		NewGrantWithSelector(ScopeMCPBlockedWrite, Selector{SelectorKeyResourceKind: ResourceKindMCP, SelectorKeyResourceID: excluded.String(), SelectorKeyProjectID: uuid.NewString()}),
	})
	got, err := engine.ResolveConnectionReadScope(ctx, project, nil)
	require.NoError(t, err)
	require.True(t, got.Unrestricted())
}

// connectionSupportCtx is a validated support session into orgID, with the grants it is given.
func connectionSupportCtx(t *testing.T, engine *Engine, orgID string) context.Context {
	t.Helper()
	base := readScopeMemberCtx(t, orgID, func(a *contextvalues.AuthContext) {
		a.IsAdmin = true
		a.SupportOrganizationID = orgID
	})
	authCtx, ok := contextvalues.GetAuthContext(base)
	require.True(t, ok)
	supportCtx, err := engine.PrepareContext(contextvalues.WithValidatedSupportSession(t.Context(), authCtx))
	require.NoError(t, err)
	return supportCtx
}

// connectionImpersonatedCtx is a legacy impersonated session holding the impersonated member's grants.
func connectionImpersonatedCtx(t *testing.T, orgID string, grants []Grant) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(readScopeMemberCtx(t, orgID, nil))
	require.True(t, ok)
	return GrantsToContext(contextvalues.WithValidatedGramSession(t.Context(), authCtx, true), grants)
}

// Support and impersonated sessions read connection activity with people
// hidden, never more than their grants give, while tool logs and chats stay
// refused to them.
func TestResolveConnectionReadScope_SupportAndImpersonatedSessionsHidePeople(t *testing.T) {
	t.Parallel()
	conn := newTestDB(t)
	engine := NewEngine(testenv.NewLogger(t), conn, staticChallengeLogging(false), workos.NewStubClient())
	p := uuid.NewString()
	project := ProjectIDFrom(p)
	server := MCPServerIDFrom(uuid.NewString())

	for _, tc := range []struct {
		name  string
		ctx   func(t *testing.T) context.Context
		all   bool
		onOne bool
	}{
		{"support session", func(t *testing.T) context.Context {
			t.Helper()
			return connectionSupportCtx(t, engine, "org_conn_support")
		}, true, true},
		{"impersonating an admin", func(t *testing.T) context.Context {
			t.Helper()
			return connectionImpersonatedCtx(t, "org_conn_imp", []Grant{NewGrant(ScopeProjectRead, p), NewGrant(ScopeLogRead, p)})
		}, true, true},
		{"impersonating a manager of every server", func(t *testing.T) context.Context {
			t.Helper()
			return connectionImpersonatedCtx(t, "org_conn_imp", []Grant{NewGrant(ScopeProjectRead, p), serverWriteGrant(p, WildcardResource)})
		}, true, true},
		{"impersonating a manager of one server", func(t *testing.T) context.Context {
			t.Helper()
			return connectionImpersonatedCtx(t, "org_conn_imp", []Grant{NewGrant(ScopeProjectRead, p), serverWriteGrant(p, server.String())})
		}, false, true},
		{"impersonating a plain member", func(t *testing.T) context.Context {
			t.Helper()
			return connectionImpersonatedCtx(t, "org_conn_imp", []Grant{NewGrant(ScopeProjectRead, p)})
		}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := tc.ctx(t)
			got, err := engine.ResolveConnectionReadScope(ctx, project, nil)
			require.NoError(t, err)
			require.True(t, got.PeopleHidden)
			require.Equal(t, tc.all, got.Unrestricted())
			if !tc.all {
				authCtx, ok := contextvalues.GetAuthContext(ctx)
				require.True(t, ok)
				require.Equal(t, authCtx.UserID, got.UserID)
			}

			got, err = engine.ResolveConnectionReadScope(ctx, project, &server)
			require.NoError(t, err)
			require.True(t, got.PeopleHidden)
			require.Equal(t, tc.onOne, got.Unrestricted())

			for _, scope := range []Scope{ScopeLogRead, ScopeChatRead} {
				_, err := engine.ResolveReadScope(ctx, scope, p)
				requireForbidden(t, err)
			}
		})
	}
}

// The demo organization keeps full access: nothing is hidden there.
func TestResolveConnectionReadScope_DemoSupportSessionShowsPeople(t *testing.T) {
	t.Parallel()
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	got, err := engine.ResolveConnectionReadScope(connectionSupportCtx(t, engine, constants.DemoOrganizationID), ProjectIDFrom(uuid.NewString()), nil)
	require.NoError(t, err)
	require.True(t, got.Unrestricted())
	require.False(t, got.PeopleHidden)
}

// Ordinary members never have people hidden.
func TestResolveConnectionReadScope_MembersSeePeople(t *testing.T) {
	t.Parallel()
	conn := newTestDB(t)
	engine := NewEngine(testenv.NewLogger(t), conn, staticChallengeLogging(false), workos.NewStubClient())
	p := uuid.NewString()
	for _, grants := range [][]Grant{{NewGrant(ScopeLogRead, p)}, nil} {
		got, err := engine.ResolveConnectionReadScope(GrantsToContext(readScopeMemberCtx(t, "org_conn_members", nil), grants), ProjectIDFrom(p), nil)
		require.NoError(t, err)
		require.False(t, got.PeopleHidden)
	}
}
