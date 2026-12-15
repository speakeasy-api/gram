package ratelimit

import (
	"context"
	"net/http"
	"time"
)

type retryAfterHeaderKey struct{}

// WithRetryAfterHeader lets the handler behind next set Retry-After on its
// response with SetRetryAfter. Goa endpoints need it: their error encoding
// cannot set response headers from a returned error.
func WithRetryAfterHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), retryAfterHeaderKey{}, w.Header())
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// SetRetryAfter sets Retry-After to d, in whole seconds, on the response of a
// request served through WithRetryAfterHeader. It does nothing for any other
// request.
func SetRetryAfter(ctx context.Context, d time.Duration) {
	if header, ok := ctx.Value(retryAfterHeaderKey{}).(http.Header); ok {
		header.Set("Retry-After", RetryAfterSeconds(d))
	}
}
