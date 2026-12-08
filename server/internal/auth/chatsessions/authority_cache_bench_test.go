package chatsessions

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// Reader calls measure cache amplification, not SQL queries: no database is used.
func BenchmarkAuthorityCacheReaderCalls(b *testing.B) {
	for _, scenario := range []string{"hot", "cold", "distinct", "expiry", "churn"} {
		b.Run(scenario, func(b *testing.B) {
			clock := newAuthorityTestClock()
			var calls atomic.Int64
			newCache := func() *authorityCache {
				cache := newAuthorityCache(4)
				cache.now = clock.now
				cache.load = func(context.Context, authorityKey) (authorityObservation, error) {
					calls.Add(1)
					return authorityObservation{allowed: true, observedAt: clock.now()}, nil
				}
				return cache
			}
			cache := newCache()
			ctx := context.Background()
			key := authorityKey{organizationID: "hot"}
			if scenario == "hot" {
				if _, err := cache.get(ctx, key); err != nil {
					b.Fatal(err)
				}
			}
			if scenario == "churn" {
				for i := range authorityMaxEntries {
					if _, err := cache.get(ctx, authorityKey{organizationID: fmt.Sprintf("org-%d", i)}); err != nil {
						b.Fatal(err)
					}
				}
			}
			calls.Store(0)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				switch scenario {
				case "cold":
					cache = newCache()
				case "distinct":
					key.organizationID = fmt.Sprintf("org-%d", i)
				case "expiry":
					clock.advance(10 * time.Second)
				case "churn":
					key.organizationID = fmt.Sprintf("org-%d", (i+authorityMaxEntries)%(authorityMaxEntries+1))
				}
				if _, err := cache.get(ctx, key); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(calls.Load())/float64(b.N), "reader-calls/op")
		})
	}
}
