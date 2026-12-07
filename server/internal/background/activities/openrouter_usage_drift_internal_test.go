package activities

import (
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"
)

func usd(t *testing.T, value string) *big.Rat {
	t.Helper()

	r, ok := new(big.Rat).SetString(value)
	require.True(t, ok)
	return r
}

func TestUsageWithinTolerance(t *testing.T) {
	t.Parallel()

	require.True(t, usageWithinTolerance(usd(t, "0"), usd(t, "0.01")))
	require.False(t, usageWithinTolerance(usd(t, "0"), usd(t, "0.011")))
	require.True(t, usageWithinTolerance(usd(t, "1.00"), usd(t, "1.01")), "exactly one cent is within tolerance")
	require.True(t, usageWithinTolerance(usd(t, "100"), usd(t, "101")))
	require.False(t, usageWithinTolerance(usd(t, "100"), usd(t, "101.5")))
}
