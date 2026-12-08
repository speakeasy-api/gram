package authgate_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/authgate"
)

// Bodies a route's decoder would reject or describe differently. Without the
// gate, each draws its own 400 from Goa before any auth function runs.
var credentialLessBodies = []struct {
	name        string
	contentType string
	body        string
}{
	{"no body", "", ""},
	{"empty object", "application/json", "{}"},
	{"malformed json", "application/json", "{"},
	{"wrong type", "application/json", "[1, 2, 3]"},
	{"unknown fields", "application/json", `{"unexpected": true, "id": 12}`},
	{"wrong field types", "application/json", `{"name": 1, "slug": {}, "id": []}`},
	{"form body", "application/x-www-form-urlencoded", "a=b&c=d"},
	{"binary body", "application/octet-stream", "\x00\x01\x02"},
}

var pathParam = regexp.MustCompile(`\{\*?[^}]+\}`)

// requestPath fills a route pattern's path parameters with placeholder values.
func requestPath(pattern string) string {
	return pathParam.ReplaceAllStringFunc(pattern, func(p string) string {
		if strings.HasPrefix(p, "{*") {
			return "a/b"
		}
		return "x"
	})
}

func gatedMux(t *testing.T, patterns []string, reached func(*http.Request)) http.Handler {
	t.Helper()
	mux := goahttp.NewMuxer()
	gate, err := authgate.New(mux)
	require.NoError(t, err)
	mux.Use(gate)
	for _, p := range patterns {
		method, path, _ := strings.Cut(p, " ")
		mux.Handle(method, path, func(w http.ResponseWriter, r *http.Request) {
			reached(r)
			w.WriteHeader(http.StatusTeapot)
		})
	}
	return mux
}

type errorBody struct {
	Name      string `json:"name"`
	ID        string `json:"id"`
	Message   string `json:"message"`
	Temporary bool   `json:"temporary"`
	Timeout   bool   `json:"timeout"`
	Fault     bool   `json:"fault"`
}

// uniform strips the per-occurrence error id, the only part of a 401 that
// may differ between requests.
func uniform(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body errorBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	require.NotEmpty(t, body.ID)
	body.ID = ""
	out, err := json.Marshal(body)
	require.NoError(t, err)
	return rec.Header().Get("Content-Type") + " " + rec.Header().Get("goa-error") + " " + string(out)
}

// Every Goa route that requires a credential answers a request without one
// with the same 401, whatever its body, and never reaches the route's decoder.
func TestCredentialLessRequestsGetUniform401BeforeDecoding(t *testing.T) {
	t.Parallel()

	routes := loadRoutes(t)
	patterns := make([]string, len(routes))
	for i, r := range routes {
		patterns[i] = r.key
	}
	h := gatedMux(t, patterns, func(r *http.Request) {
		t.Errorf("%s reached its handler without a credential", r.Pattern)
	})

	var want string
	for _, r := range routes {
		method, pattern, _ := strings.Cut(r.key, " ")
		for _, b := range credentialLessBodies {
			req := httptest.NewRequestWithContext(t.Context(), method, requestPath(pattern), strings.NewReader(b.body))
			if b.contentType != "" {
				req.Header.Set("Content-Type", b.contentType)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			require.Equal(t, http.StatusUnauthorized, rec.Code, "%s with %s", r.key, b.name)
			got := uniform(t, rec)
			if want == "" {
				want = got
			}
			require.Equal(t, want, got, "%s with %s", r.key, b.name)
		}
	}
	require.Contains(t, want, `"name":"unauthorized"`)
}

// A request that sends any credential a route reads goes on to the route,
// whose auth function decides whether it is valid.
func TestRequestsWithACredentialReachTheRoute(t *testing.T) {
	t.Parallel()

	routes := loadRoutes(t)
	patterns := make([]string, len(routes))
	for i, r := range routes {
		patterns[i] = r.key
	}
	var reached int
	h := gatedMux(t, patterns, func(*http.Request) { reached++ })

	var sent int
	for _, r := range routes {
		method, pattern, _ := strings.Cut(r.key, " ")
		send := func(mutate func(*http.Request)) {
			req := httptest.NewRequestWithContext(t.Context(), method, requestPath(pattern), strings.NewReader("{"))
			mutate(req)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, http.StatusTeapot, rec.Code, r.key)
			sent++
		}
		for _, name := range r.headers {
			send(func(req *http.Request) { req.Header.Set(name, "not-a-real-credential") })
		}
		for _, name := range r.cookies {
			send(func(req *http.Request) {
				req.AddCookie(&http.Cookie{Name: name, Value: "not-a-real-credential"})
			})
		}
		for _, name := range r.query {
			send(func(req *http.Request) { req.URL.RawQuery = name + "=not-a-real-credential" })
		}
	}
	require.Positive(t, sent)
	require.Equal(t, sent, reached)
}

// Blank credentials are treated as missing, as Goa treats them.
func TestBlankCredentialsAreMissing(t *testing.T) {
	t.Parallel()

	h := gatedMux(t, []string{"POST /rpc/keys.create"}, func(r *http.Request) {
		t.Errorf("%s reached its handler with a blank credential", r.Pattern)
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/keys.create", strings.NewReader("{"))
	req.Header.Set("Gram-Session", "   ")
	req.AddCookie(&http.Cookie{Name: "gram_session", Value: ""})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

// Routes that require no credential, and paths the muxer does not serve, are
// left to the muxer.
func TestUnsecuredRoutesPassThrough(t *testing.T) {
	t.Parallel()

	var reached bool
	h := gatedMux(t, []string{"GET /rpc/about.openapi"}, func(*http.Request) { reached = true })

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/rpc/about.openapi", nil))
	require.Equal(t, http.StatusTeapot, rec.Code)
	require.True(t, reached)

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/keys.create", strings.NewReader("{")))
	require.Equal(t, http.StatusNotFound, rec.Code)
	_, _ = io.Copy(io.Discard, rec.Body)
}

// chi dispatches on the raw path when the URL has one, so an escaped slash in
// a path parameter still reaches the route. The gate matches the same way.
func TestEscapedPathsAreGated(t *testing.T) {
	t.Parallel()

	const pattern = "GET /v0.1/servers/{serverName}/versions"
	_, ok := slices.BinarySearchFunc(loadRoutes(t), pattern, func(r secured, key string) int { return strings.Compare(r.key, key) })
	require.True(t, ok, "%s must be a secured route for this test", pattern)

	h := gatedMux(t, []string{pattern}, func(r *http.Request) {
		t.Errorf("%s reached its handler without a credential", r.URL.RawPath)
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v0.1/servers/io.example%2Fserver/versions?cursor=x", nil))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

// The reverse: a raw path no route matches stays the muxer's 404.
func TestUnmatchedRawPathsAreLeftToTheMuxer(t *testing.T) {
	t.Parallel()

	h := gatedMux(t, []string{"POST /rpc/keys.create"}, func(*http.Request) {})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/keys%2Ecreate", strings.NewReader("{")))
	require.Equal(t, http.StatusNotFound, rec.Code)
}

func TestNewRejectsAMuxerItCannotMatchOn(t *testing.T) {
	t.Parallel()

	_, err := authgate.New(struct{ goahttp.Muxer }{goahttp.NewMuxer()})
	require.Error(t, err)
}
