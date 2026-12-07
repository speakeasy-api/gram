package cache

import (
	"context"
	"fmt"
	"time"

	redisCache "github.com/go-redis/cache/v9"
)

var NoopCache = &noopCache{}

// errNoopCacheMiss matches redisCache.ErrCacheMiss so callers can tell a miss
// from a backend failure the same way for every Cache implementation.
var errNoopCacheMiss = fmt.Errorf("no cache entry for key: %w", redisCache.ErrCacheMiss)

type noopCache struct{}

var _ Cache = (*noopCache)(nil)
var _ LeaseCache = (*noopCache)(nil)

// Delete implements [Cache].
func (s *noopCache) Delete(ctx context.Context, key string) error {
	return nil
}

// DeleteByPrefix implements [Cache].
func (s *noopCache) DeleteByPrefix(ctx context.Context, prefix string) error {
	return nil
}

// Get implements [Cache].
func (s *noopCache) Get(ctx context.Context, key string, value any) error {
	return errNoopCacheMiss
}

// GetAndDelete implements [Cache].
func (s *noopCache) GetAndDelete(ctx context.Context, key string, value any) error {
	return errNoopCacheMiss
}

// ListAppend implements [Cache].
func (s *noopCache) ListAppend(ctx context.Context, key string, value any, ttl time.Duration) error {
	return nil
}

// ListRange implements [Cache].
func (s *noopCache) ListRange(ctx context.Context, key string, start int64, stop int64, value any) error {
	return nil
}

// Set implements [Cache].
func (s *noopCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	return nil
}

// AcquireLease implements [LeaseCache].
func (s *noopCache) AcquireLease(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	return true, nil
}

// ReleaseLeaseIfOwner implements [LeaseCache].
func (s *noopCache) ReleaseLeaseIfOwner(ctx context.Context, key, owner string) (bool, error) {
	return true, nil
}

// SetIfAbsent implements [ConditionalCache]. With no backing store every
// caller wins, matching Add's graceful degradation semantics.
func (s *noopCache) SetIfAbsent(ctx context.Context, key string, value any, ttl time.Duration) (bool, error) {
	return true, nil
}

// Add implements [Cache]. With no backing store there is nothing to dedupe
// against, so every caller "wins" and persistence proceeds — dedup degrades
// to a no-op rather than silently dropping every write.
func (s *noopCache) Add(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return true, nil
}

// Expire implements [Cache].
func (s *noopCache) Expire(ctx context.Context, key string, ttl time.Duration) error {
	return nil
}

// Update implements [Cache].
func (s *noopCache) Update(ctx context.Context, key string, value any) error {
	return nil
}
