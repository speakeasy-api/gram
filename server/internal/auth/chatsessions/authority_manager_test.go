package chatsessions

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

func TestManagerAuthorize_TokenExpiresDuringAuthorityRefresh(t *testing.T) {
	t.Parallel()
	redisServer := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	// The loader below supplies authority; this lazy pool is never queried.
	pool, err := pgxpool.New(t.Context(), "postgres://unused:unused@127.0.0.1:1/unused")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	mgr := NewManager(testenv.NewLogger(t), pool, redisClient, "test-secret", nil)
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	mgr.authority.timeout = 5 * time.Second
	mgr.authority.load = func(ctx context.Context, _ authorityKey) (authorityObservation, error) {
		close(started)
		select {
		case <-release:
			return authorityObservation{allowed: true}, nil
		case <-ctx.Done():
			return authorityObservation{}, ctx.Err()
		}
	}
	claims := ChatSessionClaims{OrgID: "test-org", ProjectID: uuid.NewString()}
	token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 2)
	require.NoError(t, err)
	validated, invalid, err := mgr.ValidateToken(t.Context(), token)
	require.NoError(t, err)
	require.False(t, invalid)
	type result struct {
		authenticated bool
		err           error
	}
	done := make(chan result, 1)
	go func() {
		ctx, err := mgr.Authorize(t.Context(), token)
		_, authenticated := contextvalues.GetAuthContext(ctx)
		done <- result{authenticated: authenticated, err: err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("authorization did not reach authority refresh")
	}
	// Wait only for this short-lived JWT, not for the ten-second authority TTL.
	timer := time.NewTimer(time.Until(validated.ExpiresAt.Time))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("test canceled before token expiry")
	}
	unblock()
	select {
	case got := <-done:
		var shareable *oops.ShareableError
		require.ErrorAs(t, got.err, &shareable)
		require.Equal(t, oops.CodeUnauthorized, shareable.Code)
		require.False(t, got.authenticated, "expired token must not establish an auth context")
	case <-time.After(5 * time.Second):
		t.Fatal("authorization did not finish after authority refresh")
	}
}

func TestManagerAuthorize_MalformedIDsDoNotReadAuthority(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"project", "key"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			redisServer := miniredis.RunT(t)
			redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
			t.Cleanup(func() { _ = redisClient.Close() })
			pool, err := pgxpool.New(t.Context(), "postgres://unused:unused@127.0.0.1:1/unused")
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			mgr := NewManager(testenv.NewLogger(t), pool, redisClient, "test-secret", nil)
			var reads atomic.Int64
			mgr.authority.load = func(context.Context, authorityKey) (authorityObservation, error) {
				reads.Add(1)
				return authorityObservation{allowed: true}, nil
			}
			claims := ChatSessionClaims{OrgID: "test-org", ProjectID: uuid.NewString()}
			if field == "project" {
				claims.ProjectID = "malformed"
			} else {
				claims.APIKeyID = "malformed"
			}
			token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
			require.NoError(t, err)
			ctx, err := mgr.Authorize(t.Context(), token)
			require.Error(t, err)
			_, authenticated := contextvalues.GetAuthContext(ctx)
			require.False(t, authenticated)
			require.Zero(t, reads.Load())
		})
	}
}
