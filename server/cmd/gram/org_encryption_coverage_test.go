package gram

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

func TestOrgEncryptionCoverageStores_MarksEveryMigratedUseCaseMovable(t *testing.T) {
	t.Parallel()

	coverage := make(map[orgencryption.UseCase]orgencryption.CoverageStores)
	for _, entry := range orgEncryptionCoverageStores(nil) {
		_, duplicate := coverage[entry.UseCase]
		require.False(t, duplicate, "use case %q is listed twice", entry.UseCase)
		require.NotEmpty(t, entry.Stores, "use case %q has no stores to count", entry.UseCase)
		coverage[entry.UseCase] = entry
	}

	for _, migrated := range orgEncryptionUseCaseStores(nil) {
		entry, ok := coverage[migrated.UseCase]
		require.True(t, ok, "use case %q is migrated but not counted for coverage", migrated.UseCase)
		require.True(t, entry.Movable, "use case %q is migrated, so it can be moved", migrated.UseCase)
	}
}
