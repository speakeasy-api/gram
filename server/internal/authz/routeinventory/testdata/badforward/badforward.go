// Package badforward registers routes through a forwarder that branches.
package badforward

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	goahttp "goa.design/goa/v3/http"
)

func Attach(mux goahttp.Muxer, legacy bool) {
	handle := func(method, pattern string) {
		if legacy {
			mux.Handle(method, pattern, func(http.ResponseWriter, *http.Request) {})
		} else {
			mux.Handle(method, pattern+"/v2", func(http.ResponseWriter, *http.Request) {})
		}
	}
	handle(http.MethodGet, "/a")
}

func AttachEarlyReturn(mux goahttp.Muxer, legacy bool) {
	handle := func(method, pattern string) {
		if legacy {
			return
		}
		mux.Handle(method, pattern, func(http.ResponseWriter, *http.Request) {})
	}
	handle(http.MethodGet, "/b")
}

func AttachReassigned(mux goahttp.Muxer) {
	handle := func(method, pattern string) {
		mux.Handle(method, pattern, func(http.ResponseWriter, *http.Request) {})
	}
	handle = func(method, pattern string) {
		mux.Handle(method, pattern+"/v2", func(http.ResponseWriter, *http.Request) {})
	}
	handle(http.MethodGet, "/c")
}

func AttachChangedParam(mux goahttp.Muxer) {
	handle := func(method, pattern string) {
		pattern = "/other"
		mux.Handle(method, pattern, func(http.ResponseWriter, *http.Request) {})
	}
	handle(http.MethodGet, "/d")
}

type rewritingWrapper struct{ mux goahttp.Muxer }

func (w rewritingWrapper) Handle(method, pattern string, h http.HandlerFunc) {
	w.mux.Handle(method, pattern+"/x", h)
}

type doubleWrapper struct{ mux goahttp.Muxer }

func (w doubleWrapper) Handle(method, pattern string, h http.HandlerFunc) {
	w.mux.Handle(method, pattern, h)
	w.mux.Handle(method, pattern+"/legacy", h)
}

type swappedWrapper struct{ mux goahttp.Muxer }

func (w swappedWrapper) Handle(method, pattern string, h http.HandlerFunc) {
	w.mux.Handle(pattern, method, h)
}

type serveMuxWrapper struct{ mux *http.ServeMux }

func (w serveMuxWrapper) Handle(method, pattern string, h http.HandlerFunc) {
	w.mux.Handle(pattern, h)
}

type skippingWrapper struct{ mux goahttp.Muxer }

func (w skippingWrapper) Handle(method, pattern string, h http.HandlerFunc) {
	if pattern == "/skip" {
		return
	}
	w.mux.Handle(method, pattern, h)
}

func pair() (string, string) { return http.MethodGet, "/tuple" }

func AttachTuple(mux goahttp.Muxer) {
	handle := func(method, pattern string) {
		mux.Handle(method, pattern, func(http.ResponseWriter, *http.Request) {})
	}
	handle(pair())
}

func AttachLoopWrite(mux goahttp.Muxer) {
	for _, r := range []struct{ p string }{{"/a"}} {
		r.p = "/b"
		mux.Handle(http.MethodGet, r.p, func(http.ResponseWriter, *http.Request) {})
	}
}

func AttachAlias(mux goahttp.Muxer) {
	handle := func(method, pattern string) {
		mux.Handle(method, pattern, func(http.ResponseWriter, *http.Request) {})
	}
	alias := handle
	alias(http.MethodGet, "/alias")
}

func AttachDerived(mux goahttp.Muxer) {
	handle := func(method, pattern string) {
		mux.Handle(method, pattern, func(http.ResponseWriter, *http.Request) {})
		mux.Handle(method, pattern+"/legacy", func(http.ResponseWriter, *http.Request) {})
	}
	handle(http.MethodGet, "/e")
}

func four() (string, string, string, int) { return "/a", "a", "b", 1 }

func AttachReplaceTuple(mux goahttp.Muxer) {
	for _, p := range []string{strings.Replace(four())} {
		mux.Handle(http.MethodGet, p, func(http.ResponseWriter, *http.Request) {})
	}
}

func AttachSwitch(mux goahttp.Muxer) {
	for _, p := range []string{"/a", "/b"} {
		switch p {
		case "/a":
			mux.Handle(http.MethodGet, p, func(http.ResponseWriter, *http.Request) {})
		}
	}
}

func AttachVarFixedMethod(mux goahttp.Muxer) {
	var get = func(pattern string) {
		mux.Handle(http.MethodGet, pattern, func(http.ResponseWriter, *http.Request) {})
	}
	get("/fixed")
}

func AttachFuncValue(mux goahttp.Muxer) {
	register := mux.Handle
	register(http.MethodGet, "/value", func(http.ResponseWriter, *http.Request) {})
}

func AttachRangeAssign(mux goahttp.Muxer) {
	var p string
	for _, p = range []string{"/a"} {
		mux.Handle(http.MethodGet, p, func(http.ResponseWriter, *http.Request) {})
	}
}

func sharedRoutes() []string {
	base := make([]string, 0, 2)
	a := append(base, "/a")
	b := append(base, "/b")
	return append(a, b...)
}

func AttachSharedBacking(mux goahttp.Muxer) {
	for _, p := range sharedRoutes() {
		mux.Handle(http.MethodGet, p, func(http.ResponseWriter, *http.Request) {})
	}
}

func aliasedRoutes() []string {
	var base = make([]string, 0, 2)
	alias := base
	a := append(alias, "/a")
	b := append(base, "/b")
	return append(a, b...)
}

func AttachAliasedBacking(mux goahttp.Muxer) {
	for _, p := range aliasedRoutes() {
		mux.Handle(http.MethodGet, p, func(http.ResponseWriter, *http.Request) {})
	}
}

func pairPaths() (string, string) { return "/a", "/b" }

func firstPath(paths ...string) []string {
	out := []string{}
	for i := range paths {
		if i == 0 {
			out = append(out, "/first")
		}
	}
	return out
}

func AttachVariadicTuple(mux goahttp.Muxer) {
	for _, p := range firstPath(pairPaths()) {
		mux.Handle(http.MethodGet, p, func(http.ResponseWriter, *http.Request) {})
	}
}

func ListenerUnknownMiddleware(mws []func(http.Handler) http.Handler) {
	mux := goahttp.NewMuxer()
	mux.Use(mws[0])
}

func pathDispatch(path string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == path {
				w.WriteHeader(http.StatusOK)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func ListenerBadMounts(enabled bool, mws []func(http.Handler) http.Handler) {
	mux := goahttp.NewMuxer()
	mux.Use(pathDispatch("/x"))
	if enabled {
		mux.Use(pathDispatch("/z"))
	}
	use := mux.Use
	use(pathDispatch("/y"))
	r := chi.NewRouter()
	r.Use(mws...)
}

func savedServe(h http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		serve := h.ServeHTTP
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serve(w, r)
		})
	}
}

func ListenerSavedServe() {
	mux := goahttp.NewMuxer()
	mux.Use(savedServe(http.NotFoundHandler()))
}
