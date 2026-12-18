package admin

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	adminserver "github.com/speakeasy-api/gram/server/gen/http/admin/server"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// fakeTranscriptBackfills keeps the run in memory.
type fakeTranscriptBackfills struct {
	run *transcriptbackfill.State
}

func (f *fakeTranscriptBackfills) Start(_ context.Context, organizationIDs []string, requestedBy string) error {
	if f.run != nil {
		return transcriptbackfill.ErrActive
	}
	f.run = new(transcriptbackfill.NewState(organizationIDs, requestedBy))
	return nil
}

func (f *fakeTranscriptBackfills) Get(context.Context) (transcriptbackfill.State, error) {
	if f.run == nil {
		return transcriptbackfill.State{}, transcriptbackfill.ErrNotFound
	}
	return *f.run, nil
}

func (f *fakeTranscriptBackfills) Control(_ context.Context, control transcriptbackfill.Control) error {
	if f.run == nil {
		return transcriptbackfill.ErrNotFound
	}
	f.run.Apply(control)
	return nil
}

func newTranscriptBackfillAdmin(t *testing.T) (context.Context, *Service, *fakeTranscriptBackfills) {
	t.Helper()
	ctx, svc, db := newTestAdminService(t)
	seedOrg(t, ctx, db, orgFixture{id: "org_a", name: "Example A", slug: "example-a", whitelisted: true})
	seedOrg(t, ctx, db, orgFixture{id: "org_b", name: "Example B", slug: "example-b", whitelisted: true})
	backfills := &fakeTranscriptBackfills{run: nil}
	svc.SetChatTranscriptBackfills(backfills)
	return withMemoryEvalOperator(ctx), svc, backfills
}

func TestStartChatTranscriptBackfill_CoversEveryOrganizationInOneRun(t *testing.T) {
	t.Parallel()
	ctx, svc, backfills := newTranscriptBackfillAdmin(t)

	none, err := svc.GetChatTranscriptBackfill(ctx, &gen.GetChatTranscriptBackfillPayload{})
	require.NoError(t, err)
	require.Nil(t, none.Run)

	_, err = svc.StartChatTranscriptBackfill(ctx, &gen.StartChatTranscriptBackfillPayload{OrganizationIds: []string{"org_a", "org_missing"}})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.Nil(t, backfills.run)

	run, err := svc.StartChatTranscriptBackfill(ctx, &gen.StartChatTranscriptBackfillPayload{OrganizationIds: []string{"org_a", "org_b", "org_a"}})
	require.NoError(t, err)
	require.Equal(t, []string{"org_a", "org_b"}, backfills.run.Unplanned)
	require.Equal(t, "operator@example.com", run.RequestedBy)
	require.Equal(t, 2, run.UnplannedOrganizations)
	require.Equal(t, 4, run.Concurrency)

	_, err = svc.StartChatTranscriptBackfill(ctx, &gen.StartChatTranscriptBackfillPayload{OrganizationIds: []string{"org_b"}})
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestGetChatTranscriptBackfill_ShowsProgressAndEstimate(t *testing.T) {
	t.Parallel()
	ctx, svc, backfills := newTranscriptBackfillAdmin(t)
	run := transcriptbackfill.NewState([]string{"org_a", "org_b"}, "staff@example.com")
	run.StartedAt = time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	run.ApplyPlan(transcriptbackfill.Plan{
		Organizations: []transcriptbackfill.Organization{{ID: "org_a", Messages: 5000, Passed: 2000, SkippedProjects: 1}, {ID: "org_b", SkippedProjects: 2}},
		Slices:        []*transcriptbackfill.Slice{{Organization: 0, ProjectID: uuid.New(), Left: 3000}},
	})
	run.Total, run.Passed, run.Sealed, run.Chunks, run.Active = 5000, 2000, 1990, 2, 4*time.Second
	backfills.run = &run

	result, err := svc.GetChatTranscriptBackfill(ctx, &gen.GetChatTranscriptBackfillPayload{})
	require.NoError(t, err)
	view := result.Run
	require.Equal(t, "running", view.BackfillStatus)
	require.Equal(t, 1000, view.ChunkSize)
	require.EqualValues(t, 5000, view.TotalMessages)
	require.EqualValues(t, 2000, view.ProcessedMessages)
	require.EqualValues(t, 3, view.ChunksLeft)
	require.InDelta(t, 500, *view.MessagesPerSecond, 0.01)
	require.EqualValues(t, 6, *view.EtaSeconds)
	require.Equal(t, "2026-01-02T03:04:05Z", view.StartedAt)
	require.Nil(t, view.PausedAt)
	require.Len(t, view.Organizations, 2)
	require.Equal(t, "sealing", view.Organizations[0].OrganizationStatus)
	require.EqualValues(t, 2000, view.Organizations[0].ProcessedMessages)
	require.Equal(t, "skipped", view.Organizations[1].OrganizationStatus)
}

func TestControlChatTranscriptBackfill(t *testing.T) {
	t.Parallel()
	ctx, svc, backfills := newTranscriptBackfillAdmin(t)
	_, err := svc.ControlChatTranscriptBackfill(ctx, &gen.ControlChatTranscriptBackfillPayload{Action: "pause"})
	requireOopsCode(t, err, oops.CodeNotFound)

	backfills.run = new(transcriptbackfill.NewState([]string{"org_a"}, "staff@example.com"))
	for _, step := range []struct{ action, want string }{{"pause", "pausing"}, {"resume", "running"}, {"stop", "stopping"}} {
		run, err := svc.ControlChatTranscriptBackfill(ctx, &gen.ControlChatTranscriptBackfillPayload{Action: step.action})
		require.NoError(t, err)
		require.Equal(t, step.want, run.BackfillStatus)
	}
}

// Completion covers every organization, also one that never had a backfill or
// a message.
func TestListChatTranscriptCompletion_PagesThroughEveryOrganization(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTranscriptBackfillAdmin(t)
	for i := range chatTranscriptCompletionPage {
		seedOrg(t, ctx, svc.db, orgFixture{id: fmt.Sprintf("org_c%02d", i), name: fmt.Sprintf("Example C%02d", i), slug: fmt.Sprintf("example-c%02d", i), whitelisted: true})
	}
	all, err := svc.ListChatTranscriptOrganizations(ctx, &gen.ListChatTranscriptOrganizationsPayload{})
	require.NoError(t, err)

	seen := map[string]struct{}{}
	var cursor *string
	pages := 0
	for {
		page, err := svc.ListChatTranscriptCompletion(ctx, &gen.ListChatTranscriptCompletionPayload{Cursor: cursor})
		require.NoError(t, err)
		pages++
		for _, organization := range page.Organizations {
			seen[organization.OrganizationID] = struct{}{}
			require.Zero(t, organization.TotalMessages)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = page.NextCursor
	}
	require.Greater(t, pages, 1)
	require.Len(t, seen, len(all.Organizations))
	require.Contains(t, seen, "org_a")
}

func TestChatTranscriptBackfills_RequireAnOperatorAndABackend(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	seedOrg(t, ctx, db, orgFixture{id: "org_a", name: "Example A", slug: "example-a", whitelisted: true})

	_, err := svc.GetChatTranscriptBackfill(ctx, &gen.GetChatTranscriptBackfillPayload{})
	requireOopsCode(t, err, oops.CodeUnavailable)

	backfills := &fakeTranscriptBackfills{run: nil}
	svc.SetChatTranscriptBackfills(backfills)
	_, err = svc.StartChatTranscriptBackfill(ctx, &gen.StartChatTranscriptBackfillPayload{OrganizationIds: []string{"org_a"}})
	requireOopsCode(t, err, oops.CodeUnauthorized)
	_, err = svc.ControlChatTranscriptBackfill(ctx, &gen.ControlChatTranscriptBackfillPayload{Action: "pause"})
	requireOopsCode(t, err, oops.CodeUnauthorized)
	_, err = svc.SetChatTranscriptBackfillSpeed(ctx, &gen.SetChatTranscriptBackfillSpeedPayload{MaxMessagesPerSecond: 500})
	requireOopsCode(t, err, oops.CodeUnauthorized)
	require.Nil(t, backfills.run)
}

// The speed limit shows with no run, and a change shows on the next read.
func TestSetChatTranscriptBackfillSpeed(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTranscriptBackfillAdmin(t)
	// The key is global, so this test keeps it in a Redis database of its own.
	redisClient, err := infra.NewRedisClient(t, 3)
	require.NoError(t, err)
	svc.chatTranscriptBackfillSpeed = transcriptbackfill.NewSpeedLimit(redisClient)

	got, err := svc.GetChatTranscriptBackfill(ctx, &gen.GetChatTranscriptBackfillPayload{})
	require.NoError(t, err)
	require.Nil(t, got.Run)
	require.Equal(t, transcriptbackfill.DefaultMessagesPerSecond, *got.MaxMessagesPerSecond)

	set, err := svc.SetChatTranscriptBackfillSpeed(ctx, &gen.SetChatTranscriptBackfillSpeedPayload{MaxMessagesPerSecond: 800})
	require.NoError(t, err)
	require.Equal(t, 800, set.MaxMessagesPerSecond)
	got, err = svc.GetChatTranscriptBackfill(ctx, &gen.GetChatTranscriptBackfillPayload{})
	require.NoError(t, err)
	require.Equal(t, 800, *got.MaxMessagesPerSecond)

	_, err = svc.SetChatTranscriptBackfillSpeed(ctx, &gen.SetChatTranscriptBackfillSpeedPayload{MaxMessagesPerSecond: transcriptbackfill.FastestMessagesPerSecond + 1})
	requireOopsCode(t, err, oops.CodeBadRequest)
	got, err = svc.GetChatTranscriptBackfill(ctx, &gen.GetChatTranscriptBackfillPayload{})
	require.NoError(t, err)
	require.Equal(t, 800, *got.MaxMessagesPerSecond)
}

// A speed limit that cannot be read hides only itself: the run and its
// controls stay, and staff can overwrite the bad value.
func TestGetChatTranscriptBackfill_ShowsTheRunWhenTheSpeedLimitIsUnreadable(t *testing.T) {
	t.Parallel()
	ctx, svc, backfills := newTranscriptBackfillAdmin(t)
	redisClient, err := infra.NewRedisClient(t, 4)
	require.NoError(t, err)
	svc.chatTranscriptBackfillSpeed = transcriptbackfill.NewSpeedLimit(redisClient)
	require.NoError(t, redisClient.Set(ctx, "chat-transcript-backfill:max-messages-per-second", "fast", 0).Err())
	backfills.run = new(transcriptbackfill.NewState([]string{"org_a"}, "staff@example.com"))

	got, err := svc.GetChatTranscriptBackfill(ctx, &gen.GetChatTranscriptBackfillPayload{})
	require.NoError(t, err)
	require.NotNil(t, got.Run)
	require.Equal(t, "running", got.Run.BackfillStatus)
	require.Nil(t, got.MaxMessagesPerSecond)

	_, err = svc.SetChatTranscriptBackfillSpeed(ctx, &gen.SetChatTranscriptBackfillSpeedPayload{MaxMessagesPerSecond: 600})
	require.NoError(t, err)
	got, err = svc.GetChatTranscriptBackfill(ctx, &gen.GetChatTranscriptBackfillPayload{})
	require.NoError(t, err)
	require.Equal(t, 600, *got.MaxMessagesPerSecond)
}

// The design repeats the bounds of the speed limit, so they must stay in step.
func TestSetChatTranscriptBackfillSpeed_DesignKeepsToTheBounds(t *testing.T) {
	t.Parallel()
	for limit, valid := range map[int]bool{
		transcriptbackfill.SlowestMessagesPerSecond - 1: false,
		transcriptbackfill.SlowestMessagesPerSecond:     true,
		transcriptbackfill.FastestMessagesPerSecond:     true,
		transcriptbackfill.FastestMessagesPerSecond + 1: false,
	} {
		err := adminserver.ValidateSetChatTranscriptBackfillSpeedRequestBody(&adminserver.SetChatTranscriptBackfillSpeedRequestBody{MaxMessagesPerSecond: new(limit)})
		require.Equal(t, valid, err == nil, "limit %d", limit)
	}
}
