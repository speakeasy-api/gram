package ratelimit

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
}

func TestMiddlewareRefusalWritesDefaultBody(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: 1500 * time.Millisecond}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(logger))

	req := httptest.NewRequestWithContext(callerContext(t, "203.0.113.7"), http.MethodPost, "/register", nil)
	req.Pattern = "POST /register"
	req.Header.Set("User-Agent", "test-agent/1.0")
	w := httptest.NewRecorder()
	Middleware(limiter, nil)(okHandler()).ServeHTTP(w, req)

	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Equal(t, "2", w.Header().Get("Retry-After"))
	var body struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, string(oops.CodeRateLimitExceeded), body.Name)

	var refusal struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refusal))
	lines := logs.lines()
	require.Len(t, lines, 1)
	require.Equal(t, "/register", lines[0]["http.route"])
	require.Equal(t, "test-agent/1.0", lines[0]["http.request.header.user_agent"])
	require.Equal(t, refusal.ID, lines[0]["error.id"])
	require.NotContains(t, logs.String(), "203.0.113.7")
}

func TestMiddlewareRefusalUsesCustomResponder(t *testing.T) {
	t.Parallel()

	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(testenv.NewLogger(t)))
	respond := func(w http.ResponseWriter, _ *http.Request, err *LimitedError) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("<p>slow down " + err.Name + "</p>"))
	}

	req := httptest.NewRequestWithContext(callerContext(t, "203.0.113.7"), http.MethodGet, "/authorize", nil)
	w := httptest.NewRecorder()
	Middleware(limiter, respond)(okHandler()).ServeHTTP(w, req)

	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Equal(t, "60", w.Header().Get("Retry-After"))
	require.Equal(t, "<p>slow down test</p>", w.Body.String())
}

func TestMiddlewareAllowedPassesThrough(t *testing.T) {
	t.Parallel()

	store := &fakeStore{result: Result{Allowed: true, Remaining: 3, RetryAfter: 0}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP))

	req := httptest.NewRequestWithContext(callerContext(t, "203.0.113.7"), http.MethodGet, "/authorize", nil)
	w := httptest.NewRecorder()
	Middleware(limiter, nil)(okHandler()).ServeHTTP(w, req)

	require.Equal(t, http.StatusNoContent, w.Code)
	require.Empty(t, w.Header().Get("Retry-After"))
}

func TestMiddlewareStoreFailurePassesThrough(t *testing.T) {
	t.Parallel()

	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: 0}, err: errors.New("redis down")}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(testenv.NewLogger(t)))

	req := httptest.NewRequestWithContext(callerContext(t, "203.0.113.7"), http.MethodGet, "/authorize", nil)
	w := httptest.NewRecorder()
	Middleware(limiter, nil)(okHandler()).ServeHTTP(w, req)

	require.Equal(t, http.StatusNoContent, w.Code)
	require.Empty(t, w.Header().Get("Retry-After"))
}

func TestMiddlewareNilLimiterPassesThrough(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequestWithContext(callerContext(t, "203.0.113.7"), http.MethodGet, "/authorize", nil)
	w := httptest.NewRecorder()
	Middleware(nil, nil)(okHandler()).ServeHTTP(w, req)

	require.Equal(t, http.StatusNoContent, w.Code)
}
