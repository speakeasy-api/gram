package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/middleware"
)

func TestRouteLabelerMiddlewareAddsHTTPRoute(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	mux := goahttp.NewMuxer()
	mux.Use(func(h http.Handler) http.Handler {
		return otelhttp.NewHandler(h, "http",
			otelhttp.WithMeterProvider(meterProvider),
		)
	})
	mux.Use(middleware.RouteLabelerMiddleware)

	mux.Handle("GET", "/api/v1/projects/{projectID}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/projects/abc123")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)

	var duration metricdata.Metrics
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name == "http.server.request.duration" {
			duration = m
			break
		}
	}
	require.NotEmpty(t, duration.Name, "http.server.request.duration metric not found")

	metricdatatest.AssertHasAttributes(t, duration,
		attr.HTTPRoute("/api/v1/projects/{projectID}"),
	)
}

func TestRouteLabelerMiddlewareNoRouteOnUnmatchedRequest(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	mux := goahttp.NewMuxer()
	mux.Use(func(h http.Handler) http.Handler {
		return otelhttp.NewHandler(h, "http",
			otelhttp.WithMeterProvider(meterProvider),
		)
	})
	mux.Use(middleware.RouteLabelerMiddleware)

	mux.Handle("GET", "/api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/does-not-exist")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)

	var duration metricdata.Metrics
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name == "http.server.request.duration" {
			duration = m
			break
		}
	}
	require.NotEmpty(t, duration.Name, "http.server.request.duration metric not found")

	hist, ok := duration.Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, hist.DataPoints, 1)

	attrs := hist.DataPoints[0].Attributes
	_, found := attrs.Value(attr.HTTPRouteKey)
	require.False(t, found, "http.route should not be present for unmatched routes")
}

func TestBypassRoutePatterns(t *testing.T) {
	t.Parallel()
	proxy := http.NewServeMux()
	proxy.HandleFunc("GET /hooks/releases/{version}/{asset}", func(http.ResponseWriter, *http.Request) {})
	resolve := func(r *http.Request) string {
		if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
			return "GET /healthz"
		}
		return middleware.ServeMuxPattern(proxy, r)
	}
	cases := map[string]struct {
		method, path, pattern string
	}{
		"healthz":           {http.MethodGet, "/healthz", "GET /healthz"},
		"healthz post":      {http.MethodPost, "/healthz", ""},
		"proxy route":       {http.MethodGet, "/hooks/releases/v1.0.0/hooks-linux-amd64", "GET /hooks/releases/{version}/{asset}"},
		"proxy prefix miss": {http.MethodGet, "/hooks/releases/v1.0.0", ""},
		"unrelated route":   {http.MethodGet, "/rpc/toolsets.list", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got string
			middleware.BypassRoutePatterns(resolve)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = r.Pattern
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.path, nil))
			require.Equal(t, tc.pattern, got)
		})
	}

	t.Run("keeps an existing pattern", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.Pattern = "GET /healthz/{x}"
		var got string
		middleware.BypassRoutePatterns(resolve)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = r.Pattern
		})).ServeHTTP(httptest.NewRecorder(), req)
		require.Equal(t, "GET /healthz/{x}", got)
	})
}
