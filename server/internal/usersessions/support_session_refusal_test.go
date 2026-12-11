package usersessions_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	clientsgen "github.com/speakeasy-api/gram/server/gen/user_session_clients"
	projectgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	cimdgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers_cimd_clients"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// issuerMutationAuditActions are the audit actions every sign-in issuer and
// sign-in client write records. Unchanged counts show a refused call wrote
// nothing.
var issuerMutationAuditActions = []audit.Action{
	audit.ActionUserSessionIssuerCreate,
	audit.ActionUserSessionIssuerUpdate,
	audit.ActionUserSessionIssuerDelete,
	audit.ActionUserSessionIssuerMigrate,
	audit.ActionUserSessionIssuerCimdClientAdd,
	audit.ActionUserSessionIssuerCimdClientRemove,
	audit.ActionUserSessionClientCreate,
	audit.ActionUserSessionClientUpdateRedirectURIs,
}

// supportSessionContext returns ctx as a validated support session on the
// caller's active organization.
func supportSessionContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
	return contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
}

func issuerMutationAuditCounts(t *testing.T, ctx context.Context, ti *testInstance) map[audit.Action]int64 {
	t.Helper()

	counts := make(map[audit.Action]int64, len(issuerMutationAuditActions))
	for _, action := range issuerMutationAuditActions {
		count, err := audittest.AuditLogCountByAction(ctx, ti.conn, action)
		require.NoError(t, err)
		counts[action] = count
	}
	return counts
}

func organizationIssuerCount(t *testing.T, ctx context.Context, ti *testInstance) int {
	t.Helper()

	listed, err := ti.service.ListIssuers(ctx, &orggen.ListIssuersPayload{Cursor: nil, Limit: nil, Tier: new("organization"), SessionToken: nil})
	require.NoError(t, err)
	return len(listed.Items)
}

func TestOrganizationIssuers_RefuseSupportSessions(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuer, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
		SessionToken:         nil,
		Slug:                 "support-refusal-source",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)
	target, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
		SessionToken:         nil,
		Slug:                 "support-refusal-target",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)
	cimdClient, err := ti.service.CreateCimdClient(ctx, &orggen.CreateCimdClientPayload{
		SessionToken:        nil,
		UserSessionIssuerID: issuer.ID,
		ClientIDMetadataURI: "https://support-refusal.example.com/client",
	})
	require.NoError(t, err)
	orgClient, err := ti.service.CreateUserSessionClient(ctx, createClientPayload(issuer.ID, "https://agent.example.com/oauth/callback"))
	require.NoError(t, err)

	supportCtx := supportSessionContext(t, ctx)
	beforeIssuers := organizationIssuerCount(t, ctx, ti)
	beforeAudit := issuerMutationAuditCounts(t, ctx, ti)

	mode := "interactive"
	calls := []struct {
		name string
		call func(*testing.T, context.Context)
	}{
		{name: "CreateIssuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
				SessionToken:         nil,
				Slug:                 "support-created",
				AuthnChallengeMode:   "chain",
				SessionDurationHours: 24,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "UpdateIssuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.UpdateIssuer(ctx, &orggen.UpdateIssuerPayload{
				SessionToken:                  nil,
				ID:                            issuer.ID,
				Slug:                          nil,
				AuthnChallengeMode:            &mode,
				SessionDurationHours:          nil,
				ClientIDMetadataAdmissionMode: nil,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "UpdateIssuerIfTrusting", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.UpdateIssuerIfTrusting(ctx, &orggen.UpdateIssuerPayload{
				SessionToken:                  nil,
				ID:                            issuer.ID,
				Slug:                          nil,
				AuthnChallengeMode:            &mode,
				SessionDurationHours:          nil,
				ClientIDMetadataAdmissionMode: nil,
			}, "")
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "SetAuthenticationHost", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.SetAuthenticationHost(ctx, &orggen.SetAuthenticationHostPayload{ID: issuer.ID, UseAuthenticationHost: true, SessionToken: nil})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "SetAuthorizationServerMode", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.SetAuthorizationServerMode(ctx, &orggen.SetAuthorizationServerModePayload{ID: issuer.ID, AuthorizationServerMode: "shared", SessionToken: nil})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "CreateCimdClient", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.CreateCimdClient(ctx, &orggen.CreateCimdClientPayload{
				SessionToken:        nil,
				UserSessionIssuerID: issuer.ID,
				ClientIDMetadataURI: "https://support-created.example.com/client",
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "DeleteCimdClient", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			requireOopsCode(t, ti.service.DeleteCimdClient(ctx, &orggen.DeleteCimdClientPayload{ID: cimdClient.Client.ID, SessionToken: nil}), oops.CodeForbidden)
		}},
		{name: "CreateUserSessionClient on organization issuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.CreateUserSessionClient(ctx, createClientPayload(issuer.ID, "https://support.example.com/oauth/callback"))
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "UpdateUserSessionClientRedirectURIs on organization issuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.UpdateUserSessionClientRedirectURIs(ctx, &clientsgen.UpdateUserSessionClientRedirectURIsPayload{
				ID:               orgClient.Client.ID,
				RedirectUris:     []string{"https://support.example.com/oauth/callback"},
				SessionToken:     nil,
				ApikeyToken:      nil,
				ProjectSlugInput: nil,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "MoveIssuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			_, err := ti.service.MoveIssuer(ctx, &orggen.MoveIssuerPayload{ID: issuer.ID, ProjectID: new(authCtx.ProjectID.String()), SessionToken: nil})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "MigrateIssuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.MigrateIssuer(ctx, &orggen.MigrateIssuerPayload{SourceID: issuer.ID, TargetID: target.ID, ConfirmedWarningsFingerprint: nil, SessionToken: nil})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "DeleteIssuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			requireOopsCode(t, ti.service.DeleteIssuer(ctx, &orggen.DeleteIssuerPayload{ID: issuer.ID, SessionToken: nil}), oops.CodeForbidden)
		}},
	}

	// The calls share one organization's state and run in order, so the counts
	// below cover every refused call.
	for _, tc := range calls {
		t.Logf("support session refused: %s", tc.name)
		tc.call(t, supportCtx)
	}

	// The migration preview rolls back everything it runs, so a support session
	// can read it.
	preview, err := ti.service.GetIssuerMigratePreflight(supportCtx, &orggen.GetIssuerMigratePreflightPayload{SourceID: issuer.ID, TargetID: target.ID, SessionToken: nil})
	require.NoError(t, err)
	require.NotNil(t, preview)

	require.Equal(t, beforeIssuers, organizationIssuerCount(t, ctx, ti))
	require.Equal(t, beforeAudit, issuerMutationAuditCounts(t, ctx, ti))
	_, err = ti.service.GetCimdClient(ctx, &orggen.GetCimdClientPayload{ID: cimdClient.Client.ID, SessionToken: nil})
	require.NoError(t, err, "the refused delete leaves the CIMD client in place")

	// Legacy impersonated session refused.
	{
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		sessionID := uuid.NewString()
		require.NoError(t, ti.sessionManager.StoreSession(ctx, sessions.Session{
			SessionID:            sessionID,
			UserID:               mockidp.MockUserID,
			ActiveOrganizationID: authCtx.ActiveOrganizationID,
			ImpersonatorEmail:    "support-admin@example.com",
		}))
		impersonatedCtx, err := ti.sessionManager.Authenticate(ctx, sessionID)
		require.NoError(t, err)
		require.True(t, contextvalues.IsLegacyImpersonatedSession(impersonatedCtx))
		impersonatedCtx = withExactAuthzGrants(t, impersonatedCtx, ti.conn, authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID))

		_, err = ti.service.CreateIssuer(impersonatedCtx, &orggen.CreateIssuerPayload{
			SessionToken:         nil,
			Slug:                 "impersonated-created",
			AuthnChallengeMode:   "chain",
			SessionDurationHours: 24,
		})
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Equal(t, beforeIssuers, organizationIssuerCount(t, ctx, ti))
	}

	// Admin with a support session on another organization succeeds.
	{
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		ownOrgAuth := *authCtx
		ownOrgAuth.IsAdmin = true
		ownOrgAuth.SupportOrganizationID = "other-organization"
		ownOrgCtx := contextvalues.WithValidatedSupportSession(ctx, &ownOrgAuth)

		created, err := ti.service.CreateIssuer(ownOrgCtx, &orggen.CreateIssuerPayload{
			SessionToken:         nil,
			Slug:                 "own-org-created",
			AuthnChallengeMode:   "chain",
			SessionDurationHours: 24,
		})
		require.NoError(t, err)
		require.Equal(t, authCtx.ActiveOrganizationID, created.OrganizationID)
		require.Equal(t, beforeIssuers+1, organizationIssuerCount(t, ctx, ti))
	}
}

func TestProjectIssuers_RefuseSupportSessions(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuer, err := ti.service.CreateUserSessionIssuer(ctx, &projectgen.CreateUserSessionIssuerPayload{
		SessionToken:         nil,
		ApikeyToken:          nil,
		ProjectSlugInput:     nil,
		Slug:                 "support-refusal-project",
		AuthnChallengeMode:   "chain",
		SessionDurationHours: 24,
	})
	require.NoError(t, err)
	client, err := ti.service.CreateUserSessionClient(ctx, createClientPayload(issuer.ID, "https://agent.example.com/oauth/callback"))
	require.NoError(t, err)

	projectIssuerCount := func() int {
		listed, err := ti.service.ListUserSessionIssuers(ctx, &projectgen.ListUserSessionIssuersPayload{
			Cursor:           nil,
			Limit:            nil,
			McpResourceID:    nil,
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
		})
		require.NoError(t, err)
		return len(listed.Items)
	}
	projectClientCount := func() int {
		listed, err := ti.service.ListUserSessionClients(ctx, &clientsgen.ListUserSessionClientsPayload{
			UserSessionIssuerID: &issuer.ID,
			Cursor:              nil,
			Limit:               nil,
			SessionToken:        nil,
			ApikeyToken:         nil,
			ProjectSlugInput:    nil,
		})
		require.NoError(t, err)
		return len(listed.Items)
	}

	supportCtx := supportSessionContext(t, ctx)
	beforeIssuers := projectIssuerCount()
	beforeClients := projectClientCount()
	beforeAudit := issuerMutationAuditCounts(t, ctx, ti)

	mode := "interactive"
	calls := []struct {
		name string
		call func(*testing.T, context.Context)
	}{
		{name: "CreateUserSessionIssuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.CreateUserSessionIssuer(ctx, &projectgen.CreateUserSessionIssuerPayload{
				SessionToken:         nil,
				ApikeyToken:          nil,
				ProjectSlugInput:     nil,
				Slug:                 "support-created",
				AuthnChallengeMode:   "chain",
				SessionDurationHours: 24,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "UpdateUserSessionIssuer", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.UpdateUserSessionIssuer(ctx, &projectgen.UpdateUserSessionIssuerPayload{
				SessionToken:                  nil,
				ApikeyToken:                   nil,
				ProjectSlugInput:              nil,
				ID:                            issuer.ID,
				Slug:                          nil,
				AuthnChallengeMode:            &mode,
				SessionDurationHours:          nil,
				ClientIDMetadataAdmissionMode: nil,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "CreateUserSessionIssuerCimdClient", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.CreateUserSessionIssuerCimdClient(ctx, &cimdgen.CreateUserSessionIssuerCimdClientPayload{
				SessionToken:        nil,
				ApikeyToken:         nil,
				ProjectSlugInput:    nil,
				UserSessionIssuerID: issuer.ID,
				ClientIDMetadataURI: "https://support-created.example.com/client",
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "CreateUserSessionClient", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.CreateUserSessionClient(ctx, createClientPayload(issuer.ID, "https://support.example.com/oauth/callback"))
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
		{name: "UpdateUserSessionClientRedirectURIs", call: func(t *testing.T, ctx context.Context) {
			t.Helper()
			_, err := ti.service.UpdateUserSessionClientRedirectURIs(ctx, &clientsgen.UpdateUserSessionClientRedirectURIsPayload{
				ID:               client.Client.ID,
				RedirectUris:     []string{"https://support.example.com/oauth/callback"},
				SessionToken:     nil,
				ApikeyToken:      nil,
				ProjectSlugInput: nil,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		}},
	}

	// The calls share one organization's state and run in order, so the counts
	// below cover every refused call.
	for _, tc := range calls {
		t.Logf("support session refused: %s", tc.name)
		tc.call(t, supportCtx)
	}

	require.Equal(t, beforeIssuers, projectIssuerCount())
	require.Equal(t, beforeClients, projectClientCount())
	require.Equal(t, beforeAudit, issuerMutationAuditCounts(t, ctx, ti))

	// Ordinary admin session succeeds.
	{
		_, err := ti.service.CreateUserSessionIssuer(ctx, &projectgen.CreateUserSessionIssuerPayload{
			SessionToken:         nil,
			ApikeyToken:          nil,
			ProjectSlugInput:     nil,
			Slug:                 "admin-created",
			AuthnChallengeMode:   "chain",
			SessionDurationHours: 24,
		})
		require.NoError(t, err)
		require.Equal(t, beforeIssuers+1, projectIssuerCount())
	}
}
