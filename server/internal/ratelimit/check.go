package ratelimit

import (
	"context"
	"log/slog"
	"math"
	"net/netip"
	"strconv"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/tunnel/redisswitch"
)

// KeyFunc derives a request's bucket key from its context. ok is false when
// the request has no key and must not be limited.
type KeyFunc func(ctx context.Context) (key string, ok bool)

// WithKey sets how Check derives the bucket key from the request context.
func WithKey(keyFunc KeyFunc) Option {
	return func(l *Limiter) {
		l.keyFunc = keyFunc
	}
}

// unresolvedCallerKey is the one bucket ByCallerIP gives public requests whose
// address did not resolve, so hiding an address cannot escape the limit.
const unresolvedCallerKey = "unresolved"

// callerIPv6PrefixBits groups IPv6 callers by their /64, since one caller
// usually controls the whole prefix and could otherwise take a fresh bucket per
// address.
const callerIPv6PrefixBits = 64

// ByCallerIP keys a request by the caller's public address. ok is false for
// requests that carry no public address: traffic from the private network, and
// requests that skipped the public listener's address resolution. IPv6 callers
// share their /64, and public traffic whose address did not resolve shares one
// bucket.
func ByCallerIP(ctx context.Context) (key string, ok bool) {
	addr, resolved, public := callerAddr(ctx)
	switch {
	case !public:
		return "", false
	case !resolved:
		return unresolvedCallerKey, true
	case addr.Is6():
		return netip.PrefixFrom(addr, callerIPv6PrefixBits).Masked().String(), true
	default:
		return addr.String(), true
	}
}

// ByResolvedCallerIP is ByCallerIP without the shared bucket: a public request
// whose address did not resolve, or resolved only to the ingress proxy, is not
// limited, so an ingress that stops sending the address cannot pool every
// caller into one bucket. Check logs that case as an error.
func ByResolvedCallerIP(ctx context.Context) (key string, ok bool) {
	if unattributedCaller(ctx) {
		return "", false
	}
	return ByCallerIP(ctx)
}

// unattributedCaller reports a public request with no usable caller address.
func unattributedCaller(ctx context.Context) bool {
	addr, resolved, public := callerAddr(ctx)
	if !public {
		return false
	}
	if !resolved {
		return true
	}
	// A transport fallback to a private peer is the ingress proxy, not the caller.
	result, _ := requestip.FromContext(ctx)
	return result.Source == requestip.SourceTransport && (addr.IsPrivate() || addr.IsLinkLocalUnicast())
}

// callerAddr reads the public listener's resolution of the caller address.
// public is false for private-network traffic and for requests the public
// listener did not resolve; resolved is false when it ran but found no address.
func callerAddr(ctx context.Context) (addr netip.Addr, resolved, public bool) {
	if origin, ok := requestorigin.FromContext(ctx); ok && origin.Surface == requestorigin.SurfacePrivateNetwork {
		return netip.Addr{}, false, false
	}
	result, ok := requestip.FromContext(ctx)
	if !ok {
		return netip.Addr{}, false, false
	}
	addr = result.Addr.Unmap()
	return addr, addr.IsValid(), true
}

// LimitedError is Check's refusal. It wraps an oops rate_limit_exceeded error,
// so a plain handler returning it through the oops handlers answers 429. The
// handler does not set Retry-After: a plain handler reads RetryAfter with
// errors.As and sets it. A Goa endpoint cannot set it from a returned error,
// since MapErrors drops it: wrap its handler with WithRetryAfterHeader and
// call SetRetryAfter, or mount Middleware on the route.
type LimitedError struct {
	// Name is the limiter that refused the request.
	Name string

	// RetryAfter is how long until the caller's bucket has a token again.
	RetryAfter time.Duration

	// shareable maps the refusal to a 429 on the oops error path.
	shareable *oops.ShareableError
}

func (e *LimitedError) Error() string { return e.shareable.Error() }

func (e *LimitedError) Unwrap() error { return e.shareable }

// CheckResult is the outcome of Check.
type CheckResult struct {
	Result

	// Charged reports whether a token was taken from a bucket. It is false
	// when the check was skipped or failed open, which Allowed reports as true.
	Charged bool
}

const (
	// checkUnreadableWait bounds how long Check waits on a Redis switch it
	// cannot read, when the caller set no wait budget.
	checkUnreadableWait = time.Second

	// checkOverallWait bounds Check's Redis call when the caller set no wait
	// budget. Check fails open, so waiting out a long switch hold would only
	// delay a request that is let through anyway.
	checkOverallWait = 2 * time.Second
)

// Check charges one token to the bucket the limiter's KeyFunc picks for ctx.
// The only error it returns is a *LimitedError, when the bucket is empty.
// Everything else allows the request uncharged: a nil Limiter (no Redis), a
// request with no key, and a store outage, which fails open. A ctx without a
// redisswitch wait budget gets a short one. logAttrs are added to the refusal
// and outage log lines, which are capped at about one a second each. The
// refusal line carries the error id of the returned LimitedError, so callers
// answer with that error rather than logging their own.
func (l *Limiter) Check(ctx context.Context, logAttrs ...slog.Attr) (CheckResult, error) {
	allowed := CheckResult{Result: Result{Allowed: true, Remaining: 0, RetryAfter: 0}, Charged: false}
	if l == nil {
		return allowed, nil
	}
	if l.keyFunc == nil {
		l.recordUnenforced(ctx, unenforcedNoKeyFunc)
		l.missingKeyFunc.Do(func() {
			l.logger.ErrorContext(ctx, "rate limiter has no key function, allowing every request", attr.SlogRateLimitName(l.name))
		})
		return allowed, nil
	}
	key, ok := l.keyFunc(ctx)
	if !ok {
		if unattributedCaller(ctx) {
			l.recordUnenforced(ctx, unenforcedUnattributedCaller)
			if l.unresolvedLogs.Allow() {
				l.logger.LogAttrs(ctx, slog.LevelError, "caller address did not resolve, not rate limiting", l.logAttrs(logAttrs)...)
			}
		}
		return allowed, nil
	}

	if !redisswitch.HasWaitBudget(ctx) {
		var cancel context.CancelFunc
		ctx, cancel = redisswitch.WithWaitBudget(ctx, checkUnreadableWait, checkOverallWait)
		defer cancel()
	}

	res, err := l.Allow(ctx, key)
	switch {
	case err != nil:
		l.recordUnenforced(ctx, unenforcedStoreError)
		if l.outageLogs.Allow() {
			l.logger.LogAttrs(ctx, slog.LevelWarn, "rate limiter unavailable, allowing", l.logAttrs(logAttrs, attr.SlogError(err))...)
		}
		return allowed, nil
	case !res.Allowed:
		shareable := oops.C(oops.CodeRateLimitExceeded)
		if l.refusalMessage != "" {
			shareable = oops.E(oops.CodeRateLimitExceeded, nil, "%s", l.refusalMessage)
		}
		limited := &LimitedError{Name: l.name, RetryAfter: res.RetryAfter, shareable: shareable}
		refusalLogger := l.logger
		if !l.refusalLogs.Allow() {
			// Still marks the error's span treatment as handled.
			refusalLogger = discardLogger
		}
		_ = shareable.LogWarn(ctx, refusalLogger, l.logAttrs(logAttrs)...)
		return CheckResult{Result: res, Charged: false}, limited
	}
	return CheckResult{Result: res, Charged: true}, nil
}

// logAttrs builds a log line's attributes without writing into the caller's
// variadic slice.
func (l *Limiter) logAttrs(caller []slog.Attr, extra ...slog.Attr) []slog.Attr {
	attrs := make([]slog.Attr, 0, 1+len(caller)+len(extra))
	attrs = append(attrs, attr.SlogRateLimitName(l.name))
	attrs = append(attrs, caller...)
	return append(attrs, extra...)
}

// RetryAfterSeconds renders a Retry-After delay in whole seconds, never less
// than one.
func RetryAfterSeconds(d time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(d.Seconds()))))
}
