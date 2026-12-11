package celenv_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/celeval"
	"github.com/speakeasy-api/gram/server/internal/spendrules/celenv"
)

func TestSpendRuleCELRejectsDeeplyNestedComprehension(t *testing.T) {
	t.Parallel()

	eng, err := celenv.New()
	require.NoError(t, err)

	expr := `[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, [1,2,3].exists(d, a + b + c + d == -1))))`
	_, err = eng.Compile(expr)
	require.Error(t, err)
}

func TestSpendRuleCELRejectsOversizedExpression(t *testing.T) {
	t.Parallel()

	eng, err := celenv.New()
	require.NoError(t, err)

	expr := `email == "` + strings.Repeat("a", celenv.MaxExpressionBytes) + `"`
	_, err = eng.Compile(expr)
	require.ErrorIs(t, err, celeval.ErrExpressionSize)
}

func TestSpendRuleCELEnforcesCostLimit(t *testing.T) {
	t.Parallel()

	eng, err := celenv.New()
	require.NoError(t, err)

	// cel-go charges matches() ceil((1+len(input))*0.1) * ceil(len(regex)*0.25):
	// 101 * 10,000 units here, over CostLimit.
	expr := `department_name.matches("` + strings.Repeat("a", 40_000) + `")`
	prg, err := eng.Compile(expr)
	require.NoError(t, err)

	_, err = eng.Eval(t.Context(), prg, celenv.Actor{Email: "user@example.com", DepartmentName: strings.Repeat("b", 1000)})
	require.ErrorIs(t, err, celeval.ErrCostLimit)
}

// storedTargetAtCodePointLimit builds a target at the cel-go parser's default
// 100,000 code point limit, the largest target_expr a spend rule row can hold,
// using 4-byte printable runes so the source is as large in bytes as it can be.
func storedTargetAtCodePointLimit(t *testing.T, prefix, suffix string) string {
	t.Helper()

	const codePointLimit = 100_000
	fill := codePointLimit - utf8.RuneCountInString(prefix) - utf8.RuneCountInString(suffix)
	expr := prefix + strings.Repeat("\U0001F600", fill) + suffix
	require.Equal(t, codePointLimit, utf8.RuneCountInString(expr))
	return expr
}

func TestSpendRuleCELCompilesStoredTargetsAtParserLimit(t *testing.T) {
	t.Parallel()

	eng, err := celenv.New()
	require.NoError(t, err)

	value := strings.Repeat("\U0001F600", 100)
	actor := celenv.Actor{Email: "user@example.com", DepartmentName: "eng" + value}

	cases := []struct {
		name   string
		prefix string
		suffix string
		want   bool
	}{
		{name: "equals", prefix: `department_name == "`, suffix: `"`, want: false},
		{name: "not_equals", prefix: `department_name != "`, suffix: `"`, want: true},
		{name: "starts_with", prefix: `department_name.startsWith("`, suffix: `")`, want: false},
		{name: "ends_with", prefix: `department_name.endsWith("`, suffix: `")`, want: false},
		{name: "contains", prefix: `department_name.contains("`, suffix: `")`, want: false},
		{name: "matches", prefix: `department_name.matches("`, suffix: `")`, want: false},
		{name: "includes", prefix: `"`, suffix: `" in groups`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			expr := storedTargetAtCodePointLimit(t, tc.prefix, tc.suffix)
			require.LessOrEqual(t, len(expr), celenv.MaxExpressionBytes)

			prg, err := eng.Compile(expr)
			require.NoError(t, err)

			got, err := eng.Eval(t.Context(), prg, actor)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
