package transcriptbackfill_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.temporal.io/sdk/converter"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/transcriptstoretest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	env, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true})
	if err != nil {
		log.Fatal(err)
	}
	infra = env
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Print(err)
		code = 1
	}
	os.Exit(code)
}

// unreadable is a Transcripts that cannot read a project's mode.
type unreadable struct{ *transcriptstore.Transcripts }

func (unreadable) CurrentMode(context.Context, transcriptstore.DBTX, uuid.UUID) (transcriptstore.Mode, error) {
	return transcriptstore.ModeUnknown, transcriptstore.ErrModeUnknown
}

type fixture struct {
	db        *pgxpool.Pool
	org       string
	shadow    uuid.UUID
	plaintext uuid.UUID
	// messages are those of the shadow project, in ID order.
	messages []uuid.UUID
	store    *transcriptstore.Store
}

// setup seeds one project in shadow mode and one in plaintext mode, with the
// given number of unsealed messages each.
func setup(t *testing.T, messages int) *fixture {
	t.Helper()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "transcriptbackfill")
	require.NoError(t, err)
	db = testenv.NewLockTimeoutPool(t, db, time.Second)

	f := &fixture{db: db, org: "org_" + uuid.NewString(), shadow: uuid.New(), plaintext: uuid.New()}
	q := fixturerepo.New(db)
	_, err = q.CreateOrganization(ctx, f.org)
	require.NoError(t, err)
	_, err = q.CreateProject(ctx, f.shadow, f.org)
	require.NoError(t, err)
	_, err = q.CreateOtherProject(ctx, f.plaintext, f.org)
	require.NoError(t, err)
	for _, projectID := range []uuid.UUID{f.shadow, f.plaintext} {
		chatID := uuid.New()
		_, err = q.CreateChat(ctx, chatID, projectID, f.org)
		require.NoError(t, err)
		for range messages {
			id, err := uuid.NewV7()
			require.NoError(t, err)
			_, err = q.CreateMessage(ctx, id, chatID, uuid.NullUUID{UUID: projectID, Valid: true})
			require.NoError(t, err)
			if projectID == f.shadow {
				f.messages = append(f.messages, id)
			}
		}
	}
	f.store = transcriptstoretest.NewStore(t, db, f.org)
	return f
}

func TestARunSealsTheShadowProjectsOnly(t *testing.T) {
	t.Parallel()
	f := setup(t, 3)
	sealer := transcriptbackfill.NewSealer(testenv.NewLogger(t), testenv.NewTracerProvider(t), f.db, transcriptstoretest.Shadow(t, f.db, f.store, f.shadow), transcriptbackfill.FixedSpeedLimit(transcriptbackfill.DefaultMessagesPerSecond))

	state := transcriptbackfill.NewState([]string{f.org}, "staff@example.com")
	plan, err := sealer.Plan(t.Context(), state.Unplanned)
	require.NoError(t, err)
	state.ApplyPlan(plan)
	require.Equal(t, []transcriptbackfill.Organization{{ID: f.org, Messages: 3, SkippedProjects: 1}}, state.Organizations)
	require.EqualValues(t, 3, state.Total)

	state.StartClock(time.Now())
	for !state.Done() {
		slice := state.Take()
		require.NotNil(t, slice)
		page, err := sealer.Seal(t.Context(), transcriptbackfill.Chunk{OrganizationID: f.org, ProjectID: slice.ProjectID, After: slice.After, Until: slice.Until, Limit: slice.Limit()})
		require.NoError(t, err)
		state.Advance(slice, page, time.Now())
	}
	require.EqualValues(t, 3, state.Passed)
	require.EqualValues(t, 3, state.Sealed)

	unsealed, err := transcriptstore.HasUnsealedMessages(t.Context(), f.db, f.shadow)
	require.NoError(t, err)
	require.False(t, unsealed)
	unsealed, err = transcriptstore.HasUnsealedMessages(t.Context(), f.db, f.plaintext)
	require.NoError(t, err)
	require.True(t, unsealed, "a plaintext project is not sealed")
}

// A chunk that fails in production is only known from its log line and, when it
// was sampled, its span. Both must say what failed, where and why.
func TestAFailedChunkSaysWhereAndWhy(t *testing.T) {
	t.Parallel()
	f := setup(t, 2)
	transcripts := transcriptstoretest.Shadow(t, f.db, f.store, f.shadow)
	var output bytes.Buffer
	recorder := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	sealer := transcriptbackfill.NewSealer(slog.New(slog.NewJSONHandler(&output, nil)), tracerProvider, f.db, transcripts, transcriptbackfill.FixedSpeedLimit(transcriptbackfill.DefaultMessagesPerSecond))

	holder, err := transcripts.Begin(t.Context(), f.db, f.org, f.shadow)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	require.NoError(t, f.store.ResealChatMessages(t.Context(), holder, f.org, f.shadow, f.messages))

	ctx, run := tracerProvider.Tracer("test").Start(t.Context(), "run")
	defer run.End()
	_, err = sealer.Seal(ctx, transcriptbackfill.Chunk{OrganizationID: f.org, ProjectID: f.shadow, After: uuid.Nil, Until: f.messages[1], Limit: transcriptbackfill.ChunkSize})
	testenv.RequireLockNotAvailable(t, err)

	const cause = "postgres 55P03 lock_not_available"
	var line map[string]any
	require.NoError(t, json.Unmarshal(output.Bytes(), &line), "one line per failed chunk")
	require.Equal(t, "WARN", line["level"])
	require.Contains(t, line[string(attr.ErrorMessageKey)], cause)
	require.Equal(t, f.org, line[string(attr.OrganizationIDKey)])
	require.Equal(t, f.shadow.String(), line[string(attr.ProjectIDKey)])
	require.Equal(t, uuid.Nil.String(), line[string(attr.TranscriptBackfillAfterMessageIDKey)])
	require.Equal(t, f.messages[1].String(), line[string(attr.TranscriptBackfillUntilMessageIDKey)])
	require.NotContains(t, output.String(), "canceling statement", "Postgres's own text can quote a message")

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, "transcriptbackfill.Seal", spans[0].Name())
	require.NotEqual(t, run.SpanContext().TraceID(), spans[0].SpanContext().TraceID(), "each chunk is sampled on its own")
	require.Equal(t, run.SpanContext().TraceID(), spans[0].Links()[0].SpanContext.TraceID())
	require.Equal(t, codes.Error, spans[0].Status().Code)
	require.Contains(t, spans[0].Status().Description, cause)
	require.Contains(t, spans[0].Attributes(), attr.OrganizationID(f.org))
	require.Contains(t, spans[0].Attributes(), attr.ProjectID(f.shadow.String()))
}

func TestSealRefusesAProjectThatLeftShadowMode(t *testing.T) {
	t.Parallel()
	f := setup(t, 1)
	sealer := transcriptbackfill.NewSealer(testenv.NewLogger(t), testenv.NewTracerProvider(t), f.db, transcriptstore.NewTranscripts(f.store), transcriptbackfill.FixedSpeedLimit(transcriptbackfill.DefaultMessagesPerSecond))

	_, err := sealer.Seal(t.Context(), transcriptbackfill.Chunk{OrganizationID: f.org, ProjectID: f.shadow, Limit: transcriptbackfill.ChunkSize})
	require.ErrorIs(t, err, transcriptstore.ErrNotShadow)
}

func TestSealRefusesAnotherOrganizationsProject(t *testing.T) {
	t.Parallel()
	f := setup(t, 1)
	other := "org_" + uuid.NewString()
	_, err := fixturerepo.New(f.db).CreateOrganization(t.Context(), other)
	require.NoError(t, err)
	store := transcriptstoretest.NewStore(t, f.db, other)
	sealer := transcriptbackfill.NewSealer(testenv.NewLogger(t), testenv.NewTracerProvider(t), f.db, transcriptstoretest.Shadow(t, f.db, store, f.shadow), transcriptbackfill.FixedSpeedLimit(transcriptbackfill.DefaultMessagesPerSecond))

	_, err = sealer.Seal(t.Context(), transcriptbackfill.Chunk{OrganizationID: other, ProjectID: f.shadow, Limit: transcriptbackfill.ChunkSize})
	require.ErrorIs(t, err, transcriptstore.ErrNotOwned, "a wrong pair must fail, not read as a finished project")
}

func TestPlanFailsWhenAModeCannotBeRead(t *testing.T) {
	t.Parallel()
	f := setup(t, 1)
	sealer := transcriptbackfill.NewSealer(testenv.NewLogger(t), testenv.NewTracerProvider(t), f.db, unreadable{transcriptstore.NewTranscripts(f.store)}, transcriptbackfill.FixedSpeedLimit(transcriptbackfill.DefaultMessagesPerSecond))

	_, err := sealer.Plan(t.Context(), []string{f.org})
	require.ErrorIs(t, err, transcriptstore.ErrModeUnknown, "a guess would skip projects that need sealing")
}

// planned is a run over organizations that each hold one slice of the given
// number of messages. Zero messages is an organization without a project in
// shadow mode.
func planned(messages ...int64) transcriptbackfill.State {
	ids := make([]string, 0, len(messages))
	plan := transcriptbackfill.Plan{}
	for i, n := range messages {
		ids = append(ids, "org_"+uuid.NewString())
		organization := transcriptbackfill.Organization{ID: ids[i], Messages: n}
		if n == 0 {
			organization.SkippedProjects = 1
		}
		plan.Organizations = append(plan.Organizations, organization)
		if n > 0 {
			plan.Slices = append(plan.Slices, &transcriptbackfill.Slice{Organization: i, ProjectID: uuid.New(), Left: n})
		}
	}
	state := transcriptbackfill.NewState(ids, "staff@example.com")
	state.ApplyPlan(plan)
	return state
}

func page(passed int, more bool) transcriptstore.BackfillPage {
	return transcriptstore.BackfillPage{After: uuid.New(), Passed: passed, Sealed: passed, Unsealable: 0, More: more}
}

func TestARunPlansInStepsAndTakesTheLargestOrganizationFirst(t *testing.T) {
	t.Parallel()
	state := transcriptbackfill.NewState([]string{"org_a", "org_b", "org_c"}, "staff@example.com")
	small, large := uuid.New(), uuid.New()
	state.ApplyPlan(transcriptbackfill.Plan{
		Organizations: []transcriptbackfill.Organization{{ID: "org_a", SkippedProjects: 2}, {ID: "org_b", Messages: 10}},
		Slices:        []*transcriptbackfill.Slice{{Organization: 1, ProjectID: small, Left: 10}},
	})
	require.False(t, state.Planned())
	require.Equal(t, []string{"org_c"}, state.Unplanned)

	state.ApplyPlan(transcriptbackfill.Plan{
		Organizations: []transcriptbackfill.Organization{{ID: "org_c", Messages: 20}},
		Slices:        []*transcriptbackfill.Slice{{Organization: 0, ProjectID: large, Left: 20}},
	})
	require.True(t, state.Planned())
	require.EqualValues(t, 30, state.Total)
	first := state.Take()
	require.Equal(t, large, first.ProjectID)
	require.Equal(t, "org_c", state.Organizations[first.Organization].ID)
	require.Equal(t, []transcriptbackfill.OrganizationStatus{transcriptbackfill.OrganizationSkipped, transcriptbackfill.OrganizationWaiting, transcriptbackfill.OrganizationSealing}, state.OrganizationStatuses())
}

// The estimate counts chunks, so it does not depend on how many organizations
// hold the messages.
func TestARunEstimatesFromTheChunksLeft(t *testing.T) {
	t.Parallel()
	state := planned(5000, 1500)
	_, ok := state.Remaining()
	require.False(t, ok, "there is nothing to estimate from before the first chunk")
	require.EqualValues(t, 7, state.ChunksLeft())

	start := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	state.StartClock(start)
	a, b := state.Take(), state.Take()
	state.Advance(a, page(1000, true), start.Add(2*time.Second))
	state.Advance(b, page(1000, true), start.Add(2*time.Second))
	require.InDelta(t, 1000, state.Rate(), 0.01, "two chunks at once count the time once")
	left, ok := state.Remaining()
	require.True(t, ok)
	require.EqualValues(t, 5, state.ChunksLeft())
	require.Equal(t, 5*time.Second, left)

	state.Advance(state.Take(), page(1000, true), start.Add(3*time.Second))
	require.EqualValues(t, 2000, state.Organizations[0].Passed, "a slice goes back to its place")
	state.Advance(state.Take(), page(0, false), start.Add(4*time.Second))
	require.EqualValues(t, 1, state.ChunksLeft(), "a slice that ends early leaves nothing to wait for")
}

func TestARunPausesOnceSlicesKeepFailing(t *testing.T) {
	t.Parallel()
	state := planned(100, 100, 100, 100, 100)
	for range transcriptbackfill.Concurrency - 1 {
		state.SetAside(state.Take(), "reason")
	}
	require.Equal(t, transcriptbackfill.StatusRunning, state.Status, "the others go on")
	state.SetAside(state.Take(), "reason")
	require.Equal(t, transcriptbackfill.StatusPausing, state.Status)
	require.Equal(t, "reason", state.LastError)
	require.Nil(t, state.Take())

	state.Apply(transcriptbackfill.Control{Action: transcriptbackfill.ActionResume, By: "staff@example.com"})
	require.Empty(t, state.LastError)
	for range 5 {
		require.NotNil(t, state.Take(), "a resume tries the failed slices again")
	}
}

// split cuts the only slice of the run's first organization into n.
func split(state *transcriptbackfill.State, n int) {
	whole := state.Slices[0]
	parts := make([]*transcriptbackfill.Slice, 0, n+len(state.Slices)-1)
	for range n {
		parts = append(parts, &transcriptbackfill.Slice{Organization: whole.Organization, ProjectID: whole.ProjectID, Left: whole.Left / int64(n)})
	}
	state.Slices = append(parts, state.Slices[1:]...)
}

// The largest organization goes first, so every lane is in it when it fails.
func TestAFailingOrganizationHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	state := planned(6000, 100, 100)
	split(&state, 6)
	lanes := make([]*transcriptbackfill.Slice, 0, transcriptbackfill.Concurrency)
	for range transcriptbackfill.Concurrency {
		lanes = append(lanes, state.Take())
	}
	for _, slice := range lanes {
		require.Equal(t, 0, slice.Organization)
		state.SetAside(slice, "reason")
	}
	require.Equal(t, transcriptbackfill.StatusRunning, state.Status, "one organization is one failure while others wait")

	state.StartClock(time.Now())
	for _, organization := range []int{1, 2} {
		slice := state.Take()
		require.Equal(t, organization, slice.Organization)
		state.Advance(slice, page(100, false), time.Now())
	}

	// The trouble can be in one slice, so the rest of it is tried last.
	slice := state.Take()
	require.Equal(t, 0, slice.Organization)
	state.Advance(slice, page(1000, false), time.Now())
	state.SetAside(state.Take(), "reason")
	require.Nil(t, state.Take())
	require.True(t, state.Idle())
}

func TestARunOverOneOrganizationPausesOnceItKeepsFailing(t *testing.T) {
	t.Parallel()
	state := planned(10_000)
	split(&state, 10)
	for range transcriptbackfill.Concurrency {
		state.SetAside(state.Take(), "reason")
	}
	require.Equal(t, transcriptbackfill.StatusPausing, state.Status)
}

func TestARunDropsAProjectThatLeftShadowMode(t *testing.T) {
	t.Parallel()
	state := planned(3000, 1000)
	slice := state.Take()
	state.StartClock(time.Now())
	state.Advance(slice, page(1000, true), time.Now())
	state.Skip(state.Take())
	require.EqualValues(t, 2000, state.Total, "what is left of it no longer counts")
	require.EqualValues(t, 1000, state.Organizations[0].Messages)
	require.Equal(t, 1, state.Organizations[0].SkippedProjects)
	require.EqualValues(t, 1, state.ChunksLeft())
}

func TestControlsThatDoNotFitTheStatusChangeNothing(t *testing.T) {
	t.Parallel()
	state := planned(10)
	control := func(action transcriptbackfill.Action, by string) {
		state.Apply(transcriptbackfill.Control{Action: action, By: by})
	}
	control(transcriptbackfill.ActionResume, "other@example.com")
	require.Equal(t, transcriptbackfill.StatusRunning, state.Status)

	control(transcriptbackfill.ActionPause, "first@example.com")
	control(transcriptbackfill.ActionPause, "second@example.com")
	require.Equal(t, transcriptbackfill.StatusPausing, state.Status)
	require.Equal(t, "first@example.com", state.PausedBy)

	control(transcriptbackfill.ActionStop, "first@example.com")
	control(transcriptbackfill.ActionResume, "second@example.com")
	require.Equal(t, transcriptbackfill.StatusStopping, state.Status, "a stop is final")
}

// Temporal refuses a payload above 2 MiB, and the page reads the state every
// few seconds.
func TestTheStateOfALargeRunFitsInAPayload(t *testing.T) {
	t.Parallel()
	messages := make([]int64, 5000)
	for i := range messages {
		messages[i] = 100_000
	}
	state := planned(messages...)
	for _, slice := range state.Slices {
		slice.After, slice.Until = uuid.New(), uuid.New()
	}
	payload, err := converter.GetDefaultDataConverter().ToPayload(state)
	require.NoError(t, err)
	require.Less(t, len(payload.GetData()), 1_500_000)
}
