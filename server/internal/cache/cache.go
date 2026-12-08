package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

type Suffix string

const (
	SuffixNone Suffix = ""
)

// Cache defines a generic interface for cache operations.
// Implementations can use any underlying storage (Redis, in-memory, etc.)
// LeaseCache provides ownership-aware distributed leases.
type LeaseCache interface {
	AcquireLease(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
	ReleaseLeaseIfOwner(ctx context.Context, key, owner string) (bool, error)
}

// RenewableLeaseCache extends ownership-aware leases with an atomic renewal.
// Callers that can outlive their initial TTL use it to prove they still own a
// lease before extending the exclusive-work window.
type RenewableLeaseCache interface {
	LeaseCache
	RenewLease(ctx context.Context, key, owner string, ttl time.Duration) (bool, error)
}

// MarkingConsumeCache is implemented by caches that can consume a key and set a
// marker in one step, so nothing can see the key gone before the marker exists.
type MarkingConsumeCache interface {
	GetAndDeleteMarking(ctx context.Context, key, marker string, markerTTL time.Duration, value any) error
}

// ConditionalCache is implemented by caches that can atomically preserve the
// first value published for a key.
type ConditionalCache interface {
	SetIfAbsent(ctx context.Context, key string, value any, ttl time.Duration) (bool, error)
}

type Cache interface {
	Get(ctx context.Context, key string, value any) error
	// GetAndDelete atomically reads the value at key and deletes the key.
	// Use this for single-use tokens (OAuth auth codes, in-flight challenge
	// state) where a Get-then-Delete sequence would race two concurrent
	// callers redeeming the same value.
	GetAndDelete(ctx context.Context, key string, value any) error
	Set(ctx context.Context, key string, value any, ttl time.Duration) error
	// Add sets key to a sentinel value only if it does not already exist
	// (Redis SET NX) and reports whether this call won the race. Use it as a
	// set-if-absent guard for idempotency tokens and other once-only markers
	// where a Get-then-Set sequence would let two concurrent callers both
	// proceed. Returns true when the key was newly created by this call,
	// false when it already existed.
	Add(ctx context.Context, key string, ttl time.Duration) (bool, error)
	Update(ctx context.Context, key string, value any) error
	Delete(ctx context.Context, key string) error
	// Expire refreshes the TTL of an existing key without touching its value.
	// No-op if the key does not exist.
	Expire(ctx context.Context, key string, ttl time.Duration) error
	// List operations for atomic append/read
	ListAppend(ctx context.Context, key string, value any, ttl time.Duration) error
	ListRange(ctx context.Context, key string, start, stop int64, value any) error
	DeleteByPrefix(ctx context.Context, prefix string) error
}

// CompareAndSwapCache is an optional capability for atomically replacing a
// cache value only when its serialized value still matches an expected value.
type CompareAndSwapCache interface {
	CompareAndSwap(ctx context.Context, key string, expected, replacement any, ttl time.Duration) (bool, error)
	CompareAndDelete(ctx context.Context, key string, expected any) (bool, error)
}

type TypedCacheObject[T CacheableObject[T]] struct {
	logger    *slog.Logger
	cache     Cache
	keySuffix string
}

func NewTypedObjectCache[T CacheableObject[T]](logger *slog.Logger, cache Cache, suffix Suffix) TypedCacheObject[T] {
	return TypedCacheObject[T]{logger: logger, cache: cache, keySuffix: string(suffix)}
}

type CacheableObject[T any] interface {
	CacheKey() string
	TTL() time.Duration
}

func (d *TypedCacheObject[T]) fullKey(key string) string {
	return key + ":" + d.keySuffix
}

func (d *TypedCacheObject[T]) SkipCache() TypedCacheObject[T] {
	return TypedCacheObject[T]{logger: d.logger, cache: NoopCache, keySuffix: d.keySuffix}
}

func (d *TypedCacheObject[T]) Delete(ctx context.Context, obj T) error {
	if d.cache == nil {
		return nil
	}

	cacheKey := d.fullKey(obj.CacheKey())
	d.logger.DebugContext(ctx, "invalidating cache", attr.SlogCacheKey(cacheKey))
	err := d.cache.Delete(ctx, cacheKey)
	if err != nil {
		return fmt.Errorf("delete: %s: %w", cacheKey, err)
	}

	return nil
}

func (d *TypedCacheObject[T]) DeleteByKey(ctx context.Context, key string) error {
	if d.cache == nil {
		return nil
	}

	cacheKey := d.fullKey(key)
	d.logger.DebugContext(ctx, "invalidating cache by key", attr.SlogCacheKey(cacheKey))
	err := d.cache.Delete(ctx, cacheKey)
	if err != nil {
		return fmt.Errorf("delete by key: %s: %w", cacheKey, err)
	}

	return nil
}

func (d *TypedCacheObject[T]) DeleteByPrefix(ctx context.Context, prefix string) error {
	if d.cache == nil {
		return nil
	}

	fullPrefix := prefix
	if d.keySuffix != "" {
		fullPrefix += ":" + d.keySuffix
	}
	if err := d.cache.DeleteByPrefix(ctx, fullPrefix); err != nil {
		return fmt.Errorf("delete by prefix: %s: %w", fullPrefix, err)
	}
	return nil
}

// Expire refreshes the TTL of the object stored at key without rewriting its
// value. A missing key is a no-op.
func (d *TypedCacheObject[T]) Expire(ctx context.Context, key string, ttl time.Duration) error {
	if d.cache == nil {
		return errors.New("cache is not configured")
	}
	if err := d.cache.Expire(ctx, d.fullKey(key), ttl); err != nil {
		return fmt.Errorf("%s: expire: %w", d.fullKey(key), err)
	}
	return nil
}

func (d *TypedCacheObject[T]) Get(ctx context.Context, key string) (T, error) {
	if d.cache == nil {
		return *new(T), errors.New("cache is not configured")
	}
	var value T
	err := d.cache.Get(ctx, d.fullKey(key), &value)
	if err != nil {
		return *new(T), fmt.Errorf("%s: get: %w", d.fullKey(key), err)
	}
	return value, nil
}

// GetAndDelete atomically reads the value at key and removes the key from
// the cache. Use this in place of a Get-then-Delete sequence on single-use
// tokens (auth codes, in-flight challenge state) where the race window
// would let two concurrent callers each redeem the same value.
func (d *TypedCacheObject[T]) GetAndDelete(ctx context.Context, key string) (T, error) {
	if d.cache == nil {
		return *new(T), errors.New("cache is not configured")
	}
	var value T
	err := d.cache.GetAndDelete(ctx, d.fullKey(key), &value)
	if err != nil {
		return *new(T), fmt.Errorf("%s: getdel: %w", d.fullKey(key), err)
	}
	return value, nil
}

// GetAndDeleteMarking is GetAndDelete that also sets marker, in one step, when the
// key existed. A cache that can't do both only deletes. The marker is an unprefixed key.
func (d *TypedCacheObject[T]) GetAndDeleteMarking(ctx context.Context, key, marker string, markerTTL time.Duration) (T, error) {
	marking, ok := d.cache.(MarkingConsumeCache)
	if !ok {
		return d.GetAndDelete(ctx, key)
	}
	var value T
	if err := marking.GetAndDeleteMarking(ctx, d.fullKey(key), marker, markerTTL, &value); err != nil {
		return *new(T), fmt.Errorf("%s: getdel marking: %w", d.fullKey(key), err)
	}
	return value, nil
}

func (d *TypedCacheObject[T]) Store(ctx context.Context, obj T) error {
	if d.cache == nil {
		return errors.New("cache is not configured")
	}

	ttl := obj.TTL()
	if err := d.cache.Set(ctx, d.fullKey(obj.CacheKey()), obj, ttl); err != nil {
		return fmt.Errorf("store: %s: %w", d.fullKey(obj.CacheKey()), err)
	}
	return nil
}

func (d *TypedCacheObject[T]) StoreIfAbsent(ctx context.Context, obj T) (bool, error) {
	if d.cache == nil {
		return false, errors.New("cache is not configured")
	}
	conditional, ok := d.cache.(ConditionalCache)
	if !ok {
		return false, errors.New("cache does not support conditional writes")
	}
	stored, err := conditional.SetIfAbsent(ctx, d.fullKey(obj.CacheKey()), obj, obj.TTL())
	if err != nil {
		return false, fmt.Errorf("store if absent: %s: %w", d.fullKey(obj.CacheKey()), err)
	}
	return stored, nil
}

// CompareAndSwap atomically replaces expected when the cached value has not changed.
func (d *TypedCacheObject[T]) CompareAndSwap(ctx context.Context, expected, replacement T) (bool, error) {
	if expected.CacheKey() != replacement.CacheKey() {
		return false, errors.New("compare and swap cache keys differ")
	}
	cas, ok := d.cache.(CompareAndSwapCache)
	if !ok {
		return false, errors.New("cache does not support compare and swap")
	}
	key := d.fullKey(expected.CacheKey())
	swapped, err := cas.CompareAndSwap(ctx, key, expected, replacement, replacement.TTL())
	if err != nil {
		return false, fmt.Errorf("compare and swap %s: %w", key, err)
	}
	return swapped, nil
}

// CompareAndDelete atomically deletes expected when the cached value has not changed.
func (d *TypedCacheObject[T]) CompareAndDelete(ctx context.Context, expected T) (bool, error) {
	cas, ok := d.cache.(CompareAndSwapCache)
	if !ok {
		return false, errors.New("cache does not support compare and delete")
	}
	key := d.fullKey(expected.CacheKey())
	deleted, err := cas.CompareAndDelete(ctx, key, expected)
	if err != nil {
		return false, fmt.Errorf("compare and delete %s: %w", key, err)
	}
	return deleted, nil
}

func (d *TypedCacheObject[T]) Update(ctx context.Context, obj T) error {
	if d.cache == nil {
		return errors.New("cache is not configured")
	}

	updateKey := func(key string) error {
		fullKey := d.fullKey(key)
		if err := d.cache.Update(ctx, fullKey, obj); err != nil {
			return fmt.Errorf("failed to update key %s: %w", fullKey, err)
		}
		return nil
	}
	if err := updateKey(obj.CacheKey()); err != nil {
		return err
	}
	return nil
}
