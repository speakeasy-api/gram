package mcpconnectionattempts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func testConfig() config {
	return config{
		table:         EventsTable,
		queueSize:     64,
		maxBatch:      8,
		flushInterval: 10 * time.Millisecond,
		insertTimeout: 10 * time.Second,

		logsCheckTimeout: 10 * time.Second,

		repeatsInterval: time.Hour,

		servedInterval:      5 * time.Minute,
		servedFlushInterval: 10 * time.Millisecond,
		servedFlushBudget:   10 * time.Second,
		servedTable:         lastServedTable,
	}
}

// logsCheck answers every logs check the same way.
type logsCheck struct {
	enabled bool
	err     error
	block   chan struct{}
	panics  bool
	checks  atomic.Int64
}

func (c *logsCheck) check(ctx context.Context, _ string) (bool, error) {
	c.checks.Add(1)
	if c.panics {
		panic("logs check panicked")
	}
	if c.block != nil {
		select {
		case <-c.block:
		case <-ctx.Done():
			return false, fmt.Errorf("logs check: %w", ctx.Err())
		}
	}
	return c.enabled, c.err
}

func logsOn(context.Context, string) (bool, error) {
	return true, nil
}

type testRecorder struct {
	*Recorder
	reader *sdkmetric.ManualReader
}

func newTestRecorder(t *testing.T, conn driver.Conn, cfg config) testRecorder {
	t.Helper()
	return newTestRecorderWithLogs(t, conn, logsOn, cfg)
}

func newTestRecorderWithLogs(t *testing.T, conn driver.Conn, logsEnabled func(context.Context, string) (bool, error), cfg config) testRecorder {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	recorder := newRecorder(testenv.NewLogger(t), provider, conn, logsEnabled, cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = recorder.Shutdown(ctx)
	})
	return testRecorder{Recorder: recorder, reader: reader}
}

func (r testRecorder) dropped(t *testing.T, reason dropReason) int64 {
	t.Helper()
	return r.counted(t, meterDropped, reason)
}

// counted sums a counter's points with reason as their drop reason, or every point for "".
func (r testRecorder) counted(t *testing.T, name string, reason dropReason) int64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	require.NoError(t, r.reader.Collect(t.Context(), &collected))
	var total int64
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, point := range sum.DataPoints {
				value, _ := point.Attributes.Value(attr.ConnectionDropReasonKey)
				if reason == "" || value.AsString() == string(reason) {
					total += point.Value
				}
			}
		}
	}
	return total
}

func (r testRecorder) droppedTotal(t *testing.T) int64 {
	t.Helper()

	var total int64
	for reason := range newDropCounters() {
		total += r.dropped(t, reason)
	}
	return total
}

func clickhouseConn(t *testing.T) driver.Conn {
	t.Helper()

	conn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	return conn
}

type storedRow struct {
	OrganizationID   string    `ch:"organization_id"`
	ProjectID        uuid.UUID `ch:"project_id"`
	AttemptID        uuid.UUID `ch:"attempt_id"`
	AttemptStartedAt time.Time `ch:"attempt_started_at"`
	ServerKind       string    `ch:"server_kind"`
	ServerID         string    `ch:"server_id"`
	Step             string    `ch:"step"`
	StepResult       string    `ch:"step_result"`
	Outcome          string    `ch:"outcome"`
	Reason           string    `ch:"reason"`
	WhoFixes         string    `ch:"who_fixes"`
	IsFinal          bool      `ch:"is_final"`
	SubjectURN       string    `ch:"subject_urn"`
	ProviderHost     string    `ch:"provider_host"`
	AppKey           string    `ch:"app_key"`
}

const selectRows = `
	SELECT organization_id, project_id, attempt_id, attempt_started_at, server_kind, server_id,
	       step, step_result, outcome, reason, who_fixes, is_final, subject_urn, provider_host, app_key
	FROM mcp_connection_events `

func readRows(t *testing.T, conn driver.Conn, attemptID uuid.UUID) []storedRow {
	t.Helper()

	var rows []storedRow
	require.NoError(t, conn.Select(t.Context(), &rows, selectRows+`WHERE attempt_id = ? ORDER BY event_time`, attemptID))
	return rows
}

func TestRecord_StepsLandWithTenantFieldsAndFeedTheRollup(t *testing.T) {
	t.Parallel()

	conn := clickhouseConn(t)
	recorder := newTestRecorder(t, conn, testConfig())
	attempt := Begin(testScope())
	subject := urn.NewUserSubject("user-test")

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	recorder.End(t.Context(), attempt, StepProviderSignIn, CodeProviderRateLimited,
		Provider("https://Login.Example.com:443/oauth"), Subject(&subject))
	require.NoError(t, recorder.Shutdown(t.Context()))

	rows := readRows(t, conn, attempt.ID())
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.Equal(t, attempt.scope.organizationID, row.OrganizationID)
		require.Equal(t, attempt.scope.projectID, row.ProjectID)
		require.Equal(t, serverKindMCP, row.ServerKind)
		require.Equal(t, attempt.scope.serverID.String(), row.ServerID)
		require.WithinDuration(t, attempt.StartedAt(), row.AttemptStartedAt, time.Microsecond)
		require.Equal(t, AppDCR.key, row.AppKey)
	}
	require.False(t, rows[0].IsFinal)
	require.Empty(t, rows[0].Outcome, "outcome is on the final step only")
	require.Equal(t, ResultAccepted.String(), rows[0].StepResult)

	require.True(t, rows[1].IsFinal)
	require.Equal(t, string(OutcomeFailed), rows[1].Outcome)
	require.Equal(t, "provider_rate_limited", rows[1].Reason)
	require.Equal(t, resultFailed.String(), rows[1].StepResult)
	require.Equal(t, string(WhoProvider), rows[1].WhoFixes)
	require.Equal(t, "login.example.com", rows[1].ProviderHost)
	require.Equal(t, subject.String(), rows[1].SubjectURN)

	var seen, ended, stepEvents uint64
	require.NoError(t, conn.QueryRow(t.Context(), `
		SELECT uniqExactMerge(attempts_seen), uniqExactMerge(attempts_ended), sum(step_events)
		FROM mcp_connection_attempt_summaries
		WHERE organization_id = ? AND project_id = ? AND server_id = ?`,
		attempt.scope.organizationID, attempt.scope.projectID, attempt.scope.serverID.String()).Scan(&seen, &ended, &stepEvents))
	require.Equal(t, uint64(1), seen)
	require.Equal(t, uint64(1), ended)
	require.Equal(t, uint64(2), stepEvents)
}

func TestRecord_OrganizationGatewayStoresNilProject(t *testing.T) {
	t.Parallel()

	conn := clickhouseConn(t)
	recorder := newTestRecorder(t, conn, testConfig())
	attempt := Begin(OrganizationGatewayScope("org-gateway-test", uuid.New(), AppDCR))

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.NoError(t, recorder.Shutdown(t.Context()))

	rows := readRows(t, conn, attempt.ID())
	require.Len(t, rows, 1)
	require.Equal(t, uuid.Nil, rows[0].ProjectID)
	require.Equal(t, "org-gateway-test", rows[0].OrganizationID)
}

func TestOnce_IsOneFinalRow(t *testing.T) {
	t.Parallel()

	conn := clickhouseConn(t)
	recorder := newTestRecorder(t, conn, testConfig())
	scope := testScope()

	recorder.Once(t.Context(), scope, StepMCPRequest, CodeInvalidBearerToken)
	require.NoError(t, recorder.Shutdown(t.Context()))

	var rows []storedRow
	require.NoError(t, conn.Select(t.Context(), &rows, selectRows+`WHERE organization_id = ? AND server_id = ?`, scope.organizationID, scope.serverID.String()))
	require.Len(t, rows, 1)
	require.True(t, rows[0].IsFinal)
	require.Equal(t, string(OutcomeFailed), rows[0].Outcome)
	require.Equal(t, string(WhoPerson), rows[0].WhoFixes)
}

func TestRowAt_OutcomeOnlyOnAFinalRow(t *testing.T) {
	t.Parallel()

	row, err := RowAt(Begin(testScope()), StepDiscoveryMember, CodeProviderRateLimited, false, time.Now())
	require.NoError(t, err)
	require.Empty(t, row.Outcome)
	require.False(t, row.IsFinal)
	require.Equal(t, "provider_rate_limited", row.Reason)
	require.Equal(t, string(WhoProvider), row.WhoFixes, "who fixes it stays on a non-final failure")
}

func TestRowAt_ResultEndsConnectedWithNoReason(t *testing.T) {
	t.Parallel()

	row, err := RowAt(Begin(testScope()), StepProviderRefresh, ResultRefreshed, true, time.Now())
	require.NoError(t, err)
	require.Equal(t, ResultRefreshed.String(), row.StepResult)
	require.Empty(t, row.Reason, "the reason column is empty for success")
	require.Empty(t, row.WhoFixes)
	require.Equal(t, string(OutcomeConnected), row.Outcome)
}

func TestRowAt_CatalogSetsTheFailureResult(t *testing.T) {
	t.Parallel()

	cases := []struct {
		code Code
		want Result
	}{
		{CodeNeedsSignIn, resultNeedsSignIn},
		{CodeConsentNotApproved, resultNeedsConsent},
		{CodeMemberToolsMissing, resultPartial},
		{CodeCanceled, resultDeclined},
		{CodePolicyBlocked, resultPolicyBlocked},
		{CodeRedirectHostDenied, resultPolicyBlocked},
		{CodeRefreshedUnverified, ResultRefreshed},
	}
	for _, tc := range cases {
		t.Run(tc.code.String(), func(t *testing.T) {
			t.Parallel()

			row, err := RowAt(Begin(testScope()), StepMCPRequest, tc.code, false, time.Now())
			require.NoError(t, err)
			require.Equal(t, tc.want.String(), row.StepResult)
		})
	}
}

// Nothing in the catalog can write abandoned: readers derive it.
func TestRecord_AbandonedCannotBeWritten(t *testing.T) {
	t.Parallel()

	for name, meaning := range catalog {
		require.NotEqual(t, OutcomeAbandoned, meaning.Outcome, name)
	}
}

func TestRowAt_RefusesWhatBreaksTheTableContract(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		attempt Attempt
		step    Step
		what    Happened
	}{
		{"not started", NoAttempt, StepInboundToken, ResultCodeIssued},
		{"no organization", Begin(ServerScope("", uuid.New(), uuid.New(), AppDCR)), StepInboundToken, ResultCodeIssued},
		{"no server", Begin(ServerScope("org-test", uuid.New(), uuid.Nil, AppDCR)), StepInboundToken, ResultCodeIssued},
		{"server with no project", Begin(ServerScope("org-test", uuid.Nil, uuid.New(), AppDCR)), StepInboundToken, ResultCodeIssued},
		{"gateway with no project", Begin(GatewayScope("org-test", uuid.Nil, uuid.New(), AppDCR)), StepInboundToken, ResultCodeIssued},
		{"toolset with no project", Begin(ToolsetScope("org-test", uuid.Nil, uuid.New(), AppDCR)), StepInboundToken, ResultCodeIssued},
		{"zero step", Begin(testScope()), Step{}, ResultCodeIssued},
		{"nothing happened", Begin(testScope()), StepInboundToken, nil},
		{"zero result", Begin(testScope()), StepInboundToken, Result{}},
		{"zero code", Begin(testScope()), StepInboundToken, Code{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := RowAt(tc.attempt, tc.step, tc.what, true, time.Now())
			require.ErrorIs(t, err, errInvalidEvent)
		})
	}
}

// A raw provider message never reaches a label column, and the row is kept.
func TestRowAt_RawTextInALabelIsLeftOut(t *testing.T) {
	t.Parallel()

	row, err := RowAt(Begin(testScope()), StepProviderToken, CodeProviderServerError, true, time.Now(),
		Detail("upstream said: invalid token abc123 for user a@example.com"), Grant("not a grant type"))
	require.NoError(t, err)
	require.Empty(t, row.SubReason)
	require.Empty(t, row.GrantType)
	require.Equal(t, "provider_server_error", row.Reason)

	row, err = RowAt(Begin(testScope()), StepMCPRequest, CodeInvalidBearerToken, true, time.Now(), Detail("org_lookup_failed"), Grant("authorization_code"))
	require.NoError(t, err)
	require.Equal(t, "org_lookup_failed", row.SubReason)
	require.Equal(t, "authorization_code", row.GrantType)
}

func TestOptions_AreSafeOnNilAndZero(t *testing.T) {
	t.Parallel()

	row, err := RowAt(Begin(testScope()), StepMCPRequest, ResultAllowed, false, time.Now(),
		Option{apply: nil}, Subject(nil), Member(uuid.Nil), Provider(""), RemoteSession(uuid.Nil), UserSession(uuid.Nil), AuthClient(uuid.Nil))
	require.NoError(t, err)
	require.Empty(t, row.SubjectURN)
	require.Empty(t, row.MemberID)
	require.Empty(t, row.ProviderHost)
	require.Empty(t, row.RemoteSessionID)
}

func TestRecord_InvalidEventIsCountedNotWritten(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}
	recorder := newTestRecorder(t, conn, testConfig())

	recorder.Step(t.Context(), Begin(testScope()), StepInboundToken, nil)
	recorder.Once(t.Context(), ServerScope("", uuid.New(), uuid.New(), AppDCR), StepInboundToken, ResultCodeIssued)
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(2), recorder.dropped(t, dropInvalidEvent))
	require.Zero(t, conn.prepares.Load())
}

// A login that is no connection attempt, such as a provider setup, records nothing.
func TestRecord_ZeroAttemptDoesNothing(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}
	recorder := newTestRecorder(t, conn, testConfig())

	recorder.End(t.Context(), NoAttempt, StepInboundToken, ResultCodeIssued)
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Zero(t, recorder.dropped(t, dropInvalidEvent))
	require.Zero(t, conn.prepares.Load())
}

// A code-first rollout reaches real ClickHouse before the migration does.
func TestRecord_MissingTableDropsAndCounts(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.table = "mcp_connection_events_not_migrated_yet"
	recorder := newTestRecorder(t, clickhouseConn(t), cfg)
	attempt := Begin(testScope())

	for range 3 {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(3), recorder.dropped(t, dropTableMissing))
}

// A table its migration has not reached yet still takes every row, without failed_elsewhere.
func TestRecord_MissingFailedElsewhereColumnStillWrites(t *testing.T) {
	t.Parallel()

	conn := clickhouseConn(t)
	table := "mcp_connection_events_before_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	require.NoError(t, conn.Exec(t.Context(), "CREATE TABLE "+table+" AS "+EventsTable))
	require.NoError(t, conn.Exec(t.Context(), "ALTER TABLE "+table+" DROP COLUMN failed_elsewhere"))
	t.Cleanup(func() { _ = conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+table) })

	cfg := testConfig()
	cfg.table = table
	recorder := newTestRecorder(t, conn, cfg)
	attempt := Begin(testScope())
	for range 3 {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, CodeInternalError, FailedAt(ElsewhereSpeakeasy))
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	var written uint64
	require.NoError(t, conn.QueryRow(t.Context(), "SELECT count() FROM "+table+" WHERE attempt_id = ?", attempt.ID()).Scan(&written))
	require.Equal(t, uint64(3), written)
	require.Zero(t, recorder.droppedTotal(t))
	require.Equal(t, int64(3), recorder.counted(t, meterWithoutFailedElsewhere, ""))
}

// Every path that records an unreadable stored sign-in names Speakeasy, and it stays the person's to fix.
func TestRowAt_UnreadableStoredSignInIsSpeakeasys(t *testing.T) {
	t.Parallel()

	for _, opts := range [][]Option{nil, {FailedElsewhere()}} {
		row, err := RowAt(Begin(testScope()), StepMCPRequest, CodeStoredSignInUnreadable, true, time.Now(), opts...)
		require.NoError(t, err)
		require.Equal(t, ElsewhereSpeakeasy.String(), row.FailedElsewhere)
		require.Equal(t, string(WhoPerson), row.WhoFixes)
	}
	other, err := RowAt(Begin(testScope()), StepMCPRequest, CodeProviderServerError, true, time.Now())
	require.NoError(t, err)
	require.Empty(t, other.FailedElsewhere)
}

// scriptedConn stands in for a ClickHouse that stalls or refuses. Real
// ClickHouse cannot be made to stall on demand from a test.
type scriptedConn struct {
	driver.Conn

	block    chan struct{}
	err      error
	prepares atomic.Int64
}

func (c *scriptedConn) PrepareBatch(ctx context.Context, _ string, _ ...driver.PrepareBatchOption) (driver.Batch, error) {
	c.prepares.Add(1)
	if c.block != nil {
		select {
		case <-c.block:
		case <-ctx.Done():
			return nil, fmt.Errorf("prepare batch: %w", ctx.Err())
		}
	}
	if c.err == nil {
		return nil, errors.New("scripted conn writes nothing")
	}
	return nil, c.err
}

func TestRecord_NeverBlocksWhileClickHouseStalls(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	conn := &scriptedConn{Conn: nil, block: release, err: errors.New("stalled"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.queueSize = 4
	cfg.maxBatch = 1
	cfg.insertTimeout = time.Minute
	recorder := newTestRecorder(t, conn, cfg)
	attempt := Begin(testScope())

	require.Eventually(t, func() bool {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
		return conn.prepares.Load() == 1
	}, 10*time.Second, time.Millisecond)

	before := recorder.dropped(t, dropQueueFull)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range 1000 {
			recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Step blocked on a stalled ClickHouse")
	}
	require.GreaterOrEqual(t, recorder.dropped(t, dropQueueFull)-before, int64(1000-cfg.queueSize))
	require.Zero(t, stepsCounted(t, recorder), "rows past a full queue are not counted")

}

func TestRecord_StalledInsertIsAbandonedAtItsTimeout(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: make(chan struct{}), err: nil, prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.insertTimeout = 20 * time.Millisecond
	recorder := newTestRecorder(t, conn, cfg)

	recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(1), recorder.dropped(t, dropInsertFailed))
}

// A retried insert would double count step_events, so a failed batch gets one try.
func TestRecord_FailedInsertIsNotRetried(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: errors.New("refused"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.maxBatch = 2
	cfg.flushInterval = time.Hour
	recorder := newTestRecorder(t, conn, cfg)

	attempt := Begin(testScope())
	for range 2 {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(1), conn.prepares.Load())
	require.Equal(t, int64(2), recorder.dropped(t, dropInsertFailed))
	require.Zero(t, stepsCounted(t, recorder), "rows that failed to insert are not counted")
}

// With ClickHouse stalled, shutdown waits for one failed insert, not one per batch.
func TestShutdown_StopsWritingAfterAFailedInsert(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	conn := &scriptedConn{Conn: nil, block: release, err: errors.New("stalled"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.maxBatch = 1
	cfg.insertTimeout = time.Minute
	recorder := newTestRecorder(t, conn, cfg)
	attempt := Begin(testScope())

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return conn.prepares.Load() == 1 }, 10*time.Second, time.Millisecond)
	for range 5 {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- recorder.Shutdown(t.Context()) }()
	require.Eventually(t, func() bool {
		select {
		case <-recorder.stop:
			return true
		default:
			return false
		}
	}, 10*time.Second, time.Millisecond)
	close(release)
	require.NoError(t, <-stopped)

	require.Equal(t, int64(1), conn.prepares.Load())
	require.Equal(t, int64(1), recorder.dropped(t, dropInsertFailed))
	require.Equal(t, int64(5), recorder.dropped(t, dropShutdown))
}

func TestRecord_AfterShutdownDropsAndCounts(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}
	recorder := newTestRecorder(t, conn, testConfig())
	require.NoError(t, recorder.Shutdown(t.Context()))

	recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)

	require.Equal(t, int64(1), recorder.dropped(t, dropShutdown))
}

func TestRecord_NilRecorderDoesNothing(t *testing.T) {
	t.Parallel()

	var recorder *Recorder
	recorder.Step(t.Context(), NoAttempt, StepInboundToken, ResultCodeIssued)
	recorder.End(t.Context(), NoAttempt, StepInboundToken, nil)
	recorder.Once(t.Context(), testScope(), StepInboundToken, CodeCanceled)
	bound := recorder.End
	bound(t.Context(), NoAttempt, StepInboundToken, ResultCodeIssued)
	require.NoError(t, recorder.Shutdown(t.Context()))
}

func TestRecord_MetricHasItsTagsAndNoPersonOrgOrHost(t *testing.T) {
	t.Parallel()

	recorder := newTestRecorder(t, clickhouseConn(t), testConfig())
	subject := urn.NewUserSubject("user-test")

	recorder.End(t.Context(), Begin(testScope()), StepProviderSignIn, CodeProviderRateLimited,
		Provider("https://login.example.com/oauth"), Subject(&subject))
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, []map[string]string{{
		string(attr.ConnectionOutcomeKey):  string(OutcomeFailed),
		string(attr.ConnectionStepKey):     StepProviderSignIn.String(),
		string(attr.ConnectionReasonKey):   "provider_rate_limited",
		string(attr.ConnectionWhoFixesKey): string(WhoProvider),
		string(attr.ConnectionProviderKey): LabelOther,
	}}, stepTags(t, recorder))
}

func TestRecord_MetricKeepsAKnownProvider(t *testing.T) {
	t.Parallel()

	recorder := newTestRecorder(t, clickhouseConn(t), testConfig())
	attempt := Begin(testScope())
	recorder.Step(t.Context(), attempt, StepProviderSignIn, ResultSignedIn, Provider("https://accounts.google.com/o/oauth2"))
	recorder.End(t.Context(), attempt, StepInboundToken, ResultCodeIssued)
	require.NoError(t, recorder.Shutdown(t.Context()))

	providers := map[string]bool{}
	for _, tags := range stepTags(t, recorder) {
		providers[tags[string(attr.ConnectionProviderKey)]] = true
	}
	require.Equal(t, map[string]bool{"accounts.google.com": true, "": true}, providers)
	for _, tags := range stepTags(t, recorder) {
		if tags[string(attr.ConnectionStepKey)] == StepInboundToken.String() {
			_, tagged := tags[string(attr.ConnectionProviderKey)]
			require.False(t, tagged, "a row that reached no provider has no provider tag")
		}
	}
}

// A listing row keeps its member's host for the log but is not counted as a provider attempt.
func TestRecord_MetricLeavesListingRowsUntagged(t *testing.T) {
	t.Parallel()

	recorder := newTestRecorder(t, clickhouseConn(t), testConfig())
	attempt := Begin(testScope())
	recorder.End(t.Context(), attempt, StepDiscoveryMember, CodeProviderServerError, Provider("https://mcp.example.com/mcp"))
	require.NoError(t, recorder.Shutdown(t.Context()))

	points := stepTags(t, recorder)
	require.NotEmpty(t, points)
	for _, tags := range points {
		_, tagged := tags[string(attr.ConnectionProviderKey)]
		require.False(t, tagged, "a listing row has no provider tag")
	}
}

// stepTags returns each step metric point's tags.
func stepTags(t *testing.T, recorder testRecorder) []map[string]string {
	t.Helper()

	var collected metricdata.ResourceMetrics
	require.NoError(t, recorder.reader.Collect(t.Context(), &collected))
	var points []map[string]string
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != meterSteps {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, point := range sum.DataPoints {
				tags := map[string]string{}
				for _, kv := range point.Attributes.ToSlice() {
					tags[string(kv.Key)] = kv.Value.AsString()
				}
				points = append(points, tags)
			}
		}
	}
	return points
}

func stepsCounted(t *testing.T, recorder testRecorder) int64 {
	t.Helper()

	var collected metricdata.ResourceMetrics
	require.NoError(t, recorder.reader.Collect(t.Context(), &collected))
	var total int64
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != meterSteps {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, point := range sum.DataPoints {
				total += point.Value
			}
		}
	}
	return total
}

// recordAttemptWithLogs runs one attempt through real ClickHouse and returns how
// many event and rollup rows it left.
func recordAttemptWithLogs(t *testing.T, logsEnabled func(context.Context, string) (bool, error), organizationID string) (testRecorder, uint64, uint64) {
	t.Helper()

	conn := clickhouseConn(t)
	recorder := newTestRecorderWithLogs(t, conn, logsEnabled, testConfig())
	scope := ServerScope(organizationID, uuid.New(), uuid.New(), AppDCR)
	attempt := Begin(scope)
	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	recorder.End(t.Context(), attempt, StepInboundConsent, CodeCanceled)
	recorder.Once(t.Context(), scope, StepMCPRequest, CodeInvalidBearerToken)
	require.NoError(t, recorder.Shutdown(t.Context()))

	var events, rollup uint64
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count() FROM mcp_connection_events WHERE organization_id = ?`, organizationID).Scan(&events))
	require.NoError(t, conn.QueryRow(t.Context(), `SELECT count() FROM mcp_connection_attempt_summaries WHERE organization_id = ?`, organizationID).Scan(&rollup))
	return recorder, events, rollup
}

func realFeatures(t *testing.T) *productfeatures.Client {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	client, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	return productfeatures.NewClient(testenv.NewLogger(t), testenv.NewTracerProvider(t), conn, client)
}

func realLogsCheck(features *productfeatures.Client) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, organizationID string) (bool, error) {
		return features.IsFeatureEnabled(ctx, organizationID, productfeatures.FeatureLogs)
	}
}

func TestLogs_OnWrites(t *testing.T) {
	t.Parallel()

	features := realFeatures(t)
	organizationID := "org-logs-on-" + uuid.NewString()
	require.NoError(t, features.SetFeatureEnabled(t.Context(), organizationID, productfeatures.FeatureLogs, true))

	recorder, events, rollup := recordAttemptWithLogs(t, realLogsCheck(features), organizationID)
	require.Equal(t, uint64(3), events)
	require.NotZero(t, rollup)
	require.Zero(t, recorder.dropped(t, dropLogsOff))
	require.Equal(t, int64(3), stepsCounted(t, recorder))
}

func TestLogs_OffWritesNothing(t *testing.T) {
	t.Parallel()

	turnedOff := func(t *testing.T, organizationID string) func(context.Context, string) (bool, error) {
		t.Helper()
		features := realFeatures(t)
		require.NoError(t, features.SetFeatureEnabled(t.Context(), organizationID, productfeatures.FeatureLogs, true))
		require.NoError(t, features.SetFeatureEnabled(t.Context(), organizationID, productfeatures.FeatureLogs, false))
		return realLogsCheck(features)
	}
	neverConfigured := func(t *testing.T, _ string) func(context.Context, string) (bool, error) {
		t.Helper()
		return realLogsCheck(realFeatures(t))
	}
	noCheck := func(*testing.T, string) func(context.Context, string) (bool, error) { return nil }

	cases := []struct {
		name  string
		check func(*testing.T, string) func(context.Context, string) (bool, error)
	}{
		{"turned off", turnedOff},
		{"never configured", neverConfigured},
		{"no check", noCheck},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			organizationID := "org-logs-off-" + uuid.NewString()
			recorder, events, rollup := recordAttemptWithLogs(t, tc.check(t, organizationID), organizationID)
			require.Zero(t, events)
			require.Zero(t, rollup)
			require.Equal(t, int64(3), recorder.dropped(t, dropLogsOff))
			require.Zero(t, stepsCounted(t, recorder), "the step metric counts stored rows only")
		})
	}
}

// A failed check never guesses on, and the caller never sees it.
func TestLogs_LookupErrorWritesNothing(t *testing.T) {
	t.Parallel()

	failing := &logsCheck{enabled: true, err: errors.New("lookup failed"), block: nil, panics: false, checks: atomic.Int64{}}
	organizationID := "org-logs-error-" + uuid.NewString()
	recorder, events, rollup := recordAttemptWithLogs(t, failing.check, organizationID)
	require.Zero(t, events)
	require.Zero(t, rollup)
	require.Equal(t, int64(3), recorder.dropped(t, dropLogsCheck))
}

func TestLogs_SlowLookupDoesNotBlockTheRequestPath(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	slow := &logsCheck{enabled: true, err: nil, block: release, panics: false, checks: atomic.Int64{}}
	conn := &scriptedConn{Conn: nil, block: nil, err: errors.New("refused"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.queueSize = 4
	cfg.logsCheckTimeout = time.Minute
	recorder := newTestRecorderWithLogs(t, conn, slow.check, cfg)
	attempt := Begin(testScope())

	require.Eventually(t, func() bool {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
		return slow.checks.Load() == 1
	}, 10*time.Second, time.Millisecond)

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range 1000 {
			recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Step waited on the logs check")
	}
	require.Zero(t, conn.prepares.Load())
}

// A check that runs out of time means do not write.
func TestLogs_LookupTimeoutWritesNothing(t *testing.T) {
	t.Parallel()

	slow := &logsCheck{enabled: true, err: nil, block: make(chan struct{}), panics: false, checks: atomic.Int64{}}
	conn := &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.logsCheckTimeout = 20 * time.Millisecond
	recorder := newTestRecorderWithLogs(t, conn, slow.check, cfg)

	recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(1), recorder.dropped(t, dropLogsCheck))
	require.Zero(t, conn.prepares.Load())
}

// Busy traffic for one organization costs one lookup per flush, not one per row.
func TestLogs_CheckedOncePerFlush(t *testing.T) {
	t.Parallel()

	check := &logsCheck{enabled: true, err: nil, block: nil, panics: false, checks: atomic.Int64{}}
	conn := &scriptedConn{Conn: nil, block: nil, err: errors.New("refused"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.maxBatch = 1000
	cfg.flushInterval = time.Hour
	recorder := newTestRecorderWithLogs(t, conn, check.check, cfg)

	attempt := Begin(testScope())
	for range 20 {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, int64(1), check.checks.Load())
}

func TestRecord_PanicOnTheWriterIsCountedAndSurvived(t *testing.T) {
	t.Parallel()

	check := &logsCheck{enabled: true, err: nil, block: nil, panics: true, checks: atomic.Int64{}}
	conn := &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}
	recorder := newTestRecorderWithLogs(t, conn, check.check, testConfig())

	recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	require.NoError(t, recorder.Shutdown(t.Context()), "the writer finished normally")

	require.Equal(t, int64(1), recorder.dropped(t, dropPanic))
}

// During an outage one reason must not hide another in the logs.
func TestDrop_LogsAreThrottledPerReason(t *testing.T) {
	t.Parallel()

	var logged bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	recorder := newRecorder(logger, sdkmetric.NewMeterProvider(), &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}, logsOn, testConfig())
	require.NoError(t, recorder.Shutdown(t.Context()))

	recorder.drop(t.Context(), dropQueueFull, 1, nil)
	recorder.drop(t.Context(), dropQueueFull, 1, nil)
	recorder.drop(t.Context(), dropTableMissing, 1, nil)
	recorder.drop(t.Context(), dropLogsOff, 1, nil)

	require.Equal(t, 1, strings.Count(logged.String(), string(dropQueueFull)))
	require.Equal(t, 1, strings.Count(logged.String(), string(dropTableMissing)))
	require.NotContains(t, logged.String(), string(dropLogsOff))
}

// slowConn accepts every insert after a delay and keeps each batch's size.
type slowConn struct {
	driver.Conn

	delay time.Duration
	sizes []int
}

func (c *slowConn) PrepareBatch(context.Context, string, ...driver.PrepareBatchOption) (driver.Batch, error) {
	return &slowBatch{Batch: nil, conn: c, rows: 0}, nil
}

type slowBatch struct {
	driver.Batch

	conn *slowConn
	rows int
}

func (b *slowBatch) Append(...any) error {
	b.rows++
	return nil
}

func (b *slowBatch) Send() error {
	time.Sleep(b.conn.delay) //nolint:forbidigo // GG013: advances the synctest fake clock inside a synctest.Test bubble
	b.conn.sizes = append(b.conn.sizes, b.rows)
	return nil
}

func (b *slowBatch) Abort() error { return nil }

// An insert slower than the flush interval must not leave a tick that flushes a
// nearly empty batch, or the queue overflows when full batches would keep up.
func TestRecord_SlowInsertsStillSendFullBatchesFromABacklog(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const (
			maxBatch = 8
			batches  = 20
		)
		conn := &slowConn{Conn: nil, delay: 1200 * time.Millisecond, sizes: nil}
		cfg := testConfig()
		cfg.maxBatch = maxBatch
		cfg.queueSize = maxBatch * batches
		cfg.flushInterval = time.Second
		reader := sdkmetric.NewManualReader()
		recorder := testRecorder{Recorder: newRecorder(testenv.NewLogger(t), sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), conn, logsOn, cfg), reader: reader}

		attempt := Begin(testScope())
		for range maxBatch * batches {
			recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
		}
		// Shutting down drains without ticks, so the writer has to work through the backlog first.
		time.Sleep(batches * 2 * conn.delay) //nolint:forbidigo // GG013: advances the synctest fake clock inside a synctest.Test bubble
		require.NoError(t, recorder.Shutdown(t.Context()))

		require.Zero(t, recorder.dropped(t, dropQueueFull))
		require.Len(t, conn.sizes, batches)
		for _, size := range conn.sizes {
			require.Equal(t, maxBatch, size)
		}
	})
}

// A row racing Shutdown is either written or counted, never lost.
func TestRecord_RowsRacingShutdownAreWrittenOrCounted(t *testing.T) {
	t.Parallel()

	const (
		writers   = 8
		perWriter = 2000
	)
	conn := &slowConn{Conn: nil, delay: 0, sizes: nil}
	cfg := testConfig()
	cfg.queueSize = writers * perWriter
	recorder := newTestRecorder(t, conn, cfg)
	attempt := Begin(testScope())

	var group sync.WaitGroup
	for range writers {
		group.Go(func() {
			for range perWriter {
				recorder.Step(context.Background(), attempt, StepInboundAuthorize, ResultAccepted)
			}
		})
	}
	require.NoError(t, recorder.Shutdown(t.Context()))
	group.Wait()

	written := 0
	for _, size := range conn.sizes {
		written += size
	}
	require.Equal(t, int64(writers*perWriter), int64(written)+recorder.dropped(t, dropShutdown)+recorder.dropped(t, dropQueueFull))
}

// blockingLogHandler holds every log call until released.
type blockingLogHandler struct {
	entered chan struct{}
	release chan struct{}
}

func (h *blockingLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *blockingLogHandler) Handle(context.Context, slog.Record) error {
	select {
	case h.entered <- struct{}{}:
	default:
	}
	<-h.release
	return nil
}

func (h *blockingLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *blockingLogHandler) WithGroup(string) slog.Handler { return h }

// A drop stuck in a log handler holds no lock, so it can't stall Shutdown or other requests.
func TestRecord_BlockedDropLogHoldsNoLock(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	handler := &blockingLogHandler{entered: make(chan struct{}, 1), release: release}
	conn := &scriptedConn{Conn: nil, block: release, err: errors.New("stalled"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.queueSize = 4
	cfg.maxBatch = 1
	cfg.insertTimeout = time.Minute
	recorder := newRecorder(slog.New(handler), sdkmetric.NewMeterProvider(), conn, logsOn, cfg)
	attempt := Begin(testScope())

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return conn.prepares.Load() == 1 }, 10*time.Second, time.Millisecond)
	for range cfg.queueSize {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}

	go recorder.Step(context.Background(), attempt, StepInboundAuthorize, ResultAccepted)
	select {
	case <-handler.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the queue-full drop never logged")
	}

	finished := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		finished <- recorder.Shutdown(ctx)
	}()
	select {
	case err := <-finished:
		require.ErrorIs(t, err, context.DeadlineExceeded, "the writer is still stalled, so Shutdown stops at its context")
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown waited on a blocked log call")
	}
}

const drainLossLine = "connection events lost during shutdown"

func newLoggedRecorder(t *testing.T, conn driver.Conn, logsEnabled func(context.Context, string) (bool, error), cfg config) (*Recorder, *bytes.Buffer) {
	t.Helper()

	var logged bytes.Buffer
	return newRecorder(slog.New(slog.NewTextHandler(&logged, nil)), sdkmetric.NewMeterProvider(), conn, logsEnabled, cfg), &logged
}

// Metrics may stop exporting during shutdown, so the logs say what the drain lost.
func TestShutdown_LogsWhatTheDrainLostByReason(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: errors.New("refused"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.flushInterval = time.Hour
	recorder, logged := newLoggedRecorder(t, conn, logsOn, cfg)
	attempt := Begin(testScope())

	recorder.Step(t.Context(), attempt, StepInboundToken, nil)
	require.Eventually(t, func() bool { return recorder.dropTotals[dropInvalidEvent].Load() == 1 }, 10*time.Second, time.Millisecond)
	for range 5 {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))
	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Equal(t, 1, strings.Count(logged.String(), drainLossLine), "one line, however many times Shutdown is called")
	require.Contains(t, logged.String(), `gram.connection.drop_counts="insert_failed=5"`)
	require.NotContains(t, logged.String(), "invalid_event=", "drops before the drain are not drain losses")
}

// A clean drain, and rows skipped because logs are off, are not losses.
func TestShutdown_LogsNothingWhenNothingWasLost(t *testing.T) {
	t.Parallel()

	logsOff := func(context.Context, string) (bool, error) { return false, nil }
	cfg := testConfig()
	cfg.flushInterval = time.Hour
	recorder, logged := newLoggedRecorder(t, &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}, logsOff, cfg)

	recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.NotContains(t, logged.String(), drainLossLine)
}

// A drain cut off by its deadline counts every row it hasn't finished, the one in flight too.
func TestShutdown_LogsRowsStillQueuedAtItsDeadline(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	conn := &scriptedConn{Conn: nil, block: release, err: errors.New("stalled"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.maxBatch = 1
	cfg.insertTimeout = time.Minute
	recorder, logged := newLoggedRecorder(t, conn, logsOn, cfg)
	attempt := Begin(testScope())

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return conn.prepares.Load() == 1 }, 10*time.Second, time.Millisecond)
	for range 3 {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, recorder.Shutdown(ctx), context.DeadlineExceeded)

	require.Contains(t, logged.String(), `gram.connection.drop_counts="unfinished=4"`)
}

// Rows in a batch that the writer holds count as unfinished, and nothing is left over after a clean drain.
func TestShutdown_UnfinishedReturnsToZero(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: errors.New("refused"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.flushInterval = time.Hour
	recorder, logged := newLoggedRecorder(t, conn, logsOn, cfg)

	for range 3 {
		recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	}
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Zero(t, recorder.unfinished.Load())
	require.NotContains(t, logged.String(), "unfinished=")
}

// A panic while building a row is counted, and never reaches the request.
func TestRecord_APanicNeverReachesTheRequest(t *testing.T) {
	t.Parallel()

	conn := &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}
	recorder := newTestRecorder(t, conn, testConfig())
	explode := Option{apply: func(*Row) { panic("hostile value") }}

	require.NotPanics(t, func() {
		recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted, explode)
	})

	require.Equal(t, int64(1), recorder.dropped(t, dropPanic))
}

func TestShutdownAndWait_CancelsIOAndDiscardsBacklog(t *testing.T) {
	t.Parallel()
	for _, blocked := range []string{"logs", "insert"} {
		t.Run(blocked, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig()
			cfg.maxBatch = 1
			cfg.logsCheckTimeout = time.Minute
			cfg.insertTimeout = time.Minute
			conn := &scriptedConn{Conn: nil, block: nil, err: nil, prepares: atomic.Int64{}}
			check := &logsCheck{enabled: true, err: nil, block: nil, panics: false, checks: atomic.Int64{}}
			if blocked == "logs" {
				check.block = make(chan struct{})
			} else {
				conn.block = make(chan struct{})
			}
			r := newTestRecorderWithLogs(t, conn, check.check, cfg)
			for i := range 30 {
				scope := testScope()
				scope.organizationID = fmt.Sprintf("org-drain-%d", i)
				r.Step(t.Context(), Begin(scope), StepInboundAuthorize, ResultAccepted)
			}
			require.Eventually(t, func() bool {
				if blocked == "logs" {
					return check.checks.Load() > 0
				}
				return conn.prepares.Load() > 0
			}, time.Second, time.Millisecond)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			started := time.Now()
			require.ErrorIs(t, r.ShutdownAndWait(ctx), context.DeadlineExceeded)
			require.Less(t, time.Since(started), 3*time.Second)
			select {
			case <-r.done:
			default:
				t.Fatal("writer still running after shutdown")
			}
			require.Zero(t, r.unfinished.Load())
			require.Empty(t, r.queue)
			require.LessOrEqual(t, conn.prepares.Load(), int64(1))
			require.LessOrEqual(t, check.checks.Load(), int64(1))
		})
	}
}

func TestRecorderOnceReportsAdmission(t *testing.T) {
	t.Parallel()
	var absent *Recorder
	require.False(t, absent.Once(t.Context(), testScope(), StepProviderRefresh, CodeProviderServerError))
	rec := NewCapturing(func(Row) {}, nil, func(context.Context, string) (bool, error) { return true, nil })
	require.True(t, rec.Once(t.Context(), testScope(), StepProviderRefresh, CodeProviderServerError))
	require.False(t, rec.Once(t.Context(), Scope{}, StepProviderRefresh, CodeProviderServerError))
	disabled := NewCapturing(func(Row) { t.Error("disabled capture") }, nil, func(context.Context, string) (bool, error) { return false, nil })
	require.False(t, disabled.Once(t.Context(), testScope(), StepProviderRefresh, CodeProviderServerError))
	panics := NewCapturing(func(Row) { panic("capture failed") }, nil, func(context.Context, string) (bool, error) { return true, nil })
	require.False(t, panics.Once(t.Context(), testScope(), StepProviderRefresh, CodeProviderServerError))
	rec.capture = nil
	rec.queue = make(chan Row, 1)
	require.True(t, rec.Once(t.Context(), testScope(), StepProviderRefresh, CodeProviderServerError))
	require.False(t, rec.Once(t.Context(), testScope(), StepProviderRefresh, CodeProviderServerError))
	<-rec.queue
	rec.stopped = true
	require.False(t, rec.Once(t.Context(), testScope(), StepProviderRefresh, CodeProviderServerError))
}

// A stalled drain is cut off before the caller's deadline, the writer is joined, and every
// lost row is counted on the metric and in the log instead of left unfinished.
func TestShutdownAndWait_JoinsBeforeItsDeadlineAndCountsWhatItLost(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	conn := &scriptedConn{Conn: nil, block: release, err: errors.New("stalled"), prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.maxBatch = 1
	cfg.insertTimeout = time.Minute
	var logged bytes.Buffer
	reader := sdkmetric.NewManualReader()
	recorder := testRecorder{
		Recorder: newRecorder(slog.New(slog.NewTextHandler(&logged, nil)), sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), conn, logsOn, cfg),
		reader:   reader,
	}
	attempt := Begin(testScope())

	recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return conn.prepares.Load() == 1 }, 10*time.Second, time.Millisecond)
	for range 3 {
		recorder.Step(t.Context(), attempt, StepInboundAuthorize, ResultAccepted)
	}

	deadline := writerJoinMargin + 200*time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	defer cancel()
	started := time.Now()
	require.ErrorIs(t, recorder.ShutdownAndWait(ctx), context.DeadlineExceeded)

	require.Less(t, time.Since(started), deadline, "returns before the deadline its caller closes ClickHouse after")
	select {
	case <-recorder.done:
	default:
		t.Fatal("writer still running after ShutdownAndWait")
	}
	require.Equal(t, int64(1), conn.prepares.Load(), "nothing is written once cancelled")
	require.Zero(t, recorder.unfinished.Load())
	require.Equal(t, int64(1), recorder.dropped(t, dropInsertFailed), "the cancelled insert")
	require.Equal(t, int64(3), recorder.dropped(t, dropShutdown), "the backlog")
	require.Equal(t, int64(4), recorder.droppedTotal(t), "each lost row counted once")
	require.Contains(t, logged.String(), `gram.connection.drop_counts="insert_failed=1 shutdown=3"`)
}

// A drain that finishes in time loses nothing and keeps its deadline.
func TestShutdownAndWait_CleanDrainWritesEverything(t *testing.T) {
	t.Parallel()

	conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}, mu: sync.Mutex{}, traces: nil}
	recorder := newTestRecorder(t, conn, testConfig())
	for range 5 {
		recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	require.NoError(t, recorder.ShutdownAndWait(ctx))
	require.Equal(t, int64(5), conn.rows.Load())
	require.Zero(t, recorder.droppedTotal(t))
}

// slowAbortConn honours cancellation, but takes a moment to return once cancelled.
type slowAbortConn struct {
	driver.Conn

	prepares atomic.Int64
}

func (c *slowAbortConn) PrepareBatch(ctx context.Context, _ string, _ ...driver.PrepareBatchOption) (driver.Batch, error) {
	c.prepares.Add(1)
	<-ctx.Done()
	<-time.After(200 * time.Millisecond)
	return nil, fmt.Errorf("prepare batch: %w", ctx.Err())
}

// With ctx already over, ShutdownAndWait still returns only once the writer has exited.
func TestShutdownAndWait_JoinsTheWriterAfterItsDeadline(t *testing.T) {
	t.Parallel()

	conn := &slowAbortConn{Conn: nil, prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.maxBatch = 1
	recorder := newTestRecorder(t, conn, cfg)
	recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return conn.prepares.Load() == 1 }, 10*time.Second, time.Millisecond)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, recorder.ShutdownAndWait(ctx), context.Canceled)

	select {
	case <-recorder.done:
	default:
		t.Fatal("ShutdownAndWait returned before the writer exited")
	}
	require.Equal(t, int64(1), recorder.dropped(t, dropInsertFailed))
}

// wedgedConn ignores cancellation until released.
type wedgedConn struct {
	driver.Conn

	release  chan struct{}
	prepares atomic.Int64
}

func (c *wedgedConn) PrepareBatch(context.Context, string, ...driver.PrepareBatchOption) (driver.Batch, error) {
	c.prepares.Add(1)
	<-c.release
	return nil, errors.New("wedged")
}

// A writer that outlives its grace, and a log handler that never returns, still let ShutdownAndWait return.
func TestShutdownAndWait_AWedgedWriterAndABlockedLogStillReturn(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	defer close(release)
	conn := &wedgedConn{Conn: nil, release: release, prepares: atomic.Int64{}}
	cfg := testConfig()
	cfg.maxBatch = 1
	cfg.insertTimeout = 50 * time.Millisecond
	cfg.logsCheckTimeout = 50 * time.Millisecond
	handler := &blockingLogHandler{entered: make(chan struct{}, 1), release: release}
	recorder := newRecorder(slog.New(handler), sdkmetric.NewMeterProvider(), conn, logsOn, cfg)
	recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return conn.prepares.Load() == 1 }, 10*time.Second, time.Millisecond)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	finished := make(chan error, 1)
	go func() { finished <- recorder.ShutdownAndWait(ctx) }()
	select {
	case err := <-finished:
		require.ErrorIs(t, err, errWriterStillRunning)
	case <-time.After(writerJoinWait(cfg.insertTimeout, cfg.logsCheckTimeout) + 2*drainLogWait + 2*time.Second):
		t.Fatal("ShutdownAndWait waited on a blocked log call")
	}
}

func TestDrainWindow_KeepsAMinimumFromASmallBudget(t *testing.T) {
	t.Parallel()

	require.Equal(t, 28*time.Second, drainWindow(30*time.Second))
	require.Equal(t, minDrainWindow, drainWindow(writerJoinMargin))
	require.Equal(t, minDrainWindow, drainWindow(time.Second))
	require.Equal(t, 300*time.Millisecond, drainWindow(300*time.Millisecond))
}

// ctxConn fails a batch once its context ends, like the real driver.
type ctxConn struct {
	*repeatsConn
}

func (c ctxConn) PrepareBatch(ctx context.Context, query string, opts ...driver.PrepareBatchOption) (driver.Batch, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("prepare batch: %w", err)
	}
	return c.repeatsConn.PrepareBatch(ctx, query, opts...)
}

// A budget smaller than writerJoinMargin still drains a healthy backlog.
func TestShutdownAndWait_ASmallBudgetStillDrains(t *testing.T) {
	t.Parallel()

	conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}, mu: sync.Mutex{}, traces: nil}
	cfg := testConfig()
	cfg.flushInterval = time.Hour
	recorder := newTestRecorder(t, ctxConn{repeatsConn: conn}, cfg)
	for range 5 {
		recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	require.NoError(t, recorder.ShutdownAndWait(ctx))
	require.Equal(t, int64(5), conn.rows.Load())
	require.Zero(t, recorder.droppedTotal(t))
}

// MaxShutdownOverrun must cover the join on a writer stuck in a logs check.
func TestMaxShutdownOverrun_CoversALogsCheckOnTheWriter(t *testing.T) {
	t.Parallel()

	require.Equal(t, MaxShutdownOverrun, writerJoinWait(defaultInsertTimeout, defaultLogsCheckTimeout)+2*drainLogWait)
	require.Greater(t, writerJoinWait(defaultInsertTimeout, defaultLogsCheckTimeout), defaultLogsCheckTimeout+logsCheckLockRelease)
}

// A writer in a logs check that outlasts the insert timeout, as a lock release can, is still joined.
func TestShutdownAndWait_JoinsAWriterInASlowLogsCheck(t *testing.T) {
	t.Parallel()

	var checks atomic.Int64
	release := make(chan struct{})
	slowCheck := func(context.Context, string) (bool, error) {
		checks.Add(1)
		<-release
		return true, nil
	}
	conn := &repeatsConn{Conn: nil, rows: atomic.Int64{}, repeats: atomic.Int64{}, mu: sync.Mutex{}, traces: nil}
	cfg := testConfig()
	cfg.insertTimeout = 100 * time.Millisecond
	cfg.logsCheckTimeout = 100 * time.Millisecond
	recorder := newTestRecorderWithLogs(t, conn, slowCheck, cfg)
	recorder.Step(t.Context(), Begin(testScope()), StepInboundAuthorize, ResultAccepted)
	require.Eventually(t, func() bool { return checks.Load() == 1 }, 10*time.Second, time.Millisecond)
	// The check ignores cancellation, like the detached lock release, and outlasts the insert timeout and grace.
	time.AfterFunc(1500*time.Millisecond, func() { close(release) })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	err := recorder.ShutdownAndWait(ctx)
	require.NotErrorIs(t, err, errWriterStillRunning)
	select {
	case <-recorder.done:
	default:
		t.Fatal("ShutdownAndWait returned before the writer exited")
	}
}
