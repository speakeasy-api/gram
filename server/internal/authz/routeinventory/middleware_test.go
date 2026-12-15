package routeinventory_test

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// middlewareMount is one mux.Use call: the middleware it installs, by name,
// and the function that holds its code, for the path checks it answers.
type middlewareMount struct {
	name string
	// body is the middleware's code: a function literal, or the declaration
	// of the function it names. It is nil for one outside the scanned
	// packages.
	body ast.Node
	info *types.Info
	err  error
	call *ast.CallExpr
	pos  token.Pos
	// router is the receiver of the Use call, so mounts on two routers in
	// one function stay apart.
	router string
	// ctor is the constructor call that built the middleware, if any, and
	// ctorInfo types it, so a handler passed to it names the dispatch.
	ctor     *ast.CallExpr
	ctorInfo *types.Info
	// encl is the function declaration that holds body, so locals the
	// middleware reads can be followed to their definitions.
	encl *ast.FuncDecl
}

// isUse reports whether fn installs middleware on a router: the Use method
// of a Goa or chi mux.
func isUse(fn *types.Func) bool {
	if fn.Name() != "Use" || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "goa.design/goa/v3/http", "github.com/go-chi/chi/v5":
		return fn.Signature().Recv() != nil
	}
	return false
}

// middlewareMounts lists the middleware fd installs with mux.Use, in order.
// A Use that runs conditionally or repeatedly, is spread from a slice, or is
// taken as a function value fails the scan.
func middlewareMounts(tbl *tables, info *types.Info, fd *ast.FuncDecl) []middlewareMount {
	var out []middlewareMount
	var stack []ast.Node
	called := map[*ast.Ident]bool{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			if id, ok := n.(*ast.Ident); ok && !called[id] {
				if fn, ok := info.Uses[id].(*types.Func); ok && isUse(fn) {
					out = append(out, middlewareMount{pos: id.Pos(), err: fmt.Errorf("%w: router Use taken as a function value", errNotExpandable)})
				}
			}
			return true
		}
		id := calledIdent(call)
		if id == nil {
			return true
		}
		called[id] = true
		fn, ok := info.Uses[id].(*types.Func)
		if !ok || !isUse(fn) {
			return true
		}
		fail := func(why string) {
			out = append(out, middlewareMount{call: call, err: fmt.Errorf("%w: %s", errNotExpandable, why)})
		}
		for _, anc := range stack[:len(stack)-1] {
			switch anc.(type) {
			case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
				fail("middleware mounted inside a branch or loop")
				return true
			}
		}
		args := call.Args
		router := ""
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			router = types.ExprString(sel.X)
			if s, found := info.Selections[sel]; found && s.Kind() == types.MethodExpr && len(args) > 0 {
				router = types.ExprString(args[0])
				args = args[1:]
			}
		}
		switch {
		case isTupleCall(info, call):
			fail("Use called with a tuple-valued argument")
			return true
		case call.Ellipsis.IsValid():
			fail("Use called with a spread slice of middleware")
			return true
		}
		for _, arg := range args {
			m := resolveMiddleware(tbl, info, fd, arg)
			m.call = call
			m.router = router
			out = append(out, m)
		}
		return true
	})
	return out
}

// resolveMiddleware names the middleware e evaluates to. A function literal
// is "(inline)"; a function or method value, or a call of a constructor, is
// named by that function; a local variable is followed to its single
// definition. Anything else fails the scan, so a middleware is never
// installed unseen.
func resolveMiddleware(tbl *tables, info *types.Info, fd *ast.FuncDecl, e ast.Expr) middlewareMount {
	e = ast.Unparen(e)
	if lit, ok := e.(*ast.FuncLit); ok {
		return middlewareMount{name: inlineName(info, lit), body: lit, info: info, encl: fd}
	}
	if call, ok := e.(*ast.CallExpr); ok {
		if id := calledIdent(call); id != nil {
			if fn, ok := info.Uses[id].(*types.Func); ok {
				m := middlewareMount{name: shortFuncName(fn) + "(...)", info: info, ctor: call, ctorInfo: info}
				if src, ok := tbl.funcs[fn.Origin()]; ok {
					m.body, m.info, m.encl = src.decl, src.info, src.decl
				}
				return m
			}
		}
		return middlewareMount{err: fmt.Errorf("%w: middleware %s cannot be identified", errNotExpandable, types.ExprString(e))}
	}
	var id *ast.Ident
	switch x := e.(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	}
	if id != nil {
		switch obj := info.Uses[id].(type) {
		case *types.Func:
			m := middlewareMount{name: shortFuncName(obj), info: info}
			if src, ok := tbl.funcs[obj.Origin()]; ok {
				m.body, m.info, m.encl = src.decl, src.info, src.decl
			}
			return m
		case *types.Var:
			if def := singleDefinition(info, fd, obj); def != nil {
				return resolveMiddleware(tbl, info, fd, def)
			}
		}
	}
	return middlewareMount{err: fmt.Errorf("%w: middleware %s cannot be identified", errNotExpandable, types.ExprString(e))}
}

// inlineName names a function literal by what sets it apart and stays put
// when other middleware moves: the first path it checks, else the first
// function it calls, such as "(inline, GET /healthz)".
func inlineName(info *types.Info, lit *ast.FuncLit) string {
	if routes := pathShortcuts(info, lit.Body); len(routes) > 0 {
		return fmt.Sprintf("(inline, %s %s)", routes[0].method, routes[0].pattern)
	}
	name := ""
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && name == "" {
			if id := calledIdent(call); id != nil {
				if fn, ok := info.Uses[id].(*types.Func); ok {
					name = shortFuncName(fn)
				}
			}
		}
		return name == ""
	})
	if name == "" {
		return "(inline)"
	}
	return "(inline, calls " + name + ")"
}

// singleDefinition returns the expression a local variable is given, when fd
// assigns it exactly once. For a tuple definition such as m, err := f(), it
// returns the call.
func singleDefinition(info *types.Info, fd *ast.FuncDecl, obj types.Object) ast.Expr {
	var def ast.Expr
	writes := 0
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || objectOf(info, id) != obj {
					continue
				}
				writes++
				switch {
				case len(n.Lhs) == len(n.Rhs):
					def = n.Rhs[i]
				case len(n.Rhs) == 1:
					def = n.Rhs[0]
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if info.Defs[id] != obj {
					continue
				}
				if i < len(n.Values) {
					writes++
					def = n.Values[i]
				}
			}
		}
		return true
	})
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		var target ast.Expr
		switch n := n.(type) {
		case *ast.IncDecStmt:
			target = n.X
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				target = n.X
			}
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				for _, e := range []ast.Expr{n.Key, n.Value} {
					if id, ok := e.(*ast.Ident); ok && objectOf(info, id) == obj {
						writes++
					}
				}
			}
		}
		if id, ok := target.(*ast.Ident); ok && objectOf(info, id) == obj {
			writes++
		}
		return true
	})
	if writes != 1 {
		return nil
	}
	return def
}

func shortFuncName(fn *types.Func) string {
	return strings.ReplaceAll(fn.FullName(), modulePath+"/", "")
}

// pathShortcutsIn runs pathShortcuts over a middleware's code.
func pathShortcutsIn(info *types.Info, body ast.Node) []registration {
	switch b := body.(type) {
	case *ast.FuncDecl:
		return pathShortcuts(info, b.Body)
	case *ast.FuncLit:
		return pathShortcuts(info, b.Body)
	}
	return nil
}

// dispatchSite is one ServeHTTP call a middleware makes on a handler other
// than the next one, or err when the scan cannot tell which handler it is.
type dispatchSite struct {
	name string
	err  error
	pos  token.Pos
}

// ctorBindings maps a constructor's parameters to the source of the
// arguments its mount passes, so a dispatch to a handler parameter is named
// by the handler the listener supplies.
func ctorBindings(m middlewareMount) map[types.Object]string {
	fd, ok := m.body.(*ast.FuncDecl)
	if !ok || m.ctor == nil || m.ctor.Ellipsis.IsValid() {
		return nil
	}
	if sel, ok := ast.Unparen(m.ctor.Fun).(*ast.SelectorExpr); ok {
		if s, found := m.ctorInfo.Selections[sel]; found && s.Kind() == types.MethodExpr {
			return nil
		}
	}
	var params []*ast.Ident
	for _, f := range fd.Type.Params.List {
		params = append(params, f.Names...)
	}
	if len(params) != len(m.ctor.Args) {
		return nil
	}
	idx := map[types.Object]int{}
	for i, id := range params {
		if obj := m.info.Defs[id]; obj != nil {
			idx[obj] = i
		}
	}
	out := map[types.Object]string{}
	for obj, i := range idx {
		// A parameter the constructor reassigns no longer holds the
		// mount's argument, so it keeps its own name.
		if !writesAny(m.info, fd.Body, map[types.Object]int{obj: i}) {
			out[obj] = types.ExprString(m.ctor.Args[i])
		}
	}
	return out
}

// dispatches lists the handlers a middleware sends requests to other than
// the next one in the chain: every ServeHTTP call, direct or as a method
// expression, whose handler is not the next parameter of a func(next
// http.Handler) http.Handler. Each call is its own site, and a ServeHTTP
// taken as a function value fails the scan.
func dispatches(info *types.Info, body ast.Node, encl *ast.FuncDecl, bound map[types.Object]string) []dispatchSite {
	next := map[types.Object]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		var ft *ast.FuncType
		switch n := n.(type) {
		case *ast.FuncLit:
			ft = n.Type
		case *ast.FuncDecl:
			ft = n.Type
		}
		if ft == nil || ft.Params == nil || len(ft.Params.List) != 1 || len(ft.Params.List[0].Names) != 1 {
			return true
		}
		if ft.Results == nil || len(ft.Results.List) != 1 {
			return true
		}
		obj := info.Defs[ft.Params.List[0].Names[0]]
		if obj != nil && isNamed(obj.Type(), "net/http", "Handler") && isNamed(info.TypeOf(ft.Results.List[0].Type), "net/http", "Handler") {
			next[obj] = true
		}
		return true
	})
	var out []dispatchSite
	called := map[*ast.SelectorExpr]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr)
			if !ok || !isServeHTTP(info, sel) {
				return true
			}
			called[sel] = true
			recv := sel.X
			if s, found := info.Selections[sel]; found && s.Kind() == types.MethodExpr {
				if len(n.Args) == 0 {
					return true
				}
				recv = n.Args[0]
			}
			id, isIdent := ast.Unparen(recv).(*ast.Ident)
			if isIdent && next[info.Uses[id]] {
				return true
			}
			name := types.ExprString(recv)
			if isIdent {
				if b, ok := bound[info.Uses[id]]; ok {
					name = b
				} else if arms, complete := selectorArms(info, encl, info.Uses[id]); len(arms) > 0 {
					// A handler chosen by a local selector function is one
					// site per arm, so removing an arm changes the rows. An
					// arm that can't be attributed keeps the receiver row too.
					for _, arm := range arms {
						out = append(out, dispatchSite{name: arm + " (via " + name + ")", pos: n.Pos()})
					}
					if complete {
						return true
					}
				}
			}
			out = append(out, dispatchSite{name: name, pos: n.Pos()})
		case *ast.SelectorExpr:
			if called[n] || !isServeHTTP(info, n) {
				return true
			}
			if _, found := info.Selections[n]; found {
				out = append(out, dispatchSite{pos: n.Pos(), err: fmt.Errorf("%w: ServeHTTP taken as a function value", errNotExpandable)})
			}
		}
		return true
	})
	return out
}

// isServeHTTP reports whether sel selects a ServeHTTP method with the
// http.Handler signature, not a field or method that only shares the name.
func isServeHTTP(info *types.Info, sel *ast.SelectorExpr) bool {
	if sel.Sel.Name != "ServeHTTP" {
		return false
	}
	fn, ok := info.Uses[sel.Sel].(*types.Func)
	if !ok {
		return false
	}
	params := fn.Signature().Params()
	return params.Len() == 2 && isNamed(params.At(0).Type(), "net/http", "ResponseWriter") && isRequestPtr(params.At(1).Type())
}

func isRequestPtr(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	return ok && isNamed(p.Elem(), "net/http", "Request")
}

// variablePathCompare finds a comparison of the request path to a value
// that is not a constant, such as a constructor's path argument: the scan
// cannot list the path it selects.
func variablePathCompare(info *types.Info, body ast.Node) ast.Node {
	var found ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		b, ok := n.(*ast.BinaryExpr)
		if !ok || (b.Op != token.EQL && b.Op != token.NEQ) {
			return found == nil
		}
		for _, pair := range [][2]ast.Expr{{b.X, b.Y}, {b.Y, b.X}} {
			sel, ok := ast.Unparen(pair[0]).(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Path" {
				continue
			}
			if inner, ok := sel.X.(*ast.SelectorExpr); !ok || inner.Sel.Name != "URL" {
				continue
			}
			if tv, ok := info.Types[pair[1]]; !ok || tv.Value == nil {
				found = b
			}
		}
		return found == nil
	})
	return found
}

// serverHandlers lists, by source, the handlers fd serves directly: the
// Handler of an http.Server, set in its literal or assigned after; the
// handler argument of http.Serve, ServeTLS, ListenAndServe,
// ListenAndServeTLS and httptest.NewServer and its variants; and the
// argument of a method Serve(http.Handler) on a module type, such as a
// tailnet node. A local handler variable is followed to its single
// definition.
func serverHandlers(info *types.Info, fd *ast.FuncDecl) []string {
	var out []string
	var addOn func(ast.Expr, string)
	add := func(e ast.Expr) { addOn(e, "") }
	addOn = func(e ast.Expr, server string) {
		e = ast.Unparen(e)
		for range 8 {
			id, ok := e.(*ast.Ident)
			if !ok {
				break
			}
			v, ok := info.Uses[id].(*types.Var)
			if !ok {
				break
			}
			def := singleDefinition(info, fd, v)
			if def == nil {
				break
			}
			e = ast.Unparen(def)
		}
		row := types.ExprString(e)
		if server != "" {
			row += " (on " + server + ")"
		}
		out = append(out, row)
	}
	isServer := func(t types.Type) bool {
		if p, ok := types.Unalias(t).(*types.Pointer); ok {
			t = p.Elem()
		}
		return isNamed(t, "net/http", "Server")
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if !isServer(info.TypeOf(n)) {
				return true
			}
			for _, el := range n.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Handler" {
						add(kv.Value)
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
				if !ok || !isServerHandlerField(info, sel) {
					continue
				}
				// The receiver says which server gets the handler.
				recv := types.ExprString(sel.X)
				if len(n.Lhs) == len(n.Rhs) {
					addOn(n.Rhs[i], recv)
				} else {
					addOn(n.Rhs[0], recv)
				}
			}
		case *ast.CallExpr:
			id := calledIdent(n)
			if id == nil {
				return true
			}
			fn, ok := info.Uses[id].(*types.Func)
			if !ok || fn.Pkg() == nil {
				return true
			}
			args := n.Args
			if sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr); ok {
				if s, found := info.Selections[sel]; found && s.Kind() == types.MethodExpr && len(args) > 0 {
					args = args[1:]
				}
			}
			sig := fn.Signature()
			if fn.Name() == "Serve" && sig.Recv() != nil && fn.Pkg().Path() != "net/http" && sig.Params().Len() == 1 && isNamed(sig.Params().At(0).Type(), "net/http", "Handler") && len(args) == 1 {
				add(args[0])
				return true
			}
			if sig.Recv() != nil {
				return true
			}
			// The handler's position in each serving function's signature.
			pos := map[string]map[string]int{
				"net/http":          {"Serve": 1, "ServeTLS": 1, "ListenAndServe": 1, "ListenAndServeTLS": 3},
				"net/http/httptest": {"NewServer": 0, "NewTLSServer": 0, "NewUnstartedServer": 0},
			}[fn.Pkg().Path()]
			if at, ok := pos[fn.Name()]; ok && at < len(args) && !n.Ellipsis.IsValid() {
				add(args[at])
			}
		}
		return true
	})
	return out
}

// isServerHandlerField reports whether sel selects http.Server's Handler
// field, directly or promoted through an embedding struct.
func isServerHandlerField(info *types.Info, sel *ast.SelectorExpr) bool {
	s, ok := info.Selections[sel]
	if !ok || s.Kind() != types.FieldVal {
		return false
	}
	v, ok := s.Obj().(*types.Var)
	return ok && v.IsField() && v.Name() == "Handler" && v.Pkg() != nil && v.Pkg().Path() == "net/http" && isServerField(v)
}

func isServerField(v *types.Var) bool {
	obj := v.Pkg().Scope().Lookup("Server")
	if obj == nil {
		return false
	}
	server, ok := obj.Type().Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range server.NumFields() {
		if server.Field(i) == v {
			return true
		}
	}
	return false
}

// selectorArms follows a handler variable defined as a call to a local
// function literal, such as proxy := bypassProxy(r), and lists what each of
// the literal's return statements returns, leaving out nil. complete is
// false when any return is bare or returns several values.
func selectorArms(info *types.Info, encl *ast.FuncDecl, obj types.Object) (arms []string, complete bool) {
	v, ok := obj.(*types.Var)
	if encl == nil || !ok {
		return nil, false
	}
	call, ok := singleDefinition(info, encl, v).(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	fid, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok {
		return nil, false
	}
	fv, ok := info.Uses[fid].(*types.Var)
	if !ok {
		return nil, false
	}
	lit, ok := singleDefinition(info, encl, fv).(*ast.FuncLit)
	if !ok {
		return nil, false
	}
	complete = true
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			// A bare or multi-value return can't be attributed, so the
			// caller keeps a single row for the whole dispatch instead.
			if len(n.Results) != 1 {
				complete = false
				return true
			}
			if id, ok := ast.Unparen(n.Results[0]).(*ast.Ident); ok && id.Name == "nil" {
				return true
			}
			arms = append(arms, types.ExprString(n.Results[0]))
		}
		return true
	})
	return arms, complete
}
