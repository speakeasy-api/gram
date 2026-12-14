package plugins

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHistoricalThreePlatformCarryRequiresCompleteArtifacts(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"15", "16"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			files := historicalPreBootstrapFixture(t, "default", version)
			snapshot, err := verifiedHooksSnapshot(nil, "Synthetic Example", "org-synthetic-example", preBootstrapHooksLayout, []string{"claude", "cursor", "codex"}, true)
			require.NoError(t, err)
			dst := map[string][]byte{}
			_, carried := carryHooksSubtree(dst, files, snapshot, "Synthetic Example")
			require.True(t, carried)
			require.Equal(t, files, dst)
			require.NoError(t, retargetPreBootstrapMarketplace(dst, snapshot, "Synthetic Example", "renamed-marketplace"))
			for name := range files {
				missing := maps.Clone(files)
				delete(missing, name)
				dst := map[string][]byte{}
				_, carried := carryHooksSubtree(dst, missing, snapshot, "Synthetic Example")
				require.False(t, carried, name)
				require.Empty(t, dst, name)
			}
		})
	}
}
