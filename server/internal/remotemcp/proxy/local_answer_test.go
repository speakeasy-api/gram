package proxy_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
)

const skillsListRequest = `{"jsonrpc":"2.0","id":7,"method":"skills/list","params":{}}`

// funcAnswerer is a [proxy.LocalAnswerer] backed by a function.
type funcAnswerer func(ctx context.Context, req *jsonrpc.Request) (json.RawMessage, bool, error)

func (f funcAnswerer) Name() string { return "test-answerer" }

func (f funcAnswerer) AnswerLocally(ctx context.Context, req *jsonrpc.Request) (json.RawMessage, bool, error) {
	return f(ctx, req)
}

// funcEditor is a [proxy.ResponseEditor] backed by a function.
type funcEditor func(ctx context.Context, edit *proxy.ResponseEdit) error

func (f funcEditor) Name() string { return "test-editor" }

func (f funcEditor) EditResponse(ctx context.Context, edit *proxy.ResponseEdit) error {
	return f(ctx, edit)
}

func postForTest(t *testing.T, p *proxy.Proxy, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	return rr
}

func TestProxy_Post_LocalAnswerer_AnswersWithoutForwarding(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called for a locally answered request")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.LocalAnswerers = []proxy.LocalAnswerer{funcAnswerer(func(_ context.Context, req *jsonrpc.Request) (json.RawMessage, bool, error) {
		require.Equal(t, "skills/list", req.Method)
		return json.RawMessage(`{"jsonrpc":"2.0","id":7,"result":{"skills":[]}}`), true, nil
	})}

	rr := postForTest(t, p, skillsListRequest)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.JSONEq(t, `{"jsonrpc":"2.0","id":7,"result":{"skills":[]}}`, rr.Body.String())
}

func TestProxy_Post_LocalAnswerer_DeclinedRequestIsForwarded(t *testing.T) {
	t.Parallel()

	var forwarded int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		forwarded++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(resourcesReadResponse))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.LocalAnswerers = []proxy.LocalAnswerer{funcAnswerer(func(context.Context, *jsonrpc.Request) (json.RawMessage, bool, error) {
		return nil, false, nil
	})}

	rr := postForTest(t, p, resourcesReadRequest)
	require.Equal(t, 1, forwarded)
	require.Contains(t, rr.Body.String(), "127.0.0.1 localhost")
}

func TestProxy_Post_LocalAnswerer_ErrorIsJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when the local answerer fails")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.LocalAnswerers = []proxy.LocalAnswerer{funcAnswerer(func(context.Context, *jsonrpc.Request) (json.RawMessage, bool, error) {
		return nil, false, &proxy.RejectError{Code: -32602, Message: "no skill is served at skill://x/y/SKILL.md", Data: nil}
	})}

	rr := postForTest(t, p, skillsListRequest)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), `"id":7`)
	require.Contains(t, rr.Body.String(), `"code":-32602`)
}

func TestProxy_Post_LocalAnswerer_NotConsultedForNotifications(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.LocalAnswerers = []proxy.LocalAnswerer{funcAnswerer(func(context.Context, *jsonrpc.Request) (json.RawMessage, bool, error) {
		t.Error("a notification has no reply for a local answerer to give")
		return nil, false, nil
	})}

	rr := postForTest(t, p, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	require.Equal(t, http.StatusAccepted, rr.Code)
}

func TestProxy_Post_ResponseEditor_ReplacesJSONResult(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":7,"result":{"skills":[{"name":"a"}]}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ResponseEditors = []proxy.ResponseEditor{funcEditor(func(_ context.Context, edit *proxy.ResponseEdit) error {
		require.Equal(t, "skills/list", edit.Request.Method)
		require.JSONEq(t, `{"skills":[{"name":"a"}]}`, string(edit.Result()))
		edit.SetResult(json.RawMessage(`{"skills":[{"name":"a"},{"name":"b"}]}`))
		return nil
	})}

	rr := postForTest(t, p, skillsListRequest)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":7,"result":{"cacheScope":"private","ttlMs":0,"skills":[{"name":"a"},{"name":"b"}]}}`, rr.Body.String())
}

func TestProxy_Post_ResponseEditor_ReplacesErrorWithResult(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":7,"error":{"code":-32601,"message":"Method not found"}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ResponseEditors = []proxy.ResponseEditor{funcEditor(func(_ context.Context, edit *proxy.ResponseEdit) error {
		code, failed := edit.ErrorCode()
		require.True(t, failed)
		require.EqualValues(t, -32601, code)
		require.Nil(t, edit.Result())
		edit.SetResult(json.RawMessage(`{"skills":[]}`))
		return nil
	})}

	rr := postForTest(t, p, skillsListRequest)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":7,"result":{"cacheScope":"private","ttlMs":0,"skills":[]}}`, rr.Body.String())
}

func TestProxy_Post_ResponseEditor_EditsOnlyTheSSEResponseEvent(t *testing.T) {
	t.Parallel()

	progress := `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.5}}`
	body := sseBody(progress, `{"jsonrpc":"2.0","id":7,"result":{"skills":[]}}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	var edits int
	p := newProxyForTest(t, upstream.URL)
	p.ResponseEditors = []proxy.ResponseEditor{funcEditor(func(_ context.Context, edit *proxy.ResponseEdit) error {
		edits++
		edit.SetResult(json.RawMessage(`{"skills":[{"name":"gram"}]}`))
		return nil
	})}

	rr := postForTest(t, p, skillsListRequest)
	require.Equal(t, 1, edits, "only the response to the user's request is edited")
	require.Contains(t, rr.Body.String(), `"progressToken":"p"`)
	require.Contains(t, rr.Body.String(), `"skills":[{"name":"gram"}]`)
	require.Contains(t, rr.Body.String(), `"cacheScope":"private"`)
}

func TestProxy_Post_ResponseEditor_ErrorRejectsResponse(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":7,"result":{"skills":[]}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ResponseEditors = []proxy.ResponseEditor{funcEditor(func(context.Context, *proxy.ResponseEdit) error {
		return &proxy.RejectError{Code: proxy.RejectCodeInternalError, Message: "listing failed", Data: nil}
	})}

	rr := postForTest(t, p, skillsListRequest)
	require.Contains(t, rr.Body.String(), `"id":7`)
	require.Contains(t, rr.Body.String(), "listing failed")
}

// funcResourcesReadInterceptor is a [proxy.ResourcesReadRequestInterceptor]
// backed by a function.
type funcResourcesReadInterceptor func(ctx context.Context, req *proxy.ResourcesReadRequest) error

func (f funcResourcesReadInterceptor) Name() string { return "test-resources-read" }

func (f funcResourcesReadInterceptor) InterceptResourcesReadRequest(ctx context.Context, req *proxy.ResourcesReadRequest) error {
	return f(ctx, req)
}

func TestProxy_Post_LocalAnswerer_SkipsForwardedReadLimits(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called for a locally answered request")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ResourcesReadRequestInterceptors = []proxy.ResourcesReadRequestInterceptor{funcResourcesReadInterceptor(func(context.Context, *proxy.ResourcesReadRequest) error {
		return &proxy.RejectError{Code: proxy.RejectCodeInvalidRequest, Message: "usage cap reached", Data: nil}
	})}
	p.LocalAnswerers = []proxy.LocalAnswerer{funcAnswerer(func(context.Context, *jsonrpc.Request) (json.RawMessage, bool, error) {
		return json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"contents":[]}}`), true, nil
	})}

	rr := postForTest(t, p, resourcesReadRequest)
	require.Equal(t, http.StatusOK, rr.Code)
	require.NotContains(t, rr.Body.String(), "usage cap reached", "a read Speakeasy answers itself is not metered as a forwarded read")
}
