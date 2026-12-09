package sessionlifetime

import "time"

// SignIn is what an app's sign-in to Speakeasy records about its limits.
type SignIn struct {
	// Refreshable reports a sign-in issued with a refresh token.
	Refreshable bool
	// RefreshExpiresAt is when the refresh token stops being accepted. With an
	// inactivity limit it moves each time the app renews; without one it is fixed.
	RefreshExpiresAt time.Time
	// ExpiresAt is when the access token expires. The app renews it on its own.
	ExpiresAt time.Time
	// InactivityTimeout is the sign-in's inactivity limit, zero for none.
	InactivityTimeout time.Duration
	// AbsoluteExpiresAt is the deadline no renewal extends, absent on sign-ins made
	// before it was recorded.
	AbsoluteExpiresAt Instant
}

// SignInKind is what is known about when the person must sign in again.
type SignInKind string

const (
	// SignInBy is a fixed date the person must sign in again by.
	SignInBy SignInKind = "by"
	// SignInIdle is a sign-in that ends after a time without use, and by a fixed date at the latest.
	SignInIdle SignInKind = "idle"
	// SignInEnded is a sign-in that already ended.
	SignInEnded SignInKind = "ended"
)

// SignInLifetime is when an app's sign-in to Speakeasy ends and the person must sign in again.
type SignInLifetime struct {
	Kind SignInKind
	// At is the fixed date for SignInBy and SignInIdle, and the end for SignInEnded.
	At time.Time
	// Idle is the inactivity limit for SignInIdle.
	Idle time.Duration
	// IdleUntil is when a SignInIdle sign-in ends if the app does not use it before then.
	IdleUntil time.Time
	// Legacy reports a sign-in that records no absolute deadline; its fixed date is its refresh deadline.
	Legacy bool
}

// SignInLifetimeOf is when the person must sign in again. The access token's expiry
// never is: the app renews it. A sign-in with no refresh token ends when its access
// token does, or at its authorization deadline if that is sooner.
func SignInLifetimeOf(s SignIn, now time.Time) SignInLifetime {
	absolute, recorded := s.AbsoluteExpiresAt.get()
	if !recorded {
		absolute = s.RefreshExpiresAt
	}
	legacy := !recorded
	if !s.Refreshable {
		end := s.RefreshExpiresAt
		if !s.ExpiresAt.IsZero() && s.ExpiresAt.Before(end) {
			end = s.ExpiresAt
		}
		if !end.After(now) {
			return SignInLifetime{Kind: SignInEnded, At: end, Idle: 0, IdleUntil: time.Time{}, Legacy: legacy}
		}
		return SignInLifetime{Kind: SignInBy, At: end, Idle: 0, IdleUntil: time.Time{}, Legacy: legacy}
	}
	end := absolute
	if s.RefreshExpiresAt.Before(end) {
		end = s.RefreshExpiresAt
	}
	if !end.After(now) {
		return SignInLifetime{Kind: SignInEnded, At: end, Idle: 0, IdleUntil: time.Time{}, Legacy: legacy}
	}
	if s.InactivityTimeout > 0 && s.RefreshExpiresAt.Before(absolute) {
		return SignInLifetime{Kind: SignInIdle, At: absolute, Idle: s.InactivityTimeout, IdleUntil: s.RefreshExpiresAt, Legacy: legacy}
	}
	return SignInLifetime{Kind: SignInBy, At: end, Idle: 0, IdleUntil: time.Time{}, Legacy: legacy}
}
