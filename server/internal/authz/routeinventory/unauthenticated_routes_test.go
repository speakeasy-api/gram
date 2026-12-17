package routeinventory_test

import (
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
	"gopkg.in/yaml.v3"
)

var (
	reportOut = flag.String("report", "", "write the unauthenticated routes of the tree at -server to this file")
	serverDir = flag.String("server", "../../..", "server directory of the tree to scan")
)

// TestUnauthenticatedRoutes writes every route the gram binary serves
// without Goa security, one row per line, so CI can diff a pull request
// against its base and comment on new rows:
//
//	api | METHOD PATH | operationId        an OpenAPI operation that needs no credential
//	goa | METHOD PATH | service            a mounted Goa route the OpenAPI document leaves out
//	mux | METHOD PATTERN | where           a handler registered on a mux outside Goa
//	middleware | USE name | listener      middleware a listener installs, which runs before Goa security
//	middleware | DISPATCH X | listener    a handler that middleware hands requests to
//	middleware | ORDER a > b | listener   the order middleware runs in
//	listener | Handler expr | where       a handler given to an http.Server or http.Serve
//	unscanned | file | reason             a registration the scan cannot read
//
// It does nothing without -report:
//
//	go test ./internal/authz/routeinventory -run '^TestUnauthenticatedRoutes$' -args -report out.txt [-server dir]
func TestUnauthenticatedRoutes(t *testing.T) {
	t.Parallel()
	if *reportOut == "" {
		return
	}

	httpDir := filepath.Join(*serverDir, "gen", "http")
	rows, published, err := openAPIRows(filepath.Join(httpDir, "openapi3.yaml"))
	require.NoError(t, err)
	unpublished, err := unpublishedGoaRows(httpDir, published)
	require.NoError(t, err)
	rows = append(rows, unpublished...)

	mux, err := scanMuxRoutes()
	if scanErr, ok := errors.AsType[*unexpandedError](err); ok {
		abs, absErr := filepath.Abs(*serverDir)
		require.NoError(t, absErr)
		rows = append(rows, scanErr.rows(abs)...)
	} else {
		require.NoError(t, err)
	}
	rows = append(rows, expandCounts(mux)...)
	// Repeated rows stay, so the diff counts registrations, not keys.
	slices.Sort(rows)

	require.NoError(t, os.WriteFile(*reportOut, []byte(strings.Join(rows, "\n")+"\n"), 0o600))
}

var registeredTimes = regexp.MustCompile(` \(registered (\d+) times\)$`)

func expandCounts(keys []string) []string {
	var out []string
	for _, k := range keys {
		n := 1
		if m := registeredTimes.FindStringSubmatch(k); m != nil {
			n, _ = strconv.Atoi(m[1])
			k = k[:len(k)-len(m[0])]
		}
		for range n {
			out = append(out, k)
		}
	}
	return out
}

var httpMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// openAPIRows lists operations that need no credential: no security
// requirement, or an empty requirement among the alternatives. It also
// returns every published "METHOD path".
func openAPIRows(path string) ([]string, map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	var doc struct {
		Security []map[string][]string           `yaml:"security"`
		Paths    map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var rows []string
	published := map[string]bool{}
	for p, item := range doc.Paths {
		for _, m := range httpMethods {
			node, ok := item[m]
			if !ok {
				continue
			}
			var op openAPIOperation
			if err := node.Decode(&op); err != nil {
				return nil, nil, fmt.Errorf("parse %s %s in %s: %w", m, p, path, err)
			}
			published[strings.ToUpper(m)+" "+p] = true
			security := doc.Security
			if op.Security != nil {
				security = *op.Security
			}
			if len(security) == 0 || slices.ContainsFunc(security, func(r map[string][]string) bool { return len(r) == 0 }) {
				rows = append(rows, fmt.Sprintf("api | %s %s | %s", strings.ToUpper(m), p, op.OperationID))
			}
		}
	}
	return rows, published, nil
}

type openAPIOperation struct {
	OperationID string                 `yaml:"operationId"`
	Security    *[]map[string][]string `yaml:"security"`
}

var goaMount = regexp.MustCompile(`mux\.Handle\("([A-Z]+)", "([^"]+)"`)

// unpublishedGoaRows lists routes the generated Goa servers mount that the
// OpenAPI document leaves out, secured or not, since their security is
// not published anywhere this report reads.
func unpublishedGoaRows(httpDir string, published map[string]bool) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(httpDir, "*", "server", "server.go"))
	if err != nil {
		return nil, fmt.Errorf("list generated servers: %w", err)
	}
	var rows []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", f, err)
		}
		svc := filepath.Base(filepath.Dir(filepath.Dir(f)))
		for _, m := range goaMount.FindAllStringSubmatch(string(data), -1) {
			if !published[m[1]+" "+m[2]] {
				rows = append(rows, fmt.Sprintf("goa | %s %s | %s (not in OpenAPI)", m[1], m[2], svc))
			}
		}
	}
	return rows, nil
}

// unexpandedError lists the registrations the scan cannot read, each as
// "file:line:col: reason".
type unexpandedError struct{ lines []string }

func (e *unexpandedError) Error() string {
	return "these route registrations use a method or pattern the scan cannot work out; register constant routes or keep route tables to literals, append, slices.Clone and strings.Replace:\n" + strings.Join(e.lines, "\n")
}

var position = regexp.MustCompile(`^(.*?):\d+:\d+: `)

// rows drops line numbers, so moving code does not read as a new row.
func (e *unexpandedError) rows(root string) []string {
	out := make([]string, 0, len(e.lines))
	for _, l := range e.lines {
		file, reason := "", l
		if m := position.FindStringSubmatch(l); m != nil {
			file, reason = m[1], l[len(m[0]):]
			if rel, err := filepath.Rel(root, file); err == nil {
				file = rel
			}
		}
		out = append(out, fmt.Sprintf("unscanned | %s | %s", file, reason))
	}
	return out
}

// scanMuxRoutes finds every handler registered on a mux in the packages of
// this module that the gram binary imports, outside the Goa-generated code.
func scanMuxRoutes() ([]string, error) {
	deps, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Dir: *serverDir}, ".")
	if err != nil {
		return nil, fmt.Errorf("load gram binary imports: %w", err)
	}
	var paths []string
	packages.Visit(deps, nil, func(p *packages.Package) {
		if (p.PkgPath == modulePath || strings.HasPrefix(p.PkgPath, modulePath+"/")) && !strings.HasPrefix(p.PkgPath, genPath) && !isTestHelper(p.PkgPath) {
			paths = append(paths, p.PkgPath)
		}
	})
	return scanPackages(paths)
}

// testHelpers are packages the binary imports for a utility, such as
// testenv.FindRepoRoot, whose servers only tests start. Each is named
// exactly, so a production package is never skipped by its name alone.
var testHelpers = map[string]bool{
	modulePath + "/internal/testenv":                                          true,
	modulePath + "/internal/background/activities/risk_analysis/presidiotest": true,
}

func isTestHelper(path string) bool { return testHelpers[path] }

// scanPackages lists the mux routes registered in the packages at paths.
func scanPackages(paths []string) ([]string, error) {
	pkgs, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedFiles,
		Dir:  *serverDir,
	}, paths...)
	if err != nil {
		return nil, fmt.Errorf("load gram binary packages: %w", err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		return nil, fmt.Errorf("gram binary packages have errors")
	}

	tbl := newTables()
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			tbl.index(p.TypesInfo, f)
		}
	}

	found := map[string]int{}
	var unexpanded []string
	for _, p := range pkgs {
		where := strings.TrimPrefix(strings.TrimPrefix(p.PkgPath, modulePath), "/")
		if where == "" {
			where = "main"
		}
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				for _, r := range registrationsIn(p.TypesInfo, fd) {
					// Every registration goes through expansion, constant or not,
					// so one inside a loop is counted once per iteration.
					if r.err != nil {
						at := r.pos
						if r.call != nil {
							at = r.call.Pos()
						}
						unexpanded = append(unexpanded, fmt.Sprintf("%s: %v", p.Fset.Position(at), r.err))
						continue
					}
					routes, err := tbl.expand(f, p.TypesInfo, fd, r.call, r.methodArg, r.patternArg)
					if err != nil {
						unexpanded = append(unexpanded, fmt.Sprintf("%s: %v", p.Fset.Position(r.call.Pos()), err))
						continue
					}
					for _, route := range routes {
						found[fmt.Sprintf("mux | %s %s | %s.%s", route.method, route.pattern, where, funcName(fd))]++
					}
				}
				// Middleware is listed where a listener installs it, with
				// any path it answers itself, so an unmounted helper adds
				// nothing and mounting one adds rows.
				listener := where + "." + funcName(fd)
				for _, h := range serverHandlers(p.TypesInfo, fd) {
					found[fmt.Sprintf("listener | Handler %s | %s", h, listener)]++
				}
				mounts := middlewareMounts(tbl, p.TypesInfo, fd)
				routers := map[string]bool{}
				for _, m := range mounts {
					if m.err == nil {
						routers[m.router] = true
					}
				}
				// Two routers in one function each get their own chain, so
				// moving a mount between them changes the rows.
				on := func(router string) string {
					if len(routers) > 1 {
						return fmt.Sprintf("%s (on %s)", listener, router)
					}
					return listener
				}
				chains := map[string][]string{}
				var order []string
				for _, m := range mounts {
					if m.err != nil {
						at := m.pos
						if m.call != nil {
							at = m.call.Pos()
						}
						unexpanded = append(unexpanded, fmt.Sprintf("%s: %v", p.Fset.Position(at), m.err))
						continue
					}
					if _, ok := chains[m.router]; !ok {
						order = append(order, m.router)
					}
					chains[m.router] = append(chains[m.router], m.name)
					at := on(m.router)
					found[fmt.Sprintf("middleware | USE %s | %s", m.name, at)]++
					if m.body != nil {
						if n := variablePathCompare(m.info, m.body); n != nil {
							unexpanded = append(unexpanded, fmt.Sprintf("%s: %v: middleware %s compares the request path to a value that is not a constant", p.Fset.Position(m.call.Pos()), errNotExpandable, m.name))
						}
						for _, d := range dispatches(m.info, m.body, m.encl, ctorBindings(m)) {
							if d.err != nil {
								unexpanded = append(unexpanded, fmt.Sprintf("%s: %v", p.Fset.Position(d.pos), d.err))
								continue
							}
							found[fmt.Sprintf("middleware | DISPATCH %s | %s (in %s)", d.name, at, m.name)]++
						}
					}
					rows := map[string]bool{}
					for _, route := range pathShortcutsIn(m.info, m.body) {
						rows[fmt.Sprintf("mux | %s %s | %s (path check in %s)", route.method, route.pattern, at, m.name)] = true
					}
					for row := range rows {
						found[row]++
					}
				}
				// The order decides which middleware answers first, such as
				// CORS before a host router, so it is a row of its own.
				for _, router := range order {
					if chain := chains[router]; len(chain) > 1 {
						found[fmt.Sprintf("middleware | ORDER %s | %s", strings.Join(chain, " > "), on(router))]++
					}
				}
			}
		}
	}
	// A function that registers one route on two muxes, such as a health
	// check on a root mux and on a mounted child, gets one row that says so,
	// so removing either changes the row.
	keys := make(map[string]bool, len(found))
	for key, n := range found {
		if n > 1 {
			key = fmt.Sprintf("%s (registered %d times)", key, n)
		}
		keys[key] = true
	}
	if len(unexpanded) > 0 {
		return sortedKeys(keys), &unexpandedError{lines: unexpanded}
	}
	return sortedKeys(keys), nil
}

type registration struct {
	method, pattern string

	call                  *ast.CallExpr
	methodArg, patternArg ast.Expr
	// err is set when the scan cannot tell how often call registers.
	err error
	// pos locates err when there is no call.
	pos token.Pos
}

// registrationsIn lists the routes fd registers. A registration that only
// forwards its caller's method and pattern is skipped, and the caller's call
// is listed instead: the body of a registrar such as o11y.AttachHandler, and
// a local closure such as handle := func(method, pattern string, ...) that
// registers what it is given.
func registrationsIn(info *types.Info, fd *ast.FuncDecl) []registration {
	self, _ := info.Defs[fd.Name].(*types.Func)
	forwarding := map[*ast.CallExpr]bool{}
	closures := map[types.Object][]closureRegistrar{}
	conditional := map[types.Object]bool{}
	var wrapperErr error

	if self != nil && isRegistrar(self) {
		if err := checkWrapper(info, self, fd.Body); err != nil {
			wrapperErr = err
		} else {
			params := map[types.Object]int{}
			for i := range self.Signature().Params().Len() {
				params[self.Signature().Params().At(i)] = i
			}
			for _, call := range forwardingCalls(info, fd.Body, params) {
				forwarding[call.call] = true
			}
		}
	}
	assigned := map[types.Object]int{}
	bind := func(id *ast.Ident, lit *ast.FuncLit) {
		obj := objectOf(info, id)
		if obj == nil {
			return
		}
		params := map[types.Object]int{}
		idx := 0
		for _, field := range lit.Type.Params.List {
			for _, name := range field.Names {
				params[info.Defs[name]] = idx
				idx++
			}
		}
		routeParams := map[types.Object]int{}
		fcs := forwardingCalls(info, lit.Body, params)
		for _, fc := range fcs {
			forwarding[fc.call] = true
			closures[obj] = append(closures[obj], fc.closureRegistrar)
			for p, i := range params {
				if i == fc.pattern || (fc.method >= 0 && i == fc.method) {
					routeParams[p] = i
				}
			}
		}
		// A registration whose route reads a parameter but is not a plain
		// forward, such as a fixed method with the caller's path, cannot
		// be listed per call.
		if n := registrarCallsReading(info, lit.Body, params); n > len(fcs) {
			if closures[obj] == nil {
				closures[obj] = []closureRegistrar{}
			}
			conditional[obj] = true
		}
		// A forwarder that registers only on some paths, such as one
		// with a branch or an early return, cannot be counted per call.
		// Every registration inside must be one that forwards the
		// caller's route, or it would be listed once for all callers.
		if len(fcs) > 0 && (registrarCalls(info, lit.Body) != len(fcs) || !onlyTopLevel(lit.Body, forwarding) || earlyExit(lit.Body) || writesAny(info, lit.Body, routeParams)) {
			conditional[obj] = true
		}
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					if obj := objectOf(info, id); obj != nil {
						assigned[obj]++
					}
				}
			}
			if len(n.Lhs) != len(n.Rhs) {
				return true
			}
			for i, rhs := range n.Rhs {
				if lit, ok := rhs.(*ast.FuncLit); ok {
					if id, ok := n.Lhs[i].(*ast.Ident); ok {
						bind(id, lit)
					}
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if i < len(n.Values) {
					assigned[info.Defs[id]]++
					if lit, ok := n.Values[i].(*ast.FuncLit); ok {
						bind(id, lit)
					}
				}
			}
		}
		return true
	})
	// A forwarder variable assigned more than once may hold a different
	// closure at the call, so its registrations cannot be attributed.
	for obj := range closures {
		if assigned[obj] > 1 {
			conditional[obj] = true
		}
	}

	var out []registration
	if wrapperErr != nil {
		out = append(out, registration{pos: fd.Name.Pos(), err: wrapperErr})
	}
	// A forwarding closure is followed only through direct calls; any other
	// use, such as an alias or passing it on, could register unseen routes.
	directUse := map[*ast.Ident]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if id, ok := ast.Unparen(n.Fun).(*ast.Ident); ok {
				directUse[id] = true
			}
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					directUse[id] = true
				}
			}
		}
		return true
	})
	called := map[*ast.Ident]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id := calledIdent(call); id != nil {
				called[id] = true
			}
		}
		return true
	})
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		// A registrar saved or passed as a function value registers
		// wherever it is later called, which the scan cannot follow.
		if id, ok := n.(*ast.Ident); ok && !called[id] {
			if fn, ok := info.Uses[id].(*types.Func); ok {
				if _, _, ok := registrarPositions(fn); ok {
					out = append(out, registration{pos: id.Pos(), err: fmt.Errorf("%w: registrar %s used as a function value", errNotExpandable, fn.Name())})
				}
			}
		}
		if id, ok := n.(*ast.Ident); ok && !directUse[id] {
			if _, ok := closures[info.Uses[id]]; ok {
				out = append(out, registration{pos: id.Pos(), err: fmt.Errorf("%w: a forwarding closure used other than by a direct call", errNotExpandable)})
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || forwarding[call] {
			return true
		}
		id := calledIdent(call)
		if id == nil {
			return true
		}
		// A closure that forwards to several registrars registers once per
		// registrar for each call.
		if cs, ok := closures[info.Uses[id]]; ok {
			if conditional[info.Uses[id]] {
				out = append(out, registration{call: call, err: fmt.Errorf("%w: the function this call forwards to cannot be followed (branch, loop, early exit, reassigned closure or changed route parameter)", errNotExpandable)})
				return true
			}
			for _, c := range cs {
				if isTupleCall(info, call) || max(c.method, c.pattern) >= len(call.Args) {
					out = append(out, registration{call: call, err: fmt.Errorf("%w: registrar called with a tuple-valued argument", errNotExpandable)})
					break
				}
				var methodArg ast.Expr
				if c.method >= 0 {
					methodArg = call.Args[c.method]
				}
				out = append(out, registration{call: call, methodArg: methodArg, patternArg: call.Args[c.pattern]})
			}
			return true
		}
		callee, ok := info.Uses[id].(*types.Func)
		if !ok {
			return true
		}
		methodArg, patternArg, ok := registrarArgs(info, callee, call)
		if !ok {
			if _, _, known := registrarPositions(callee); known {
				out = append(out, registration{call: call, err: fmt.Errorf("%w: registrar called with a tuple-valued argument", errNotExpandable)})
			}
			return true
		}
		out = append(out, registration{call: call, methodArg: methodArg, patternArg: patternArg})
		return true
	})
	return out
}

// pathShortcuts lists the routes a middleware singles out by comparing the
// request path to a constant, such as a health probe it answers before the
// router, or a path it dispatches to another handler: if r.URL.Path ==
// "/healthz" {...}, or if r.Method != "POST" || r.URL.Path != p { next...
// }. A method compared in the same condition narrows the row.
func pathShortcuts(info *types.Info, root *ast.BlockStmt) []registration {
	var out []registration
	ast.Inspect(root, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		for _, form := range []struct {
			op    token.Token
			split func(ast.Expr) []ast.Expr
		}{{token.EQL, conjuncts}, {token.NEQ, disjuncts}} {
			method, pattern := "*", ""
			pure := true
			for _, cmp := range form.split(ifs.Cond) {
				field, val, ok := requestFieldCompare(info, cmp, form.op)
				switch {
				case !ok:
					pure = false
				case field == "Path":
					pattern = val
				case field == "Method":
					method = val
				}
			}
			switch {
			case pattern != "":
				out = append(out, registration{method: method, pattern: pattern})
			case pure && method != "*" && form.op == token.EQL && answers(info, ifs.Body):
				// A condition on the method alone, such as a CORS preflight
				// answered before any handler: if r.Method == "OPTIONS"
				// {...; return}.
				out = append(out, registration{method: method, pattern: "*"})
			}
		}
		return true
	})
	return out
}

// answers reports whether body ends in a return without passing the request
// on with ServeHTTP.
func answers(info *types.Info, body *ast.BlockStmt) bool {
	if len(body.List) == 0 {
		return false
	}
	if _, ok := body.List[len(body.List)-1].(*ast.ReturnStmt); !ok {
		return false
	}
	forwards := false
	ast.Inspect(body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && isServeHTTP(info, sel) {
			forwards = true
		}
		return !forwards
	})
	return !forwards
}

func conjuncts(e ast.Expr) []ast.Expr { return split(e, token.LAND) }

func disjuncts(e ast.Expr) []ast.Expr { return split(e, token.LOR) }

func split(e ast.Expr, op token.Token) []ast.Expr {
	if b, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && b.Op == op {
		return append(split(b.X, op), split(b.Y, op)...)
	}
	return []ast.Expr{e}
}

// requestFieldCompare matches r.Method op c or r.URL.Path op c, in either
// operand order, for a string constant c and returns the field name and c.
func requestFieldCompare(info *types.Info, e ast.Expr, op token.Token) (field, val string, ok bool) {
	b, isBin := ast.Unparen(e).(*ast.BinaryExpr)
	if !isBin || b.Op != op {
		return "", "", false
	}
	for _, pair := range [][2]ast.Expr{{b.X, b.Y}, {b.Y, b.X}} {
		tv, known := info.Types[pair[1]]
		if !known || tv.Value == nil || tv.Value.Kind() != constant.String {
			continue
		}
		sel, isSel := ast.Unparen(pair[0]).(*ast.SelectorExpr)
		if !isSel {
			continue
		}
		switch sel.Sel.Name {
		case "Path":
			if inner, ok := sel.X.(*ast.SelectorExpr); !ok || inner.Sel.Name != "URL" {
				continue
			}
		case "Method":
		default:
			continue
		}
		return sel.Sel.Name, constant.StringVal(tv.Value), true
	}
	return "", "", false
}

// writesAny reports whether body assigns to any of params.
func writesAny(info *types.Info, body *ast.BlockStmt, params map[types.Object]int) bool {
	found := false
	check := func(e ast.Expr) {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok {
			if _, ok := params[info.Uses[id]]; ok {
				found = true
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				check(lhs)
			}
		case *ast.IncDecStmt:
			check(n.X)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				check(n.X)
			}
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				check(n.Key)
				check(n.Value)
			}
		}
		return !found
	})
	return found
}

// withoutGuards drops leading if cond { return } statements whose cond reads
// none of params: a wrapper may skip every registration when its listener is
// disabled, which makes its routes configuration-dependent rather than
// miscounted. A guard on the method, pattern or handler is kept, so it counts
// as an early exit.
func withoutGuards(info *types.Info, body *ast.BlockStmt, params map[types.Object]int) *ast.BlockStmt {
	list := body.List
	for len(list) > 0 {
		ifs, ok := list[0].(*ast.IfStmt)
		if !ok || ifs.Init != nil || ifs.Else != nil || len(ifs.Body.List) != 1 || readsAny(info, ifs.Cond, params) {
			break
		}
		if _, ok := ifs.Body.List[0].(*ast.ReturnStmt); !ok {
			break
		}
		list = list[1:]
	}
	return &ast.BlockStmt{List: list}
}

func readsAny(info *types.Info, e ast.Expr, params map[types.Object]int) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if _, ok := params[info.Uses[id]]; ok {
				found = true
			}
		}
		return !found
	})
	return found
}

// checkWrapper verifies that a named registrar wrapper registers exactly one
// route per call, with the method and pattern its callers are credited with:
// its single registrar call must take those parameters, unchanged and in the
// same roles, and run on every call.
func checkWrapper(info *types.Info, self *types.Func, body *ast.BlockStmt) error {
	fail := func(why string) error {
		return fmt.Errorf("%w: registrar wrapper %s must forward its method and pattern unchanged, exactly once (%s)", errNotExpandable, self.FullName(), why)
	}
	outerMethod, outerPattern, _ := registrarPositions(self)
	params := map[types.Object]int{}
	for i := range self.Signature().Params().Len() {
		params[self.Signature().Params().At(i)] = i
	}
	if registrars := registrarCalls(info, body); registrars != 1 {
		return fail(fmt.Sprintf("%d registrar calls", registrarCalls(info, body)))
	}
	calls := forwardingCalls(info, body, params)
	if len(calls) != 1 {
		return fail("the registrar call does not take the method and pattern parameters")
	}
	if calls[0].method != outerMethod || calls[0].pattern != outerPattern {
		return fail("method and pattern are passed in different roles")
	}
	if !onlyTopLevel(body, map[*ast.CallExpr]bool{calls[0].call: true}) || earlyExit(withoutGuards(info, body, params)) {
		return fail("the registrar call does not run on every call")
	}
	routeParams := map[types.Object]int{}
	for p, i := range params {
		if i == outerMethod || i == outerPattern {
			routeParams[p] = i
		}
	}
	if writesAny(info, body, routeParams) {
		return fail("method or pattern is changed")
	}
	return nil
}

// registrarCalls counts the calls in body to a recognized registrar.
func registrarCalls(info *types.Info, body *ast.BlockStmt) int {
	n := 0
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if id := calledIdent(call); id != nil {
				if fn, ok := info.Uses[id].(*types.Func); ok {
					if _, _, ok := registrarPositions(fn); ok {
						n++
					}
				}
			}
		}
		return true
	})
	return n
}

// registrarCallsReading counts the registrar calls in body whose method or
// pattern reads any of params.
func registrarCallsReading(info *types.Info, body *ast.BlockStmt, params map[types.Object]int) int {
	n := 0
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		id := calledIdent(call)
		if id == nil {
			return true
		}
		fn, ok := info.Uses[id].(*types.Func)
		if !ok {
			return true
		}
		m, p, ok := registrarArgs(info, fn, call)
		if ok && (readsAny(info, p, params) || (m != nil && readsAny(info, m, params))) {
			n++
		}
		return true
	})
	return n
}

func isTupleCall(info *types.Info, call *ast.CallExpr) bool {
	if len(call.Args) != 1 {
		return false
	}
	_, ok := info.TypeOf(call.Args[0]).(*types.Tuple)
	return ok
}

// earlyExit reports whether body can leave before its end, ignoring a
// return that is its last statement.
func earlyExit(body *ast.BlockStmt) bool {
	list := body.List
	if n := len(list); n > 0 {
		if _, ok := list[n-1].(*ast.ReturnStmt); ok {
			list = list[:n-1]
		}
	}
	return jumpIn(&ast.BlockStmt{List: list}) != nil
}

// onlyTopLevel reports whether every forwarding call in body is a statement
// of body itself, so each runs once per call of the closure.
func onlyTopLevel(body *ast.BlockStmt, forwarding map[*ast.CallExpr]bool) bool {
	top := map[*ast.CallExpr]bool{}
	for _, st := range body.List {
		if es, ok := st.(*ast.ExprStmt); ok {
			if c, ok := ast.Unparen(es.X).(*ast.CallExpr); ok {
				top[c] = true
			}
		}
	}
	ok := true
	ast.Inspect(body, func(n ast.Node) bool {
		if c, isCall := n.(*ast.CallExpr); isCall && forwarding[c] && !top[c] {
			ok = false
		}
		return ok
	})
	return ok
}

// closureRegistrar records which arguments of a forwarding function carry
// the method and the pattern. method is -1 when the pattern carries it.
type closureRegistrar struct{ method, pattern int }

type forwardingCall struct {
	call *ast.CallExpr
	closureRegistrar
}

// forwardingCalls finds the registrar calls in body whose method and pattern
// are parameters of the enclosing function, given as params with their index.
func forwardingCalls(info *types.Info, body *ast.BlockStmt, params map[types.Object]int) []forwardingCall {
	paramIndex := func(e ast.Expr) (int, bool) {
		id, ok := ast.Unparen(e).(*ast.Ident)
		if !ok {
			return 0, false
		}
		i, ok := params[info.Uses[id]]
		return i, ok
	}
	var out []forwardingCall
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id := calledIdent(call)
		if id == nil {
			return true
		}
		callee, ok := info.Uses[id].(*types.Func)
		if !ok {
			return true
		}
		methodArg, patternArg, ok := registrarArgs(info, callee, call)
		if !ok {
			return true
		}
		p, ok := paramIndex(patternArg)
		if !ok {
			return true
		}
		m := -1
		if methodArg != nil {
			if m, ok = paramIndex(methodArg); !ok {
				return true
			}
		}
		out = append(out, forwardingCall{call: call, closureRegistrar: closureRegistrar{method: m, pattern: p}})
		return true
	})
	return out
}

// registrarArgs returns the method and pattern arguments of a call that
// registers a route, or ok false. ServeMux patterns carry their own method,
// so methodArg is nil for them.
func registrarArgs(info *types.Info, callee *types.Func, call *ast.CallExpr) (methodArg, patternArg ast.Expr, ok bool) {
	m, p, ok := registrarPositions(callee)
	if !ok {
		return nil, nil, false
	}
	args := call.Args
	// A method expression such as (*http.ServeMux).Handle(mux, ...) passes
	// the receiver first.
	if sel, isSel := ast.Unparen(call.Fun).(*ast.SelectorExpr); isSel {
		if s, found := info.Selections[sel]; found && s.Kind() == types.MethodExpr && len(args) > 0 {
			args = args[1:]
		}
	}
	// A tuple-valued argument such as f(g()) does not line up with the
	// parameters.
	sig := callee.Signature()
	if isTupleCall(info, call) || (!sig.Variadic() && len(args) != sig.Params().Len()) || max(m, p) >= len(args) {
		return nil, nil, false
	}
	if m >= 0 {
		methodArg = args[m]
	}
	return methodArg, args[p], true
}

// registrarPositions returns the argument positions of the method and the
// pattern of a registrar, with method -1 when the pattern carries it.
func registrarPositions(callee *types.Func) (method, pattern int, ok bool) {
	switch callee.FullName() {
	case "(goa.design/goa/v3/http.Muxer).Handle", "(github.com/go-chi/chi/v5.Router).Method":
		return 0, 1, true
	case "(*net/http.ServeMux).Handle", "(*net/http.ServeMux).HandleFunc":
		return -1, 0, true
	case modulePath + "/internal/o11y.AttachHandler":
		return 1, 2, true
	}
	if isModuleMuxWrapper(callee) {
		return 0, 1, true
	}
	return 0, 0, false
}

func isRegistrar(fn *types.Func) bool {
	return fn.FullName() == modulePath+"/internal/o11y.AttachHandler" || isModuleMuxWrapper(fn)
}

// isModuleMuxWrapper reports whether fn is a Handle(method, pattern string,
// handler) method with no results defined in this module, such as a mux that
// decorates the handlers registered through it.
func isModuleMuxWrapper(fn *types.Func) bool {
	if fn.Name() != "Handle" || fn.Pkg() == nil || !strings.HasPrefix(fn.Pkg().Path(), modulePath+"/") {
		return false
	}
	sig := fn.Signature()
	if sig.Recv() == nil || sig.Params().Len() != 3 || sig.Results().Len() != 0 {
		return false
	}
	isString := func(i int) bool {
		b, ok := sig.Params().At(i).Type().Underlying().(*types.Basic)
		return ok && b.Kind() == types.String
	}
	return isString(0) && isString(1) && isHTTPHandler(sig.Params().At(2).Type())
}

// isHTTPHandler reports whether t, by its own method set, has
// ServeHTTP(http.ResponseWriter, *http.Request), or is a
// func(http.ResponseWriter, *http.Request).
func isHTTPHandler(t types.Type) bool {
	if sel := types.NewMethodSet(t).Lookup(nil, "ServeHTTP"); sel != nil {
		if fn, ok := sel.Obj().(*types.Func); ok && isHandlerSignature(fn.Signature()) {
			return true
		}
	}
	sig, ok := t.Underlying().(*types.Signature)
	return ok && isHandlerSignature(sig)
}

func isHandlerSignature(sig *types.Signature) bool {
	if sig.Params().Len() != 2 || sig.Results().Len() != 0 || sig.Variadic() {
		return false
	}
	ptr, ok := types.Unalias(sig.Params().At(1).Type()).(*types.Pointer)
	return ok && isNamed(sig.Params().At(0).Type(), "net/http", "ResponseWriter") && isNamed(ptr.Elem(), "net/http", "Request")
}

func isNamed(t types.Type, pkg, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}

func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	t := fd.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	if ix, ok := t.(*ast.IndexExpr); ok {
		t = ix.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}
