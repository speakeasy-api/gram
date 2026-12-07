package openrouter

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// meteredUsageCacheTTL is how long a process reuses an organization's
// metered monthly usage before reading it again. Key resolution runs for
// every request and for rate-limit bucketing, so the read is cached; usage
// recorded within this window can overshoot the limit, as requests in flight
// already could under OpenRouter's own enforcement.
const meteredUsageCacheTTL = 15 * time.Second

// meteredUsageReadTimeout bounds one shared ledger read, connection-pool
// acquisition included.
const meteredUsageReadTimeout = 5 * time.Second

type meteredUsageKey struct {
	orgID   string
	keyType KeyType
	month   time.Month
	year    int
}

type meteredUsageEntry struct {
	used      float64
	expiresAt time.Time
}

// meteredUsageCache caches metered monthly usage per organization and key
// type for meteredUsageCacheTTL.
type meteredUsageCache struct {
	mu      sync.Mutex
	entries map[meteredUsageKey]meteredUsageEntry

	// refreshes coalesces concurrent ledger reads for the same key.
	refreshes singleflight.Group

	// onRead, when set, is called before each ledger read. Tests use it to
	// observe and hold reads.
	onRead func()
}

func newMeteredUsageCache() *meteredUsageCache {
	return &meteredUsageCache{mu: sync.Mutex{}, entries: make(map[meteredUsageKey]meteredUsageEntry), refreshes: singleflight.Group{}, onRead: nil}
}

func (c *meteredUsageCache) get(key meteredUsageKey, now time.Time) (float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expiresAt) {
		return 0, false
	}
	return entry.used, true
}

func (c *meteredUsageCache) put(key meteredUsageKey, used float64, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Drop expired entries as new ones arrive, so the map holds at most the
	// organizations active within one TTL.
	for k, entry := range c.entries {
		if !now.Before(entry.expiresAt) {
			delete(c.entries, k)
		}
	}
	c.entries[key] = meteredUsageEntry{used: used, expiresAt: now.Add(meteredUsageCacheTTL)}
}

// enforceMonthlyLimit refuses inference once the organization's metered usage
// of keyType this UTC month reaches monthlyLimit, with ErrInsufficientCredits:
// the error OpenRouter's 402 produces when it enforces a key's limit itself.
// A limit of zero or less means no limit, as it does for an upstream key.
func (o *OpenRouter) enforceMonthlyLimit(ctx context.Context, orgID string, keyType KeyType, monthlyLimit int64) error {
	if monthlyLimit <= 0 {
		return nil
	}

	now := o.now().UTC()
	key := meteredUsageKey{orgID: orgID, keyType: keyType.OrDefault(), month: now.Month(), year: now.Year()}
	used, ok := o.usageCache.get(key, now)
	if !ok {
		// Concurrent misses for the same organization, key type and month
		// share one ledger read; other keys refresh independently.
		// The read is shared, so it runs detached from any one caller and
		// is bounded by its own timeout; each caller waits only as long as
		// its own ctx allows.
		flightKey := fmt.Sprintf("%s|%s|%d-%02d", key.orgID, key.keyType, key.year, key.month)
		results := o.usageCache.refreshes.DoChan(flightKey, func() (any, error) {
			if cached, ok := o.usageCache.get(key, now); ok {
				return cached, nil
			}
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), meteredUsageReadTimeout)
			defer cancel()
			if o.usageCache.onRead != nil {
				o.usageCache.onRead()
			}
			read, err := o.meteredMonthUsage(readCtx, orgID, keyType, now)
			if err != nil {
				return 0.0, err
			}
			o.usageCache.put(key, read, now)
			return read, nil
		})
		select {
		case <-ctx.Done():
			return fmt.Errorf("enforce monthly limit: %w", ctx.Err())
		case result := <-results:
			if result.Err != nil {
				return fmt.Errorf("enforce monthly limit: %w", result.Err)
			}
			used, _ = result.Val.(float64)
		}
	}

	if used >= float64(monthlyLimit) {
		// The same typed 402 an upstream limit produces, so callers that
		// classify provider errors treat it as permanent, as they would
		// OpenRouter's own refusal.
		return fmt.Errorf("resolve %s key: monthly limit of %d USD reached: %w", keyType, monthlyLimit,
			&HTTPError{StatusCode: http.StatusPaymentRequired, Err: ErrInsufficientCredits})
	}
	return nil
}
