package spendrules

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/spendrules/celenv"
)

func TestBuildTargetChecksSizesBeforeCompilingPattern(t *testing.T) {
	t.Parallel()

	// Each value is also a malformed pattern, so a regex error would surface
	// if pattern compilation ran before the size checks.
	t.Run("raw value size", func(t *testing.T) {
		t.Parallel()

		value := "(" + strings.Repeat("a", celenv.MaxExpressionBytes)
		_, err := buildTarget("department_name", "matches", value, celenv.MaxExpressionBytes)
		require.ErrorContains(t, err, "target value exceeds")
	})

	t.Run("composed expression size", func(t *testing.T) {
		t.Parallel()

		// strconv.Quote writes each control byte as a 4-byte escape, so the
		// value fits the raw bound and the composed expression does not.
		value := "(" + strings.Repeat("\x01", celenv.MaxExpressionBytes/2)
		require.LessOrEqual(t, len(value), celenv.MaxExpressionBytes)
		_, err := buildTarget("department_name", "matches", value, celenv.MaxExpressionBytes)
		require.ErrorContains(t, err, "target expression exceeds")
	})

	t.Run("pattern", func(t *testing.T) {
		t.Parallel()

		_, err := buildTarget("department_name", "matches", "(eng", celenv.MaxTargetValueBytes)
		require.ErrorContains(t, err, "invalid matches pattern")
	})
}
