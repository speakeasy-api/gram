package assistants

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// registrationClosedMCPServer serves the OAuth discovery documents of a hosted
// MCP server whose sign-in has dynamic client registration turned off: no
// registration_endpoint and no client ID metadata document support.
func registrationClosedMCPServer(t *testing.T) *httptest.Server {
	t.Helper()

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              server.URL + "/mcp/closed",
				"authorization_servers": []string{server.URL},
			})
		case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-authorization-server"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 server.URL,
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
	_, err = core.processEventTurn(t.Context(), assistantThreadRecord{ID: thread, ProjectID: project, AssistantID: assistant.ID, SourceKind: sourceKindDashboard}, assistant, assistantRuntimeRecord{}, assistantThreadEventRecord{ID: uuid.New(), EventID: uuid.NewString(), NormalizedPayloadJSON: []byte(`{"text":"hi","user_id":"user-1"}`)})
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

// An assistant with no client on a server whose sign-in stopped accepting
// registration is told so, as a refusal rather than a server error.
func TestCreateMCPAuthFlowRefusesWhenRegistrationIsDisabled(t *testing.T) {
	t.Parallel()

	h := newMCPAuthFlowHarness(t, "assistants_mcp_auth_registration_disabled", "dcr-off")
	mcp := registrationClosedMCPServer(t)

	_, err := h.createFlow(t, mcp.URL+"/mcp/closed")
	require.ErrorIs(t, err, errMCPRegistrationDisabled)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
	require.Contains(t, err.Error(), "self-registration")
}

// An assistant that registered before the server stopped advertising
// registration keeps its client: turning registration off stops new clients
// only.
func TestCreateMCPAuthFlowReusesAStoredClientWhenRegistrationIsDisabled(t *testing.T) {
	t.Parallel()

	h := newMCPAuthFlowHarness(t, "assistants_mcp_auth_registration_kept", "dcr-kept")
	mcp := registrationClosedMCPServer(t)

	registrationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mcpAuthClientRegistrationResponse{ClientID: "registered-before", ClientSecret: "secret", ClientSecretExpiresAt: 0})
	}))
	t.Cleanup(registrationServer.Close)
	_, err := h.service.getOrRegisterMCPAuthClient(t.Context(), h.projectID, h.assistantID, mcp.URL, registrationServer.URL, h.service.core.mcpAuthRedirectURI(h.assistantID), false)
	require.NoError(t, err)

	w, err := h.createFlow(t, mcp.URL+"/mcp/closed")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var response createMCPAuthFlowResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Contains(t, response.AuthURL, "client_id=registered-before")
}
