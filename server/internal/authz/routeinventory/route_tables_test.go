package routeinventory_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"strings"

	"golang.org/x/tools/go/ast/astutil"
)

// tables expands a registration made in a loop over a route table, such as
// for _, route := range service.oauthRoutes() { mux.Handle(route.method,
// route.path, ...) }, into the routes the table holds. It evaluates the small
// part of Go that route tables are written in: string constants and
// concatenation, struct and slice literals, append, slices.Clone,
// strings.Replace, and calls to functions in this module, whose bodies may
// assign, range, branch on a decidable condition, and return. Anything else
// is an error, so a table it cannot read fails the test rather than going
// unlisted.
type tables struct {
	funcs map[*types.Func]funcSource
	vars  map[*types.Var]varSource
	// mutated holds package variables some function writes to, whose value
	// is not the one their declaration gives.
	mutated map[*types.Var]bool
}

type funcSource struct {
	decl *ast.FuncDecl
	info *types.Info
}

type varSource struct {
	expr ast.Expr
	info *types.Info
}

// unknown stands for a value the evaluator does not model, such as a
// handler. It is fine in a field nobody reads, and an error where a method,
// pattern or condition needs it.
type unknown struct{ reason string }

type structValue map[string]any

const maxCallDepth = 8

var errNotExpandable = errors.New("route table cannot be expanded")

func newTables() *tables {
	return &tables{funcs: map[*types.Func]funcSource{}, vars: map[*types.Var]varSource{}, mutated: map[*types.Var]bool{}}
}

func (t *tables) index(info *types.Info, f *ast.File) {
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if fn, ok := info.Defs[d.Name].(*types.Func); ok && d.Body != nil {
				t.funcs[fn] = funcSource{decl: d, info: info}
				for _, obj := range writtenRoots(info, d.Body) {
					if v, ok := obj.(*types.Var); ok && v.Parent() == v.Pkg().Scope() {
						t.mutated[v] = true
					}
				}
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Values) != len(vs.Names) {
					continue
				}
				for i, name := range vs.Names {
					if v, ok := info.Defs[name].(*types.Var); ok {
						t.vars[v] = varSource{expr: vs.Values[i], info: info}
					}
				}
			}
		}
	}
}

// expand lists the routes call registers, given the loops and branches
// around it inside fd.
func (t *tables) expand(file *ast.File, info *types.Info, fd *ast.FuncDecl, call *ast.CallExpr, methodArg, patternArg ast.Expr) ([]registration, error) {
	path, _ := astutil.PathEnclosingInterval(file, call.Pos(), call.End())
	var levels []ast.Node
	var closure *ast.FuncLit
	for _, n := range path {
		if n == fd {
			break
		}
		if closure != nil {
			// The closure is the boundary: a loop outside it decides how
			// often it is built, not which routes it registers.
			switch n.(type) {
			case *ast.RangeStmt, *ast.ForStmt:
				return nil, fmt.Errorf("%w: registration inside a function literal inside a loop", errNotExpandable)
			}
			continue
		}
		switch n := n.(type) {
		case *ast.RangeStmt:
			// A continue, break, return or goto in the loop can skip the
			// registration for some entries; the scan does not model it.
			if jump := jumpIn(n.Body); jump != nil {
				return nil, fmt.Errorf("%w: the loop around this registration has a %s", errNotExpandable, jump)
			}
			if n.Tok == token.ASSIGN {
				return nil, fmt.Errorf("%w: the loop around this registration assigns to existing variables", errNotExpandable)
			}
			// The walk binds each row as the table holds it, so a write to
			// the loop variables in the body would go unseen.
			for _, obj := range writtenRoots(info, n.Body) {
				for _, v := range []ast.Expr{n.Key, n.Value} {
					if id, ok := v.(*ast.Ident); ok && objectOf(info, id) == obj {
						return nil, fmt.Errorf("%w: the loop around this registration writes to %s", errNotExpandable, id.Name)
					}
				}
			}
			levels = append(levels, n)
		case *ast.ForStmt:
			return nil, fmt.Errorf("%w: registration inside a three-clause for loop", errNotExpandable)
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			return nil, fmt.Errorf("%w: registration inside a %T", errNotExpandable, n)
		case *ast.FuncLit:
			closure = n
		case *ast.IfStmt:
			switch {
			case n.Body.Pos() <= call.Pos() && call.End() <= n.Body.End():
				levels = append(levels, n)
			case n.Else != nil && n.Else.Pos() <= call.Pos() && call.End() <= n.Else.End():
				levels = append(levels, elseOf{n})
			}
		}
	}
	for i, j := 0, len(levels)-1; i < j; i, j = i+1, j-1 {
		levels[i], levels[j] = levels[j], levels[i]
	}

	inLoop := false
	for _, n := range levels {
		if _, ok := n.(*ast.RangeStmt); ok {
			inLoop = true
		}
	}
	// A single registration outside any loop whose pattern is computed at
	// run time, such as from configuration, is listed by its source
	// expression: a new call site still shows up as a new row.
	sourceOr := func(e ast.Expr, env map[types.Object]any) (string, error) {
		s, err := (&evaluator{t: t, info: info, locals: localDefinitions(info, fd)}).str(e, env)
		if err != nil && !inLoop {
			return types.ExprString(e), nil
		}
		return s, err
	}

	ev := &evaluator{t: t, info: info, locals: localDefinitions(info, fd), depth: 0}
	var out []registration
	var walk func(i int, env map[types.Object]any) error
	walk = func(i int, env map[types.Object]any) error {
		if i == len(levels) {
			method := "*"
			if methodArg != nil {
				m, err := sourceOr(methodArg, env)
				if err != nil {
					return err
				}
				method = m
			}
			pattern, err := sourceOr(patternArg, env)
			if err != nil {
				return err
			}
			if methodArg == nil {
				method, pattern = splitServeMuxPattern(pattern)
			}
			out = append(out, registration{method: method, pattern: pattern})
			return nil
		}
		switch n := levels[i].(type) {
		case *ast.RangeStmt:
			x, err := ev.eval(n.X, env)
			if err != nil {
				return err
			}
			items, ok := x.([]any)
			if !ok {
				return fmt.Errorf("%w: range over %s%s", errNotExpandable, types.ExprString(n.X), reasonOf(x))
			}
			for idx, item := range items {
				inner := maps.Clone(env)
				bindRange(info, n, inner, idx, item)
				if err := walk(i+1, inner); err != nil {
					return err
				}
			}
			return nil
		case *ast.IfStmt, elseOf:
			ifStmt, negate := ifOf(n)
			cond, err := ev.eval(ifStmt.Cond, env)
			if err != nil {
				return err
			}
			if b, ok := cond.(bool); ok && b == negate {
				return nil
			}
			// A condition that is not decided by the table, such as a
			// configuration check, may hold: list the route.
			return walk(i+1, env)
		}
		return nil
	}
	if err := walk(0, map[types.Object]any{}); err != nil {
		return nil, err
	}
	return out, nil
}

func bindRange(info *types.Info, n *ast.RangeStmt, env map[types.Object]any, idx int, item any) {
	if id, ok := n.Key.(*ast.Ident); ok && id.Name != "_" {
		if obj := objectOf(info, id); obj != nil {
			env[obj] = int64(idx)
		}
	}
	if id, ok := n.Value.(*ast.Ident); ok && id.Name != "_" {
		if obj := objectOf(info, id); obj != nil {
			env[obj] = copyValue(item)
		}
	}
}

func objectOf(info *types.Info, id *ast.Ident) types.Object {
	if obj := info.Defs[id]; obj != nil {
		return obj
	}
	return info.Uses[id]
}

// localDefinitions maps each variable fd defines once with := or var to the
// expression it is given.
func localDefinitions(info *types.Info, fd *ast.FuncDecl) map[types.Object]ast.Expr {
	defs := map[types.Object]ast.Expr{}
	assigned := map[types.Object]int{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				// A tuple assignment, such as a, err := f(), gives no
				// single expression; any earlier definition is stale.
				for _, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						assigned[objectOf(info, id)] += 2
					}
				}
				return true
			}
			for i, lhs := range n.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				obj := objectOf(info, id)
				assigned[obj]++
				if n.Tok == token.DEFINE {
					defs[obj] = n.Rhs[i]
				}
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				if i < len(n.Values) {
					obj := info.Defs[name]
					assigned[obj]++
					defs[obj] = n.Values[i]
				}
			}
		}
		return true
	})
	for _, obj := range writtenRoots(info, fd.Body) {
		if _, plain := defs[obj]; plain {
			assigned[obj]++
		}
	}
	for obj, count := range assigned {
		if count > 1 {
			delete(defs, obj)
		}
	}
	return defs
}

type evaluator struct {
	t      *tables
	info   *types.Info
	locals map[types.Object]ast.Expr
	depth  int
}

func (ev *evaluator) str(e ast.Expr, env map[types.Object]any) (string, error) {
	v, err := ev.eval(e, env)
	if err != nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%w: %s is not a string the scan can work out%s", errNotExpandable, types.ExprString(e), reasonOf(v))
	}
	return s, nil
}

func (ev *evaluator) eval(e ast.Expr, env map[types.Object]any) (any, error) {
	if tv, ok := ev.info.Types[e]; ok && tv.Value != nil {
		switch tv.Value.Kind() {
		case constant.String:
			return constant.StringVal(tv.Value), nil
		case constant.Bool:
			return constant.BoolVal(tv.Value), nil
		case constant.Int:
			n, _ := constant.Int64Val(tv.Value)
			return n, nil
		default:
		}
	}

	switch e := e.(type) {
	case *ast.ParenExpr:
		return ev.eval(e.X, env)
	case *ast.Ident:
		return ev.ident(e, env)
	case *ast.SelectorExpr:
		if sel, ok := ev.info.Selections[e]; ok && sel.Kind() == types.FieldVal {
			x, err := ev.eval(e.X, env)
			if err != nil {
				return nil, err
			}
			if s, ok := x.(structValue); ok {
				if v, ok := s[e.Sel.Name]; ok {
					return v, nil
				}
			}
			return unknown{}, nil
		}
		return ev.ident(e.Sel, env)
	case *ast.BinaryExpr:
		return ev.binary(e, env)
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			x, err := ev.eval(e.X, env)
			if err != nil {
				return nil, err
			}
			if b, ok := x.(bool); ok {
				return !b, nil
			}
		}
		return unknown{}, nil
	case *ast.CompositeLit:
		return ev.composite(e, env)
	case *ast.CallExpr:
		return ev.call(e, env)
	}
	return unknown{}, nil
}

func (ev *evaluator) ident(id *ast.Ident, env map[types.Object]any) (any, error) {
	obj := objectOf(ev.info, id)
	if obj == nil {
		return unknown{}, nil
	}
	if v, ok := env[obj]; ok {
		return v, nil
	}
	if expr, ok := ev.locals[obj]; ok {
		return ev.eval(expr, env)
	}
	if v, ok := obj.(*types.Var); ok {
		if ev.t.mutated[v] {
			return unknown{reason: v.Name() + " is written to after its declaration"}, nil
		}
		if src, ok := ev.t.vars[v]; ok {
			inner := &evaluator{t: ev.t, info: src.info, locals: nil, depth: ev.depth}
			return inner.eval(src.expr, map[types.Object]any{})
		}
	}
	return unknown{}, nil
}

func (ev *evaluator) binary(e *ast.BinaryExpr, env map[types.Object]any) (any, error) {
	x, err := ev.eval(e.X, env)
	if err != nil {
		return nil, err
	}
	if xb, ok := x.(bool); ok && (e.Op == token.LAND && !xb || e.Op == token.LOR && xb) {
		return xb, nil
	}
	y, err := ev.eval(e.Y, env)
	if err != nil {
		return nil, err
	}
	if u, ok := x.(unknown); ok {
		return u, nil
	}
	if u, ok := y.(unknown); ok {
		return u, nil
	}
	switch e.Op {
	case token.ADD:
		xs, ok1 := x.(string)
		ys, ok2 := y.(string)
		if ok1 && ok2 {
			return xs + ys, nil
		}
	case token.EQL, token.NEQ:
		// An interface operand compares its dynamic type too, which the
		// evaluator's values do not carry.
		for _, side := range []ast.Expr{e.X, e.Y} {
			if t := ev.info.TypeOf(side); t != nil && types.IsInterface(t) {
				return unknown{reason: "comparison of interface values: " + types.ExprString(e)}, nil
			}
		}
		if !equatable(x) || !equatable(y) {
			return unknown{reason: "comparison of values the scan does not model: " + types.ExprString(e)}, nil
		}
		return (x == y) == (e.Op == token.EQL), nil
	case token.LAND, token.LOR:
		xb, ok1 := x.(bool)
		yb, ok2 := y.(bool)
		if ok1 && ok2 {
			if e.Op == token.LAND {
				return xb && yb, nil
			}
			return xb || yb, nil
		}
	default:
	}
	return unknown{}, nil
}

func (ev *evaluator) composite(e *ast.CompositeLit, env map[types.Object]any) (any, error) {
	tv, ok := ev.info.Types[e]
	if !ok {
		return unknown{}, nil
	}
	switch typ := tv.Type.Underlying().(type) {
	case *types.Slice, *types.Array:
		if arr, ok := typ.(*types.Array); ok && arr.Len() != int64(len(e.Elts)) {
			return unknown{reason: "array literal with unset elements"}, nil
		}
		items := make([]any, 0, len(e.Elts))
		for _, elt := range e.Elts {
			if _, ok := elt.(*ast.KeyValueExpr); ok {
				return unknown{reason: "slice literal with indexed elements"}, nil
			}
			v, err := ev.eval(elt, env)
			if err != nil {
				return nil, err
			}
			items = append(items, v)
		}
		return items, nil
	case *types.Struct:
		// Omitted fields hold their zero value; only basic types are modeled.
		s := structValue{}
		for i := range typ.NumFields() {
			if b, ok := typ.Field(i).Type().Underlying().(*types.Basic); ok {
				switch {
				case b.Info()&types.IsBoolean != 0:
					s[typ.Field(i).Name()] = false
				case b.Info()&types.IsString != 0:
					s[typ.Field(i).Name()] = ""
				case b.Info()&types.IsInteger != 0:
					s[typ.Field(i).Name()] = int64(0)
				}
			}
		}
		for i, elt := range e.Elts {
			name := ""
			value := elt
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					name = id.Name
				}
				value = kv.Value
			} else if i < typ.NumFields() {
				name = typ.Field(i).Name()
			}
			v, err := ev.eval(value, env)
			if err != nil {
				return nil, err
			}
			s[name] = v
		}
		return s, nil
	}
	return unknown{}, nil
}

func (ev *evaluator) call(e *ast.CallExpr, env map[types.Object]any) (any, error) {
	if tv, ok := ev.info.Types[e.Fun]; ok && tv.IsType() && len(e.Args) == 1 {
		// Only a conversion between types with the same underlying type
		// keeps the value; any other could change it.
		from := ev.info.TypeOf(e.Args[0])
		if from == nil || !types.Identical(from.Underlying(), tv.Type.Underlying()) {
			return unknown{reason: "conversion that may change the value: " + types.ExprString(e)}, nil
		}
		return ev.eval(e.Args[0], env)
	}
	id := calledIdent(e)
	if id == nil {
		return unknown{}, nil
	}
	args := make([]any, len(e.Args))
	for i, a := range e.Args {
		v, err := ev.eval(a, env)
		if err != nil {
			return nil, err
		}
		args[i] = v
	}

	switch obj := ev.info.Uses[id].(type) {
	case *types.Builtin:
		switch obj.Name() {
		case "append":
			base, ok := args[0].([]any)
			if !ok {
				return unknown{}, nil
			}
			out := append([]any(nil), base...)
			if e.Ellipsis.IsValid() {
				more, ok := args[1].([]any)
				if !ok {
					return unknown{}, nil
				}
				return append(out, more...), nil
			}
			return append(out, args[1:]...), nil
		case "make":
			// Only an empty slice is modeled: make([]T, 0) or make([]T, 0, n).
			if len(args) < 2 {
				return unknown{reason: "make without a length"}, nil
			}
			if t := ev.info.TypeOf(e.Args[0]); t == nil {
				return unknown{reason: "make of an unknown type"}, nil
			} else if _, ok := t.Underlying().(*types.Slice); !ok {
				return unknown{reason: "make of a type other than a slice"}, nil
			}
			if n, ok := args[1].(int64); ok && n == 0 {
				return []any{}, nil
			}
			return unknown{reason: "make with a nonzero or unknown length"}, nil
		}
		return unknown{}, nil
	case *types.Func:
		return ev.callFunc(obj, e, args)
	}
	return unknown{}, nil
}

func (ev *evaluator) callFunc(fn *types.Func, e *ast.CallExpr, args []any) (any, error) {
	switch fn.FullName() {
	case "strings.Replace", "strings.ReplaceAll", "slices.Clone":
		if len(args) != fn.Signature().Params().Len() {
			return unknown{reason: fn.FullName() + " called with a tuple-valued argument"}, nil
		}
	}
	switch fn.FullName() {
	case "strings.Replace", "strings.ReplaceAll":
		s, ok1 := args[0].(string)
		old, ok2 := args[1].(string)
		replacement, ok3 := args[2].(string)
		if !ok1 || !ok2 || !ok3 {
			return unknown{}, nil
		}
		n := int64(-1)
		if len(args) == 4 {
			count, ok := args[3].(int64)
			if !ok {
				return unknown{reason: "strings.Replace with an unknown count"}, nil
			}
			n = count
		}
		return strings.Replace(s, old, replacement, int(n)), nil
	case "slices.Clone":
		if items, ok := args[0].([]any); ok {
			return append([]any(nil), items...), nil
		}
		return unknown{}, nil
	}

	// String() on a named string constant, such as
	// mcproute.OrganizationGateway, when the method only converts its
	// receiver: func (r T) String() string { return string(r) }.
	if fn.Name() == "String" && len(e.Args) == 0 && isIdentityString(ev.t.funcs[fn.Origin()]) {
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if tv, ok := ev.info.Types[sel.X]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
				return constant.StringVal(tv.Value), nil
			}
		}
	}

	if sel, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr); ok {
		if s, found := ev.info.Selections[sel]; found && s.Kind() == types.MethodExpr {
			return unknown{reason: "table builder called as a method expression"}, nil
		}
	}
	src, ok := ev.t.funcs[fn.Origin()]
	if !ok || !returnsTable(fn) {
		return unknown{}, nil
	}
	if sharesBacking(src.info, src.decl.Body) {
		return unknown{reason: fn.FullName() + " appends to a preallocated slice under another name"}, nil
	}
	if ev.depth >= maxCallDepth {
		return nil, fmt.Errorf("%w: calls nest deeper than %d at %s", errNotExpandable, maxCallDepth, fn.FullName())
	}
	inner := &evaluator{t: ev.t, info: src.info, locals: nil, depth: ev.depth + 1}
	env := map[types.Object]any{}
	if isTupleCall(ev.info, e) {
		return unknown{reason: fn.FullName() + " called with a tuple-valued argument"}, nil
	}
	sig := fn.Signature()
	n := sig.Params().Len()
	for i := range n {
		switch {
		case sig.Variadic() && i == n-1 && !e.Ellipsis.IsValid():
			rest := []any{}
			if i < len(args) {
				rest = append(rest, args[i:]...)
			}
			env[sig.Params().At(i)] = rest
		case i < len(args):
			env[sig.Params().At(i)] = args[i]
		}
	}
	v, returned, err := inner.exec(src.decl.Body.List, env)
	if err != nil {
		// Only an error if the caller needs the value: a table it ranges
		// over, or a method or pattern.
		return unknown{reason: fmt.Sprintf("%s: %v", fn.FullName(), err)}, nil
	}
	if !returned {
		return unknown{}, nil
	}
	return v, nil
}

// returnsTable reports whether fn returns one slice, the shape of a route
// table. Other functions, such as handler constructors, are not run.
func returnsTable(fn *types.Func) bool {
	results := fn.Signature().Results()
	if results.Len() != 1 {
		return false
	}
	_, ok := results.At(0).Type().Underlying().(*types.Slice)
	return ok
}

// exec runs the statements of a route table function.
func (ev *evaluator) exec(stmts []ast.Stmt, env map[types.Object]any) (any, bool, error) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.ReturnStmt:
			if len(s.Results) != 1 {
				return nil, false, fmt.Errorf("%w: return of %d values", errNotExpandable, len(s.Results))
			}
			v, err := ev.eval(s.Results[0], env)
			return v, true, err
		case *ast.AssignStmt:
			if err := ev.assign(s, env); err != nil {
				return nil, false, err
			}
		case *ast.DeclStmt:
			gd, ok := s.Decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					var v any = unknown{}
					// A declared slice with no value is nil, which append
					// and range treat as empty.
					if t := ev.info.TypeOf(name); t != nil && len(vs.Values) == 0 {
						if _, isSlice := t.Underlying().(*types.Slice); isSlice {
							v = []any{}
						}
					}
					if i < len(vs.Values) {
						var err error
						if v, err = ev.eval(vs.Values[i], env); err != nil {
							return nil, false, err
						}
					}
					env[ev.info.Defs[name]] = v
				}
			}
		case *ast.RangeStmt:
			x, err := ev.eval(s.X, env)
			if err != nil {
				return nil, false, err
			}
			items, ok := x.([]any)
			if !ok {
				return nil, false, fmt.Errorf("%w: range over %s%s", errNotExpandable, types.ExprString(s.X), reasonOf(x))
			}
			for idx, item := range items {
				bindRange(ev.info, s, env, idx, item)
				if v, returned, err := ev.exec(s.Body.List, env); err != nil || returned {
					return v, returned, err
				}
			}
		case *ast.IfStmt:
			if s.Init != nil {
				return nil, false, fmt.Errorf("%w: if with an init statement", errNotExpandable)
			}
			cond, err := ev.eval(s.Cond, env)
			if err != nil {
				return nil, false, err
			}
			b, ok := cond.(bool)
			if !ok {
				return nil, false, fmt.Errorf("%w: cannot decide %s%s", errNotExpandable, types.ExprString(s.Cond), reasonOf(cond))
			}
			var branch []ast.Stmt
			switch {
			case b:
				branch = s.Body.List
			case s.Else != nil:
				branch = []ast.Stmt{s.Else}
			}
			if v, returned, err := ev.exec(branch, env); err != nil || returned {
				return v, returned, err
			}
		case *ast.BlockStmt:
			if v, returned, err := ev.exec(s.List, env); err != nil || returned {
				return v, returned, err
			}
		default:
			return nil, false, fmt.Errorf("%w: unsupported statement %T", errNotExpandable, stmt)
		}
	}
	return nil, false, nil
}

func (ev *evaluator) assign(s *ast.AssignStmt, env map[types.Object]any) error {
	if len(s.Lhs) != len(s.Rhs) {
		return fmt.Errorf("%w: multi-value assignment", errNotExpandable)
	}
	values := make([]any, len(s.Rhs))
	for i, rhs := range s.Rhs {
		v, err := ev.eval(rhs, env)
		if err != nil {
			return err
		}
		values[i] = v
	}
	for i, lhs := range s.Lhs {
		v := values[i]
		if s.Tok == token.ADD_ASSIGN {
			cur, err := ev.eval(lhs, env)
			if err != nil {
				return err
			}
			cs, ok1 := cur.(string)
			vs, ok2 := v.(string)
			if !ok1 || !ok2 {
				return fmt.Errorf("%w: += on %s", errNotExpandable, types.ExprString(lhs))
			}
			v = cs + vs
		} else if s.Tok != token.ASSIGN && s.Tok != token.DEFINE {
			return fmt.Errorf("%w: assignment %s", errNotExpandable, s.Tok)
		}
		switch l := lhs.(type) {
		case *ast.Ident:
			if l.Name != "_" {
				env[objectOf(ev.info, l)] = v
			}
		case *ast.SelectorExpr:
			id, ok := l.X.(*ast.Ident)
			if !ok {
				return fmt.Errorf("%w: assignment to %s", errNotExpandable, types.ExprString(lhs))
			}
			obj := objectOf(ev.info, id)
			s, ok := env[obj].(structValue)
			if !ok {
				return fmt.Errorf("%w: assignment to %s", errNotExpandable, types.ExprString(lhs))
			}
			s = maps.Clone(s)
			s[l.Sel.Name] = v
			env[obj] = s
		default:
			return fmt.Errorf("%w: assignment to %s", errNotExpandable, types.ExprString(lhs))
		}
	}
	return nil
}

func copyValue(v any) any {
	switch v := v.(type) {
	case structValue:
		return maps.Clone(v)
	case []any:
		return append([]any(nil), v...)
	}
	return v
}

func reasonOf(v any) string {
	if u, ok := v.(unknown); ok && u.reason != "" {
		return " (" + u.reason + ")"
	}
	return ""
}

// splitServeMuxPattern splits the method off a ServeMux pattern, written
// "[METHOD ][HOST]/[PATH]" with spaces or tabs after the method, or the same
// as source text whose leading string literal holds the method, such as
// "GET /x" + suffix.
func splitServeMuxPattern(pattern string) (method, rest string) {
	quoted := strings.HasPrefix(pattern, `"`)
	body := strings.TrimPrefix(pattern, `"`)
	i := strings.IndexAny(body, " \t")
	if i <= 0 || strings.ContainsAny(body[:i], "/\"") {
		return "*", pattern
	}
	method, rest = body[:i], strings.TrimLeft(body[i:], " \t")
	if quoted {
		rest = `"` + rest
	}
	return method, rest
}

// elseOf marks a registration in the else branch of an if statement.
type elseOf struct{ *ast.IfStmt }

func ifOf(n ast.Node) (stmt *ast.IfStmt, negate bool) {
	if e, ok := n.(elseOf); ok {
		return e.IfStmt, true
	}
	stmt, _ = n.(*ast.IfStmt)
	return stmt, false
}

// jumpIn returns the first statement in body, outside nested function
// literals, that can leave an iteration early.
func jumpIn(body *ast.BlockStmt) ast.Node {
	var found ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if found != nil {
			return false
		}
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BranchStmt:
			if n.Tok != token.FALLTHROUGH {
				found = n
			}
		case *ast.ReturnStmt:
			found = n
		}
		return true
	})
	return found
}

// writtenRoots lists the variables body writes through an index or field,
// such as routes[i] = r or table.path = p, or with ++ and --.
func writtenRoots(info *types.Info, body *ast.BlockStmt) []types.Object {
	var out []types.Object
	add := func(e ast.Expr) {
		for {
			switch x := e.(type) {
			case *ast.IndexExpr:
				e = x.X
				continue
			case *ast.SelectorExpr:
				e = x.X
				continue
			case *ast.StarExpr:
				e = x.X
				continue
			case *ast.ParenExpr:
				e = x.X
				continue
			case *ast.Ident:
				if obj := objectOf(info, x); obj != nil {
					out = append(out, obj)
				}
			}
			return
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if _, plain := lhs.(*ast.Ident); plain && n.Tok == token.DEFINE {
					continue
				}
				add(lhs)
			}
		case *ast.IncDecStmt:
			add(n.X)
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				if n.Key != nil {
					add(n.Key)
				}
				if n.Value != nil {
					add(n.Value)
				}
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				add(n.X)
			}
		}
		return true
	})
	return out
}

func equatable(v any) bool {
	switch v.(type) {
	case string, bool, int64:
		return true
	}
	return false
}

func isIdentityString(src funcSource) bool {
	d := src.decl
	if d == nil || d.Recv == nil || len(d.Recv.List) != 1 || len(d.Recv.List[0].Names) != 1 || len(d.Body.List) != 1 {
		return false
	}
	ret, ok := d.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	conv, ok := ret.Results[0].(*ast.CallExpr)
	if !ok || len(conv.Args) != 1 {
		return false
	}
	if id, ok := conv.Fun.(*ast.Ident); !ok || id.Name != "string" {
		return false
	}
	arg, ok := conv.Args[0].(*ast.Ident)
	return ok && arg.Name == d.Recv.List[0].Names[0].Name
}

// sharesBacking reports whether body makes a slice with a nonzero capacity
// and assigns an append of a named slice to a different name. Such appends
// may share storage, through the made slice or an alias of it, which
// evaluating each append as a copy does not model. An append to a literal,
// such as append([]T{}, xs...), always copies and is allowed.
func sharesBacking(info *types.Info, body *ast.BlockStmt) bool {
	withCap, shared := false, false
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if fn, ok := ast.Unparen(n.Fun).(*ast.Ident); ok && fn.Name == "make" && len(n.Args) == 3 {
				if tv, ok := info.Types[n.Args[2]]; !ok || tv.Value == nil || tv.Value.String() != "0" {
					withCap = true
				}
			}
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				return true
			}
			for i, rhs := range n.Rhs {
				call, ok := ast.Unparen(rhs).(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					continue
				}
				fn, ok := ast.Unparen(call.Fun).(*ast.Ident)
				base, isIdent := ast.Unparen(call.Args[0]).(*ast.Ident)
				if !ok || fn.Name != "append" || !isIdent {
					continue
				}
				if dst, ok := n.Lhs[i].(*ast.Ident); !ok || objectOf(info, dst) != objectOf(info, base) {
					shared = true
				}
			}
		}
		return true
	})
	return withCap && shared
}
