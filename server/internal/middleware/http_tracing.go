package middleware

import (
	"context"
	"net/http"
	"net/url"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

type originalURLKey struct{}

// originalURL carries the request URL through tracing without retaining it in
// contexts that application handlers may detach for background work.
type originalURL struct {
	// url is cleared before application handlers can derive a context.
	url *url.URL
}

// HTTPTracing instruments a listener with otelhttp. Server spans record
// url.path and url.query, so otelhttp sees the request URL with credential
// path segments and sensitive query parameters redacted the same way as in
// request logs, while application handlers still receive the original URL.
// Public listeners use PublicHTTPTracing, which does the same and also
// resolves the edge client IP.
func HTTPTracing(operation string, options ...otelhttp.Option) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		traced := otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			original, ok := r.Context().Value(originalURLKey{}).(*originalURL)
			if !ok || original.url == nil {
				next.ServeHTTP(w, r)
				return
			}
			// Keep the span context installed by otelhttp while restoring the
			// application's URL, rather than restoring the original request.
			restored := r.WithContext(r.Context())
			restored.URL = original.url
			original.url = nil
			next.ServeHTTP(w, restored)
		}), operation, options...)

		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			safe, changed := redactURL(r.URL)
			if !changed {
				traced.ServeHTTP(w, r)
				return
			}
			ctx := context.WithValue(r.Context(), originalURLKey{}, &originalURL{url: r.URL})
			forTracing := r.WithContext(ctx)
			forTracing.URL = safe
			traced.ServeHTTP(w, forTracing)
		})
	}
}
