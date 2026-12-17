package demoseed

import (
	"context"
	"errors"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// The cached entries are written through typed caches, whose stored key is
// not the bare key the owning package's key function returns. Store each entry
// the way the server does and check that the bust removes it.
func TestBustLocalCachesRemovesCachedEntries(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	server := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = rc.Close() })

	const orgID = "local-org"
	const otherOrgID = "other-org"
	const userID = "local-user"

	userInfoCache := cache.NewTypedObjectCache[sessions.CachedUserInfo](logger, cache.NewRedisCacheAdapter(rc), cache.SuffixNone)
	require.NoError(t, userInfoCache.Store(ctx, sessions.CachedUserInfo{
		UserID:             userID,
		Admin:              false,
		Email:              "developer@example.test",
		DisplayName:        nil,
		PhotoURL:           nil,
		UserPylonSignature: nil,
		Organizations:      nil,
	}))

	featureCache := cache.NewTypedObjectCache[productfeatures.FeatureCache](logger, cache.NewRedisCacheAdapter(rc), cache.SuffixNone)
	for _, feature := range localCachedFeatures {
		require.NoError(t, featureCache.Store(ctx, productfeatures.FeatureCache{OrganizationID: orgID, Feature: feature, Enabled: false}))
	}
	require.NoError(t, featureCache.Store(ctx, productfeatures.FeatureCache{OrganizationID: otherOrgID, Feature: productfeatures.FeatureLogs, Enabled: true}))

	bustLocalCaches(ctx, logger, rc, orgID, userID)

	_, err := userInfoCache.Get(ctx, sessions.UserInfoCacheKey(userID))
	require.Error(t, err, "user info entry should be gone")
	for _, feature := range localCachedFeatures {
		_, err := featureCache.Get(ctx, productfeatures.FeatureCacheKey(orgID, feature))
		require.Error(t, err, "feature %q entry should be gone", feature)
	}
	_, err = featureCache.Get(ctx, productfeatures.FeatureCacheKey(otherOrgID, productfeatures.FeatureLogs))
	require.NoError(t, err, "another organization's entry should stay")
}

// One failed delete must not stop the rest: every feature is attempted and
// every failure is reported.
func TestDeleteFeatureEntriesContinuesAfterFailure(t *testing.T) {
	t.Parallel()

	const orgID = "local-org"
	failing := map[string]bool{
		productfeatures.FeatureCacheKey(orgID, localCachedFeatures[0]): true,
		productfeatures.FeatureCacheKey(orgID, localCachedFeatures[2]): true,
	}
	var attempted []string
	deleteByKey := func(_ context.Context, key string) error {
		attempted = append(attempted, key)
		if failing[key] {
			return errors.New("redis unavailable")
		}
		return nil
	}

	err := deleteFeatureEntries(t.Context(), deleteByKey, orgID, localCachedFeatures)

	require.Len(t, attempted, len(localCachedFeatures), "every feature should be attempted")
	require.Error(t, err)
	require.ErrorContains(t, err, string(localCachedFeatures[0]))
	require.ErrorContains(t, err, string(localCachedFeatures[2]))
}
