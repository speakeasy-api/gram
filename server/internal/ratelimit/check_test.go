package ratelimit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/tunnel/redisswitch"
)

// fakeStore answers every take with result or err and records the keys taken
// and the contexts they were taken with.
type fakeStore struct {
	mu     sync.Mutex
	result Result
	err    error
	keys   []string
	ctxs   []context.Context
}

func (s *fakeStore) take(ctx context.Context, key string, _ Rate, _ int) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, key)
	s.ctxs = append(s.ctxs, ctx)
	return s.result, s.err
}

func (s *fakeStore) peek(context.Context, string, Rate) (Result, error) {
	return s.result, s.err
}

func (s *fakeStore) takenKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.keys...)
}

func (s *fakeStore) lastContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctxs[len(s.ctxs)-1]
}

func callerContext(t *testing.T, addr string) context.Context {
	t.Helper()
	return requestip.WithContext(t.Context(), requestip.Result{Addr: netip.MustParseAddr(addr), Source: requestip.SourceHeader})
}

func unresolvedContext(t *testing.T) context.Context {
	t.Helper()
	return requestip.WithContext(t.Context(), requestip.Result{Addr: netip.Addr{}, Source: requestip.SourceUnknown})
}

// logBuffer is a concurrency-safe sink for a JSON slog handler.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("buffer log line: %w", err)
	}
	return n, nil
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *logBuffer) lines() []map[string]any {
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(b.String()), "\n") {
		if line == "" {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err == nil {
			lines = append(lines, decoded)
		}
	}
	return lines
}

func captureLogger() (*slog.Logger, *logBuffer) {
	buf := &logBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

func TestCallerKeyFuncs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// addr is the resolved caller address; empty means unresolved.
		addr string
		// resolved records whether the public listener ran address resolution.
		resolved bool
		// private marks a request that arrived through the private network.
		private bool
		// transport marks an address that fell back to the connection peer.
		transport       bool
		wantKey         string
		wantOK          bool
		wantResolvedKey string
		wantResolvedOK  bool
	}{
		{name: "ipv4", addr: "203.0.113.7", resolved: true, wantKey: "203.0.113.7", wantOK: true, wantResolvedKey: "203.0.113.7", wantResolvedOK: true},
		{name: "mapped ipv4", addr: "::ffff:203.0.113.7", resolved: true, wantKey: "203.0.113.7", wantOK: true, wantResolvedKey: "203.0.113.7", wantResolvedOK: true},
		{name: "ipv6 shares its /64", addr: "2001:db8:1:2:aaaa:bbbb:cccc:dddd", resolved: true, wantKey: "2001:db8:1:2::/64", wantOK: true, wantResolvedKey: "2001:db8:1:2::/64", wantResolvedOK: true},
		{name: "unresolved", resolved: true, wantKey: "unresolved", wantOK: true, wantResolvedKey: "", wantResolvedOK: false},
		{name: "absent", wantKey: "", wantOK: false, wantResolvedKey: "", wantResolvedOK: false},
		{name: "private network", addr: "203.0.113.7", resolved: true, private: true, wantKey: "", wantOK: false, wantResolvedKey: "", wantResolvedOK: false},
		{name: "header private address", addr: "10.0.0.5", resolved: true, wantKey: "10.0.0.5", wantOK: true, wantResolvedKey: "10.0.0.5", wantResolvedOK: true},
		{name: "transport private address", addr: "10.0.0.5", resolved: true, transport: true, wantKey: "10.0.0.5", wantOK: true, wantResolvedKey: "", wantResolvedOK: false},
		{name: "transport link-local address", addr: "fe80::1", resolved: true, transport: true, wantKey: "fe80::/64", wantOK: true, wantResolvedKey: "", wantResolvedOK: false},
		{name: "transport loopback address", addr: "127.0.0.1", resolved: true, transport: true, wantKey: "127.0.0.1", wantOK: true, wantResolvedKey: "127.0.0.1", wantResolvedOK: true},
		{name: "transport public address", addr: "203.0.113.7", resolved: true, transport: true, wantKey: "203.0.113.7", wantOK: true, wantResolvedKey: "203.0.113.7", wantResolvedOK: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tt.resolved {
				result := requestip.Result{Addr: netip.Addr{}, Source: requestip.SourceUnknown}
				if tt.addr != "" {
					result = requestip.Result{Addr: netip.MustParseAddr(tt.addr), Source: requestip.SourceHeader}
				}
				if tt.transport {
					result.Source = requestip.SourceTransport
				}
				ctx = requestip.WithContext(ctx, result)
			}
			if tt.private {
				ctx = requestorigin.WithContext(ctx, requestorigin.Origin{Surface: requestorigin.SurfacePrivateNetwork})
			}

			key, ok := ByCallerIP(ctx)
			require.Equal(t, tt.wantOK, ok)
			require.Equal(t, tt.wantKey, key)

			key, ok = ByResolvedCallerIP(ctx)
			require.Equal(t, tt.wantResolvedOK, ok)
			require.Equal(t, tt.wantResolvedKey, key)
		})
	}
}

func TestCheckAllowedChargesCallerBucket(t *testing.T) {
	t.Parallel()

	store := &fakeStore{result: Result{Allowed: true, Remaining: 4, RetryAfter: 0}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP))

	res, err := limiter.Check(callerContext(t, "203.0.113.7"))
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.True(t, res.Charged)
	require.Equal(t, 4, res.Remaining)
	require.Equal(t, []string{"ratelimit:test:203.0.113.7"}, store.takenKeys())
}

func TestCheckRefusedReturnsLimitedError(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: 42 * time.Second}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(logger))

	res, err := limiter.Check(callerContext(t, "203.0.113.7"), attr.SlogHTTPRoute("/extra"))
	require.False(t, res.Allowed)
	require.False(t, res.Charged)

	limited, ok := errors.AsType[*LimitedError](err)
	require.True(t, ok)
	require.Equal(t, "test", limited.Name)
	require.Equal(t, 42*time.Second, limited.RetryAfter)

	shareable, ok := errors.AsType[*oops.ShareableError](err)
	require.True(t, ok)
	require.Equal(t, oops.CodeRateLimitExceeded, shareable.Code)

	lines := logs.lines()
	require.Len(t, lines, 1, "one log line per refusal")
	require.Equal(t, "WARN", lines[0]["level"])
	require.Equal(t, "test", lines[0]["gram.ratelimit.name"])
	require.Equal(t, "/extra", lines[0]["http.route"])
	require.Equal(t, shareable.AsGoa(t.Context()).ID, lines[0]["error.id"], "the refusal line carries the id the caller sees")
	require.NotContains(t, logs.String(), "203.0.113.7")
}

func TestCheckRefusalLogsAreCapped(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(logger))

	for range 20 {
		_, err := limiter.Check(callerContext(t, "203.0.113.7"))
		_, ok := errors.AsType[*LimitedError](err)
		require.True(t, ok, "every request is still refused")
	}
	require.Len(t, logs.lines(), 1)
}

func TestCheckStoreErrorFailsOpen(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: 0}, err: errors.New("redis down")}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(logger))

	for range 5 {
		res, err := limiter.Check(callerContext(t, "203.0.113.7"))
		require.NoError(t, err)
		require.True(t, res.Allowed)
		require.False(t, res.Charged)
	}
	lines := logs.lines()
	require.Len(t, lines, 1, "outage lines are capped")
	require.Equal(t, "rate limiter unavailable, allowing", lines[0]["msg"])
	require.NotContains(t, logs.String(), "203.0.113.7")
}

func TestCheckNilLimiterAllows(t *testing.T) {
	t.Parallel()

	var limiter *Limiter
	res, err := limiter.Check(callerContext(t, "203.0.113.7"))
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.False(t, res.Charged)
}

func TestCheckWithoutKeyAllows(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(logger))

	res, err := limiter.Check(t.Context())
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.False(t, res.Charged)
	require.Empty(t, store.takenKeys())
	require.Empty(t, logs.lines(), "a request the public listener did not resolve is not an error")
}

func TestCheckUnresolvedCallerLogsError(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByResolvedCallerIP), WithLogger(logger))

	for range 5 {
		res, err := limiter.Check(unresolvedContext(t))
		require.NoError(t, err)
		require.False(t, res.Charged)
	}
	require.Empty(t, store.takenKeys())
	lines := logs.lines()
	require.Len(t, lines, 1, "unresolved lines are capped")
	require.Equal(t, "ERROR", lines[0]["level"])
	require.Equal(t, "test", lines[0]["gram.ratelimit.name"])
}

func TestCheckProxyPeerLogsError(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByResolvedCallerIP), WithLogger(logger))

	ctx := requestip.WithContext(t.Context(), requestip.Result{Addr: netip.MustParseAddr("10.0.0.5"), Source: requestip.SourceTransport})
	res, err := limiter.Check(ctx)
	require.NoError(t, err)
	require.False(t, res.Charged)
	require.Empty(t, store.takenKeys())
	lines := logs.lines()
	require.Len(t, lines, 1)
	require.Equal(t, "ERROR", lines[0]["level"])
}

func TestCheckUnresolvedCallerSharesBucketByCallerIP(t *testing.T) {
	t.Parallel()

	store := &fakeStore{result: Result{Allowed: true, Remaining: 4, RetryAfter: 0}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP))

	_, err := limiter.Check(unresolvedContext(t))
	require.NoError(t, err)
	require.Equal(t, []string{"ratelimit:test:unresolved"}, store.takenKeys())
}

func TestCheckWithoutKeyFuncLogsOnce(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}}
	limiter := New(store, "test", PerMinute(5), WithLogger(logger))

	for range 3 {
		res, err := limiter.Check(callerContext(t, "203.0.113.7"))
		require.NoError(t, err)
		require.True(t, res.Allowed)
		require.False(t, res.Charged)
	}
	require.Empty(t, store.takenKeys())
	lines := logs.lines()
	require.Len(t, lines, 1)
	require.Equal(t, "ERROR", lines[0]["level"])
}

func TestCheckSetsShortWaitBudget(t *testing.T) {
	t.Parallel()

	store := &fakeStore{result: Result{Allowed: true, Remaining: 4, RetryAfter: 0}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP))

	_, err := limiter.Check(callerContext(t, "203.0.113.7"))
	require.NoError(t, err)

	ctx := store.lastContext()
	require.True(t, redisswitch.HasWaitBudget(ctx))
	deadline, ok := ctx.Deadline()
	require.True(t, ok)
	require.LessOrEqual(t, time.Until(deadline), checkOverallWait)
}

func TestCheckKeepsCallerWaitBudget(t *testing.T) {
	t.Parallel()

	store := &fakeStore{result: Result{Allowed: true, Remaining: 4, RetryAfter: 0}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP))

	budgetCtx, cancel := redisswitch.WithWaitBudget(callerContext(t, "203.0.113.7"), time.Second, time.Hour)
	defer cancel()
	_, err := limiter.Check(budgetCtx)
	require.NoError(t, err)

	deadline, ok := store.lastContext().Deadline()
	require.True(t, ok)
	require.Greater(t, time.Until(deadline), checkOverallWait, "the caller's longer budget is kept")
}

func TestWithLoggerNilKeepsDiscardLogger(t *testing.T) {
	t.Parallel()

	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(nil))

	_, err := limiter.Check(callerContext(t, "203.0.113.7"))
	_, ok := errors.AsType[*LimitedError](err)
	require.True(t, ok)
}

func TestRetryAfterSeconds(t *testing.T) {
	t.Parallel()

	require.Equal(t, "1", RetryAfterSeconds(0))
	require.Equal(t, "1", RetryAfterSeconds(10*time.Millisecond))
	require.Equal(t, "2", RetryAfterSeconds(1500*time.Millisecond))
	require.Equal(t, "60", RetryAfterSeconds(time.Minute))
}

// unenforcedCounts reads ratelimit.unenforced by reason, and the total of
// ratelimit.decisions.
func unenforcedCounts(t *testing.T, reader *sdkmetric.ManualReader) (map[string]int64, int64) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	byReason := map[string]int64{}
	var decisions int64
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				continue
			}
			for _, point := range sum.DataPoints {
				switch m.Name {
				case "ratelimit.unenforced":
					reason, _ := point.Attributes.Value("ratelimit.reason")
					byReason[reason.AsString()] += point.Value
				case "ratelimit.decisions":
					decisions += point.Value
				}
			}
		}
	}
	return byReason, decisions
}

func TestCheckCountsUnenforcedRequests(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	failing := New(&fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: 0}, err: errors.New("redis down")}, "failing", PerMinute(5), WithKey(ByCallerIP), WithMetrics(meterProvider))
	_, err := failing.Check(callerContext(t, "203.0.113.7"))
	require.NoError(t, err)

	resolved := New(&fakeStore{result: Result{Allowed: true, Remaining: 4, RetryAfter: 0}}, "resolved", PerMinute(5), WithKey(ByResolvedCallerIP), WithMetrics(meterProvider))
	_, err = resolved.Check(unresolvedContext(t))
	require.NoError(t, err)
	_, err = resolved.Check(t.Context())
	require.NoError(t, err, "a request the public listener did not see is not counted")
	_, err = resolved.Check(callerContext(t, "203.0.113.7"))
	require.NoError(t, err)

	unkeyed := New(&fakeStore{result: Result{Allowed: true, Remaining: 4, RetryAfter: 0}}, "unkeyed", PerMinute(5), WithMetrics(meterProvider))
	_, err = unkeyed.Check(callerContext(t, "203.0.113.7"))
	require.NoError(t, err)

	byReason, decisions := unenforcedCounts(t, reader)
	require.Equal(t, map[string]int64{"store_error": 1, "unattributed_caller": 1, "no_key_func": 1}, byReason)
	require.Equal(t, int64(1), decisions, "only the store decision is a decision")
}

func TestCheckRefusalMessage(t *testing.T) {
	t.Parallel()

	logger, logs := captureLogger()
	store := &fakeStore{result: Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}}
	limiter := New(store, "test", PerMinute(5), WithKey(ByCallerIP), WithLogger(logger), WithRefusalMessage("too many tries"))

	_, err := limiter.Check(callerContext(t, "203.0.113.7"))
	shareable, ok := errors.AsType[*oops.ShareableError](err)
	require.True(t, ok)
	require.Equal(t, oops.CodeRateLimitExceeded, shareable.Code)
	require.Equal(t, "too many tries", shareable.Error())
	lines := logs.lines()
	require.Len(t, lines, 1)
	require.Equal(t, "too many tries", lines[0]["msg"])
}
