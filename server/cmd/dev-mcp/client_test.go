package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestLoginReportsRateLimitEvenWithAStaleSessionCookie(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)

	base, err := url.Parse(server.URL)
	require.NoError(t, err)
	client := newAPIClient(base, false, testenv.NewLogger(t))
	client.hc.Jar.SetCookies(base, []*http.Cookie{{Name: sessionCookieName, Value: "stale"}})

	err = client.login(t.Context())
	require.ErrorContains(t, err, "429")
	require.ErrorContains(t, err, "retry after 3 seconds")
}
