package remotemcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// A client retrying in a loop folds into a few rows per method, and each method's rows count its own failures.
func TestRequestConnections_RepeatedRejectionsFold(t *testing.T) {
	t.Parallel()

	// More than the limiter's per-key burst, so some must fold.
	const attempts = 12

	conn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	recorder := mcpconnectionattempts.NewRecorder(testenv.NewLogger(t), testenv.NewMeterProvider(t), conn, mcpconnectionattemptstest.LogsOn)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = recorder.Shutdown(cleanupCtx)
	})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(upstream.Close)

	serverID := uuid.New()
	tracerProvider := testenv.NewTracerProvider(t)
	policy, err := guardian.NewUnsafePolicy(tracerProvider, nil)
	require.NoError(t, err)
	p := &proxy.Proxy{
		GuardianPolicy:       policy,
		Logger:               testenv.NewLogger(t),
		Tracer:               tracerProvider.Tracer("request-connections-test"),
		NonStreamingTimeout:  5 * time.Second,
		StreamingTimeout:     5 * time.Second,
		MaxBufferedBodyBytes: proxy.DefaultMaxBufferedBodyBytes,
		RemoteURL:            upstream.URL,
	}
	remotemcp.InstallConnections(p, remotemcp.ConnectionAttribution{
		Scope:            mcpconnectionattempts.ServerScope(uuid.NewString(), uuid.New(), serverID, mcpconnectionattempts.AppUnverified),
		Details:          nil,
		UpstreamOutcomes: true,
		SelfCredential:   false,
		Request:          nil,
	}, recorder, "token")

	bodies := map[string]string{
		"initialize": `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0.0"}}}`,
		"tools_list": `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		"":           `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"protected","arguments":{}}}`,
	}
	for range attempts {
		for _, body := range bodies {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/server", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			rr := httptest.NewRecorder()
			require.NoError(t, p.Post(rr, req))
			require.Equal(t, http.StatusUnauthorized, rr.Code)
		}
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	var rows []struct {
		Reason    string `ch:"reason"`
		SubReason string `ch:"sub_reason"`
		Repeats   uint32 `ch:"repeats"`
	}
	require.NoError(t, conn.Select(t.Context(), &rows, `SELECT reason, sub_reason, repeats FROM mcp_connection_events WHERE server_id = ?`, serverID.String()))
	require.Less(t, len(rows), attempts*len(bodies), "repeats fold instead of writing a row each")
	failures := map[string]int{}
	for _, row := range rows {
		require.Equal(t, mcpconnectionattempts.CodeProviderRejected.String(), row.Reason)
		failures[row.SubReason] += 1 + int(row.Repeats)
	}
	require.Equal(t, map[string]int{"initialize": attempts, "tools_list": attempts, "": attempts}, failures, "each method's rows count only its own failures")
}

// An app retrying against a server that never answers, answers with something other than MCP,
// or answers 503 folds the same way, and the rows still count every failure.
func TestRequestConnections_RepeatedFailedAnswersFold(t *testing.T) {
	t.Parallel()

	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>Welcome</body></html>"))
	}))
	t.Cleanup(page.Close)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)

	for _, tc := range []struct {
		name     string
		upstream string
		want     mcpconnectionattempts.Code
	}{
		{name: "no answer", upstream: closed.URL, want: mcpconnectionattempts.CodeProviderUnreachable},
		{name: "a web page", upstream: page.URL, want: mcpconnectionattempts.CodeNotMCPResponse},
		{name: "503", upstream: down.URL, want: mcpconnectionattempts.CodeProviderServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			written, failures := repeatedFailures(t, tc.upstream, tc.want)
			// The limiter's burst of five, then one row standing for the rest.
			require.Equal(t, map[string]int{"initialize": 6, "tools_list": 6, "": 6}, written, "each method folds on its own key")
			require.Equal(t, map[string]int{"initialize": repeatedAttempts, "tools_list": repeatedAttempts, "": repeatedAttempts}, failures, "each method's rows count only its own failures")
		})
	}
}

// repeatedAttempts is more than the limiter's per-key burst, so some rows must fold.
const repeatedAttempts = 12

// repeatedFailures sends initialize, tools/list and tools/call repeatedly to upstreamURL and
// returns, per method label, the rows written and the failures they stand for.
func repeatedFailures(t *testing.T, upstreamURL string, want mcpconnectionattempts.Code) (written, failures map[string]int) {
	t.Helper()

	conn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	recorder := mcpconnectionattempts.NewRecorder(testenv.NewLogger(t), testenv.NewMeterProvider(t), conn, mcpconnectionattemptstest.LogsOn)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = recorder.Shutdown(cleanupCtx)
	})

	serverID := uuid.New()
	tracerProvider := testenv.NewTracerProvider(t)
	policy, err := guardian.NewUnsafePolicy(tracerProvider, nil)
	require.NoError(t, err)
	p := &proxy.Proxy{
		GuardianPolicy:       policy,
		Logger:               testenv.NewLogger(t),
		Tracer:               tracerProvider.Tracer("request-connections-test"),
		NonStreamingTimeout:  5 * time.Second,
		StreamingTimeout:     5 * time.Second,
		MaxBufferedBodyBytes: proxy.DefaultMaxBufferedBodyBytes,
		RemoteURL:            upstreamURL,
	}
	remotemcp.InstallConnections(p, remotemcp.ConnectionAttribution{
		Scope:            mcpconnectionattempts.ServerScope(uuid.NewString(), uuid.New(), serverID, mcpconnectionattempts.AppUnverified),
		Details:          nil,
		UpstreamOutcomes: true,
		SelfCredential:   false,
		Request:          nil,
	}, recorder, "token")

	bodies := map[string]string{
		"initialize": `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0.0"}}}`,
		"tools_list": `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		"":           `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"protected","arguments":{}}}`,
	}
	for range repeatedAttempts {
		for _, body := range bodies {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/server", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			_ = p.Post(httptest.NewRecorder(), req)
		}
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	var rows []struct {
		Reason    string `ch:"reason"`
		SubReason string `ch:"sub_reason"`
		Repeats   uint32 `ch:"repeats"`
	}
	require.NoError(t, conn.Select(t.Context(), &rows, `SELECT reason, sub_reason, repeats FROM mcp_connection_events WHERE server_id = ?`, serverID.String()))
	failures, written = map[string]int{}, map[string]int{}
	for _, row := range rows {
		require.Equal(t, want.String(), row.Reason)
		failures[row.SubReason] += 1 + int(row.Repeats)
		written[row.SubReason]++
	}
	return written, failures
}
