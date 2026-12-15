// Package scanfixture registers routes in each way the unauthenticated route
// scan recognizes. TestRouteScanFixture checks what the scan finds here.
package scanfixture

import (
	"net"
	"net/http"
	"slices"
	"strings"

	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/o11y"
)

const prefix = "/fixture"

type wrapper struct{ mux goahttp.Muxer }

func (w wrapper) Handle(method, pattern string, h http.HandlerFunc) {
	w.mux.Handle(method, pattern, h)
}

type hostWrapper struct {
	mux     goahttp.Muxer
	enabled bool
}

func (w hostWrapper) Handle(method, pattern string, h http.HandlerFunc) {
	if !w.enabled {
		return
	}
	w.mux.Handle(method, pattern, h)
}

type rw = http.ResponseWriter

type aliasHandler struct{}

func (aliasHandler) ServeHTTP(rw, *http.Request) {}

type aliasWrapper struct{ mux goahttp.Muxer }

func (w aliasWrapper) Handle(method, pattern string, h aliasHandler) {
	w.mux.Handle(method, pattern, h.ServeHTTP)
}

// queue has a Handle method that is not an HTTP registrar.
type queue struct{}

func (queue) Handle(topic, key string, attempts int) {}

type route struct {
	method string
	path   string
	public bool
}

func routes() []route {
	rs := []route{
		{http.MethodGet, prefix + "/a", true},
		{http.MethodPost, prefix + "/b", false},
	}
	for _, r := range slices.Clone(rs) {
		r.path = strings.Replace(r.path, prefix, prefix+"/v2", 1)
		rs = append(rs, r)
	}
	return rs
}

// converted has a field the scan cannot model and never reads.
type converted struct {
	path string
	raw  []byte
	on   bool
}

func convertedRoutes() []converted {
	return []converted{{"/converted", []byte(prefix), true}}
}

// kinded has an interface field; Go compares its dynamic type, so the scan
// cannot decide a filter on it and lists the route.
type kinded struct {
	path string
	kind any
}

type kindA int

func nilAccumulator() []string {
	var out []string
	out = append(out, "/nil-accumulator")
	return out
}

func flaggedRoutes() []converted {
	return []converted{{path: "/flag-on", on: true}, {path: "/flag-omitted"}}
}

func copiedRoutes(extra ...string) []string {
	out := make([]string, 0, 1+len(extra))
	out = append(out, "/copied")
	tmp := append([]string{}, extra...)
	return append(out, tmp...)
}

func Attach(mux goahttp.Muxer, dynamic string) {
	h := func(http.ResponseWriter, *http.Request) {}

	mux.Handle("GET", "/muxer", h)
	o11y.AttachHandler(mux, http.MethodPost, "/attach", h)
	wrapper{mux: mux}.Handle(http.MethodDelete, "/wrapper", h)
	hostWrapper{mux: mux, enabled: true}.Handle(http.MethodGet, "/guarded", h)
	aliasWrapper{mux: mux}.Handle(http.MethodGet, "/alias-handler", aliasHandler{})
	queue{}.Handle("topic", "/not-a-route", 3)

	handle := func(method, pattern string) {
		mux.Handle(method, pattern, h)
	}
	handle(http.MethodPut, "/closure")

	trailing := func(method, pattern string) {
		mux.Handle(method, pattern, h)
		return
	}
	trailing(http.MethodPost, "/trailing-return")

	decorated := func(method, pattern string, inner http.HandlerFunc) {
		inner = func(w http.ResponseWriter, r *http.Request) { inner(w, r) }
		mux.Handle(method, pattern, inner)
	}
	decorated(http.MethodPost, "/decorated", h)

	for _, r := range routes() {
		if r.public {
			mux.Handle(r.method, r.path, h)
		}
	}
	for _, r := range convertedRoutes() {
		if r.on || len(r.raw) > 0 {
			mux.Handle(http.MethodGet, r.path, h)
		}
	}
	for _, r := range []kinded{{"/interface-compare", kindA(1)}} {
		if r.kind != 1 {
			mux.Handle(http.MethodGet, r.path, h)
		}
	}
	for _, p := range nilAccumulator() {
		mux.Handle(http.MethodGet, p, h)
	}
	for _, r := range flaggedRoutes() {
		if r.on {
			mux.Handle(http.MethodGet, r.path, h)
		}
	}

	variadic := func(method, pattern string, extra ...string) {
		mux.Handle(method, pattern, h)
	}
	variadic(http.MethodGet, "/variadic")
	variadic(http.MethodGet, "/variadic-extra", "a", "b")
	goahttp.Muxer.Handle(mux, http.MethodGet, "/method-expr", h)

	for _, p := range copiedRoutes("/variadic-arg") {
		mux.Handle(http.MethodGet, p, h)
	}
	for _, m := range []string{http.MethodGet, http.MethodPatch} {
		mux.Handle(m, "/methods", h)
	}

	sm := http.NewServeMux()
	sm.HandleFunc("GET /servemux", h)
	sm.HandleFunc("GET /dynamic/"+dynamic, h)
	child := http.NewServeMux()
	child.HandleFunc("GET /healthz", h)
	sm.HandleFunc("GET /healthz", h)
}

// Listener installs middleware the way a server's listener does.
func Listener() {
	mux := goahttp.NewMuxer()
	mux.Use(Probe)
	mux.Use(Dispatch(http.NotFoundHandler()))
	goahttp.ResolverMuxer.Use(mux, Probe)
	var traced func(http.Handler) http.Handler
	traced = Probe
	mux.Use(traced)
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
}

// Unmounted answers a path but no listener installs it, so it has no row.
func Unmounted(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unmounted" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

const dispatchPath = "/dispatched"

// Dispatch sends one path to another handler, the way a dispatching
// middleware does.
func Dispatch(other http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != dispatchPath {
				next.ServeHTTP(w, r)
				return
			}
			other.ServeHTTP(w, r)
		})
	}
}

// Probe answers a health check before the router, the way listener
// middleware does.
func Probe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/probe" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TwoRouters() {
	a := goahttp.NewMuxer()
	b := goahttp.NewMuxer()
	a.Use(Probe)
	b.Use(Probe)
	b.Use(Split(http.NotFoundHandler()))
}

func Split(other http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if "/split" == r.URL.Path {
				http.Handler.ServeHTTP(other, w, r)
				return
			}
			if r.Method == http.MethodPut {
				other.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

type notHandler struct{ ServeHTTP func() }

func reassigned(h http.Handler) func(http.Handler) http.Handler {
	h = http.NotFoundHandler()
	nh := notHandler{}
	_ = nh.ServeHTTP
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r)
		})
	}
}

func ListenerReassigned() {
	mux := goahttp.NewMuxer()
	mux.Use(reassigned(http.RedirectHandler("/", http.StatusFound)))
}

type node struct{}

func (node) Serve(http.Handler) error { return nil }

func Servers() {
	srv := &http.Server{Handler: http.NotFoundHandler()}
	_ = srv
	h := http.RedirectHandler("/", http.StatusFound)
	_ = node{}.Serve(h)
}

func ServeLater(l net.Listener) {
	srv := &http.Server{}
	srv.Handler = http.NotFoundHandler()
	_ = http.ServeTLS(l, http.RedirectHandler("/tls", http.StatusFound), "cert", "key")
	_ = node.Serve(node{}, http.RedirectHandler("/expr", http.StatusFound))
	Serve(http.NotFoundHandler())
}

func Serve(http.Handler) {}

type wrappedServer struct{ http.Server }

func buildHandler() (http.Handler, error) { return http.NotFoundHandler(), nil }

func ServeWrapped() {
	var w wrappedServer
	w.Handler = http.RedirectHandler("/wrapped", http.StatusFound)
	srv := &http.Server{}
	var err error
	srv.Handler, err = buildHandler()
	_ = err
}

func ListenerSelector() {
	pick := func(r *http.Request) http.Handler {
		switch r.URL.Path {
		case "/a":
			return http.NotFoundHandler()
		case "/b":
			return http.RedirectHandler("/", http.StatusFound)
		}
		return nil
	}
	mux := goahttp.NewMuxer()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h := pick(r); h != nil {
				h.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
}

func ListenerPartialSelector() {
	pick := func(r *http.Request) (h http.Handler) {
		if r.URL.Path == "/a" {
			return http.NotFoundHandler()
		}
		h = http.RedirectHandler("/", http.StatusFound)
		return
	}
	mux := goahttp.NewMuxer()
	mux.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h := pick(r); h != nil {
				h.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
}
