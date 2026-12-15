package repo

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildSearchAIDetectionsQuery(t *testing.T) {
	t.Parallel()
	sql, args, err := buildSearchAIDetectionsQuery("org_test", "agent", []string{"catalog-id"}, []string{"exact-name"})
	require.NoError(t, err)
	require.Contains(t, sql, "organization_id = ?")
	require.Contains(t, sql, "positionCaseInsensitiveUTF8(target_id, ?) > 0")
	require.Contains(t, sql, "target_id IN (?)")
	require.Contains(t, sql, "GROUP BY target_id ORDER BY multiIf(lowerUTF8(target_id) = lowerUTF8(?), 0, target_id IN (?), 1, 2), target_id LIMIT 20")
	require.Equal(t, []any{"org_test", "org_test", "agent", "catalog-id", "agent", "exact-name", "agent", "exact-name"}, args)
	for _, evidence := range []string{"version", "first_seen", "groupUniqArray", "uniqExact", "FINAL"} {
		require.NotContains(t, sql, evidence)
	}
	_, _, err = buildSearchAIDetectionsQuery("", "agent", nil, nil)
	require.Error(t, err)
	_, _, err = buildSearchAIDetectionsQuery("org_test", " ", nil, nil)
	require.Error(t, err)
}

func TestBuildSearchAIDetectionsQuery_OneCharacterExactOnly(t *testing.T) {
	t.Parallel()
	sql, args, err := buildSearchAIDetectionsQuery("org_test", "É", []string{"named-target"}, []string{"named-target"})
	require.NoError(t, err)
	require.NotContains(t, sql, "positionCaseInsensitiveUTF8")
	require.Contains(t, sql, "lowerUTF8(target_id) = lowerUTF8(?)")
	require.Contains(t, sql, "ORDER BY multiIf(lowerUTF8(target_id) = lowerUTF8(?), 0, target_id IN (?), 1, 2), target_id LIMIT 20")
	require.Equal(t, []any{"org_test", "org_test", "É", "named-target", "É", "named-target", "É", "named-target"}, args)
}

// A delayed write of an older sighting on another key must not override the
// category from the most recently seen key. Resolve writes within each exact
// storage key before ranking keys by last_seen, just as inventory does.
func TestBuildSearchAIDetectionsQuery_CategoryMatchesInventory(t *testing.T) {
	t.Parallel()
	sql, _, err := buildSearchAIDetectionsQuery("org_test", "uncatalogued-tool", nil, nil)
	require.NoError(t, err)
	require.Contains(t, sql, "SELECT target_id, argMax(resolved_category, resolved_last_seen) AS detected_category FROM (SELECT target_id, argMax(category, updated_at) AS resolved_category, max(last_seen) AS resolved_last_seen FROM ai_detections WHERE organization_id = ? AND target_id IN (SELECT DISTINCT target_id")
	require.Contains(t, sql, ") GROUP BY organization_id, target_id, device_serial, user_email, signal) AS resolved_ai_detections GROUP BY target_id")
	require.NotContains(t, sql, "argMax(category, updated_at) AS detected_category")
}

func TestBuildSearchAIDetectionsQuery_CapsIDsBeforeResolvingStorageKeys(t *testing.T) {
	t.Parallel()
	sql, _, err := buildSearchAIDetectionsQuery("org_test", "agent", []string{"catalog-id"}, []string{"exact-name"})
	require.NoError(t, err)
	candidates := "target_id IN (SELECT DISTINCT target_id FROM ai_detections WHERE organization_id = ? AND (positionCaseInsensitiveUTF8(target_id, ?) > 0 OR target_id IN (?)) ORDER BY multiIf(lowerUTF8(target_id) = lowerUTF8(?), 0, target_id IN (?), 1, 2), target_id LIMIT 20)"
	require.Contains(t, sql, "WHERE organization_id = ? AND "+candidates+" GROUP BY organization_id, target_id, device_serial, user_email, signal")
	require.Equal(t, 2, strings.Count(sql, "LIMIT 20"))
}
