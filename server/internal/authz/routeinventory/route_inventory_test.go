package routeinventory_test

import (
	"flag"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"goa.design/goa/v3/codegen"
	"goa.design/goa/v3/eval"
	"goa.design/goa/v3/expr"
	"golang.org/x/tools/go/packages"

	_ "github.com/speakeasy-api/gram/server/design"
)

var update = flag.Bool("update", false, "rewrite route_inventory.txt from the design and the service code")

const inventoryFile = "route_inventory.txt"

// Routes that accept an API key without making an RBAC check. Each needs a
// reason, and the list is meant to shrink: once a route makes a check, its
// entry has to go.
var keyRoutesWithoutCheck = map[string]string{
	"access.listGrants": "returns the caller's own grants",
	"keys.verifyKey":    "describes the key that calls it",

	"risk.createRiskPolicyBypassRequest": "redeems a signed link that the handler binds to the caller",

	"agent.createSessionHandoff":         deviceAgentOwnUser,
	"agent.getClaudeObservabilityPlugin": deviceAgentOwnUser,
	"agent.getMyConnections":             deviceAgentOwnUser,
	"agent.getPlugins":                   deviceAgentOwnUser,
	"agent.getSessionMeta":               deviceAgentOwnUser,
	"agent.hideMcpServer":                deviceAgentOwnUser,
	"agent.listPendingAccessRequests":    "checks org:admin through the access service, behind an interface this test does not follow",
	"agent.listRequestableAccess":        deviceAgentOwnUser,
	"agent.reportAIScan":                 deviceAgentOwnUser,
	"agent.reportCrash":                  "forwards a crash report to logs and stores nothing",
	"agent.reportSessionMoved":           deviceAgentOwnUser,
	"agent.reportState":                  deviceAgentOwnUser,
	"agent.requestAccess":                deviceAgentOwnUser,
	"agent.unhideMcpServer":              deviceAgentOwnUser,

	"hooks.cursor":             hooksIngestPerMethod,
	"hooks.logs":               hooksIngestPerMethod,
	"hooks.metrics":            hooksIngestPerMethod,
	"hooks.skillFeedback":      hooksIngestPerMethod,
	"hooks.uploadSkillContent": hooksIngestPerMethod,

	"remoteSessionIssuers.fetchRemoteSessionIssuerMetadata": slugReadPerMethod,

	"litellm.ingest": hooksIngestPerMethod,
	"litellm.traces": hooksIngestPerMethod,
	"otel.logs":      hooksIngestPerMethod,
	"otel.metrics":   hooksIngestPerMethod,
	"otel.traces":    hooksIngestPerMethod,

	"assets.serveChatAttachment": assetsOrgOnly,
	"assets.serveFunction":       assetsOrgOnly,
	"assets.serveOpenAPIv3":      assetsOrgOnly,
}

const (
	slugReadPerMethod    = "project:read is checked when the project slug is resolved, on a branch this service picks per method"
	hooksIngestPerMethod = "org:hooks_ingest is checked in key authentication once the project slug is resolved, on a branch this service picks per method"
	deviceAgentOwnUser   = "device agent: reads or writes only the data of the user the key acts for"
	assetsOrgOnly        = "serves a stored asset by id; its RBAC check is tracked separately"
)

// route_inventory.txt lists every route with the credentials it accepts and
// the RBAC checks its code makes. A new route, or a change to what a route
// accepts or checks, shows up as a diff of that file in review. Example line:
//
//	variations.upsertGlobal | session+project, key(any)+project | project:read (project slug), project:write
func TestRouteInventoryIsCurrent(t *testing.T) {
	t.Parallel()

	got := formatInventory(loadInventory(t))
	if *update {
		require.NoError(t, os.WriteFile(inventoryFile, []byte(got), 0o600))
		return
	}

	want, err := os.ReadFile(inventoryFile)
	require.NoError(t, err)
	if string(want) != got {
		t.Fatalf("%s is out of date: run go test ./internal/authz/routeinventory -args -update and review the diff\n%s", inventoryFile, changedLines(string(want), got))
	}
}

// A route that accepts an API key makes an RBAC check, or is listed in
// keyRoutesWithoutCheck with a reason. Example: keys.verifyKey accepts any
// key and checks nothing, so it needs an entry.
func TestKeyRoutesMakeAnRBACCheck(t *testing.T) {
	t.Parallel()

	routes := loadInventory(t)
	keyRoutes := map[string]bool{}
	var unchecked []string
	for _, r := range routes {
		if !r.acceptsKey() {
			continue
		}
		keyRoutes[r.name] = true
		_, excepted := keyRoutesWithoutCheck[r.name]
		switch {
		case len(r.checks) == 0 && !excepted:
			unchecked = append(unchecked, r.name)
		case len(r.checks) > 0 && excepted:
			t.Errorf("%s now makes an RBAC check: remove it from keyRoutesWithoutCheck", r.name)
		}
	}
	for name, reason := range keyRoutesWithoutCheck {
		if !keyRoutes[name] {
			t.Errorf("%s is not a route that accepts an API key: remove it from keyRoutesWithoutCheck", name)
		}
		if strings.TrimSpace(reason) == "" {
			t.Errorf("%s needs a reason in keyRoutesWithoutCheck", name)
		}
	}
	require.Empty(t, unchecked, "these routes accept an API key and make no RBAC check: add one, or list the route in keyRoutesWithoutCheck with a reason")
}

const (
	modulePath = "github.com/speakeasy-api/gram/server"
	authzPath  = modulePath + "/internal/authz"
	authPath   = modulePath + "/internal/auth"

	envattachPath = modulePath + "/internal/environments/envattach"

	genPath    = modulePath + "/gen/"
	keyScheme  = "apikey"
	slugScheme = "project_slug"
)

// Calls on the authz engine that decide whether the caller may go on.
// RefuseLegacyAPIKey is left out: it looks at the kind of credential, not at
// any grant.
var engineChecks = []string{
	"AuthorizeMandatory",
	"Decide",
	"EvaluateLoadedGrants",
	"Require",
	"RequireContentRead",
	"RequireOrgAdminMutation",
	"RequirePluginWrite",
	"RequireUserOrganizationScope",
	"RequireUserOrganizationScopeWithDBTX",
	"ResolveConnectionReadScope",
	"ResolveReadScope",
}

// Calls on the auth service that require project:read on the project a
// route's project slug names.
var slugProjectReadChecks = []string{
	"Authorize",
	"AuthorizeWithPostAuthenticationCheck",
}

// Resolves the slug without project:read. A service whose key authentication
// picks between this and Authorize by method gets no slug check credited on
// any method, because which branch a method takes is not read from the code.
const slugWithoutProjectRead = "AuthorizeWithHandlerProjectAccess"

type route struct {
	name    string
	accepts []string
	checks  []string
}

func (r route) acceptsKey() bool {
	return slices.ContainsFunc(r.accepts, func(a string) bool { return strings.Contains(a, "key(") })
}

func formatInventory(routes []route) string {
	var b strings.Builder
	for _, r := range routes {
		accepts := "public"
		if len(r.accepts) > 0 {
			accepts = strings.Join(r.accepts, ", ")
		}
		checks := "none"
		if len(r.checks) > 0 {
			checks = strings.Join(r.checks, ", ")
		}
		fmt.Fprintf(&b, "%s | %s | %s\n", r.name, accepts, checks)
	}
	return b.String()
}

// changedLines lists the lines only in want with "-" and the lines only in got
// with "+", so a stale file names the routes that changed. Rows that are only
// reordered or duplicated show nothing here, which the message says.
func changedLines(want, got string) string {
	wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	for _, l := range wantLines {
		if !slices.Contains(gotLines, l) {
			fmt.Fprintf(&b, "- %s\n", l)
		}
	}
	for _, l := range gotLines {
		if !slices.Contains(wantLines, l) {
			fmt.Fprintf(&b, "+ %s\n", l)
		}
	}
	if b.Len() == 0 {
		return "(the same rows, in a different order or repeated)"
	}
	return b.String()
}

func loadInventory(t *testing.T) []route {
	t.Helper()

	inventoryOnce.Do(func() { inventory, errInventory = buildInventory() })
	require.NoError(t, errInventory)
	return inventory
}

var (
	inventoryOnce sync.Once
	inventory     []route
	errInventory  error
)

func buildInventory() ([]route, error) {
	if err := eval.RunDSL(); err != nil {
		return nil, fmt.Errorf("run goa design: %w", err)
	}
	code, err := loadServiceCode()
	if err != nil {
		return nil, err
	}

	slugChecks, err := code.slugResolutionChecks()
	if err != nil {
		return nil, err
	}

	var routes []route
	for _, svc := range expr.Root.Services {
		pkg := codegen.SnakeCase(codegen.Goify(svc.Name, false))
		impl, err := code.implementation(pkg)
		if err != nil {
			return nil, err
		}
		for _, m := range svc.Methods {
			r := route{name: svc.Name + "." + m.Name, accepts: accepts(m)}
			checks := code.checksIn(impl.method(codegen.Goify(m.Name, true)))
			if slices.ContainsFunc(m.Requirements, requiresSlug) && code.authResolvesSlugWithProjectRead(impl) {
				checks = append(slices.Clone(slugChecks), checks...)
			}
			r.checks = checks
			routes = append(routes, r)
		}
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].name < routes[j].name })
	return routes, nil
}

// accepts lists the credential sets a method accepts, one per security
// requirement, with the transport scopes a key needs. A key scheme with no
// required scopes accepts any key and is written key(any).
func accepts(m *expr.MethodExpr) []string {
	var out []string
	for _, req := range m.Requirements {
		var parts []string
		for _, s := range req.Schemes {
			switch s.SchemeName {
			case keyScheme:
				scopes := "any"
				if len(req.Scopes) > 0 {
					scopes = strings.Join(req.Scopes, "|")
				}
				parts = append(parts, "key("+scopes+")")
			case slugScheme:
				parts = append(parts, "project")
			default:
				parts = append(parts, s.SchemeName)
			}
		}
		out = append(out, strings.Join(parts, "+"))
	}
	return out
}

func requiresSlug(req *expr.SecurityExpr) bool {
	return slices.ContainsFunc(req.Schemes, func(s *expr.SchemeExpr) bool { return s.SchemeName == slugScheme })
}

type serviceCode struct {
	pkgs  []*packages.Package
	decls map[*types.Func]*ast.FuncDecl
	info  map[*types.Func]*types.Info
	memo  map[*types.Func][]string

	authService *types.Pointer
}

type implementation struct {
	ptr *types.Pointer
}

func (i implementation) method(name string) *types.Func {
	obj, _, _ := types.LookupFieldOrMethod(i.ptr, true, nil, name)
	fn, _ := obj.(*types.Func)
	return fn
}

func loadServiceCode() (*serviceCode, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports,
		Dir:  "../../..",
	}
	pkgs, err := packages.Load(cfg, "./internal/...", "./gen/...")
	if err != nil {
		return nil, fmt.Errorf("load server packages: %w", err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		return nil, fmt.Errorf("server packages have errors")
	}

	code := &serviceCode{pkgs: pkgs, decls: map[*types.Func]*ast.FuncDecl{}, info: map[*types.Func]*types.Info{}, memo: map[*types.Func][]string{}}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				if fn, ok := p.TypesInfo.Defs[fd.Name].(*types.Func); ok {
					code.decls[fn] = fd
					code.info[fn] = p.TypesInfo
				}
			}
		}
		if p.PkgPath == authPath {
			if obj, ok := p.Types.Scope().Lookup("Auth").(*types.TypeName); ok {
				code.authService = types.NewPointer(obj.Type())
			}
		}
	}
	if code.authService == nil {
		return nil, fmt.Errorf("no Auth type in %s", authPath)
	}
	return code, nil
}

// implementation finds the one type outside gen that implements the Service
// interface Goa generated in gen/<pkg>.
func (c *serviceCode) implementation(pkg string) (implementation, error) {
	var iface *types.Interface
	for _, p := range c.pkgs {
		if p.PkgPath == genPath+pkg {
			if obj := p.Types.Scope().Lookup("Service"); obj != nil {
				iface, _ = obj.Type().Underlying().(*types.Interface)
			}
		}
	}
	if iface == nil {
		return implementation{}, fmt.Errorf("no Service interface in gen/%s", pkg)
	}

	var found []*types.Pointer
	for _, p := range c.pkgs {
		if strings.HasPrefix(p.PkgPath, genPath) {
			continue
		}
		for _, name := range p.Types.Scope().Names() {
			tn, ok := p.Types.Scope().Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			if _, isIface := tn.Type().Underlying().(*types.Interface); isIface {
				continue
			}
			if ptr := types.NewPointer(tn.Type()); types.Implements(ptr, iface) {
				found = append(found, ptr)
			}
		}
	}
	if len(found) != 1 {
		return implementation{}, fmt.Errorf("gen/%s.Service has %d implementations, want 1: %v", pkg, len(found), found)
	}
	return implementation{ptr: found[0]}, nil
}

// checksIn lists the RBAC checks fn makes: the scopes of the typed requests
// it builds and the engine methods it calls, except Require and Decide when
// scopes already say what they check. Calls are
// followed inside fn's own package and into the shared guards isSharedGuard
// names, so a check made behind an interface or in another package's helper is
// not seen.
func (c *serviceCode) checksIn(fn *types.Func) []string {
	if fn == nil {
		return nil
	}
	engineCalls, scopes := map[string]bool{}, map[string]bool{}
	c.walk(fn, map[*types.Func]bool{}, func(ref *types.Func, called bool) {
		switch {
		case called && isEngineCheck(ref):
			engineCalls[ref.Name()] = true
		case buildsCheck(ref):
			for _, s := range c.scopeConstants(ref) {
				scopes[s] = true
			}
		}
	})
	if len(engineCalls) == 0 {
		return nil
	}
	// Require and Decide are named by the scopes they are given; the other
	// engine methods are guards of their own and stay listed beside them.
	if len(scopes) > 0 {
		delete(engineCalls, "Require")
		delete(engineCalls, "Decide")
	}
	for s := range scopes {
		engineCalls[s] = true
	}
	return sortedKeys(engineCalls)
}

// authResolvesSlugWithProjectRead reports whether the service's key
// authentication resolves a project slug through an auth call that requires
// project:read on it.
func (c *serviceCode) authResolvesSlugWithProjectRead(impl implementation) bool {
	auth := impl.method("APIKeyAuth")
	if auth == nil {
		return false
	}
	withRead, withoutRead := false, false
	c.walk(auth, map[*types.Func]bool{}, func(ref *types.Func, _ bool) {
		if !c.isAuthMethod(ref) {
			return
		}
		withRead = withRead || slices.Contains(slugProjectReadChecks, ref.Name())
		withoutRead = withoutRead || ref.Name() == slugWithoutProjectRead
	})
	return withRead && !withoutRead
}

// slugResolutionChecks lists the checks the auth entry points in
// slugProjectReadChecks make, labelled as coming from the project slug. They
// must agree, and must make a check, or the label would claim one that is gone.
func (c *serviceCode) slugResolutionChecks() ([]string, error) {
	var want []string
	for i, name := range slugProjectReadChecks {
		obj, _, _ := types.LookupFieldOrMethod(c.authService, true, nil, name)
		fn, ok := obj.(*types.Func)
		if !ok {
			return nil, fmt.Errorf("auth.Auth has no method %s", name)
		}
		got := c.checksIn(fn)
		if len(got) == 0 {
			return nil, fmt.Errorf("auth.Auth.%s makes no RBAC check", name)
		}
		if i > 0 && !slices.Equal(got, want) {
			return nil, fmt.Errorf("auth.Auth.%s checks %v, but %s checks %v", name, got, slugProjectReadChecks[0], want)
		}
		want = got
	}
	labelled := make([]string, len(want))
	for i, s := range want {
		labelled[i] = s + " (project slug)"
	}
	return labelled, nil
}

// isAuthMethod reports whether fn is a method of auth.Auth, or of an interface
// that auth.Auth implements, as services that take the auth service through
// their own interface do.
func (c *serviceCode) isAuthMethod(fn *types.Func) bool {
	if isMethodOf(fn, authPath, "Auth") {
		return true
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		return false
	}
	iface, ok := recv.Type().Underlying().(*types.Interface)
	return ok && c.authService != nil && types.Implements(c.authService, iface)
}

// walk calls visit for every function fn refers to, called or passed as a
// value such as authz.ProjectRef.Write, and follows those in fn's own package
// and the shared guards isSharedGuard names.
// called says whether this reference is a call.
func (c *serviceCode) walk(fn *types.Func, seen map[*types.Func]bool, visit func(ref *types.Func, called bool)) {
	if seen[fn] {
		return
	}
	seen[fn] = true
	decl, info := c.decls[fn.Origin()], c.info[fn.Origin()]
	if decl == nil || decl.Body == nil {
		return
	}
	calls := map[*ast.Ident]bool{}
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id := calledIdent(call); id != nil {
				calls[id] = true
			}
		}
		return true
	})
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		ref, ok := info.Uses[id].(*types.Func)
		if !ok {
			return true
		}
		ref = ref.Origin()
		visit(ref, calls[id])
		if ref.Pkg() == fn.Pkg() || isSharedGuard(ref) {
			c.walk(ref, seen, visit)
		}
		return true
	})
}

// scopeConstants lists the authz Scope constants a function in package authz
// names, directly or through the authz functions it calls. A scope only
// compared against, as in scope == ScopeMCPConnect or a switch case, is not one
// the check asks for and is skipped.
func (c *serviceCode) scopeConstants(fn *types.Func) []string {
	fn = fn.Origin()
	if s, ok := c.memo[fn]; ok {
		return s
	}
	c.memo[fn] = nil
	decl, info := c.decls[fn], c.info[fn]
	if decl == nil || decl.Body == nil {
		return nil
	}
	found := map[string]bool{}
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			return n.Op != token.EQL && n.Op != token.NEQ
		case *ast.CaseClause:
			for _, stmt := range n.Body {
				ast.Inspect(stmt, visit)
			}
			return false
		case *ast.Ident:
			switch obj := info.Uses[n].(type) {
			case *types.Const:
				if named, ok := obj.Type().(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == authzPath && named.Obj().Name() == "Scope" {
					found[strings.Trim(obj.Val().ExactString(), `"`)] = true
				}
			case *types.Func:
				if obj.Pkg() != nil && obj.Pkg().Path() == authzPath && obj.Origin() != fn {
					for _, s := range c.scopeConstants(obj) {
						found[s] = true
					}
				}
			}
		}
		return true
	}
	ast.Inspect(decl.Body, visit)
	c.memo[fn] = sortedKeys(found)
	return c.memo[fn]
}

// calledIdent returns the name a call goes through: f in f(), s.f() or f[T]().
func calledIdent(call *ast.CallExpr) *ast.Ident {
	fun := ast.Unparen(call.Fun)
	if idx, ok := fun.(*ast.IndexExpr); ok {
		fun = idx.X
	}
	switch f := fun.(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	}
	return nil
}

// buildsCheck reports whether fn is an authz function that returns a typed
// request, such as authz.Environment(id, project).Write().
func buildsCheck(fn *types.Func) bool {
	if fn.Pkg() == nil || fn.Pkg().Path() != authzPath {
		return false
	}
	results := fn.Signature().Results()
	for v := range results.Variables() {
		if named, ok := v.Type().(*types.Named); ok && named.Obj().Pkg() == fn.Pkg() && named.Obj().Name() == "Check" {
			return true
		}
	}
	return false
}

// isSharedGuard reports whether fn is a plain function in a package of checks
// that services share, such as auth.RequireHooksIngest or envattach.Authorize.
func isSharedGuard(fn *types.Func) bool {
	if fn.Pkg() == nil || fn.Signature().Recv() != nil {
		return false
	}
	return fn.Pkg().Path() == authPath || fn.Pkg().Path() == envattachPath
}

func isEngineCheck(fn *types.Func) bool {
	return isMethodOf(fn, authzPath, "Engine") && slices.Contains(engineChecks, fn.Name())
}

func isMethodOf(fn *types.Func, pkgPath, typeName string) bool {
	recv := fn.Signature().Recv()
	if recv == nil {
		return false
	}
	t := recv.Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == pkgPath && named.Obj().Name() == typeName
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
