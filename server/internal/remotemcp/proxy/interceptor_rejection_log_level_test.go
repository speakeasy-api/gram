package proxy_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
)

func TestProxy_Post_InterceptorRejectionLogLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		err       error
		wantLevel string
	}{
		{
			name:      "unknown tool is the caller's fault",
			err:       &proxy.RejectError{Code: proxy.RejectCodeInvalidParams, Message: "this tool isn't available on this MCP server", Data: nil},
			wantLevel: slog.LevelWarn.String(),
		},
		{
			name:      "invalid request is the caller's fault",
			err:       &proxy.RejectError{Code: proxy.RejectCodeInvalidRequest, Message: "bad request", Data: nil},
			wantLevel: slog.LevelWarn.String(),
		},
		{
			name:      "mismatched mirrored header is the caller's fault",
			err:       &proxy.RejectError{Code: proxy.RejectCodeHeaderMismatch, Message: "header mismatch", Data: nil},
			wantLevel: slog.LevelWarn.String(),
		},
		{
			name:      "internal rejection stays an error",
			err:       &proxy.RejectError{Code: proxy.RejectCodeInternalError, Message: "catalog unavailable", Data: nil},
			wantLevel: slog.LevelError.String(),
		},
		{
			name:      "policy rejection stays an error",
			err:       &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "policy violation", Data: nil},
			wantLevel: slog.LevelError.String(),
		},
		{
			name:      "untyped rejection stays an error",
			err:       errors.New("read tool catalog: connection refused"),
			wantLevel: slog.LevelError.String(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
				t.Error("upstream must not be called when an interceptor rejects tools/call")
			}))
			t.Cleanup(upstream.Close)

			var logs bytes.Buffer
			p := newProxyForTest(t, upstream.URL)
			p.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil}))
			p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
				&mockToolsCallRequestInterceptor{name: "tools-call-authz", called: nil, order: nil, err: tc.err, lastCall: nil},
			}

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
			req.Header.Set("Content-Type", "application/json")

			rr := httptest.NewRecorder()
			require.NoError(t, p.Post(rr, req))

			var levels []string
			for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
				var record struct {
					Level string `json:"level"`
					Msg   string `json:"msg"`
				}
				require.NoError(t, json.Unmarshal([]byte(line), &record))
				if record.Msg == "remote mcp proxy interceptor rejected" {
					levels = append(levels, record.Level)
				}
			}
			require.Equal(t, []string{tc.wantLevel}, levels)
		})
	}
}
