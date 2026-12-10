package mcp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	mcpendpoints_repo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
	users_repo "github.com/speakeasy-api/gram/server/internal/users/repo"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// reasonsAt lists the reasons recorded at step.
func reasonsAt(rec *mcpconnectionattemptstest.Recording, step mcpconnectionattempts.Step) []string {
	var reasons []string
	for _, row := range rec.Rows() {
		if row.Step == step.String() {
			reasons = append(reasons, row.Reason)
		}
	}
	return reasons
}

// postAgentFixtureConsent posts an approval on the agent fixture's page with no
// grants loaded on the request, through the browser error handler.
func postAgentFixtureConsent(t *testing.T, ti *testInstance, fx agentConsentFixture, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	form.Set("state", fx.stateID)
	form.Set("csrf_token", fx.csrf)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", fx.toolset.McpSlug.String)
	req := httptest.NewRequestWithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx), http.MethodPost, "/mcp/"+fx.toolset.McpSlug.String+"/connect", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	oops.BrowserErrHandle(testenv.NewLogger(t), ti.service.HandleConsent).ServeHTTP(w, req)
	return w
}

// setAgentFixtureSubject makes subject the person on the agent fixture's
// page; agents is whether they approve for agents.
func setAgentFixtureSubject(t *testing.T, ctx context.Context, ti *testInstance, fx agentConsentFixture, subjectID string, agents bool) {
	t.Helper()
	state, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	subject := urn.NewUserSubject(subjectID)
	state.Subject = &subject
	state.FlowID = uuid.NewString()
	state.AuthorizerUserID = ""
	if agents {
		state.AuthorizerUserID = subjectID
	} else {
		state.AgentAuthorizationTarget = nil
	}
	require.NoError(t, ti.authnChallengeCache.Store(ctx, state))
}

// A person approving for an agent, without access of their own, opens the page
// and approves for the agent. Opening it starts no tool list of their own and
// records no refusal, and approving for themselves is refused.
func TestConsentNoConnect_AgentDelegateApprovesOnlyForTheAgent(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	seedUserMCPConnectGrant(t, ctx, ti.conn, fx.orgID, fx.userID, fx.target.MCPResourceID.String())
	agent := createConsentAgent(t, ctx, ti, fx, "Delegated agent")
	seedPrincipalMCPConnectGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), fx.target.MCPResourceID)
	delegate := seedConsentMember(t, ctx, ti, fx.orgID)
	seedPrincipalGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, delegate), authz.ScopeAgentAuthorize, agent.ID.String())
	setAgentFixtureSubject(t, ctx, ti, fx, delegate, true)
	rec := recordConnections(t, ti)

	status, page := serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, agent.Name)
	require.Contains(t, page, "You don't have access to this MCP server yourself. You can authorize an agent instead, or ask your IT administrators for access.")
	require.NotContains(t, page, "consent-tools-root", "no tool list of the person's own starts")
	require.NotContains(t, reasonsAt(rec, mcpconnectionattempts.StepInboundConsent), mcpconnectionattempts.CodeNoServerAccess.String())

	w := postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve"}, "tool_filtering": {"off"}})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, w.Header().Get("Location"))
	require.Contains(t, reasonsAt(rec, mcpconnectionattempts.StepInboundConsent), mcpconnectionattempts.CodeNoServerAccess.String())

	w = postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve_agent"}, "agent_id": {agent.ID.String()}})
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	redirect, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(redirect.Query().Get("code"), "agent-v1."))
}

// Access taken away after the page rendered: approving for themselves issues
// no code, keeps the page's state and records the refusal.
func TestConsentNoConnect_ApprovalAfterAccessIsRevokedIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	member := seedConsentMember(t, ctx, ti, fx.orgID)
	grant := seedPrincipalGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, member), authz.ScopeMCPConnect, fx.target.MCPResourceID.String())
	setAgentFixtureSubject(t, ctx, ti, fx, member, false)
	rec := recordConnections(t, ti)

	status, page := serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusOK, status, page)
	_, err := accessrepo.New(ti.conn).DeletePrincipalGrant(ctx, accessrepo.DeletePrincipalGrantParams{ID: grant, OrganizationID: fx.orgID})
	require.NoError(t, err)

	w := postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve"}, "tool_filtering": {"off"}})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, w.Header().Get("Location"), "no code goes back to the client")
	require.Contains(t, w.Body.String(), "have access to")
	_, err = ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err, "the refusal keeps the page's state")
	require.Contains(t, reasonsAt(rec, mcpconnectionattempts.StepInboundConsent), mcpconnectionattempts.CodeNoServerAccess.String())
	for _, row := range rec.Rows() {
		require.NotEqual(t, "complete", row.StepResult, "nothing was approved")
	}
}

// A person staff blocked gets the refusal sign-in gives a blocked person, even
// with access, and nothing of the page.
func TestConsentNoConnect_BlockedPersonIsRefused(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.grantConnect(t, fx.endpoint.McpServerID.UUID.String())
	require.NoError(t, users_repo.New(fx.ti.conn).SetUserBlacklisted(t.Context(), users_repo.SetUserBlacklistedParams{Blacklisted: true, ID: fx.subject.ID}))
	userblock.Forget(fx.ti.conn)
	rec := recordConnections(t, fx.ti)

	status, page := fx.renderBrowser(t)

	require.Equal(t, http.StatusBadRequest, status)
	require.NotContains(t, page, "data-validate-link")
	require.NotContains(t, page, "Tool access")
	row := rec.RequireStep(mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.CodeSignInProviderError)
	require.Equal(t, "code_rejected", row.SubReason)
	require.Empty(t, fx.member.drain())
}

// When the person's grants can't be read, the page renders as before: an
// outage is not a refusal.
func TestConsentNoConnect_GrantOutageIsNotARefusal(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.ti.service.SetAuthzEngine(failingAuthzEngine(t))
	rec := recordConnections(t, fx.ti)

	_, page := fx.renderBrowser(t)

	require.NotContains(t, page, "You don't have access")
	for _, row := range rec.Rows() {
		require.NotEqual(t, mcpconnectionattempts.CodeNoServerAccess.String(), row.Reason)
	}
}

// consentMCP sends one consent transport request for a preview attempt.
func (fx noConnectConsent) consentMCP(t *testing.T, method, body, attempt, session string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "/mcp/"+fx.endpoint.Slug+"/connect/mcp", strings.NewReader(body))
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Gram-Consent-State", fx.stateID)
	req.Header.Set("Gram-Consent-Csrf", "csrf-token")
	req.Header.Set("Gram-Consent-Inventory-Attempt", attempt)
	req.Header.Set("Gram-Consent-Auth-Client", fx.authClient.String())
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	w := httptest.NewRecorder()
	return w, fx.ti.service.ServeConsentMCP(w, req, fx.endpoint)
}

// Access taken away after the preview started: the refused list records one
// row, and the cleanup that follows records nothing.
func TestConsentNoConnect_PreviewRefusalIsRecordedOnce(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	grant := seedPrincipalGrant(t, t.Context(), fx.ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, fx.subject.ID), authz.ScopeMCPConnect, fx.endpoint.McpServerID.UUID.String())
	rec := recordConnections(t, fx.ti)
	attempt := uuid.NewString()

	w, err := fx.consentMCP(t, http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"island","version":"1"}}}`, attempt, "")
	require.NoError(t, err)
	session := w.Header().Get("Mcp-Session-Id")
	require.NotEmpty(t, session)
	_, err = accessrepo.New(fx.ti.conn).DeletePrincipalGrant(t.Context(), accessrepo.DeletePrincipalGrantParams{ID: grant, OrganizationID: fx.orgID})
	require.NoError(t, err)

	w, err = fx.consentMCP(t, http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, attempt, session)
	require.True(t, mcpaccess.IsServerPermissionDenied(err), "%v", err)
	require.Equal(t, "server", w.Header().Get("Gram-Consent-Access-Denied"), "the island is told what the person lacks")
	w, err = fx.consentMCP(t, http.MethodDelete, "", attempt, session)
	require.True(t, mcpaccess.IsServerPermissionDenied(err), "the cleanup is refused too: %v", err)
	require.Empty(t, w.Header().Get("Gram-Consent-Access-Denied"))

	refusals := 0
	for _, reason := range reasonsAt(rec, mcpconnectionattempts.StepInboundConsent) {
		if reason == mcpconnectionattempts.CodeNoServerAccess.String() {
			refusals++
		}
	}
	require.Equal(t, 1, refusals)
}

// A hosted server reached through a wrapper whose id differs from its toolset's:
// the page decides the grant on the id serving decides it on, the wrapper's.
func TestConsentNoConnect_HostedWrapperDecidesOnTheWrapperID(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	projectID, orgID := *authCtx.ProjectID, authCtx.ActiveOrganizationID
	issuer := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	slug := "wrapped-" + uuid.NewString()[:8]
	toolset := createUnhostedToolset(t, ctx, ti, authCtx, slug+"-toolset")
	wrapper, err := mcpservers_repo.New(ti.conn).CreateMCPServer(ctx, mcpservers_repo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: projectID, Name: conv.ToPGText(slug), Slug: conv.ToPGText(slug),
		ToolsetID: conv.ToNullUUID(toolset.ID), Visibility: mcpservers.VisibilityPrivate, UserSessionIssuerID: conv.ToNullUUID(issuer),
	})
	require.NoError(t, err)
	require.NotEqual(t, toolset.ID, wrapper.ID)
	markHostedInboundOnly(t, ctx, ti.conn, wrapper.ID)
	_, err = mcpendpoints_repo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpoints_repo.CreateMCPEndpointParams{
		ProjectID: projectID, CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, McpServerID: conv.ToNullUUID(wrapper.ID),
		MetaMcpServerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, Slug: slug,
	})
	require.NoError(t, err)
	member := seedConsentMember(t, ctx, ti, orgID)
	subject := urn.NewUserSubject(member)
	client := registerHostedConsentClient(t, ctx, ti, issuer)
	stateID := uuid.NewString()
	require.NoError(t, ti.authnChallengeCache.Store(ctx, mcp.AuthnChallengeState{
		ID: stateID, UserSessionIssuerID: issuer, Endpoint: mcp.EndpointRef{McpSlug: slug, McpServerID: conv.ToNullUUID(wrapper.ID), RouteBase: mcproute.MCP, CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}},
		ClientID: client, RedirectURI: "http://localhost:3000/callback", CSRFToken: "csrf-token", Subject: &subject, FlowID: uuid.NewString(),
	}))
	render := func() int {
		fx := agentConsentFixture{toolset: hostedToolset{Toolset: toolset, McpSlug: pgtype.Text{String: slug, Valid: true}, CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, UserSessionIssuerID: conv.ToNullUUID(issuer)}, stateID: stateID}
		status, _ := serveAgentConsentBrowser(t, ti, fx)
		return status
	}
	serve := func() error {
		bearer := mintUserSessionBearerForSubject(t, ti, hostedToolset{Toolset: toolset, McpSlug: pgtype.Text{String: slug, Valid: true}, CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, UserSessionIssuerID: conv.ToNullUUID(issuer)}, subject)
		_, err := servePublicHTTP(t, t.Context(), ti, slug, makeInitializeBody(), bearer, nil)
		return err
	}

	toolsetGrant := seedPrincipalGrant(t, ctx, ti, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, member), authz.ScopeMCPConnect, toolset.ID.String())
	require.Equal(t, http.StatusForbidden, render(), "a grant on the toolset id alone does not open the page")
	require.True(t, mcpaccess.IsServerPermissionDenied(serve()), "nor serving")

	_, err = accessrepo.New(ti.conn).DeletePrincipalGrant(ctx, accessrepo.DeletePrincipalGrantParams{ID: toolsetGrant, OrganizationID: orgID})
	require.NoError(t, err)
	seedPrincipalGrant(t, ctx, ti, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, member), authz.ScopeMCPConnect, wrapper.ID.String())
	require.Equal(t, http.StatusOK, render(), "a grant on the wrapper id opens the page")
	require.NoError(t, serve(), "and serving")
}

// registerHostedConsentClient registers an MCP client with issuer and returns its client id.
func registerHostedConsentClient(t *testing.T, ctx context.Context, ti *testInstance, issuer uuid.UUID) string {
	t.Helper()
	client, err := usersessions_repo.New(ti.conn).CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
		UserSessionIssuerID:     issuer,
		ClientID:                "wrapped-client-" + uuid.NewString()[:8],
		ClientSecretHash:        pgtype.Text{String: "", Valid: false},
		ClientName:              "Wrapped client",
		RedirectUris:            []string{"http://localhost:3000/callback"},
		ClientSecretExpiresAt:   pgtype.Timestamptz{},
		TokenEndpointAuthMethod: "none",
		ClientJwks:              nil,
		ClientJwksUri:           pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	return client.ClientID
}

// When the agent lookup fails, the page still renders, but a person whose own
// access is gone can't approve for themselves; an agent approval checks the
// agent again itself.
func TestConsentNoConnect_SelfApprovalRefusedDuringAgentLookupOutage(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	member := seedConsentMember(t, ctx, ti, fx.orgID)
	grant := seedPrincipalGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, member), authz.ScopeMCPConnect, fx.target.MCPResourceID.String())
	setAgentFixtureSubject(t, ctx, ti, fx, member, true)
	rec := recordConnections(t, ti)

	status, page := serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusOK, status, page)
	_, err := accessrepo.New(ti.conn).DeletePrincipalGrant(ctx, accessrepo.DeletePrincipalGrantParams{ID: grant, OrganizationID: fx.orgID})
	require.NoError(t, err)
	ti.service.FailConsentAgentLookup(errors.New("agent lookup unavailable"))

	status, page = serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusOK, status, "an unknown agent answer renders the page as before")
	require.NotContains(t, page, "You don't have access to this MCP server.")
	require.NotContains(t, reasonsAt(rec, mcpconnectionattempts.StepInboundConsent), mcpconnectionattempts.CodeNoServerAccess.String())

	w := postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve"}, "tool_filtering": {"off"}})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, w.Header().Get("Location"), "no code goes back to the client")
	_, err = ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err, "nothing was approved, so the page's state is kept")
	require.Contains(t, reasonsAt(rec, mcpconnectionattempts.StepInboundConsent), mcpconnectionattempts.CodeNoServerAccess.String())

	w = postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve_agent"}, "agent_id": {uuid.NewString()}})
	require.Empty(t, w.Header().Get("Location"), "an agent the approval could not check is not approved")
	require.GreaterOrEqual(t, w.Code, http.StatusBadRequest)
}

// Keeping server access but losing the selected connection: the preview says
// so and records one refusal, as Verify does; the cleanup records nothing.
func TestConsentNoConnect_PreviewRecordsConnectionRefusalOnce(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.grantConnect(t, fx.endpoint.McpServerID.UUID.String())
	rec := recordConnections(t, fx.ti)
	attempt := uuid.NewString()

	w, err := fx.consentMCP(t, http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"island","version":"1"}}}`, attempt, "")
	require.NoError(t, err)
	session := w.Header().Get("Mcp-Session-Id")
	fx.ti.service.SetAuthClientPermitted(false)

	w, err = fx.consentMCP(t, http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, attempt, session)
	require.Error(t, err)
	require.Contains(t, err.Error(), "You don't have access to the connection this server uses.")
	require.Equal(t, "connection", w.Header().Get("Gram-Consent-Access-Denied"))
	_, _ = fx.consentMCP(t, http.MethodDelete, "", attempt, session)

	refusals := 0
	for _, reason := range reasonsAt(rec, mcpconnectionattempts.StepInboundConsent) {
		if reason == mcpconnectionattempts.CodeNoServerAccess.String() {
			refusals++
		}
	}
	require.Equal(t, 1, refusals)
}

// While the person's own access can't be checked, approving for themselves
// asks them to try again and keeps the page; once the check works the revoked
// person is refused.
func TestConsentNoConnect_SelfApprovalWaitsWhileAccessCannotBeChecked(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	member := seedConsentMember(t, ctx, ti, fx.orgID)
	grant := seedPrincipalGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, member), authz.ScopeMCPConnect, fx.target.MCPResourceID.String())
	setAgentFixtureSubject(t, ctx, ti, fx, member, false)
	rec := recordConnections(t, ti)

	status, page := serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusOK, status, page)
	_, err := accessrepo.New(ti.conn).DeletePrincipalGrant(ctx, accessrepo.DeletePrincipalGrantParams{ID: grant, OrganizationID: fx.orgID})
	require.NoError(t, err)

	ti.service.SetAuthzEngine(failingAuthzEngine(t))
	w := postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve"}, "tool_filtering": {"off"}})
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "check your access", "the access check is what asked for a retry")
	require.Empty(t, w.Header().Get("Location"))
	_, err = ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err, "the page's state is kept for the retry")
	require.NotContains(t, reasonsAt(rec, mcpconnectionattempts.StepInboundConsent), mcpconnectionattempts.CodeNoServerAccess.String())

	ti.service.SetAuthzEngine(ti.authzEngine)
	w = postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve"}, "tool_filtering": {"off"}})
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Empty(t, w.Header().Get("Location"))
	require.Contains(t, reasonsAt(rec, mcpconnectionattempts.StepInboundConsent), mcpconnectionattempts.CodeNoServerAccess.String())
}

// A person who has access gets the same "try again" while their access can't
// be checked, records no refusal, and gets a code on the retry.
func TestConsentNoConnect_PersonWithAccessRetriesAfterACheckOutage(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	member := seedConsentMember(t, ctx, ti, fx.orgID)
	seedPrincipalGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, member), authz.ScopeMCPConnect, fx.target.MCPResourceID.String())
	setAgentFixtureSubject(t, ctx, ti, fx, member, false)
	rec := recordConnections(t, ti)

	ti.service.SetAuthzEngine(failingAuthzEngine(t))
	w := postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve"}, "tool_filtering": {"off"}})
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "check your access", "the access check is what asked for a retry")
	require.Empty(t, w.Header().Get("Location"))
	require.NotContains(t, reasonsAt(rec, mcpconnectionattempts.StepInboundConsent), mcpconnectionattempts.CodeNoServerAccess.String())

	ti.service.SetAuthzEngine(ti.authzEngine)
	w = postAgentFixtureConsent(t, ti, fx, url.Values{"action": {"approve"}, "tool_filtering": {"off"}})
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	redirect, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	require.NotEmpty(t, redirect.Query().Get("code"))
}

// A person who may use none of the server's connections is told that, not
// that the server's configuration changed.
func TestConsentNoConnect_PreviewWithoutConnectionAccessSaysSo(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.grantConnect(t, fx.endpoint.McpServerID.UUID.String())
	fx.ti.service.SetAuthClientPermitted(false)

	// The page offers no credential to post, so the island posts none.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"island","version":"1"}}}`))
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Gram-Consent-State", fx.stateID)
	req.Header.Set("Gram-Consent-Csrf", "csrf-token")
	req.Header.Set("Gram-Consent-Inventory-Attempt", uuid.NewString())
	w := httptest.NewRecorder()
	err := fx.ti.service.ServeConsentMCP(w, req, fx.endpoint)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "can no longer be used")
	require.Contains(t, err.Error(), "You don't have access to the connection this server uses.")
	require.Equal(t, "connection", w.Header().Get("Gram-Consent-Access-Denied"))
}

// With nothing usable connected, the preview asks for a connection rather than a reload:
// whether the only connection is gone or refused.
func TestConsentPreview_NothingConnectedAsksForAConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, fx noConnectConsent)
	}{
		{name: "removed", arrange: func(t *testing.T, fx noConnectConsent) {
			t.Helper()
			_, err := remotesessions_repo.New(fx.ti.conn).SoftDeleteRemoteSessionsByClientID(t.Context(), remotesessions_repo.SoftDeleteRemoteSessionsByClientIDParams{EndedReason: "", RemoteSessionClientID: fx.registration})
			require.NoError(t, err)
		}},
		{name: "refused by the server", arrange: func(t *testing.T, fx noConnectConsent) {
			t.Helper()
			_, err := fx.ti.conn.Exec(t.Context(), "UPDATE remote_sessions SET validation_status = 'rejected_by_member', last_validated_at = now() WHERE remote_session_client_id = $1 AND deleted IS FALSE", fx.registration) //nolint:glint // notestingrawsql: records the probe's refusal without running a probe
			require.NoError(t, err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
			fx.grantConnect(t, fx.endpoint.McpServerID.UUID.String())
			tc.arrange(t, fx)
			requirePreviewConflict(t, fx)
		})
	}
}

func requirePreviewConflict(t *testing.T, fx noConnectConsent) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"island","version":"1"}}}`))
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Gram-Consent-State", fx.stateID)
	req.Header.Set("Gram-Consent-Csrf", "csrf-token")
	req.Header.Set("Gram-Consent-Inventory-Attempt", uuid.NewString())
	err := fx.ti.service.ServeConsentMCP(httptest.NewRecorder(), req, fx.endpoint)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeConflict, shareable.Code)
}
