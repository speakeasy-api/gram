package remotesessions

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRetryableRejection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		statusCode int
		want       bool
	}{
		{name: "service unavailable", statusCode: http.StatusServiceUnavailable, want: true},
		{name: "too many requests", statusCode: http.StatusTooManyRequests, want: true},
		{name: "internal server error", statusCode: http.StatusInternalServerError, want: false},
		{name: "unauthorized", statusCode: http.StatusUnauthorized, want: false},
		{name: "bad request", statusCode: http.StatusBadRequest, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.want, retryableRejection(tc.statusCode))
		})
	}
}
