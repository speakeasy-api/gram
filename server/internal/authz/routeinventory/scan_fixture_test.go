package routeinventory_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const fixturePath = modulePath + "/internal/authz/routeinventory/testdata/"

// The scan recognizes each way testdata/scanfixture registers a route or
// installs middleware; Unmounted, which no listener installs, has no row. So a
// change to the scanner that stops seeing one fails here rather than
// silently dropping rows from the pull request report.
func TestRouteScanFixture(t *testing.T) {
	t.Parallel()

	got, err := scanPackages([]string{fixturePath + "scanfixture"})
	require.NoError(t, err)

	const where = " | internal/authz/routeinventory/testdata/scanfixture.Attach"
	const listener = "internal/authz/routeinventory/testdata/scanfixture.Listener"
	const fx = "internal/authz/routeinventory/testdata/scanfixture."
	const two = fx + "TwoRouters"
	require.ElementsMatch(t, []string{
		"mux | GET /muxer" + where,
		"mux | POST /attach" + where,
		"mux | DELETE /wrapper" + where,
		"mux | GET /guarded" + where,
		"mux | GET /alias-handler" + where,
		"mux | PUT /closure" + where,
		"mux | POST /trailing-return" + where,
		"mux | POST /decorated" + where,
		"mux | GET /fixture/a" + where,
		"mux | GET /fixture/v2/a" + where,
		"mux | GET /converted" + where,
		"mux | GET /flag-on" + where,
		"mux | GET /nil-accumulator" + where,
		"mux | GET /interface-compare" + where,
		"mux | GET /copied" + where,
		"mux | GET /variadic-arg" + where,
		"mux | GET /variadic" + where,
		"mux | GET /variadic-extra" + where,
		"mux | GET /method-expr" + where,
		"mux | GET /methods" + where,
		"mux | PATCH /methods" + where,
		"mux | GET /servemux" + where,
		`mux | GET "/dynamic/" + dynamic` + where,
		"mux | GET /healthz" + where + " (registered 2 times)",
		"middleware | USE internal/authz/routeinventory/testdata/scanfixture.Dispatch(...) | " + listener,
		"middleware | USE (inline, OPTIONS *) | " + listener,
		"middleware | USE internal/authz/routeinventory/testdata/scanfixture.Probe | " + listener + " (registered 3 times)",
		"middleware | DISPATCH http.NotFoundHandler() | " + listener + " (in internal/authz/routeinventory/testdata/scanfixture.Dispatch(...))",
		"middleware | ORDER internal/authz/routeinventory/testdata/scanfixture.Probe > internal/authz/routeinventory/testdata/scanfixture.Dispatch(...) > internal/authz/routeinventory/testdata/scanfixture.Probe > internal/authz/routeinventory/testdata/scanfixture.Probe > (inline, OPTIONS *) | " + listener,
		"mux | GET /probe | " + listener + " (path check in internal/authz/routeinventory/testdata/scanfixture.Probe) (registered 3 times)",
		"mux | POST /dispatched | " + listener + " (path check in internal/authz/routeinventory/testdata/scanfixture.Dispatch(...))",
		"mux | OPTIONS * | " + listener + " (path check in (inline, OPTIONS *))",
		"middleware | USE " + fx + "Probe | " + two + " (on a)",
		"middleware | USE " + fx + "Probe | " + two + " (on b)",
		"middleware | USE " + fx + "Split(...) | " + two + " (on b)",
		"middleware | ORDER " + fx + "Probe > " + fx + "Split(...) | " + two + " (on b)",
		"middleware | DISPATCH http.NotFoundHandler() | " + two + " (on b) (in " + fx + "Split(...)) (registered 2 times)",
		"mux | GET /probe | " + two + " (on a) (path check in " + fx + "Probe)",
		"mux | GET /probe | " + two + " (on b) (path check in " + fx + "Probe)",
		"mux | * /split | " + two + " (on b) (path check in " + fx + "Split(...))",
		"middleware | USE " + fx + "reassigned(...) | " + fx + "ListenerReassigned",
		"middleware | DISPATCH h | " + fx + "ListenerReassigned (in " + fx + "reassigned(...))",
		"listener | Handler http.NotFoundHandler() | " + fx + "Servers",
		`listener | Handler http.RedirectHandler("/", http.StatusFound) | ` + fx + "Servers",
		"listener | Handler http.NotFoundHandler() (on srv) | " + fx + "ServeLater",
		`listener | Handler http.RedirectHandler("/tls", http.StatusFound) | ` + fx + "ServeLater",
		`listener | Handler http.RedirectHandler("/expr", http.StatusFound) | ` + fx + "ServeLater",
		`listener | Handler http.RedirectHandler("/wrapped", http.StatusFound) (on w) | ` + fx + "ServeWrapped",
		"listener | Handler buildHandler() (on srv) | " + fx + "ServeWrapped",
		"middleware | USE (inline, calls (net/http.Handler).ServeHTTP) | " + fx + "ListenerSelector",
		"middleware | DISPATCH http.NotFoundHandler() (via h) | " + fx + "ListenerSelector (in (inline, calls (net/http.Handler).ServeHTTP))",
		`middleware | DISPATCH http.RedirectHandler("/", http.StatusFound) (via h) | ` + fx + "ListenerSelector (in (inline, calls (net/http.Handler).ServeHTTP))",
		"middleware | USE (inline, calls (net/http.Handler).ServeHTTP) | " + fx + "ListenerPartialSelector",
		"middleware | DISPATCH h | " + fx + "ListenerPartialSelector (in (inline, calls (net/http.Handler).ServeHTTP))",
		"middleware | DISPATCH http.NotFoundHandler() (via h) | " + fx + "ListenerPartialSelector (in (inline, calls (net/http.Handler).ServeHTTP))",
	}, got)
}

// A route table the scan cannot read fails the scan and names the
// registration, rather than leaving its routes out.
func TestRouteScanRejectsUnreadableTable(t *testing.T) {
	t.Parallel()

	_, err := scanPackages([]string{fixturePath + "badtable"})
	require.ErrorContains(t, err, "badtable.go:21:3")
	require.ErrorContains(t, err, "unsupported statement *ast.SwitchStmt")
}

func TestRouteScanRejectsConditionalForwarder(t *testing.T) {
	t.Parallel()

	_, err := scanPackages([]string{fixturePath + "badforward"})
	require.ErrorContains(t, err, "badforward.go:21:2")
	require.ErrorContains(t, err, "badforward.go:31:2")
	require.ErrorContains(t, err, "badforward.go:41:2")
	require.ErrorContains(t, err, "badforward.go:49:2")
	require.ErrorContains(t, err, "badforward.go:54:27")
	require.ErrorContains(t, err, "badforward.go:60:24")
	require.ErrorContains(t, err, "2 registrar calls")
	require.ErrorContains(t, err, "badforward.go:67:25")
	require.ErrorContains(t, err, "badforward.go:73:26")
	require.ErrorContains(t, err, "different roles")
	require.ErrorContains(t, err, "badforward.go:79:26")
	require.ErrorContains(t, err, "does not run on every call")
	require.ErrorContains(t, err, "badforward.go:92:2")
	require.ErrorContains(t, err, "tuple-valued argument")
	require.ErrorContains(t, err, "badforward.go:98:3")
	require.ErrorContains(t, err, "writes to r")
	require.ErrorContains(t, err, "badforward.go:106:11")
	require.ErrorContains(t, err, "used other than by a direct call")
	require.ErrorContains(t, err, "badforward.go:115:2")
	require.ErrorContains(t, err, "badforward.go:122:3")
	require.ErrorContains(t, err, "strings.Replace called with a tuple-valued argument")
	require.ErrorContains(t, err, "badforward.go:130:4")
	require.ErrorContains(t, err, "*ast.SwitchStmt")
	require.ErrorContains(t, err, "badforward.go:139:2")
	require.ErrorContains(t, err, "badforward.go:143:18")
	require.ErrorContains(t, err, "used as a function value")
	require.ErrorContains(t, err, "badforward.go:150:3")
	require.ErrorContains(t, err, "assigns to existing variables")
	require.ErrorContains(t, err, "badforward.go:163:3")
	require.ErrorContains(t, err, "appends to a preallocated slice under another name")
	require.ErrorContains(t, err, "badforward.go:177:3")
	require.ErrorContains(t, err, "badforward.go:195:3")
	require.ErrorContains(t, err, "firstPath called with a tuple-valued argument")
	require.ErrorContains(t, err, "badforward.go:201:2")
	require.ErrorContains(t, err, "middleware mws[0] cannot be identified")
	require.ErrorContains(t, err, "badforward.go:218:2")
	require.ErrorContains(t, err, "compares the request path to a value that is not a constant")
	require.ErrorContains(t, err, "badforward.go:220:3")
	require.ErrorContains(t, err, "middleware mounted inside a branch or loop")
	require.ErrorContains(t, err, "badforward.go:222:13")
	require.ErrorContains(t, err, "router Use taken as a function value")
	require.ErrorContains(t, err, "badforward.go:225:2")
	require.ErrorContains(t, err, "spread slice of middleware")
	require.ErrorContains(t, err, "badforward.go:230:12: route table cannot be expanded: ServeHTTP taken as a function value")
	require.ErrorContains(t, err, "cannot be followed (branch, loop, early exit, reassigned closure or changed route parameter)")
}
