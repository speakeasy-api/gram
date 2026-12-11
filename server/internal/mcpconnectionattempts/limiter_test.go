package mcpconnectionattempts

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func limiterAllows(limiter *onceLimiter, row Row, now time.Time) bool {
	return limiter.take(row, now).allowed
}

func limiterRow(organizationID, serverID, reason, subject string) Row {
	var row Row
	row.OrganizationID, row.ServerID, row.Step, row.Reason, row.SubjectURN = organizationID, serverID, StepInboundAuthorize.String(), reason, subject
	return row
}

func TestOnceLimiter_RepeatingKeyGetsABurstThenAboutOneAMinute(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		limiter := newOnceLimiter()
		row := limiterRow("org", "server", "invalid_request", "")
		for range onceKeyBurst {
			require.True(t, limiterAllows(limiter, row, time.Now()))
		}
		require.False(t, limiterAllows(limiter, row, time.Now()))

		time.Sleep(onceKeyInterval) //nolint:forbidigo // GG013: advances the synctest fake clock inside a synctest.Test bubble
		require.True(t, limiterAllows(limiter, row, time.Now()))
		require.False(t, limiterAllows(limiter, row, time.Now()))
	})
}

// A workload hammering the organization gateway gets a burst, then one row that keeps its subject
// and counts the refusals held back.
func TestOnceLimiter_PeopleOnlyRefusalsFoldPerSubject(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	row := limiterRow("org", "gateway", CodeOrganizationGatewayPeopleOnly.String(), "workload:"+uuid.NewString()+":repo:acme/app")
	row.Step = StepMCPRequest.String()
	const sent = 21
	allowed := 0
	for range sent {
		if limiterAllows(limiter, row, now) {
			allowed++
		}
	}
	require.Equal(t, onceKeyBurst, allowed)

	folded := limiter.pendingRows(now, true)
	require.Len(t, folded, 1)
	require.Equal(t, row.SubjectURN, folded[0].SubjectURN)
	require.Equal(t, uint32(sent-onceKeyBurst-1), folded[0].Repeats, "the row written stands for itself and the repeats")
}

func TestOnceLimiter_KeysAreSeparate(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	row := limiterRow("org", "server", "invalid_request", "user:a")
	for range onceKeyBurst {
		require.True(t, limiterAllows(limiter, row, now))
	}
	require.False(t, limiterAllows(limiter, row, now))

	require.True(t, limiterAllows(limiter, limiterRow("other-org", "server", "invalid_request", "user:a"), now))
	require.True(t, limiterAllows(limiter, limiterRow("org", "other-server", "invalid_request", "user:a"), now))
	require.True(t, limiterAllows(limiter, limiterRow("org", "server", "expired", "user:a"), now))
	require.True(t, limiterAllows(limiter, limiterRow("org", "server", "invalid_request", "user:b"), now))
	otherProvider := row
	otherProvider.ProviderHost = "login.example.com"
	require.True(t, limiterAllows(limiter, otherProvider, now), "one provider can't hold back another")
	otherMember := row
	otherMember.MemberID = "member"
	require.True(t, limiterAllows(limiter, otherMember, now), "one gateway member can't hold back another")
	otherStep := row
	otherStep.Step = StepInboundToken.String()
	require.True(t, limiterAllows(limiter, otherStep, now), "one stage can't hold back another")
}

// A public server gives every request a new anonymous subject, which must not earn a new key.
func TestOnceLimiter_AnonymousSubjectsShareAKey(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	allowed := 0
	for range onceKeyBurst * 3 {
		if limiterAllows(limiter, limiterRow("org", "server", "invalid_request", "anonymous:"+uuid.NewString()), now) {
			allowed++
		}
	}
	require.Equal(t, onceKeyBurst, allowed)
}

// Varied codes, servers and subjects can't escape the organization's ceiling.
func TestOnceLimiter_OrganizationCeilingAcrossKeys(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	allowed := 0
	for i := range onceOrgBurst * 3 {
		label := strconv.Itoa(i)
		if limiterAllows(limiter, limiterRow("org", "server-"+label, "code-"+label, "user:"+label), now) {
			allowed++
		}
	}
	require.Equal(t, onceOrgBurst, allowed)
	require.True(t, limiterAllows(limiter, limiterRow("other-org", "server", "invalid_request", ""), now), "one organization's flood leaves others alone")
}

// A noisy key can't use up the ceiling, so other rows in the organization still get through.
func TestOnceLimiter_AHeldBackKeySpendsNoCeiling(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	noisy := limiterRow("org", "server", "invalid_request", "")
	for range onceOrgBurst * 3 {
		limiterAllows(limiter, noisy, now)
	}

	allowed := 0
	for i := range onceOrgBurst * 2 {
		if limiterAllows(limiter, limiterRow("org", strconv.Itoa(i), "expired", ""), now) {
			allowed++
		}
	}
	require.Equal(t, onceOrgBurst-onceKeyBurst, allowed)
}

// A row the ceiling refused wasn't recorded, so its key keeps the token for later.
func TestOnceLimiter_ACeilingRefusalSpendsNoKeyToken(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	for i := range onceOrgBurst {
		require.True(t, limiterAllows(limiter, limiterRow("org", strconv.Itoa(i), "invalid_request", ""), now))
	}
	row := limiterRow("org", "quiet", "invalid_request", "")
	for range onceKeyBurst * 2 {
		require.False(t, limiterAllows(limiter, row, now))
	}

	later := now.Add(time.Second)
	for range onceKeyBurst {
		require.True(t, limiterAllows(limiter, row, later))
	}
	require.False(t, limiterAllows(limiter, row, later), "the key's own burst is still the limit")
}

func TestOnceLimiter_MemoryStaysBounded(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	for i := range onceMaxKeys + 1000 {
		limiterAllows(limiter, limiterRow("org-"+strconv.Itoa(i), "server", "invalid_request", ""), now)
	}
	require.Equal(t, onceMaxKeys, limiter.keys.Len())
	require.Equal(t, onceMaxOrgs, limiter.orgs.Len())
}

// Real attempts have proof of a flow, so a flood of Once rows can't hold them back.
func TestRecord_RealAttemptsAreUnaffectedByAOnceFlood(t *testing.T) {
	t.Parallel()

	conn := &slowConn{Conn: nil, delay: 0, sizes: nil}
	cfg := testConfig()
	cfg.queueSize = 4096
	recorder := newTestRecorder(t, conn, cfg)
	scope := testScope()

	const flood = 1000
	for range flood {
		recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
	}
	attempt := Begin(scope)
	const steps = 50
	for range steps {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}
	recorder.End(t.Context(), attempt, StepInboundConsent, CodeCanceled)
	require.NoError(t, recorder.Shutdown(t.Context()))

	written := 0
	for _, size := range conn.sizes {
		written += size
	}
	require.Equal(t, onceKeyBurst+1+steps+1, written, "the burst, one row for the held-back count, and every real step")
	require.Zero(t, recorder.droppedTotal(t), "held-back rows were written as the count, not lost")
}

// The check happens before the queue, without I/O, so a stalled writer can't hold it up.
func TestOnce_HeldBackRowsNeverBlockOrReachTheQueue(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	conn := &scriptedConn{Conn: nil, block: release, err: nil, prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.queueSize = onceKeyBurst * 2
	cfg.insertTimeout = time.Minute
	recorder := newTestRecorder(t, conn, cfg)
	scope := testScope()

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range 1000 {
			recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Once blocked")
	}
	require.Zero(t, recorder.dropped(t, dropRateLimited), "held-back rows are not lost")
	require.Zero(t, recorder.dropped(t, dropQueueFull))
}

func TestOnce_AHeldBackRowCountsNoStep(t *testing.T) {
	t.Parallel()

	recorder := newTestRecorder(t, clickhouseConn(t), testConfig())
	scope := testScope()
	for range onceKeyBurst + 2 {
		recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(onceKeyBurst+1), stepsCounted(t, recorder), "the burst and the row standing for the rest")
	require.Zero(t, recorder.dropped(t, dropRateLimited), "held-back rows are not lost")
}

func TestOnce_AHeldBackRowAfterShutdownIsCounted(t *testing.T) {
	t.Parallel()

	conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}}
	recorder := newTestRecorder(t, conn, testConfig())
	scope := testScope()
	for range onceKeyBurst + 1 {
		recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))
	// The row held back before shutdown is written by the final pass.
	require.Equal(t, int64(onceKeyBurst+1), conn.rows.Load()+conn.repeats.Load())

	require.False(t, recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest))
	require.Equal(t, int64(onceKeyBurst+1), conn.rows.Load()+conn.repeats.Load())
	require.Equal(t, int64(1), recorder.droppedTotal(t))
	require.Equal(t, int64(1), recorder.dropped(t, dropShutdown))
}

// A burst across keys stops at its share of the queue, leaving room for real attempts.
func TestOnce_LeavesTheQueueReserveForRealAttempts(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	conn := &scriptedConn{Conn: nil, block: release, err: errors.New("stalled"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.queueSize = 8
	cfg.maxBatch = 1
	cfg.insertTimeout = time.Minute
	recorder := newTestRecorder(t, conn, cfg)
	attempt := Begin(testScope())

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return conn.prepares.Load() == 1 }, 10*time.Second, time.Millisecond)

	for range 20 {
		recorder.Once(t.Context(), testScope(), StepInboundAuthorize, CodeInvalidRequest)
	}
	require.Zero(t, recorder.dropped(t, dropQueueReserve), "rows past the share are held back on their keys, not lost")
	require.Zero(t, recorder.dropped(t, dropRateLimited))
	recorder.limiter.mu.Lock()
	held := len(recorder.limiter.withPending)
	recorder.limiter.mu.Unlock()
	require.Equal(t, 14, held, "6 of 8 slots go to Once rows")

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	recorder.End(t.Context(), attempt, StepInboundConsent, CodeCanceled)
	require.Zero(t, recorder.dropped(t, dropQueueFull), "real attempts took the reserve")

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.Equal(t, int64(1), recorder.dropped(t, dropQueueFull), "real attempts aren't held back, only limited by the queue")
}

// Anyone can start an attempt, so a flood of new ones stops at the organization's ceiling.
func TestStart_AFloodStopsAtTheOrganizationCeiling(t *testing.T) {
	t.Parallel()

	conn := &slowConn{Conn: nil, delay: 0, sizes: nil}
	cfg := testConfig()
	cfg.queueSize = 4096
	recorder := newTestRecorder(t, conn, cfg)

	const flood = onceOrgBurst * 3
	for range flood {
		recorder.Start(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	}
	other := Begin(ServerScope("org-other", uuid.New(), uuid.New(), AppDCR))
	recorder.Start(t.Context(), other, StepInboundAuthorize, ResultAccepted)
	recorder.End(t.Context(), other, StepInboundConsent, CodeCanceled)
	require.NoError(t, recorder.Shutdown(t.Context()))

	written := 0
	for _, size := range conn.sizes {
		written += size
	}
	// The ceiling refills at 10 a second, so a slow loop may earn a few more.
	require.InDelta(t, onceOrgBurst+2, written, 5, "the ceiling, then another organization's whole attempt")
	require.Equal(t, int64(flood+2-written), recorder.dropped(t, dropRateLimited))
}

// New attempts stop at the same share of the queue Once rows have.
func TestStart_LeavesTheQueueReserveForAttemptsUnderWay(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	conn := &scriptedConn{Conn: nil, block: release, err: errors.New("stalled"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.queueSize = 8
	cfg.maxBatch = 1
	cfg.insertTimeout = time.Minute
	recorder := newTestRecorder(t, conn, cfg)
	attempt := Begin(testScope())

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return conn.prepares.Load() == 1 }, 10*time.Second, time.Millisecond)

	for range 20 {
		recorder.Start(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	}
	require.Equal(t, int64(14), recorder.dropped(t, dropQueueReserve), "6 of 8 slots go to new attempts")

	recorder.End(t.Context(), attempt, StepInboundConsent, CodeCanceled)
	require.Zero(t, recorder.dropped(t, dropQueueFull), "an attempt under way took the reserve")
}

// repeatsConn keeps each row's attempt count: one for the row, plus what it stands for.
type repeatsConn struct {
	driver.Conn

	rows    atomic.Int64
	repeats atomic.Int64

	mu     sync.Mutex
	traces []string
}

func (c *repeatsConn) PrepareBatch(context.Context, string, ...driver.PrepareBatchOption) (driver.Batch, error) {
	return &repeatsBatch{Batch: nil, conn: c}, nil
}

type repeatsBatch struct {
	driver.Batch

	conn *repeatsConn
}

func (b *repeatsBatch) Append(values ...any) error {
	b.conn.rows.Add(1)
	repeats, ok := values[len(values)-3].(uint32)
	if !ok {
		return errors.New("repeats is the third last column")
	}
	b.conn.repeats.Add(int64(repeats))
	traceID, ok := values[25].(string)
	if !ok {
		return errors.New("trace id is the 26th column")
	}
	b.conn.mu.Lock()
	b.conn.traces = append(b.conn.traces, traceID)
	b.conn.mu.Unlock()
	return nil
}

func (b *repeatsBatch) Send() error { return nil }

func (b *repeatsBatch) Abort() error { return nil }

// A burst that stops still reports: its rows plus their repeats add up to the true count.
func TestRepeats_ABurstThenSilenceAddsUp(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}}
		cfg := testConfig()
		cfg.queueSize = 4096
		cfg.repeatsInterval = time.Minute
		recorder := newRecorder(testenv.NewLogger(t), sdkmetric.NewMeterProvider(), conn, logsOn, cfg)
		scope := testScope()

		for range 100 {
			recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
		}
		time.Sleep(2 * time.Minute) //nolint:forbidigo // GG013: advances the synctest fake clock inside a synctest.Test bubble
		synctest.Wait()

		require.Equal(t, int64(onceKeyBurst+1), conn.rows.Load(), "no shutdown yet: the periodic pass reported the burst")
		require.Equal(t, int64(100), conn.rows.Load()+conn.repeats.Load())
		require.NoError(t, recorder.Shutdown(t.Context()))
		require.Equal(t, int64(100), conn.rows.Load()+conn.repeats.Load(), "nothing is counted twice")
	})
}

func TestRepeats_ShutdownFlushes(t *testing.T) {
	t.Parallel()

	conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}}
	cfg := testConfig()
	cfg.repeatsInterval = time.Hour
	recorder := newRecorder(testenv.NewLogger(t), sdkmetric.NewMeterProvider(), conn, logsOn, cfg)
	scope := testScope()
	for range 40 {
		recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(40), conn.rows.Load()+conn.repeats.Load())
	require.Zero(t, recorder.unfinished.Load())
}

func TestRepeats_TheNextAllowedRowCarriesTheCountThenZero(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	row := limiterRow("org", "server", "invalid_request", "")
	for range onceKeyBurst {
		require.Zero(t, limiter.take(row, now).repeats)
	}
	for range 7 {
		require.False(t, limiter.take(row, now).allowed)
	}

	later := now.Add(onceKeyInterval)
	decision := limiter.take(row, later)
	require.True(t, decision.allowed)
	require.Equal(t, uint32(7), decision.repeats)
	require.Empty(t, limiter.pendingRows(later, false), "the count went on that row")
	require.Zero(t, limiter.take(row, later.Add(onceKeyInterval)).repeats)
}

func TestRepeats_OrganizationCeilingCountsOnTheKey(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	for i := range onceOrgBurst {
		require.True(t, limiterAllows(limiter, limiterRow("org", strconv.Itoa(i), "invalid_request", ""), now))
	}
	row := limiterRow("org", "quiet", "invalid_request", "")
	require.False(t, limiterAllows(limiter, row, now))
	require.False(t, limiterAllows(limiter, row, now))

	later := now.Add(time.Second)
	decision := limiter.take(row, later)
	require.True(t, decision.allowed)
	require.Equal(t, uint32(2), decision.repeats)
}

func TestRepeats_QueueReservedRowsCountOnTheKey(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	row := limiterRow("org", "server", "invalid_request", "")
	require.Zero(t, limiter.holdBack(row, time.Now()).lost)
	require.Zero(t, limiter.holdBack(row, time.Now()).lost)

	rows := limiter.pendingRows(time.Now(), false)
	require.Len(t, rows, 1)
	require.Equal(t, uint32(1), rows[0].Repeats, "the row stands for itself and one more")
}

// A periodic pass respects the ceiling, and the last one at shutdown doesn't lose the count.
func TestRepeats_PeriodicPassStaysWithinTheCeiling(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	for i := range onceOrgBurst {
		require.True(t, limiterAllows(limiter, limiterRow("org", strconv.Itoa(i), "invalid_request", ""), now))
	}
	require.Zero(t, limiter.holdBack(limiterRow("org", "quiet", "invalid_request", ""), now).lost)

	require.Empty(t, limiter.pendingRows(now, false))
	require.Len(t, limiter.pendingRows(now, true), 1)
}

func TestRepeats_EvictionCountsWhatItLoses(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	first := limiterRow("org-first", "server", "invalid_request", "")
	for range 3 {
		require.Zero(t, limiter.holdBack(first, time.Now()).lost)
	}

	lost := 0
	now := time.Now()
	for i := range onceMaxKeys {
		lost += limiter.take(limiterRow("org-"+strconv.Itoa(i), "server", "invalid_request", ""), now).lost
	}
	require.Equal(t, 3, lost)
	require.Empty(t, limiter.pendingRows(now, true))
	require.LessOrEqual(t, len(limiter.withPending), onceMaxKeys)
}

func TestRecord_EvictedRepeatsCountInTheDropMetric(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: errors.New("refused"), prepares: atomic.Int64{}}
	cfg := testConfig()
	recorder := newTestRecorder(t, conn, cfg)
	recorder.limiter.lost = 4

	recorder.Once(t.Context(), testScope(), StepInboundAuthorize, CodeInvalidRequest)

	require.Equal(t, int64(4), recorder.dropped(t, dropRepeatsLost))
}

// Rows held back by the per-key limit are written as the next row's repeats, so none are lost.
func TestDropped_HeldBackThenFoldedIsNotADrop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}}
		recorder := newTestRecorder(t, conn, testConfig())
		scope := testScope()

		const held = 3
		for range onceKeyBurst + held {
			recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
		}
		time.Sleep(onceKeyInterval) //nolint:forbidigo // GG013: advances the synctest fake clock inside a synctest.Test bubble
		require.True(t, recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest))
		require.NoError(t, recorder.Shutdown(t.Context()))

		require.Equal(t, int64(onceKeyBurst+1), conn.rows.Load())
		require.Equal(t, int64(held), conn.repeats.Load(), "the next row carried the held-back count")
		require.Zero(t, recorder.droppedTotal(t))
	})
}

// A held-back row is lost only when its key is evicted, and counts once, as repeats_lost.
func TestDropped_HeldBackThenEvictedCountsOnce(t *testing.T) {
	t.Parallel()

	conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}}
	recorder := newTestRecorder(t, conn, testConfig())
	scope := testScope()

	for range onceKeyBurst + 1 {
		recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
	}
	for range onceMaxKeys {
		recorder.Once(t.Context(), testScope(), StepInboundAuthorize, CodeInvalidRequest)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(1), recorder.dropped(t, dropRepeatsLost))
	require.Equal(t, int64(1), recorder.droppedTotal(t), "the evicted row counts only as repeats_lost")
	require.Equal(t, int64(onceKeyBurst+1+onceMaxKeys), conn.rows.Load()+conn.repeats.Load()+1, "every other row was written")
}

// A Start row over the organization's ceiling is discarded, not held, so it counts as rate_limited.
func TestDropped_StartOverTheCeilingCountsOnce(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		conn := &slowConn{Conn: nil, delay: 0, sizes: nil}
		cfg := testConfig()
		cfg.queueSize = 4096
		recorder := newTestRecorder(t, conn, cfg)

		for range onceOrgBurst + 1 {
			recorder.Start(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
		}

		require.Equal(t, int64(1), recorder.dropped(t, dropRateLimited))
		require.Equal(t, int64(1), recorder.droppedTotal(t))
	})
}

// A row that carries repeats and is then lost counts every event it stood for.
func TestDropped_ALostRowCountsItsRepeats(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: errors.New("refused"), prepares: atomic.Int64{}}
	recorder := newTestRecorder(t, conn, testConfig())
	scope := testScope()

	const calls = onceKeyBurst + 3
	for range calls {
		recorder.Once(t.Context(), scope, StepInboundAuthorize, CodeInvalidRequest)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(calls), recorder.droppedTotal(t))
}

// Request methods fold apart, so a burst of one method never hides another; other details still fold together.
func TestOnceLimiter_RequestMethodsFoldApart(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	withOption := func(opt Option) Row {
		row := limiterRow("org", "server", "provider_rejected", "")
		opt.apply(&row)
		return row
	}
	initialize := withOption(RequestMethod("initialize"))
	for range onceKeyBurst {
		require.True(t, limiterAllows(limiter, initialize, now))
	}
	require.False(t, limiterAllows(limiter, initialize, now))
	require.True(t, limiterAllows(limiter, withOption(RequestMethod("tools_list")), now))
	require.True(t, limiterAllows(limiter, limiterRow("org", "server", "provider_rejected", ""), now), "a tool call folds apart from handshakes")

	detailed := withOption(Detail("first"))
	for range onceKeyBurst - 1 {
		require.True(t, limiterAllows(limiter, detailed, now))
	}
	require.False(t, limiterAllows(limiter, withOption(Detail("second")), now), "a free-form detail does not split the key")
}

// Causes fold apart, so a burst of one cause never hides another under its row.
func TestOnceLimiter_CausesFoldApart(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	withCause := func(cause string) Row {
		row := limiterRow("org", "server", "refresh_token_expired", "user:a")
		Cause(cause).apply(&row)
		return row
	}
	absolute := withCause("refresh_token_expired")
	for range onceKeyBurst {
		require.True(t, limiterAllows(limiter, absolute, now))
	}
	require.False(t, limiterAllows(limiter, absolute, now))
	idle := withCause("session_inactivity_expired")
	require.True(t, limiterAllows(limiter, idle, now), "another cause gets its own row")
	require.Equal(t, "session_inactivity_expired", idle.SubReason)
}

// Past the burst, one person's failures through two service connections fold apart, each under its own id.
func TestOnceLimiter_ServiceConnectionsFoldApart(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	first, second := uuid.New(), uuid.New()
	through := func(client uuid.UUID) Row {
		row := limiterRow("org", "server", "provider_rejected", "user:a")
		RemoteSessionClient(client).apply(&row)
		return row
	}
	for range onceKeyBurst {
		require.True(t, limiterAllows(limiter, through(first), now))
	}
	require.False(t, limiterAllows(limiter, through(first), now))
	for range onceKeyBurst {
		require.True(t, limiterAllows(limiter, through(second), now), "another service connection has its own burst")
	}
	for range 3 {
		require.False(t, limiterAllows(limiter, through(first), now))
		require.False(t, limiterAllows(limiter, through(second), now))
	}

	rows := limiter.pendingRows(now, true)
	require.Len(t, rows, 2)
	repeats := map[string]uint32{}
	for _, row := range rows {
		repeats[row.RemoteSessionClientID] = row.Repeats
	}
	require.Equal(t, map[string]uint32{first.String(): 3, second.String(): 2}, repeats)
}

// Two sign-in providers on one host fold apart, so a held-back row keeps its own provider.
func TestOnceLimiter_SignInProvidersFoldApart(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	first, second := uuid.New(), uuid.New()
	through := func(issuer uuid.UUID) Row {
		row := limiterRow("org", "server", "provider_rejected", "user:a")
		row.RemoteSessionIssuerID = issuer.String()
		return row
	}
	for range onceKeyBurst {
		require.True(t, limiterAllows(limiter, through(first), now))
	}
	require.False(t, limiterAllows(limiter, through(first), now))
	require.True(t, limiterAllows(limiter, through(second), now), "another provider has its own burst")
}

func clientRow(appKey, userAgent, address string) Row {
	row := limiterRow("org", "server", CodeCIMDAdmissionDenied.String(), "")
	row.AppKey = appKey
	row.client = requestClient{present: true, userAgent: userAgent, ipAddress: address, appFamily: "", reported: nil}
	return row
}

// Past the burst, two apps, clients or networks fold apart, so each stored row names its own.
func TestOnceLimiter_AppsClientsAndNetworksFoldApart(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	first := clientRow("dcr", "claude-code/2.0.1", "198.51.100.1")
	others := []Row{
		clientRow("other_metadata_url", "claude-code/2.0.1", "198.51.100.1"),
		clientRow("dcr", "claude-code/2.0.1", "198.51.100.2"),
		clientRow("dcr", "cursor/1.0", "198.51.100.1"),
		clientRow("dcr", "claude-code/2.0.2", "198.51.100.1"),
	}
	for range onceKeyBurst {
		require.True(t, limiterAllows(limiter, first, now))
	}
	require.False(t, limiterAllows(limiter, first, now))
	for _, other := range others {
		require.True(t, limiterAllows(limiter, other, now), "%s %s %s has its own burst", other.AppKey, other.client.userAgent, other.client.ipAddress)
	}

	same := clientRow("dcr", "claude-code/2.0.1 (cli)", "198.51.100.1")
	require.False(t, limiterAllows(limiter, same, now), "a User-Agent the writer reads the same way folds")
	rows := limiter.pendingRows(now, true)
	require.Len(t, rows, 1)
	require.Equal(t, uint32(1), rows[0].Repeats)
}

// A flood from ever new networks or clients can't take more than onceMaxClients keys for one row shape.
func TestOnceLimiter_ClientsPerShapeAreBounded(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	allowed := 0
	for i := range onceMaxClients * 10 {
		if limiterAllows(limiter, clientRow("dcr", "curl/8.0", "2001:db8::"+strconv.FormatInt(int64(i+1), 16)), now) {
			allowed++
		}
	}
	require.Equal(t, onceMaxClients+onceKeyBurst, allowed, "one row per place, then the shared key's burst")
	require.Equal(t, onceMaxClients+1, limiter.keys.Len())

	later := now.Add(onceClientIdle)
	require.True(t, limiterAllows(limiter, clientRow("dcr", "curl/8.0", "2001:db8::ffff"), later), "an idle place is free again")
	require.Equal(t, onceMaxClients+1, limiter.keys.Len(), "the idle client's key went with its place")
}

// A place whose client still has a held-back count is not given away, so the count is not lost.
func TestOnceLimiter_APlaceWithACountIsKept(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	address := func(i int) string { return "2001:db8::" + strconv.FormatInt(int64(i+1), 16) }
	for i := range onceMaxClients {
		for range onceKeyBurst + 1 {
			limiterAllows(limiter, clientRow("dcr", "curl/8.0", address(i)), now)
		}
	}
	later := now.Add(onceClientIdle)
	decision := limiter.take(clientRow("dcr", "curl/8.0", "2001:db8::ffff"), later)
	require.True(t, decision.overflow, "every place still holds a count")
	require.Equal(t, onceMaxClients+1, limiter.keys.Len())

	rows := limiter.pendingRows(later, true)
	require.Len(t, rows, onceMaxClients)
	for _, row := range rows {
		require.Equal(t, uint32(0), row.Repeats, "each held row is written")
	}
	require.False(t, limiter.take(clientRow("dcr", "curl/8.0", "2001:db8::fffe"), later).overflow, "a place whose count was written is free")
	require.Equal(t, onceMaxClients+1, limiter.keys.Len())
}

// Rows past a shape's places stand for many clients, so they keep none.
func TestOnceLimiter_OverflowRowsNameNoClient(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	admitted := func(userAgent, address string) Row {
		row := clientRow("dcr", userAgent, address)
		row.client.appFamily = FamilyClaudeAI
		return row
	}
	for i := range onceMaxClients {
		limiterAllows(limiter, admitted("curl/8.0", "2001:db8::"+strconv.FormatInt(int64(i+1), 16)), now)
	}
	for range onceKeyBurst + 2 {
		limiterAllows(limiter, admitted("python-requests/2.31", "198.51.100.9"), now)
	}
	rows := limiter.pendingRows(now, true)
	require.Len(t, rows, 1)
	require.False(t, rows[0].client.present)
	require.Empty(t, rows[0].client.ipAddress)
	(&Recorder{}).stampClient(&rows[0])
	require.Empty(t, rows[0].ClientFamily, "not even the catalog family its client id names")
	require.Empty(t, rows[0].DeviceKey)
	require.Equal(t, "dcr", rows[0].AppKey)
}

// Without a reported session, the key names the client the writer stores, so the catalog
// fallback can't spend places on versions the writer folds together.
func TestOnceLimiter_KeyReadsTheClientLikeTheWriter(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ userAgent, appFamily string }{
		"no request, catalog":    {"", FamilyClaudeAI},
		"unknown agent, catalog": {"weird-thing", FamilyClaudeAI},
		"hosted script":          {"curl/8.1", FamilyClaudeAI},
		"script, local catalog":  {"curl/8.1", FamilyClaudeCode},
		"named agent, catalog":   {"cursor/1.2", FamilyClaudeAI},
		"browser":                {"Mozilla/5.0", FamilyClaudeAI},
		"script, no catalog":     {"curl/8.1", ""},
	} {
		row := clientRow("dcr", tc.userAgent, "198.51.100.1")
		row.client.present = tc.userAgent != ""
		row.client.appFamily = tc.appFamily
		stamped := row
		(&Recorder{}).stampClient(&stamped)
		key := onceKeyOf(row)
		require.Equal(t, stamped.ClientFamily, key.client.family, name)
		require.Equal(t, stamped.ClientVersion, key.client.version, name)
	}

	limiter := newOnceLimiter()
	now := time.Now()
	for i := range onceMaxClients {
		row := clientRow("dcr", "curl/8."+strconv.Itoa(i), "198.51.100.1")
		row.client.appFamily = FamilyClaudeAI
		limiterAllows(limiter, row, now)
	}
	second := clientRow("dcr", "curl/8.0", "198.51.100.2")
	second.client.appFamily = FamilyClaudeAI
	require.False(t, limiter.take(second, now).overflow, "the runtime versions are one client")
}

// Overflow and rows that carry no client never share a key, so neither names the other's count.
func TestOnceLimiter_OverflowIsApartFromRowsWithNoClient(t *testing.T) {
	t.Parallel()

	limiter := newOnceLimiter()
	now := time.Now()
	for i := range onceMaxClients {
		limiterAllows(limiter, clientRow("dcr", "curl/8.0", "2001:db8::"+strconv.FormatInt(int64(i+1), 16)), now)
	}
	overflow := clientRow("dcr", "curl/8.0", "198.51.100.9")
	overflow.AttemptID = uuid.New()
	requestless := limiterRow("org", "server", CodeCIMDAdmissionDenied.String(), "")
	requestless.AppKey = "dcr"
	requestless.AttemptID = uuid.New()
	ReportedClient(func() (string, string) { return "cursor", "1.0" }).apply(&requestless)
	heldOverflow := limiter.holdBack(overflow, now)
	heldRequestless := limiter.holdBack(requestless, now)
	require.True(t, heldOverflow.overflow)
	require.NotEqual(t, heldOverflow.foldID, heldRequestless.foldID)

	rows := limiter.pendingRows(now, true)
	families := map[string]int{}
	for i := range rows {
		(&Recorder{}).stampClient(&rows[i])
		families[rows[i].ClientFamily]++
	}
	require.Equal(t, map[string]int{"": 1, FamilyCursor: 1}, families)
}

func traced(ctx context.Context, n int) (context.Context, string) {
	var id trace.TraceID
	id[0], id[15] = 1, byte(n)
	spanCtx := trace.NewSpanContext(trace.SpanContextConfig{TraceID: id, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled, TraceState: trace.TraceState{}, Remote: false})
	return trace.ContextWithSpanContext(ctx, spanCtx), id.String()
}

// A held-back row written by the periodic pass keeps the trace of the request it came from.
func TestRepeats_PeriodicRowCarriesItsTraceID(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}, mu: sync.Mutex{}, traces: nil}
		cfg := testConfig()
		cfg.repeatsInterval = time.Minute
		recorder := newRecorder(testenv.NewLogger(t), sdkmetric.NewMeterProvider(), conn, logsOn, cfg)
		scope := testScope()

		var last string
		for i := range onceKeyBurst + 3 {
			var ctx context.Context
			ctx, last = traced(t.Context(), i)
			recorder.Once(ctx, scope, StepInboundAuthorize, CodeInvalidRequest)
		}
		time.Sleep(2 * time.Minute) //nolint:forbidigo // GG013: advances the synctest fake clock inside a synctest.Test bubble
		synctest.Wait()

		conn.mu.Lock()
		traces := slices.Clone(conn.traces)
		conn.mu.Unlock()
		require.Len(t, traces, onceKeyBurst+1, "the burst, then one periodic row")
		require.NotContains(t, traces, "")
		require.Equal(t, last, traces[len(traces)-1], "the periodic row is the last held-back request")
		require.NoError(t, recorder.Shutdown(t.Context()))
	})
}

// The final pass at shutdown writes held-back rows with their traces too.
func TestRepeats_ShutdownRowCarriesItsTraceID(t *testing.T) {
	t.Parallel()

	conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}, mu: sync.Mutex{}, traces: nil}
	cfg := testConfig()
	cfg.repeatsInterval = time.Hour
	recorder := newRecorder(testenv.NewLogger(t), sdkmetric.NewMeterProvider(), conn, logsOn, cfg)
	scope := testScope()
	for i := range onceKeyBurst + 3 {
		ctx, _ := traced(t.Context(), i)
		recorder.Once(ctx, scope, StepInboundAuthorize, CodeInvalidRequest)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Len(t, conn.traces, onceKeyBurst+1)
	require.NotContains(t, conn.traces, "")
}
