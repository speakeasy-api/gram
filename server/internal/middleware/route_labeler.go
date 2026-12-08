package middleware

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/httpstream"
)

// RouteLabelerMiddleware enriches HTTP metric attributes recorded by otelhttp.
//
// This middleware must be registered after otelhttp so that the Labeler is
// present in the request context.
func RouteLabelerMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if labeler, ok := otelhttp.LabelerFromContext(r.Context()); ok {
			// otelhttp (v0.67.0) reads r.Pattern for trace span attributes
			// but does not populate it for metric attributes. Add http.route
			// via the Labeler so metrics like http.server.request.duration
			// can be segmented by route. Remove this if a future otelhttp
			// version populates MetricAttributes.Route from r.Pattern.
			if route := httpstream.Route(r); route != "" {
				labeler.Add(attr.HTTPRoute(route))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// BypassRoutePatterns sets r.Pattern from resolve for requests the outer mux
// has no pattern for, such as /healthz and the proxies dispatched ahead of the
// Goa mux, whose own muxes set it only after telemetry has read it. resolve
// returns "" when nothing will match. It must run before tracing and logging.
func BypassRoutePatterns(resolve func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Pattern == "" {
				if pattern := resolve(r); pattern != "" {
					r = r.WithContext(r.Context())
					r.Pattern = pattern
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ServeMuxPattern returns the pattern h would match for r when h is an
// *http.ServeMux, and "" otherwise or when nothing matches.
func ServeMuxPattern(h http.Handler, r *http.Request) string {
	mux, ok := h.(*http.ServeMux)
	if !ok {
		return ""
	}
	_, pattern := mux.Handler(r)
	return pattern
}
