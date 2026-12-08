package chatsessions

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type authorityTestClock struct {
	mu    sync.Mutex
	value time.Time
}

func (c *authorityTestClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.value }
func (c *authorityTestClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value = c.value.Add(d)
}
func newAuthorityTestClock() *authorityTestClock {
	return &authorityTestClock{value: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func TestAuthorityCacheExactDeadlineDoesNotSlide(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(4)
	cache.now = clock.now
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		reads.Add(1)
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	key := authorityKey{organizationID: "org-test"}
	start := clock.now()
	verdict, err := cache.get(t.Context(), key)
	require.NoError(t, err)
	require.True(t, verdict.allowed)
	require.Equal(t, start.Add(10*time.Second), verdict.validUntil)
	clock.advance(9 * time.Second)
	verdict, err = cache.get(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, start.Add(10*time.Second), verdict.validUntil)
	require.EqualValues(t, 1, reads.Load())
	clock.advance(time.Second)
	_, err = cache.get(t.Context(), key)
	require.NoError(t, err)
	require.EqualValues(t, 2, reads.Load())
}

// The clock callback pauses the hit's freshness check while the cache mutex
// is held, without sleeping for the TTL.
func TestAuthorityCacheHitExpiresWhileMutexHeld(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(1)
	key := authorityKey{organizationID: "org-test"}
	cache.entries.Add(key, authorityVerdict{allowed: true, validUntil: clock.now().Add(10 * time.Second)})

	checking := make(chan bool, 1)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var paused atomic.Bool
	cache.now = func() time.Time {
		if paused.CompareAndSwap(false, true) {
			// Never wait for this mutex from its own callback. TryLock also
			// catches moving the timestamp sample ahead of mutex acquisition.
			unlocked := cache.mu.TryLock()
			if unlocked {
				cache.mu.Unlock()
			}
			checking <- !unlocked
			<-release
		}
		return clock.now()
	}
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		reads.Add(1)
		return authorityObservation{allowed: false, observedAt: clock.now()}, nil
	}
	type result struct {
		verdict authorityVerdict
		err     error
	}
	finished := make(chan result, 1)
	go func() {
		verdict, err := cache.get(t.Context(), key)
		finished <- result{verdict, err}
	}()

	select {
	case held := <-checking:
		clock.advance(10 * time.Second)
		unblock()
		require.True(t, held, "cache hit must sample freshness after acquiring its mutex")
	case <-time.After(time.Second):
		t.Fatal("cache hit did not reach its freshness check")
	}
	select {
	case got := <-finished:
		require.NoError(t, got.err)
		require.False(t, got.verdict.allowed, "expired allow must be refreshed to the new denial")
		require.EqualValues(t, 1, reads.Load())
	case <-time.After(time.Second):
		t.Fatal("cache hit did not refresh after expiry")
	}
}

func TestAuthorityCachePublishedFlightExpiresBeforeConsumption(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(1)
	key := authorityKey{organizationID: "org-test"}
	// Model a completed flight selected by a waiter, with no cache entry
	// to hide the flight-consumption path behind a cache hit.
	flight := &authorityFlight{
		done:    make(chan struct{}),
		ctx:     t.Context(),
		verdict: authorityVerdict{allowed: true, validUntil: clock.now().Add(10 * time.Second)},
	}
	close(flight.done)
	cache.flights[key] = flight
	checking := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	signalCheck := sync.OnceFunc(func() { close(checking) })
	cache.now = func() time.Time {
		signalCheck()
		<-release
		return clock.now()
	}
	type result struct {
		verdict authorityVerdict
		err     error
	}
	finished := make(chan result, 1)
	go func() {
		verdict, err := cache.get(t.Context(), key)
		finished <- result{verdict, err}
	}()

	select {
	case <-checking:
		// Publication was fresh, but this consumer resumes at the exact
		// deadline. Publication-time validation alone is insufficient.
		clock.advance(10 * time.Second)
		unblock()
	case got := <-finished:
		t.Fatalf("published flight returned without checking freshness: %+v", got)
	case <-time.After(time.Second):
		t.Fatal("published-flight consumer did not reach its freshness check")
	}
	select {
	case got := <-finished:
		require.ErrorIs(t, got.err, errAuthorityUnavailable)
		require.False(t, got.verdict.allowed, "delayed consumer must not receive the published allow")
	case <-time.After(time.Second):
		t.Fatal("published-flight consumer did not finish")
	}
}

func TestAuthorityCacheDenialRecheckedAfterTTL(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(4)
	cache.now = clock.now
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		return authorityObservation{allowed: reads.Add(1) > 1, observedAt: clock.now()}, nil
	}
	key := authorityKey{organizationID: "org-test"}
	for range 2 {
		verdict, err := cache.get(t.Context(), key)
		require.NoError(t, err)
		require.False(t, verdict.allowed)
	}
	require.EqualValues(t, 1, reads.Load())
	clock.advance(10 * time.Second)
	verdict, err := cache.get(t.Context(), key)
	require.NoError(t, err)
	require.True(t, verdict.allowed)
	require.EqualValues(t, 2, reads.Load())
}

func TestAuthorityCacheKeyExpiryShortensTTL(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	expiry := clock.now().Add(3 * time.Second)
	cache := newAuthorityCache(4)
	cache.now = clock.now
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		reads.Add(1)
		return authorityObservation{allowed: clock.now().Before(expiry), observedAt: clock.now(), expiresAt: expiry}, nil
	}
	key := authorityKey{organizationID: "org-test", hasAPIKey: true, apiKeyID: uuid.New()}
	verdict, err := cache.get(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, expiry, verdict.validUntil)
	clock.advance(3 * time.Second)
	verdict, err = cache.get(t.Context(), key)
	require.NoError(t, err)
	require.False(t, verdict.allowed)
	require.EqualValues(t, 2, reads.Load())
}

func TestAuthorityCacheLoadTimeConsumesTTL(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	start := clock.now()
	cache := newAuthorityCache(4)
	cache.now = clock.now
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		clock.advance(4 * time.Second)
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	verdict, err := cache.get(t.Context(), authorityKey{})
	require.NoError(t, err)
	require.Equal(t, start.Add(10*time.Second), verdict.validUntil)
}

func TestAuthorityCacheErrorsAreNotCached(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(4)
	cache.now = clock.now
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		if reads.Add(1) == 1 {
			return authorityObservation{}, errors.New("reader unavailable")
		}
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	_, err := cache.get(t.Context(), authorityKey{})
	require.Error(t, err)
	verdict, err := cache.get(t.Context(), authorityKey{})
	require.NoError(t, err)
	require.True(t, verdict.allowed)
	require.EqualValues(t, 2, reads.Load())
}

func TestAuthorityCacheStaleResultNotPublished(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(4)
	cache.now = clock.now
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		observed := clock.now()
		if reads.Add(1) == 1 {
			clock.advance(10 * time.Second)
		}
		return authorityObservation{allowed: true, observedAt: observed}, nil
	}
	_, err := cache.get(t.Context(), authorityKey{})
	require.Error(t, err)
	verdict, err := cache.get(t.Context(), authorityKey{})
	require.NoError(t, err)
	require.True(t, verdict.allowed)
	require.EqualValues(t, 2, reads.Load())
}

func TestAuthorityCacheCoalescesWithoutInheritingWaiterCancellation(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(4)
	cache.now = clock.now
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	defer close(release)
	var reads atomic.Int64
	cache.load = func(ctx context.Context, _ authorityKey) (authorityObservation, error) {
		reads.Add(1)
		started <- ctx
		<-release
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan error, 1)
	go func() { _, err := cache.get(ctx, authorityKey{}); first <- err }()
	var loaderCtx context.Context
	select {
	case loaderCtx = <-started:
	case <-time.After(time.Second):
		t.Fatal("loader did not start")
	}
	cancel()
	select {
	case err := <-first:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("canceled waiter blocked")
	}
	require.NoError(t, loaderCtx.Err(), "waiter cancellation must not cancel shared reader")
	// A second canceled waiter must join rather than start another reader.
	secondCtx, secondCancel := context.WithCancel(t.Context())
	second := make(chan error, 1)
	go func() { _, err := cache.get(secondCtx, authorityKey{}); second <- err }()
	secondCancel()
	select {
	case err := <-second:
		require.Error(t, err)
	case <-time.After(time.Second):
		t.Fatal("second waiter blocked")
	}
	require.EqualValues(t, 1, reads.Load())
}

func TestAuthorityCacheConcurrentWaitersShareReader(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(4)
	cache.now = clock.now
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		reads.Add(1)
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 32 {
		wg.Go(func() {
			verdict, err := cache.get(t.Context(), authorityKey{})
			if err == nil && !verdict.allowed {
				err = errors.New("unexpected denial")
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, reads.Load())
}

func TestAuthorityCacheTimeoutRetainsSlotUntilReaderReturns(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(1)
	cache.now = clock.now
	cache.timeout = 20 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	started := make(chan context.Context, 1)
	var reads atomic.Int64
	cache.load = func(ctx context.Context, _ authorityKey) (authorityObservation, error) {
		reads.Add(1)
		started <- ctx
		<-release // Deliberately model a reader that ignores cancellation.
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	_, err := cache.get(t.Context(), authorityKey{organizationID: "first"})
	require.Error(t, err)
	loaderCtx := <-started
	require.Eventually(t, func() bool { return loaderCtx.Err() != nil }, time.Second, time.Millisecond)
	_, err = cache.get(t.Context(), authorityKey{organizationID: "second"})
	require.Error(t, err, "timed-out reader still owns the only load slot")
	require.EqualValues(t, 1, reads.Load())
	cache.mu.Lock()
	entries, flights := cache.entries.Len(), len(cache.flights)
	cache.mu.Unlock()
	require.Zero(t, entries)
	require.Equal(t, 1, flights, "timed-out reader retains its resource slot")
}

func TestAuthorityCacheKeysAndInstancesAreIsolated(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	var reads atomic.Int64
	load := func(context.Context, authorityKey) (authorityObservation, error) {
		reads.Add(1)
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	project, keyID := uuid.New(), uuid.New()
	keys := []authorityKey{
		{organizationID: "one", projectID: project},
		{organizationID: "two", projectID: project},
		{organizationID: "one", projectID: uuid.New()},
		{organizationID: "one", projectID: project, hasAPIKey: true},
		{organizationID: "one", projectID: project, hasAPIKey: true, apiKeyID: keyID},
		{organizationID: "one", projectID: project, hasAPIKey: true, apiKeyID: uuid.New()},
	}
	for range 2 {
		cache := newAuthorityCache(4)
		cache.now, cache.load = clock.now, load
		for range 2 {
			for _, key := range keys {
				_, err := cache.get(t.Context(), key)
				require.NoError(t, err)
			}
		}
	}
	require.EqualValues(t, 12, reads.Load())
}

func TestAuthorityCacheEntryCountIsBounded(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(4)
	cache.now = clock.now
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		reads.Add(1)
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	for i := range authorityMaxEntries + 1 {
		_, err := cache.get(t.Context(), authorityKey{organizationID: fmt.Sprintf("org-%d", i)})
		require.NoError(t, err)
	}
	cache.mu.Lock()
	entries, flights := cache.entries.Len(), len(cache.flights)
	cache.mu.Unlock()
	require.Equal(t, authorityMaxEntries, entries)
	require.Zero(t, flights)
	before := reads.Load()
	for i := range authorityMaxEntries + 1 {
		_, err := cache.get(t.Context(), authorityKey{organizationID: fmt.Sprintf("org-%d", i)})
		require.NoError(t, err)
	}
	require.Greater(t, reads.Load(), before, "at least one observation must have been evicted")
}

func TestAuthorityCacheLateTimedOutResultIsDiscarded(t *testing.T) {
	t.Parallel()
	clock := newAuthorityTestClock()
	cache := newAuthorityCache(1)
	cache.now = clock.now
	cache.timeout = 20 * time.Millisecond
	release := make(chan struct{})
	var reads atomic.Int64
	cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
		if reads.Add(1) == 1 {
			<-release
		}
		return authorityObservation{allowed: true, observedAt: clock.now()}, nil
	}
	key := authorityKey{organizationID: "timed-out"}
	_, err := cache.get(t.Context(), key)
	close(release)
	require.Error(t, err)
	// Successful admission of another key proves the old reader released its slot.
	require.Eventually(t, func() bool {
		_, err := cache.get(t.Context(), authorityKey{organizationID: "probe"})
		return err == nil
	}, time.Second, time.Millisecond)
	before := reads.Load()
	verdict, err := cache.get(t.Context(), key)
	require.NoError(t, err)
	require.True(t, verdict.allowed)
	require.Equal(t, before+1, reads.Load(), "late success must not populate the cache")
	cache.mu.Lock()
	entries, flights := cache.entries.Len(), len(cache.flights)
	cache.mu.Unlock()
	require.Equal(t, 2, entries)
	require.Zero(t, flights)
}
