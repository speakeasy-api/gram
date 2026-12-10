package remotemcp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// closedUpstream is an address nothing listens on.
func closedUpstream(t *testing.T) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()
	return url
}

// hangingUpstream accepts requests and never answers them.
func hangingUpstream(t *testing.T) string {
	t.Helper()

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() {
		close(release)
		server.Close()
	})
	return server.URL
}

// serveUnanswered posts body through a proxy behind the MCP error handler and returns what the app got.
func serveUnanswered(ctx context.Context, t *testing.T, connections connectionsUnderTest, policy *guardian.Policy, upstreamURL, body string) *httptest.ResponseRecorder {
	t.Helper()

	p := newKillswitchTestProxy(t, upstreamURL, NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	p.NonStreamingTimeout = 100 * time.Millisecond
	if policy != nil {
		p.GuardianPolicy = policy
	}
	connections.install(p)

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/server", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rr := httptest.NewRecorder()
	oops.MCPErrHandle(testenv.NewLogger(t), p.Post).ServeHTTP(rr, req)
	return rr
}

// A server that never answers is recorded on every method, as on a tool call, and the app gets the row's reference.
func TestRequestConnections_UnansweredServer(t *testing.T) {
	t.Parallel()

	notFound := &net.DNSError{Err: "no such host", Name: "mcp.example.invalid", IsNotFound: true}
	for _, failure := range []struct {
		name      string
		upstream  func(t *testing.T) string
		lookupErr error
		want      mcpconnectionattempts.Code
		who       mcpconnectionattempts.WhoFixes
	}{
		{name: "connection refused", upstream: closedUpstream, want: mcpconnectionattempts.CodeProviderUnreachable, who: mcpconnectionattempts.WhoProvider},
		{name: "timeout", upstream: hangingUpstream, want: mcpconnectionattempts.CodeProviderUnreachable, who: mcpconnectionattempts.WhoProvider},
		{
			name:      "host that does not exist",
			upstream:  func(*testing.T) string { return "http://mcp.example.invalid/mcp" },
			lookupErr: notFound,
			want:      mcpconnectionattempts.CodeAddressNotFound,
			who:       mcpconnectionattempts.WhoAdmin,
		},
		{
			name:      "lookup that fails for now",
			upstream:  func(*testing.T) string { return "http://mcp.example.invalid/mcp" },
			lookupErr: errors.New("resolver down"),
			want:      mcpconnectionattempts.CodeProviderUnreachable,
			who:       mcpconnectionattempts.WhoProvider,
		},
	} {
		for _, method := range []struct{ name, body, label string }{
			{name: "initialize", body: connectionInitialize, label: "initialize"},
			{name: "tools/list", body: connectionToolsList, label: "tools_list"},
			{name: "tools/call", body: connectionToolsCall, label: ""},
		} {
			t.Run(failure.name+" on "+method.name, func(t *testing.T) {
				t.Parallel()

				var policy *guardian.Policy
				if failure.lookupErr != nil {
					policy = resolvingPolicy(t, failure.lookupErr)
				}
				rec := mcpconnectionattemptstest.New(t)
				rr := serveUnanswered(t.Context(), t, recordingConnections(rec, "token"), policy, failure.upstream(t), method.body)

				row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, failure.want)
				require.Len(t, rec.Rows(), 1)
				require.Equal(t, string(failure.who), row.WhoFixes)
				require.Equal(t, method.label, row.SubReason)
				require.Equal(t, "provider.example.com", row.ProviderHost)
				require.Equal(t, http.StatusBadGateway, rr.Code)
				require.Contains(t, rr.Body.String(), contextvalues.ConnectionReferenceMarker[1:]+row.AttemptID.String(), "the app gets the row's reference")
			})
		}
	}
}

// A request the app gave up on while it waited says nothing about the server.
func TestRequestConnections_UnansweredAfterTheCallerLeftRecordsNothing(t *testing.T) {
	t.Parallel()

	// The caller's deadline comes before the proxy's own timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	rec := mcpconnectionattemptstest.New(t)
	serveUnanswered(ctx, t, recordingConnections(rec, "token"), nil, hangingUpstream(t), connectionInitialize)
	rec.RequireNothing()
}

// A notification is owed no reply, so a server that misses one is not recorded.
func TestRequestConnections_UnansweredNotificationRecordsNothing(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	serveUnanswered(t.Context(), t, recordingConnections(rec, "token"), nil, closedUpstream(t), connectionNotice)
	rec.RequireNothing()
}

// A gateway member's proxy leaves unanswered requests to the gateway's own classification.
func TestRequestConnections_UnansweredGatewayMemberRecordsNothing(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	connections := recordingConnections(rec, "token")
	connections.UpstreamOutcomes = false
	serveUnanswered(t.Context(), t, connections, nil, closedUpstream(t), connectionInitialize)
	rec.RequireNothing()
}

// An earlier row of the same request is not this forward's: an unanswered request shows its own reference.
func TestRequestConnections_UnansweredReplacesAnEarlierReference(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	connections := recordingConnections(rec, "token")
	p := newKillswitchTestProxy(t, closedUpstream(t), NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	connections.install(p)

	ctx := contextvalues.WithConnectionReferenceSlot(t.Context())
	contextvalues.SetConnectionReference(ctx, "00000000-0000-0000-0000-000000000001")
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/server", strings.NewReader(connectionInitialize))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	require.Error(t, p.Post(httptest.NewRecorder(), req))

	row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderUnreachable)
	require.Equal(t, row.AttemptID.String(), contextvalues.ConnectionReference(ctx))
}

// A forward that leaves no reference of its own still hides an earlier, unrelated one.
func TestRequestConnections_UnansweredWithoutAReferenceHidesAnEarlierOne(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.NewLogsOff(t)
	connections := recordingConnections(rec, "token")
	p := newKillswitchTestProxy(t, closedUpstream(t), NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	connections.install(p)

	ctx := contextvalues.WithConnectionReferenceSlot(t.Context())
	contextvalues.SetConnectionReference(ctx, "00000000-0000-0000-0000-000000000001")
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/server", strings.NewReader(connectionInitialize))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	require.Error(t, p.Post(httptest.NewRecorder(), req))

	require.Empty(t, contextvalues.ConnectionReference(ctx))
}

// A server that redirects the request off its origin answered, so it is not recorded as unreachable.
func TestRequestConnections_RefusedRedirectRecordsNothing(t *testing.T) {
	t.Parallel()

	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a refused redirect must not be followed")
	}))
	t.Cleanup(elsewhere.Close)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/mcp", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(upstream.Close)

	rec := mcpconnectionattemptstest.New(t)
	connections := recordingConnections(rec, "token")
	p := newKillswitchTestProxy(t, upstream.URL, NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	p.Identity.RemoteMCPServerID = "server"
	connections.install(p)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/server", strings.NewReader(connectionInitialize))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	require.ErrorIs(t, p.Post(httptest.NewRecorder(), req), proxy.ErrCrossOriginRemoteMCPRedirect)
	rec.RequireNothing()
}

// A server that redirects to itself answered every hop, so the hop limit is not recorded as unreachable.
func TestRequestConnections_RedirectLoopRecordsNothing(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(upstream.Close)

	rec := mcpconnectionattemptstest.New(t)
	connections := recordingConnections(rec, "token")
	p := newKillswitchTestProxy(t, upstream.URL+"/mcp", NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	p.Identity.RemoteMCPServerID = "server"
	connections.install(p)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/server", strings.NewReader(connectionInitialize))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	require.ErrorIs(t, p.Post(httptest.NewRecorder(), req), proxy.ErrRemoteMCPRedirectRefused)
	rec.RequireNothing()
}
