// Package authgate answers a request that carries no credential, sent to a
// Goa route that requires one, with the same 401 before the route reads its
// body. Goa decodes and validates a request body before it calls a method's
// auth function, so without this gate an unauthenticated caller gets a 400
// that describes the payload schema.
//
// The gate only checks that a credential is present. A present but invalid
// credential still reaches the route, whose auth function rejects it. A body
// whose declared length is over the listener's limit gets RequestBodyLimit's
// 413 first; that answer says nothing about the route's payload.
package authgate

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/oops"
)

// route lists where a secured route reads its credentials. A request that
// sends none of them cannot authenticate.
type route struct {
	headers []string
	cookies []string
	query   []string
}

func (rt route) hasCredential(r *http.Request) bool {
	for _, h := range rt.headers {
		if strings.TrimSpace(r.Header.Get(h)) != "" {
			return true
		}
	}
	for _, c := range rt.cookies {
		if cookie, err := r.Cookie(c); err == nil && cookie.Value != "" {
			return true
		}
	}
	query := r.URL.Query()
	for _, q := range rt.query {
		if strings.TrimSpace(query.Get(q)) != "" {
			return true
		}
	}
	return false
}

// Router is the part of the goahttp muxer the gate needs: chi's Match, which
// goahttp.NewMuxer exposes through the chi router it embeds.
type Router interface {
	Match(rctx *chi.Context, method, path string) bool
}

// New returns the gate for mux. Install it with mux.Use, after the middleware
// that sets credential headers and cookies. It matches each request the way
// chi dispatches it, on the raw path when the URL has one, so an escaped path
// cannot reach a route the gate did not see.
func New(mux goahttp.Muxer) (func(http.Handler) http.Handler, error) {
	router, ok := mux.(Router)
	if !ok {
		return nil, fmt.Errorf("authgate: %T cannot match routes", mux)
	}
	byChiPattern := make(map[string]route, len(routes))
	for key, rt := range routes {
		byChiPattern[wildcard.ReplaceAllString(key, "/*")] = rt
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.RawPath
			if path == "" {
				path = r.URL.Path
			}
			rctx := chi.NewRouteContext()
			if router.Match(rctx, r.Method, path) {
				if rt, ok := byChiPattern[r.Method+" "+rctx.RoutePattern()]; ok && !rt.hasCredential(r) {
					writeUnauthorized(r.Context(), w)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}, nil
}

// goahttp registers a /{*name} wildcard with chi as /*.
var wildcard = regexp.MustCompile(`/\{\*[^}]+\}`)

// unauthorizedBody has the shape of the 401 body Goa writes when a method's
// auth function refuses the request.
type unauthorizedBody struct {
	Name      string `json:"name"`
	ID        string `json:"id"`
	Message   string `json:"message"`
	Temporary bool   `json:"temporary"`
	Timeout   bool   `json:"timeout"`
	Fault     bool   `json:"fault"`
}

func writeUnauthorized(ctx context.Context, w http.ResponseWriter) {
	se := oops.C(oops.CodeUnauthorized).AsGoa(ctx)
	ctx = context.WithValue(ctx, goahttp.ContentTypeKey, "application/json")
	enc := goahttp.ResponseEncoder(ctx, w)
	w.Header().Set("goa-error", se.GoaErrorName())
	w.WriteHeader(http.StatusUnauthorized)
	_ = enc.Encode(unauthorizedBody{
		Name:      se.Name,
		ID:        se.ID,
		Message:   se.Message,
		Temporary: se.Temporary,
		Timeout:   se.Timeout,
		Fault:     se.Fault,
	})
}
