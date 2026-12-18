package middleware

import (
	"context"
	"net/http"
	"net/url"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/speakeasy-api/gram/server/internal/requestip"
)

type originalIPHeadersKey struct{}

// originalIPHeaders transfers headers and the request URL through tracing
// without retaining them in contexts that application handlers may detach for
// background work.
type originalIPHeaders struct {
	// header and url are cleared before application handlers can derive a
	// context.
	header http.Header
	url    *url.URL
}

// PublicHTTPTracing resolves the edge client IP and instruments a public
// listener together. It must not wrap the private ingress listener.
// OpenTelemetry sees only the resolved forwarding address at span creation,
// including sampling; application handlers retain the original headers and
// transport peer. Every public ingress must overwrite X-Client-IP.
func PublicHTTPTracing(serverName string, options ...otelhttp.Option) func(http.Handler) http.Handler {
	options = append([]otelhttp.Option{
		otelhttp.WithServerName(serverName),
		// Trust is classified from the request as received, not the redacted
		// URL otelhttp sees, so it matches DropInboundOTelBaggage.
		otelhttp.WithPublicEndpointFn(func(r *http.Request) bool {
			if original, ok := r.Context().Value(originalIPHeadersKey{}).(*originalIPHeaders); ok && original.url != nil {
				return isOTelPublicPath(original.url.Path)
			}
			return IsOTelPublicEndpoint(r)
		}),
	}, options...)

	return func(next http.Handler) http.Handler {
		traced := otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Keep the span context installed by otelhttp while restoring the
			// application's headers, rather than restoring the original request.
			original, _ := r.Context().Value(originalIPHeadersKey{}).(*originalIPHeaders)
			restored := r.WithContext(r.Context())
			restored.Header = original.header
			restored.URL = original.url
			original.header = nil
			original.url = nil
			next.ServeHTTP(w, restored)
		}), "http", options...)

		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			result := requestip.Resolve(r)
			ctx := requestip.WithContext(r.Context(), result)
			ctx = context.WithValue(ctx, originalIPHeadersKey{}, &originalIPHeaders{header: r.Header, url: r.URL})
			forTracing := r.WithContext(ctx)
			// Spans record url.path and url.query, so credential path segments
			// and sensitive query parameters are redacted the same way as in
			// request logs.
			forTracing.URL, _ = redactURL(r.URL)
			forTracing.Header = r.Header.Clone()
			if forTracing.Header == nil {
				forTracing.Header = make(http.Header)
			}
			forTracing.Header.Del("X-Forwarded-For")
			if result.Addr.IsValid() {
				forTracing.Header.Set("X-Forwarded-For", result.String())
			}
			traced.ServeHTTP(w, forTracing)
		})
	}
}
