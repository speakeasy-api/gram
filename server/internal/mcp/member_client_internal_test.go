package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

// A buffered tools/call failure must leave session cleanup to the SDK, which
// already observed the initialization response. Only hidden initial sessions
// need the adapter's fallback DELETE.
func TestMemberClientEstablishedSessionClosesOnce(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	deletes := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			deletes++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "server/discover":
			w.WriteHeader(http.StatusNotFound)
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "owned-by-sdk")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}}`, req.ID)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			w.Header().Set("Mcp-Session-Id", "owned-by-sdk")
			// A body read failure occurs after the proxy observes the session header.
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`{"jsonrpc":`))
		}
	}))
	t.Cleanup(upstream.Close)
	service, build := memberClientFixture(t, upstream.URL)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second*5)
	defer cancel()
	session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
	require.NoError(t, err)
	_, err = session.CallTool(ctx, &sdk.CallToolParams{Name: "ping"})
	require.Error(t, err)
	require.NoError(t, session.Close())
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, deletes)
}

func memberClientFixture(t *testing.T, endpoint string) (*Service, memberProxyBuilder) {
	t.Helper()
	tp := testenv.NewTracerProvider(t)
	policy, err := guardian.NewUnsafePolicy(tp, nil)
	require.NoError(t, err)
	return &Service{
		aiCatalog:      aivendorstest.NewStore(),
		guardianPolicy: policy}, func(context.Context) (*proxy.Proxy, error) {
		return &proxy.Proxy{
			GuardianPolicy: policy, Logger: testenv.NewLogger(t), Tracer: tp.Tracer("test"),
			NonStreamingTimeout: 5 * time.Second, StreamingTimeout: 5 * time.Second,
			MaxBufferedBodyBytes: proxy.DefaultMaxBufferedBodyBytes, RemoteURL: endpoint,
		}, nil
	}
}

func TestMemberClientPreservesRichToolResult(t *testing.T) {
	t.Parallel()
	for _, contentType := range []string{"application/json", "text/event-stream"} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()
			// Exact bytes matter: JSONEq decodes numbers as float64 and cannot detect this regression.
			const result = `{"content":[{"type":"text","text":"pong","annotations":{"audience":["user"]}},{"type":"image","data":"aGVsbG8=","mimeType":"image/png"},{"type":"resource_link","uri":"https://example.com/report","name":"report"}],"structuredContent":{"items":[9007199254740993,0.12345678901234567890123456789,true]},"_meta":{"vendor":{"trace":"opaque","id":9007199254740993,"ratio":0.12345678901234567890123456789}},"isError":true,"vendorExtension":{"id":9007199254740993}}`
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch req.Method {
				case "server/discover":
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"fixture","version":"1"}}}}`, req.ID)
				case "tools/call":
					w.Header().Set("Content-Type", contentType)
					if contentType == "text/event-stream" {
						_, _ = fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progressToken\":1,\"progress\":1}}\n\n")
						_, _ = fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"id\":\"unrelated\",\"result\":{\"content\":[]}}\n\n")
						_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n\n", req.ID, result)
					} else {
						_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
					}
				default:
					http.Error(w, "unexpected method", http.StatusBadRequest)
				}
			}))
			t.Cleanup(upstream.Close)
			service, build := memberClientFixture(t, upstream.URL)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
			require.NoError(t, err)
			got, isError, err := callMemberTool(ctx, session, &sdk.CallToolParams{Name: "ping"})
			require.NoError(t, err)
			require.True(t, isError, "the SDK's own decode of the result reports isError")
			require.NoError(t, session.Close())
			require.Equal(t, result, string(got)) //nolint:testifylint // JSONEq converts numbers to float64 and would hide precision loss.
		})
	}
}

func TestMemberClientFailedInitializationClosesOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		result string
	}{
		{name: "unsupported revision", status: http.StatusOK, result: `{"protocolVersion":"2099-01-01","capabilities":{},"serverInfo":{"name":"fixture","version":"1"}}`},
		{name: "missing revision", status: http.StatusOK, result: `{"capabilities":{},"serverInfo":{"name":"fixture","version":"1"}}`},
		{name: "unauthorized", status: http.StatusUnauthorized, result: `{}`},
		{name: "server error", status: http.StatusInternalServerError, result: `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			deletes := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					mu.Lock()
					deletes++
					mu.Unlock()
					if r.Header.Get("Mcp-Session-Id") != "failed-init-session" {
						http.Error(w, "wrong session", http.StatusBadRequest)
						return
					}
					w.WriteHeader(http.StatusOK)
					return
				}
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if req.Method == "server/discover" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Mcp-Session-Id", "failed-init-session")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, tc.result)
			}))
			t.Cleanup(upstream.Close)
			service, build := memberClientFixture(t, upstream.URL)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
			require.Error(t, err)
			require.Nil(t, session)
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, 1, deletes)
		})
	}
}

func TestMemberClientFailedInitializationCloseIsBounded(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	deletes := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			deletes++
			mu.Unlock()
			<-r.Context().Done()
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Method == "server/discover" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "failed-init-session")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2099-01-01","capabilities":{},"serverInfo":{"name":"fixture","version":"1"}}}`, req.ID)
	}))
	t.Cleanup(upstream.Close)
	service, build := memberClientFixture(t, upstream.URL)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	started := time.Now()
	session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, 100*time.Millisecond)
	require.Error(t, err)
	require.Nil(t, session)
	require.Less(t, time.Since(started), 2*time.Second)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, deletes)
}

// Capturing the original result must never bypass a policy interceptor's rejection.
func TestMemberClientResultCaptureHonorsRejection(t *testing.T) {
	t.Parallel()
	server := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "must not be returned"}}}, nil
	})
	upstream := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	t.Cleanup(upstream.Close)
	service, build := memberClientFixture(t, upstream.URL)
	guardedBuild := func(ctx context.Context) (*proxy.Proxy, error) {
		p, err := build(ctx)
		if err != nil {
			return nil, err
		}
		p.ToolsCallResponseInterceptors = append(p.ToolsCallResponseInterceptors, rejectMemberResult{})
		return p, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), guardedBuild, false, time.Second)
	require.NoError(t, err)
	invocation := &metaCodeInvocation{dispatched: false, rejected: false, message: "", credential: false}
	raw, _, err := callMemberTool(context.WithValue(ctx, metaCodeInvocationKey{}, invocation), session, &sdk.CallToolParams{Name: "ping"})
	require.Error(t, err)
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	require.True(t, ok)
	require.EqualValues(t, jsonrpc.CodeInvalidParams, rpcErr.Code, "the withheld response looks like an invalid-params refusal")
	require.Empty(t, raw)
	require.True(t, invocation.dispatched)
	require.False(t, invocation.rejected, "a response withheld after the tool ran is not the member's refusal")
	require.NoError(t, session.Close())
}

// paramHeaderMember serves a stateless MCP 2026-07-28 member whose tool mirrors
// its "owner" argument into the Mcp-Param-Owner header (x-mcp-header), so the
// member refuses a tools/call without that header with HeaderMismatch. A
// non-zero listStatus answers every tools/list with that status instead. The
// returned function reports the Mcp-Param-Owner value of each tools/call.
func paramHeaderMember(t *testing.T, listStatus int) (string, func() []string) {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "get_file_contents", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner": map[string]any{"type": "string", "x-mcp-header": "Owner"},
			"path":  map[string]any{"type": "string"},
		},
	}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "contents"}}}, nil
	})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true})
	var mu sync.Mutex
	var callOwners []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Mcp-Method") {
		case "tools/call":
			mu.Lock()
			callOwners = append(callOwners, r.Header.Get("Mcp-Param-Owner"))
			mu.Unlock()
		case "tools/list":
			if listStatus != 0 {
				w.WriteHeader(listStatus)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	return upstream.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(callOwners)
	}
}

// callParamHeaderTool calls the paramHeaderMember tool on a session that has
// not listed tools, through the member proxy that build returns.
func callParamHeaderTool(ctx context.Context, t *testing.T, service *Service, build memberProxyBuilder) {
	t.Helper()
	session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
	require.NoError(t, err)

	raw, isError, err := callMemberTool(ctx, session, &sdk.CallToolParams{Name: "get_file_contents", Arguments: map[string]any{"owner": "octo", "path": "README.md"}})
	require.NoError(t, err)
	require.False(t, isError)
	require.Contains(t, string(raw), "contents")
	require.NoError(t, session.Close())
}

// TestMemberClientSendsParamHeadersOnAnUnlistedSession covers a member tool
// with a mirrored argument, called on a session that has not listed tools. The
// member refuses the bare call, and the call must still succeed with the
// header attached.
func TestMemberClientSendsParamHeadersOnAnUnlistedSession(t *testing.T) {
	t.Parallel()
	endpoint, callOwners := paramHeaderMember(t, 0)
	service, build := memberClientFixture(t, endpoint)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	callParamHeaderTool(ctx, t, service, build)

	require.Equal(t, []string{"", "octo"}, callOwners(), "the member refused the bare call and accepted the retry carrying the header")
}

// recordingUsageTracker records the tool call usage events it receives.
type recordingUsageTracker struct {
	mu     sync.Mutex
	events []billing.ToolCallUsageEvent
}

func (r *recordingUsageTracker) TrackToolCallUsage(_ context.Context, event billing.ToolCallUsageEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *recordingUsageTracker) TrackPromptCallUsage(context.Context, billing.PromptCallUsageEvent) {}

func (r *recordingUsageTracker) TrackModelUsage(context.Context, billing.ModelUsageEvent) {}

func (r *recordingUsageTracker) TrackPlatformUsage(context.Context, []billing.PlatformUsageEvent) {}

func (r *recordingUsageTracker) recorded() []billing.ToolCallUsageEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// TestMemberClientMetersARefusedAndRetriedCallOnce covers billing for the
// refusal and retry above: the member answered twice, but the tool ran once,
// so exactly one usage event, for the answered retry, is recorded.
func TestMemberClientMetersARefusedAndRetriedCallOnce(t *testing.T) {
	t.Parallel()
	endpoint, callOwners := paramHeaderMember(t, 0)
	service, build := memberClientFixture(t, endpoint)
	tracker := &recordingUsageTracker{mu: sync.Mutex{}, events: nil}
	metered := func(ctx context.Context) (*proxy.Proxy, error) {
		p, err := build(ctx)
		if err != nil {
			return nil, err
		}
		p.ToolsCallResponseInterceptors = append(p.ToolsCallResponseInterceptors, remotemcp.NewToolsCallUsageTrackingInterceptor(tracker, testenv.NewLogger(t)))
		return p, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = remotemcp.WithServerContext(ctx, remotemcp.ServerContext{OrganizationID: "org-test", OrganizationSlug: "org-test", ProjectID: uuid.New(), ProjectSlug: "project-test", AccountType: ""})

	callParamHeaderTool(ctx, t, service, metered)

	require.Equal(t, []string{"", "octo"}, callOwners(), "the member refused the bare call before answering the retry")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Len(c, tracker.recorded(), 1)
	}, 5*time.Second, 10*time.Millisecond)
	require.Never(t, func() bool { return len(tracker.recorded()) > 1 }, 200*time.Millisecond, 10*time.Millisecond, "the refusal must not be metered")
	require.Equal(t, http.StatusOK, tracker.recorded()[0].ResponseStatusCode)
}

func TestMemberClientMarksMembersOwnRefusal(t *testing.T) {
	t.Parallel()
	server := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "pong"}}}, nil
	})
	upstream := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	t.Cleanup(upstream.Close)
	service, build := memberClientFixture(t, upstream.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
	require.NoError(t, err)
	invocation := &metaCodeInvocation{dispatched: false, rejected: false, message: "", credential: false}
	_, _, err = callMemberTool(context.WithValue(ctx, metaCodeInvocationKey{}, invocation), session, &sdk.CallToolParams{Name: "missing"})
	require.Error(t, err)
	require.True(t, invocation.rejected)
	require.NoError(t, session.Close())
}

type rejectMemberResult struct{}

func (rejectMemberResult) Name() string { return "reject_member_result" }

func (rejectMemberResult) InterceptToolsCallResponse(context.Context, *proxy.ToolsCallResponse) error {
	return oops.E(oops.CodeInvalid, nil, "response refused by policy")
}

// The SDK re-sends tools/call after an input_required answer on the same
// context; only the final answer, which CallTool accepted, may be relayed.
func TestMemberClientCapturesFinalMultiRoundTripResult(t *testing.T) {
	t.Parallel()
	const final = `{"content":[{"type":"text","text":"done"}],"structuredContent":{"id":9007199254740993}}`
	var mu sync.Mutex
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				InputResponses json.RawMessage `json:"inputResponses"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "server/discover":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"fixture","version":"1"}}}}`, req.ID)
		case "tools/call":
			mu.Lock()
			calls++
			mu.Unlock()
			if len(req.Params.InputResponses) == 0 {
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"resultType":"input_required","inputRequests":{"roots":{"method":"roots/list","params":{}}},"requestState":"opaque"}}`, req.ID)
				return
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, final)
		default:
			http.Error(w, "unexpected method", http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)
	service, build := memberClientFixture(t, upstream.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
	require.NoError(t, err)
	got, isError, err := callMemberTool(ctx, session, &sdk.CallToolParams{Name: "ping"})
	require.NoError(t, err)
	require.False(t, isError)
	require.NoError(t, session.Close())
	require.Equal(t, final, string(got)) //nolint:testifylint // JSONEq converts numbers to float64 and would hide precision loss.
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 2, calls)
}

func TestMemberToolResultIgnoresUncorrelatedRequests(t *testing.T) {
	t.Parallel()
	id, err := jsonrpc.MakeID(float64(1))
	require.NoError(t, err)
	response := &jsonrpc.Response{ID: id, Result: json.RawMessage(`{"content":[]}`)}
	for name, call := range map[string]*proxy.ToolsCallResponse{
		"no request":      {RemoteMessage: &proxy.RemoteMessage{Message: response}},
		"no user request": {RemoteMessage: &proxy.RemoteMessage{Message: response}, Request: &proxy.ToolsCallRequest{}},
		"no messages":     {RemoteMessage: &proxy.RemoteMessage{Message: response}, Request: &proxy.ToolsCallRequest{UserRequest: &proxy.UserRequest{}}},
		"no remote":       {Request: &proxy.ToolsCallRequest{UserRequest: &proxy.UserRequest{}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			capture := &memberToolResult{}
			require.NotPanics(t, func() {
				require.NoError(t, capture.InterceptToolsCallResponse(t.Context(), call))
			})
			require.Nil(t, capture.raw)
		})
	}
}

// Failures must name the exchange that failed, not an earlier leg: a legacy
// member answers server/discover with 404 before the SDK falls back. Only a
// failure a retry can change is retryable.
func TestMemberClientFailureClassifiesUnansweredExchanges(t *testing.T) {
	t.Parallel()
	member := metaMember{slug: "fixture"}
	legacyThenDrop := func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "server/discover" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}
	for name, tc := range map[string]struct {
		unroutable bool
		untrusted  bool
		want       string
		retryable  bool
	}{
		"no route":              {unroutable: true, untrusted: false, want: `server "fixture" can't be reached right now`, retryable: false},
		"dropped reply":         {unroutable: false, untrusted: false, want: `server "fixture" did not answer: it is unreachable or timed out`, retryable: true},
		"untrusted certificate": {unroutable: false, untrusted: true, want: `server "fixture" did not answer: it is unreachable or timed out`, retryable: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewUnstartedServer(http.HandlerFunc(legacyThenDrop))
			if tc.untrusted {
				upstream.StartTLS()
			} else {
				upstream.Start()
			}
			t.Cleanup(upstream.Close)
			service, build := memberClientFixture(t, upstream.URL)
			if tc.unroutable {
				build = func(context.Context) (*proxy.Proxy, error) { return nil, errors.New("tunnel has no live route") }
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, rt, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
			require.Error(t, err)
			got := memberClientFailure(ctx, testenv.NewLogger(t), rt, memberDial{build: build, anonymous: false}, member, err)
			require.EqualError(t, got, tc.want)
			failure, ok := errors.AsType[memberDiscoveryError](got)
			require.True(t, ok, "%v", got)
			require.Equal(t, tc.retryable, failure.retryable)
		})
	}
}

// A recorded transport failure is retryable only when a retry can change it:
// a timeout already spent the attempt's time, and egress policy refuses the
// same address again. A transport timeout need not wrap a context error.
func TestMemberClientFailureRetriesOnlyTransportFailuresARetryCanChange(t *testing.T) {
	t.Parallel()

	const noAnswer = `server "fixture" did not answer: it is unreachable or timed out`
	for name, tc := range map[string]struct {
		err       error
		retryable bool
		text      string
	}{
		"connection reset": {err: &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, retryable: true, text: noAnswer},
		"i/o timeout":      {err: &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, retryable: false, text: noAnswer},
		"blocked address":  {err: fmt.Errorf("dial member: %w", guardian.ErrBlockedIP), retryable: false, text: `server "fixture" can't connect: its address is a private or internal one that Speakeasy can't reach. Waiting won't fix this. Ask your administrator to fix the server's address.`},
		"no such host":     {err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "member.example.invalid", IsNotFound: true}}, retryable: false, text: `server "fixture" can't connect: its address doesn't exist. Waiting won't fix this. Ask your administrator to fix the server's address.`},
		"lookup failing":   {err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "server misbehaving", Name: "member.example.com", IsTemporary: true}}, retryable: true, text: noAnswer},
		"lookup timeout":   {err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "timeout", Name: "member.example.com", IsTimeout: true, IsTemporary: true}}, retryable: false, text: noAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			attempt := newMemberAttempt(nil, false)
			attempt.recordFailure(true, "tools/call", false, false, 0, "", tc.err)
			got := memberClientFailure(t.Context(), testenv.NewLogger(t), attempt, memberDial{}, metaMember{slug: "fixture"}, tc.err)
			require.EqualError(t, got, tc.text)
			failure, ok := errors.AsType[memberDiscoveryError](got)
			require.True(t, ok, "%v", got)
			require.Equal(t, tc.retryable, failure.retryable)
		})
	}
}

// An outage the attempt's own renewal hit is retryable unless the attempt's
// time ran out or the token endpoint rate limited the client; a misconfigured
// credential stays a member failure.
func TestMemberClientFailurePreservesClientCredentialRenewalRemedy(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		err       error
		want      string
		discovery bool
		retryable bool
	}{
		{name: "outage nothing ties to the provider", err: remotesessions.ErrClientCredentialUnavailable, want: "can't get its credential right now", discovery: true, retryable: true},
		{name: "signing outage", err: fmt.Errorf("%w: %w", remotesessions.ErrClientCredentialUnavailable, &remotesessions.TokenEndpointError{Signing: true}), want: "can't get its credential right now", discovery: true, retryable: true},
		{name: "token endpoint down", err: fmt.Errorf("%w: %w", remotesessions.ErrClientCredentialUnavailable, &remotesessions.TokenEndpointError{StatusCode: http.StatusServiceUnavailable}), want: "because its provider isn't available right now", discovery: true, retryable: true},
		{name: "token endpoint unreachable", err: fmt.Errorf("%w: %w", remotesessions.ErrClientCredentialUnavailable, &remotesessions.TokenEndpointError{Transport: true}), want: "because its provider isn't available right now", discovery: true, retryable: true},
		{name: "timed out outage", err: fmt.Errorf("%w: %w", remotesessions.ErrClientCredentialUnavailable, context.DeadlineExceeded), want: "Retry shortly", discovery: true, retryable: false},
		{name: "rate limited outage", err: fmt.Errorf("%w: %w", remotesessions.ErrClientCredentialUnavailable, &remotesessions.TokenEndpointError{StatusCode: http.StatusTooManyRequests}), want: "Retry shortly", discovery: true, retryable: false},
		{name: "misconfigured", err: remotesessions.ErrClientCredentialMisconfigured, want: "Ask an admin of the server's project to fix the server's credential", discovery: false, retryable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
			}))
			t.Cleanup(upstream.Close)
			service, build := memberClientFixture(t, upstream.URL)
			buildWithRenewal := func(ctx context.Context) (*proxy.Proxy, error) {
				p, err := build(ctx)
				if err != nil {
					return nil, err
				}
				renewal := &clientCredentialRenewal{}
				p.UpstreamResponseRetryer = func(context.Context, *http.Response) (*proxy.UpstreamResponseRetry, error) {
					renewal.err = tc.err
					return nil, nil
				}
				renewal.preserveFailure(p)
				return p, nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, rt, err := service.connectMetaMember(ctx, testenv.NewLogger(t), buildWithRenewal, false, time.Second)
			require.Error(t, err)
			require.ErrorIs(t, rt.failure(), tc.err)
			got := memberClientFailure(ctx, testenv.NewLogger(t), rt, memberDial{build: buildWithRenewal, clientCredential: true}, metaMember{slug: "fixture"}, err)
			require.Contains(t, got.Error(), tc.want)
			require.NotContains(t, got.Error(), "reconnect")
			failure, discovery := errors.AsType[memberDiscoveryError](got)
			require.Equal(t, tc.discovery, discovery)
			require.Equal(t, tc.retryable, failure.retryable)
			_, outage := errors.AsType[memberUnavailableError](got)
			require.Equal(t, tc.discovery, outage, "the connection status reads this as an outage")
		})
	}
}

// A member's 401 or 403 is recorded as a rejected credential only as on a direct server: a 401,
// or a 403 whose challenge says invalid_token, to a credential the final request still carried.
func TestMemberClientFailureRecordsOnlyRejectedCredentials(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		status    int
		challenge string
		redirect  bool
		bodyFails bool
		tunneled  bool
		want      mcpconnectionattempts.Code
	}{
		"401":                             {status: http.StatusUnauthorized, want: mcpconnectionattempts.CodeProviderRejected},
		"403 invalid_token":               {status: http.StatusForbidden, challenge: `Bearer error="invalid_token"`, want: mcpconnectionattempts.CodeProviderRejected},
		"403 insufficient_scope":          {status: http.StatusForbidden, challenge: `Bearer error="insufficient_scope", scope="repo"`, want: mcpconnectionattempts.CodeInsufficientScope},
		"403 without challenge":           {status: http.StatusForbidden, want: mcpconnectionattempts.CodeProviderForbidden},
		"401 after cross-origin redirect": {status: http.StatusUnauthorized, redirect: true, want: mcpconnectionattempts.Code{}},
		"401 whose body fails":            {status: http.StatusUnauthorized, bodyFails: true, want: mcpconnectionattempts.CodeProviderRejected},
		"403 invalid_token, body fails":   {status: http.StatusForbidden, challenge: `Bearer error="invalid_token"`, bodyFails: true, want: mcpconnectionattempts.CodeProviderRejected},
		"tunneled 401 after a forward":    {status: http.StatusUnauthorized, tunneled: true, want: mcpconnectionattempts.CodeProviderRejected},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var sawAuthorization sync.Map
			final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sawAuthorization.Store(r.Header.Get("Authorization") != "", true)
				if tc.challenge != "" {
					w.Header().Set("WWW-Authenticate", tc.challenge)
				}
				if tc.tunneled {
					w.Header().Set(wire.HeaderTunnelAgentSession, "agent-session")
				}
				if tc.bodyFails {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Length", "64")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte("{"))
					_ = http.NewResponseController(w).Flush()
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(final.Close)
			endpoint := final.URL
			if tc.redirect {
				_, port, err := net.SplitHostPort(final.Listener.Addr().String())
				require.NoError(t, err)
				elsewhere := "http://localhost:" + port
				origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, elsewhere+r.URL.Path, http.StatusTemporaryRedirect)
				}))
				t.Cleanup(origin.Close)
				endpoint = origin.URL
			}
			service, build := memberClientFixture(t, endpoint)
			withToken := func(ctx context.Context) (*proxy.Proxy, error) {
				p, err := build(ctx)
				if err != nil {
					return nil, err
				}
				p.AuthorizationOverride = "member-token"
				return p, nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, rt, err := service.connectMetaMember(ctx, testenv.NewLogger(t), withToken, tc.tunneled, time.Second)
			require.Error(t, err)
			if tc.redirect {
				_, stripped := sawAuthorization.Load(false)
				require.True(t, stripped, "the redirect must reach the server without the credential")
			}
			require.Equal(t, tc.tunneled, rt.forwarded())
			got := memberClientFailure(ctx, testenv.NewLogger(t), rt, memberDial{build: withToken, anonymous: false, tunneled: tc.tunneled}, metaMember{slug: "fixture"}, err)
			failure, ok := errors.AsType[memberConnectionError](got)
			require.True(t, ok, "%v", got)
			require.Equal(t, tc.want, failure.code)
		})
	}
}

// The tunnel gateway's own refusal never reached the member, so it is no member refusal, names no
// credential and asks for no reconnect. A tunnel error header on a direct route is not the gateway's,
// so the member's refusal keeps its detail.
func TestMemberClientFailureTellsTheTunnelGatewaysRefusalFromTheMembers(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		tunneled  bool
		bodyFails bool
		challenge string
		verdict   remotesessions.ValidationOutcome
		want      mcpconnectionattempts.Code
		rejection string
	}{
		"gateway forward-rejected 403":             {tunneled: true, verdict: remotesessions.ValidationOutcomeUnknown, want: mcpconnectionattempts.CodeInternalError},
		"gateway forward-rejected 403, body fails": {tunneled: true, bodyFails: true, verdict: remotesessions.ValidationOutcomeUnknown, want: mcpconnectionattempts.CodeInternalError},
		"direct member 403 with a stray tunnel header": {
			challenge: `Bearer error="insufficient_scope", scope="repo"`,
			verdict:   remotesessions.ValidationOutcomeRejectedByMember, want: mcpconnectionattempts.CodeInsufficientScope, rejection: "insufficient_scope",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Method string `json:"method"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.Method == "server/discover" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set(tunnelrouting.ErrorHeader, wire.TunnelErrorForwardRejected)
				if tc.challenge != "" {
					w.Header().Set("WWW-Authenticate", tc.challenge)
				}
				if tc.bodyFails {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Content-Length", "64")
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte("{"))
					_ = http.NewResponseController(w).Flush()
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			t.Cleanup(upstream.Close)
			service, build := memberClientFixture(t, upstream.URL)
			withToken := func(ctx context.Context) (*proxy.Proxy, error) {
				p, err := build(ctx)
				if err != nil {
					return nil, err
				}
				p.AuthorizationOverride = "member-token"
				return p, nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, rt, err := service.connectMetaMember(ctx, testenv.NewLogger(t), withToken, tc.tunneled, time.Second)
			require.Error(t, err)

			verdict, reason := classifyProbe(ctx, rt, err, "fixture")
			require.Equal(t, tc.verdict, verdict)
			if tc.tunneled {
				require.Equal(t, "Could not reach fixture", reason, "the member never answered")
			}
			require.Equal(t, tc.rejection, probeRejection(rt))

			got := memberClientFailure(ctx, testenv.NewLogger(t), rt, memberDial{build: withToken, anonymous: false, tunneled: tc.tunneled}, metaMember{slug: "fixture"}, err)
			failure, ok := errors.AsType[memberConnectionError](got)
			require.True(t, ok, "%v", got)
			require.Equal(t, tc.want, failure.code)
			if tc.tunneled {
				_, credential := errors.AsType[memberRefusedCredentialError](got)
				require.False(t, credential, "the gateway's refusal is not the credential's")
				require.NotContains(t, got.Error(), "reconnect")
				require.Equal(t, wire.TunnelErrorForwardRejected, rt.tunnelError())
				require.Equal(t, http.StatusForbidden, rt.status())
			}
		})
	}
}

// A tunnel that could not finish a POST answers with a JSON-RPC error saying whether the call may
// have run or can be retried. The caller sees that text as before, and the row keeps the tunnel's code.
func TestMemberClientFailureKeepsTheTunnelsTranslatedError(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		marker string
		want   mcpconnectionattempts.Code
		text   string
	}{
		"interrupted": {marker: wire.TunnelErrorSubstreamFailed, want: mcpconnectionattempts.CodeTunnelUnavailable, text: `server "fixture" rejected the call: The connection to the MCP server was interrupted before it responded. The request may have already run.`},
		"busy":        {marker: wire.TunnelErrorTunnelBusy, want: mcpconnectionattempts.CodeTunnelAtCapacity, text: `server "fixture" rejected the call: The MCP server is temporarily unavailable. Please retry.`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			gateway := func(t *testing.T) (*Service, memberDial, *atomic.Int32) {
				t.Helper()
				var posts atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					posts.Add(1)
					w.Header().Set(tunnelrouting.ErrorHeader, tc.marker)
					w.WriteHeader(http.StatusBadGateway)
				}))
				t.Cleanup(upstream.Close)
				service, fixture := memberClientFixture(t, upstream.URL)
				build := func(ctx context.Context) (*proxy.Proxy, error) {
					p, err := fixture(ctx)
					if err != nil {
						return nil, err
					}
					p.UpstreamResponseInterceptor = func(_ context.Context, resp *http.Response) error {
						if rejection := tunnelrouting.GatewayFailureRejection(resp); rejection != nil {
							return rejection
						}
						return nil
					}
					return p, nil
				}
				return service, memberDial{build: build, anonymous: false, tunneled: true}, &posts
			}
			member := metaMember{slug: "fixture"}

			t.Run("with a request id", func(t *testing.T) {
				t.Parallel()
				service, dial, _ := gateway(t)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				_, rt, err := service.connectMetaMember(ctx, testenv.NewLogger(t), dial.build, true, time.Second)
				require.Error(t, err)
				got := memberClientFailure(ctx, testenv.NewLogger(t), rt, dial, member, err)
				require.EqualError(t, got, tc.text)
				failure, ok := errors.AsType[memberConnectionError](got)
				require.True(t, ok, "%v", got)
				require.Equal(t, tc.want, failure.code)
			})
			t.Run("without a request id", func(t *testing.T) {
				t.Parallel()
				_, dial, posts := gateway(t)
				attempt := newMemberAttempt(dial.build, true)
				rt := &memberRoundTripper{memberAttempt: attempt, deadline: time.Now().Add(5 * time.Second), closeFloor: time.Second, sessionMu: sync.Mutex{}, initialSessionID: "", deleteAttempted: false}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
				resp, err := rt.RoundTrip(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				require.Equal(t, http.StatusBadRequest, resp.StatusCode)
				require.EqualValues(t, 1, posts.Load(), "the POST is not replayed")
				got := memberClientFailure(t.Context(), testenv.NewLogger(t), attempt, dial, member, errors.New("notification refused"))
				require.EqualError(t, got, `server "fixture" call failed with status 400`)
				failure, ok := errors.AsType[memberConnectionError](got)
				require.True(t, ok, "%v", got)
				require.Equal(t, tc.want, failure.code)
			})
		})
	}
}

// A tunneled call that hits its deadline is the provider's only once the tunnel forwarded an answer.
func TestMemberClientTunneledDeadlineNeedsAForward(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		forward bool
		want    mcpconnectionattempts.Code
	}{
		"gateway holds the call":           {forward: false, want: mcpconnectionattempts.CodeInternalError},
		"server behind the tunnel is slow": {forward: true, want: mcpconnectionattempts.CodeProviderUnreachable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch req.Method {
				case "server/discover":
					_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"fixture","version":"1"}}}}`, req.ID)
				case "tools/call":
					if tc.forward {
						w.Header().Set(wire.HeaderTunnelAgentSession, "agent-session")
						w.Header().Set("Content-Type", "text/event-stream")
						w.WriteHeader(http.StatusOK)
						http.NewResponseController(w).Flush() //nolint:errcheck // a test server flush
					}
					<-r.Context().Done()
				}
			}))
			t.Cleanup(upstream.Close)
			service, build := memberClientFixture(t, upstream.URL)
			session, _, err := service.connectMetaMember(t.Context(), testenv.NewLogger(t), build, false, time.Second)
			require.NoError(t, err)
			t.Cleanup(func() { _ = session.Close() })

			attempt := newMemberAttempt(build, false)
			ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), memberAttemptKey{}, attempt), 300*time.Millisecond)
			defer cancel()
			_, _, err = callMemberTool(ctx, session, &sdk.CallToolParams{Name: "ping"})
			require.Error(t, err)
			require.Equal(t, tc.forward, attempt.forwarded())

			failure, ok := errors.AsType[memberConnectionError](memberClientFailure(ctx, testenv.NewLogger(t), attempt, memberDial{tunneled: true}, metaMember{slug: "fixture"}, err))
			require.True(t, ok)
			require.Equal(t, tc.want, failure.code)
		})
	}
}

func TestAddApprovedParamHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		approved bool
		version  string
		sent     http.Header
		want     string
	}{
		{name: "adds the approved headers", approved: true, version: mcpversions.Version20260728, sent: http.Header{}, want: "octo"},
		{name: "no approved headers", approved: false, version: mcpversions.Version20260728, sent: http.Header{}, want: ""},
		{name: "a revision without mirrored headers", approved: true, version: "2025-11-25", sent: http.Header{}, want: ""},
		{name: "no negotiated revision", approved: true, version: "", sent: http.Header{}, want: ""},
		{name: "keeps the SDK's headers", approved: true, version: mcpversions.Version20260728, sent: http.Header{"Mcp-Param-Owner": {"listed"}}, want: "listed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			header := tc.sent.Clone()
			if tc.version != "" {
				header.Set(mcpversions.HTTPHeader, tc.version)
			}
			ctx := t.Context()
			if tc.approved {
				ctx = context.WithValue(ctx, approvedParamHeadersKey{}, http.Header{"Mcp-Param-Owner": {"octo"}})
			}
			addApprovedParamHeaders(ctx, header)
			require.Equal(t, tc.want, header.Get("Mcp-Param-Owner"))
		})
	}
}

// TestMemberClientClassifiesARefusalByTheCallNotTheRelisting covers a member
// that refuses the bare call with HeaderMismatch and then rejects the SDK's
// re-listing of tools. The call failed because the member refused it before
// running the tool, so its attempt keeps the refusal's 400 rather than the
// listing's credential rejection, and Code Mode reports the call as rejected.
func TestMemberClientClassifiesARefusalByTheCallNotTheRelisting(t *testing.T) {
	t.Parallel()
	endpoint, callOwners := paramHeaderMember(t, http.StatusUnauthorized)
	service, build := memberClientFixture(t, endpoint)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	attempt := newMemberAttempt(build, false)
	invocation := &metaCodeInvocation{}
	callCtx := context.WithValue(context.WithValue(ctx, memberAttemptKey{}, attempt), metaCodeInvocationKey{}, invocation)
	_, _, err = callMemberTool(callCtx, session, &sdk.CallToolParams{Name: "get_file_contents", Arguments: map[string]any{"owner": "octo", "path": "README.md"}})
	require.Error(t, err)

	require.Equal(t, []string{""}, callOwners(), "the failed listing left nothing to retry with")
	require.Equal(t, http.StatusBadRequest, attempt.status())
	_, rejected := attempt.rejection()
	require.False(t, rejected, "the listing's 401 must not read as the call's credential rejection")
	require.True(t, attempt.memberRefusedHeaders())
	require.True(t, attempt.relistingFailed(), "a pooled session is retired after a re-listing the SDK could not use")
	require.True(t, invocation.rejected, "a HeaderMismatch refusal did not run the tool")
	require.True(t, (&memberSession{session: session}).failsCallsIndependently(), "the refusal leaves an MCP 2026-07-28 session usable")
}

// TestMemberClientDoesNotReportALostRetryAsRejected covers a member that
// refuses the bare call with HeaderMismatch, then runs the tool on the SDK's
// retry and loses the reply. The retry may have run the tool, so the earlier
// refusal must not tell a Code Mode program that the call did not run.
func TestMemberClientDoesNotReportALostRetryAsRejected(t *testing.T) {
	t.Parallel()
	var executions atomic.Int32
	server := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "get_file_contents", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"owner": map[string]any{"type": "string", "x-mcp-header": "Owner"},
		},
	}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		executions.Add(1)
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "contents"}}}, nil
	})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "tools/call" && r.Header.Get("Mcp-Param-Owner") != "" {
			// The tool runs, and then the connection drops before the reply.
			handler.ServeHTTP(httptest.NewRecorder(), r)
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "connection cannot be hijacked", http.StatusInternalServerError)
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				return
			}
			_ = conn.Close()
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	service, build := memberClientFixture(t, upstream.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	session, _, err := service.connectMetaMember(ctx, testenv.NewLogger(t), build, false, time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	attempt := newMemberAttempt(build, false)
	invocation := &metaCodeInvocation{}
	callCtx := context.WithValue(context.WithValue(ctx, memberAttemptKey{}, attempt), metaCodeInvocationKey{}, invocation)
	_, _, err = callMemberTool(callCtx, session, &sdk.CallToolParams{Name: "get_file_contents", Arguments: map[string]any{"owner": "octo"}})
	require.Error(t, err)

	require.EqualValues(t, 1, executions.Load(), "the retry ran the tool")
	require.False(t, invocation.rejected, "a call whose retry may have run is not reported as rejected")
	require.False(t, attempt.memberRefusedHeaders())
}

// A tunnel gateway that refused before a substream opened, whose retry then found no route, sent the member nothing.
func TestMemberRoundTripNamesNoMethodForARefusedTunnelRetry(t *testing.T) {
	t.Parallel()

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(tunnelrouting.ErrorHeader, wire.TunnelErrorNoLiveSession)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(gateway.Close)
	_, base := memberClientFixture(t, gateway.URL)
	build := func(ctx context.Context) (*proxy.Proxy, error) {
		p, err := base(ctx)
		if err != nil {
			return nil, err
		}
		p.UpstreamResponseRetryer = func(context.Context, *http.Response) (*proxy.UpstreamResponseRetry, error) {
			return nil, errors.New("list tunnel retry routes: route store down")
		}
		return p, nil
	}
	rt := &memberRoundTripper{memberAttempt: newMemberAttempt(build, true), deadline: time.Now().Add(time.Minute), closeFloor: time.Second}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	require.Error(t, rt.failure(), "the failure is recorded")
	require.Empty(t, rt.method(), "nothing reached the member")
}
