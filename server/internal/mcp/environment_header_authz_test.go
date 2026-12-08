package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

type recordedUpstream struct {
	server *httptest.Server

	mu   sync.Mutex
	keys []string
}

func newRecordedUpstream(t *testing.T) *recordedUpstream {
	t.Helper()

	rec := &recordedUpstream{}
	rec.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.keys = append(rec.keys, r.Header.Get("X-Api-Key"))
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(rec.server.Close)
	return rec
}

func (u *recordedUpstream) takeKeys() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := append([]string(nil), u.keys...)
	u.keys = nil
	return out
}

type envHeaderFixture struct {
	ti           *testInstance
	authCtx      *contextvalues.AuthContext
	upstream     *recordedUpstream
	toolset      hostedToolset
	stagingEnv   environmentsrepo.Environment
	prodEnv      environmentsrepo.Environment
	otherEnv     environmentsrepo.Environment
	stagingValue string
	prodValue    string
	otherValue   string
}

func setupEnvHeaderFixture(t *testing.T, ctx context.Context, ti *testInstance, visibility string, issuerID uuid.NullUUID) *envHeaderFixture {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	upstream := newRecordedUpstream(t)
	suffix := uuid.NewString()[:8]

	stagingValue := "staging-secret-" + suffix
	prodValue := "production-canary-" + suffix
	otherValue := "other-secret-" + suffix

	stagingEnv := createTestEnvironmentWithVars(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "staging-"+suffix, map[string]string{
		"TEST_SERVER_URL": upstream.server.URL,
		"TEST_API_KEY":    stagingValue,
	})
	prodEnv := createTestEnvironmentWithVars(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "prod-"+suffix, map[string]string{
		"TEST_SERVER_URL": upstream.server.URL,
		"TEST_API_KEY":    prodValue,
	})
	otherEnv := createTestEnvironmentWithVars(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "other-"+suffix, map[string]string{
		"TEST_SERVER_URL": upstream.server.URL,
		"TEST_API_KEY":    otherValue,
	})

	slug := "env-header-" + suffix
	toolsetRow, err := toolsetsrepo.New(ti.conn).CreateToolset(ctx, toolsetsrepo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Env Header Toolset " + suffix,
		Slug:                   slug,
		Description:            conv.ToPGText("Toolset for environment header authorization tests"),
		DefaultEnvironmentSlug: conv.ToPGText(stagingEnv.Slug),
	})
	require.NoError(t, err)

	ti.addToolWithSecurity(ctx, t, toolsetRow.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)
	toolset := hostToolset(t, ctx, ti, toolsetRow, slug, visibility, issuerID)

	return &envHeaderFixture{
		ti:           ti,
		authCtx:      authCtx,
		upstream:     upstream,
		toolset:      toolset,
		stagingEnv:   stagingEnv,
		prodEnv:      prodEnv,
		otherEnv:     otherEnv,
		stagingValue: stagingValue,
		prodValue:    prodValue,
		otherValue:   otherValue,
	}
}

func createTestEnvironmentWithVars(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	orgID string,
	projectID uuid.UUID,
	slug string,
	vars map[string]string,
) environmentsrepo.Environment {
	t.Helper()

	envRepo := environmentsrepo.New(ti.conn)
	env, err := envRepo.CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: orgID,
		ProjectID:      projectID,
		Name:           slug,
		Slug:           slug,
	})
	require.NoError(t, err)

	for k, v := range vars {
		_, err = envRepo.UpsertEnvironmentEntry(ctx, environmentsrepo.UpsertEnvironmentEntryParams{
			Name:          k,
			Value:         v,
			EnvironmentID: env.ID,
			ProjectID:     projectID,
		})
		require.NoError(t, err)
	}
	return env
}

func grantPrincipal(t *testing.T, ctx context.Context, ti *testInstance, orgID string, principal urn.Principal, grant authz.Grant) {
	t.Helper()

	raw, err := json.Marshal(grant.Selector)
	require.NoError(t, err)
	_, err = accessrepo.New(ti.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
		OrganizationID: orgID,
		PrincipalUrn:   principal,
		Scope:          string(grant.Scope),
		Selectors:      raw,
	})
	require.NoError(t, err)
}

func servePublicViaMCPErrHandle(
	t *testing.T,
	ti *testInstance,
	mcpSlug string,
	body []byte,
	headers map[string]string,
) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug, bytes.NewReader(body))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	oops.MCPErrHandle(ti.logger, ti.service.ServePublic).ServeHTTP(w, req)
	return w
}

func TestServePublic_EnvironmentHeader_RequiresEnvironmentReadForUserSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	issuer, err := usersessionsrepo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          *authCtx.ProjectID,
		Slug:               "env-header-usi-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration: pgtype.Interval{
			Microseconds: int64(time.Hour / time.Microsecond),
			Days:         0,
			Months:       0,
			Valid:        true,
		},
	})
	require.NoError(t, err)
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", uuid.NullUUID{UUID: issuer.ID, Valid: true})

	userID := "env-header-user-" + uuid.NewString()[:8]
	subject := createTestUser(t, ctx, ti, userID)
	_, err = organizationsrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, organizationsrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(userID),
	})
	require.NoError(t, err)
	userPrincipal := urn.NewPrincipal(urn.PrincipalTypeUser, userID)

	// Caller holds mcp:connect on this server and no environment:read grant.
	grantPrincipal(t, ctx, ti, authCtx.ActiveOrganizationID, userPrincipal, authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   fx.toolset.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	}))

	bearer := mintUserSessionBearerForSubject(t, ti, fx.toolset, subject)
	callBody := makeToolsCallBody("test_tool")

	// Omitting the header uses the toolset's default environment.
	resp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization": "Bearer " + bearer,
	})
	require.Equal(t, http.StatusOK, resp.Code, "body=%s", resp.Body.String())
	require.Equal(t, []string{fx.stagingValue}, fx.upstream.takeKeys())

	// Passing the toolset's attached default environment keeps working.
	resp = servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": fx.stagingEnv.Slug,
	})
	require.Equal(t, http.StatusOK, resp.Code, "body=%s", resp.Body.String())
	require.Equal(t, []string{fx.stagingValue}, fx.upstream.takeKeys())

	// Selecting another environment without environment:read is refused and never forwards its values.
	deniedExisting := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusForbidden, deniedExisting.Code, "body=%s", deniedExisting.Body.String())
	require.Empty(t, fx.upstream.takeKeys(), "upstream must not receive values from an unreadable environment")

	// Selecting an unknown slug produces the same response as selecting an unreadable environment.
	deniedMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, deniedExisting.Code, deniedMissing.Code)
	require.Equal(t, deniedExisting.Body.String(), deniedMissing.Body.String())
	require.Empty(t, fx.upstream.takeKeys())

	// Non-call methods such as initialize apply the same check and do not distinguish missing slugs.
	initDeniedExisting := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeInitializeBody(), map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	initDeniedMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeInitializeBody(), map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, http.StatusForbidden, initDeniedExisting.Code, "body=%s", initDeniedExisting.Body.String())
	require.Equal(t, initDeniedExisting.Code, initDeniedMissing.Code)
	require.Equal(t, initDeniedExisting.Body.String(), initDeniedMissing.Body.String())

	// Granting environment:read on production allows selecting production, while other environments remain refused identically to missing slugs.
	grantPrincipal(t, ctx, ti, authCtx.ActiveOrganizationID, userPrincipal, authz.NewGrantWithSelector(authz.ScopeEnvironmentRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindEnvironment,
		authz.SelectorKeyResourceID:   fx.prodEnv.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	}))

	allowedResp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusOK, allowedResp.Code, "body=%s", allowedResp.Body.String())
	require.Equal(t, []string{fx.prodValue}, fx.upstream.takeKeys())

	deniedOther := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": fx.otherEnv.Slug,
	})
	deniedUnknownAfterGrant := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, http.StatusForbidden, deniedOther.Code, "body=%s", deniedOther.Body.String())
	require.Equal(t, deniedOther.Code, deniedUnknownAfterGrant.Code)
	require.Equal(t, deniedOther.Body.String(), deniedUnknownAfterGrant.Body.String())
	require.Empty(t, fx.upstream.takeKeys())
}

func TestServePublic_EnvironmentHeader_ConsumerAPIKeyRestrictedToAttachedEnvironment(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", noIssuer())

	apiKey := ti.createTestAPIKey(ctx, t)
	callBody := makeToolsCallBody("test_tool")

	// Omitting the header uses the toolset's default environment.
	resp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization": "Bearer " + apiKey,
	})
	require.Equal(t, http.StatusOK, resp.Code, "body=%s", resp.Body.String())
	require.Equal(t, []string{fx.stagingValue}, fx.upstream.takeKeys())

	// Passing the toolset's attached default environment is allowed.
	resp = servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": fx.stagingEnv.Slug,
	})
	require.Equal(t, http.StatusOK, resp.Code, "body=%s", resp.Body.String())
	require.Equal(t, []string{fx.stagingValue}, fx.upstream.takeKeys())

	// Selecting an unattached environment is refused identically to an unknown slug.
	deniedExisting := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	deniedMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, http.StatusForbidden, deniedExisting.Code, "body=%s", deniedExisting.Body.String())
	require.Equal(t, deniedExisting.Code, deniedMissing.Code)
	require.Equal(t, deniedExisting.Body.String(), deniedMissing.Body.String())
	require.Empty(t, fx.upstream.takeKeys())

	// Attaching an environment directly to the fronting MCP server allows selecting that environment.
	serverRow, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{
		ID:        fx.toolset.ID,
		ProjectID: fx.toolset.ProjectID,
	})
	require.NoError(t, err)
	_, err = mcpserversrepo.New(ti.conn).UpdateMCPServer(ctx, mcpserversrepo.UpdateMCPServerParams{
		ID:                    serverRow.ID,
		ProjectID:             serverRow.ProjectID,
		Name:                  serverRow.Name,
		Slug:                  serverRow.Slug,
		EnvironmentID:         uuid.NullUUID{UUID: fx.otherEnv.ID, Valid: true},
		UserSessionIssuerID:   serverRow.UserSessionIssuerID,
		RemoteMcpServerID:     serverRow.RemoteMcpServerID,
		TunneledMcpServerID:   serverRow.TunneledMcpServerID,
		ToolsetID:             serverRow.ToolsetID,
		UnproxiedMcpServerID:  serverRow.UnproxiedMcpServerID,
		ToolVariationsGroupID: serverRow.ToolVariationsGroupID,
		Visibility:            serverRow.Visibility,
	})
	require.NoError(t, err)

	attachedResp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": fx.otherEnv.Slug,
	})
	require.Equal(t, http.StatusOK, attachedResp.Code, "body=%s", attachedResp.Body.String())
	require.Equal(t, []string{fx.otherValue}, fx.upstream.takeKeys())

	stillDenied := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusForbidden, stillDenied.Code, "body=%s", stillDenied.Body.String())
	require.Empty(t, fx.upstream.takeKeys())
}

func TestServePublic_EnvironmentHeader_ChatSessionEnforcesEnvironmentAccess(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", noIssuer())
	callBody := makeToolsCallBody("test_tool")

	// API-key-minted chat session is restricted to attached environments.
	backingKey, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  fx.authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *fx.authCtx.ProjectID, Valid: true},
		CreatedByUserID: fx.authCtx.UserID,
		Name:            "embedded-chat",
		KeyPrefix:       "test",
		KeyHash:         uuid.NewString(),
		Scopes:          []string{"chat"},
	})
	require.NoError(t, err)
	apiKeyChatToken, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
		OrgID:            fx.authCtx.ActiveOrganizationID,
		ProjectID:        fx.authCtx.ProjectID.String(),
		OrganizationSlug: fx.authCtx.OrganizationSlug,
		ProjectSlug:      *fx.authCtx.ProjectSlug,
		APIKeyID:         backingKey.ID.String(),
	}, "http://localhost", 3600)
	require.NoError(t, err)

	resp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": apiKeyChatToken,
		"Gram-Environment":  fx.stagingEnv.Slug,
	})
	require.Equal(t, http.StatusOK, resp.Code, "body=%s", resp.Body.String())
	require.Equal(t, []string{fx.stagingValue}, fx.upstream.takeKeys())

	deniedKeyChat := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": apiKeyChatToken,
		"Gram-Environment":  fx.prodEnv.Slug,
	})
	deniedKeyChatMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": apiKeyChatToken,
		"Gram-Environment":  "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, http.StatusForbidden, deniedKeyChat.Code, "body=%s", deniedKeyChat.Body.String())
	require.Equal(t, deniedKeyChat.Code, deniedKeyChatMissing.Code)
	require.Equal(t, deniedKeyChat.Body.String(), deniedKeyChatMissing.Body.String())
	require.Empty(t, fx.upstream.takeKeys())

	// Dashboard-minted chat session enforces the user's environment:read grants.
	userID := "chat-session-user-" + uuid.NewString()[:8]
	createTestUser(t, ctx, ti, userID)
	_, err = organizationsrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, organizationsrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: fx.authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(userID),
	})
	require.NoError(t, err)
	userPrincipal := urn.NewPrincipal(urn.PrincipalTypeUser, userID)
	grantPrincipal(t, ctx, ti, fx.authCtx.ActiveOrganizationID, userPrincipal, authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   fx.toolset.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	}))

	sessionID := "dash-session-" + uuid.NewString()[:8]
	userChatToken, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
		OrgID:            fx.authCtx.ActiveOrganizationID,
		ProjectID:        fx.authCtx.ProjectID.String(),
		OrganizationSlug: fx.authCtx.OrganizationSlug,
		ProjectSlug:      *fx.authCtx.ProjectSlug,
		UserID:           userID,
		SessionID:        &sessionID,
	}, "http://localhost", 3600)
	require.NoError(t, err)

	deniedUserChat := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": userChatToken,
		"Gram-Environment":  fx.prodEnv.Slug,
	})
	deniedUserChatMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": userChatToken,
		"Gram-Environment":  "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, http.StatusForbidden, deniedUserChat.Code, "body=%s", deniedUserChat.Body.String())
	require.Equal(t, deniedUserChat.Code, deniedUserChatMissing.Code)
	require.Equal(t, deniedUserChat.Body.String(), deniedUserChatMissing.Body.String())
	require.Empty(t, fx.upstream.takeKeys())

	grantPrincipal(t, ctx, ti, fx.authCtx.ActiveOrganizationID, userPrincipal, authz.NewGrantWithSelector(authz.ScopeEnvironmentRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindEnvironment,
		authz.SelectorKeyResourceID:   fx.prodEnv.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	}))

	allowedUserChat := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": userChatToken,
		"Gram-Environment":  fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusOK, allowedUserChat.Code, "body=%s", allowedUserChat.Body.String())
	require.Equal(t, []string{fx.prodValue}, fx.upstream.takeKeys())
}

func TestServePublic_EnvironmentHeader_PrincipalAgentKeyRequiresEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", noIssuer())
	callBody := makeToolsCallBody("test_tool")

	agents := agentsrepo.New(ti.conn)
	agent, err := agents.CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: fx.authCtx.ActiveOrganizationID,
		OwnerUserID:    fx.authCtx.UserID,
		ProjectID:      uuid.NullUUID{UUID: *fx.authCtx.ProjectID, Valid: true},
		Name:           "Env Header Agent " + uuid.NewString()[:8],
	})
	require.NoError(t, err)

	connectGrant := authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   fx.toolset.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	})
	projectReadGrant := authz.NewGrant(authz.ScopeProjectRead, fx.toolset.ProjectID.String())
	envReadGrant := authz.NewGrantWithSelector(authz.ScopeEnvironmentRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindEnvironment,
		authz.SelectorKeyResourceID:   fx.prodEnv.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	})

	ownerPrincipal := urn.NewPrincipal(urn.PrincipalTypeUser, fx.authCtx.UserID)
	grantPrincipal(t, ctx, ti, fx.authCtx.ActiveOrganizationID, ownerPrincipal, connectGrant)
	grantPrincipal(t, ctx, ti, fx.authCtx.ActiveOrganizationID, ownerPrincipal, projectReadGrant)
	grantPrincipal(t, ctx, ti, fx.authCtx.ActiveOrganizationID, ownerPrincipal, envReadGrant)

	connectSel, err := json.Marshal(connectGrant.Selector)
	require.NoError(t, err)
	_, err = agents.CreateAgentPolicyGrant(ctx, agentsrepo.CreateAgentPolicyGrantParams{
		OrganizationID: fx.authCtx.ActiveOrganizationID,
		AgentID:        agent.ID,
		Scope:          string(authz.ScopeMCPConnect),
		Selectors:      connectSel,
	})
	require.NoError(t, err)

	envReadSel, err := json.Marshal(envReadGrant.Selector)
	require.NoError(t, err)
	_, err = agents.CreateAgentPolicyGrant(ctx, agentsrepo.CreateAgentPolicyGrantParams{
		OrganizationID: fx.authCtx.ActiveOrganizationID,
		AgentID:        agent.ID,
		Scope:          string(authz.ScopeEnvironmentRead),
		Selectors:      envReadSel,
	})
	require.NoError(t, err)

	// Agent key delegated only mcp:connect is refused on unattached environments.
	connectOnlyKey := mintAgentKeyWithGrants(t, ctx, ti, fx.authCtx, agent.ID, []authz.Grant{connectGrant})
	deniedExisting := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + connectOnlyKey,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	deniedMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + connectOnlyKey,
		"Gram-Environment": "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, http.StatusForbidden, deniedExisting.Code, "body=%s", deniedExisting.Body.String())
	require.Equal(t, deniedExisting.Code, deniedMissing.Code)
	require.Equal(t, deniedExisting.Body.String(), deniedMissing.Body.String())
	require.Empty(t, fx.upstream.takeKeys())

	// Agent key delegated both mcp:connect and environment:read on production succeeds.
	readEnvKey := mintAgentKeyWithGrants(t, ctx, ti, fx.authCtx, agent.ID, []authz.Grant{connectGrant, envReadGrant})
	allowed := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + readEnvKey,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusOK, allowed.Code, "body=%s", allowed.Body.String())
	require.Equal(t, []string{fx.prodValue}, fx.upstream.takeKeys())
}

func mintAgentKeyWithGrants(t *testing.T, ctx context.Context, ti *testInstance, authCtx *contextvalues.AuthContext, agentID uuid.UUID, grants []authz.Grant) string {
	t.Helper()

	policy, err := runtimepolicy.NewDelegatedPolicyV1(grants)
	require.NoError(t, err)
	delegated, err := runtimepolicy.EncodeDelegatedPolicy(runtimepolicy.CurrentDelegatedPolicyVersion, policy)
	require.NoError(t, err)
	token, hash, prefix, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("test"))
	require.NoError(t, err)
	_, err = keysrepo.New(ti.conn).CreateAgentAPIKey(ctx, keysrepo.CreateAgentAPIKeyParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		CreatedByUserID:        authCtx.UserID,
		Name:                   "agent-key-" + uuid.NewString()[:8],
		KeyPrefix:              prefix,
		KeyHash:                hash,
		SubjectUrn:             pgtype.Text{String: urn.NewAgentSubject(agentID).String(), Valid: true},
		DelegatedGrants:        delegated,
		DelegatedGrantsVersion: pgtype.Int4{Int32: int32(runtimepolicy.CurrentDelegatedPolicyVersion), Valid: true},
		ExpiresAt:              pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	return token
}

func TestServePublic_EnvironmentHeader_AssistantTurnAllowsBoundEnvironmentOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", noIssuer())
	callBody := makeToolsCallBody("test_tool")

	agents := agentsrepo.New(ti.conn)
	agent, err := agents.CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: fx.authCtx.ActiveOrganizationID,
		OwnerUserID:    fx.authCtx.UserID,
		ProjectID:      uuid.NullUUID{UUID: *fx.authCtx.ProjectID, Valid: true},
		Name:           "Assistant Agent " + uuid.NewString()[:8],
	})
	require.NoError(t, err)

	connectGrant := authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   fx.toolset.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	})
	projectReadGrant := authz.NewGrant(authz.ScopeProjectRead, fx.toolset.ProjectID.String())

	ownerPrincipal := urn.NewPrincipal(urn.PrincipalTypeUser, fx.authCtx.UserID)
	grantPrincipal(t, ctx, ti, fx.authCtx.ActiveOrganizationID, ownerPrincipal, connectGrant)
	grantPrincipal(t, ctx, ti, fx.authCtx.ActiveOrganizationID, ownerPrincipal, projectReadGrant)

	connectSel, err := json.Marshal(connectGrant.Selector)
	require.NoError(t, err)
	_, err = agents.CreateAgentPolicyGrant(ctx, agentsrepo.CreateAgentPolicyGrantParams{
		OrganizationID: fx.authCtx.ActiveOrganizationID,
		AgentID:        agent.ID,
		Scope:          string(authz.ScopeMCPConnect),
		Selectors:      connectSel,
	})
	require.NoError(t, err)

	binding := seedAssistantThreadBinding(t, ctx, ti, fx.authCtx)

	_, err = assistantrepo.New(ti.conn).AddAssistantMcpServers(ctx, []assistantrepo.AddAssistantMcpServersParams{{
		AssistantID:   binding.AssistantID,
		McpServerID:   fx.toolset.ID,
		EnvironmentID: uuid.NullUUID{UUID: fx.otherEnv.ID, Valid: true},
		ProjectID:     fx.toolset.ProjectID,
	}})
	require.NoError(t, err)

	turnToken, err := ti.assistantTokens.MintTurnCredential(ctx, principalcredential.Credential{
		OrganizationID:   fx.authCtx.ActiveOrganizationID,
		ProjectID:        fx.toolset.ProjectID,
		Principal:        urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()),
		AuthorizerUserID: fx.authCtx.UserID,
	}, binding)
	require.NoError(t, err)

	// The assistant's bound environment on this server is allowed without environment:read.
	boundResp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + turnToken,
		"Gram-Environment": fx.otherEnv.Slug,
	})
	require.Equal(t, http.StatusOK, boundResp.Code, "body=%s", boundResp.Body.String())
	require.Equal(t, []string{fx.otherValue}, fx.upstream.takeKeys())

	// An unbound environment is refused identically to an unknown slug.
	deniedUnbound := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + turnToken,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	deniedMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + turnToken,
		"Gram-Environment": "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, http.StatusForbidden, deniedUnbound.Code, "body=%s", deniedUnbound.Body.String())
	require.Equal(t, deniedUnbound.Code, deniedMissing.Code)
	require.Equal(t, deniedUnbound.Body.String(), deniedMissing.Body.String())
	require.Empty(t, fx.upstream.takeKeys())
}

func TestServePublic_EnvironmentHeader_PublicServerChecksAuthenticatedCaller(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupEnvHeaderFixture(t, ctx, ti, "public", noIssuer())
	callBody := makeToolsCallBody("test_tool")

	userID := "public-mcp-user-" + uuid.NewString()[:8]
	createTestUser(t, ctx, ti, userID)
	_, err := organizationsrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, organizationsrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: fx.authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(userID),
	})
	require.NoError(t, err)
	userPrincipal := urn.NewPrincipal(urn.PrincipalTypeUser, userID)

	sessionID := "public-dash-session-" + uuid.NewString()[:8]
	userChatToken, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
		OrgID:            fx.authCtx.ActiveOrganizationID,
		ProjectID:        fx.authCtx.ProjectID.String(),
		OrganizationSlug: fx.authCtx.OrganizationSlug,
		ProjectSlug:      *fx.authCtx.ProjectSlug,
		UserID:           userID,
		SessionID:        &sessionID,
	}, "http://localhost", 3600)
	require.NoError(t, err)

	// Same-org user without environment:read is refused on unattached environments.
	deniedExisting := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": userChatToken,
		"Gram-Environment":  fx.prodEnv.Slug,
	})
	deniedMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": userChatToken,
		"Gram-Environment":  "missing-env-" + uuid.NewString()[:8],
	})
	require.Equal(t, http.StatusForbidden, deniedExisting.Code, "body=%s", deniedExisting.Body.String())
	require.Equal(t, deniedExisting.Code, deniedMissing.Code)
	require.Equal(t, deniedExisting.Body.String(), deniedMissing.Body.String())
	require.Empty(t, fx.upstream.takeKeys())

	grantPrincipal(t, ctx, ti, fx.authCtx.ActiveOrganizationID, userPrincipal, authz.NewGrantWithSelector(authz.ScopeEnvironmentRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindEnvironment,
		authz.SelectorKeyResourceID:   fx.prodEnv.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	}))

	allowed := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Gram-Chat-Session": userChatToken,
		"Gram-Environment":  fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusOK, allowed.Code, "body=%s", allowed.Body.String())
	require.Equal(t, []string{fx.prodValue}, fx.upstream.takeKeys())
}
