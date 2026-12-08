package gram

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/stretchr/testify/require"
)

// The public listener's muxer must run the auth gate after the middleware that
// sets credential headers and cookies, ahead of the LiteLLM metrics dispatch,
// and before any service is mounted.
func TestPublicMuxRunsAuthGate(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	source, err := parser.ParseFile(fset, "start.go", nil, 0)
	require.NoError(t, err)

	uses := map[string]token.Pos{}
	var gateNew, firstAttach token.Pos
	ast.Inspect(source, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		receiver, _ := selector.X.(*ast.Ident)
		switch {
		case receiver != nil && receiver.Name == "authgate" && selector.Sel.Name == "New":
			gateNew = call.Pos()
		case receiver != nil && receiver.Name == "mux" && selector.Sel.Name == "Use" && len(call.Args) == 1:
			uses[useName(call.Args[0])] = call.Pos()
		case selector.Sel.Name == "Attach" && firstAttach == token.NoPos && len(call.Args) > 0:
			if arg, ok := call.Args[0].(*ast.Ident); ok && arg.Name == "mux" {
				firstAttach = call.Pos()
			}
		}
		return true
	})

	gate, ok := uses["gate"]
	require.True(t, ok, "start.go must install the auth gate with mux.Use(gate)")
	require.NotEqual(t, token.NoPos, gateNew, "start.go must build the gate with authgate.New")
	require.Less(t, gateNew, gate)
	for _, before := range []string{"middleware.SpeakeasyAIHeaders", "middleware.SessionMiddleware"} {
		pos, ok := uses[before]
		require.True(t, ok, before)
		require.Less(t, pos, gate, "the gate must run after %s", before)
	}
	dispatch, ok := uses["litellm.OTLPMetricsDispatch"]
	require.True(t, ok)
	require.Less(t, gate, dispatch, "the gate must run before the LiteLLM metrics dispatch")
	require.NotEqual(t, token.NoPos, firstAttach)
	require.Less(t, gate, firstAttach, "the gate must be installed before services are mounted")
}

// useName names a mux.Use argument: an identifier, a pkg.Func selector, or
// the function a call such as middleware.SpeakeasyAIHeaders(m) builds from.
func useName(arg ast.Expr) string {
	if call, ok := arg.(*ast.CallExpr); ok {
		arg = call.Fun
	}
	switch e := arg.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if pkg, ok := e.X.(*ast.Ident); ok {
			return pkg.Name + "." + e.Sel.Name
		}
	}
	return ""
}
