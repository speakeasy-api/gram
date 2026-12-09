package efficacy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	meteringv1 "github.com/speakeasy-api/gram/infra/gen/gram/metering/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/metering"
	domainskills "github.com/speakeasy-api/gram/server/internal/skills"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// stubJudge answers per surface, so one batch can mix a session the model
// answers for with one it fails on.
type stubJudge struct {
	results map[string]JudgeResult
	errs    map[string]error
	calls   map[string]int
	inputs  []JudgeInput
}

func newStubJudge() *stubJudge {
	return &stubJudge{
		results: map[string]JudgeResult{},
		errs:    map[string]error{},
		calls:   map[string]int{},
		inputs:  nil,
	}
}

func (s *stubJudge) Judge(_ context.Context, in JudgeInput) (JudgeResult, error) {
	s.calls[in.Surface]++
	s.inputs = append(s.inputs, in)
	if err, ok := s.errs[in.Surface]; ok {
		return JudgeResult{}, err
	}

	return s.results[in.Surface], nil
}

func okVerdict() JudgeResult {
	confidence := "high"
	turns := 2.0

	return JudgeResult{
		Verdict: Verdict{
			Score:           0.8,
			Rationale:       "the agent followed the skill and skipped two dead ends",
			EstTurnsSaved:   &turns,
			EstMinutesSaved: nil,
			ROIConfidence:   &confidence,
			Flags:           []string{"partially_followed"},
		},
		Model:         "test-judge-model",
		PromptVersion: JudgePromptVersion,
	}
}

// failingSink delegates the guard read and fails the insert, standing in for a
// ClickHouse outage.
type failingSink struct {
	ScoreSink
	err error
}

func (f failingSink) InsertSkillEfficacyScores(context.Context, []telemetryrepo.SkillEfficacyScore) error {
	return f.err
}

type invalidDevSink struct {
	ScoreSink
}

func (s invalidDevSink) InsertSkillEfficacyScores(ctx context.Context, rows []telemetryrepo.SkillEfficacyScore) error {
	if rows[0].Surface == SurfaceDev {
		return fmt.Errorf("invalid dev score: %w", telemetryrepo.ErrInvalidSkillEfficacyScore)
	}
	if err := s.ScoreSink.InsertSkillEfficacyScores(ctx, rows); err != nil {
		return fmt.Errorf("insert valid score: %w", err)
	}
	return nil
}

// crashingSink commits the score for real and then kills the pass's context, so
// the mark that follows the insert fails exactly the way a crashed worker leaves
// the row: score in ClickHouse, evaluation still reserved.
type crashingSink struct {
	ScoreSink
	cancel context.CancelFunc
}

func (c crashingSink) InsertSkillEfficacyScores(ctx context.Context, rows []telemetryrepo.SkillEfficacyScore) error {
	if err := c.ScoreSink.InsertSkillEfficacyScores(ctx, rows); err != nil {
		return fmt.Errorf("crashing sink insert: %w", err)
	}
	c.cancel()

	return nil
}

// stealingJudge answers as its delegate does, and first recovers and re-reserves
// the named evaluation under a new owner.
type stealingJudge struct {
	JudgeClient
	db            *pgxpool.Pool
	projectID     uuid.UUID
	evaluationID  uuid.UUID
	newClaimToken uuid.UUID
	surface       string
}

func (s stealingJudge) Judge(ctx context.Context, in JudgeInput) (JudgeResult, error) {
	if in.Surface != s.surface {
		result, err := s.JudgeClient.Judge(ctx, in)
		if err != nil {
			return JudgeResult{}, fmt.Errorf("stealing judge delegate: %w", err)
		}
		return result, nil
	}

	recovered, err := RecoverStaleReservations(ctx, s.db, s.projectID, time.Microsecond, 1)
	if err != nil {
		return JudgeResult{}, fmt.Errorf("stealing judge recover: %w", err)
	}
	if recovered != (RecoveryResult{Recovered: 1, DeadLettered: 0}) {
		return JudgeResult{}, fmt.Errorf("stealing judge recover: got %+v", recovered)
	}

	reserved, err := repo.New(s.db).ReserveSkillEfficacyEvaluations(ctx, repo.ReserveSkillEfficacyEvaluationsParams{
		ReservedOn: today(),
		ClaimToken: s.newClaimToken,
		ProjectID:  s.projectID,
		Ids:        []uuid.UUID{s.evaluationID},
	})
	if err != nil {
		return JudgeResult{}, fmt.Errorf("stealing judge reserve: %w", err)
	}
	if reserved != 1 {
		return JudgeResult{}, fmt.Errorf("stealing judge reserve: reserved %d evaluations", reserved)
	}

	result, err := s.JudgeClient.Judge(ctx, in)
	if err != nil {
		return JudgeResult{}, fmt.Errorf("stealing judge delegate: %w", err)
	}
	return result, nil
}

// blockingJudge never answers on its own, standing in for a provider call that
// hangs rather than failing.
type blockingJudge struct{}

func (blockingJudge) Judge(ctx context.Context, _ JudgeInput) (JudgeResult, error) {
	<-ctx.Done()

	return JudgeResult{}, fmt.Errorf("blocking judge: %w", ctx.Err())
}

// blockingSink hangs the insert, which is the same hazard one step later: the
// judge has already been paid for and the batch is still holding its claim.
type blockingSink struct {
	ScoreSink
}

func (blockingSink) InsertSkillEfficacyScores(ctx context.Context, _ []telemetryrepo.SkillEfficacyScore) error {
	<-ctx.Done()

	return fmt.Errorf("blocking sink insert: %w", ctx.Err())
}

// countingChats records every page read publication makes, which is how a
// transcript shared by two evaluations shows up as a single read, and how a
// long chat shows up as a bounded number of pages instead of one whole-chat
// load.
type countingChats struct {
	TranscriptSource
	loads  map[uuid.UUID]int
	counts map[uuid.UUID]int
	// rows is every message the source handed back across all pages, which is
	// the peak the loader would have held had it read the chat whole.
	rows int
}

func (c *countingChats) CountChatMessages(ctx context.Context, arg chatrepo.CountChatMessagesParams) (int64, error) {
	c.counts[arg.ChatID]++
	count, err := c.TranscriptSource.CountChatMessages(ctx, arg)
	if err != nil {
		return 0, fmt.Errorf("counting chats count transcript: %w", err)
	}

	return count, nil
}

func (c *countingChats) ListChatTranscriptMessagesPage(ctx context.Context, arg transcriptstore.TranscriptPageParams) ([]transcriptstore.ListChatTranscriptMessagesPageRow, error) {
	c.loads[arg.ChatID]++
	rows, err := c.TranscriptSource.ListChatTranscriptMessagesPage(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("counting chats list transcript page: %w", err)
	}
	c.rows += len(rows)

	return rows, nil
}

// flakyChats fails its first read and serves every later one, so a pass holding
// two evaluations of one chat reveals whether the failure was cached.
type flakyChats struct {
	TranscriptSource
	loads int
}

func (f *flakyChats) ListChatTranscriptMessagesPage(ctx context.Context, arg transcriptstore.TranscriptPageParams) ([]transcriptstore.ListChatTranscriptMessagesPageRow, error) {
	f.loads++
	if f.loads == 1 {
		return nil, errors.New("chat read unavailable")
	}

	rows, err := f.TranscriptSource.ListChatTranscriptMessagesPage(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("flaky chats list transcript page: %w", err)
	}

	return rows, nil
}

type stubSuggestionSignaler struct {
	calls [][2]uuid.UUID
	err   error
}

func (s *stubSuggestionSignaler) Signal(_ context.Context, projectID, skillID uuid.UUID) error {
	s.calls = append(s.calls, [2]uuid.UUID{projectID, skillID})
	return s.err
}

type publishHarness struct {
	fixture    efficacyFixture
	scores     *telemetryrepo.Queries
	judge      *stubJudge
	signaler   *stubSuggestionSignaler
	claimToken uuid.UUID
}

func newPublishHarness(t *testing.T, name string) publishHarness {
	t.Helper()

	fixture := newEfficacyFixture(t, name)
	conn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)

	return publishHarness{fixture: fixture, scores: telemetryrepo.New(conn), judge: newStubJudge(), signaler: &stubSuggestionSignaler{}, claimToken: uuid.New()}
}

func (h publishHarness) publisher(t *testing.T, scores ScoreSink) *Publisher {
	t.Helper()

	return NewPublisher(testenv.NewLogger(t), testenv.NewTracerProvider(t), h.fixture.db, scores, h.judge, h.signaler, metering.NewRiskRecorder(gcp.NewNoopPublisher[*meteringv1.MeterReading]()))
}

// today is the reservation day every fixture row spends on unless a test
// backdates it, and the day the guard window's lower bound is derived from.
func today() pgtype.Date {
	return daysAgo(0)
}

// daysAgo is a reservation day offset from today, which is how a test reaches a
// reservation older than guardWindowSlack, or — with a negative offset — one
// taken on a later day than a score already in the sink.
func daysAgo(days int) pgtype.Date {
	day := time.Now().UTC().AddDate(0, 0, -days).Truncate(24 * time.Hour)

	return pgtype.Date{Time: day, InfinityModifier: pgtype.Finite, Valid: true}
}

// reserve enqueues one quiet session's activation and takes it through the
// reservation transition, which is what publication consumes. provider picks the
// surface, which is how a test tells the stub judge one session from another.
func (h publishHarness) reserve(t *testing.T, sessionID string, provider string) Evaluation {
	t.Helper()

	return h.reserveOn(t, sessionID, provider, today())
}

// reserveOn is reserve with an explicit reservation day.
func (h publishHarness) reserveOn(t *testing.T, sessionID string, provider string, reservedOn pgtype.Date) Evaluation {
	t.Helper()
	ctx := t.Context()

	h.fixture.seedChat(t, sessionID, 2, 90*time.Minute)
	h.fixture.observe(t, sessionID, provider, time.Now().UTC().Add(-2*time.Hour))

	_, err := EnqueuePage(ctx, h.fixture.db, &stubFeatures{enabled: true}, h.fixture.projectID, EnqueueCursor{}, 50)
	require.NoError(t, err)

	var target repo.SkillEfficacyEvaluation
	for _, row := range h.fixture.pendingEvaluations(t) {
		if row.SessionID == sessionID {
			target = row
		}
	}
	require.NotEqual(t, uuid.Nil, target.ID, "session must be enqueued")

	reserved, err := repo.New(h.fixture.db).ReserveSkillEfficacyEvaluations(ctx, repo.ReserveSkillEfficacyEvaluationsParams{
		ReservedOn: reservedOn,
		ClaimToken: h.claimToken,
		ProjectID:  h.fixture.projectID,
		Ids:        []uuid.UUID{target.ID},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), reserved)

	target.ClaimToken = uuid.NullUUID{UUID: h.claimToken, Valid: true}
	return NewEvaluation(target)
}

// reserveSharedChat reserves the two evaluations one session produces when it
// is seen on both surfaces: distinct scoring units bound to the same chat, which
// is the batch shape the per-chat transcript cache exists for. A UUID session id
// resolves straight to the chat id, which is what the assistant surface requires.
func (h publishHarness) reserveSharedChat(t *testing.T, sessionID string) (Evaluation, Evaluation) {
	t.Helper()
	ctx := t.Context()

	seenAt := time.Now().UTC().Add(-2 * time.Hour)
	h.fixture.seedChat(t, sessionID, 2, 90*time.Minute)
	h.fixture.observe(t, sessionID, "claude-code", seenAt)
	h.fixture.observeAs(t, sessionID, "assistants", actor{userID: "", email: ""}, seenAt)

	_, err := EnqueuePage(ctx, h.fixture.db, &stubFeatures{enabled: true}, h.fixture.projectID, EnqueueCursor{}, 50)
	require.NoError(t, err)

	surfaces := make(map[string]repo.SkillEfficacyEvaluation, 2)
	ids := make([]uuid.UUID, 0, 2)
	for _, row := range h.fixture.pendingEvaluations(t) {
		surfaces[row.Surface] = row
		ids = append(ids, row.ID)
	}
	require.Len(t, surfaces, 2, "one session on two surfaces is two scoring units")

	reserved, err := repo.New(h.fixture.db).ReserveSkillEfficacyEvaluations(ctx, repo.ReserveSkillEfficacyEvaluationsParams{
		ReservedOn: today(),
		ClaimToken: h.claimToken,
		ProjectID:  h.fixture.projectID,
		Ids:        ids,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), reserved)

	dev := surfaces[SurfaceDev]
	dev.ClaimToken = uuid.NullUUID{UUID: h.claimToken, Valid: true}
	assistant := surfaces[SurfaceAssistant]
	assistant.ClaimToken = uuid.NullUUID{UUID: h.claimToken, Valid: true}

	return NewEvaluation(dev), NewEvaluation(assistant)
}

func (h publishHarness) reservedByID(t *testing.T, id uuid.UUID, claimToken uuid.UUID) (repo.SkillEfficacyEvaluation, bool) {
	t.Helper()

	rows, err := repo.New(h.fixture.db).LoadReservedSkillEfficacyEvaluations(t.Context(), repo.LoadReservedSkillEfficacyEvaluationsParams{
		ClaimToken:    claimToken,
		ProjectID:     h.fixture.projectID,
		ClaimLease:    pgtype.Interval{Microseconds: 0, Days: 0, Months: 0, Valid: true},
		RecoveryAfter: pgtype.Interval{Microseconds: StaleReservationAfter.Microseconds(), Days: 0, Months: 0, Valid: true},
		BatchSize:     50,
	})
	require.NoError(t, err)

	for _, row := range rows {
		if row.ID == id {
			return row, true
		}
	}

	return repo.SkillEfficacyEvaluation{}, false
}

func (h publishHarness) failedAt(t *testing.T, id uuid.UUID) pgtype.Timestamptz {
	t.Helper()

	state, err := repo.New(h.fixture.db).GetSkillEfficacyEvaluationState(t.Context(), repo.GetSkillEfficacyEvaluationStateParams{
		ProjectID: h.fixture.projectID,
		ID:        id,
	})
	require.NoError(t, err)

	return state.FailedAt
}

// spend counts every row whose immutable reservation day holds a budget slot.
func (h publishHarness) spend(t *testing.T) int64 {
	t.Helper()

	count, err := repo.New(h.fixture.db).CountSkillEfficacyOrgSpendForProject(t.Context(), repo.CountSkillEfficacyOrgSpendForProjectParams{
		ProjectID:  h.fixture.projectID,
		ReservedOn: today(),
	})
	require.NoError(t, err)

	return count
}

// publishedIDs returns one entry per stored score row for the given evaluations,
// so a duplicated publication shows up as a repeated id rather than as a single
// one. The guard read is keyed the way publication keys it: the evaluations'
// skill and skill version ids alongside their score ids.
func (h publishHarness) publishedIDs(t *testing.T, evaluations ...Evaluation) []string {
	t.Helper()

	wanted := make([]string, 0, len(evaluations))
	skillIDs := make([]string, 0, len(evaluations))
	skillVersionIDs := make([]string, 0, len(evaluations))
	for _, evaluation := range evaluations {
		wanted = append(wanted, evaluation.ID.String())
		skillIDs = append(skillIDs, evaluation.SkillID.String())
		skillVersionIDs = append(skillVersionIDs, evaluation.SkillVersionID.String())
	}

	day := today().Time
	got, err := h.scores.ListExistingSkillEfficacyScoreIDs(t.Context(), telemetryrepo.ListExistingSkillEfficacyScoreIDsParams{
		OrganizationID:  h.fixture.organizationID,
		ProjectID:       h.fixture.projectID.String(),
		SkillIDs:        skillIDs,
		SkillVersionIDs: skillVersionIDs,
		IDs:             wanted,
		MinCreatedAt:    day.Add(-24 * time.Hour),
		MaxCreatedAt:    day.Add(72 * time.Hour),
	})
	require.NoError(t, err)

	return got
}

func TestPublishScoresReservedEvaluationOnce(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_scores")

	evaluation := h.reserve(t, "claude-session-publish", "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	publisher := h.publisher(t, h.scores)
	result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)
	require.Equal(t, 1, h.judge.calls[SurfaceDev])
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation))

	// The judge is told which skill it is scoring, not just its name.
	require.Len(t, h.judge.inputs, 1)
	require.Equal(t, urn.NewSkill(evaluation.SkillID).String(), h.judge.inputs[0].SkillURN)

	// Scored: no longer reserved, no longer pending, still holding its slot.
	_, stillReserved := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.False(t, stillReserved)
	require.Empty(t, h.fixture.pendingEvaluations(t))
	require.Equal(t, int64(1), h.spend(t))

	// A replayed batch resolves nothing, because the row left the reserved state.
	replay, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 0, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 0}, replay)
	require.Equal(t, 1, h.judge.calls[SurfaceDev], "a replay must not pay for inference again")
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation))
}

func TestPublishPersistsHighConfidenceRecommendationsIdempotently(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_recommendations")
	evaluation := h.reserve(t, "claude-session-recommendations", "claude-code")
	judged := okVerdict()
	durable := []RawRecommendation{
		{IssueType: "obsolete_guidance", ChangeType: "replace_obsolete_guidance", EvidenceMessageIndices: []int{2, 4}, Outcome: "misleading", Note: "first durable recommendation\x00 with export GITHUB_TOKEN=ghp_R2D2C3POLuk3Skywalker1234567890abXyZ", Confidence: "high"},
		{IssueType: "harmful_overconstraint", ChangeType: "relax_constraint", EvidenceMessageIndices: []int{7}, Outcome: "harmful", Note: "second durable recommendation", Confidence: "high"},
	}
	legacyIdentity := RawRecommendation{Outcome: durable[0].Outcome, Note: durable[0].Note, Confidence: durable[0].Confidence}
	require.Equal(t, recommendationFeedbackID(evaluation.ID, legacyIdentity), recommendationFeedbackID(evaluation.ID, durable[0]), "v11 taxonomy and evidence do not change stable feedback ids")
	judged.Verdict.Recommendations = append([]RawRecommendation{{IssueType: "guidance_gap", ChangeType: "add_missing_requirement", EvidenceMessageIndices: []int{2}, Outcome: "did_not_help", Note: "low confidence evidence", Confidence: "low"}}, durable...)
	h.judge.results[SurfaceDev] = judged

	failed, err := h.publisher(t, failingSink{ScoreSink: h.scores, err: errors.New("clickhouse unavailable")}).Publish(
		t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil,
	)
	require.ErrorIs(t, err, ErrRetryable)
	require.Equal(t, 1, failed.Retryable)
	require.Empty(t, h.publishedIDs(t, evaluation))
	require.Equal(t, [][2]uuid.UUID{{h.fixture.projectID, evaluation.SkillID}}, h.signaler.calls)

	judged.Verdict.Recommendations = []RawRecommendation{durable[1], durable[0]}
	h.judge.results[SurfaceDev] = judged
	retry, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, 1, retry.Scored)
	require.Len(t, h.signaler.calls, 2, "one workflow signal is sent after each complete durable write attempt")

	feedback, err := repo.New(h.fixture.db).ListSkillFeedbackByID(t.Context(), repo.ListSkillFeedbackByIDParams{
		ProjectID:       h.fixture.projectID,
		SkillID:         uuid.NullUUID{UUID: evaluation.SkillID, Valid: true},
		CursorCreatedAt: pgtype.Timestamptz{},
		CursorID:        uuid.NullUUID{},
		PageLimit:       10,
	})
	require.NoError(t, err)
	require.Len(t, feedback, 2, "deterministic ids make the retry a project-scoped no-op")
	feedbackByID := make(map[uuid.UUID]repo.SkillFeedback, len(feedback))
	for _, stored := range feedback {
		feedbackByID[stored.ID] = stored
	}

	for _, expected := range durable {
		if expected.Outcome == "misleading" {
			expected.Note = `first durable recommendation\u0000 with export GITHUB_TOKEN=<redacted>`
		}
		stored, ok := feedbackByID[recommendationFeedbackID(evaluation.ID, expected)]
		require.True(t, ok)
		require.Equal(t, evaluation.SkillVersionID, stored.SkillVersionID.UUID)
		require.Equal(t, string(domainskills.FeedbackSourceDev), stored.Source)
		require.Equal(t, expected.Outcome, stored.Outcome)
		require.Equal(t, expected.Note, stored.Note.String)
		require.Equal(t, evaluation.SessionID, stored.SessionID.String)
		require.False(t, stored.UserID.Valid)
		require.False(t, stored.UserEmail.Valid)
		if expected.Outcome == "misleading" {
			require.Contains(t, stored.Note.String, "first durable recommendation", "redaction preserves actionable evidence")
			require.Contains(t, stored.Note.String, `\u0000`)
			require.Contains(t, stored.Note.String, recommendationRedaction)
			require.NotContains(t, stored.Note.String, "ghp_R2D2C3POLuk3Skywalker1234567890abXyZ")
		}
	}
}

func TestPublishSignalFailureLeavesFeedbackDurableAndStillScores(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_signal_failure")
	evaluation := h.reserve(t, "claude-session-signal-failure", "claude-code")
	judged := okVerdict()
	judged.Verdict.Recommendations = []RawRecommendation{{IssueType: "guidance_gap", ChangeType: "add_missing_requirement", EvidenceMessageIndices: []int{1}, Outcome: "did_not_help", Note: "durable evidence", Confidence: "high"}}
	h.judge.results[SurfaceDev] = judged
	h.signaler.err = errors.New("temporal unavailable")

	result, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, 1, result.Scored)
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation), "the daily sweep covers a failed best-effort workflow signal")

	feedback, err := repo.New(h.fixture.db).ListSkillFeedbackByID(t.Context(), repo.ListSkillFeedbackByIDParams{
		ProjectID:       h.fixture.projectID,
		SkillID:         uuid.NullUUID{UUID: evaluation.SkillID, Valid: true},
		CursorCreatedAt: pgtype.Timestamptz{},
		CursorID:        uuid.NullUUID{},
		PageLimit:       10,
	})
	require.NoError(t, err)
	require.Len(t, feedback, 1)
	require.Len(t, h.signaler.calls, 1)
}

func TestPublishMeterFailureLeavesRecommendationAndScoreDurableWithoutChargingAttempt(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_meter_failure")
	evaluation := h.reserve(t, "claude-session-meter-failure", "claude-code")
	judged := okVerdict()
	judged.Verdict.Recommendations = []RawRecommendation{{IssueType: "guidance_gap", ChangeType: "add_missing_requirement", EvidenceMessageIndices: []int{1}, Outcome: "did_not_help", Note: "durable evidence with export GITHUB_TOKEN=ghp_R2D2C3POLuk3Skywalker1234567890abXyZ", Confidence: "high"}}
	h.judge.results[SurfaceDev] = judged

	meterPublisher := gcp.NewMockPublisher[*meteringv1.MeterReading]()
	releaseMeter := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseMeter) })
	t.Cleanup(release)
	meterContexts := make(chan context.Context, 1)
	meterPublisher.On("Publish", mock.Anything, mock.Anything).Return(errors.New("meter unavailable")).Once().Run(func(args mock.Arguments) {
		recordCtx, ok := args.Get(0).(context.Context)
		require.True(t, ok)
		meterContexts <- recordCtx
		select {
		case <-releaseMeter:
		case <-recordCtx.Done():
		}
	})
	logFile, err := os.CreateTemp(t.TempDir(), "meter.log")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, logFile.Close()) })
	publisher := h.publisher(t, h.scores)
	publisher.logger = slog.New(slog.NewJSONHandler(logFile, nil))
	// Recording stays blocked until durable publication finishes and cancels
	// its evaluation context, so the recording context must be independent.
	publisher.riskRecorder = metering.NewRiskRecorder(meterPublisher)

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation))

	feedback, err := repo.New(h.fixture.db).ListSkillFeedbackByID(t.Context(), repo.ListSkillFeedbackByIDParams{
		ProjectID:       h.fixture.projectID,
		SkillID:         uuid.NullUUID{UUID: evaluation.SkillID, Valid: true},
		CursorCreatedAt: pgtype.Timestamptz{},
		CursorID:        uuid.NullUUID{},
		PageLimit:       10,
	})
	require.NoError(t, err)
	require.Len(t, feedback, 1)
	require.Equal(t, "durable evidence with export GITHUB_TOKEN=<redacted>", feedback[0].Note.String)

	state, err := repo.New(h.fixture.db).GetSkillEfficacyEvaluationState(t.Context(), repo.GetSkillEfficacyEvaluationStateParams{
		ProjectID: h.fixture.projectID,
		ID:        evaluation.ID,
	})
	require.NoError(t, err)
	require.Equal(t, "scored", state.State)
	require.Zero(t, state.Attempts, "meter publication failure must not charge an efficacy retry attempt")
	var recordCtx context.Context
	select {
	case recordCtx = <-meterContexts:
	case <-time.After(time.Second):
		t.Fatal("usage recording did not start")
	}
	require.NoError(t, recordCtx.Err(), "evaluation completion must not cancel usage recording")
	_, bounded := recordCtx.Deadline()
	require.True(t, bounded, "detached usage recording must still have a deadline")
	release()
	require.Eventually(t, func() bool {
		logs, err := os.ReadFile(logFile.Name())
		return err == nil && bytes.Contains(logs, []byte("meter unavailable"))
	}, time.Second, time.Millisecond)
	meterPublisher.AssertExpectations(t)
}

// The subject of a reservation can be deleted while the batch is in flight, so
// the judge inputs recheck the liveness the reservation checked. The batch
// resolves nothing: no inference is paid for and no score is written. The row
// keeps its reservation until a stale reset returns it to pending, where the
// candidate guard keeps it out of every page.
func TestPublishSkipsEvaluationWhoseChatWasDeleted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newPublishHarness(t, "skill_efficacy_publish_deleted_chat")

	evaluation := h.reserve(t, "claude-session-deleted", "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	deleted, err := chatrepo.New(h.fixture.db).SoftDeleteChat(ctx, chatrepo.SoftDeleteChatParams{
		ProjectID: h.fixture.projectID,
		ID:        evaluation.ChatID,
	})
	require.NoError(t, err)
	require.True(t, deleted.Deleted)

	result, err := h.publisher(t, h.scores).Publish(ctx, h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 0, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 0}, result)
	require.Zero(t, h.judge.calls[SurfaceDev], "a deleted chat is never judged")
	require.Empty(t, h.publishedIDs(t, evaluation), "a deleted chat is never scored")

	_, stillReserved := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.True(t, stillReserved, "publication invents no terminal state for the row")

	recovered, err := RecoverStaleReservations(ctx, h.fixture.db, h.fixture.projectID, time.Microsecond, 1)
	require.NoError(t, err)
	require.Equal(t, RecoveryResult{Recovered: 1, DeadLettered: 0}, recovered)
	require.Empty(t, h.fixture.pendingEvaluations(t), "the row returns to pending and stays ineligible")
	require.Equal(t, int64(1), h.spend(t), "recovery retains the row's spend reservation")
}

func TestPublishRetryAfterFailureBetweenInsertAndMark(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_partial")

	evaluation := h.reserve(t, "claude-session-partial", "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	// The state a crash between the insert and the mark leaves behind: the score
	// is committed under the evaluation id, the row is still reserved.
	committed := okVerdict()
	require.NoError(t, h.scores.InsertSkillEfficacyScores(t.Context(), []telemetryrepo.SkillEfficacyScore{{
		ID:                 evaluation.ID,
		CreatedAt:          time.Now().UTC(),
		OrganizationID:     h.fixture.organizationID,
		ProjectID:          h.fixture.projectID.String(),
		SessionID:          evaluation.SessionID,
		SkillID:            evaluation.SkillID,
		SkillVersionID:     evaluation.SkillVersionID,
		CanonicalSHA256:    evaluation.CanonicalSha256,
		Surface:            evaluation.Surface,
		TraceID:            nil,
		GramChatID:         evaluation.ChatID.String(),
		Score:              committed.Verdict.Score,
		Rationale:          committed.Verdict.Rationale,
		EstTurnsSaved:      committed.Verdict.EstTurnsSaved,
		EstMinutesSaved:    committed.Verdict.EstMinutesSaved,
		ROIConfidence:      committed.Verdict.ROIConfidence,
		Flags:              committed.Verdict.Flags,
		JudgeModel:         committed.Model,
		JudgePromptVersion: committed.PromptVersion,
	}}))

	result, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 1, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)
	require.Zero(t, h.judge.calls[SurfaceDev], "the guard must run before the judge")
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation), "the retry inserts nothing")

	_, stillReserved := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.False(t, stillReserved)
	require.Equal(t, int64(1), h.spend(t))
}

func TestPublishRetryFindsScoreOfReservationOlderThanGuardSlack(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_aged_reservation")

	// Reserved days ago, so the day the row spent its budget on is further in the
	// past than guardWindowSlack: a window bounded only by reserved_on would end
	// before the score this pass is about to insert.
	evaluation := h.reserveOn(t, "claude-session-aged", "claude-code", daysAgo(4))
	h.judge.results[SurfaceDev] = okVerdict()

	crashCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	crashed, err := h.publisher(t, crashingSink{ScoreSink: h.scores, cancel: cancel}).Publish(crashCtx, h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.ErrorIs(t, err, ErrRetryable)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 1}, crashed)
	require.Equal(t, 1, h.judge.calls[SurfaceDev])
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation))

	row, ok := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.True(t, ok, "the mark never ran, so the row is still reserved")
	require.Equal(t, StateReserved, row.State)

	// The retry's guard has to see the committed score even though it was stamped
	// long after the reservation day.
	retry, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 1, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, retry)
	require.Equal(t, 1, h.judge.calls[SurfaceDev], "the retry must not pay for inference again")
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation), "the retry inserts nothing")

	_, stillReserved := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.False(t, stillReserved)
	require.Empty(t, h.fixture.pendingEvaluations(t))
}

func TestPublishRetryFindsScoreAfterRecoveryRetainsReservationDay(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_stale_reset")
	ctx := t.Context()
	queries := repo.New(h.fixture.db)

	evaluation := h.reserve(t, "claude-session-stale-reset", "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	// A pass commits the score and dies before marking, leaving the row reserved.
	crashCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	crashed, err := h.publisher(t, crashingSink{ScoreSink: h.scores, cancel: cancel}).Publish(crashCtx, h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.ErrorIs(t, err, ErrRetryable)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 1}, crashed)
	require.Equal(t, 1, h.judge.calls[SurfaceDev])

	// The reservation then goes stale and returns to the queue. Recovery charges
	// the abandoned attempt but retains the original spend day.
	recovered, err := RecoverStaleReservations(ctx, h.fixture.db, h.fixture.projectID, time.Microsecond, 1)
	require.NoError(t, err)
	require.Equal(t, RecoveryResult{Recovered: 1, DeadLettered: 0}, recovered)
	require.Equal(t, int64(1), h.spend(t))

	// A later pass re-reserves it on a later UTC day. reserved_on remains the day
	// the immutable spend was first taken.
	newClaimToken := uuid.New()
	reserved, err := queries.ReserveSkillEfficacyEvaluations(ctx, repo.ReserveSkillEfficacyEvaluationsParams{
		ReservedOn: daysAgo(-1),
		ClaimToken: newClaimToken,
		ProjectID:  h.fixture.projectID,
		Ids:        []uuid.UUID{evaluation.ID},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), reserved)
	row, ok := h.reservedByID(t, evaluation.ID, newClaimToken)
	require.True(t, ok)
	require.Equal(t, today().Time, row.ReservedOn.Time)
	require.Equal(t, int32(1), row.Attempts)
	require.Equal(t, newClaimToken, row.ClaimToken.UUID)

	// The evaluation's created_at guard finds the committed score and the new
	// owner completes the row without paying for inference again.
	retry, err := h.publisher(t, h.scores).Publish(ctx, h.fixture.projectID, newClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 1, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, retry)
	require.Equal(t, 1, h.judge.calls[SurfaceDev], "the guard must find the score the crashed pass wrote")
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation), "the retry inserts no duplicate")

	_, stillReserved := h.reservedByID(t, evaluation.ID, newClaimToken)
	require.False(t, stillReserved)
	require.Empty(t, h.fixture.pendingEvaluations(t))
}

func TestPublishModelFailuresChargeAttemptsAndBatchContinues(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_model_failure")

	failing := h.reserve(t, "claude-session-model-failure", "claude-code")
	healthy := h.reserve(t, uuid.NewString(), "assistants")
	h.judge.errs[SurfaceDev] = fmt.Errorf("unparseable judge output: %w", ErrModelFailure)
	h.judge.results[SurfaceAssistant] = okVerdict()

	publisher := h.publisher(t, h.scores)
	batch := []uuid.UUID{failing.ID, healthy.ID}

	first, err := publisher.Publish(t.Context(), h.fixture.projectID, failing.ClaimToken, batch, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 2, AlreadyPublished: 0, Scored: 1, ModelFailures: 1, Failed: 0, Retryable: 0}, first)
	require.Equal(t, []string{healthy.ID.String()}, h.publishedIDs(t, failing, healthy))

	// Non-terminal: still reserved, so its budget slot stays spent and no second
	// reservation can re-spend the unit.
	row, ok := h.reservedByID(t, failing.ID, failing.ClaimToken)
	require.True(t, ok)
	require.Equal(t, StateReserved, row.State)
	require.Equal(t, int32(1), row.Attempts)

	second, err := publisher.Publish(t.Context(), h.fixture.projectID, failing.ClaimToken, batch, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 1, Failed: 0, Retryable: 0}, second)
	row, ok = h.reservedByID(t, failing.ID, failing.ClaimToken)
	require.True(t, ok)
	require.Equal(t, StateReserved, row.State)
	require.Equal(t, int32(2), row.Attempts)

	third, err := publisher.Publish(t.Context(), h.fixture.projectID, failing.ClaimToken, batch, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 1, Retryable: 0}, third)

	_, ok = h.reservedByID(t, failing.ID, failing.ClaimToken)
	require.False(t, ok, "the third model failure is terminal")
	require.Empty(t, h.fixture.pendingEvaluations(t), "a failed evaluation never returns to pending")
	require.Equal(t, []string{healthy.ID.String()}, h.publishedIDs(t, failing, healthy), "a failed judge writes no score")
	require.Equal(t, int64(2), h.spend(t), "terminal failure retains both spend reservations")
	require.True(t, h.failedAt(t, failing.ID).Valid)
	require.Equal(t, 3, h.judge.calls[SurfaceDev])
	require.Equal(t, 1, h.judge.calls[SurfaceAssistant])
}

func TestPublishRateLimitLeavesEvaluationUntouched(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_ratelimit")

	evaluation := h.reserve(t, "claude-session-ratelimit", "claude-code")
	h.judge.errs[SurfaceDev] = fmt.Errorf("skill efficacy judge call: %w", ErrRetryable)

	result, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.ErrorIs(t, err, ErrRetryable)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 1}, result)

	row, ok := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.True(t, ok)
	require.Equal(t, StateReserved, row.State)
	require.Zero(t, row.Attempts, "infrastructure failures charge no attempt")
	require.Empty(t, h.publishedIDs(t, evaluation))
}

func TestPublishThrottledJudgeLeavesEvaluationUntouched(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_throttled")

	evaluation := h.reserve(t, "claude-session-throttled", "claude-code")
	h.judge.errs[SurfaceDev] = fmt.Errorf("skill efficacy judge call: %w: %w", ErrRetryable, openrouter.ErrRateLimited)

	result, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 0, Throttled: 1}, result)

	row, ok := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.True(t, ok)
	require.Equal(t, StateReserved, row.State)
	require.Zero(t, row.Attempts, "a throttled call charges no attempt")
	require.Empty(t, h.publishedIDs(t, evaluation))
}

// A sink failure lands after the judge has answered and been paid for, and the
// guard has nothing to find, so every retry buys that inference again. The row
// is still retried — the failure is infrastructure — but the attempt is charged,
// which is what bounds the paid calls one evaluation can ever cost.
func TestPublishClickHouseFailureRetriesUnderABoundedAttemptBudget(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_sink_failure")

	evaluation := h.reserve(t, "claude-session-sink-failure", "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	publisher := h.publisher(t, failingSink{ScoreSink: h.scores, err: errors.New("clickhouse unavailable")})
	batch := []uuid.UUID{evaluation.ID}

	for attempt := 1; attempt < MaxModelAttempts; attempt++ {
		result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, batch, nil)
		require.ErrorIs(t, err, ErrRetryable)
		require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 1}, result)

		row, ok := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
		require.True(t, ok)
		require.Equal(t, StateReserved, row.State, "a sink failure is still infrastructure, so the row stays claimable")
		require.Equal(t, int32(attempt), row.Attempts)
	}

	final, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, batch, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 1, Retryable: 0}, final)

	_, ok := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.False(t, ok, "the attempt ceiling terminates the row rather than paying for it again")
	require.Empty(t, h.fixture.pendingEvaluations(t), "a failed evaluation never returns to pending")
	require.Empty(t, h.publishedIDs(t, evaluation))
	require.Equal(t, int64(1), h.spend(t), "terminal failure retains its spend reservation")
	require.True(t, h.failedAt(t, evaluation.ID).Valid)
	require.Equal(t, MaxModelAttempts, h.judge.calls[SurfaceDev], "a broken sink cannot buy the same inference forever")

	// A row the ceiling terminated is out of the batch, so a later pass judges
	// nothing at all for it.
	after, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, batch, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 0, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 0}, after)
	require.Equal(t, MaxModelAttempts, h.judge.calls[SurfaceDev])
}

func TestPublishClickHouseConstraintFailureTerminatesOnlyInvalidRow(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_sink_constraint")

	invalid := h.reserve(t, "claude-session-sink-constraint", "claude-code")
	healthy := h.reserve(t, uuid.NewString(), "assistants")
	h.judge.results[SurfaceDev] = okVerdict()
	h.judge.results[SurfaceAssistant] = okVerdict()

	result, err := h.publisher(t, invalidDevSink{ScoreSink: h.scores}).Publish(
		t.Context(), h.fixture.projectID, invalid.ClaimToken, []uuid.UUID{invalid.ID, healthy.ID}, nil,
	)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 2, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 1, Retryable: 0}, result)
	require.Equal(t, 1, h.judge.calls[SurfaceDev])
	require.Equal(t, 1, h.judge.calls[SurfaceAssistant])
	require.Equal(t, []string{healthy.ID.String()}, h.publishedIDs(t, invalid, healthy))

	_, stillReserved := h.reservedByID(t, invalid.ID, invalid.ClaimToken)
	require.False(t, stillReserved)
	require.Equal(t, int64(2), h.spend(t), "terminal validation failure retains both spend reservations")
	require.True(t, h.failedAt(t, invalid.ID).Valid)
}

func TestPublishNormalizesJudgeClientOutputBeforeTheSink(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "efficacy_publish_normalize_boundary")

	evaluation := h.reserve(t, "claude-session-normalize-boundary", "claude-code")
	invalidConfidence := "invented"
	h.judge.results[SurfaceDev] = JudgeResult{
		Verdict: Verdict{
			Score:           5,
			Rationale:       strings.Repeat("é", maxRationaleRunes+1),
			EstTurnsSaved:   new(-1.0),
			EstMinutesSaved: nil,
			ROIConfidence:   &invalidConfidence,
			Flags:           []string{"invented", "harmful", "harmful"},
		},
		Model:         "test-judge-model",
		PromptVersion: JudgePromptVersion,
	}

	result, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation))
}

func TestPublishClaimsLegacyTokenlessReservation(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_legacy_claim")

	evaluation := h.reserve(t, "claude-session-legacy-claim", "claude-code")
	cleared, err := repo.New(h.fixture.db).ClearSkillEfficacyClaimTokenFixture(t.Context(), repo.ClearSkillEfficacyClaimTokenFixtureParams{
		ProjectID: h.fixture.projectID,
		ID:        evaluation.ID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), cleared)
	h.judge.results[SurfaceDev] = okVerdict()

	result, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, uuid.Nil, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)
	require.Equal(t, []string{evaluation.ID.String()}, h.publishedIDs(t, evaluation))
}

func TestPublishTokenlessWorkerCannotAdoptClaimedReservation(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_tokenless_fence")

	evaluation := h.reserve(t, "claude-session-tokenless-fence", "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	result, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, uuid.Nil, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{}, result)
	require.Empty(t, h.publishedIDs(t, evaluation))
	_, stillReserved := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.True(t, stillReserved, "a tokenless worker must not adopt another owner's claim")
}

// A recovered row can be re-reserved while its old publisher is still judging.
// The old claim token must not publish or otherwise mutate the new owner's row.
func TestPublishStaleClaimCannotPublishNewlyOwnedReservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newPublishHarness(t, "skill_efficacy_publish_charge_unreserved")

	stolen := h.reserve(t, "claude-session-charge-unreserved", "claude-code")
	healthy := h.reserve(t, uuid.NewString(), "assistants")
	h.judge.results[SurfaceDev] = okVerdict()
	h.judge.results[SurfaceAssistant] = okVerdict()

	publisher := h.publisher(t, h.scores)
	newClaimToken := uuid.New()
	publisher.judge = stealingJudge{
		JudgeClient:   publisher.judge,
		db:            h.fixture.db,
		projectID:     h.fixture.projectID,
		evaluationID:  stolen.ID,
		newClaimToken: newClaimToken,
		surface:       SurfaceDev,
	}

	result, err := publisher.Publish(ctx, h.fixture.projectID, stolen.ClaimToken, []uuid.UUID{stolen.ID, healthy.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 2, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result,
		"the stale score write is a no-op and the rest of the batch still runs")
	require.Equal(t, []string{healthy.ID.String()}, h.publishedIDs(t, stolen, healthy))

	row, ok := h.reservedByID(t, stolen.ID, newClaimToken)
	require.True(t, ok)
	require.Equal(t, StateReserved, row.State)
	require.Equal(t, int32(1), row.Attempts, "only recovery charges the abandoned owner")
	require.Equal(t, newClaimToken, row.ClaimToken.UUID)
	require.False(t, row.FailedAt.Valid)
}

func TestPublishReadsSharedChatTranscriptOncePerPass(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_shared_chat")

	dev, assistant := h.reserveSharedChat(t, uuid.NewString())
	h.judge.results[SurfaceDev] = okVerdict()
	h.judge.results[SurfaceAssistant] = okVerdict()

	publisher := h.publisher(t, h.scores)
	chats := &countingChats{TranscriptSource: publisher.chats, loads: map[uuid.UUID]int{}, counts: map[uuid.UUID]int{}, rows: 0}
	publisher.chats = chats

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, dev.ClaimToken, []uuid.UUID{dev.ID, assistant.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 2, AlreadyPublished: 0, Scored: 2, ModelFailures: 0, Failed: 0, Retryable: 0}, result)

	require.Equal(t, dev.ChatID, assistant.ChatID, "both units score the same session")
	require.Equal(t, map[uuid.UUID]int{dev.ChatID: 1}, chats.loads, "the shared chat is read once for the whole pass")

	// Both judge calls were handed the one rendering that read produced.
	require.Len(t, h.judge.inputs, 2)
	require.NotEmpty(t, h.judge.inputs[0].Transcript.Messages)
	require.Equal(t, h.judge.inputs[0].Transcript, h.judge.inputs[1].Transcript)
}

func TestPublishDoesNotCacheAFailedTranscriptRead(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_read_failure")

	dev, assistant := h.reserveSharedChat(t, uuid.NewString())
	h.judge.results[SurfaceDev] = okVerdict()
	h.judge.results[SurfaceAssistant] = okVerdict()

	publisher := h.publisher(t, h.scores)
	chats := &flakyChats{TranscriptSource: publisher.chats, loads: 0}
	publisher.chats = chats

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, dev.ClaimToken, []uuid.UUID{dev.ID, assistant.ID}, nil)
	require.ErrorIs(t, err, ErrRetryable)
	require.Equal(t, PublishResult{Loaded: 2, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 1}, result)
	require.Equal(t, 2, chats.loads, "the second evaluation re-reads rather than inheriting the failure")

	// Whichever of the two the batch reached first is the one that failed, and it
	// is left exactly as it was found.
	published := h.publishedIDs(t, dev, assistant)
	require.Len(t, published, 1, "the evaluation whose read failed wrote no score")

	unread := dev.ID
	if published[0] == dev.ID.String() {
		unread = assistant.ID
	}
	row, ok := h.reservedByID(t, unread, dev.ClaimToken)
	require.True(t, ok)
	require.Equal(t, StateReserved, row.State)
	require.Zero(t, row.Attempts, "a failed transcript read charges no attempt")
}

func TestPublishTimesOutAHungJudge(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_judge_hang")

	evaluation := h.reserve(t, "claude-session-judge-hang", "claude-code")

	publisher := h.publisher(t, h.scores)
	require.Equal(t, publishEvaluationTimeout, publisher.evaluationTimeout, "the bound a constructed publisher runs under")
	// Shortened for the test only: what is asserted is that the bound cuts the
	// hang, not how long the production bound is.
	publisher.evaluationTimeout = 100 * time.Millisecond
	publisher.judge = blockingJudge{}

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.ErrorIs(t, err, ErrRetryable, "a hang is infrastructure, so the same rows are retried")
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 1}, result)

	row, ok := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.True(t, ok)
	require.Equal(t, StateReserved, row.State)
	require.Zero(t, row.Attempts, "a hang charges no attempt")
	require.Empty(t, row.LastError.String)
	require.Empty(t, h.publishedIDs(t, evaluation))
}

func TestPublishTimesOutAHungSink(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_sink_hang")

	evaluation := h.reserve(t, "claude-session-sink-hang", "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	publisher := h.publisher(t, blockingSink{ScoreSink: h.scores})
	publisher.evaluationTimeout = 100 * time.Millisecond

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.ErrorIs(t, err, ErrRetryable)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 0, Failed: 0, Retryable: 1}, result)
	require.Equal(t, 1, h.judge.calls[SurfaceDev])

	row, ok := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.True(t, ok)
	require.Equal(t, StateReserved, row.State)
	require.Zero(t, row.Attempts)
	require.Empty(t, h.publishedIDs(t, evaluation))
}

func TestPublishModelFailureRecordsClassNotProviderDetail(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_failure_redaction")

	evaluation := h.reserve(t, "claude-session-redaction", "claude-code")

	// A provider error body can quote the request back, and the request carries
	// the session transcript: whatever the model says must reach neither the
	// column nor the log.
	const echoed = "leaked-transcript-fragment-0123456789"
	h.judge.errs[SurfaceDev] = fmt.Errorf("openrouter rejected efficacy judge request: %w: 400 %s", ErrModelFailure, echoed)

	var logs bytes.Buffer
	publisher := NewPublisher(slog.New(slog.NewJSONHandler(&logs, nil)), testenv.NewTracerProvider(t), h.fixture.db, h.scores, h.judge, h.signaler, metering.NewRiskRecorder(gcp.NewNoopPublisher[*meteringv1.MeterReading]()))

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 0, ModelFailures: 1, Failed: 0, Retryable: 0}, result)

	row, ok := h.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
	require.True(t, ok)
	require.Equal(t, int32(1), row.Attempts)
	require.Equal(t, modelFailureClass, row.LastError.String)

	// The log identifies the row and classifies the failure, and says nothing the
	// provider said.
	logged := logs.String()
	require.NotContains(t, logged, echoed)
	require.NotContains(t, row.LastError.String, echoed)
	require.Contains(t, logged, modelFailureClass)
	require.Contains(t, logged, evaluation.ID.String())
	require.Contains(t, logged, urn.NewSkill(evaluation.SkillID).String())
	require.Contains(t, logged, evaluation.SessionID)
	require.Contains(t, logged, evaluation.ChatID.String())
}

// seedTranscriptMessages appends messages to a chat, oldest first: message i is
// stamped i seconds after start and carries bodyFor(i), which is how a test
// builds a session long enough — or wide enough — to make the loader page.
func (h publishHarness) seedTranscriptMessages(t *testing.T, chatID uuid.UUID, projectID uuid.NullUUID, start time.Time, roles []string, bodyFor func(i int) string, count int) {
	t.Helper()

	queries := chatrepo.New(h.fixture.db)
	for i := range count {
		_, err := queries.SeedChatTranscriptMessage(t.Context(), chatrepo.SeedChatTranscriptMessageParams{
			ChatID:    chatID,
			ProjectID: projectID,
			Role:      roles[i%len(roles)],
			Content:   bodyFor(i),
			CreatedAt: conv.ToPGTimestamptz(start.Add(time.Duration(i) * time.Second)),
		})
		require.NoError(t, err)
	}
}

// wholeChatTranscript is the rendering the pre-paging loader produced: the whole
// chat read at once and handed straight to RenderTranscript. It is the oracle
// the paged loader is held to.
func (h publishHarness) wholeChatTranscript(t *testing.T, chatID uuid.UUID) Transcript {
	t.Helper()

	messages, err := chatrepo.New(h.fixture.db).ListChatMessages(t.Context(), chatrepo.ListChatMessagesParams{
		ChatID:    chatID,
		ProjectID: h.fixture.projectID,
	})
	require.NoError(t, err)

	inputs := make([]TranscriptInput, 0, len(messages))
	for _, m := range messages {
		inputs = append(inputs, TranscriptInput{
			ID:               m.ID,
			Seq:              m.Seq,
			CreatedAt:        m.CreatedAt,
			Role:             m.Role,
			Content:          m.Content,
			ToolCalls:        m.ToolCalls,
			ToolCallID:       m.ToolCallID,
			ToolURN:          m.ToolUrn,
			ToolOutcome:      m.ToolOutcome,
			ToolOutcomeNotes: m.ToolOutcomeNotes,
		})
	}

	return RenderTranscript(inputs)
}

// transcriptPayload is the transcript exactly as it travels in the judge's user
// turn, which is the level the paged and whole-chat renderings have to agree at:
// semantic equality is not enough, because the bytes are what the model reads
// and what the score is attributed to.
func transcriptPayload(t *testing.T, transcript Transcript) string {
	t.Helper()

	payload, err := json.Marshal(transcript)
	require.NoError(t, err)

	return string(payload)
}

// requireSameTranscript fails on any difference between the two — omission
// marker, message set, field order alike.
func requireSameTranscript(t *testing.T, want Transcript, got Transcript) {
	t.Helper()

	require.Equal(t, transcriptPayload(t, want), transcriptPayload(t, got), "the paged rendering must be byte-for-byte the whole-chat rendering")
}

func TestPublishPagedTranscriptMatchesAWholeChatRead(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_paged_exact")

	session := uuid.NewString()
	evaluation := h.reserve(t, session, "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	// Several pages' worth of a mixed transcript that still fits the budget
	// whole, so the paged loader must read all of it and land on the same
	// rendering the whole-chat read produces.
	h.seedTranscriptMessages(t,
		evaluation.ChatID,
		uuid.NullUUID{UUID: h.fixture.projectID, Valid: true},
		time.Now().UTC().Add(-6*time.Hour),
		[]string{"user", "assistant", "tool", "system"},
		func(i int) string { return fmt.Sprintf("message-%02d: %s", i, strings.Repeat("x", i*7)) },
		45,
	)

	publisher := h.publisher(t, h.scores)
	chats := &countingChats{TranscriptSource: publisher.chats, loads: map[uuid.UUID]int{}, counts: map[uuid.UUID]int{}, rows: 0}
	publisher.chats = chats

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)

	require.Len(t, h.judge.inputs, 1)
	got := h.judge.inputs[0].Transcript
	requireSameTranscript(t, h.wholeChatTranscript(t, evaluation.ChatID), got)
	require.Empty(t, got.Omitted, "nothing was dropped, so the marker stays absent")
	require.Len(t, got.Messages, 47, "the two seeded messages plus the mixed transcript")
	require.Greater(t, chats.loads[evaluation.ChatID], 1, "a transcript past one page is read in pages")
}

func TestPublishBoundsPagesForALongTranscript(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_long_transcript")

	session := uuid.NewString()
	evaluation := h.reserve(t, session, "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	// Sixty bodies of 6000 runes are three times the rendering budget, so the
	// loader has to stop well short of the chat.
	const longMessages = 60
	h.seedTranscriptMessages(t,
		evaluation.ChatID,
		uuid.NullUUID{UUID: h.fixture.projectID, Valid: true},
		time.Now().UTC().Add(-time.Hour),
		[]string{"user", "assistant"},
		func(i int) string { return fmt.Sprintf("message-%02d: %s", i, strings.Repeat("y", 6000)) },
		longMessages,
	)
	total := longMessages + 2

	publisher := h.publisher(t, h.scores)
	chats := &countingChats{TranscriptSource: publisher.chats, loads: map[uuid.UUID]int{}, counts: map[uuid.UUID]int{}, rows: 0}
	publisher.chats = chats

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)

	require.Len(t, h.judge.inputs, 1)
	got := h.judge.inputs[0].Transcript

	// Bounded: the loader never held the chat, and it overshoots the rendering
	// it sends by at most the page that stopped it.
	require.Less(t, chats.rows, total, "the whole chat was never read")
	require.LessOrEqual(t, chats.rows, len(got.Messages)+transcriptPageSize, "the read overshoots by at most one page")

	// Exact: the marker counts the messages the rendering dropped AND the ones
	// the loader never asked for.
	require.Equal(t, fmt.Sprintf("[%d earlier messages omitted]", total-len(got.Messages)), got.Omitted)

	// The end of the session is what the judge is here to read.
	newest := got.Messages[len(got.Messages)-1]
	require.True(t, strings.HasPrefix(newest.Content, fmt.Sprintf("message-%02d: ", longMessages-1)), "the newest message is retained")

	// The kept messages are exactly the ones a whole-chat read would have kept.
	requireSameTranscript(t, h.wholeChatTranscript(t, evaluation.ChatID), got)
}

func TestPublishTranscriptIgnoresAnotherProjectsMessages(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_isolation")

	session := uuid.NewString()
	evaluation := h.reserve(t, session, "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	const foreign = "foreign-project-message"
	h.seedTranscriptMessages(t,
		evaluation.ChatID,
		uuid.NullUUID{UUID: uuid.New(), Valid: true},
		time.Now().UTC().Add(-time.Minute),
		[]string{"user"},
		func(int) string { return foreign },
		3,
	)

	result, err := h.publisher(t, h.scores).Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)

	require.Len(t, h.judge.inputs, 1)
	got := h.judge.inputs[0].Transcript
	require.Len(t, got.Messages, 2, "only this project's messages are transcript material")
	for _, message := range got.Messages {
		require.NotContains(t, message.Content, foreign)
	}
	require.Empty(t, got.Omitted, "a message that was never this project's is not an omission")
}

func TestPublishLoadsEveryShortMessageThatFitsTheTranscriptBudget(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_short_messages")

	evaluation := h.reserve(t, uuid.NewString(), "claude-code")
	h.judge.results[SurfaceDev] = okVerdict()

	const shortMessages = 1001
	h.seedTranscriptMessages(t,
		evaluation.ChatID,
		uuid.NullUUID{UUID: h.fixture.projectID, Valid: true},
		// Newer than reserve's own seeded messages (~90 minutes old), so this
		// batch — not those — holds the newest message the walk must retain.
		time.Now().UTC().Add(-time.Hour),
		[]string{"user", "assistant"},
		func(i int) string { return fmt.Sprintf("m%d", i) },
		shortMessages,
	)
	total := shortMessages + 2

	publisher := h.publisher(t, h.scores)
	chats := &countingChats{TranscriptSource: publisher.chats, loads: map[uuid.UUID]int{}, counts: map[uuid.UUID]int{}, rows: 0}
	publisher.chats = chats

	result, err := publisher.Publish(t.Context(), h.fixture.projectID, evaluation.ClaimToken, []uuid.UUID{evaluation.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 1, AlreadyPublished: 0, Scored: 1, ModelFailures: 0, Failed: 0, Retryable: 0}, result)

	require.Equal(t, (total+transcriptPageSize-1)/transcriptPageSize, chats.loads[evaluation.ChatID])
	require.Equal(t, 1, chats.counts[evaluation.ChatID])
	require.Equal(t, total, chats.rows)

	require.Len(t, h.judge.inputs, 1)
	got := h.judge.inputs[0].Transcript
	require.Len(t, got.Messages, total, "every message that fits is included")
	require.Empty(t, got.Omitted)

	// The end of the session is what the judge is here to read.
	newest := got.Messages[len(got.Messages)-1]
	require.Equal(t, fmt.Sprintf("m%d", shortMessages-1), newest.Content)
}

// A batch is many minutes of paid model calls under a lease the caller owns, so
// the pass reports progress once per evaluation — and stops at the next boundary
// when whatever owns that lease revokes it, rather than paying for the rest of a
// batch a second attempt now owns.
func TestPublishHeartbeatsEachEvaluationAndStopsWhenCancelled(t *testing.T) {
	t.Parallel()
	h := newPublishHarness(t, "skill_efficacy_publish_heartbeat")

	first := h.reserve(t, "claude-session-heartbeat", "claude-code")
	second := h.reserve(t, uuid.NewString(), "assistants")
	h.judge.results[SurfaceDev] = okVerdict()
	h.judge.results[SurfaceAssistant] = okVerdict()

	publisher := h.publisher(t, h.scores)
	batch := []uuid.UUID{first.ID, second.ID}

	beats := 0
	result, err := publisher.Publish(t.Context(), h.fixture.projectID, first.ClaimToken, batch, func() { beats++ })
	require.NoError(t, err)
	require.Equal(t, PublishResult{Loaded: 2, AlreadyPublished: 0, Scored: 2, ModelFailures: 0, Failed: 0, Retryable: 0}, result)
	require.Equal(t, 2, beats, "one report per evaluation")

	// Cancelling from the heartbeat is what a revoked activity does: the pass
	// stops at the boundary and comes back retryable, having judged nothing more.
	replay := newPublishHarness(t, "skill_efficacy_publish_heartbeat_cancel")
	cancelled := replay.reserve(t, "claude-session-heartbeat-cancel", "claude-code")
	other := replay.reserve(t, uuid.NewString(), "assistants")
	replay.judge.results[SurfaceDev] = okVerdict()
	replay.judge.results[SurfaceAssistant] = okVerdict()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped, err := replay.publisher(t, replay.scores).Publish(ctx, replay.fixture.projectID, cancelled.ClaimToken, []uuid.UUID{cancelled.ID, other.ID}, cancel)
	require.ErrorIs(t, err, ErrRetryable)
	require.Zero(t, stopped.Scored, "the pass stops before it pays for anything")
	require.Empty(t, replay.judge.inputs, "a revoked lease buys no inference")

	for _, evaluation := range []Evaluation{cancelled, other} {
		row, ok := replay.reservedByID(t, evaluation.ID, evaluation.ClaimToken)
		require.True(t, ok)
		require.Equal(t, StateReserved, row.State)
		require.Zero(t, row.Attempts, "a cancelled pass charges nothing")
	}
}
