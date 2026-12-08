package jwks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"golang.org/x/sync/singleflight"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/httpcache"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
)

// refreshCooldown is the short negative-cache window on the unknown-kid and
// failed-refresh paths. It is what makes probing with random kids
// cost nothing after the first refresh — without it, every probe would reach
// the rate limiter (a Redis round trip) and drain the source's refresh
// budget, delaying the legitimate rotation the budget exists to serve. The
// value bounds how long a genuine just-rotated key can be refused in the
// worst ordering, so it stays small.
const refreshCooldown = 30 * time.Second

// ErrRefreshRateLimited reports an assertion kid that is not in the cached
// key set and cannot be checked upstream because the source's refresh budget
// is exhausted. Callers should treat it exactly like ErrKeyNotFound on the
// wire (the distinction is an operational signal, not a client-facing one).
var ErrRefreshRateLimited = errors.New("key set refresh rate limited")

// ErrFetchRateLimited reports a key set that needs an upstream consult the
// caller's fetch scope has no budget left for. Like ErrRefreshRateLimited it
// is operational: on the wire it is a key that could not be resolved.
var ErrFetchRateLimited = errors.New("key set fetch rate limited for scope")

// ErrFetchLimiterUnavailable reports that the fetch scope budget could not be
// consulted at all. The resolution fails closed, and like ErrFetchRateLimited
// it means no upstream request was made.
var ErrFetchLimiterUnavailable = errors.New("key set fetch rate limiter unavailable")

// ErrKeyStoreUnavailable reports that the key set cache or refresh limiter could not be read.
var ErrKeyStoreUnavailable = errors.New("key set store unavailable")

// isFetchAdmissionError reports whether a resolution failed before any
// upstream request was issued, at the fetch scope's admission. Such failures
// say nothing about the origin, so the refresh cooldown must not be stamped
// for them: doing so would suppress legitimate refreshes against a healthy
// source for the whole window.
func isFetchAdmissionError(err error) bool {
	return errors.Is(err, ErrFetchRateLimited) || errors.Is(err, ErrFetchLimiterUnavailable)
}

// ErrKeyResolverFault reports a fault inside the key resolver itself, such as
// a panic. It says nothing about the key set, its host, or the assertion.
var ErrKeyResolverFault = errors.New("key resolver internal fault")

const transientErrorReasonPrefix = "JWKS endpoint temporarily unavailable"

func safeConsultFailureReason(err error) string {
	if statusErr, ok := errors.AsType[*keySetHTTPError](err); ok {
		if errors.Is(err, ErrKeySetUnavailable) {
			return transientErrorReasonPrefix + " (HTTP " + strconv.Itoa(statusErr.status) + ")"
		}
		return "JWKS endpoint returned HTTP " + strconv.Itoa(statusErr.status)
	}
	if errors.Is(err, ErrKeySetUnavailable) {
		return transientErrorReasonPrefix
	}
	if errors.Is(err, ErrKeySetTooLarge) {
		return "JWKS response exceeded the size limit"
	}
	if errors.Is(err, ErrKeySetInvalid) {
		return "JWKS response was invalid"
	}
	return "JWKS fetch failed"
}

func recentTransientFailure(state CacheState) bool {
	elapsed := time.Since(state.LastErrorAt)
	return strings.HasPrefix(state.LastError, transientErrorReasonPrefix) &&
		!state.LastErrorAt.IsZero() && elapsed >= 0 && elapsed < refreshCooldown
}

// KeyResolver is the orchestrator request paths use to turn (source, kid)
// into a verification key. It binds the stateless Resolver to a storage
// policy and — critically — to the per-source refresh rate limiter, and its
// VerificationKey method is the only place the unknown-kid refetch loop
// exists. Unauthenticated surfaces must reach key material through this type
// and never through a hand-rolled loop over Resolver.Resolve, which carries
// no rate limit.
//
// An optional second limiter charges every upstream consult to the source's
// fetch scope, so a party naming many key set URLs still draws on one budget.
//
// Failure posture is fail-closed throughout, which is the correct posture
// for its consumer (client assertion verification, where an unresolvable key
// set blocks exactly one client): resolver errors, cache errors, and rate
// limiter errors all fail the resolution. In particular a rate limiter store
// outage fails closed — rotation is delayed rather than the refresh path
// degrading into an unthrottled fetch amplifier.
type KeyResolver struct {
	resolver       *Resolver
	cache          Cache
	refreshLimiter *ratelimit.Limiter

	// fetchLimiter, when set, is charged for every upstream consult and
	// keyed by the source's fetch scope.
	fetchLimiter *ratelimit.Limiter

	logger *slog.Logger
	group  singleflight.Group
}

// NewKeyResolver binds a Resolver to its storage and refresh-limit policy.
// Every dependency is required; a nil limiter in particular is refused
// rather than defaulted, because forgetting it is precisely the mis-assembly
// this constructor exists to catch.
//
// The limiter is charged once per forced (unknown-kid) refresh, keyed by the
// source's URI, and its budget is shared fleet-wide while caches are
// per-replica: after a real key rotation, each replica needs one forced
// refresh to converge, so size the limiter burst at or above the replica
// count or rotation propagates one replica per refill.
//
// fetchLimiter, when non-nil, is a second limiter charged once per upstream
// consult and keyed by the source's fetch scope. The required refresh
// limiter bounds how often one key set URL is refetched on an unknown kid,
// and nothing more: it cannot bound the cold fetch a never-seen URL costs,
// and a party able to name many URLs, which an unauthenticated registration
// endpoint allows, gets one cold fetch and one refresh budget per URL. The
// fetch limiter closes that: every consult a scope causes, cold or forced,
// draws on that scope's one budget. Callers choose the scope; an
// authorization server passing its own identifier makes the budget per
// tenant, so one tenant's key sources cannot exhaust another's, and no
// number of registrations buys more fetches. Nil disables it.
func NewKeyResolver(resolver *Resolver, cache Cache, refreshLimiter *ratelimit.Limiter, fetchLimiter *ratelimit.Limiter, logger *slog.Logger) (*KeyResolver, error) {
	if resolver == nil {
		return nil, errors.New("jwks: KeyResolver requires a Resolver")
	}
	if cache == nil {
		return nil, errors.New("jwks: KeyResolver requires a Cache")
	}
	if refreshLimiter == nil {
		return nil, errors.New("jwks: KeyResolver requires a refresh rate limiter")
	}
	if logger == nil {
		return nil, errors.New("jwks: KeyResolver requires a logger")
	}
	return &KeyResolver{
		resolver:       resolver,
		cache:          cache,
		refreshLimiter: refreshLimiter,
		fetchLimiter:   fetchLimiter,
		logger:         logger.With(attr.SlogComponent("jwks")),
		group:          singleflight.Group{},
	}, nil
}

// fetchHook is the FetchHook that spends one unit of the source's scope
// budget, or nil when no fetch limiter is configured. Handed to the resolver
// so the charge lands exactly when a request is issued and never otherwise.
func (k *KeyResolver) fetchHook(source Source) FetchHook {
	if k.fetchLimiter == nil {
		return nil
	}
	return func(ctx context.Context) error {
		return k.chargeFetch(ctx, source)
	}
}

// chargeFetch spends one unit of the source's scope budget. A limiter store
// outage fails closed, for the same reason the refresh limiter's does.
func (k *KeyResolver) chargeFetch(ctx context.Context, source Source) error {
	allowed, err := k.fetchLimiter.Allow(ctx, source.fetchScope)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrFetchLimiterUnavailable, err)
	}
	if !allowed.Allowed {
		k.logger.WarnContext(ctx, "jwks fetch denied by scope rate limiter",
			attr.SlogURLFull(source.uri),
			attr.SlogJWKSOrigin(source.origin),
		)
		return fmt.Errorf("retry after %s: %w", allowed.RetryAfter, ErrFetchRateLimited)
	}
	return nil
}

// VerificationKey returns the verification key an assertion's kid names,
// consulting the upstream key source as the refresh policy allows.
//
// The rotation contract: key rotation upstream is unpredictable and is
// signalled only by an assertion arriving with an unknown kid. When that
// happens against a set served from storage, one rate-limited forced refresh
// runs and the selection is retried against the fresh set. When it happens
// against a set the upstream was consulted for within refreshCooldown —
// including the refresh this very call performed — the answer is current and
// ErrKeyNotFound is terminal, with no further fetch and no limiter charge.
// Concurrent callers coalesce: a burst of assertions bearing a freshly
// rotated kid costs one refresh, not one per request.
func (k *KeyResolver) VerificationKey(ctx context.Context, source Source, kid string) (*jose.JSONWebKey, error) {
	return k.verificationKey(ctx, source, func(set jose.JSONWebKeySet) (*jose.JSONWebKey, error) {
		return selectKey(set, kid)
	})
}

// VerificationKeyForAlgorithm is VerificationKey for a caller that knows the
// assertion's algorithm: among the keys matching kid it picks the one
// declaring alg, else one declaring nothing whose type fits alg's family,
// and refuses one declaring another alg (see selectKeyForAlgorithm). The
// refresh policy is VerificationKey's; a matched kid that cannot carry alg
// is ErrKeyAlgorithmMismatch and owes no refresh.
func (k *KeyResolver) VerificationKeyForAlgorithm(ctx context.Context, source Source, kid string, alg jose.SignatureAlgorithm) (*jose.JSONWebKey, error) {
	return k.verificationKey(ctx, source, func(set jose.JSONWebKeySet) (*jose.JSONWebKey, error) {
		return selectKeyForAlgorithm(set, kid, alg)
	})
}

// verificationKey is the resolution and unknown-kid refresh loop behind both
// selection rules; pick reports ErrKeyNotFound when the set lacks the kid.
func (k *KeyResolver) verificationKey(ctx context.Context, source Source, pick func(jose.JSONWebKeySet) (*jose.JSONWebKey, error)) (*jose.JSONWebKey, error) {
	if source.kind == sourceInline {
		// Inline sets have no upstream to refresh from, so an unknown kid is
		// terminal by construction and no rate limit applies.
		result, err := k.resolver.Resolve(ctx, source, CacheState{Document: nil, ETag: "", ExpiresAt: time.Time{}, RefreshedAt: time.Time{}, LastErrorAt: time.Time{}, LastError: "", Revision: ""})
		if err != nil {
			return nil, err
		}
		return pick(result.KeySet)
	}
	if err := source.checkTransportScope(); err != nil {
		k.logger.ErrorContext(ctx, "jwks source refused", attr.SlogURLFull(source.uri), attr.SlogError(err))
		return nil, err
	}

	result, err := k.resolveShared(ctx, source)
	if err != nil {
		return nil, err
	}

	key, err := pick(result.KeySet)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, ErrKeyNotFound) {
		return nil, err
	}

	// Unknown kid. If this resolution already consulted the upstream (a
	// fresh fetch or a 304 confirmation), the answer is current and
	// terminal; the result was stored, so follow-up probes fail from cache.
	if result.Outcome != CacheOutcomeCached {
		return nil, err
	}

	refreshed, err := k.refreshShared(ctx, source)
	if err != nil {
		return nil, err
	}
	return pick(refreshed.KeySet)
}

// resolveShared runs one cache-honouring resolution for a source, coalescing
// concurrent callers so a cold or expired entry costs a single upstream
// fetch however many verifications race on it. The cache is read inside the
// flight so every waiter shares the freshest stored state.
func (k *KeyResolver) resolveShared(ctx context.Context, source Source) (*Result, error) {
	return k.shared(ctx, "resolve\x00"+source.CacheKey(), func(ctx context.Context) (*Result, error) {
		state, err := k.cachedState(ctx, source)
		if err != nil {
			return nil, err
		}
		if len(state.Document) > 0 && !state.ExpiresAt.After(time.Now()) && recentTransientFailure(state) {
			return nil, ErrKeySetUnavailable
		}
		// The scope budget is charged by the resolver at the moment it
		// issues a request, so a warm entry costs nothing and every
		// consult costs exactly one, whichever cache condition caused it.
		resolved, err := k.resolver.ResolveWithFetchHook(ctx, source, state, k.fetchHook(source))
		if err != nil {
			if ctx.Err() != nil {
				return nil, flightExpired(err)
			}
			if !isFetchAdmissionError(err) {
				k.markConsultFailure(ctx, source, state, err)
			}
			return nil, err
		}
		k.store(ctx, source, state, resolved)
		return resolved, nil
	})
}

// shared runs fn once for every concurrent caller of key. The flight is
// detached from the callers' cancellation and bounded by sharedFlightTimeout,
// so a caller that hangs up returns at once without failing the others.
func (k *KeyResolver) shared(ctx context.Context, key string, fn func(context.Context) (*Result, error)) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("await key set flight: %w", err)
	}
	flight := k.group.DoChan(key, func() (result any, err error) {
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sharedFlightTimeout)
		defer cancel()
		// DoChan re-raises a panic on a goroutine nothing recovers, which would end the process.
		defer func() {
			if recovered := recover(); recovered != nil {
				k.logger.ErrorContext(flightCtx, "jwks key set flight panicked",
					attr.SlogError(fmt.Errorf("panic: %v", recovered)),
					attr.SlogErrorKind("panic"),
					attr.SlogErrorStack(string(debug.Stack())),
				)
				result, err = nil, fmt.Errorf("key set flight panicked: %w", ErrKeyResolverFault)
			}
		}()
		return fn(flightCtx)
	})
	return awaitFlight(ctx, flight)
}

// awaitFlight returns a shared flight's result to one caller, or the caller's
// own cancellation once it has hung up.
func awaitFlight(ctx context.Context, flight <-chan singleflight.Result) (*Result, error) {
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("await key set flight: %w", ctx.Err())
	case done := <-flight:
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("await key set flight: %w", err)
		}
		if done.Err != nil {
			return nil, done.Err
		}
		resolved, ok := done.Val.(*Result)
		if !ok {
			return nil, fmt.Errorf("unexpected key set flight result type %T", done.Val)
		}
		return resolved, nil
	}
}

// flightExpired reports a consult the shared flight's deadline ended. Only
// our own store and limiter calls can use up that time before the fetch's own
// timeout, so it is a key store failure, never the host's. The cause is kept
// as text only, so no sentinel blaming the host stays in the chain.
func flightExpired(err error) error {
	return fmt.Errorf("key set flight ran out of time (%s): %w: %w", err.Error(), ErrKeyStoreUnavailable, context.DeadlineExceeded)
}

// refreshShared runs the forced refresh behind the unknown-kid path,
// coalescing concurrent callers into one limiter charge and one fetch.
func (k *KeyResolver) refreshShared(ctx context.Context, source Source) (*Result, error) {
	return k.shared(ctx, "refresh\x00"+source.CacheKey(), func(ctx context.Context) (*Result, error) {
		state, err := k.cachedState(ctx, source)
		if err != nil {
			return nil, err
		}
		if recentTransientFailure(state) {
			if state.ExpiresAt.After(time.Now()) {
				if keys, parseErr := parseKeySet(state.Document); parseErr == nil {
					return &Result{Outcome: CacheOutcomeCached, KeySet: keys, Document: state.Document, ETag: state.ETag, TTL: 0}, nil
				}
			}
			return nil, ErrKeySetUnavailable
		}

		// The negative cache: an upstream consulted within the cooldown gave
		// a current answer, so serve the stored set for re-selection instead
		// of spending refresh budget. This is what a completed concurrent
		// refresh (in this process or another replica sharing a durable
		// cache) looks like from here, and also what an attacker probing
		// random kids sees after their first refresh.
		if !state.RefreshedAt.IsZero() && time.Since(state.RefreshedAt) < refreshCooldown {
			if keys, parseErr := parseKeySet(state.Document); parseErr == nil {
				return &Result{
					Outcome:  CacheOutcomeCached,
					KeySet:   keys,
					Document: state.Document,
					ETag:     state.ETag,
					TTL:      0,
				}, nil
			}
			// A stored document that no longer screens clean is not worth
			// protecting; fall through to the limiter and refresh.
		}

		refreshKey := source.uri
		if source.refreshNamespace != "" {
			refreshKey = source.refreshNamespace + "\x00" + source.uri
		}
		allowed, err := k.refreshLimiter.Allow(ctx, refreshKey)
		if err != nil {
			// A limiter store outage fails closed: rotation waits rather
			// than the refresh path running unthrottled.
			return nil, fmt.Errorf("key set refresh rate limiter: %w: %w", ErrKeyStoreUnavailable, oops.MarkStoreConnectionLost(err))
		}
		if !allowed.Allowed {
			k.logger.WarnContext(ctx, "jwks forced refresh denied by rate limiter",
				attr.SlogURLFull(source.uri),
				attr.SlogJWKSOrigin(source.origin),
			)
			return nil, fmt.Errorf("retry after %s: %w", allowed.RetryAfter, ErrRefreshRateLimited)
		}

		// Freshness is stripped so Resolve must consult the upstream; the
		// document and validator are kept so the consult can be a cheap 304
		// revalidation — which still proves the kid is genuinely unknown.
		forced := CacheState{
			Document:    state.Document,
			ETag:        state.ETag,
			ExpiresAt:   time.Time{},
			RefreshedAt: state.RefreshedAt,
			LastErrorAt: state.LastErrorAt,
			LastError:   state.LastError,
			Revision:    state.Revision,
		}
		// The scope budget is charged only once the per-source limiter has
		// admitted the refresh and the resolver is about to issue the
		// request. A refresh the source's own budget refuses therefore
		// costs the scope nothing, so unknown-kid probes against an
		// exhausted source cannot drain the budget its neighbours share.
		resolved, err := k.resolver.ResolveWithFetchHook(ctx, source, forced, k.fetchHook(source))
		if err != nil {
			// Persist a safe error category for an attempted consult. A
			// transient failure then suppresses repeated probes for the short
			// cooldown; a policy denial remains a hard failure on every call.
			// An expired flight and fetch-scope admission say nothing about
			// the host, so neither changes the recorded state.
			if ctx.Err() != nil {
				return nil, flightExpired(err)
			}
			if !isFetchAdmissionError(err) {
				k.markConsultFailure(ctx, source, state, err)
			}
			return nil, err
		}
		k.store(ctx, source, state, resolved)
		return resolved, nil
	})
}

// cachedState reads the stored state for a source and re-screens its
// validator instead of trusting it. Everything this package writes passes
// SanitizeETag today, but Cache is an interface and the state it returns
// crosses a process boundary: an implementation backed by durable storage
// shared across replicas may hold a value written under laxer rules than the
// ones now compiled in, and an unscreened tag would otherwise be replayed on
// the wire and re-persisted on every pass. Dropping it costs one
// unconditional refresh.
func (k *KeyResolver) cachedState(ctx context.Context, source Source) (CacheState, error) {
	state, err := k.cache.Get(ctx, source.CacheKey())
	if err != nil {
		return CacheState{Document: nil, ETag: "", ExpiresAt: time.Time{}, RefreshedAt: time.Time{}, LastErrorAt: time.Time{}, LastError: "", Revision: ""}, fmt.Errorf("read key set cache: %w: %w", ErrKeyStoreUnavailable, oops.MarkStoreConnectionLost(err))
	}
	state.ETag = httpcache.SanitizeETag(state.ETag, maxETagLength)
	return state, nil
}

// store persists a resolution that consulted the upstream. A Put failure is
// logged rather than propagated: the resolution in hand is valid and the
// verification it serves should not fail because storage hiccuped — the cost
// of the miss is a future refetch, which the limiter and cooldown already
// bound.
//
// prior is the stored state the resolution started from. The resolve and
// refresh flights do not coalesce with each other, so a slow fetch can
// complete after a concurrent flight already stored a fresher (possibly
// post-rotation) document. The atomic conditional write keeps that newer
// result when the state has changed since this resolution began. A failed
// consult may update only the error metadata while this successful fetch is
// in flight. If the fetch returned changed key material, reconcile only that
// material while preserving the newer failure marker and the original
// freshness bound; the in-flight response cannot prove it superseded the
// failed consult.
func (k *KeyResolver) store(ctx context.Context, source Source, prior CacheState, result *Result) {
	if result.Outcome != CacheOutcomeRefreshed && result.Outcome != CacheOutcomeNotModified {
		return
	}
	state := CacheState{
		Document:    result.Document,
		ETag:        result.ETag,
		ExpiresAt:   time.Now().Add(result.TTL),
		RefreshedAt: time.Now(),
		LastErrorAt: time.Time{},
		LastError:   "",
		Revision:    "",
	}
	written, err := k.cache.PutIfUnchanged(ctx, source.CacheKey(), prior, state)
	if err != nil {
		k.logCacheWriteFailure(ctx, source, err)
		return
	}
	if written {
		return
	}

	current, err := k.cachedState(ctx, source)
	if err != nil {
		k.logCacheWriteFailure(ctx, source, err)
		return
	}
	reconciled, ok := reconcileKeysAfterConsultFailure(prior, current, result)
	if !ok {
		return
	}
	_, err = k.cache.PutIfUnchanged(ctx, source.CacheKey(), current, reconciled)
	if err != nil {
		k.logCacheWriteFailure(ctx, source, err)
	}
}

func reconcileKeysAfterConsultFailure(prior, current CacheState, result *Result) (CacheState, bool) {
	if result.Outcome != CacheOutcomeRefreshed || bytes.Equal(result.Document, prior.Document) || !onlyConsultFailureChanged(prior, current) {
		return CacheState{Document: nil, ETag: "", ExpiresAt: time.Time{}, RefreshedAt: time.Time{}, LastErrorAt: time.Time{}, LastError: "", Revision: ""}, false
	}

	current.Document = result.Document
	current.ETag = result.ETag
	return current, true
}

func onlyConsultFailureChanged(prior, current CacheState) bool {
	successStateMatches := bytes.Equal(current.Document, prior.Document) &&
		current.ETag == prior.ETag &&
		current.ExpiresAt.Equal(prior.ExpiresAt) &&
		current.RefreshedAt.Equal(prior.RefreshedAt)
	failureStateChanged := !current.LastErrorAt.Equal(prior.LastErrorAt) || current.LastError != prior.LastError
	return successStateMatches && failureStateChanged
}

func (k *KeyResolver) logCacheWriteFailure(ctx context.Context, source Source, err error) {
	k.logger.WarnContext(ctx, "jwks key set cache write failed",
		attr.SlogURLFull(source.uri),
		attr.SlogJWKSOrigin(source.origin),
		attr.SlogError(err),
	)
}

// markConsultFailure records a safe reason and attempt time without changing
// the last successful fetch time. Only transient errors suppress another
// consult during the cooldown. The conditional write leaves a concurrent
// successful refresh intact; storage errors are logged rather than replacing
// the resolution error. The write gets its own time, so a failure that
// arrives just before the flight's deadline is still recorded.
func (k *KeyResolver) markConsultFailure(ctx context.Context, source Source, prior CacheState, consultErr error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), consultFailureMarkTimeout)
	defer cancel()
	reason := safeConsultFailureReason(consultErr)
	if marker, ok := k.cache.(ConsultFailureMarker); ok {
		if err := marker.MarkConsultFailure(ctx, source.CacheKey(), prior, time.Now(), reason); err != nil {
			k.logger.WarnContext(ctx, "jwks consult failure marker write failed",
				attr.SlogURLFull(source.uri), attr.SlogJWKSOrigin(source.origin), attr.SlogError(err))
		}
		return
	}
	marked := CacheState{
		Document:    prior.Document,
		ETag:        prior.ETag,
		ExpiresAt:   prior.ExpiresAt,
		RefreshedAt: prior.RefreshedAt,
		LastErrorAt: time.Now(),
		LastError:   reason,
		Revision:    prior.Revision,
	}
	_, err := k.cache.PutIfUnchanged(ctx, source.CacheKey(), prior, marked)
	if err != nil {
		k.logger.WarnContext(ctx, "jwks consult-failure cooldown write failed",
			attr.SlogURLFull(source.uri),
			attr.SlogJWKSOrigin(source.origin),
			attr.SlogError(err),
		)
	}
}
