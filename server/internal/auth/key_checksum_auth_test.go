package auth_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func insertProducerAPIKey(t *testing.T, ctx context.Context, instance *testInstance, name, key string) {
	t.Helper()

	keyHash, err := auth.GetAPIKeyHash(key)
	require.NoError(t, err)
	userInfo := defaultMockUserInfo()
	_, err = keysrepo.New(instance.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  userInfo.Organizations[0].ID,
		CreatedByUserID: userInfo.UserID,
		Name:            name,
		KeyPrefix:       key[:16],
		KeyHash:         keyHash,
		Scopes:          []string{"producer"},
	})
	require.NoError(t, err)
}

func TestKeyBasedAuthAcceptsLegacyShapeKey(t *testing.T) {
	t.Parallel()

	ctx, instance, _ := newProjectAccessTest(t)
	key := auth.APIKeyPrefix("local") + strings.Repeat("0123456789abcdef", 4)
	require.Equal(t, auth.APIKeyShapeLegacy, auth.ClassifyAPIKeyShape(key))
	insertProducerAPIKey(t, ctx, instance, "legacy-key", key)

	_, err := instance.authorizer.Authorize(ctx, key, apiKeyScheme)
	require.NoError(t, err, "a key minted before the checksum keeps working")
}

func TestKeyBasedAuthAcceptsChecksummedKey(t *testing.T) {
	t.Parallel()

	ctx, instance, _ := newProjectAccessTest(t)
	key, _, _, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("local"))
	require.NoError(t, err)
	require.True(t, auth.HasValidAPIKeyChecksum(key))
	insertProducerAPIKey(t, ctx, instance, "checksummed-key", key)

	_, err = instance.authorizer.Authorize(ctx, key, apiKeyScheme)
	require.NoError(t, err)
}

func TestKeyBasedAuthRefusesBadChecksumBeforeLookup(t *testing.T) {
	t.Parallel()

	ctx, instance, _ := newProjectAccessTest(t)
	minted, _, _, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("local"))
	require.NoError(t, err)
	last := minted[len(minted)-1]
	flipped := byte('0')
	if last == '0' {
		flipped = '1'
	}
	bad := minted[:len(minted)-1] + string(flipped)
	require.Equal(t, auth.APIKeyShapeChecksummed, auth.ClassifyAPIKeyShape(bad))
	require.False(t, auth.HasValidAPIKeyChecksum(bad))

	// Store a live row whose hash matches the bad key. If the lookup ran, the
	// key would authenticate; it must be refused before that.
	insertProducerAPIKey(t, ctx, instance, "bad-checksum-row", bad)

	_, err = instance.authorizer.Authorize(ctx, bad, apiKeyScheme)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
}

func TestKeyBasedAuthRefusesMalformedChecksumBeforeLookup(t *testing.T) {
	t.Parallel()

	ctx, instance, _ := newProjectAccessTest(t)
	minted, _, _, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("local"))
	require.NoError(t, err)
	// A non-hex checksum is not a checksummed shape, but it still has the
	// checksum slot, so authentication refuses it without a lookup.
	bad := minted[:len(minted)-1] + "G"
	require.Equal(t, auth.APIKeyShapeUnknown, auth.ClassifyAPIKeyShape(bad))
	insertProducerAPIKey(t, ctx, instance, "malformed-checksum-row", bad)

	_, err = instance.authorizer.Authorize(ctx, bad, apiKeyScheme)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
}
