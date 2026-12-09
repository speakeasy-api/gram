package sessionlifetime_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/sessionlifetime"
)

var now = time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)

func hours(n int) time.Time { return now.Add(time.Duration(n) * time.Hour) }

func at(n int) sessionlifetime.Instant { return sessionlifetime.At(hours(n)) }

var (
	absent     = sessionlifetime.Absent()
	unreadable = sessionlifetime.Unreadable()
)

// These are the cases of client/dashboard/src/components/sessions/connection-lifetime.test.ts,
// in its order, so the two rules cannot drift apart unnoticed.
func TestOfMatchesTheDashboard(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   sessionlifetime.Connection
		want sessionlifetime.Lifetime
	}{
		{"retains an earlier access expiry when authorization has also ended",
			sessionlifetime.Connection{AccessExpiresAt: at(-3), RefreshExpiresAt: absent, AuthorizationExpiresAt: at(-1), HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindEnded, At: hours(-3), Soon: false}},
		{"does not invent access validity from a future authorization deadline",
			sessionlifetime.Connection{AccessExpiresAt: unreadable, RefreshExpiresAt: absent, AuthorizationExpiresAt: at(1), HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindUnknown, At: time.Time{}, Soon: false}},
		{"rejects ended authorization even when access expiry is unreadable",
			sessionlifetime.Connection{AccessExpiresAt: unreadable, RefreshExpiresAt: absent, AuthorizationExpiresAt: at(-1), HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindEnded, At: hours(-1), Soon: false}},
		{"ends a refreshable connection at authorization rather than an older access token",
			sessionlifetime.Connection{AccessExpiresAt: at(-3), RefreshExpiresAt: at(24), AuthorizationExpiresAt: at(-1), HasRefreshToken: true},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindEnded, At: hours(-1), Soon: false}},
		{"ends authorization even when access and refresh tokens remain valid",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: at(24), AuthorizationExpiresAt: at(-1), HasRefreshToken: true},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindEnded, At: hours(-1), Soon: false}},
		{"bounds an otherwise non-expiring refresh grant by authorization",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: absent, AuthorizationExpiresAt: at(12), HasRefreshToken: true},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindRefreshesUntil, At: hours(12), Soon: true}},
		{"keeps an earlier access deadline than authorization",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: absent, AuthorizationExpiresAt: at(12), HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindExpires, At: hours(1), Soon: true}},
		{"reads a refresh token with no expiry as having no end",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: true},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindRefreshes, At: time.Time{}, Soon: false}},
		{"reads an access token with no expiry as having no end",
			sessionlifetime.Connection{AccessExpiresAt: absent, RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindNever, At: time.Time{}, Soon: false}},
		{"keeps a non-expiring access token working after its refresh token lapses",
			sessionlifetime.Connection{AccessExpiresAt: absent, RefreshExpiresAt: at(-1), AuthorizationExpiresAt: absent, HasRefreshToken: true},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindNever, At: time.Time{}, Soon: false}},
		{"ends a non-expiring access token at the authorization deadline",
			sessionlifetime.Connection{AccessExpiresAt: absent, RefreshExpiresAt: absent, AuthorizationExpiresAt: at(2), HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindExpires, At: hours(2), Soon: true}},
		{"ends a non-expiring access token at the authorization deadline (passed)",
			sessionlifetime.Connection{AccessExpiresAt: absent, RefreshExpiresAt: absent, AuthorizationExpiresAt: at(-2), HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindEnded, At: hours(-2), Soon: false}},
		{"ends a refreshing connection at its refresh token's expiry",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: at(24 * 30), AuthorizationExpiresAt: absent, HasRefreshToken: true},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindRefreshesUntil, At: hours(24 * 30), Soon: false}},
		{"ends a connection without a refresh token at its access expiry",
			sessionlifetime.Connection{AccessExpiresAt: at(5), RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindExpires, At: hours(5), Soon: true}},
		{"falls back to the access token once the refresh token has lapsed",
			sessionlifetime.Connection{AccessExpiresAt: at(2), RefreshExpiresAt: at(-1), AuthorizationExpiresAt: absent, HasRefreshToken: true},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindExpires, At: hours(2), Soon: true}},
		{"reports a connection whose last token has expired as ended",
			sessionlifetime.Connection{AccessExpiresAt: at(-3), RefreshExpiresAt: at(-2), AuthorizationExpiresAt: absent, HasRefreshToken: true},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindEnded, At: hours(-3), Soon: false}},
		{"says nothing about an end it cannot read",
			sessionlifetime.Connection{AccessExpiresAt: unreadable, RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: false},
			sessionlifetime.Lifetime{Kind: sessionlifetime.KindUnknown, At: time.Time{}, Soon: false}},
	} {
		require.Equal(t, tc.want, sessionlifetime.Of(tc.in, now), tc.name)
	}

	ending := sessionlifetime.Of(sessionlifetime.Connection{AccessExpiresAt: at(5), RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: false}, now)
	require.True(t, sessionlifetime.EndingSoon(ending))
	never := sessionlifetime.Of(sessionlifetime.Connection{AccessExpiresAt: absent, RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: false}, now)
	require.False(t, sessionlifetime.EndingSoon(never))
	ended := sessionlifetime.Of(sessionlifetime.Connection{AccessExpiresAt: at(-3), RefreshExpiresAt: at(-2), AuthorizationExpiresAt: absent, HasRefreshToken: true}, now)
	require.False(t, sessionlifetime.EndingSoon(ended))
}

func TestSoonestMatchesTheDashboard(t *testing.T) {
	t.Parallel()

	got, ok := sessionlifetime.Soonest([]sessionlifetime.Lifetime{
		{Kind: sessionlifetime.KindRefreshes, At: time.Time{}, Soon: false},
		{Kind: sessionlifetime.KindExpires, At: hours(48), Soon: false},
		{Kind: sessionlifetime.KindRefreshesUntil, At: hours(10), Soon: true},
	})
	require.True(t, ok)
	require.Equal(t, sessionlifetime.Lifetime{Kind: sessionlifetime.KindRefreshesUntil, At: hours(10), Soon: true}, got)
	_, ok = sessionlifetime.Soonest(nil)
	require.False(t, ok)
}

// Renewing an access token is never a reason to connect again; only fixed dates are dates.
func TestReconnectOf(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   sessionlifetime.Connection
		want sessionlifetime.Reconnect
	}{
		{"an access token that renews has no set end",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: true},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectNoSetEnd, At: time.Time{}, Idle: 0}},
		{"the authorization deadline is fixed",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: at(24 * 60), AuthorizationExpiresAt: at(24 * 7), HasRefreshToken: true},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectBy, At: hours(24 * 7), Idle: 0}},
		{"a refresh token's expiry is the current limit, which renewing may extend",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: at(24 * 30), AuthorizationExpiresAt: absent, HasRefreshToken: true},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectMayEndBy, At: hours(24 * 30), Idle: 0}},
		{"an access token nothing renews ends on its date",
			sessionlifetime.Connection{AccessExpiresAt: at(5), RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: false},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectBy, At: hours(5), Idle: 0}},
		{"an ended connection",
			sessionlifetime.Connection{AccessExpiresAt: at(-3), RefreshExpiresAt: at(-2), AuthorizationExpiresAt: absent, HasRefreshToken: true},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectEnded, At: hours(-3), Idle: 0}},
		{"no readable expiry",
			sessionlifetime.Connection{AccessExpiresAt: unreadable, RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: false},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectUnknown, At: time.Time{}, Idle: 0}},
		{"a registration's inactivity limit ends a renewing connection after it goes unused",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: true, IdleLimit: 24 * time.Hour},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectIdle, At: time.Time{}, Idle: 24 * time.Hour}},
		{"a fixed date keeps its date and adds the inactivity limit",
			sessionlifetime.Connection{AccessExpiresAt: at(1), RefreshExpiresAt: absent, AuthorizationExpiresAt: at(48), HasRefreshToken: true, IdleLimit: 24 * time.Hour},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectBy, At: hours(48), Idle: 24 * time.Hour}},
		{"no expiry at all",
			sessionlifetime.Connection{AccessExpiresAt: absent, RefreshExpiresAt: absent, AuthorizationExpiresAt: absent, HasRefreshToken: false},
			sessionlifetime.Reconnect{Kind: sessionlifetime.ReconnectNoSetEnd, At: time.Time{}, Idle: 0}},
	} {
		require.Equal(t, tc.want, sessionlifetime.ReconnectOf(tc.in, now), tc.name)
	}
}

func TestSignInLifetimeOf(t *testing.T) {
	t.Parallel()

	week := 7 * 24 * time.Hour
	for _, tc := range []struct {
		name string
		in   sessionlifetime.SignIn
		want sessionlifetime.SignInLifetime
	}{
		{"a fixed-duration sign-in ends on its absolute date; the access token is renewed",
			sessionlifetime.SignIn{Refreshable: true, RefreshExpiresAt: hours(24 * 30), ExpiresAt: hours(1), InactivityTimeout: 0, AbsoluteExpiresAt: at(24 * 30)},
			sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInBy, At: hours(24 * 30), Idle: 0, IdleUntil: time.Time{}, Legacy: false}},
		{"an inactivity limit ends it after a week unused, and by the absolute date at the latest",
			sessionlifetime.SignIn{Refreshable: true, RefreshExpiresAt: hours(24 * 7), ExpiresAt: hours(1), InactivityTimeout: week, AbsoluteExpiresAt: at(24 * 90)},
			sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInIdle, At: hours(24 * 90), Idle: week, IdleUntil: hours(24 * 7), Legacy: false}},
		{"an inactivity limit that reaches past the absolute date leaves only the date",
			sessionlifetime.SignIn{Refreshable: true, RefreshExpiresAt: hours(24 * 3), ExpiresAt: hours(1), InactivityTimeout: week, AbsoluteExpiresAt: at(24 * 3)},
			sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInBy, At: hours(24 * 3), Idle: 0, IdleUntil: time.Time{}, Legacy: false}},
		{"a legacy sign-in with no absolute date ends at its fixed refresh deadline",
			sessionlifetime.SignIn{Refreshable: true, RefreshExpiresAt: hours(24 * 14), ExpiresAt: hours(1), InactivityTimeout: 0, AbsoluteExpiresAt: absent},
			sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInBy, At: hours(24 * 14), Idle: 0, IdleUntil: time.Time{}, Legacy: true}},
		{"a sign-in unused past its inactivity limit has ended",
			sessionlifetime.SignIn{Refreshable: true, RefreshExpiresAt: hours(-2), ExpiresAt: hours(-3), InactivityTimeout: week, AbsoluteExpiresAt: at(24 * 30)},
			sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInEnded, At: hours(-2), Idle: 0, IdleUntil: time.Time{}, Legacy: false}},
		{"a sign-in past its absolute date has ended",
			sessionlifetime.SignIn{Refreshable: true, RefreshExpiresAt: hours(-1), ExpiresAt: hours(-1), InactivityTimeout: 0, AbsoluteExpiresAt: at(-1)},
			sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInEnded, At: hours(-1), Idle: 0, IdleUntil: time.Time{}, Legacy: false}},
		{"a sign-in with no refresh token ends with its access token",
			sessionlifetime.SignIn{Refreshable: false, RefreshExpiresAt: hours(24), ExpiresAt: hours(1), InactivityTimeout: 0, AbsoluteExpiresAt: absent},
			sessionlifetime.SignInLifetime{Kind: sessionlifetime.SignInBy, At: hours(1), Idle: 0, IdleUntil: time.Time{}, Legacy: true}},
	} {
		require.Equal(t, tc.want, sessionlifetime.SignInLifetimeOf(tc.in, now), tc.name)
	}
}
