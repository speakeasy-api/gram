package riskfindingattribution

import (
	"bytes"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// scenario seeds one tenant with every kind of finding the tool must tell
// apart, all anchored to one resolvable message unless noted:
//
//   - unattributed: two unattributed scanner copies (a redelivery).
//   - suppressed: an unattributed scanner copy and a later unattributed
//     suppression copy, which outranks it.
//   - attributed: already attributed, to values unlike the message's.
//   - missing: unattributed, anchored to a message that does not exist.
//   - otherProject: unattributed, in another project than its message.
type scenario struct {
	tn           *tenant
	messageTime  time.Time
	scanTime     time.Time
	unattributed uuid.UUID
	suppressed   uuid.UUID
	attributed   uuid.UUID
	missing      uuid.UUID
	otherProject uuid.UUID
	attributedAs chrepo.RiskFindingRow
}

func seedScenario(t *testing.T) scenario {
	t.Helper()
	tn := seedTenant(t)

	scanTime := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	messageTime := scanTime.Add(-10 * time.Minute)
	messageID := tn.newMessage(t, messageTime).String()

	s := scenario{
		tn:           tn,
		messageTime:  messageTime,
		scanTime:     scanTime,
		unattributed: uuid.Must(uuid.NewV7()),
		suppressed:   uuid.Must(uuid.NewV7()),
		attributed:   uuid.Must(uuid.NewV7()),
		missing:      uuid.Must(uuid.NewV7()),
		otherProject: uuid.Must(uuid.NewV7()),
		attributedAs: chrepo.RiskFindingRow{},
	}

	unattributed := tn.findingRow(s.unattributed, messageID, scanTime)
	tn.insert(t, unattributed, unattributed)

	suppressedRow := tn.findingRow(s.suppressed, messageID, scanTime)
	suppression := suppressedRow
	excludedAt := scanTime.Add(time.Minute)
	suppression.ExcludedAt = &excludedAt
	suppression.ExcludedReason = chrepo.ExcludedReasonManual
	suppression.EventKind = chrepo.EventKindSuppression
	tn.insert(t, suppressedRow, suppression)

	s.attributedAs = tn.findingRow(s.attributed, messageID, scanTime)
	s.attributedAs.ChatID = uuid.NewString()
	s.attributedAs.UserID = "already-user"
	s.attributedAs.ExternalUserID = "already-external"
	s.attributedAs.UserEmail = "already@example.com"
	s.attributedAs.Team = "already-team"
	s.attributedAs.ChatSource = "cursor"
	s.attributedAs.MessageCreatedAt = scanTime.Add(-time.Minute)
	tn.insert(t, s.attributedAs)

	tn.insert(t, tn.findingRow(s.missing, uuid.NewString(), scanTime))

	// A second later, so it sorts after every finding in the message's own
	// project: a batch holding it then also holds that project, and only the
	// per-finding project re-check keeps the message's attribution off it.
	other := tn.findingRow(s.otherProject, messageID, scanTime.Add(time.Second))
	other.ProjectID = uuid.NewString()
	tn.insert(t, other)

	return s
}

func (s scenario) wantAttribution(eventKind string) copyAttribution {
	return copyAttribution{
		ChatID:           s.tn.chatID.String(),
		UserID:           s.tn.userID,
		ExternalUserID:   "external-" + s.tn.userID,
		AssistantID:      s.tn.assistantID.String(),
		ChatSource:       "claude-code",
		Team:             "Platform",
		UserEmail:        s.tn.userEmail,
		MessageCreatedAt: s.messageTime,
		EventKind:        eventKind,
	}
}

func (s scenario) attributedCopy() copyAttribution {
	return copyAttribution{
		ChatID:           s.attributedAs.ChatID,
		UserID:           s.attributedAs.UserID,
		ExternalUserID:   s.attributedAs.ExternalUserID,
		AssistantID:      "",
		ChatSource:       s.attributedAs.ChatSource,
		Team:             s.attributedAs.Team,
		UserEmail:        s.attributedAs.UserEmail,
		MessageCreatedAt: s.attributedAs.MessageCreatedAt,
		EventKind:        chrepo.EventKindFinding,
	}
}

func unattributedCopy(scanTime time.Time, eventKind string) copyAttribution {
	return copyAttribution{
		ChatID:           "",
		UserID:           "",
		ExternalUserID:   "",
		AssistantID:      "",
		ChatSource:       "",
		Team:             "",
		UserEmail:        "",
		MessageCreatedAt: scanTime,
		EventKind:        eventKind,
	}
}

func TestExportResolvesAttributionLikeTheWriter(t *testing.T) {
	t.Parallel()
	s := seedScenario(t)

	// A batch of 2 splits the candidates across Postgres lookups.
	report, records := s.tn.export(t, 2)

	require.Equal(t, ExportReport{Candidates: 4, Resolved: 2, NotFoundInProject: 2, InvalidAnchor: 0, UnencodableValue: 0}, report)
	require.Len(t, records, 4)

	for _, id := range []uuid.UUID{s.unattributed, s.suppressed} {
		rec := recordByID(t, records, id)
		require.Equal(t, StatusResolved, rec.Status)
		require.Equal(t, s.tn.orgID, rec.OrganizationID)
		require.Equal(t, s.tn.projectID.String(), rec.ProjectID)
		require.True(t, s.scanTime.Equal(rec.FirstCreatedAt))
		require.True(t, s.scanTime.Equal(rec.LastCreatedAt))
		want := s.wantAttribution("")
		require.Equal(t, want.ChatID, rec.ChatID)
		require.Equal(t, want.UserID, rec.UserID)
		require.Equal(t, want.ExternalUserID, rec.ExternalUserID)
		require.Equal(t, want.AssistantID, rec.AssistantID)
		require.Equal(t, want.ChatSource, rec.ChatSource, "the raw source is canonicalized")
		require.Equal(t, want.Team, rec.Team)
		require.Equal(t, want.UserEmail, rec.UserEmail)
		require.True(t, s.messageTime.Equal(rec.MessageCreatedAt), "message time %s, want %s", rec.MessageCreatedAt, s.messageTime)
	}

	missing := recordByID(t, records, s.missing)
	require.Equal(t, StatusNotFoundInProject, missing.Status)
	require.Empty(t, missing.ChatID)
	require.True(t, s.scanTime.Equal(missing.MessageCreatedAt), "unresolved rows keep the scan time")

	mismatch := recordByID(t, records, s.otherProject)
	require.Equal(t, StatusNotFoundInProject, mismatch.Status, "the reason does not depend on which projects share the lookup batch")
	require.Empty(t, mismatch.ChatID)

	for _, r := range records {
		require.NotEqual(t, s.attributed, r.ID, "an attributed finding is never a candidate")
	}
}

func TestBackfillDryRunWritesNothing(t *testing.T) {
	t.Parallel()
	s := seedScenario(t)
	_, records := s.tn.export(t, DefaultBatchSize)
	rowsBefore := s.tn.rowCount(t)
	statesBefore := s.tn.states(t)

	report, err := Backfill(t.Context(), s.tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, DryRun: true, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, BackfillReport{Records: 4, SkippedUnresolved: 2, FindingsToUpdate: 2, CopiesToUpdate: 4, AlreadyAttributed: 0, AnchorMismatch: 0, Missing: 0, Residual: 0, StateMismatches: 0, Batches: 1}, report)

	require.Equal(t, rowsBefore, s.tn.rowCount(t))
	require.Equal(t, statesBefore, s.tn.states(t))
	require.Equal(t, []copyAttribution{unattributedCopy(s.scanTime, "finding"), unattributedCopy(s.scanTime, "finding")}, s.tn.copies(t, s.unattributed))
}

func TestBackfillStampsAttributionOnEveryCopy(t *testing.T) {
	t.Parallel()
	s := seedScenario(t)
	_, records := s.tn.export(t, DefaultBatchSize)
	rowsBefore := s.tn.rowCount(t)
	statesBefore := s.tn.states(t)

	// A batch of 1 exercises one mutation and refold per finding.
	report, err := Backfill(t.Context(), s.tn.ch, records, BackfillParams{BatchSize: 1, DryRun: false, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, BackfillReport{Records: 4, SkippedUnresolved: 2, FindingsToUpdate: 2, CopiesToUpdate: 4, AlreadyAttributed: 0, AnchorMismatch: 0, Missing: 0, Residual: 0, StateMismatches: 0, Batches: 2}, report)

	// Rewritten in place: no copy is added or removed.
	require.Equal(t, rowsBefore, s.tn.rowCount(t))

	require.Equal(t, []copyAttribution{s.wantAttribution("finding"), s.wantAttribution("finding")}, s.tn.copies(t, s.unattributed))
	require.Equal(t, []copyAttribution{s.wantAttribution("finding"), s.wantAttribution("suppression")}, s.tn.copies(t, s.suppressed),
		"every copy is attributed and the suppression copy keeps its kind")

	// Already-attributed and unresolved findings are untouched.
	require.Equal(t, []copyAttribution{s.attributedCopy()}, s.tn.copies(t, s.attributed))
	require.Equal(t, []copyAttribution{unattributedCopy(s.scanTime, "finding")}, s.tn.copies(t, s.missing))
	require.Equal(t, []copyAttribution{unattributedCopy(s.scanTime.Add(time.Second), "finding")}, s.tn.copies(t, s.otherProject))

	// The analytics states pick up the attribution, still one state per
	// finding, with liveness unchanged.
	statesAfter := s.tn.states(t)
	require.Len(t, statesAfter, len(statesBefore))
	for id, before := range statesBefore {
		after := statesAfter[id]
		require.Equal(t, before.Live, after.Live, "finding %s liveness", id)
		require.Equal(t, before.RuleID, after.RuleID, "finding %s rule", id)
		if id == s.unattributed || id == s.suppressed {
			require.Equal(t, s.tn.userEmail, after.UserEmail)
			require.Equal(t, "external-"+s.tn.userID, after.ExternalUserID)
			require.Equal(t, "claude-code", after.ChatSource)
			require.Equal(t, "Platform", after.Team)
			continue
		}
		require.Equal(t, before, after, "finding %s state", id)
	}
	require.Equal(t, uint8(1), statesAfter[s.unattributed].Live)
	require.Equal(t, uint8(0), statesAfter[s.suppressed].Live)
}

func TestBackfillIsIdempotent(t *testing.T) {
	t.Parallel()
	s := seedScenario(t)
	_, records := s.tn.export(t, DefaultBatchSize)

	_, err := Backfill(t.Context(), s.tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, DryRun: false, Progress: nil})
	require.NoError(t, err)
	rowsAfterFirst := s.tn.rowCount(t)
	statesAfterFirst := s.tn.states(t)
	copiesAfterFirst := s.tn.copies(t, s.suppressed)

	report, err := Backfill(t.Context(), s.tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, DryRun: false, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, BackfillReport{Records: 4, SkippedUnresolved: 2, FindingsToUpdate: 0, CopiesToUpdate: 0, AlreadyAttributed: 2, AnchorMismatch: 0, Missing: 0, Residual: 0, StateMismatches: 0, Batches: 1}, report)

	require.Equal(t, rowsAfterFirst, s.tn.rowCount(t))
	require.Equal(t, statesAfterFirst, s.tn.states(t))
	require.Equal(t, copiesAfterFirst, s.tn.copies(t, s.suppressed))

	// A fresh export finds only the unresolvable findings.
	report2, _ := s.tn.export(t, DefaultBatchSize)
	require.Equal(t, ExportReport{Candidates: 2, Resolved: 0, NotFoundInProject: 2, InvalidAnchor: 0, UnencodableValue: 0}, report2)
}

func TestBackfilledFindingsReadBackThroughTheListing(t *testing.T) {
	t.Parallel()
	s := seedScenario(t)
	_, records := s.tn.export(t, DefaultBatchSize)

	_, err := Backfill(t.Context(), s.tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, DryRun: false, Progress: nil})
	require.NoError(t, err)

	list := func(p chrepo.ListRiskFindingsParams) map[uuid.UUID]chrepo.RiskFindingListRow {
		t.Helper()
		p.OrganizationID = s.tn.orgID
		p.ProjectID = s.tn.projectID.String()
		p.PolicyIDs = []string{s.tn.policyID}
		p.Limit = 100
		rows, err := chrepo.New(s.tn.ch).ListRiskFindings(t.Context(), p)
		require.NoError(t, err)
		out := map[uuid.UUID]chrepo.RiskFindingListRow{}
		for _, r := range rows {
			_, dup := out[r.ID]
			require.False(t, dup, "finding %s listed twice", r.ID)
			out[r.ID] = r
		}
		return out
	}

	all := list(chrepo.ListRiskFindingsParams{})
	require.NotContains(t, all, s.suppressed, "a suppressed finding stays hidden")
	require.Contains(t, all, s.missing)
	got := all[s.unattributed]
	require.Equal(t, s.tn.chatID.String(), got.ChatID)
	require.Equal(t, s.tn.userID, got.UserID)
	require.Equal(t, "external-"+s.tn.userID, got.ExternalUserID)
	require.Equal(t, s.tn.assistantID.String(), got.AssistantID)
	require.True(t, s.messageTime.Equal(got.MessageCreatedAt), "listed at the message's event time, got %s", got.MessageCreatedAt)

	require.Contains(t, list(chrepo.ListRiskFindingsParams{AssistantID: s.tn.assistantID.String()}), s.unattributed)
	require.NotContains(t, list(chrepo.ListRiskFindingsParams{NonAssistant: true}), s.unattributed,
		"no stale copy is left for a filter applied before the per-id dedup")
	require.Contains(t, list(chrepo.ListRiskFindingsParams{ChatID: s.tn.chatID.String()}), s.unattributed)

	count, err := chrepo.New(s.tn.ch).CountRiskFindings(t.Context(), chrepo.ListRiskFindingsParams{
		OrganizationID: s.tn.orgID,
		ProjectID:      s.tn.projectID.String(),
		PolicyIDs:      []string{s.tn.policyID},
	})
	require.NoError(t, err)
	require.Equal(t, uint64(3), count, "unattributed, attributed and missing are live; nothing is counted twice")
}

func TestBackfillSkipsRowsThatDoNotMatchTheirFinding(t *testing.T) {
	t.Parallel()
	s := seedScenario(t)
	_, records := s.tn.export(t, DefaultBatchSize)

	// With its state gone, any refold of the mismatched finding would show
	// up as a new state row.
	s.tn.deleteStates(t, s.unattributed)

	// A CSV row naming a different message than the stored finding, as a CSV
	// from another environment or a hand edit would, changes nothing.
	tampered := make([]Record, 0, len(records))
	for _, r := range records {
		if r.ID == s.unattributed {
			r.ChatMessageID = uuid.NewString()
		}
		tampered = append(tampered, r)
	}
	report, err := Backfill(t.Context(), s.tn.ch, tampered, BackfillParams{BatchSize: DefaultBatchSize, DryRun: false, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, BackfillReport{Records: 4, SkippedUnresolved: 2, FindingsToUpdate: 1, CopiesToUpdate: 2, AlreadyAttributed: 0, AnchorMismatch: 1, Missing: 0, Residual: 0, StateMismatches: 0, Batches: 1}, report)
	require.Equal(t, []copyAttribution{unattributedCopy(s.scanTime, "finding"), unattributedCopy(s.scanTime, "finding")}, s.tn.copies(t, s.unattributed))
	require.NotContains(t, s.tn.states(t), s.unattributed, "a mismatched finding is not refolded")
}

// TestBackfillReachesCopiesWithDifferentScanTimes covers a rescan: the same
// finding id published again with a new scan time, here a day later so the
// copies sit in different partitions.
func TestBackfillReachesCopiesWithDifferentScanTimes(t *testing.T) {
	t.Parallel()
	tn := seedTenant(t)
	scanTime := time.Now().UTC().Truncate(time.Second).Add(-26 * time.Hour)
	messageTime := scanTime.Add(-10 * time.Minute)
	messageID := tn.newMessage(t, messageTime).String()

	id := uuid.Must(uuid.NewV7())
	rescanTime := scanTime.Add(25 * time.Hour)
	tn.insert(t, tn.findingRow(id, messageID, scanTime), tn.findingRow(id, messageID, rescanTime))

	// Each copy is the latest unattributed one in its own window, and either
	// way the record spans both.
	for _, window := range []struct{ since, until time.Time }{
		{since: scanTime, until: scanTime.Add(time.Hour)},
		{since: rescanTime, until: rescanTime.Add(time.Hour)},
	} {
		var buf bytes.Buffer
		w, err := NewWriter(&buf)
		require.NoError(t, err)
		_, err = Export(t.Context(), tn.ch, tn.pool, ExportParams{OrganizationID: tn.orgID, ProjectID: "", Since: &window.since, Until: &window.until, BatchSize: DefaultBatchSize}, w)
		require.NoError(t, err)
		records, err := ReadAll(&buf)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.True(t, scanTime.Equal(records[0].FirstCreatedAt), "first %s", records[0].FirstCreatedAt)
		require.True(t, rescanTime.Equal(records[0].LastCreatedAt), "last %s", records[0].LastCreatedAt)
	}

	_, records := tn.export(t, DefaultBatchSize)
	report, err := Backfill(t.Context(), tn.ch, records, BackfillParams{BatchSize: 1, DryRun: false, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, BackfillReport{Records: 1, SkippedUnresolved: 0, FindingsToUpdate: 1, CopiesToUpdate: 2, AlreadyAttributed: 0, AnchorMismatch: 0, Missing: 0, Residual: 0, StateMismatches: 0, Batches: 1}, report)
	for _, c := range tn.copies(t, id) {
		require.Equal(t, tn.chatID.String(), c.ChatID)
		require.True(t, messageTime.Equal(c.MessageCreatedAt))
	}
}

// TestExportIncludesAStaleCopyBehindAnAttributedOne covers a finding whose
// later redelivery was attributed while an older copy stayed blank: the
// blank copy still carries the scan time and can win the Risk Events
// listing.
func TestExportIncludesAStaleCopyBehindAnAttributedOne(t *testing.T) {
	t.Parallel()
	tn := seedTenant(t)
	scanTime := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	messageTime := scanTime.Add(-10 * time.Minute)
	messageID := tn.newMessage(t, messageTime).String()

	id := uuid.Must(uuid.NewV7())
	stale := tn.findingRow(id, messageID, scanTime)
	attributed := stale
	attributed.ChatID = tn.chatID.String()
	attributed.UserID = "earlier-user"
	attributed.UserEmail = "earlier@example.com"
	attributed.MessageCreatedAt = messageTime
	tn.insert(t, stale, attributed)

	report, records := tn.export(t, DefaultBatchSize)
	require.Equal(t, ExportReport{Candidates: 1, Resolved: 1, NotFoundInProject: 0, InvalidAnchor: 0, UnencodableValue: 0}, report)
	require.Equal(t, id, records[0].ID)

	backfill, err := Backfill(t.Context(), tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, DryRun: false, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, int64(1), backfill.CopiesToUpdate, "only the stale copy is a target")

	copies := tn.copies(t, id)
	require.Len(t, copies, 2)
	require.Equal(t, tn.userID, copies[0].UserID, "the stale copy is attributed")
	require.True(t, messageTime.Equal(copies[0].MessageCreatedAt))
	require.Equal(t, "earlier-user", copies[1].UserID, "the attributed copy is untouched")
	require.Equal(t, "earlier@example.com", copies[1].UserEmail)

	rows, err := chrepo.New(tn.ch).ListRiskFindings(t.Context(), chrepo.ListRiskFindingsParams{OrganizationID: tn.orgID, ProjectID: tn.projectID.String(), PolicyIDs: []string{tn.policyID}, Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotEmpty(t, rows[0].ChatID, "no unattributed copy is left to win the listing")
}

// TestBackfillKeepsStoredValues covers copies that are unattributed but
// already hold some values, such as an assistant link an earlier backfill
// stamped: an empty resolved value never clears them, and a resolved value
// never replaces them.
func TestBackfillKeepsStoredValues(t *testing.T) {
	t.Parallel()
	tn := seedTenant(t)
	scanTime := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	messageTime := scanTime.Add(-10 * time.Minute)

	// A chat with no assistant link, so the assistant resolves empty.
	chatID, err := riskrepo.New(tn.pool).CreateChatForTest(t.Context(), riskrepo.CreateChatForTestParams{
		ProjectID:      tn.projectID,
		OrganizationID: tn.orgID,
		UserID:         conv.ToPGText(tn.userID),
		ExternalUserID: conv.ToPGText("external-" + tn.userID),
	})
	require.NoError(t, err)
	messageID, err := testrepo.New(tn.pool).SeedCapturedAgentChatMessageFixture(t.Context(), testrepo.SeedCapturedAgentChatMessageFixtureParams{
		ChatID:    chatID,
		ProjectID: uuid.NullUUID{UUID: tn.projectID, Valid: true},
		Role:      "user",
		Content:   "hello",
		Source:    conv.ToPGText("ClaudeCode"),
		CreatedAt: pgtype.Timestamptz{Time: messageTime, Valid: true},
	})
	require.NoError(t, err)

	id := uuid.Must(uuid.NewV7())
	row := tn.findingRow(id, messageID.String(), scanTime)
	row.AssistantID = "stored-assistant"
	row.Team = "stored-team"
	tn.insert(t, row)

	_, records := tn.export(t, DefaultBatchSize)
	require.Len(t, records, 1)
	require.Empty(t, records[0].AssistantID)
	require.Equal(t, "Platform", records[0].Team)
	// A hand-cleared value is not written either.
	records[0].UserEmail = ""

	_, err = Backfill(t.Context(), tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, DryRun: false, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, []copyAttribution{{
		ChatID:           chatID.String(),
		UserID:           tn.userID,
		ExternalUserID:   "external-" + tn.userID,
		AssistantID:      "stored-assistant",
		ChatSource:       "claude-code",
		Team:             "stored-team",
		UserEmail:        "",
		MessageCreatedAt: messageTime,
		EventKind:        chrepo.EventKindFinding,
	}}, tn.copies(t, id))
}

// TestBackfillSplitsBatchesByStatementSize checks that batches shrink below
// the row limit when their statements would grow too long, that a dry run
// plans the same batches, and that every statement really is within the
// budget once the driver binds it.
func TestBackfillSplitsBatchesByStatementSize(t *testing.T) {
	t.Parallel()
	tn := seedTenant(t)
	scanTime := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	messageID := tn.newMessage(t, scanTime.Add(-time.Minute)).String()
	for range 6 {
		tn.insert(t, tn.findingRow(uuid.Must(uuid.NewV7()), messageID, scanTime))
	}
	_, records := tn.export(t, DefaultBatchSize)
	require.Len(t, records, 6)
	// Quotes and backslashes are escaped when bound, so they count twice.
	for i := range records {
		records[i].Team = `it's a \team`
	}

	// A budget that fits exactly three of these findings.
	sorted := slices.Clone(records)
	slices.SortFunc(sorted, func(a, b Record) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	budget := newBatchScope(sorted[:3]).maxStatementBytes()
	planned, err := planBatches(sorted, DefaultBatchSize, budget)
	require.NoError(t, err)
	require.Len(t, planned, 2)

	dry, err := Backfill(t.Context(), tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, MaxStatementBytes: budget, DryRun: true, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, int64(len(planned)), dry.Batches)

	applied, err := Backfill(t.Context(), tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, MaxStatementBytes: budget, DryRun: false, Progress: nil})
	require.NoError(t, err)
	require.Equal(t, dry.Batches, applied.Batches)
	require.Equal(t, int64(6), applied.FindingsToUpdate)
	require.Equal(t, `it's a \team`, tn.copies(t, records[0].ID)[0].Team)

	require.NoError(t, tn.ch.Exec(t.Context(), "SYSTEM FLUSH LOGS"))
	rows, err := tn.ch.Query(t.Context(), "SELECT count(), max(length(query)) FROM system.query_log WHERE type = 'QueryFinish' AND position(query, ?) > 0 AND position(query, 'risk_findings') > 0", tn.orgID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	require.True(t, rows.Next())
	var statements, longest uint64
	require.NoError(t, rows.Scan(&statements, &longest))
	require.NoError(t, rows.Err())
	require.Positive(t, statements)
	require.LessOrEqual(t, longest, uint64(budget))

	_, err = planBatches(records, DefaultBatchSize, 1<<10)
	require.ErrorContains(t, err, "alone needs a statement over")
}

func TestStateVerificationCountsMismatches(t *testing.T) {
	t.Parallel()
	s := seedScenario(t)
	_, records := s.tn.export(t, DefaultBatchSize)
	_, err := Backfill(t.Context(), s.tn.ch, records, BackfillParams{BatchSize: DefaultBatchSize, DryRun: false, Progress: nil})
	require.NoError(t, err)

	var resolved []Record
	for _, r := range records {
		if r.Status == StatusResolved {
			resolved = append(resolved, r)
		}
	}
	scope := newBatchScope(resolved)
	mismatches, err := countStateMismatches(t.Context(), s.tn.ch, scope)
	require.NoError(t, err)
	require.Zero(t, mismatches)

	s.tn.deleteStates(t, s.unattributed)
	mismatches, err = countStateMismatches(t.Context(), s.tn.ch, scope)
	require.NoError(t, err)
	require.Equal(t, int64(1), mismatches, "a finding whose state lost its attribution is reported")
}

func TestBackfillRejectsDuplicateFindings(t *testing.T) {
	t.Parallel()
	rec := Record{ID: uuid.New(), Status: StatusResolved, ChatID: uuid.NewString(), OrganizationID: "org", ChatMessageID: uuid.NewString(), FirstCreatedAt: time.Now(), LastCreatedAt: time.Now()}
	_, err := Backfill(t.Context(), nil, []Record{rec, rec}, BackfillParams{BatchSize: 10, DryRun: true, Progress: nil})
	require.ErrorContains(t, err, "more than once")
}

func TestRecordsRoundTripThroughCSV(t *testing.T) {
	t.Parallel()
	in := []Record{
		{
			ID:               uuid.New(),
			OrganizationID:   "org_1",
			ProjectID:        uuid.NewString(),
			ChatMessageID:    uuid.NewString(),
			FirstCreatedAt:   time.Date(2026, 11, 28, 10, 0, 0, 123456789, time.UTC),
			LastCreatedAt:    time.Date(2026, 11, 29, 10, 0, 0, 1, time.UTC),
			Status:           StatusResolved,
			ChatID:           uuid.NewString(),
			UserID:           "user_1",
			ExternalUserID:   "ext, with \"quotes\"",
			AssistantID:      "",
			ChatSource:       "codex",
			Team:             "Plat\nform ",
			UserEmail:        "o'neil@example.com",
			MessageCreatedAt: time.Date(2026, 11, 28, 9, 59, 0, 1000, time.UTC),
		},
		{
			ID:               uuid.New(),
			OrganizationID:   "org_1",
			ProjectID:        "not-a-uuid",
			ChatMessageID:    "also-not",
			FirstCreatedAt:   time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
			LastCreatedAt:    time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
			Status:           StatusInvalidAnchor,
			MessageCreatedAt: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
		},
	}
	var buf bytes.Buffer
	w, err := NewWriter(&buf)
	require.NoError(t, err)
	for _, r := range in {
		require.NoError(t, w.Write(r))
	}
	require.NoError(t, w.Flush())

	out, err := ReadAll(&buf)
	require.NoError(t, err)
	require.Equal(t, in, out)
}

func TestWriterRefusesCarriageReturns(t *testing.T) {
	t.Parallel()
	w, err := NewWriter(&bytes.Buffer{})
	require.NoError(t, err)
	err = w.Write(Record{ID: uuid.New(), Status: StatusResolved, Team: "a\r\nb"})
	require.ErrorContains(t, err, "team holds a carriage return")
}

func TestNewRecordMarksUnencodableValues(t *testing.T) {
	t.Parallel()
	projectID := uuid.New()
	c := candidate{
		id:             uuid.New(),
		organizationID: "org_1",
		projectID:      projectID.String(),
		chatMessageID:  uuid.NewString(),
		createdAt:      time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
		firstCreatedAt: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
		lastCreatedAt:  time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
	}
	a := riskrepo.GetChatMessageAttributionRow{
		ID:               uuid.New(),
		ChatID:           uuid.New(),
		ProjectID:        uuid.NullUUID{UUID: projectID, Valid: true},
		MessageCreatedAt: pgtype.Timestamptz{},
		UserID:           "user_1",
		ExternalUserID:   "",
		AssistantID:      uuid.Nil,
		ChatSource:       "codex",
		Team:             "Plat\r\nform",
		UserEmail:        "person@example.com",
	}

	rec := newRecord(c, &a)
	require.Equal(t, StatusUnencodableValue, rec.Status)
	require.Empty(t, rec.ChatID)
	require.Empty(t, rec.Team)
	require.Empty(t, rec.UserEmail)

	a.Team = "Platform"
	require.Equal(t, StatusResolved, newRecord(c, &a).Status)

	a.ProjectID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	require.Equal(t, StatusNotFoundInProject, newRecord(c, &a).Status)
	require.Equal(t, StatusNotFoundInProject, newRecord(c, nil).Status)
}

func TestReadAllRejectsMalformedFiles(t *testing.T) {
	t.Parallel()
	row := func(firstCreatedAt, status, chatID string) string {
		return strings.Join(header, ",") + "\n" + uuid.NewString() + ",org,p,m," + firstCreatedAt + ",2026-11-28T10:00:00Z," + status + "," + chatID + ",,,,,,,2026-11-28T10:00:00Z\n"
	}
	tests := []struct {
		name string
		csv  string
		want string
	}{
		{name: "it rejects another header", csv: "id,organization_id\n", want: "header"},
		{name: "it rejects an unknown status", csv: row("2026-11-28T10:00:00Z", "maybe", ""), want: "unknown status"},
		{name: "it rejects a resolved row without a chat", csv: row("2026-11-28T10:00:00Z", "resolved", ""), want: "chat_id"},
		{name: "it rejects a time beyond nanosecond range", csv: row("2300-01-01T00:00:00Z", "not_found_in_project", ""), want: "line 2: parse first_created_at"},
		{name: "it rejects an inverted created_at range", csv: row("2026-11-29T10:00:00Z", "not_found_in_project", ""), want: "before first_created_at"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ReadAll(strings.NewReader(tc.csv))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// TestRefoldMatchesTheMaterializedView pins the refold to
// risk_finding_states_mv: it must fold copies exactly as the view does, or a
// refolded state would disagree with the ones the view writes.
func TestRefoldMatchesTheMaterializedView(t *testing.T) {
	t.Parallel()

	schema, err := os.ReadFile("../../../../clickhouse/schema.sql")
	require.NoError(t, err)
	match := regexp.MustCompile(`(?s)CREATE MATERIALIZED VIEW IF NOT EXISTS risk_finding_states_mv TO risk_finding_states AS\s+SELECT\s+(.*?)\s+FROM risk_findings\s+WHERE shadow = 0\s+GROUP BY organization_id, project_id, id;`).FindSubmatch(schema)
	require.NotNil(t, match, "schema.sql defines risk_finding_states_mv in the expected shape")

	normalize := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	require.Equal(t, normalize(string(match[1])), normalize(statesProjection))

	var aliases []string
	for line := range strings.SplitSeq(statesProjection, ",\n") {
		fields := strings.Fields(line)
		aliases = append(aliases, fields[len(fields)-1])
	}
	require.Equal(t, statesColumns, strings.Join(aliases, ", "), "the insert column list follows the projection's aliases")
}
