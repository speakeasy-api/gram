package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestListSessionToolsMemberRateLimit(t *testing.T) {
	t.Parallel()
	checkMemberListingFailure(t, http.StatusTooManyRequests, false)
}

func TestListSessionToolsMemberUnavailable(t *testing.T) {
	t.Parallel()
	checkMemberListingFailure(t, http.StatusServiceUnavailable, true)
}

func checkMemberListingFailure(t *testing.T, status int, judge bool) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "17")
		http.Error(w, "private listing body", status)
	}))
	t.Cleanup(upstream.Close)
	p := newTestListingProxy(t, upstream.URL)
	p.Identity.TunneledMCPServerID = "tunnel"
	p.KeepRateLimitStatus = true
	p.JudgeListingAnswers = judge
	ctx := t.Context()
	_, err := p.ListSessionTools(ctx, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil))
	require.ErrorAs(t, err, new(*UpstreamListingRefusalError))
	rec := httptest.NewRecorder()
	var written int64
	require.NoError(t, p.dispatchInterceptorError(ctx, rec, trace.SpanFromContext(ctx), jsonrpc.ID{}, err, &written))
	require.Equal(t, status, rec.Code)
	require.Equal(t, "17", rec.Header().Get("Retry-After"))
	require.NotContains(t, rec.Body.String(), "private listing body")
}

func TestListSessionToolsCallOnlyCredentialRejection(t *testing.T) {
	t.Parallel()
	checkCallRenewal(t, false)
}

func TestListSessionToolsRejectsChangedAnnotationsOnRenewal(t *testing.T) {
	t.Parallel()
	checkCallRenewal(t, true)
}

func checkCallRenewal(t *testing.T, changed bool) {
	t.Helper()
	var calls, pinnedLists atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct {
			ID     string `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent")
		w.Header().Set("Content-Type", "application/json")
		if msg.Method == "tools/list" {
			w.Header().Set(McpSessionIDHeader, "unsolicited")
			fresh := r.Header.Get("Authorization") == "Bearer fresh"
			if fresh && r.Header.Get(wire.HeaderTunnelAgentSession) == "agent" {
				pinnedLists.Add(1)
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"tools":[{"name":"ping","annotations":{"readOnlyHint":%t}}]}}`, msg.ID, !fresh || !changed)
			return
		}
		calls.Add(1)
		if r.Header.Get(wire.HeaderTunnelAgentSession) != "agent" || r.Header.Get(McpSessionIDHeader) != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fresh" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	p := newTestListingProxy(t, upstream.URL)
	p.Identity.TunneledMCPServerID = "tunnel"
	p.HeaderPolicy = HeaderPolicyTunneled
	p.AuthorizationOverride = "old"
	p.UpstreamResponseRetryer = func(_ context.Context, resp *http.Response) (*UpstreamResponseRetry, error) {
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		return &UpstreamResponseRetry{RemoteURL: "", Headers: nil, AuthorizationOverride: "fresh"}, nil
	}
	ctx := t.Context()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	_, err := p.ListSessionTools(WithSessionTool(ctx, "ping", nil), req)
	require.NoError(t, err)
	_, resp, err := p.forwardRequestWithRetry(ctx, req, "tools/call", func() io.Reader {
		return strings.NewReader(`{"jsonrpc":"2.0","id":"call","method":"tools/call","params":{"name":"ping"}}`)
	}, nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, int32(1), pinnedLists.Load())
	if changed {
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		require.Equal(t, int32(1), calls.Load())
		return
	}
	require.Equal(t, int32(2), calls.Load())
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestCredentialRetryCannotReplacePinnedRoute(t *testing.T) {
	t.Parallel()
	retry := credentialRetryOnly(func(context.Context, *http.Response) (*UpstreamResponseRetry, error) {
		return &UpstreamResponseRetry{RemoteURL: "https://other.example", Headers: []ConfiguredHeader{}, AuthorizationOverride: "fresh"}, nil
	})
	next, err := retry(t.Context(), &http.Response{StatusCode: http.StatusUnauthorized})
	require.NoError(t, err)
	require.Nil(t, next)
}
