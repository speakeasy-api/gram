package keys

import (
	"crypto/sha256"
	"encoding/base64"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestKeyListCursor_BoundToScope(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 1, 2, 3, 4, 5, 678900000, time.UTC)
	id := uuid.New()
	scope := keyListCursorScope("org-a", "deploy", keyListFilters{})
	cursor := encodeKeyListCursor(createdAt, id, scope)

	gotCreatedAt, gotID, err := decodeKeyListCursor(cursor, scope)
	require.NoError(t, err)
	require.True(t, createdAt.Equal(gotCreatedAt))
	require.Equal(t, id, gotID)

	for name, other := range map[string]string{
		"other organization": keyListCursorScope("org-b", "deploy", keyListFilters{}),
		"other search":       keyListCursorScope("org-a", "deplo", keyListFilters{}),
		"no search":          keyListCursorScope("org-a", "", keyListFilters{}),
		"a filter":           keyListCursorScope("org-a", "deploy", keyListFilters{lastUsed: lastUsedNever}),
	} {
		_, _, err := decodeKeyListCursor(cursor, other)
		require.Error(t, err, name)
	}

	// The NUL separator keeps the two halves apart: moving characters between
	// organization and search gives a different scope.
	require.NotEqual(t, keyListCursorScope("org-a", "b", keyListFilters{}), keyListCursorScope("org-", "ab", keyListFilters{}))

	// A long search term still gives a cursor well under the API's 512 limit.
	long := encodeKeyListCursor(createdAt, id, keyListCursorScope("org-a", string(make([]byte, 255)), keyListFilters{}))
	require.Less(t, len(long), 512)
}

func TestKeyListCursorScope_DiffersPerFilter(t *testing.T) {
	t.Parallel()

	seen := map[string]string{}
	for name, filters := range map[string]keyListFilters{
		"none":              {},
		"project":           {projectID: "p"},
		"organization wide": {organizationWide: true},
		"scope":             {scope: "p"},
		"last used":         {lastUsed: "p"},
	} {
		scope := keyListCursorScope("org-a", "", filters)
		require.NotContains(t, seen, scope, "%s shares a scope with %s", name, seen[scope])
		seen[scope] = name
	}
}

// A cursor issued before the filters existed digests only the organization
// and search. An unfiltered request must keep accepting it, so a listing that
// started against an older server continues across a rollout.
func TestKeyListCursorScope_UnfilteredKeepsLegacyDigest(t *testing.T) {
	t.Parallel()

	legacy := sha256.Sum256([]byte("org-a\x00deploy"))
	cursor := encodeKeyListCursor(time.Now(), uuid.New(), base64.RawURLEncoding.EncodeToString(legacy[:16]))

	_, _, err := decodeKeyListCursor(cursor, keyListCursorScope("org-a", "deploy", keyListFilters{}))
	require.NoError(t, err)

	_, _, err = decodeKeyListCursor(cursor, keyListCursorScope("org-a", "deploy", keyListFilters{scope: "consumer"}))
	require.Error(t, err)
}

func TestLastUsedBounds(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	neverUsed, after, before, ok := lastUsedBounds("", now)
	require.True(t, ok)
	require.False(t, neverUsed)
	require.False(t, after.Valid)
	require.False(t, before.Valid)

	neverUsed, after, before, ok = lastUsedBounds(lastUsedNever, now)
	require.True(t, ok)
	require.True(t, neverUsed)
	require.False(t, after.Valid)
	require.False(t, before.Valid)

	neverUsed, after, before, ok = lastUsedBounds(lastUsedWithin30Days, now)
	require.True(t, ok)
	require.False(t, neverUsed)
	require.True(t, after.Time.Equal(now.AddDate(0, 0, -30)))
	require.False(t, before.Valid)

	_, after, before, ok = lastUsedBounds(lastUsedOver30Days, now)
	require.True(t, ok)
	require.False(t, after.Valid)
	require.True(t, before.Time.Equal(now.AddDate(0, 0, -30)))

	_, after, before, ok = lastUsedBounds(lastUsedOver90Days, now)
	require.True(t, ok)
	require.False(t, after.Valid)
	require.True(t, before.Time.Equal(now.AddDate(0, 0, -90)))

	_, _, _, ok = lastUsedBounds("yesterday", now)
	require.False(t, ok)
}
