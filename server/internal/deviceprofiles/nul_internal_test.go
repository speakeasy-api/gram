package deviceprofiles

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRefuseNULDoesNotAllocateForValidInput keeps the NUL walk linear: it
// builds field paths only when it reports an error, so deeply nested valid
// permissions cannot cause quadratic allocation.
func TestRefuseNULDoesNotAllocateForValidInput(t *testing.T) { //nolint:paralleltest // testing.AllocsPerRun panics in a parallel test.
	const depth = 1000
	var value any = "Bash(ls)"
	for range depth {
		value = []any{value}
	}

	allocs := testing.AllocsPerRun(10, func() {
		require.NoError(t, refuseNUL(settingsPermissions, value))
	})
	require.Zero(t, allocs)
}

func TestRefuseNULReportsTheFullPath(t *testing.T) {
	t.Parallel()

	value := map[string]any{"allow": []any{"Bash(ls)", map[string]any{"x": "a\x00"}}}
	err := refuseNUL(settingsPermissions, value)
	var validation *ValidationError
	require.ErrorAs(t, err, &validation)
	require.Equal(t, "permissions.allow[1].x", validation.Field)
}
