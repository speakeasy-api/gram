package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSetRetryAfterThroughWithRetryAfterHeader(t *testing.T) {
	t.Parallel()

	handler := WithRetryAfterHeader(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetRetryAfter(r.Context(), 1500*time.Millisecond)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/", nil))

	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.Equal(t, "2", recorder.Result().Header.Get("Retry-After"))
}

func TestSetRetryAfterWithoutWithRetryAfterHeaderDoesNothing(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, func() { SetRetryAfter(t.Context(), time.Minute) })
}
