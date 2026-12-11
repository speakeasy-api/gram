package telemetry_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/telemetry"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

type sessionListCanary struct {
	chatID  string
	title   string
	email   string
	payload *gen.ListSessionsPayload
}

// seedSessionListCanary records one session whose title and user email carry a
// unique canary, so a response can be searched for either.
func seedSessionListCanary(t *testing.T, ctx context.Context, ti *testInstance) sessionListCanary {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	canary := "canary-" + uuid.NewString()
	now := time.Now().UTC()
	c := sessionListCanary{
		chatID: uuid.NewString(),
		title:  "title " + canary,
		email:  canary + "@example.com",
		payload: &gen.ListSessionsPayload{
			From:   now.Add(-time.Hour).Format(time.RFC3339),
			To:     now.Add(time.Hour).Format(time.RFC3339),
			SortBy: "total_cost",
			Limit:  10,
		},
	}
	insertListSessionClaudeAPIRequestLog(t, ctx, listSessionLogParams{
		projectID:    authCtx.ProjectID.String(),
		timestamp:    now.Add(-10 * time.Minute),
		chatID:       c.chatID,
		email:        c.email,
		hookSource:   "claude-code",
		model:        "opus",
		inputTokens:  100,
		outputTokens: 50,
		cost:         1.25,
	})
	insertSessionChat(t, ctx, ti, c.chatID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, c.title)
	return c
}

func TestListSessions_ContentGatedCallersReceiveTotalsWithoutRows(t *testing.T) {
	t.Parallel()

	cases := map[string]func(t *testing.T, ctx context.Context, ti *testInstance) context.Context{
		"support session on a customer organization": func(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
			t.Helper()
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			supportCtx := prepareSupportSessionCtx(t, ti, ctx, authCtx.ActiveOrganizationID, nil)
			require.True(t, contextvalues.IsSupportSession(supportCtx))
			return supportCtx
		},
		"caller without enforced grants": func(t *testing.T, ctx context.Context, _ *testInstance) context.Context {
			t.Helper()
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			sessionless := *authCtx
			sessionless.SessionID = nil
			return contextvalues.SetAuthContext(t.Context(), &sessionless)
		},
	}

	for name, makeCtx := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestLogsService(t)
			c := seedSessionListCanary(t, ctx, ti)

			// The seeded session is visible to a reader with the grant before
			// the gated caller asks, so an empty answer is not a race.
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			granted := authztest.WithExactGrants(t, ctx, sessionReaderGrants(authCtx)...)
			requireListSessions(t, granted, ti, c.payload, func(res *gen.ListSessionsResult) bool {
				return len(res.Sessions) == 1
			})

			res, err := ti.service.ListSessions(makeCtx(t, ctx, ti), c.payload)
			require.NoError(t, err)
			require.Empty(t, res.Sessions)
			require.True(t, res.Scoped)
			require.NotNil(t, res.Totals)
			require.Equal(t, int64(1), res.Totals.SessionCount)
		})
	}
}

func TestListSessions_GrantedSessionReturnsTitleAndEmail(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	c := seedSessionListCanary(t, ctx, ti)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	granted := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeOrgRead, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeChatRead, authCtx.ProjectID.String()),
	)

	res := requireListSessions(t, granted, ti, c.payload, func(res *gen.ListSessionsResult) bool {
		return len(res.Sessions) == 1
	})
	require.Equal(t, c.chatID, res.Sessions[0].GramChatID)
	require.NotNil(t, res.Sessions[0].UserEmail)
	require.Equal(t, c.email, *res.Sessions[0].UserEmail)
	require.NotNil(t, res.Sessions[0].Title)
	require.Equal(t, c.title, *res.Sessions[0].Title)
}
