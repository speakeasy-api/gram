package chatsessions

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

type authoritySQLCounter struct{ queries atomic.Int64 }

func (c *authoritySQLCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.queries.Add(1)
	return ctx
}
func (*authoritySQLCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// BenchmarkAuthoritySQLNegativeCache measures actual readAuthority SQL against
// missing organizations in a disposable local database. It does not model the
// allowed-row query plan, production concurrency, or production pool safety.
// A burst operation comprises eight requests; scalar operations comprise one.
func BenchmarkAuthoritySQLNegativeCache(b *testing.B) {
	container, _, err := testenv.NewTestPostgres(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := container.Terminate(ctx); err != nil {
			b.Error(err)
		}
	})
	// No clone is needed: this benchmark owns this container, performs no writes,
	// and reads only its initialized empty template database.
	uri, err := container.ConnectionString(b.Context(), "sslmode=disable")
	if err != nil {
		b.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(uri)
	if err != nil {
		b.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = "gram"
	config.MaxConns = 4
	counter := &authoritySQLCounter{}
	config.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(b.Context(), config)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(pool.Close)
	if err := pool.Ping(b.Context()); err != nil {
		b.Fatal(err)
	}
	manager := &Manager{db: pool}

	for _, scenario := range []string{"hot", "cold_burst", "distinct_burst", "expiry_wave", "churn"} {
		b.Run(scenario, func(b *testing.B) {
			clock := newAuthorityTestClock()
			newCache := func() *authorityCache {
				// Deliberately exceed this benchmark pool's size to observe pool
				// waits. Production NewManager budgets at most a quarter (min 1).
				cache := newAuthorityCache(16)
				cache.now, cache.load = clock.now, manager.readAuthority
				return cache
			}
			cache := newCache()
			key := authorityKey{organizationID: "missing-benchmark-org"}
			get := func(k authorityKey) error {
				verdict, err := cache.get(b.Context(), k)
				if err == nil && verdict.allowed {
					return fmt.Errorf("missing organization unexpectedly allowed")
				}
				return err
			}
			width := 1
			if scenario == "cold_burst" || scenario == "distinct_burst" || scenario == "expiry_wave" {
				width = 8
			}
			if scenario == "hot" {
				before := counter.queries.Load()
				if err := get(key); err != nil {
					b.Fatal(err)
				}
				if got := counter.queries.Load() - before; got != 1 {
					b.Fatalf("cold denial executed %d SQL calls, want 1", got)
				}
			}
			if scenario == "churn" {
				for i := range authorityMaxEntries {
					if err := get(authorityKey{organizationID: fmt.Sprintf("missing-%d", i)}); err != nil {
						b.Fatal(err)
					}
				}
			}
			beforeQueries := counter.queries.Load()
			beforePool := pool.Stat()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				switch scenario {
				case "hot":
					if err := get(key); err != nil {
						b.Fatal(err)
					}
				case "churn":
					if err := get(authorityKey{organizationID: fmt.Sprintf("missing-%d", (i+authorityMaxEntries)%(authorityMaxEntries+1))}); err != nil {
						b.Fatal(err)
					}
				default:
					if scenario == "expiry_wave" {
						clock.advance(10 * time.Second)
					} else {
						cache = newCache()
					}
					start := make(chan struct{})
					errs := make(chan error, width)
					var wg sync.WaitGroup
					for j := range width {
						k := key
						if scenario != "cold_burst" {
							k.organizationID = fmt.Sprintf("missing-wave-%d", j)
						}
						wg.Go(func() { <-start; errs <- get(k) })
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
			}
			b.StopTimer()
			queries := counter.queries.Load() - beforeQueries
			afterPool := pool.Stat()
			expected := int64(b.N * width)
			if scenario == "hot" {
				expected = 0
			}
			if scenario == "cold_burst" {
				expected = int64(b.N)
			}
			if queries != expected {
				b.Fatalf("executed %d SQL calls, want %d", queries, expected)
			}
			b.ReportMetric(float64(width), "requests/op")
			b.ReportMetric(float64(queries)/float64(b.N), "sql-calls/op")
			b.ReportMetric(float64(afterPool.EmptyAcquireCount()-beforePool.EmptyAcquireCount())/float64(b.N), "pool-waits/op")
			b.ReportMetric(float64(afterPool.AcquireDuration()-beforePool.AcquireDuration())/float64(b.N), "pool-acquire-ns/op")
		})
	}
}
