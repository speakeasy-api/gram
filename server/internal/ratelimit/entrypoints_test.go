package ratelimit

import (
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestNewEntryPointsWithoutRedisAllows(t *testing.T) {
	t.Parallel()

	entryPoints := NewEntryPoints(nil, testenv.NewMeterProvider(t), testenv.NewLogger(t))
	require.Nil(t, entryPoints.ClientRegistration)
	require.Nil(t, entryPoints.Authorize)
	require.Nil(t, entryPoints.DashboardLogin)
	require.Nil(t, entryPoints.OrganizationCreation)

	_, err := entryPoints.ClientRegistration.Check(callerContext(t, "203.0.113.7"))
	require.NoError(t, err)
}

func TestNewEntryPointsBudgetsAndKeys(t *testing.T) {
	t.Parallel()

	// The client never connects: each case swaps in a fake store before any
	// command runs.
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:0"})
	t.Cleanup(func() { _ = client.Close() })
	entryPoints := NewEntryPoints(client, testenv.NewMeterProvider(t), testenv.NewLogger(t))

	tests := []struct {
		name     string
		limiter  *Limiter
		wantName string
		tokens   int
		interval time.Duration
		burst    int
		// sharesUnresolved reports whether unresolved callers share the
		// "unresolved" bucket (ByCallerIP) instead of going unlimited.
		sharesUnresolved bool
	}{
		{name: "client registration", limiter: entryPoints.ClientRegistration, wantName: "dcr_registration", tokens: 60, interval: time.Hour, burst: 30, sharesUnresolved: true},
		{name: "authorize", limiter: entryPoints.Authorize, wantName: "authorize", tokens: 30, interval: time.Minute, burst: 60, sharesUnresolved: false},
		{name: "dashboard login", limiter: entryPoints.DashboardLogin, wantName: "dashboard_login", tokens: 20, interval: time.Minute, burst: 40, sharesUnresolved: false},
		{name: "organization creation", limiter: entryPoints.OrganizationCreation, wantName: "organization_creation", tokens: 10, interval: 24 * time.Hour, burst: 3, sharesUnresolved: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.NotNil(t, tt.limiter)
			require.Equal(t, tt.wantName, tt.limiter.name)
			require.Equal(t, Rate{Tokens: tt.tokens, Interval: tt.interval, Burst: tt.burst}, tt.limiter.rate)

			// Each subtest owns its limiter, so swapping its store is safe.
			store := &fakeStore{result: Result{Allowed: true, Remaining: 1, RetryAfter: 0}}
			tt.limiter.store = store

			_, err := tt.limiter.Check(callerContext(t, "203.0.113.7"))
			require.NoError(t, err)
			_, err = tt.limiter.Check(callerContext(t, "2001:db8::1"))
			require.NoError(t, err)
			_, err = tt.limiter.Check(unresolvedContext(t))
			require.NoError(t, err)

			want := []string{"ratelimit:" + tt.wantName + ":203.0.113.7", "ratelimit:" + tt.wantName + ":2001:db8::/64"}
			if tt.sharesUnresolved {
				want = append(want, "ratelimit:"+tt.wantName+":unresolved")
			}
			require.Equal(t, want, store.takenKeys())
		})
	}
}
