package celenv_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/celeval"
	"github.com/speakeasy-api/gram/server/internal/risk/celenv"
)

func intListLiteral(n int) string {
	parts := make([]string, n)
	for i := range n {
		parts[i] = fmt.Sprintf("%d", i)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestRiskCELRejectsDeeplyNestedComprehension(t *testing.T) {
	t.Parallel()

	eng, err := celenv.New()
	require.NoError(t, err)

	expr := `[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, [1,2,3].exists(d, a + b + c + d == -1))))`
	_, err = eng.Compile(expr)
	require.Error(t, err, "deeply nested comprehension must be rejected at compile time")

	compiler, err := eng.NewCompiler(16)
	require.NoError(t, err)
	_, err = compiler.Compile(expr)
	require.Error(t, err, "compiler must reject deeply nested comprehension")
}

func TestRiskCELRejectsOversizedExpression(t *testing.T) {
	t.Parallel()

	eng, err := celenv.New()
	require.NoError(t, err)

	expr := `content.matchText("` + strings.Repeat("a", 9000) + `")`
	_, err = eng.Compile(expr)
	require.ErrorIs(t, err, celeval.ErrExpressionSize)

	compiler, err := eng.NewCompiler(16)
	require.NoError(t, err)
	_, err = compiler.Compile(expr)
	require.ErrorIs(t, err, celeval.ErrExpressionSize)
}

func TestRiskCELEnforcesCostLimitOnTwoLevelComprehension(t *testing.T) {
	t.Parallel()

	eng, err := celenv.New()
	require.NoError(t, err)

	// 2-level nested comprehension: 250 * 250 = 62,500 iterations, exceeding the
	// runtime cost budget while remaining under the source byte and nesting caps.
	list := intListLiteral(250)
	expr := fmt.Sprintf(`%s.exists(a, %s.exists(b, a + b == -1))`, list, list)

	prg, err := eng.Compile(expr)
	require.NoError(t, err)

	_, err = eng.EvalScope(t.Context(), prg, celenv.Message{Type: "user_message", Content: "hello"})
	require.ErrorIs(t, err, celeval.ErrCostLimit)

	compiler, err := eng.NewCompiler(16)
	require.NoError(t, err)
	cprg, err := compiler.Compile(expr)
	require.NoError(t, err)

	_, _, err = eng.EvalDetection(t.Context(), cprg, celenv.Message{Type: "user_message", Content: "hello"})
	require.ErrorIs(t, err, celeval.ErrCostLimit)
}

func TestRiskCELEnforcesContextDeadline(t *testing.T) {
	t.Parallel()

	eng, err := celenv.New()
	require.NoError(t, err)

	prg, err := eng.Compile(`content.matchText("hello")`)
	require.NoError(t, err)

	expiredCtx, cancel := context.WithDeadline(t.Context(), time.Time{})
	defer cancel()

	_, err = eng.EvalScope(expiredCtx, prg, celenv.Message{Type: "user_message", Content: "hello"})
	require.ErrorIs(t, err, celeval.ErrCanceled)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	_, _, err = eng.EvalDetection(expiredCtx, prg, celenv.Message{Type: "user_message", Content: "hello"})
	require.ErrorIs(t, err, celeval.ErrCanceled)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}
