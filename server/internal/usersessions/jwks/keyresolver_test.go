package jwks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/singleflight"

	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// generousRate is used where rate limiting is not under test.
func generousRate() ratelimit.Rate {
	return ratelimit.PerMinute(1000)
}

func newTestKeyResolver(t *testing.T, server *keySetServer, rate ratelimit.Rate) (*KeyResolver, *MemoryCache) {
	t.Helper()

	cache := NewMemoryCache()
	kr, err := NewKeyResolver(resolverFor(t, server), cache, newTestLimiter(t, rate), nil, testenv.NewLogger(t))
	require.NoError(t, err)
	return kr, cache
}

// primeRotatable stores a fresh-but-not-recently-refreshed entry for source:
// the TTL has not lapsed (so ordinary resolution serves from cache) while the
// refresh cooldown has (so an unknown kid may charge the limiter and consult
// the upstream). This is the steady state a real rotation lands in.
func primeRotatable(t *testing.T, cache *MemoryCache, source Source, document []byte) {
	t.Helper()

	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), CacheState{
		Document:    document,
		ETag:        "",
		ExpiresAt:   time.Now().Add(time.Hour),
		RefreshedAt: time.Now().Add(-time.Hour),
		LastErrorAt: time.Time{},
		LastError:   "",
		Revision:    "",
	}))
}

func TestVerificationKey_ColdFetchThenCached(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, _ := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)

	key, err := kr.VerificationKey(t.Context(), source, "a")
	require.NoError(t, err)
	require.Equal(t, "a", key.KeyID)
	require.Equal(t, 1, server.Fetches())

	key, err = kr.VerificationKey(t.Context(), source, "a")
	require.NoError(t, err)
	require.Equal(t, "a", key.KeyID)
	require.Equal(t, 1, server.Fetches(), "second lookup is served from cache")
}

func TestVerificationKey_UnknownKidAfterFreshFetchIsTerminal(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, _ := newTestKeyResolver(t, server, generousRate())

	_, err := kr.VerificationKey(t.Context(), remoteSourceFor(t, server), "missing")
	require.ErrorIs(t, err, ErrKeyNotFound)
	require.Equal(t, 1, server.Fetches(), "a resolution that just fetched must not fetch again for its own unknown kid")
}

func TestVerificationKey_RotationForcesRefresh(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "rotated")))
	kr, cache := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)
	primeRotatable(t, cache, source, keySetJSON(t, testKey(t, "old")))

	key, err := kr.VerificationKey(t.Context(), source, "rotated")
	require.NoError(t, err)
	require.Equal(t, "rotated", key.KeyID)
	require.Equal(t, 1, server.Fetches(), "the fresh TTL is bypassed for exactly one forced refresh")
}

func TestVerificationKey_NegativeCacheAfterRefresh(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, _ := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)

	// The cold fetch consults the upstream and stamps RefreshedAt.
	_, err := kr.VerificationKey(t.Context(), source, "a")
	require.NoError(t, err)

	// Probes with fabricated kids inside the cooldown answer from the
	// just-confirmed set: no fetch, no limiter spend.
	for _, kid := range []string{"probe-1", "probe-2", "probe-3"} {
		_, err = kr.VerificationKey(t.Context(), source, kid)
		require.ErrorIs(t, err, ErrKeyNotFound)
	}
	require.Equal(t, 1, server.Fetches())
}

func TestVerificationKey_RefreshRateLimited(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "b")))
	kr, cache := newTestKeyResolver(t, server, ratelimit.PerMinute(1))
	source := remoteSourceFor(t, server)
	primeRotatable(t, cache, source, keySetJSON(t, testKey(t, "a")))

	// The single budgeted refresh serves a real rotation.
	key, err := kr.VerificationKey(t.Context(), source, "b")
	require.NoError(t, err)
	require.Equal(t, "b", key.KeyID)

	// Age the entry past the cooldown again; the bucket is now empty, so the
	// next unknown kid is refused without a fetch.
	server.SetBody(keySetJSON(t, testKey(t, "c")))
	primeRotatable(t, cache, source, keySetJSON(t, testKey(t, "b")))

	_, err = kr.VerificationKey(t.Context(), source, "c")
	require.ErrorIs(t, err, ErrRefreshRateLimited)
	require.Equal(t, 1, server.Fetches())
}

func TestVerificationKey_RowCacheKeysShareURIRefreshBudget(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "new")))
	kr, cache := newTestKeyResolver(t, server, ratelimit.PerMinute(1))
	base := remoteSourceFor(t, server)
	first := base.WithCacheKey("issuer-row-1|" + base.CacheKey())
	second := base.WithCacheKey("issuer-row-2|" + base.CacheKey())
	primeRotatable(t, cache, first, keySetJSON(t, testKey(t, "old")))
	primeRotatable(t, cache, second, keySetJSON(t, testKey(t, "old")))

	_, err := kr.VerificationKey(t.Context(), first, "new")
	require.NoError(t, err)
	_, err = kr.VerificationKey(t.Context(), second, "missing")
	require.ErrorIs(t, err, ErrRefreshRateLimited)
	require.Equal(t, 1, server.Fetches())
}

// The scope budget bounds fetches across every source a scope names. Two
// never-seen sources in one scope with a budget of one: the first cold fetch
// spends it and the second is refused before any request leaves. A different
// scope naming the same second source is unaffected, and the source's cached
// entry is then shared back with the first scope, since the cache is keyed
// by URL and the scope plays no part in it.
func TestVerificationKey_FetchScopeBudget(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	cache := NewMemoryCache()
	kr, err := NewKeyResolver(
		resolverFor(t, server),
		cache,
		newTestLimiter(t, generousRate()),
		newTestLimiter(t, ratelimit.PerMinute(1)),
		testenv.NewLogger(t),
	)
	require.NoError(t, err)

	// Two sources on one host (the host serves the same set at any path),
	// so both are reachable and only the budget can refuse the second.
	sourceA := remoteSourceFor(t, server).WithFetchScope("tenant-1")
	sourceB, err := NewRemoteSource(server.server.URL + "/second.json")
	require.NoError(t, err)

	key, err := kr.VerificationKey(t.Context(), sourceA, "a")
	require.NoError(t, err)
	require.Equal(t, "a", key.KeyID)
	require.Equal(t, 1, server.Fetches())

	_, err = kr.VerificationKey(t.Context(), sourceB.WithFetchScope("tenant-1"), "a")
	require.ErrorIs(t, err, ErrFetchRateLimited)
	require.Equal(t, 1, server.Fetches(), "a scope out of budget must not reach the upstream")

	// A different scope has its own budget, so the same source resolves.
	_, err = kr.VerificationKey(t.Context(), sourceB.WithFetchScope("tenant-2"), "a")
	require.NoError(t, err)
	require.Equal(t, 2, server.Fetches())

	// The entry that fetch stored is keyed by URL, so the first scope now
	// reads it warm: no fetch, no charge, and no budget to be refused by.
	_, err = kr.VerificationKey(t.Context(), sourceB.WithFetchScope("tenant-1"), "a")
	require.NoError(t, err)
	for range 3 {
		_, err = kr.VerificationKey(t.Context(), sourceA, "a")
		require.NoError(t, err)
	}
	require.Equal(t, 2, server.Fetches())
}

// A stored document that no longer passes screening is refetched, and that
// refetch is charged to the scope like any other upstream request: the charge
// follows the request, not the cache condition that caused it.
func TestVerificationKey_FetchScopeBudgetCoversRescreenFailure(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	cache := NewMemoryCache()
	kr, err := NewKeyResolver(
		resolverFor(t, server),
		cache,
		newTestLimiter(t, generousRate()),
		newTestLimiter(t, ratelimit.PerMinute(1)),
		testenv.NewLogger(t),
	)
	require.NoError(t, err)

	// Spend the scope's budget on an unrelated cold fetch.
	other, err := NewRemoteSource(server.server.URL + "/other.json")
	require.NoError(t, err)
	_, err = kr.VerificationKey(t.Context(), other.WithFetchScope("tenant-3"), "a")
	require.NoError(t, err)
	require.Equal(t, 1, server.Fetches())

	// A fresh-looking entry whose document is unusable: the resolver must
	// consult the upstream, and the scope has nothing left to pay for it.
	source := remoteSourceFor(t, server).WithFetchScope("tenant-3")
	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), CacheState{
		Document:    []byte(`{"keys":`),
		ETag:        "",
		ExpiresAt:   time.Now().Add(time.Hour),
		RefreshedAt: time.Now(),
		LastErrorAt: time.Time{},
		LastError:   "",
		Revision:    "",
	}))
	_, err = kr.VerificationKey(t.Context(), source, "a")
	require.ErrorIs(t, err, ErrFetchRateLimited)
	require.Equal(t, 1, server.Fetches(), "an uncharged refetch would be a budget bypass")
}

// A forced refresh the scope's budget refuses never reached the origin, so
// it must not stamp the refresh cooldown: the source's stored state stays
// exactly as it was, and a legitimate refresh a moment later (once the scope
// has budget again) is not suppressed for the whole window.
func TestVerificationKey_ScopeDenialDoesNotStampCooldown(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a"), testKey(t, "b")))
	cache := NewMemoryCache()
	kr, err := NewKeyResolver(
		resolverFor(t, server),
		cache,
		newTestLimiter(t, generousRate()),
		newTestLimiter(t, ratelimit.PerMinute(1)),
		testenv.NewLogger(t),
	)
	require.NoError(t, err)

	// Spend the scope's budget on an unrelated cold fetch.
	other, err := NewRemoteSource(server.server.URL + "/other.json")
	require.NoError(t, err)
	_, err = kr.VerificationKey(t.Context(), other.WithFetchScope("tenant-6"), "a")
	require.NoError(t, err)

	source := remoteSourceFor(t, server).WithFetchScope("tenant-6")
	primeRotatable(t, cache, source, keySetJSON(t, testKey(t, "a")))
	before, err := cache.Get(t.Context(), source.CacheKey())
	require.NoError(t, err)

	_, err = kr.VerificationKey(t.Context(), source, "b")
	require.ErrorIs(t, err, ErrFetchRateLimited)

	after, err := cache.Get(t.Context(), source.CacheKey())
	require.NoError(t, err)
	require.Equal(t, before.RefreshedAt, after.RefreshedAt, "a denial at admission is not a consult and must not enter the cooldown")
	require.Equal(t, before.Document, after.Document)
}

// A forced refresh the source's own budget refuses costs the scope nothing:
// unknown-kid probes against an exhausted source must not drain the budget
// that source's neighbours share. Proven by spending the source's budget,
// probing it again, and then showing the scope still has the token a
// neighbouring cold fetch needs.
func TestVerificationKey_RefusedRefreshDoesNotChargeScope(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a"), testKey(t, "b")))
	cache := NewMemoryCache()
	kr, err := NewKeyResolver(
		resolverFor(t, server),
		cache,
		newTestLimiter(t, ratelimit.PerMinute(1)),
		newTestLimiter(t, ratelimit.PerMinute(2)),
		testenv.NewLogger(t),
	)
	require.NoError(t, err)

	// One forced refresh spends the source's whole budget and one of the
	// scope's two tokens.
	probed := remoteSourceFor(t, server).WithFetchScope("tenant-4")
	primeRotatable(t, cache, probed, keySetJSON(t, testKey(t, "a")))
	_, err = kr.VerificationKey(t.Context(), probed, "b")
	require.NoError(t, err)
	require.Equal(t, 1, server.Fetches())

	// Age it past the cooldown and probe an unknown kid again: the source's
	// budget refuses before any request is issued.
	primeRotatable(t, cache, probed, keySetJSON(t, testKey(t, "a")))
	_, err = kr.VerificationKey(t.Context(), probed, "c")
	require.ErrorIs(t, err, ErrRefreshRateLimited)
	require.Equal(t, 1, server.Fetches())

	// The scope's second token must still be there for a neighbour's cold
	// fetch. Had the refused refresh charged the scope, this would be
	// ErrFetchRateLimited.
	neighbour, err := NewRemoteSource(server.server.URL + "/neighbour.json")
	require.NoError(t, err)
	_, err = kr.VerificationKey(t.Context(), neighbour.WithFetchScope("tenant-4"), "a")
	require.NoError(t, err, "a refused refresh must not have spent the scope's remaining token")
	require.Equal(t, 2, server.Fetches())
}

// The scope budget is charged on the forced unknown-kid refresh as well as
// on cold fetches, and before the per-source refresh budget, so a scope that
// has spent its budget on one source cannot force a refresh of another.
func TestVerificationKey_FetchScopeBudgetCoversRefresh(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a"), testKey(t, "b")))
	cache := NewMemoryCache()
	kr, err := NewKeyResolver(
		resolverFor(t, server),
		cache,
		newTestLimiter(t, generousRate()),
		newTestLimiter(t, ratelimit.PerMinute(1)),
		testenv.NewLogger(t),
	)
	require.NoError(t, err)

	// One cold fetch spends the scope's whole budget.
	cold := remoteSourceFor(t, server).WithFetchScope("tenant-2")
	_, err = kr.VerificationKey(t.Context(), cold, "a")
	require.NoError(t, err)
	require.Equal(t, 1, server.Fetches())

	// A second source on the same host, primed so only a forced refresh
	// could learn its new kid, is refused before the upstream is asked.
	rotating, err := NewRemoteSource(server.server.URL + "/rotating.json")
	require.NoError(t, err)
	rotating = rotating.WithFetchScope("tenant-2")
	primeRotatable(t, cache, rotating, keySetJSON(t, testKey(t, "a")))

	_, err = kr.VerificationKey(t.Context(), rotating, "b")
	require.ErrorIs(t, err, ErrFetchRateLimited)
	require.Equal(t, 1, server.Fetches(), "the refused refresh must not reach the upstream")
}

func TestVerificationKey_FailedConsultEntersCooldown(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, cache := newTestKeyResolver(t, server, ratelimit.PerMinute(1))
	source := remoteSourceFor(t, server)
	primeRotatable(t, cache, source, keySetJSON(t, testKey(t, "a")))
	server.SetStatus(500)

	// The first probe charges the limiter and consults the failing origin.
	_, err := kr.VerificationKey(t.Context(), source, "unknown")
	require.ErrorContains(t, err, "status 500")
	require.Equal(t, 1, server.Fetches())

	// Follow-up probes inside the cooldown answer from the stored set with
	// no fetch and no limiter spend: with a burst-1 bucket already empty,
	// reaching the limiter would surface ErrRefreshRateLimited instead.
	_, err = kr.VerificationKey(t.Context(), source, "unknown")
	require.ErrorIs(t, err, ErrKeyNotFound)
	require.Equal(t, 1, server.Fetches(), "a failed consult negative-caches like a successful one")
}

func TestVerificationKey_ExpiredCacheFailureUsesBoundedRetryCooldown(t *testing.T) {
	t.Parallel()
	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, cache := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)
	lastSuccess := time.Now().Add(-time.Hour)
	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), CacheState{
		Document: keySetJSON(t, testKey(t, "a")), ETag: "", ExpiresAt: time.Now().Add(-time.Minute),
		RefreshedAt: lastSuccess, LastErrorAt: time.Time{}, LastError: "", Revision: "",
	}))
	server.SetStatus(503)
	_, err := kr.VerificationKey(t.Context(), source, "a")
	require.ErrorIs(t, err, ErrKeySetUnavailable)
	require.Equal(t, 1, server.Fetches())
	stored, err := cache.Get(t.Context(), source.CacheKey())
	require.NoError(t, err)
	require.Equal(t, lastSuccess, stored.RefreshedAt)
	require.WithinDuration(t, time.Now(), stored.LastErrorAt, time.Minute)
	require.Equal(t, "JWKS endpoint temporarily unavailable (HTTP 503)", stored.LastError)

	_, err = kr.VerificationKey(t.Context(), source, "a")
	require.ErrorIs(t, err, ErrKeySetUnavailable)
	require.Equal(t, 1, server.Fetches(), "the failed refresh is not repeated during the cooldown")

	stored.LastErrorAt = time.Now().Add(-refreshCooldown - time.Second)
	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), stored))
	server.SetStatus(0)
	_, err = kr.VerificationKey(t.Context(), source, "a")
	require.NoError(t, err)
	require.Equal(t, 2, server.Fetches())
	stored, err = cache.Get(t.Context(), source.CacheKey())
	require.NoError(t, err)
	require.Empty(t, stored.LastError)
	require.True(t, stored.LastErrorAt.IsZero())
}

func TestVerificationKey_RefreshNamespacesHaveSeparateBudgets(t *testing.T) {
	t.Parallel()
	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, cache := newTestKeyResolver(t, server, ratelimit.PerMinute(1))
	firstIssuer := remoteSourceFor(t, server).WithCacheKey("issuer-1").WithRefreshNamespace("idjag:trusted-issuer-1")
	secondIssuer := remoteSourceFor(t, server).WithCacheKey("issuer-2").WithRefreshNamespace("idjag:trusted-issuer-2")
	document := keySetJSON(t, testKey(t, "a"))
	primeRotatable(t, cache, firstIssuer, document)
	primeRotatable(t, cache, secondIssuer, document)
	_, err := kr.VerificationKey(t.Context(), firstIssuer, "unknown")
	require.ErrorIs(t, err, ErrKeyNotFound)
	_, err = kr.VerificationKey(t.Context(), secondIssuer, "unknown")
	require.ErrorIs(t, err, ErrKeyNotFound)
	require.Equal(t, 2, server.Fetches())
}

func TestVerificationKey_UnusableStoredValidatorIsDropped(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, cache := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)

	// A stored validator today's screening rules reject: unquoted, so it is
	// not a well-formed entity-tag. Storage is shared across replicas and
	// outlives any one binary, so a value written under laxer rules is the
	// case this covers.
	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), CacheState{
		Document:    keySetJSON(t, testKey(t, "a")),
		ETag:        "unquoted-validator",
		ExpiresAt:   time.Now().Add(time.Hour),
		RefreshedAt: time.Now().Add(-time.Hour),
		LastErrorAt: time.Time{},
		LastError:   "",
		Revision:    "",
	}))

	// An unknown kid forces a consult; failing it exercises the cooldown
	// marker, the one write path that carries the stored validator forward.
	server.SetStatus(500)
	_, err := kr.VerificationKey(t.Context(), source, "unknown")
	require.ErrorContains(t, err, "status 500")

	state, err := cache.Get(t.Context(), source.CacheKey())
	require.NoError(t, err)
	require.Empty(t, state.ETag, "an unusable stored validator is dropped, not replayed and re-persisted")
	require.NotEmpty(t, state.Document, "dropping the validator must not discard the document it identified")
}

func TestVerificationKey_ConcurrentRotationCoalesces(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "rotated")))
	// Burst 1: coalescing is what keeps a burst of rotated assertions from
	// needing more than a single token.
	kr, cache := newTestKeyResolver(t, server, ratelimit.PerMinute(1))
	source := remoteSourceFor(t, server)
	primeRotatable(t, cache, source, keySetJSON(t, testKey(t, "old")))

	var wg sync.WaitGroup
	errs := make([]error, 10)
	for i := range errs {
		wg.Go(func() {
			key, err := kr.VerificationKey(t.Context(), source, "rotated")
			if err == nil && key.KeyID != "rotated" {
				err = errors.New("wrong key selected")
			}
			errs[i] = err
		})
	}
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "caller %d", i)
	}
	require.Equal(t, 1, server.Fetches(), "one forced refresh serves every concurrent caller")
}

func TestVerificationKey_InlineUnknownKidTerminal(t *testing.T) {
	t.Parallel()

	source, err := NewInlineSource(keySetJSON(t, testKey(t, "a")))
	require.NoError(t, err)
	kr, err := NewKeyResolver(
		newResolver(nil, testenv.NewMeterProvider(t), testenv.NewLogger(t)),
		NewMemoryCache(),
		newTestLimiter(t, generousRate()),
		nil,
		testenv.NewLogger(t),
	)
	require.NoError(t, err)

	key, err := kr.VerificationKey(t.Context(), source, "a")
	require.NoError(t, err)
	require.Equal(t, "a", key.KeyID)

	_, err = kr.VerificationKey(t.Context(), source, "missing")
	require.ErrorIs(t, err, ErrKeyNotFound)
}

// failingCache errors on Get or Put to exercise the fail-closed and
// log-only paths.
type failingCache struct {
	getErr error
	putErr error
	inner  Cache
}

var _ Cache = (*failingCache)(nil)

func (c *failingCache) Get(ctx context.Context, key string) (CacheState, error) {
	if c.getErr != nil {
		return CacheState{Document: nil, ETag: "", ExpiresAt: time.Time{}, RefreshedAt: time.Time{}, LastErrorAt: time.Time{}, LastError: "", Revision: ""}, c.getErr
	}
	state, err := c.inner.Get(ctx, key)
	if err != nil {
		return state, fmt.Errorf("inner cache get: %w", err)
	}
	return state, nil
}

func (c *failingCache) Put(ctx context.Context, key string, state CacheState) error {
	if c.putErr != nil {
		return c.putErr
	}
	if err := c.inner.Put(ctx, key, state); err != nil {
		return fmt.Errorf("inner cache put: %w", err)
	}
	return nil
}

func (c *failingCache) PutIfUnchanged(ctx context.Context, key string, prior, next CacheState) (bool, error) {
	if c.putErr != nil {
		return false, c.putErr
	}
	written, err := c.inner.PutIfUnchanged(ctx, key, prior, next)
	if err != nil {
		return false, fmt.Errorf("inner cache conditional put: %w", err)
	}
	return written, nil
}

func TestVerificationKey_CacheReadErrorFailsClosed(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, err := NewKeyResolver(
		resolverFor(t, server),
		&failingCache{getErr: errors.New("store down"), putErr: nil, inner: nil},
		newTestLimiter(t, generousRate()),
		nil,
		testenv.NewLogger(t),
	)
	require.NoError(t, err)

	_, err = kr.VerificationKey(t.Context(), remoteSourceFor(t, server), "a")
	require.ErrorContains(t, err, "read key set cache")
	require.Zero(t, server.Fetches(), "a broken store must not degrade into an upstream fetch")
}

func TestVerificationKey_CacheWriteFailureDoesNotFailResolution(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, err := NewKeyResolver(
		resolverFor(t, server),
		&failingCache{getErr: nil, putErr: errors.New("store down"), inner: NewMemoryCache()},
		newTestLimiter(t, generousRate()),
		nil,
		testenv.NewLogger(t),
	)
	require.NoError(t, err)

	key, err := kr.VerificationKey(t.Context(), remoteSourceFor(t, server), "a")
	require.NoError(t, err)
	require.Equal(t, "a", key.KeyID)
}

func TestStoreReconcilesKeysAfterConcurrentConsultFailure(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "rotated")))
	kr, cache := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)
	prior := CacheState{
		Document:    keySetJSON(t, testKey(t, "old")),
		ETag:        `"old"`,
		ExpiresAt:   time.Now().Add(time.Hour),
		RefreshedAt: time.Now().Add(-time.Hour),
		LastErrorAt: time.Time{},
		LastError:   "",
		Revision:    "revision-1",
	}
	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), prior))

	marked := prior
	marked.LastErrorAt = time.Now()
	marked.LastError = transientErrorReasonPrefix
	marked.Revision = "revision-2"
	written, err := cache.PutIfUnchanged(t.Context(), source.CacheKey(), prior, marked)
	require.NoError(t, err)
	require.True(t, written)

	rotated := keySetJSON(t, testKey(t, "rotated"))
	kr.store(t.Context(), source, prior, &Result{
		Outcome:  CacheOutcomeRefreshed,
		KeySet:   jose.JSONWebKeySet{},
		Document: rotated,
		ETag:     `"rotated"`,
		TTL:      time.Hour,
	})

	stored, err := cache.Get(t.Context(), source.CacheKey())
	require.NoError(t, err)
	require.JSONEq(t, string(rotated), string(stored.Document))
	require.Equal(t, `"rotated"`, stored.ETag)
	require.Equal(t, prior.ExpiresAt, stored.ExpiresAt)
	require.Equal(t, prior.RefreshedAt, stored.RefreshedAt)
	require.Equal(t, marked.LastError, stored.LastError)
	require.Equal(t, marked.LastErrorAt, stored.LastErrorAt)
}

func TestStoreDoesNotReconcileNotModifiedAfterConcurrentConsultFailure(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "old")))
	kr, cache := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)
	prior := CacheState{
		Document:    keySetJSON(t, testKey(t, "old")),
		ETag:        `"old"`,
		ExpiresAt:   time.Now().Add(time.Hour),
		RefreshedAt: time.Now().Add(-time.Hour),
		LastErrorAt: time.Time{},
		LastError:   "",
		Revision:    "revision-1",
	}
	marked := prior
	marked.LastErrorAt = time.Now()
	marked.LastError = transientErrorReasonPrefix
	marked.Revision = "revision-2"
	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), marked))

	kr.store(t.Context(), source, prior, &Result{
		Outcome:  CacheOutcomeNotModified,
		KeySet:   jose.JSONWebKeySet{},
		Document: prior.Document,
		ETag:     prior.ETag,
		TTL:      time.Hour,
	})

	stored, err := cache.Get(t.Context(), source.CacheKey())
	require.NoError(t, err)
	require.Equal(t, marked, stored)
}

func TestReconcileKeysAfterConsultFailureRejectsUnchangedRefresh(t *testing.T) {
	t.Parallel()

	prior := CacheState{
		Document:    keySetJSON(t, testKey(t, "old")),
		ETag:        `"old"`,
		ExpiresAt:   time.Now().Add(time.Hour),
		RefreshedAt: time.Now().Add(-time.Hour),
		LastErrorAt: time.Time{},
		LastError:   "",
		Revision:    "revision-1",
	}
	marked := prior
	marked.LastErrorAt = time.Now()
	marked.LastError = transientErrorReasonPrefix
	marked.Revision = "revision-2"

	_, ok := reconcileKeysAfterConsultFailure(prior, marked, &Result{
		Outcome:  CacheOutcomeRefreshed,
		KeySet:   jose.JSONWebKeySet{},
		Document: prior.Document,
		ETag:     prior.ETag,
		TTL:      time.Hour,
	})
	require.False(t, ok)
}

func TestStoreDoesNotRetryRevisionOnlyConflict(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "late")))
	kr, cache := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)
	prior := CacheState{
		Document:    keySetJSON(t, testKey(t, "old")),
		ETag:        `"old"`,
		ExpiresAt:   time.Now().Add(time.Hour),
		RefreshedAt: time.Now().Add(-time.Hour),
		LastErrorAt: time.Time{},
		LastError:   "",
		Revision:    "revision-1",
	}
	current := prior
	current.Revision = "revision-2"
	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), current))

	kr.store(t.Context(), source, prior, &Result{
		Outcome:  CacheOutcomeRefreshed,
		KeySet:   jose.JSONWebKeySet{},
		Document: keySetJSON(t, testKey(t, "late")),
		ETag:     `"late"`,
		TTL:      time.Hour,
	})

	stored, err := cache.Get(t.Context(), source.CacheKey())
	require.NoError(t, err)
	require.Equal(t, "revision-2", stored.Revision)
	require.JSONEq(t, string(prior.Document), string(stored.Document))
}

func TestVerificationKey_LimiterErrorFailsClosed(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "b")))
	// An invalid rate makes Allow return an error on every call, standing in
	// for a limiter store outage.
	broken := ratelimit.New(nil, t.Name(), ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0})
	cache := NewMemoryCache()
	kr, err := NewKeyResolver(resolverFor(t, server), cache, broken, nil, testenv.NewLogger(t))
	require.NoError(t, err)
	source := remoteSourceFor(t, server)
	primeRotatable(t, cache, source, keySetJSON(t, testKey(t, "a")))

	_, err = kr.VerificationKey(t.Context(), source, "b")
	require.ErrorContains(t, err, "rate limiter")
	require.Zero(t, server.Fetches(), "a limiter outage fails closed, never open")
}

func TestNewKeyResolver_RequiresDependencies(t *testing.T) {
	t.Parallel()

	resolver := newResolver(nil, testenv.NewMeterProvider(t), testenv.NewLogger(t))
	limiter := newTestLimiter(t, generousRate())
	logger := testenv.NewLogger(t)

	_, err := NewKeyResolver(nil, NewMemoryCache(), limiter, nil, logger)
	require.Error(t, err)
	_, err = NewKeyResolver(resolver, nil, limiter, nil, logger)
	require.Error(t, err)
	_, err = NewKeyResolver(resolver, NewMemoryCache(), nil, nil, logger)
	require.Error(t, err)
	_, err = NewKeyResolver(resolver, NewMemoryCache(), limiter, nil, nil)
	require.Error(t, err)
}

// gatedDoer holds each key set request until released, so a test can hang up
// a caller while the shared fetch is in flight. Build it inside the synctest
// bubble so goroutines blocked on it count as durably blocked.
type gatedDoer struct {
	started chan struct{}
	release chan struct{}
	status  int
	body    []byte
	calls   atomic.Int32
}

func newGatedDoer(status int, body []byte) *gatedDoer {
	return &gatedDoer{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
		status:  status,
		body:    body,
		calls:   atomic.Int32{},
	}
}

func (d *gatedDoer) Do(req *http.Request) (*http.Response, error) {
	if d.calls.Add(1) == 1 {
		d.started <- struct{}{}
	}
	select {
	case <-req.Context().Done():
		return nil, fmt.Errorf("gated key set request: %w", req.Context().Err())
	case <-d.release:
	}
	return &http.Response{
		StatusCode: d.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(d.body)),
		Request:    req,
	}, nil
}

// newGatedKeyResolver returns a resolver whose only upstream is doer. The
// limiter is built by the caller outside any synctest bubble.
func newGatedKeyResolver(t *testing.T, limiter *ratelimit.Limiter, doer *gatedDoer) (*KeyResolver, *MemoryCache, Source) {
	t.Helper()

	cache := NewMemoryCache()
	kr, err := NewKeyResolver(newResolver(nil, testenv.NewMeterProvider(t), testenv.NewLogger(t)), cache, limiter, nil, testenv.NewLogger(t))
	require.NoError(t, err)
	source, err := NewRemoteSource("https://keys.example.com/jwks.json")
	require.NoError(t, err)
	return kr, cache, source.WithTransport(doer).WithCacheKey("test-route|" + source.uri).WithRefreshNamespace("test-route").WithFetchScope("test-route")
}

type keyOutcome struct {
	key *jose.JSONWebKey
	err error
}

func verifyAsync(ctx context.Context, kr *KeyResolver, source Source, kid string) <-chan keyOutcome {
	out := make(chan keyOutcome, 1)
	go func() {
		key, err := kr.VerificationKey(ctx, source, kid)
		out <- keyOutcome{key: key, err: err}
	}()
	return out
}

func TestVerificationKey_WaiterSurvivesFirstCallerHangUp(t *testing.T) {
	t.Parallel()

	limiter := newTestLimiter(t, generousRate())
	synctest.Test(t, func(t *testing.T) {
		doer := newGatedDoer(http.StatusOK, keySetJSON(t, testKey(t, "a")))
		kr, _, source := newGatedKeyResolver(t, limiter, doer)

		firstCtx, hangUp := context.WithCancel(t.Context())
		first := verifyAsync(firstCtx, kr, source, "a")
		<-doer.started
		second := verifyAsync(t.Context(), kr, source, "a")
		synctest.Wait()

		hangUp()
		require.ErrorIs(t, (<-first).err, context.Canceled, "the caller that hung up gets its own cancellation without waiting for the fetch")

		close(doer.release)
		got := <-second
		require.NoError(t, got.err, "a live waiter must not inherit another caller's cancellation")
		require.Equal(t, "a", got.key.KeyID)
		require.Equal(t, int32(1), doer.calls.Load(), "both callers shared one fetch")
	})
}

func TestVerificationKey_WaiterGetsTransientErrorWhenUpstreamHangs(t *testing.T) {
	t.Parallel()

	limiter := newTestLimiter(t, generousRate())
	synctest.Test(t, func(t *testing.T) {
		doer := newGatedDoer(http.StatusOK, keySetJSON(t, testKey(t, "a")))
		kr, _, source := newGatedKeyResolver(t, limiter, doer)

		start := time.Now()
		firstCtx, hangUp := context.WithCancel(t.Context())
		first := verifyAsync(firstCtx, kr, source, "a")
		<-doer.started
		second := verifyAsync(t.Context(), kr, source, "a")
		synctest.Wait()

		hangUp()
		require.ErrorIs(t, (<-first).err, context.Canceled)

		// The upstream never answers; the fetch's own timeout ends the flight.
		require.ErrorIs(t, (<-second).err, ErrKeySetUnavailable)
		require.Equal(t, fetchTimeout, time.Since(start), "the fetch timeout, not the flight's, ends it")
	})
}

func TestVerificationKey_HungUpFetchStillStoresKeys(t *testing.T) {
	t.Parallel()

	limiter := newTestLimiter(t, generousRate())
	synctest.Test(t, func(t *testing.T) {
		doer := newGatedDoer(http.StatusOK, keySetJSON(t, testKey(t, "a")))
		kr, cache, source := newGatedKeyResolver(t, limiter, doer)

		ctx, hangUp := context.WithCancel(t.Context())
		first := verifyAsync(ctx, kr, source, "a")
		<-doer.started

		hangUp()
		require.ErrorIs(t, (<-first).err, context.Canceled)

		close(doer.release)
		synctest.Wait()

		state, err := cache.Get(t.Context(), source.CacheKey())
		require.NoError(t, err)
		require.NotEmpty(t, state.Document, "the detached fetch completes and stores the key set")
		require.Empty(t, state.LastError, "a hang-up records no consult failure")

		key, err := kr.VerificationKey(t.Context(), source, "a")
		require.NoError(t, err)
		require.Equal(t, "a", key.KeyID)
		require.Equal(t, int32(1), doer.calls.Load(), "the next caller is served from the stored set")
	})
}

// hookedCache runs its hooks ahead of each read and conditional write, so a
// test can stall or break the store inside a shared flight. A nil hook does
// nothing.
type hookedCache struct {
	*MemoryCache
	beforeGet func(ctx context.Context) error
	beforePut func(ctx context.Context) error
}

func (c *hookedCache) Get(ctx context.Context, key string) (CacheState, error) {
	if c.beforeGet != nil {
		if err := c.beforeGet(ctx); err != nil {
			return CacheState{}, err
		}
	}
	return c.MemoryCache.Get(ctx, key)
}

func (c *hookedCache) PutIfUnchanged(ctx context.Context, key string, prior, next CacheState) (bool, error) {
	if c.beforePut != nil {
		if err := c.beforePut(ctx); err != nil {
			return false, err
		}
	}
	return c.MemoryCache.PutIfUnchanged(ctx, key, prior, next)
}

// newHookedKeyResolver returns a resolver over cache whose only upstream is
// doer, with no fetch limiter. Build the limiter outside the synctest bubble
// and the rest inside it.
func newHookedKeyResolver(t *testing.T, logger *slog.Logger, limiter *ratelimit.Limiter, cache *hookedCache, doer *gatedDoer) (*KeyResolver, Source) {
	t.Helper()

	kr, err := NewKeyResolver(newResolver(nil, testenv.NewMeterProvider(t), logger), cache, limiter, nil, logger)
	require.NoError(t, err)
	source, err := NewRemoteSource("https://keys.example.com/jwks.json")
	require.NoError(t, err)
	return kr, source.WithTransport(doer).WithCacheKey("test-route|" + source.uri).WithRefreshNamespace("test-route").WithFetchScope("test-route")
}

// waitUntil returns nil after d, or the context's error if it ends first.
func waitUntil(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait: %w", ctx.Err())
	}
}

func TestVerificationKey_FlightPanicIsAResolverFault(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	limiter := newTestLimiter(t, generousRate())
	synctest.Test(t, func(t *testing.T) {
		doer := newGatedDoer(http.StatusOK, keySetJSON(t, testKey(t, "a")))
		close(doer.release)
		release := make(chan struct{})
		var panicked atomic.Bool
		cache := &hookedCache{MemoryCache: NewMemoryCache(), beforeGet: func(context.Context) error {
			if panicked.CompareAndSwap(false, true) {
				<-release
				panic("broken key set store")
			}
			return nil
		}, beforePut: nil}
		kr, source := newHookedKeyResolver(t, logger, limiter, cache, doer)

		first := verifyAsync(t.Context(), kr, source, "a")
		second := verifyAsync(t.Context(), kr, source, "a")
		synctest.Wait()
		close(release)

		for _, got := range []keyOutcome{<-first, <-second} {
			require.ErrorIs(t, got.err, ErrKeyResolverFault)
			require.NotErrorIs(t, got.err, ErrKeySetUnavailable, "a fault of ours must not unlock stale keys or blame the host")
			require.NotErrorIs(t, got.err, ErrKeyStoreUnavailable)
			require.NotContains(t, got.err.Error(), "broken key set store", "the panic value is logged, not returned")
		}
		require.Zero(t, doer.calls.Load())
		state, err := cache.MemoryCache.Get(t.Context(), source.CacheKey())
		require.NoError(t, err)
		require.Empty(t, state.LastError, "a fault of ours records no consult failure")

		key, err := kr.VerificationKey(t.Context(), source, "a")
		require.NoError(t, err, "the next call starts a new flight")
		require.Equal(t, "a", key.KeyID)
	})

	require.Equal(t, 1, strings.Count(logs.String(), "jwks key set flight panicked"), "one flight logs its panic once")
	require.Contains(t, logs.String(), "broken key set store")
	require.Contains(t, logs.String(), "runtime/debug.Stack")
}

func TestAwaitFlight_HungUpCallerIgnoresReadyResult(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, done := range []singleflight.Result{
		{Val: &Result{Outcome: CacheOutcomeCached, KeySet: jose.JSONWebKeySet{Keys: nil}, Document: nil, ETag: "", TTL: 0}, Err: nil, Shared: true},
		{Val: nil, Err: ErrKeySetUnavailable, Shared: true},
		{Val: nil, Err: ErrKeyResolverFault, Shared: true},
	} {
		// The select picks a ready case at random, so repeat to cover both orders.
		for range 64 {
			flight := make(chan singleflight.Result, 1)
			flight <- done
			resolved, err := awaitFlight(ctx, flight)
			require.Nil(t, resolved)
			require.ErrorIs(t, err, context.Canceled)
			require.ErrorContains(t, err, "await key set flight")
			require.NotErrorIs(t, err, ErrKeySetUnavailable)
		}
	}
}

func TestVerificationKey_StoreStalledPastFlightDeadlineIsStoreOutage(t *testing.T) {
	t.Parallel()

	limiter := newTestLimiter(t, generousRate())
	synctest.Test(t, func(t *testing.T) {
		doer := newGatedDoer(http.StatusOK, keySetJSON(t, testKey(t, "a")))
		cache := &hookedCache{MemoryCache: NewMemoryCache(), beforeGet: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, beforePut: nil}
		kr, source := newHookedKeyResolver(t, testenv.NewLogger(t), limiter, cache, doer)

		_, err := kr.VerificationKey(t.Context(), source, "a")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorIs(t, err, ErrKeyStoreUnavailable)
		require.NotErrorIs(t, err, ErrKeySetUnavailable, "our store timing out is not the key set host being down")
		require.Zero(t, doer.calls.Load())
	})
}

func TestVerificationKey_StoreAnsweringLateIsLocal(t *testing.T) {
	t.Parallel()

	limiter := newTestLimiter(t, generousRate())
	synctest.Test(t, func(t *testing.T) {
		doer := newGatedDoer(http.StatusOK, keySetJSON(t, testKey(t, "a")))
		// The read succeeds, but only once the flight's time is gone.
		cache := &hookedCache{MemoryCache: NewMemoryCache(), beforeGet: func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		}, beforePut: nil}
		kr, source := newHookedKeyResolver(t, testenv.NewLogger(t), limiter, cache, doer)

		_, err := kr.VerificationKey(t.Context(), source, "a")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorIs(t, err, ErrKeyStoreUnavailable)
		require.NotErrorIs(t, err, ErrKeySetUnavailable, "our store running out the time is not the host being down")
		state, err := cache.MemoryCache.Get(t.Context(), source.CacheKey())
		require.NoError(t, err)
		require.Empty(t, state.LastError, "no marker")
		require.True(t, state.LastErrorAt.IsZero())
	})
}

func TestVerificationKey_FetchCutOffByFlightDeadlineIsLocal(t *testing.T) {
	t.Parallel()

	limiter := newTestLimiter(t, generousRate())
	synctest.Test(t, func(t *testing.T) {
		doer := newGatedDoer(http.StatusOK, keySetJSON(t, testKey(t, "a")))
		var reads atomic.Int32
		// The slow read leaves the fetch less time than its own timeout, so the flight's deadline ends it.
		cache := &hookedCache{MemoryCache: NewMemoryCache(), beforeGet: func(ctx context.Context) error {
			if reads.Add(1) != 1 {
				return nil
			}
			return waitUntil(ctx, sharedFlightTimeout-fetchTimeout/2)
		}, beforePut: nil}
		kr, source := newHookedKeyResolver(t, testenv.NewLogger(t), limiter, cache, doer)

		_, err := kr.VerificationKey(t.Context(), source, "a")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorIs(t, err, ErrKeyStoreUnavailable)
		require.NotErrorIs(t, err, ErrKeySetUnavailable, "our store used the time, so the host is not blamed")
		require.Equal(t, int32(1), doer.calls.Load())
		state, err := cache.MemoryCache.Get(t.Context(), source.CacheKey())
		require.NoError(t, err)
		require.Empty(t, state.LastError, "no marker, so no cooldown")

		close(doer.release)
		key, err := kr.VerificationKey(t.Context(), source, "a")
		require.NoError(t, err, "the next lookup fetches normally")
		require.Equal(t, "a", key.KeyID)
		require.Equal(t, int32(2), doer.calls.Load())
	})
}

func TestVerificationKey_LateFailureStillRecordsItsMarker(t *testing.T) {
	t.Parallel()

	limiter := newTestLimiter(t, generousRate())
	synctest.Test(t, func(t *testing.T) {
		doer := newGatedDoer(http.StatusServiceUnavailable, nil)
		var reads atomic.Int32
		cache := &hookedCache{MemoryCache: NewMemoryCache(), beforeGet: func(ctx context.Context) error {
			if reads.Add(1) != 1 {
				return nil
			}
			return waitUntil(ctx, sharedFlightTimeout-fetchTimeout/2)
		}, beforePut: func(ctx context.Context) error {
			// The marker write needs longer than the flight has left.
			return waitUntil(ctx, consultFailureMarkTimeout*3/4)
		}}
		kr, source := newHookedKeyResolver(t, testenv.NewLogger(t), limiter, cache, doer)

		got := verifyAsync(t.Context(), kr, source, "a")
		<-doer.started
		<-time.After(fetchTimeout/2 - consultFailureMarkTimeout/2)
		close(doer.release)

		require.ErrorIs(t, (<-got).err, ErrKeySetUnavailable)
		state, err := cache.MemoryCache.Get(t.Context(), source.CacheKey())
		require.NoError(t, err)
		require.True(t, recentTransientFailure(state), "the 503 is recorded: %q", state.LastError)
	})
}
