package control

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func serve(t *testing.T, mux http.Handler, method, path string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	return rec.Code
}

func TestControlServer_DebugEndpointsOffByDefault(t *testing.T) {
	t.Parallel()

	mux := (&Server{}).newMux(okHandler())

	for _, path := range []string{"/debug/pprof/", "/debug/pprof/cmdline", "/debug/pprof/profile", "/debug/pprof/symbol", "/debug/pprof/trace"} {
		require.Equal(t, http.StatusNotFound, serve(t, mux, http.MethodGet, path), path)
	}
	require.Equal(t, http.StatusNotFound, serve(t, mux, http.MethodPost, "/panic"))
	require.Equal(t, http.StatusOK, serve(t, mux, http.MethodGet, "/healthz"))
	require.Equal(t, http.StatusOK, serve(t, mux, http.MethodGet, "/livez"))
}

func TestControlServer_DebugEndpointsEnabled(t *testing.T) {
	t.Parallel()

	mux := (&Server{EnableDebugEndpoints: true}).newMux(okHandler())

	require.Equal(t, http.StatusOK, serve(t, mux, http.MethodGet, "/debug/pprof/"))
	require.Equal(t, http.StatusOK, serve(t, mux, http.MethodGet, "/healthz"))

	_, pattern := mux.Handler(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/panic", nil))
	require.Equal(t, "POST /panic", pattern)
}
