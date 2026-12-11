package remotemcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// listingAnswer is how an upstream answers one listing request.
type listingAnswer struct {
	status      int
	contentType string
	header      http.Header
	body        string
}

// listingUpstream is an MCP server whose answer to one method or HTTP verb, or "*" for every POST, can be replaced.
type listingUpstream struct {
	mu       sync.Mutex
	failOn   string
	answer   listingAnswer
	listings atomic.Int64
	calls    atomic.Int64
}

func (u *listingUpstream) fail(on string, answer listingAnswer) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.failOn, u.answer = on, answer
}

func (u *listingUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.Unmarshal(body, &msg)
	on := msg.Method
	if r.Method != http.MethodPost {
		on = r.Method
	}
	if on == "tools/list" {
		u.listings.Add(1)
	}
	if on == "tools/call" {
		u.calls.Add(1)
	}

	u.mu.Lock()
	failOn, answer := u.failOn, u.answer
	u.mu.Unlock()
	if on == failOn || (failOn == "*" && r.Method == http.MethodPost) {
		for name, values := range answer.header {
			w.Header()[name] = values
		}
		if answer.contentType != "" {
			w.Header().Set("Content-Type", answer.contentType)
		}
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
		return
	}

	var result string
	switch on {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "listing-session")
		result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"upstream","version":"1.0.0"}}`
	case "tools/list":
		result = `{"tools":[{"name":"protected","inputSchema":{"type":"object"}}]}`
	case "tools/call":
		result = `{"content":[{"type":"text","text":"done"}]}`
	default:
		if len(msg.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"error":{"code":-32601,"message":"method not found"}}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"result":`+result+`}`)
}

// connectContext is userID's call with access to every tool of the catalog's server.
func connectContext(t *testing.T, userID string) context.Context {
	t.Helper()

	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: catalogTestOrgID, UserID: userID, AccountType: "enterprise"})
	return authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{"resource_kind": "mcp", "resource_id": catalogTestServerID}))
}

// coldListing serves a tools/call whose tool catalog is empty, so it lists the server first.
type coldListing struct {
	upstream *listingUpstream
	url      string
	store    *fakeToolCatalogStore
	catalog  *toolCatalogSync
	now      atomic.Int64
}

func newColdListing(t *testing.T) *coldListing {
	t.Helper()

	cold := &coldListing{upstream: &listingUpstream{}, store: &fakeToolCatalogStore{catalog: map[string]string{}}}
	server := httptest.NewServer(cold.upstream)
	t.Cleanup(server.Close)
	cold.url = server.URL
	cold.catalog = newCatalogSync(cold.store, nil)
	cold.now.Store(time.Unix(1_700_000_000, 0).UnixNano())
	cold.catalog.refreshes.now = func() time.Time { return time.Unix(0, cold.now.Load()) }
	return cold
}

// call sends the tools/call as ctx's caller through a proxy carrying connections, and returns what the app got.
func (c *coldListing) call(ctx context.Context, t *testing.T, connections connectionsUnderTest) *httptest.ResponseRecorder {
	t.Helper()

	p := newKillswitchTestProxy(t, c.url, NewToolsCallKillswitchInterceptor(continueCheckpoint(), catalogTestOrgID, catalogTestServerID, testenv.NewLogger(t)), newAuthzInterceptor(t, c.store, c.catalog))
	connections.install(p)
	c.catalog.listUpstream = p.ListUpstreamTools

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/server", strings.NewReader(connectionToolsCall))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	return rr
}

// A cold catalog's listing answered with a 429, a 5xx or not MCP is recorded as the tool call would be.
func TestToolsCallConnections_ColdCatalogListingAnswers(t *testing.T) {
	t.Parallel()

	for _, answer := range []struct {
		name       string
		answer     listingAnswer
		want       mcpconnectionattempts.Code
		who        mcpconnectionattempts.WhoFixes
		appStatus  int
		message    string
		retryAfter string
	}{
		{name: "web page", answer: listingAnswer{status: http.StatusOK, contentType: "text/html", body: webPage}, want: mcpconnectionattempts.CodeNotMCPResponse, who: mcpconnectionattempts.WhoAdmin, appStatus: http.StatusOK, message: "not with an MCP response"},
		{name: "JSON that is not JSON-RPC", answer: listingAnswer{status: http.StatusOK, contentType: "application/json", body: `{"status":"ok"}`}, want: mcpconnectionattempts.CodeNotMCPResponse, who: mcpconnectionattempts.WhoAdmin, appStatus: http.StatusOK, message: "not with an MCP response"},
		{name: "empty body", answer: listingAnswer{status: http.StatusOK, contentType: "application/json"}, want: mcpconnectionattempts.CodeNotMCPResponse, who: mcpconnectionattempts.WhoAdmin, appStatus: http.StatusOK, message: "not with an MCP response"},
		{name: "405 web page", answer: listingAnswer{status: http.StatusMethodNotAllowed, contentType: "text/html", header: http.Header{"Allow": {"GET"}}, body: webPage}, want: mcpconnectionattempts.CodeNotMCPResponse, who: mcpconnectionattempts.WhoAdmin, appStatus: http.StatusOK, message: "not with an MCP response"},
		{name: "404 web page", answer: listingAnswer{status: http.StatusNotFound, contentType: "text/html", body: webPage}, want: mcpconnectionattempts.CodeNotMCPResponse, who: mcpconnectionattempts.WhoAdmin, appStatus: http.StatusOK, message: "not with an MCP response"},
		{name: "503", answer: listingAnswer{status: http.StatusServiceUnavailable, contentType: "text/html", body: webPage}, want: mcpconnectionattempts.CodeProviderServerError, who: mcpconnectionattempts.WhoProvider, appStatus: http.StatusServiceUnavailable, message: "answered with HTTP 503"},
		{name: "500 with a JSON-RPC error", answer: listingAnswer{status: http.StatusInternalServerError, contentType: "application/json", body: `{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"boom"}}`}, want: mcpconnectionattempts.CodeProviderServerError, who: mcpconnectionattempts.WhoProvider, appStatus: http.StatusInternalServerError, message: "answered with HTTP 500"},
		{name: "429 with Retry-After", answer: listingAnswer{status: http.StatusTooManyRequests, header: http.Header{"Retry-After": {"30"}}}, want: mcpconnectionattempts.CodeProviderRateLimited, who: mcpconnectionattempts.WhoProvider, appStatus: http.StatusTooManyRequests, message: "answered with HTTP 429"},
		{name: "429 without Retry-After", answer: listingAnswer{status: http.StatusTooManyRequests}, want: mcpconnectionattempts.CodeProviderRateLimited, who: mcpconnectionattempts.WhoProvider, appStatus: http.StatusTooManyRequests, message: "answered with HTTP 429"},
	} {
		for _, step := range []string{"*", "initialize", "tools/list"} {
			if answer.answer.status == http.StatusNotFound && step == "tools/list" {
				// A 404 to a request with a session is a lost session, as on the direct path.
				continue
			}
			t.Run(answer.name+" on "+step, func(t *testing.T) {
				t.Parallel()

				cold := newColdListing(t)
				cold.upstream.fail(step, answer.answer)
				rec := mcpconnectionattemptstest.New(t)
				issuer := uuid.New()
				connections := recordingConnections(rec, "token")
				connections.Sent = []mcpconnectionattempts.Option{mcpconnectionattempts.RemoteSessionIssuer(issuer)}
				rr := cold.call(connectContext(t, "user_catalog"), t, connections)

				row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, answer.want)
				require.Len(t, rec.Rows(), 1)
				require.Equal(t, string(answer.who), row.WhoFixes)
				require.Empty(t, row.SubReason, "the row is the tool call's")
				require.Equal(t, "provider.example.com", row.ProviderHost)
				require.Equal(t, issuer.String(), row.RemoteSessionIssuerID, "the row names the sign-in provider of the forwarded listing")
				require.Zero(t, cold.upstream.calls.Load(), "the tool call is not forwarded")

				require.Equal(t, answer.appStatus, rr.Code)
				require.Equal(t, "1", rr.Header().Get(constants.HeaderProxiedResponse), "the status is the server's")
				require.Empty(t, rr.Header().Get("Retry-After"), "the catalog's cooldown, not the server's, decides when a retry is listed")
				require.Empty(t, rr.Header().Get("Allow"), "the listing's Allow is not about the app's request")
				message := appErrorMessage(t, rr.Body.String())
				require.Contains(t, message, answer.message)
				require.Contains(t, message, contextvalues.ConnectionReferenceMarker[1:]+row.AttemptID.String(), "the app gets the row's reference")
				require.NotContains(t, message, "Welcome", "the app is not handed the page as the answer")
				var reply struct {
					ID    int `json:"id"`
					Error struct {
						Data map[string]any `json:"data"`
					} `json:"error"`
				}
				require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &reply))
				require.Equal(t, 7, reply.ID, "the app's own call is answered")
				require.InDelta(t, answer.answer.status, reply.Error.Data["upstream_status"], 0)
				if answer.appStatus != http.StatusOK {
					require.NotContains(t, reply.Error.Data, "upstream_body", "a listing decided by its status keeps its body from the app")
				}
			})
		}
	}
}

// Listing answers the direct path does not judge, and failures on requests owed no reply, stay as before.
func TestToolsCallConnections_ColdCatalogListingAnswersNotJudged(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		on     string
		answer listingAnswer
		served bool
	}{
		{name: "null-id JSON-RPC error", on: "tools/list", answer: listingAnswer{status: http.StatusOK, contentType: "application/json", body: `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"Parse error"}}`}},
		{name: "stream closed before replying", on: "tools/list", answer: listingAnswer{status: http.StatusOK, contentType: "text/event-stream", body: ": nothing\n\n"}},
		{name: "400", on: "tools/list", answer: listingAnswer{status: http.StatusBadRequest, contentType: "text/html", body: webPage}},
		{name: "404 to a request with a session", on: "tools/list", answer: listingAnswer{status: http.StatusNotFound, contentType: "text/html", body: webPage}},
		{name: "503 to the initialized notification", on: "notifications/initialized", answer: listingAnswer{status: http.StatusServiceUnavailable}},
		{name: "503 to the closing DELETE", on: http.MethodDelete, answer: listingAnswer{status: http.StatusServiceUnavailable}, served: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cold := newColdListing(t)
			cold.upstream.fail(tc.on, tc.answer)
			rec := mcpconnectionattemptstest.New(t)
			rr := cold.call(connectContext(t, "user_catalog"), t, recordingConnections(rec, "token"))

			if tc.served {
				rec.RequireNothing()
				require.EqualValues(t, 1, cold.upstream.calls.Load())
				require.Contains(t, rr.Body.String(), "done")
				return
			}
			rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInternalError)
			require.Equal(t, http.StatusOK, rr.Code)
			require.NotContains(t, appErrorMessage(t, rr.Body.String()), "MCP server answered")
		})
	}
}

// A gateway member's listing keeps its own path: the answer and what is recorded are unchanged.
func TestToolsCallConnections_ColdCatalogGatewayMemberListingUnchanged(t *testing.T) {
	t.Parallel()

	cold := newColdListing(t)
	cold.upstream.fail("tools/list", listingAnswer{status: http.StatusServiceUnavailable, contentType: "text/html", body: webPage})
	rec := mcpconnectionattemptstest.New(t)
	connections := recordingConnections(rec, "token")
	connections.UpstreamOutcomes = false
	rr := cold.call(connectContext(t, "user_catalog"), t, connections)

	rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInternalError)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Empty(t, rr.Header().Get(constants.HeaderProxiedResponse))
	require.NotContains(t, appErrorMessage(t, rr.Body.String()), "answered with HTTP")
}

// A retry inside a failed listing's cooldown asks the server nothing and is recorded as before.
func TestToolsCallConnections_ColdCatalogCooldownAsksNothing(t *testing.T) {
	t.Parallel()

	cold := newColdListing(t)
	cold.upstream.fail("tools/list", listingAnswer{status: http.StatusServiceUnavailable})
	rec := mcpconnectionattemptstest.New(t)
	ctx := connectContext(t, "user_catalog")
	cold.call(ctx, t, recordingConnections(rec, "token"))
	rr := cold.call(ctx, t, recordingConnections(rec, "token"))

	require.EqualValues(t, 1, cold.upstream.listings.Load())
	rows := rec.Rows()
	require.Len(t, rows, 2)
	require.Equal(t, mcpconnectionattempts.CodeProviderServerError.String(), rows[0].Reason)
	require.Equal(t, mcpconnectionattempts.CodeInternalError.String(), rows[1].Reason, "unchanged: the retry is not new evidence about the server")
	require.Contains(t, appErrorMessage(t, rr.Body.String()), errToolCatalogRefreshUnavailable.Message)
}

// A later listing the server answers lets the call through, and its served row names only that person.
func TestToolsCallConnections_ColdCatalogLaterListingServesThatPerson(t *testing.T) {
	t.Parallel()

	cold := newColdListing(t)
	cold.upstream.fail("tools/list", listingAnswer{status: http.StatusOK, contentType: "text/html", body: webPage})
	rec := mcpconnectionattemptstest.New(t)
	scope := directScope()
	person := connectContext(t, "user_catalog")
	other := connectContext(t, "user_other")
	require.NotSame(t, cold.catalog.refreshes.stripe(toolCatalogRefreshKey(person, catalogTestServerID)), cold.catalog.refreshes.stripe(toolCatalogRefreshKey(other, catalogTestServerID)), "each person has their own cooldown")
	otherPerson := urn.NewUserSubject("user-2")
	otherConnections := newConnectionsUnderTest(&ConnectionAttribution{Scope: scope, Details: []mcpconnectionattempts.Option{mcpconnectionattempts.Subject(&otherPerson)}, UpstreamOutcomes: true, SelfCredential: false, Request: nil}, rec.Recorder, proxy.ServerIdentity{}, "https://provider.example.com/mcp", "token", nil)

	cold.call(person, t, servedConnectionsIn(rec, scope, uuid.Nil))
	cold.call(other, t, otherConnections)
	require.Len(t, rec.Rows(), 2)
	rec.RequireNoneServed()

	cold.upstream.fail("", listingAnswer{})
	cold.now.Add(int64(toolCatalogRefreshCooldown))
	rr := cold.call(person, t, servedConnectionsIn(rec, scope, uuid.Nil))

	require.Contains(t, rr.Body.String(), "done")
	served := rec.Served()
	require.Len(t, served, 1)
	require.Equal(t, rec.Rows()[0].SubjectURN, served[0].SubjectURN)
	require.NotEqual(t, rec.Rows()[1].SubjectURN, served[0].SubjectURN)
}
