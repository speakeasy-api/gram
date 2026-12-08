package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	mcpendpoints_repo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	remotemcp_repo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// noConnectConsent is an MCP client's consent challenge for a proxied server
// whose typed personal client the person signed in to earlier. The person is
// an organization member with no grants of their own.
type noConnectConsent struct {
	consentActionFixture

	member       *validationMember
	registration uuid.UUID
	authClient   uuid.UUID
}

func seedNoConnectConsent(t *testing.T, visibility string) noConnectConsent {
	t.Helper()
	member := newValidationMember(t)
	ctx, fx := standaloneConsent(t, "no-connect", member.url, func(ctx context.Context, ti *testInstance, projectID, issuerID uuid.UUID, slug string) uuid.UUID {
		remote, err := remotemcp_repo.New(ti.conn).CreateServer(ctx, remotemcp_repo.CreateServerParams{ID: uuid.New(), ProjectID: projectID, TransportType: "streamable-http", Url: member.url})
		require.NoError(t, err)
		server, err := mcpservers_repo.New(ti.conn).CreateMCPServer(ctx, mcpservers_repo.CreateMCPServerParams{
			ID: uuid.New(), ProjectID: projectID, Name: conv.ToPGText(slug), Slug: conv.ToPGText(slug),
			RemoteMcpServerID: conv.ToNullUUID(remote.ID), Visibility: visibility, UserSessionIssuerID: conv.ToNullUUID(issuerID),
		})
		require.NoError(t, err)
		return server.ID
	})
	fx.endpoint.IsPublic = visibility == mcpservers.VisibilityPublic
	_, err := mcpendpoints_repo.New(fx.ti.conn).CreateMCPEndpoint(ctx, mcpendpoints_repo.CreateMCPEndpointParams{
		ProjectID: fx.projectID, CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, McpServerID: fx.endpoint.McpServerID,
		MetaMcpServerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, Slug: fx.endpoint.Slug,
	})
	require.NoError(t, err)
	state, err := fx.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	state.Endpoint.McpServerID = fx.endpoint.McpServerID
	state.FlowID = uuid.NewString()
	require.NoError(t, fx.ti.authnChallengeCache.Store(ctx, state))

	registration := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "no-connect-"+uuid.NewString()[:8], "")
	authClient := seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, registration, authz.AuthClientTypeRemoteSession)
	insertQualifiedRemoteSessionToken(t, ctx, fx.ti, fx.shared, registration, fx.subject, "token-no-connect", member.url)
	return noConnectConsent{consentActionFixture: fx, member: member, registration: registration, authClient: authClient}
}

// renderBrowser GETs the connect page as a browser does, with no grants
// loaded on the request.
func (fx noConnectConsent) renderBrowser(t *testing.T) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/"+fx.endpoint.Slug+"/connect?state="+fx.stateID, nil)
	w := httptest.NewRecorder()
	oops.BrowserErrHandle(testenv.NewLogger(t), func(w http.ResponseWriter, r *http.Request) error {
		return fx.ti.service.ServeConsent(w, r, fx.endpoint)
	}).ServeHTTP(w, req)
	return w.Code, strings.ReplaceAll(strings.Join(strings.Fields(w.Body.String()), " "), "&#39;", "'")
}

// previewTools lists the server's tools through the consent island's transport.
func (fx noConnectConsent) previewTools(t *testing.T) error {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Gram-Consent-State", fx.stateID)
	req.Header.Set("Gram-Consent-Csrf", "csrf-token")
	req.Header.Set("Gram-Consent-Inventory-Attempt", uuid.NewString())
	req.Header.Set("Gram-Consent-Auth-Client", fx.authClient.String())
	return fx.ti.service.ServeConsentMCP(httptest.NewRecorder(), req, fx.endpoint)
}

func (fx noConnectConsent) validation() validationFixture {
	return validationFixture{ti: fx.ti, reader: nil, endpoint: fx.endpoint, stateID: fx.stateID, subject: fx.subject, member: fx.member, clientID: fx.registration, name: fx.endpoint.Slug, server: ""}
}

func (fx noConnectConsent) grantConnect(t *testing.T, resourceID string) {
	t.Helper()
	seedPrincipalGrant(t, t.Context(), fx.ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, fx.subject.ID), authz.ScopeMCPConnect, resourceID)
}

// requireConnectPage asserts the full connect page with its Verify control and tool picker.
func requireConnectPage(t *testing.T, status int, page string) {
	t.Helper()
	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, "data-validate-link")
	require.Contains(t, page, "Tool access")
	require.NotContains(t, page, "You don't have access")
}

// A member without mcp:connect on a private server gets the no-access page,
// with the reference of the row recorded for their admin, and nothing to act on.
func TestConsentNoConnect_PrivateServerShowsNoAccessPage(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	rec := recordConnections(t, fx.ti)

	status, page := fx.renderBrowser(t)

	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, page, "You don't have access to")
	advice := strings.Index(page, "Ask your IT administrators for access, or request it here.")
	require.Positive(t, advice)
	require.Greater(t, strings.Index(page, "Request access</a"), advice, "the button sits under the advice")
	require.Less(t, strings.Index(page, "Request access</a"), strings.Index(page, "Technical details"))
	require.NotContains(t, page, "data-validate-link")
	require.NotContains(t, page, "data-connect-link")
	require.NotContains(t, page, "Tool access")
	row := rec.RequireStep(mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.CodeNoServerAccess)
	require.Equal(t, "admin", row.WhoFixes)
	require.Contains(t, page, "Reference: <span class=\"font-mono break-all\">"+row.AttemptID.String()+"</span>")
	require.Empty(t, fx.member.drain(), "the page must not dial the server")
}

// Verify, posted from a page rendered before access was taken away, answers
// at once with the not-allowed page and records the refusal for the admin.
func TestConsentNoConnect_VerifyRefusedRecordsAdminRow(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	rec := recordConnections(t, fx.ti)

	status, page := postValidatePage(t, t.Context(), fx.validation(), fx.registration)

	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, page, "Ask your IT administrators for access.")
	row := rec.RequireStep(mcpconnectionattempts.StepProviderSignIn, mcpconnectionattempts.CodeNoServerAccess)
	require.Equal(t, "admin", row.WhoFixes)
	require.Empty(t, fx.member.drain(), "a refused Verify must not dial the server")
}

// The tool preview, from a page rendered before access was taken away, is
// refused and recorded for the admin.
func TestConsentNoConnect_ToolPreviewRefusedRecordsAdminRow(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	rec := recordConnections(t, fx.ti)

	err := fx.previewTools(t)

	require.True(t, mcpaccess.IsServerPermissionDenied(err), "%v", err)
	row := rec.RequireStep(mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.CodeNoServerAccess)
	require.Equal(t, "admin", row.WhoFixes)
	require.Empty(t, fx.member.drain(), "a refused preview must not dial the server")
}

func TestConsentNoConnect_PersonWithAccessGetsConnectPage(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.grantConnect(t, fx.endpoint.McpServerID.UUID.String())
	rec := recordConnections(t, fx.ti)

	status, page := fx.renderBrowser(t)

	requireConnectPage(t, status, page)
	require.NoError(t, fx.previewTools(t))
	for _, row := range rec.Rows() {
		require.NotEqual(t, mcpconnectionattempts.CodeNoServerAccess.String(), row.Reason)
	}
}

// A grant on every server, as an admin's role carries, keeps the page.
func TestConsentNoConnect_OrganizationWideGrantGetsConnectPage(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.grantConnect(t, authz.WildcardResource)

	status, page := fx.renderBrowser(t)

	requireConnectPage(t, status, page)
}

func TestConsentNoConnect_PublicServerNeedsNoGrant(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPublic)
	rec := recordConnections(t, fx.ti)

	status, page := fx.renderBrowser(t)

	requireConnectPage(t, status, page)
	for _, row := range rec.Rows() {
		require.NotEqual(t, mcpconnectionattempts.CodeNoServerAccess.String(), row.Reason)
	}
}

// serveAgentConsentBrowser GETs an agent consent page with no grants loaded on
// the request.
func serveAgentConsentBrowser(t *testing.T, ti *testInstance, fx agentConsentFixture) (int, string) {
	t.Helper()
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", fx.toolset.McpSlug.String)
	req := httptest.NewRequestWithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx), http.MethodGet, "/mcp/"+fx.toolset.McpSlug.String+"/connect?state="+fx.stateID, nil)
	w := httptest.NewRecorder()
	oops.BrowserErrHandle(testenv.NewLogger(t), ti.service.HandleConsent).ServeHTTP(w, req)
	return w.Code, strings.ReplaceAll(strings.Join(strings.Fields(w.Body.String()), " "), "&#39;", "'")
}

// A person approving for an agent keeps the page while an agent they may
// authorize can connect, even without access of their own. Without one, the
// page says they don't have access.
func TestConsentNoConnect_AgentAuthorizerKeepsPageWhileAnAgentCanConnect(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	seedUserMCPConnectGrant(t, ctx, ti.conn, fx.orgID, fx.userID, fx.target.MCPResourceID.String())
	agent := createConsentAgent(t, ctx, ti, fx, "Delegated agent")
	seedPrincipalMCPConnectGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), fx.target.MCPResourceID)

	authorizerID := seedConsentMember(t, ctx, ti, fx.orgID)
	state, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	subject := urn.NewUserSubject(authorizerID)
	state.AuthorizerUserID = authorizerID
	state.Subject = &subject
	require.NoError(t, ti.authnChallengeCache.Store(ctx, state))
	grantID := seedPrincipalGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, authorizerID), authz.ScopeAgentAuthorize, agent.ID.String())

	status, page := serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, agent.Name)

	rows, err := accessrepo.New(ti.conn).DeletePrincipalGrant(ctx, accessrepo.DeletePrincipalGrantParams{ID: grantID, OrganizationID: fx.orgID})
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)
	status, page = serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, page, "You don't have access to")
	require.NotContains(t, page, agent.Name)
}

// A hosted private server's connect page decides the same grant serving does.
func TestConsentNoConnect_HostedPrivateServer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	member := seedConsentMember(t, ctx, ti, fx.orgID)
	state, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	subject := urn.NewUserSubject(member)
	state.AuthorizerUserID = ""
	state.AgentAuthorizationTarget = nil
	state.Subject = &subject
	require.NoError(t, ti.authnChallengeCache.Store(ctx, state))

	status, page := serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, page, "You don't have access to")

	seedUserMCPConnectGrant(t, ctx, ti.conn, fx.orgID, member, fx.target.MCPResourceID.String())
	status, page = serveAgentConsentBrowser(t, ti, fx)
	require.Equal(t, http.StatusOK, status, page)
	require.NotContains(t, page, "You don't have access")
}
