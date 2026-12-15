package ratelimit

import (
	"errors"
	"net/http"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/httpstream"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// LimitedResponder writes the response to a request Check refused.
// Retry-After is already set; the responder writes the 429 status and body,
// such as an HTML error page on a browser route.
type LimitedResponder func(w http.ResponseWriter, r *http.Request, err *LimitedError)

// Middleware charges l for every request before next runs. A refused request
// gets Retry-After and is answered by respond, or by the oops JSON error body
// when respond is nil. A nil l passes every request through.
//
// It must run after the public listener resolves the caller address
// (middleware.PublicHTTPTracing). On the private listener no address is
// resolved, so it limits nothing there.
func Middleware(l *Limiter, respond LimitedResponder) func(http.Handler) http.Handler {
	if l != nil && respond == nil {
		respond = func(w http.ResponseWriter, r *http.Request, err *LimitedError) {
			oops.ErrHandle(l.logger, func(http.ResponseWriter, *http.Request) error { return err }).ServeHTTP(w, r)
		}
	}
	return func(next http.Handler) http.Handler {
		if l == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := l.Check(r.Context(),
				attr.SlogHTTPRoute(httpstream.Route(r)),
				attr.SlogHTTPRequestHeaderUserAgent(r.UserAgent()),
			)
			if limited, ok := errors.AsType[*LimitedError](err); ok {
				w.Header().Set("Retry-After", RetryAfterSeconds(limited.RetryAfter))
				respond(w, r, limited)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
