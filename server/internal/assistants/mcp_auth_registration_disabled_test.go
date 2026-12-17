package assistants

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/cache"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// registrationClosedMCPServer serves the OAuth discovery documents of an MCP
// server at /mcp/closed whose authorization server offers no
// registration_endpoint and no client ID metadata document support. With
// issuerAtMCPURL the issuer is the MCP URL itself, the shape of a Speakeasy
// per-endpoint issuer; otherwise it is the origin root.
func registrationClosedMCPServer(t *testing.T, issuerAtMCPURL bool) *httptest.Server {
	t.Helper()

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := server.URL
		if issuerAtMCPURL {
			issuer = server.URL + "/mcp/closed"
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              server.URL + "/mcp/closed",
				"authorization_servers": []string{issuer},
			})
		case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-authorization-server"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 issuer,
				"authorization_endpoint": server.URL + "/authorize",
				"token_endpoint":         server.URL + "/token",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// mcpAuthFlowHarness is an assistant with a live runtime token for one thread.
type mcpAuthFlowHarness struct {
	service     *Service
	projectID   uuid.UUID
	assistantID uuid.UUID
	threadID    uuid.UUID
	token       string
}

func newMCPAuthFlowHarness(t *testing.T, dbName, slug string) mcpAuthFlowHarness {
	t.Helper()

	db, err := assistantsInfra.CloneTestDatabase(t, dbName)
	require.NoError(t, err)
	project := newProvisioningProject(t, db, slug)
	seedProjectRead(t, db, "user-1", project)
	seedMCPConnect(t, db, "user-1", project)

	service := newCIMDAuthTestService(t, db)
	core := service.core
	redisClient, err := assistantsInfra.NewRedisClient(t, 0)
	require.NoError(t, err)
	engine := authz.NewEngine(testenv.NewLogger(t), db, authztest.ChallengeLoggingAlwaysDisabled, nil, authz.EngineOpts{AdmitPrincipalCredential: runtimepolicy.AdmitPrincipalCredential, AdmitWorkloadSession: runtimepolicy.AdmitWorkloadSession})
	core.assistantTokens = assistanttokens.New("test-secret", db, engine, newTestPrincipalCredentials(t, db), cache.NewRedisCacheAdapter(redisClient))
	var dispatched atomic.Pointer[string]
	core.runtime = testRuntimeBackend{backend: runtimeBackendGKE, runTurnToken: &dispatched}

	assistant, err := core.CreateAssistant(t.Context(), "org-test", project, "user-1", "Registration", "openai/gpt-4o-mini", "", nil, nil, 300, 1, StatusActive, true, nil, nil)
	require.NoError(t, err)
	thread := seedThreadWithEvent(t, db, assistant.ID, slug, slug, eventStatusPending)
	origin, err := assistantrepo.New(db).GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: project, AssistantThreadID: thread})
	require.NoError(t, err)
	_, err = core.processEventTurn(t.Context(), assistantThreadRecord{ID: thread, ProjectID: project, AssistantID: assistant.ID, SourceKind: sourceKindDashboard}, assistant, assistantRuntimeRecord{}, assistantThreadEventRecord{ID: origin.ID, EventID: origin.EventID, NormalizedPayloadJSON: []byte(`{"text":"hi","user_id":"user-1"}`)})
	require.NoError(t, err)

	return mcpAuthFlowHarness{service: service, projectID: project, assistantID: assistant.ID, threadID: thread, token: *dispatched.Load()}
}

func (h mcpAuthFlowHarness) createFlow(t *testing.T, mcpURL string) (*httptest.ResponseRecorder, error) {
	t.Helper()

	body, err := json.Marshal(createMCPAuthFlowRequest{ThreadID: h.threadID.String(), ServerID: "closed", URL: mcpURL})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/assistantMcpAuth.create", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	return w, h.service.handleCreateMCPAuthFlow(w, req)
}

// An assistant with no client on a Speakeasy MCP sign-in that turned
// registration off is refused, and told the setting an admin can change. The
// issuer is on a configured Speakeasy origin, here standing in for the
// authentication host.
func TestCreateMCPAuthFlowRefusesWhenSpeakeasyRegistrationIsDisabled(t *testing.T) {
	t.Parallel()

	h := newMCPAuthFlowHarness(t, "assistants_mcp_auth_registration_disabled", "dcr-off")
	mcp := registrationClosedMCPServer(t, false)
	h.service.core.SetSpeakeasyIssuerOrigins([]string{mcp.URL})

	_, err := h.createFlow(t, mcp.URL+"/mcp/closed")
	require.ErrorIs(t, err, errMCPRegistrationUnavailable)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
	require.Equal(t, mcpSpeakeasyRegistrationDisabledMessage, shareable.Error())
}

// An authorization server on an origin Speakeasy does not control gets the
// neutral message even when its issuer has the shape of a Speakeasy
// per-endpoint issuer, and is not a server error.
func TestCreateMCPAuthFlowRefusesWhenExternalServerOffersNoRegistration(t *testing.T) {
	t.Parallel()

	h := newMCPAuthFlowHarness(t, "assistants_mcp_auth_registration_external", "dcr-ext")
	mcp := registrationClosedMCPServer(t, true)

	_, err := h.createFlow(t, mcp.URL+"/mcp/closed")
	require.ErrorIs(t, err, errMCPRegistrationUnavailable)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeFailedPrecondition, shareable.Code)
	require.Equal(t, mcpRegistrationNotAllowedMessage, shareable.Error())
	require.NotContains(t, shareable.Error(), "MCP sign-in settings")
}

func TestIsSpeakeasyIssuer(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_speakeasy_issuer")
	require.NoError(t, err)
	service := newCIMDAuthTestService(t, conn)
	service.core.SetSpeakeasyIssuerOrigins([]string{"https://auth.example.com", ""})

	queries := customdomainsrepo.New(conn)
	// One custom domain per organization.
	for domain, org := range map[string]string{"mcp.acme.example": "org-test", "pending.acme.example": "org-pending"} {
		ready := org == "org-test"
		created, err := queries.CreateCustomDomain(t.Context(), customdomainsrepo.CreateCustomDomainParams{
			OrganizationID: org, Domain: domain, IngressName: pgtype.Text{}, CertSecretName: pgtype.Text{},
			ProvisionerKind: "ingress", IpAllowlist: []string{},
		})
		require.NoError(t, err)
		_, err = queries.UpdateCustomDomain(t.Context(), customdomainsrepo.UpdateCustomDomainParams{
			Verified: ready, Activated: ready,
			IngressName: pgtype.Text{}, CertSecretName: pgtype.Text{}, ProvisionerKind: "ingress", ID: created.ID,
		})
		require.NoError(t, err)
	}

	for issuer, want := range map[string]bool{
		"https://gram.example.com/mcp/linear":       true,
		"https://gram.example.com/oauth/usi/abc123": true,
		"https://GRAM.example.com:443/mcp/linear":   true,
		"https://auth.example.com/mcp/linear":       true,
		"https://mcp.acme.example/mcp/linear":       true,
		"https://pending.acme.example/mcp/linear":   false,
		"https://mcp.acme.example:8443/mcp/linear":  false,
		"https://idp.example.org/mcp/linear":        false,
		"http://gram.example.com/mcp/linear":        false,
		"https://gram.example.com.evil.test/mcp/x":  false,
		"://not a url": false,
	} {
		require.Equal(t, want, service.core.isSpeakeasyIssuer(t.Context(), issuer), issuer)
	}
}

// An explicit access_denied from /register is forbidden for any server, with
// the Speakeasy advice only for a Speakeasy issuer.
func TestMCPRegistrationRefusal(t *testing.T) {
	t.Parallel()

	refusal, ok := mcpRegistrationRefusal(errMCPRegistrationDisabled, false)
	require.True(t, ok)
	require.Equal(t, oops.CodeForbidden, refusal.Code)
	require.Equal(t, mcpRegistrationNotAllowedMessage, refusal.Error())

	refusal, ok = mcpRegistrationRefusal(errMCPRegistrationDisabled, true)
	require.True(t, ok)
	require.Equal(t, oops.CodeForbidden, refusal.Code)
	require.Equal(t, mcpSpeakeasyRegistrationDisabledMessage, refusal.Error())

	_, ok = mcpRegistrationRefusal(errors.New("registration failed: status=500"), true)
	require.False(t, ok)
}

// An assistant that registered before the server stopped advertising
// registration keeps its client: turning registration off stops new clients
// only.
func TestCreateMCPAuthFlowReusesAStoredClientWhenRegistrationIsDisabled(t *testing.T) {
	t.Parallel()

	h := newMCPAuthFlowHarness(t, "assistants_mcp_auth_registration_kept", "dcr-kept")
	mcp := registrationClosedMCPServer(t, true)

	registrationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mcpAuthClientRegistrationResponse{ClientID: "registered-before", ClientSecret: "secret", ClientSecretExpiresAt: 0})
	}))
	t.Cleanup(registrationServer.Close)
	_, err := h.service.getOrRegisterMCPAuthClient(t.Context(), h.projectID, h.assistantID, mcp.URL+"/mcp/closed", registrationServer.URL, h.service.core.mcpAuthRedirectURI(h.assistantID), mcpAuthCIMDOff)
	require.NoError(t, err)

	w, err := h.createFlow(t, mcp.URL+"/mcp/closed")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var response createMCPAuthFlowResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Contains(t, response.AuthURL, "client_id=registered-before")
}
