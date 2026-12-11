package authz

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func contentReadSupportCtx(t *testing.T, engine *Engine, orgID string) context.Context {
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

func TestContentRead_GatedCallersRefused(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	wide := []Grant{NewGrant(ScopeLogRead, WildcardResource), NewGrant(ScopeChatRead, WildcardResource)}

	cases := map[string]func(t *testing.T) context.Context{
		"support session on a customer organization": func(t *testing.T) context.Context {
			t.Helper()
			return contentReadSupportCtx(t, engine, "org_123")
		},
		"legacy impersonated session": func(t *testing.T) context.Context {
			t.Helper()
			base := readScopeMemberCtx(t, "org_123", nil)
			authCtx, ok := contextvalues.GetAuthContext(base)
			require.True(t, ok)
			impersonated := *authCtx
			return GrantsToContext(contextvalues.WithValidatedGramSession(t.Context(), &impersonated, true), wide)
		},
		"sessionless": func(t *testing.T) context.Context {
			t.Helper()
			return GrantsToContext(readScopeMemberCtx(t, "org_123", func(a *contextvalues.AuthContext) { a.SessionID = nil }), wide)
		},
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
	}

	for name, buildCtx := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := buildCtx(t)

			requireForbidden(t, engine.RequireContentRead(ctx, Project(ProjectIDFrom(readScopeProject)).LogRead()))
			requireForbidden(t, engine.RequireContentRead(ctx, Chats(ProjectIDFrom(readScopeProject)).Read()))

			readable, err := engine.CanReadContent(ctx)
			require.NoError(t, err)
			require.False(t, readable)
		})
	}
}

func TestContentRead_GrantHolderAllowed(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	ctx := GrantsToContext(readScopeMemberCtx(t, "org_123", nil), []Grant{NewGrant(ScopeLogRead, readScopeProject)})

	require.NoError(t, engine.RequireContentRead(ctx, Project(ProjectIDFrom(readScopeProject)).LogRead()))
	requireForbidden(t, engine.RequireContentRead(ctx, Chats(ProjectIDFrom(readScopeProject)).Read()))

	readable, err := engine.CanReadContent(ctx)
	require.NoError(t, err)
	require.True(t, readable)
}

func TestContentRead_SupportSessionAllowedOnDemoOrg(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
	ctx := contentReadSupportCtx(t, engine, constants.DemoOrganizationID)

	require.NoError(t, engine.RequireContentRead(ctx, Chats(ProjectIDFrom(readScopeProject)).Read()))

	readable, err := engine.CanReadContent(ctx)
	require.NoError(t, err)
	require.True(t, readable)
}

func TestContentRead_MissingAuthContextIsAnError(t *testing.T) {
	t.Parallel()

	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())

	readable, err := engine.CanReadContent(t.Context())
	require.Error(t, err)
	require.False(t, readable)
}
