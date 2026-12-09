// Package sessionlifetime says how long a person's sign-ins and service connections
// keep working without them, and which deadlines force them to sign in again.
//
// Of ports the dashboard's connectionLifetime
// (client/dashboard/src/components/sessions/connection-lifetime.ts) rule for rule, and
// its tests replay that file's cases. The rest is built on it.
package sessionlifetime

import (
	"slices"
	"time"
)

// endingSoon is how close a deadline must be to read as ending soon, as on the dashboard.
const endingSoon = 24 * time.Hour

// Instant is a recorded time that may be absent or unreadable.
type Instant struct {
	at       time.Time
	recorded bool
	readable bool
}

// At is a readable recorded time.
func At(t time.Time) Instant { return Instant{at: t, recorded: true, readable: true} }

// Absent is a time that was not recorded.
func Absent() Instant { return Instant{at: time.Time{}, recorded: false, readable: false} }

// Unreadable is a recorded time that cannot be read.
func Unreadable() Instant { return Instant{at: time.Time{}, recorded: true, readable: false} }

// Maybe is At for a valid time, Absent otherwise.
func Maybe(t time.Time, valid bool) Instant {
	if !valid {
		return Absent()
	}
	return At(t)
}

func (i Instant) get() (time.Time, bool) { return i.at, i.readable }

// Kind is how a connection's life ends.
type Kind string

const (
	// KindUnknown is no readable expiry, so nothing can be said about its end.
	KindUnknown Kind = "unknown"
	// KindNever is an access token with no expiry and nothing that ends it.
	KindNever Kind = "never"
	// KindRefreshes renews on use with no end.
	KindRefreshes Kind = "refreshes"
	// KindRefreshesUntil renews on use until At.
	KindRefreshesUntil Kind = "refreshes-until"
	// KindExpires stops working at At and nothing renews it.
	KindExpires Kind = "expires"
	// KindEnded stopped working at At.
	KindEnded Kind = "ended"
)

// Lifetime is how long a service connection keeps working without the person.
type Lifetime struct {
	Kind Kind
	// At is the deadline, zero for unknown, never and refreshes.
	At time.Time
	// Soon reports a deadline within a day, for refreshes-until and expires.
	Soon bool
}

// Connection is the expiry a service connection records.
type Connection struct {
	AccessExpiresAt        Instant
	RefreshExpiresAt       Instant
	AuthorizationExpiresAt Instant
	HasRefreshToken        bool
	// IdleLimit is the service registration's inactivity limit, zero for none. A
	// connection unused that long stops working, so it has no set end.
	IdleLimit time.Duration
}

// Of is how long the connection keeps working. A connection with a refresh token
// renews its access on use, so its refresh token's deadline is the one that matters,
// and a refresh token with no expiry has none. Without one, the access token's expiry
// is the end. The authorization deadline, when present, caps both.
func Of(c Connection, now time.Time) Lifetime {
	authorization, hasAuthorization := c.AuthorizationExpiresAt.get()
	bounded := func(at time.Time) time.Time {
		if hasAuthorization && authorization.Before(at) {
			return authorization
		}
		return at
	}
	soon := func(at time.Time) bool { return at.Sub(now) <= endingSoon }
	if c.HasRefreshToken {
		refresh, hasRefresh := c.RefreshExpiresAt.get()
		if !hasRefresh || refresh.After(now) {
			deadline, hasDeadline := authorization, hasAuthorization
			if hasRefresh {
				deadline, hasDeadline = bounded(refresh), true
			}
			if !hasDeadline {
				return Lifetime{Kind: KindRefreshes, At: time.Time{}, Soon: false}
			}
			if !deadline.After(now) {
				return Lifetime{Kind: KindEnded, At: deadline, Soon: false}
			}
			return Lifetime{Kind: KindRefreshesUntil, At: deadline, Soon: soon(deadline)}
		}
		// A lapsed refresh token still leaves the access token it last minted.
	}
	if !c.AccessExpiresAt.recorded {
		if !hasAuthorization {
			return Lifetime{Kind: KindNever, At: time.Time{}, Soon: false}
		}
		if !authorization.After(now) {
			return Lifetime{Kind: KindEnded, At: authorization, Soon: false}
		}
		return Lifetime{Kind: KindExpires, At: authorization, Soon: soon(authorization)}
	}
	access, hasAccess := c.AccessExpiresAt.get()
	if !hasAccess {
		if hasAuthorization && !authorization.After(now) {
			return Lifetime{Kind: KindEnded, At: authorization, Soon: false}
		}
		return Lifetime{Kind: KindUnknown, At: time.Time{}, Soon: false}
	}
	deadline := bounded(access)
	if deadline.After(now) {
		return Lifetime{Kind: KindExpires, At: deadline, Soon: soon(deadline)}
	}
	return Lifetime{Kind: KindEnded, At: deadline, Soon: false}
}

// EndingSoon reports a connection that stops working within the day.
func EndingSoon(l Lifetime) bool {
	return (l.Kind == KindRefreshesUntil || l.Kind == KindExpires) && l.Soon
}

// Soonest is the lifetime whose deadline comes first; one with no deadline ranks last.
func Soonest(lifetimes []Lifetime) (Lifetime, bool) {
	if len(lifetimes) == 0 {
		return Lifetime{}, false //nolint:exhaustruct_v5 // The zero lifetime is the "none" signal.
	}
	rank := func(l Lifetime) time.Time {
		if l.At.IsZero() {
			return time.Unix(1<<62, 0)
		}
		return l.At
	}
	return slices.MinFunc(lifetimes, func(a, b Lifetime) int { return rank(a).Compare(rank(b)) }), true
}

// Reconnect is when the person has to connect to a service again.
type Reconnect struct {
	Kind ReconnectKind
	// At is the date for ReconnectBy, ReconnectMayEndBy and ReconnectEnded.
	At time.Time
	// Idle is the inactivity limit that also ends the connection, zero for none.
	Idle time.Duration
}

// ReconnectKind says what is known about the next time the person must connect again.
type ReconnectKind string

const (
	// ReconnectBy is a fixed date nothing extends.
	ReconnectBy ReconnectKind = "by"
	// ReconnectMayEndBy is the service's current limit, which renewing may extend.
	ReconnectMayEndBy ReconnectKind = "may_end_by"
	// ReconnectNoSetEnd is a connection that renews on its own with no set end.
	ReconnectNoSetEnd ReconnectKind = "no_set_end"
	// ReconnectEnded is a connection that already stopped.
	ReconnectEnded ReconnectKind = "ended"
	// ReconnectUnknown is a connection whose expiry cannot be read.
	ReconnectUnknown ReconnectKind = "unknown"
	// ReconnectIdle is a connection that ends after Idle without use, and otherwise renews.
	ReconnectIdle ReconnectKind = "idle"
)

// ReconnectOf is when the person must connect to the service again. An access token
// that renews is never a reason: Speakeasy renews it without them. The authorization
// deadline and an access token nothing renews are fixed dates. A refresh token's
// expiry can move when it renews, so it is only the current limit.
func ReconnectOf(c Connection, now time.Time) Reconnect {
	r := reconnectOf(c, now)
	if c.IdleLimit <= 0 || r.Kind == ReconnectEnded || r.Kind == ReconnectUnknown {
		return r
	}
	r.Idle = c.IdleLimit
	if r.Kind == ReconnectNoSetEnd {
		r.Kind = ReconnectIdle
	}
	return r
}

func reconnectOf(c Connection, now time.Time) Reconnect {
	l := Of(c, now)
	switch l.Kind {
	case KindEnded:
		return Reconnect{Kind: ReconnectEnded, At: l.At, Idle: 0}
	case KindExpires:
		return Reconnect{Kind: ReconnectBy, At: l.At, Idle: 0}
	case KindRefreshesUntil:
		if authorization, ok := c.AuthorizationExpiresAt.get(); ok && authorization.Equal(l.At) {
			return Reconnect{Kind: ReconnectBy, At: l.At, Idle: 0}
		}
		return Reconnect{Kind: ReconnectMayEndBy, At: l.At, Idle: 0}
	case KindNever, KindRefreshes:
		return Reconnect{Kind: ReconnectNoSetEnd, At: time.Time{}, Idle: 0}
	case KindUnknown:
		return Reconnect{Kind: ReconnectUnknown, At: time.Time{}, Idle: 0}
	}
	return Reconnect{Kind: ReconnectUnknown, At: time.Time{}, Idle: 0}
}
