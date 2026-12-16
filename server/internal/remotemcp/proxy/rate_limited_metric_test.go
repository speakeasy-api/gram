package proxy_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// rateLimitedPoints is what the rate-limit counter recorded, by attribute set.
func rateLimitedPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.DataPoint[int64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != proxy.MeterRateLimited {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			return sum.DataPoints
		}
	}
	return nil
}

// A server's 429 is counted per server and method, and says whether a gateway sent the request, never which.
func TestProxy_Post_CountsRateLimitsPerServer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		body    string
		gateway string
		method  string
	}{
		{name: "direct initialize", body: initializeRequest, method: "initialize"},
		{name: "gateway tools/list", body: toolsListRequest, gateway: "gateway-abc", method: "tools/list"},
		{name: "unknown method", body: `{"jsonrpc":"2.0","id":3,"method":"x-vendor/custom-request"}`, method: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("rate limit exceeded"))
			}))
			t.Cleanup(upstream.Close)

			reader := sdkmetric.NewManualReader()
			p := newProxyForTest(t, upstream.URL)
			p.Metrics = proxy.NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), testenv.NewLogger(t))
			p.Identity = proxy.ServerIdentity{RemoteMCPServerID: "srv-abc", TunneledMCPServerID: "", McpServerID: "mcp-abc", MetaMCPServerID: tc.gateway}
			p.KeepRateLimitStatus = tc.gateway != ""

			for range 2 {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				require.NoError(t, p.Post(httptest.NewRecorder(), req))
			}

			points := rateLimitedPoints(t, reader)
			require.Len(t, points, 1)
			require.Equal(t, int64(2), points[0].Value)
			require.Equal(t, attribute.NewSet(
				attr.McpMethod(tc.method),
				attr.RemoteMCPProxyViaGateway(tc.gateway != ""),
				attr.RemoteMCPServerID("srv-abc"),
				attr.McpServerID("mcp-abc"),
			), points[0].Attributes)
		})
	}
}

// Only a 429 is a rate limit: a server error or a served request counts nothing.
func TestProxy_Post_CountsOnlyRateLimits(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
			}))
			t.Cleanup(upstream.Close)

			reader := sdkmetric.NewManualReader()
			p := newProxyForTest(t, upstream.URL)
			p.Metrics = proxy.NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), testenv.NewLogger(t))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
			req.Header.Set("Content-Type", "application/json")
			_ = p.Post(httptest.NewRecorder(), req)

			require.Empty(t, rateLimitedPoints(t, reader))
		})
	}
}

// A redirect that turned the POST into a GET carried no JSON-RPC message, so its 429 names no method; one that kept the POST keeps it.
func TestProxy_Post_CountsARedirectedRateLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		redirect int
		method   string
	}{
		{redirect: http.StatusSeeOther, method: "none"},
		{redirect: http.StatusTemporaryRedirect, method: "initialize"},
	} {
		t.Run(http.StatusText(tc.redirect), func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/limited" {
					http.Redirect(w, r, "/limited", tc.redirect)
					return
				}
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			t.Cleanup(upstream.Close)

			reader := sdkmetric.NewManualReader()
			var logs bytes.Buffer
			p := newRateLimitLoggingProxy(t, upstream.URL, &logs)
			p.Metrics = proxy.NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), testenv.NewLogger(t))

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
			req.Header.Set("Content-Type", "application/json")
			_ = p.Post(httptest.NewRecorder(), req)

			points := rateLimitedPoints(t, reader)
			require.Len(t, points, 1)
			method, _ := points[0].Attributes.Value(attr.McpMethodKey)
			require.Equal(t, tc.method, method.AsString())
			lines := rateLimitedLines(t, &logs)
			require.Len(t, lines, 1)
			require.EqualValues(t, len(lines), points[0].Value)
			require.Equal(t, tc.method, lines[0]["gram.mcp.method"])
		})
	}
}
