package chat_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// demoSessionCtx returns a copy of ctx whose caller acts in the shared demo
// organization. The grants are kept, so only the read-only guard refuses.
func demoSessionCtx(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	demo := *authCtx
	demo.ActiveOrganizationID = constants.DemoOrganizationID
	return contextvalues.SetAuthContext(ctx, &demo)
}

func TestService_DemoOrganizationRefusesChatWrites(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	chatID := seedChat(t, ctx, ti, "", "ext-user", "Demo session")
	seedMessageContent(t, ctx, ti, chatID, "Please deploy the API to staging")
	demoCtx := demoSessionCtx(t, ctx)
	title := "Renamed"

	for name, call := range map[string]func() error{
		"setPinned": func() error {
			return ti.service.SetPinned(demoCtx, &gen.SetPinnedPayload{ID: chatID.String(), Pinned: true})
		},
		"deleteChat": func() error {
			return ti.service.DeleteChat(demoCtx, &gen.DeleteChatPayload{ID: chatID.String()})
		},
		"generateTitle rename": func() error {
			return errOf(ti.service.GenerateTitle(demoCtx, &gen.GenerateTitlePayload{ID: chatID.String(), Title: &title}))
		},
		"submitFeedback": func() error {
			return errOf(ti.service.SubmitFeedback(demoCtx, &gen.SubmitFeedbackPayload{ID: chatID.String(), Feedback: "success"}))
		},
		"summarize without a stored summary": func() error {
			return errOf(ti.service.Summarize(demoCtx, &gen.SummarizePayload{ID: chatID.String()}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireOopsCode(t, call(), oops.CodeForbidden)
		})
	}

	row := chatRow(t, ti, chatID)
	require.False(t, row.PinnedAt.Valid, "pin must not be stored")
	require.False(t, row.DeletedAt.Valid, "chat must not be deleted")
	require.Equal(t, "Demo session", row.Title.String, "title must not change")
	require.False(t, row.Summary.Valid, "summary must not be generated")

	// Reading the current title stays open.
	current, err := ti.service.GenerateTitle(demoCtx, &gen.GenerateTitlePayload{ID: chatID.String()})
	require.NoError(t, err)
	require.Equal(t, "Demo session", current.Title)
}

func TestService_DemoOrganizationReadsCachedSummary(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	chatID := seedChat(t, ctx, ti, "", "ext-user", "Demo session")
	_, err := repo.New(ti.conn).UpdateChatSummary(ctx, repo.UpdateChatSummaryParams{
		Summary:         pgtype.Text{String: "The agent shipped the deploy.", Valid: true},
		CoveredThrough:  pgtype.Timestamptz{},
		SummaryRedacted: false,
		ID:              chatID,
		ProjectID:       ti.projectID,
	})
	require.NoError(t, err)
	demoCtx := demoSessionCtx(t, ctx)

	res, err := ti.service.Summarize(demoCtx, &gen.SummarizePayload{ID: chatID.String()})
	require.NoError(t, err)
	require.True(t, res.Cached)
	require.Equal(t, "The agent shipped the deploy.", res.Summary)

	_, err = ti.service.Summarize(demoCtx, &gen.SummarizePayload{ID: chatID.String(), Regenerate: true})
	requireOopsCode(t, err, oops.CodeForbidden)
}

// errOf keeps only the error of a call, so a table of writes can compare
// each one's refusal.
func errOf[T any](_ T, err error) error { return err }
