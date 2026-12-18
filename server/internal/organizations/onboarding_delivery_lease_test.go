package organizations_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/email"
	emailrepo "github.com/speakeasy-api/gram/server/internal/email/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/resend"
	thirdpartyworkos "github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// claimTTLScale shrinks the first delivery claim's lifetime so a test can
// observe claim expiry against a real Redis without waiting for the
// production lifetime.
const claimTTLScale = 1000

// leaseTestCache wraps a Redis cache adapter. It records the lifetime of each
// delivery claim, stores the first claim with that lifetime divided by
// claimTTLScale and later claims unchanged, and can fail claim releases and
// completion markers.
type leaseTestCache struct {
	*cache.RedisCacheAdapter

	mu          sync.Mutex
	claimTTLs   []time.Duration
	failRelease bool
	missSwap    bool
	swapCalls   int

	// failSets is how many of the next Set calls fail.
	failSets int

	// setCalls counts every Set call, failed or not.
	setCalls int
}

func (c *leaseTestCache) SetIfAbsent(ctx context.Context, key string, value any, ttl time.Duration) (bool, error) {
	c.mu.Lock()
	stored := ttl
	if len(c.claimTTLs) == 0 {
		stored = ttl / claimTTLScale
	}
	c.claimTTLs = append(c.claimTTLs, ttl)
	c.mu.Unlock()
	ok, err := c.RedisCacheAdapter.SetIfAbsent(ctx, key, value, stored)
	if err != nil {
		return false, fmt.Errorf("test set if absent: %w", err)
	}
	return ok, nil
}

func (c *leaseTestCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	c.mu.Lock()
	c.setCalls++
	failSet := c.failSets > 0
	if failSet {
		c.failSets--
	}
	c.mu.Unlock()
	if failSet {
		return errors.New("test: redis write timeout")
	}
	if err := c.RedisCacheAdapter.Set(ctx, key, value, ttl); err != nil {
		return fmt.Errorf("test set: %w", err)
	}
	return nil
}

func (c *leaseTestCache) Delete(ctx context.Context, key string) error {
	if c.releaseFails() {
		return errors.New("test: redis delete timeout")
	}
	if err := c.RedisCacheAdapter.Delete(ctx, key); err != nil {
		return fmt.Errorf("test delete: %w", err)
	}
	return nil
}

func (c *leaseTestCache) CompareAndDelete(ctx context.Context, key string, expected any) (bool, error) {
	if c.releaseFails() {
		return false, errors.New("test: redis delete timeout")
	}
	deleted, err := c.RedisCacheAdapter.CompareAndDelete(ctx, key, expected)
	if err != nil {
		return false, fmt.Errorf("test compare and delete: %w", err)
	}
	return deleted, nil
}

func (c *leaseTestCache) CompareAndSwap(ctx context.Context, key string, expected, value any, ttl time.Duration) (bool, error) {
	c.mu.Lock()
	c.swapCalls++
	miss := c.missSwap
	c.mu.Unlock()
	if miss {
		return false, nil
	}
	swapped, err := c.RedisCacheAdapter.CompareAndSwap(ctx, key, expected, value, ttl)
	if err != nil {
		return false, fmt.Errorf("test compare and swap: %w", err)
	}
	return swapped, nil
}

func (c *leaseTestCache) releaseFails() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failRelease
}

func (c *leaseTestCache) maxClaimTTL() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var longest time.Duration
	for _, ttl := range c.claimTTLs {
		longest = max(longest, ttl)
	}
	return longest
}

// scriptedResendClient records every send and returns the next scripted
// result, blocking first when the script entry carries a gate.
type scriptedResendClient struct {
	mu     sync.Mutex
	sent   []resend.SendInput
	script []scriptedSend
}

type scriptedSend struct {
	// started is closed when the send begins.
	started chan struct{}

	// release blocks the send until it is closed.
	release chan struct{}

	// err is returned once the send is released.
	err error
}

func (c *scriptedResendClient) Send(_ context.Context, input resend.SendInput) error {
	c.mu.Lock()
	c.sent = append(c.sent, input)
	var step scriptedSend
	if len(c.script) > 0 {
		step = c.script[0]
		c.script = c.script[1:]
	}
	c.mu.Unlock()

	if step.started != nil {
		close(step.started)
	}
	if step.release != nil {
		<-step.release
	}
	return step.err
}

func (c *scriptedResendClient) Sent() []resend.SendInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]resend.SendInput(nil), c.sent...)
}

func newOnboardingServiceWithCache(t *testing.T, base *testInstance, cacheStore cache.Cache, sender resend.Client, policies ...email.Eligibility) *organizations.Service {
	t.Helper()

	logger := testenv.NewLogger(t)
	options := make([]email.Option, 0, len(policies))
	for _, policy := range policies {
		options = append(options, email.WithEligibility(policy))
	}
	emailService := email.NewResendService(logger, sender, nil, "platform@notifications.example.com", "platform@example.com", true, options...)
	return organizations.NewService(
		logger,
		testenv.NewTracerProvider(t),
		base.conn,
		cacheStore,
		base.sessionManager,
		base.orgs,
		stubUserProvisioner{},
		enabledFeatures(),
		nil,
		authz.NewEngine(logger, base.conn, authztest.ChallengeLoggingAlwaysDisabled, thirdpartyworkos.NewStubClient()),
		emailService,
		&fakeTrialNotifier{},
		productfeatures.SeedEnterpriseTrialBundleTx,
		nil,
		nil,
		"http://localhost:5173",
		testOrgHosts(t),
		audit.NewLogger(),
		nil,
	)
}

func newLeaseTestCache(t *testing.T) *leaseTestCache {
	t.Helper()

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	return &leaseTestCache{RedisCacheAdapter: cache.NewRedisCacheAdapter(redisClient)}
}

// An onboarding email claim whose owner never completes it (the process stops
// after claiming, or the release after a failed send fails) expires with a
// short lease, after which a retry delivers the email.
func TestService_SendEnterpriseAdminOnboardingEmail_AbandonedClaimRecoversAfterLease(t *testing.T) {
	t.Parallel()

	ctx, base := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	leaseCache := newLeaseTestCache(t)
	leaseCache.failRelease = true
	sender := &scriptedResendClient{script: []scriptedSend{{started: nil, release: nil, err: errors.New("temporary delivery failure")}}}
	svc := newOnboardingServiceWithCache(t, base, leaseCache, sender)
	recipient := fmt.Sprintf("abandoned-claim-%s@example.com", uuid.NewString())

	first, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.Nil(t, first)
	requireOopsCode(t, err, oops.CodeUnexpected)
	require.LessOrEqual(t, leaseCache.maxClaimTTL(), 5*time.Minute, "a delivery claim must be a short lease")

	leaseCache.mu.Lock()
	leaseCache.failRelease = false
	leaseCache.mu.Unlock()

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		res, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{recipient},
		})
		if !assert.NoError(c, err) {
			return
		}
		assert.Equal(c, 1, res.SentCount)
	}, 3*time.Second, 20*time.Millisecond)
	require.Len(t, sender.Sent(), 2)
}

// A request whose lease expired while its send was in flight does not release
// the lease another request holds for the same recipient.
func TestService_SendEnterpriseAdminOnboardingEmail_ExpiredOwnerDoesNotReleaseNewLease(t *testing.T) {
	t.Parallel()

	ctx, base := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	leaseCache := newLeaseTestCache(t)
	firstStarted, firstRelease := make(chan struct{}), make(chan struct{})
	secondStarted, secondRelease := make(chan struct{}), make(chan struct{})
	releaseFirst := sync.OnceFunc(func() { close(firstRelease) })
	releaseSecond := sync.OnceFunc(func() { close(secondRelease) })
	t.Cleanup(func() {
		releaseFirst()
		releaseSecond()
	})
	sender := &scriptedResendClient{script: []scriptedSend{
		{started: firstStarted, release: firstRelease, err: errors.New("temporary delivery failure")},
		{started: secondStarted, release: secondRelease, err: nil},
	}}
	svc := newOnboardingServiceWithCache(t, base, leaseCache, sender)
	recipient := fmt.Sprintf("expired-owner-%s@example.com", uuid.NewString())
	payload := &gen.SendEnterpriseAdminOnboardingEmailPayload{Recipients: []string{recipient}}

	firstErr := make(chan error, 1)
	go func() {
		_, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
		firstErr <- err
	}()
	select {
	case <-firstStarted:
	case err := <-firstErr:
		t.Fatalf("first request returned before reaching the sender: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("first send did not start")
	}

	secondErr := make(chan error, 1)
	go func() {
		// The first request's lease expires while its send is blocked, so a
		// second request claims the recipient and starts its own send.
		poll := time.NewTicker(10 * time.Millisecond)
		defer poll.Stop()
		for range poll.C {
			_, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
			var oopsErr *oops.ShareableError
			if errors.As(err, &oopsErr) && oopsErr.Code == oops.CodeConflict {
				continue
			}
			secondErr <- err
			return
		}
	}()
	select {
	case <-secondStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("second send did not start after the first lease expired")
	}

	// The first send fails after its lease expired. Its release must leave the
	// second request's full-length lease in place.
	releaseFirst()
	requireOopsCode(t, <-firstErr, oops.CodeUnexpected)

	overlap, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.Nil(t, overlap)
	requireOopsCode(t, err, oops.CodeConflict)

	releaseSecond()
	require.NoError(t, <-secondErr)
	require.Len(t, sender.Sent(), 2)
}

// A completion marker write that fails briefly after a delivered email is
// retried, so the marker suppresses a repeat request without a second send.
func TestService_SendEnterpriseAdminOnboardingEmail_RetriesCompletionMarkerWrite(t *testing.T) {
	t.Parallel()

	ctx, base := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	leaseCache := newLeaseTestCache(t)
	leaseCache.failSets = 2
	sender := &scriptedResendClient{script: nil}
	svc := newOnboardingServiceWithCache(t, base, leaseCache, sender)
	recipient := fmt.Sprintf("marker-retry-%s@example.com", uuid.NewString())
	payload := &gen.SendEnterpriseAdminOnboardingEmailPayload{Recipients: []string{recipient}}

	first, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Equal(t, 1, first.SentCount)

	leaseCache.mu.Lock()
	setCalls := leaseCache.setCalls
	leaseCache.mu.Unlock()
	require.Equal(t, 3, setCalls)

	cacheKey := "enterprise-admin-onboarding:sent:" + email.RecipientIdempotencyKey(recipient, "enterprise-admin-onboarding", authCtx.ActiveOrganizationID)
	var state string
	require.NoError(t, leaseCache.Get(ctx, cacheKey, &state))
	require.Equal(t, "sent", state)

	repeat, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Equal(t, 0, repeat.SentCount)
	require.Len(t, sender.Sent(), 1)
}

// When every completion marker write fails after a delivered email, the
// lease blocks repeats until it expires. A later retry sends with the same
// provider idempotency key, so the provider deduplicates it.
func TestService_SendEnterpriseAdminOnboardingEmail_PostSendCacheErrorRetriesWithSameIdempotencyKey(t *testing.T) {
	t.Parallel()

	ctx, base := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	leaseCache := newLeaseTestCache(t)
	leaseCache.failSets = 3
	sender := &scriptedResendClient{script: nil}
	svc := newOnboardingServiceWithCache(t, base, leaseCache, sender)
	recipient := fmt.Sprintf("post-send-cache-err-%s@example.com", uuid.NewString())
	payload := &gen.SendEnterpriseAdminOnboardingEmailPayload{Recipients: []string{recipient}}

	first, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Equal(t, 1, first.SentCount)
	require.Equal(t, 2*time.Minute, leaseCache.maxClaimTTL())

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		res, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
		if !assert.NoError(c, err) {
			return
		}
		assert.Equal(c, 1, res.SentCount)
	}, 3*time.Second, 20*time.Millisecond)

	got := sender.Sent()
	require.Len(t, got, 2)
	require.NotEmpty(t, got[0].IdempotencyKey)
	require.Equal(t, got[0].IdempotencyKey, got[1].IdempotencyKey)
}

// A claim value with no owner token does not block a recipient: a request
// replaces it with its own lease and delivers the email.
func TestService_SendEnterpriseAdminOnboardingEmail_ReplacesUnownedClaim(t *testing.T) {
	t.Parallel()

	ctx, base := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	leaseCache := newLeaseTestCache(t)
	sender := &scriptedResendClient{script: nil}
	svc := newOnboardingServiceWithCache(t, base, leaseCache, sender)
	recipient := fmt.Sprintf("unowned-claim-%s@example.com", uuid.NewString())

	cacheKey := "enterprise-admin-onboarding:sent:" + email.RecipientIdempotencyKey(recipient, "enterprise-admin-onboarding", authCtx.ActiveOrganizationID)
	require.NoError(t, leaseCache.RedisCacheAdapter.Set(ctx, cacheKey, "pending", 24*time.Hour))

	res, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.NoError(t, err)
	require.Equal(t, 1, res.SentCount)
	require.Len(t, sender.Sent(), 1)

	var state string
	require.NoError(t, leaseCache.Get(ctx, cacheKey, &state))
	require.Equal(t, "sent", state)
}

func TestService_SendEnterpriseAdminOnboardingEmail_SuppressedOccurrenceDoesNotReplay(t *testing.T) {
	t.Parallel()
	ctx, base := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	ac, ok := contextvalues.GetAuthContext(staffCtx)
	require.True(t, ok)
	leaseCache := newLeaseTestCache(t)
	sender := &scriptedResendClient{}
	svc := newOnboardingServiceWithCache(t, base, leaseCache, sender, email.NewDatabaseEligibility(base.conn))
	err := adminrepo.New(base.conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: ac.ActiveOrganizationID, Suppressed: true})
	require.NoError(t, err)
	payload := &gen.SendEnterpriseAdminOnboardingEmailPayload{Recipients: []string{"suppressed-onboarding@example.com"}}
	first, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Zero(t, first.SentCount)
	require.Empty(t, sender.Sent())
	err = adminrepo.New(base.conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: ac.ActiveOrganizationID, Suppressed: false})
	require.NoError(t, err)
	cacheKey := "enterprise-admin-onboarding:sent:" + email.RecipientIdempotencyKey(payload.Recipients[0], "enterprise-admin-onboarding", ac.ActiveOrganizationID)
	require.NoError(t, leaseCache.RedisCacheAdapter.Delete(ctx, cacheKey))
	retry, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Zero(t, retry.SentCount)
	require.Empty(t, sender.Sent(), "the same suppressed occurrence stays retired after Redis eviction")
	require.NoError(t, orgrepo.New(base.conn).ExpireOnboardingEmailOccurrencesFixture(ctx, pgtype.Text{String: ac.ActiveOrganizationID, Valid: true}))
	fresh, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Equal(t, 1, fresh.SentCount, "a new operation is allowed after 24 hours")
	require.Len(t, sender.Sent(), 1)
}

func TestService_SendEnterpriseAdminOnboardingEmail_RetryIdentitySurvivesRedisEviction(t *testing.T) {
	t.Parallel()
	ctx, base := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	ac, ok := contextvalues.GetAuthContext(staffCtx)
	require.True(t, ok)
	leaseCache := newLeaseTestCache(t)
	sender := &scriptedResendClient{script: []scriptedSend{{err: errors.New("uncertain delivery")}}}
	svc := newOnboardingServiceWithCache(t, base, leaseCache, sender)
	recipient := "durable-retry@example.com"
	payload := &gen.SendEnterpriseAdminOnboardingEmailPayload{Recipients: []string{recipient}}
	_, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.Error(t, err)
	cacheKey := "enterprise-admin-onboarding:sent:" + email.RecipientIdempotencyKey(recipient, "enterprise-admin-onboarding", ac.ActiveOrganizationID)
	require.NoError(t, leaseCache.RedisCacheAdapter.Delete(ctx, cacheKey))
	retry, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Equal(t, 1, retry.SentCount)
	sends := sender.Sent()
	require.Len(t, sends, 2)
	require.Equal(t, sends[0].IdempotencyKey, sends[1].IdempotencyKey)
	require.Equal(t, email.RecipientIdempotencyKey(recipient, "enterprise-admin-onboarding", ac.ActiveOrganizationID), sends[0].IdempotencyKey, "first durable window preserves the legacy rollout retry identity")
	require.NoError(t, orgrepo.New(base.conn).ExpireOnboardingEmailOccurrencesFixture(ctx, pgtype.Text{String: ac.ActiveOrganizationID, Valid: true}))
	require.NoError(t, leaseCache.RedisCacheAdapter.Delete(ctx, cacheKey))
	_, err = svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	sends = sender.Sent()
	require.Len(t, sends, 3)
	require.NotEqual(t, sends[1].IdempotencyKey, sends[2].IdempotencyKey)
}

func TestService_SendEnterpriseAdminOnboardingEmail_SuppressedCASMissStillRetiresDurably(t *testing.T) {
	t.Parallel()
	ctx, base := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	ac, ok := contextvalues.GetAuthContext(staffCtx)
	require.True(t, ok)
	leaseCache := newLeaseTestCache(t)
	leaseCache.missSwap = true
	sender := &scriptedResendClient{script: []scriptedSend{{err: email.ErrSuppressed}}}
	svc := newOnboardingServiceWithCache(t, base, leaseCache, sender)
	payload := &gen.SendEnterpriseAdminOnboardingEmailPayload{Recipients: []string{"cas-miss@example.com"}}
	result, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Zero(t, result.SentCount)
	require.Equal(t, 1, leaseCache.swapCalls)
	cacheKey := "enterprise-admin-onboarding:sent:" + email.RecipientIdempotencyKey(payload.Recipients[0], "enterprise-admin-onboarding", ac.ActiveOrganizationID)
	require.NoError(t, leaseCache.RedisCacheAdapter.Delete(ctx, cacheKey))
	result, err = svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Zero(t, result.SentCount)
	require.Len(t, sender.Sent(), 1, "durable retirement survives failed cache CAS")
}

func TestService_SendEnterpriseAdminOnboardingEmail_HonorsLegacyTerminalMarkers(t *testing.T) {
	t.Parallel()

	for _, marker := range []string{"sent", "suppressed"} {
		t.Run(marker, func(t *testing.T) {
			t.Parallel()
			ctx, base := newTestOrganizationsServiceWithEmail(t)
			staffCtx := platformAdminContext(t, ctx)
			ac, ok := contextvalues.GetAuthContext(staffCtx)
			require.True(t, ok)
			leaseCache := newLeaseTestCache(t)
			sender := &scriptedResendClient{}
			svc := newOnboardingServiceWithCache(t, base, leaseCache, sender)
			// Parallel subtests share Redis even though each clones its database.
			recipient := fmt.Sprintf("legacy-marker-%s-%s@example.com", marker, uuid.NewString())
			recipientKey := email.RecipientIdempotencyKey(recipient, "enterprise-admin-onboarding", ac.ActiveOrganizationID)
			cacheKey := "enterprise-admin-onboarding:sent:" + recipientKey
			require.NoError(t, leaseCache.RedisCacheAdapter.Set(ctx, cacheKey, marker, 24*time.Hour))
			payload := &gen.SendEnterpriseAdminOnboardingEmailPayload{Recipients: []string{recipient}}
			result, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
			require.NoError(t, err)
			require.Zero(t, result.SentCount)
			require.Empty(t, sender.Sent())
			_, err = orgrepo.New(base.conn).GetRecentOnboardingEmailOccurrence(ctx, orgrepo.GetRecentOnboardingEmailOccurrenceParams{
				OrganizationID: pgtype.Text{String: ac.ActiveOrganizationID, Valid: true}, EventPrefix: "enterprise-admin-onboarding:" + recipientKey + ":",
			})
			require.ErrorIs(t, err, pgx.ErrNoRows, "a skipped legacy operation must not start another 24-hour window")
			// Model expiry of the legacy marker, leaving the new operation independent.
			require.NoError(t, leaseCache.RedisCacheAdapter.Delete(ctx, cacheKey))
			result, err = svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
			require.NoError(t, err)
			require.Equal(t, 1, result.SentCount)
		})
	}
}

func TestService_SendEnterpriseAdminOnboardingEmail_ReleaseWhileAllocatingStaysSuppressed(t *testing.T) {
	t.Parallel()
	baseCtx, base := newTestOrganizationsServiceWithEmail(t)
	ctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
	defer cancel()
	staffCtx := platformAdminContext(t, ctx)
	ac, ok := contextvalues.GetAuthContext(staffCtx)
	require.True(t, ok)
	require.NoError(t, adminrepo.New(base.conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: ac.ActiveOrganizationID, Suppressed: true}))
	// Give this service a single connection so the blocked allocation has a known PID.
	config := base.conn.Config()
	config.MaxConns = 1
	config.MinConns = 0
	serviceDB, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer serviceDB.Close()
	connection, err := serviceDB.Acquire(ctx)
	require.NoError(t, err)
	pid := int32(connection.Conn().PgConn().PID())
	connection.Release()
	serviceBase := *base
	serviceBase.conn = serviceDB
	leaseCache := newLeaseTestCache(t)
	sender := &scriptedResendClient{}
	svc := newOnboardingServiceWithCache(t, &serviceBase, leaseCache, sender)
	writer := testenv.BeginTx(t, ctx, base.conn)
	require.NoError(t, adminrepo.New(writer).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: ac.ActiveOrganizationID, Suppressed: false}))
	payload := &gen.SendEnterpriseAdminOnboardingEmailPayload{Recipients: []string{"allocation-release@example.com"}}
	type outcome struct {
		result *gen.SendEnterpriseAdminOnboardingEmailResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
		done <- outcome{result, err}
	}()
	require.Eventually(t, func() bool {
		blocked, err := emailrepo.New(base.conn).IsEmailBackendBlockedFixture(ctx, pid)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, writer.Commit(ctx))
	first := <-done
	require.NoError(t, first.err)
	require.Zero(t, first.result.SentCount)
	retry, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, payload)
	require.NoError(t, err)
	require.Zero(t, retry.SentCount)
	require.Empty(t, sender.Sent())
}
