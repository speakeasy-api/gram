package chatsessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/cache"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"go.opentelemetry.io/otel/trace/noop"
)

// Counts all SQL including the real session user-block gate. Peak is
// client-observed overlapping queries, not server CPU parallelism.
type allowedBenchSQL struct{ queries, active, peak atomic.Int64 }

func (c *allowedBenchSQL) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.queries.Add(1)
	n := c.active.Add(1)
	for p := c.peak.Load(); n > p; p = c.peak.Load() {
		if c.peak.CompareAndSwap(p, n) {
			break
		}
	}
	return ctx
}
func (c *allowedBenchSQL) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	c.active.Add(-1)
}

type allowedBenchRedis struct{ commands atomic.Int64 }

func (c *allowedBenchRedis) DialHook(next redis.DialHook) redis.DialHook { return next }
func (c *allowedBenchRedis) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error { c.commands.Add(1); return next(ctx, cmd) }
}
func (c *allowedBenchRedis) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		c.commands.Add(int64(len(cmds)))
		return next(ctx, cmds)
	}
}

// BenchmarkAllowedAdmission uses disposable local Postgres and Redis, populated
// allowed rows, and NewManager's unchanged production load budget (4 of 16).
// E2E cases call Authorize: real JWT, Redis JTI, real session Manager user-block
// gate, and (no-key only) Redis epoch with known issuance and an older cutoff.
// authority cases isolate successful SQL authority pressure, NOT full admission.
// ns/op is per request for scalar cases and per 4/8/64-request burst otherwise;
// ns/request and all /request counters normalize bursts. These are averages,
// not percentiles. Local Docker results do not establish production latency.
func BenchmarkAllowedAdmission(b *testing.B) {
	ctx := b.Context()
	must := func(err error) {
		b.Helper()
		if err != nil {
			b.Fatal(err)
		}
	}
	pg, _, err := testenv.NewTestPostgres(ctx)
	must(err)
	b.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := pg.Terminate(c); err != nil {
			b.Error(err)
		}
	})
	rc, _, err := testenv.NewTestRedis(ctx)
	must(err)
	b.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := rc.Terminate(c); err != nil {
			b.Error(err)
		}
	})
	uri, err := pg.ConnectionString(ctx, "sslmode=disable")
	must(err)
	cfg, err := pgxpool.ParseConfig(uri)
	must(err)
	cfg.ConnConfig.RuntimeParams["search_path"] = "gram"
	cfg.MaxConns = 16
	sql := &allowedBenchSQL{}
	cfg.ConnConfig.Tracer = sql
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(err)
	b.Cleanup(pool.Close)
	addr, err := testenv.ContainerAddr(ctx, rc, "6379/tcp")
	must(err)
	r := redis.NewClient(&redis.Options{Addr: addr, Protocol: 2})
	b.Cleanup(func() { _ = r.Close() })
	redisCount := &allowedBenchRedis{}
	r.AddHook(redisCount)
	must(r.Ping(ctx).Err())
	logger := slog.New(slog.DiscardHandler)                                                               //nolint:forbidigo // Keep benchmark logging disabled even under -v; testenv.NewLogger requires *testing.T.
	sm := sessions.NewManager(logger, noop.NewTracerProvider(), pool, r, cache.SuffixNone, nil, nil, nil) //nolint:forbidigo // testenv.NewTracerProvider requires *testing.T, not *testing.B.
	newManager := func() *Manager { return NewManager(logger, pool, r, "benchmark-only-secret", sm) }
	_, err = orgrepo.New(pool).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{ID: "bench-org", Name: "Benchmark organization", Slug: "bench-org", Whitelisted: pgtype.Bool{Bool: true, Valid: true}})
	must(err)
	_, err = usersrepo.New(pool).UpsertUser(ctx, usersrepo.UpsertUserParams{ID: "bench-user", Email: "benchmark@example.invalid", DisplayName: "Benchmark user"})
	must(err)
	// Setup-only SQLc writes: 10,001 real project rows cross the actual LRU cap.
	keys := make([]authorityKey, authorityMaxEntries+1)
	for i := range keys {
		id := uuid.New()
		_, err = testrepo.New(pool).CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{ID: id, Name: fmt.Sprintf("Benchmark %d", i), Slug: fmt.Sprintf("bench-%d", i), OrganizationID: "bench-org"})
		must(err)
		keys[i] = authorityKey{organizationID: "bench-org", projectID: id}
	}
	apiKey, err := keysrepo.New(pool).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{OrganizationID: "bench-org", ProjectID: uuid.NullUUID{UUID: keys[0].projectID, Valid: true}, CreatedByUserID: "bench-user", Name: "Benchmark key", KeyPrefix: "bench", KeyHash: "benchmark-only-hash", Scopes: []string{"chat"}})
	must(err)
	sessionID := "benchmark-session"
	must(sm.StoreSessionIssuedAt(ctx, sessions.Session{SessionID: sessionID, UserID: "bench-user"}, time.Now()))
	must(sm.RaiseUserEpoch(ctx, "bench-user", time.Now().Add(-time.Hour)))
	issuer := newManager()
	tokens := map[string]string{}
	for _, kind := range []string{"key_user", "no_key_user"} {
		claims := ChatSessionClaims{OrgID: "bench-org", ProjectID: keys[0].projectID.String(), UserID: "bench-user", SessionID: &sessionID}
		if kind == "key_user" {
			claims.APIKeyID = apiKey.ID.String()
			claims.SessionID = nil
		}
		token, _, err := issuer.GenerateToken(ctx, claims, "https://example.invalid", 86400)
		must(err)
		tokens[kind] = token
	}
	report := func(b *testing.B, q, r0 int64, stat *pgxpool.Stat, width int) {
		b.Helper()
		requests := float64(b.N * width)
		b.ReportMetric(float64(sql.queries.Load()-q)/requests, "SQL/request")
		b.ReportMetric(float64(redisCount.commands.Load()-r0)/requests, "Redis-cmd/request")
		b.ReportMetric(float64(sql.peak.Load()), "peak-SQL")
		b.ReportMetric(float64(pool.Stat().EmptyAcquireCount()-stat.EmptyAcquireCount())/requests, "pool-waits/request")
		b.ReportMetric(float64(pool.Stat().EmptyAcquireWaitTime()-stat.EmptyAcquireWaitTime())/requests, "pool-wait-ns/request")
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/requests, "ns/request")
	}
	for _, kind := range []string{"key_user", "no_key_user"} {
		for _, scenario := range []string{"hot", "cold_same_key_burst8", "forced_miss_onequery_reference"} {
			b.Run("e2e/"+kind+"/"+scenario, func(b *testing.B) {
				m := newManager()
				token := tokens[kind]
				if _, err := m.Authorize(ctx, token); err != nil {
					b.Fatal(err)
				}
				width := 1
				if scenario == "cold_same_key_burst8" {
					width = 8
				}
				q, r0, stat := sql.queries.Load(), redisCount.commands.Load(), pool.Stat()
				sql.peak.Store(0)
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					// Identical Authorize semantics, but forced miss retains cache machinery
					// and includes purge cost. NOT the historical three-query implementation.
					if scenario != "hot" {
						m.authority.mu.Lock()
						m.authority.entries.Purge()
						m.authority.mu.Unlock()
					}
					if width == 1 {
						if _, err := m.Authorize(ctx, token); err != nil {
							b.Fatal(err)
						}
						continue
					}
					errs := make(chan error, width)
					start := make(chan struct{})
					var wg sync.WaitGroup
					for range width {
						wg.Go(func() { <-start; _, err := m.Authorize(ctx, token); errs <- err })
					}
					close(start)
					wg.Wait()
					close(errs)
					for err := range errs {
						if err != nil {
							b.Fatal(err)
						}
					}
				}
				b.StopTimer()
				report(b, q, r0, stat, width)
			})
		}
	}
	for _, scenario := range []string{"hot", "cold_same_key_burst8", "distinct_allowed", "distinct_allowed_burst4", "expiry_at_cap", "churn_at_cap", "churn_above_cap", "overload_distinct_burst64"} {
		b.Run("authority/"+scenario, func(b *testing.B) {
			m := newManager()
			get := func(k authorityKey) error {
				if scenario == "overload_distinct_burst64" {
					return m.checkAuthority(ctx, &ChatSessionClaims{OrgID: k.organizationID}, k.projectID)
				}
				v, err := m.authority.get(ctx, k)
				if err == nil && !v.allowed {
					return fmt.Errorf("allowed fixture denied")
				}
				return err
			}
			population := 1
			if scenario == "expiry_at_cap" || scenario == "churn_at_cap" {
				population = authorityMaxEntries
			}
			if scenario == "churn_above_cap" {
				population = len(keys)
			}
			// Real 10-second expiry remains: long runs can include natural refreshes.
			if scenario != "distinct_allowed" {
				for i := 0; i < population; i++ {
					if err := get(keys[i]); err != nil {
						b.Fatal(err)
					}
				}
			}
			width := 1
			if scenario == "cold_same_key_burst8" {
				width = 8
			}
			if scenario == "distinct_allowed_burst4" {
				width = 4
			}
			if scenario == "overload_distinct_burst64" {
				width = 64
			}
			var unavailable int
			q, r0, stat := sql.queries.Load(), redisCount.commands.Load(), pool.Stat()
			sql.peak.Store(0)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if width > 1 {
					m.authority.mu.Lock()
					m.authority.entries.Purge()
					m.authority.mu.Unlock()
				}
				if scenario == "expiry_at_cap" && i%population == 0 {
					// Deterministic expiry, not a sleep or altered SQL clock. The entry walk
					// is timed and explicitly included in this amortized expiry-wave cost.
					m.authority.mu.Lock()
					for _, k := range m.authority.entries.Keys() {
						v, _ := m.authority.entries.Peek(k)
						v.validUntil = time.Time{}
						m.authority.entries.Add(k, v)
					}
					m.authority.mu.Unlock()
				}
				if width == 1 {
					idx := i % population
					if scenario == "distinct_allowed" {
						idx = i % len(keys)
						m.authority.mu.Lock()
						m.authority.entries.Remove(keys[idx])
						m.authority.mu.Unlock()
					}
					if err := get(keys[idx]); err != nil {
						b.Fatal(err)
					}
					continue
				}
				errs := make(chan error, width)
				start := make(chan struct{})
				var wg sync.WaitGroup
				for j := range width {
					wg.Go(func() {
						<-start
						idx := 0
						if width == 64 || width == 4 {
							idx = j
						}
						errs <- get(keys[idx])
					})
				}
				close(start)
				wg.Wait()
				close(errs)
				for err := range errs {
					if err == nil {
						continue
					}
					var unavailableError *oops.ShareableError
					if width == 64 && errors.As(err, &unavailableError) && unavailableError.Code == oops.CodeUnavailable {
						unavailable++
						continue
					}
					b.Fatal(err)
				}
			}
			b.StopTimer()
			report(b, q, r0, stat, width)
			b.ReportMetric(float64(unavailable)/float64(b.N*width), "unavailable/request")
			b.ReportMetric(float64(m.authority.maxLoads), "load-budget")
		})
	}
}
