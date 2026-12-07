package authz

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

var (
	mountHandlerRe = regexp.MustCompile(`func Mount(\w+)Handler\(mux goahttp\.Muxer, h http\.Handler\) \{(?s:.*?)mux\.Handle\("(\w+)", `)
	newHandlerRe   = regexp.MustCompile(`func New(\w+)Handler\((?s:.*?)goa\.MethodKey, "(\w+)"\)\s+ctx = context\.WithValue\(ctx, goa\.ServiceKey, "(\w+)"\)`)
)

// goaRouteVerbs maps every generated Goa route's "<service>.<method>" to the
// HTTP verbs it is mounted with.
func goaRouteVerbs(t *testing.T) map[string][]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "gen", "http", "*", "server", "server.go"))
	require.NoError(t, err)
	require.NotEmpty(t, files)

	routes := map[string][]string{}
	for _, file := range files {
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		verbs := map[string][]string{}
		for _, m := range mountHandlerRe.FindAllStringSubmatch(string(src), -1) {
			verbs[m[1]] = append(verbs[m[1]], m[2])
		}
		for _, m := range newHandlerRe.FindAllStringSubmatch(string(src), -1) {
			key := m[3] + "." + m[2]
			routes[key] = append(routes[key], verbs[m[1]]...)
		}
	}
	return routes
}

// Every allowed method must be a real Goa route that takes a non-GET
// request; a typo would leave the real route refused in the demo.
func TestDemoReadMethodsExist(t *testing.T) {
	t.Parallel()

	routes := goaRouteVerbs(t)
	require.Contains(t, routes, "telemetry.searchLogs", "the route parser no longer matches the generated code")
	for entry := range demoReadMethods {
		verbs, ok := routes[entry]
		require.True(t, ok, "%s is not a Goa route", entry)
		require.NotEqual(t, []string{http.MethodGet}, verbs, "%s only takes GET, so it needs no entry", entry)
	}
}

func gateCtx(org, verb, service, method string) context.Context {
	ctx := contextvalues.SetAuthContext(context.Background(), &contextvalues.AuthContext{ActiveOrganizationID: org})
	if verb != "" {
		ctx = contextvalues.SetRequestContext(ctx, &contextvalues.RequestContext{Method: verb})
	}
	if service != "" {
		ctx = context.WithValue(ctx, goa.ServiceKey, service)
		ctx = context.WithValue(ctx, goa.MethodKey, method)
	}
	return ctx
}

func TestRequireWritableRequest(t *testing.T) {
	t.Parallel()

	demo := constants.DemoOrganizationID
	cases := []struct {
		name    string
		org     string
		method  string
		service string
		goaName string
		refused bool
	}{
		{"demo write", demo, http.MethodPost, "widgets", "create", true},
		{"demo delete", demo, http.MethodDelete, "environments", "deleteEnvironment", true},
		{"demo read over POST", demo, http.MethodPost, "telemetry", "searchLogs", false},
		{"demo project problems read over POST", demo, http.MethodPost, "mcpConnectionHealth", "listProjectSuspectedProblems", false},
		{"demo GET", demo, http.MethodGet, "widgets", "list", false},
		{"demo request outside Goa", demo, http.MethodPost, "", "", false},
		{"demo without an HTTP request", demo, "", "widgets", "create", false},
		{"other organization write", "org_ordinary", http.MethodPost, "widgets", "create", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := RequireWritableRequest(gateCtx(tc.org, tc.method, tc.service, tc.goaName))
			if tc.refused {
				require.ErrorIs(t, err, ErrReadOnlyOrganization)
				return
			}
			require.NoError(t, err)
		})
	}
}

// A refusal recorded by one security scheme is what every later scheme of
// the same request returns.
func TestGateWritableRequest_remembersRefusal(t *testing.T) {
	t.Parallel()

	ctx, err := GateWritableRequest(gateCtx(constants.DemoOrganizationID, http.MethodPost, "widgets", "create"))
	require.ErrorIs(t, err, ErrReadOnlyOrganization)
	require.ErrorIs(t, PriorReadOnlyRefusal(ctx), ErrReadOnlyOrganization)

	allowed, err := GateWritableRequest(gateCtx(constants.DemoOrganizationID, http.MethodGet, "widgets", "list"))
	require.NoError(t, err)
	require.NoError(t, PriorReadOnlyRefusal(allowed))
}
