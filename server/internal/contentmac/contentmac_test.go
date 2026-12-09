package contentmac_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contentmac"
	"github.com/speakeasy-api/gram/server/internal/risk"
)

func keyring(t *testing.T, current string, keys map[string]string) risk.Fingerprinter {
	t.Helper()
	encoded := make(map[string]string, len(keys))
	for version, key := range keys {
		encoded[version] = base64.StdEncoding.EncodeToString([]byte(key))
	}
	raw, err := json.Marshal(map[string]any{"current": current, "keys": encoded})
	require.NoError(t, err)
	ring, err := risk.ParsePepperKeyRing(raw)
	require.NoError(t, err)
	return ring
}

func TestSum_IsStablePerOrganizationAndPurpose(t *testing.T) {
	t.Parallel()

	ring := keyring(t, "v1", map[string]string{"v1": "0123456789abcdef0123456789abcdef"})
	hasher := contentmac.New(ring, "test/reply")

	sum, err := hasher.Sum("org-a", "turn-1", "Two files.")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(sum, "v1:"), sum)

	again, err := hasher.Sum("org-a", "turn-1", "Two files.")
	require.NoError(t, err)
	require.Equal(t, sum, again)

	otherOrg, err := hasher.Sum("org-b", "turn-1", "Two files.")
	require.NoError(t, err)
	require.NotEqual(t, sum, otherOrg)

	otherPurpose, err := contentmac.New(ring, "test/other").Sum("org-a", "turn-1", "Two files.")
	require.NoError(t, err)
	require.NotEqual(t, sum, otherPurpose)
}

// The stored value is not the unkeyed digest a guess could be checked against.
func TestSum_IsNotAnUnkeyedDigest(t *testing.T) {
	t.Parallel()

	ring := keyring(t, "v1", map[string]string{"v1": "0123456789abcdef0123456789abcdef"})
	sum, err := contentmac.New(ring, "test/reply").Sum("org-a", "Two files.")
	require.NoError(t, err)

	digest := sha256.Sum256([]byte("Two files."))
	require.NotContains(t, sum, hex.EncodeToString(digest[:]))
}

func TestSum_PartBoundariesMatter(t *testing.T) {
	t.Parallel()

	hasher := contentmac.New(keyring(t, "v1", map[string]string{"v1": "0123456789abcdef0123456789abcdef"}), "test/reply")

	joined, err := hasher.Sum("org-a", "ab", "c")
	require.NoError(t, err)
	split, err := hasher.Sum("org-a", "a", "bc")
	require.NoError(t, err)
	require.NotEqual(t, joined, split)
}

func TestSum_UnavailableWithoutKeyring(t *testing.T) {
	t.Parallel()

	_, err := contentmac.New(risk.Fingerprinter{}, "test/reply").Sum("org-a", "x")
	require.ErrorIs(t, err, contentmac.ErrUnavailable)

	var zero contentmac.Hasher
	_, err = zero.Sum("org-a", "x")
	require.ErrorIs(t, err, contentmac.ErrUnavailable)
}

func TestSum_RequiresOrganization(t *testing.T) {
	t.Parallel()

	hasher := contentmac.New(keyring(t, "v1", map[string]string{"v1": "0123456789abcdef0123456789abcdef"}), "test/reply")
	_, err := hasher.Sum(" ", "x")
	require.Error(t, err)
}

// After a rotation, SumAll still yields the hash stored under the retired key.
func TestSumAll_MatchesAcrossRotation(t *testing.T) {
	t.Parallel()

	before := contentmac.New(keyring(t, "v1", map[string]string{"v1": "0123456789abcdef0123456789abcdef"}), "test/reply")
	stored, err := before.Sum("org-a", "Two files.")
	require.NoError(t, err)

	after := contentmac.New(keyring(t, "v2", map[string]string{
		"v1": "0123456789abcdef0123456789abcdef",
		"v2": "fedcba9876543210fedcba9876543210",
	}), "test/reply")
	current, err := after.Sum("org-a", "Two files.")
	require.NoError(t, err)
	require.NotEqual(t, stored, current)

	all, err := after.SumAll("org-a", "Two files.")
	require.NoError(t, err)
	require.Equal(t, []string{current, stored}, all)
}
