package chatsessions

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/golang-lru/v2/simplelru"
)

const (
	authorityTTL        = 10 * time.Second
	authorityMaxEntries = 10_000
)

var errAuthorityUnavailable = errors.New("chat session authority temporarily unavailable")

type authorityKey struct {
	organizationID string
	projectID      uuid.UUID
	hasAPIKey      bool
	apiKeyID       uuid.UUID
}

type authorityObservation struct {
	allowed    bool
	observedAt time.Time
	expiresAt  time.Time
}

type authorityVerdict struct {
	allowed    bool
	validUntil time.Time
}

type authorityFlight struct {
	done    chan struct{}
	ctx     context.Context //nolint:containedctx // Shared load lifetime is independent of any one waiter.
	verdict authorityVerdict
	err     error
}

// authorityCache belongs to one Manager and its database pool. Both definitive
// verdicts are cached; infrastructure failures are not. No token identity is held.
// Expiration is lazy, and only admitted loads allocate a goroutine and timer.
type authorityCache struct {
	mu       sync.Mutex
	entries  *simplelru.LRU[authorityKey, authorityVerdict]
	flights  map[authorityKey]*authorityFlight
	maxLoads int
	timeout  time.Duration
	now      func() time.Time
	load     func(context.Context, authorityKey) (authorityObservation, error)
}

func newAuthorityCache(maxLoads int) *authorityCache {
	entries, err := simplelru.NewLRU[authorityKey, authorityVerdict](authorityMaxEntries, nil)
	if err != nil {
		panic(err)
	}
	return &authorityCache{entries: entries, flights: make(map[authorityKey]*authorityFlight), maxLoads: maxLoads, timeout: 2 * time.Second, now: time.Now, mu: sync.Mutex{}, load: nil}
}

func (c *authorityCache) get(ctx context.Context, key authorityKey) (authorityVerdict, error) {
	if err := ctx.Err(); err != nil {
		return authorityVerdict{}, fmt.Errorf("check chat session authority context: %w", err)
	}
	c.mu.Lock()
	if verdict, ok := c.entries.Get(key); ok {
		if c.now().Before(verdict.validUntil) {
			c.mu.Unlock()
			return verdict, nil
		}
		c.entries.Remove(key)
	}
	flight, ok := c.flights[key]
	if !ok {
		if len(c.flights) >= c.maxLoads {
			c.mu.Unlock()
			return authorityVerdict{}, errAuthorityUnavailable
		}
		// Detach only cancellation: one departing waiter must not poison others.
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timeout)
		flight = &authorityFlight{done: make(chan struct{}), ctx: loadCtx, verdict: authorityVerdict{allowed: false, validUntil: time.Time{}}, err: nil}
		c.flights[key] = flight
		started := c.now()
		go c.refresh(loadCtx, cancel, key, flight, started)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return authorityVerdict{}, fmt.Errorf("wait for chat session authority: %w", ctx.Err())
	case <-flight.ctx.Done():
		// Completion cancels the loader timer too; prefer its published result.
		select {
		case <-flight.done:
		default:
			return authorityVerdict{}, fmt.Errorf("load chat session authority: %w", flight.ctx.Err())
		}
	case <-flight.done:
	}
	if flight.err != nil {
		return authorityVerdict{}, flight.err
	}
	// A published result may expire while this particular waiter is scheduled.
	if !c.now().Before(flight.verdict.validUntil) {
		return authorityVerdict{}, errAuthorityUnavailable
	}
	if err := ctx.Err(); err != nil {
		return authorityVerdict{}, fmt.Errorf("check chat session authority context: %w", err)
	}
	return flight.verdict, nil
}

func (c *authorityCache) refresh(ctx context.Context, cancel context.CancelFunc, key authorityKey, flight *authorityFlight, started time.Time) {
	defer cancel()
	observation, err := c.load(ctx, key)
	verdict := authorityVerdict{allowed: observation.allowed, validUntil: started.Add(authorityTTL)}
	if err == nil && observation.allowed && !observation.expiresAt.IsZero() {
		// Use the DB's duration, not its wall clock against the application clock.
		// Anchoring even this duration before the read is deliberately conservative.
		keyDeadline := started.Add(observation.expiresAt.Sub(observation.observedAt))
		if keyDeadline.Before(verdict.validUntil) {
			verdict.validUntil = keyDeadline
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		err = ctx.Err()
	}
	// The timer callback can be scheduled late; enforce the actual monotonic
	// load deadline as well before publishing an otherwise fresh observation.
	if deadline, ok := ctx.Deadline(); err == nil && ok && !time.Now().Before(deadline) {
		err = context.DeadlineExceeded
	}
	if err == nil && !c.now().Before(verdict.validUntil) {
		err = errAuthorityUnavailable
	}
	if err == nil {
		c.entries.Add(key, verdict)
	}
	flight.verdict, flight.err = verdict, err
	// Do not release a slot on timeout alone: the actual reader must exit first.
	delete(c.flights, key)
	close(flight.done)
}
