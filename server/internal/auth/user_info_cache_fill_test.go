package auth_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/pylon"
	userRepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// pausingUserInfoWriteCache holds the first user-info write until the test
// releases it, so a cache fill can be paused after its database read.
type pausingUserInfoWriteCache struct {
	*cache.RedisCacheAdapter

	once    sync.Once
	reached chan struct{}
	release chan struct{}
}

func newPausingUserInfoWriteCache(backing *cache.RedisCacheAdapter) *pausingUserInfoWriteCache {
	return &pausingUserInfoWriteCache{
		RedisCacheAdapter: backing,
		once:              sync.Once{},
		reached:           make(chan struct{}),
		release:           make(chan struct{}),
	}
}

func (c *pausingUserInfoWriteCache) pause(ctx context.Context, key string) {
	if !strings.HasPrefix(key, "userInfo:") {
		return
	}
	c.once.Do(func() {
		close(c.reached)
		select {
		case <-c.release:
		case <-ctx.Done():
		}
	})
}

func (c *pausingUserInfoWriteCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	c.pause(ctx, key)
	if err := c.RedisCacheAdapter.Set(ctx, key, value, ttl); err != nil {
		return fmt.Errorf("set backing cache: %w", err)
	}
	return nil
}

func TestGetUserInfo_FillPausedAcrossMembershipRemovalDoesNotCacheRemovedOrganization(t *testing.T) {
	t.Parallel()

	fetcher := memberFetcher()
	ctx, inst, _, gramUserID := newIDPLoginInstance(t, fetcher)
	logger := testenv.NewLogger(t)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	pausing := newPausingUserInfoWriteCache(cache.NewRedisCacheAdapter(redisClient))
	suffix := testenv.NewCacheSuffix(t, cache.Suffix("user-info-fill-race"))
	pylonClient, err := pylon.NewPylon(logger, "")
	require.NoError(t, err)
	resolver := identity.NewResolver(logger, testenv.NewTracerProvider(t), pausing,
		"", "", nil, fetcher, orgRepo.New(inst.conn), userRepo.New(inst.conn), pylonClient,
		posthog.New(ctx, logger, "test-posthog-key", "test-posthog-host", ""), nil, suffix)

	require.NoError(t, resolver.SyncMembershipsFromWorkOS(ctx, gramUserID, idpLoginWorkosUserID))

	type fillResult struct {
		info *sessions.CachedUserInfo
		err  error
	}
	filled := make(chan fillResult, 1)
	go func() {
		info, _, err := resolver.GetUserInfo(ctx, gramUserID)
		filled <- fillResult{info: info, err: err}
	}()

	select {
	case <-pausing.reached:
	case <-ctx.Done():
		t.Fatal("the cache fill never reached its user-info write")
	}

	fetcher.members[idpLoginWorkosUserID] = nil
	require.NoError(t, resolver.SyncMembershipsFromWorkOS(ctx, gramUserID, idpLoginWorkosUserID))
	member, err := resolver.IsOrganizationMember(ctx, idpLoginGramOrgID, gramUserID)
	require.NoError(t, err)
	require.False(t, member, "membership removal committed")

	close(pausing.release)
	result := <-filled
	require.NoError(t, result.err)
	require.Empty(t, result.info.Organizations, "the caller receives the reread that reflects the removal")

	_, _, ok := resolver.HasAccessToOrganization(ctx, idpLoginGramOrgID, gramUserID)
	require.False(t, ok, "the paused fill must not cache the removed organization")

	userInfoCache := cache.NewTypedObjectCache[sessions.CachedUserInfo](logger, pausing.RedisCacheAdapter, suffix)
	cached, err := userInfoCache.Get(ctx, sessions.UserInfoCacheKey(gramUserID))
	if err == nil {
		require.Empty(t, cached.Organizations, "cached user info must not list the removed organization")
	}
}

func TestAuthenticate_AdminStatusDoesNotDependOnCachedUserInfo(t *testing.T) {
	t.Parallel()

	userInfo := adminMockUserInfo()
	userInfo.UserID = "uncached-admin-user"
	ctx, instance := newTestAuthService(t, userInfo)
	require.NoError(t, instance.createTestUser(ctx, userInfo))
	require.NoError(t, instance.createTestOrganization(ctx, userInfo.Organizations[0], userInfo.UserID))

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	suffix := testenv.NewCacheSuffix(t, cache.Suffix("uncached-admin"))
	pylonClient, err := pylon.NewPylon(logger, "")
	require.NoError(t, err)
	resolver := identity.NewResolver(logger, tracerProvider, cache.NoopCache,
		"", "", nil, nil, orgRepo.New(instance.conn), userRepo.New(instance.conn), pylonClient,
		posthog.New(ctx, logger, "test-posthog-key", "test-posthog-host", ""), nil, suffix)
	manager := sessions.NewManager(logger, tracerProvider, instance.conn, redisClient, suffix, nil, billing.NewStubClient(logger, tracerProvider), resolver)

	session := sessions.Session{
		SessionID:            "uncached-admin-session",
		UserID:               userInfo.UserID,
		ActiveOrganizationID: userInfo.Organizations[0].ID,
	}
	require.NoError(t, manager.StoreSession(ctx, session))

	authenticated, err := manager.Authenticate(ctx, session.SessionID)
	require.NoError(t, err)
	authCtx, ok := contextvalues.GetAuthContext(authenticated)
	require.True(t, ok)
	require.True(t, authCtx.IsAdmin, "admin status comes from the same user-info read as membership")
	require.Equal(t, userInfo.Email, *authCtx.Email)

	_, hit, err := resolver.GetUserInfo(ctx, userInfo.UserID)
	require.NoError(t, err)
	require.False(t, hit, "the cache stores no user info")
}
