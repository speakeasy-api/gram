package risk_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
)

const (
	contentGateRationale    = "Model rationale quoting prompt content."
	contentGatePartialMatch = "sk-l*********************************89"
	contentGateBlockReason  = "Blocked call reason quoting tool argument."
	contentGateQuarReason   = "Quarantine deny reason quoting message content."
	contentGateBypassNote   = "Requester note explaining blocked tool call."
)

type contentGateCaller struct {
	name      string
	callerCtx func(t *testing.T, ctx context.Context, ti *testInstance) context.Context
	// mutationRefused marks callers that may read withheld rows but are
	// refused organization-admin mutations outright: legacy producer API keys
	// and support or impersonated sessions.
	mutationRefused bool
}

func withheldContentCallers() []contentGateCaller {
	return []contentGateCaller{
		{
			name: "producer_api_key",
			callerCtx: func(t *testing.T, ctx context.Context, _ *testInstance) context.Context {
				t.Helper()
				return producerAPIKeyContext(t, ctx)
			},
			mutationRefused: true,
		},
		{
			name: "sessionless",
			callerCtx: func(t *testing.T, ctx context.Context, _ *testInstance) context.Context {
				t.Helper()
				return unenforcedSessionlessContext(t, ctx)
			},
		},
		{
			name: "org_admin_without_chat_read",
			callerCtx: func(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
				t.Helper()
				authCtx, ok := contextvalues.GetAuthContext(ctx)
				require.True(t, ok)
				return withExactAccessGrants(t, ctx, ti.conn,
					authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
				)
			},
		},
		{
			name: "support_session",
			callerCtx: func(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
				t.Helper()
				return supportSessionContext(t, orgAdminAndChatReadGrants(t, ctx, ti))
			},
			mutationRefused: true,
		},
		{
			name: "impersonated_session",
			callerCtx: func(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
				t.Helper()
				return impersonatedSessionContext(t, orgAdminAndChatReadGrants(t, ctx, ti))
			},
			mutationRefused: true,
		},
	}
}

func seedContentGateFindings(t *testing.T, ctx context.Context, ti *testInstance, orgID string, projectID, policyID, chatID, msgID uuid.UUID) {
	t.Helper()

	now := time.Now().UTC().Add(-time.Hour)
	dismissedAt := now.Add(5 * time.Minute)

	openRow := chOverviewFinding(t, projectID, orgID, chatID, msgID, now, "llm_judge", "llm_judge", "alice@example.com")
	openRow.RiskPolicyID = policyID.String()
	openRow.Description = contentGateRationale
	openRow.MatchLen = uint32(len(contentGatePartialMatch))
	openRow.MatchRedacted = contentGatePartialMatch

	dismissedRow := chOverviewFinding(t, projectID, orgID, chatID, msgID, now.Add(-time.Minute), "llm_judge", "llm_judge", "alice@example.com")
	dismissedRow.RiskPolicyID = policyID.String()
	dismissedRow.Description = contentGateRationale
	dismissedRow.MatchLen = uint32(len(contentGatePartialMatch))
	dismissedRow.MatchRedacted = contentGatePartialMatch
	dismissedRow.FalsePositiveAt = &dismissedAt

	require.NoError(t, chrepo.New(ti.chConn).InsertRiskFindings(ctx, []chrepo.RiskFindingRow{openRow, dismissedRow}))
}

func TestRiskFindingListings_ContentGates(t *testing.T) {
	t.Parallel()

	for _, tc := range withheldContentCallers() {
		t.Run("withheld/"+tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			projectID, orgID := *authCtx.ProjectID, authCtx.ActiveOrganizationID

			policyID := seedUnmaskPolicy(t, ti, projectID, orgID, true)
			chatID, msgID := seedChatWithUser(t, ti, projectID, orgID, "")
			seedContentGateFindings(t, ctx, ti, orgID, projectID, policyID, chatID, msgID)

			callerCtx := tc.callerCtx(t, ctx, ti)

			listRes, err := ti.service.ListRiskResults(callerCtx, &gen.ListRiskResultsPayload{})
			require.NoError(t, err)
			require.Len(t, listRes.Results, 1)
			require.Nil(t, listRes.Results[0].Description)
			require.Nil(t, listRes.Results[0].MatchRedacted)
			require.Nil(t, listRes.Results[0].ChatTitle)
			require.Equal(t, new(true), listRes.Results[0].ContentWithheld)

			agentRes, err := ti.service.ListRiskResultsForAgent(callerCtx, &gen.ListRiskResultsForAgentPayload{})
			require.NoError(t, err)
			require.Len(t, agentRes.Results, 1)
			require.Nil(t, agentRes.Results[0].Description)
			require.Empty(t, agentRes.Results[0].MatchRedacted)
			require.Nil(t, agentRes.Results[0].ChatTitle)
			require.Equal(t, new(true), agentRes.Results[0].ContentWithheld)

			dismissedRes, err := ti.service.ListDismissedRiskResults(callerCtx, &gen.ListDismissedRiskResultsPayload{})
			require.NoError(t, err)
			require.Len(t, dismissedRes.Results, 1)
			require.Nil(t, dismissedRes.Results[0].Description)
			require.Nil(t, dismissedRes.Results[0].MatchRedacted)
			require.Nil(t, dismissedRes.Results[0].ChatTitle)
			require.Equal(t, new(true), dismissedRes.Results[0].ContentWithheld)

			byChatRes, err := ti.service.ListRiskResultsByChat(callerCtx, &gen.ListRiskResultsByChatPayload{})
			require.NoError(t, err)
			require.Len(t, byChatRes.Chats, 1)
			require.Nil(t, byChatRes.Chats[0].ChatTitle)
			require.Equal(t, new(true), byChatRes.Chats[0].ContentWithheld)
		})
	}

	t.Run("granted_session", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestRiskService(t)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		projectID, orgID := *authCtx.ProjectID, authCtx.ActiveOrganizationID

		policyID := seedUnmaskPolicy(t, ti, projectID, orgID, true)
		chatID, msgID := seedChatWithUser(t, ti, projectID, orgID, "")
		seedContentGateFindings(t, ctx, ti, orgID, projectID, policyID, chatID, msgID)

		grantedCtx := orgAdminAndChatReadGrants(t, ctx, ti)

		listRes, err := ti.service.ListRiskResults(grantedCtx, &gen.ListRiskResultsPayload{})
		require.NoError(t, err)
		require.Len(t, listRes.Results, 1)
		require.NotNil(t, listRes.Results[0].Description)
		require.Equal(t, contentGateRationale, *listRes.Results[0].Description)
		require.NotNil(t, listRes.Results[0].MatchRedacted)
		require.Equal(t, contentGatePartialMatch, *listRes.Results[0].MatchRedacted)
		require.NotNil(t, listRes.Results[0].ChatTitle)
		require.Equal(t, "test chat", *listRes.Results[0].ChatTitle)
		require.Equal(t, new(false), listRes.Results[0].ContentWithheld)

		agentRes, err := ti.service.ListRiskResultsForAgent(grantedCtx, &gen.ListRiskResultsForAgentPayload{})
		require.NoError(t, err)
		require.Len(t, agentRes.Results, 1)
		require.NotNil(t, agentRes.Results[0].Description)
		require.Equal(t, contentGateRationale, *agentRes.Results[0].Description)
		require.Equal(t, contentGatePartialMatch, agentRes.Results[0].MatchRedacted)
		require.NotNil(t, agentRes.Results[0].ChatTitle)
		require.Equal(t, "test chat", *agentRes.Results[0].ChatTitle)
		require.Equal(t, new(false), agentRes.Results[0].ContentWithheld)

		dismissedRes, err := ti.service.ListDismissedRiskResults(grantedCtx, &gen.ListDismissedRiskResultsPayload{})
		require.NoError(t, err)
		require.Len(t, dismissedRes.Results, 1)
		require.NotNil(t, dismissedRes.Results[0].Description)
		require.Equal(t, contentGateRationale, *dismissedRes.Results[0].Description)
		require.NotNil(t, dismissedRes.Results[0].MatchRedacted)
		require.Equal(t, contentGatePartialMatch, *dismissedRes.Results[0].MatchRedacted)
		require.NotNil(t, dismissedRes.Results[0].ChatTitle)
		require.Equal(t, "test chat", *dismissedRes.Results[0].ChatTitle)
		require.Equal(t, new(false), dismissedRes.Results[0].ContentWithheld)

		byChatRes, err := ti.service.ListRiskResultsByChat(grantedCtx, &gen.ListRiskResultsByChatPayload{})
		require.NoError(t, err)
		require.Len(t, byChatRes.Chats, 1)
		require.NotNil(t, byChatRes.Chats[0].ChatTitle)
		require.Equal(t, "test chat", *byChatRes.Chats[0].ChatTitle)
		require.Equal(t, new(false), byChatRes.Chats[0].ContentWithheld)
	})
}

func TestGetRiskSignals_ContentGates(t *testing.T) {
	t.Parallel()

	seedSignal := func(t *testing.T, ctx context.Context, ti *testInstance) (string, string) {
		t.Helper()
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		now := time.Now().UTC()
		from := now.Add(-24 * time.Hour)
		to := now.Add(time.Hour)
		row := chOverviewFinding(t, *authCtx.ProjectID, authCtx.ActiveOrganizationID, uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), from.Add(time.Hour), "llm_judge", "llm_judge", "alice@example.com")
		row.Description = contentGateRationale
		require.NoError(t, chrepo.New(ti.chConn).InsertRiskFindings(ctx, []chrepo.RiskFindingRow{row}))
		return from.Format(time.RFC3339), to.Format(time.RFC3339)
	}

	for _, tc := range withheldContentCallers() {
		t.Run("withheld/"+tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			from, to := seedSignal(t, ctx, ti)
			callerCtx := tc.callerCtx(t, ctx, ti)

			res, err := ti.service.GetRiskSignals(callerCtx, &gen.GetRiskSignalsPayload{From: &from, To: &to})
			require.NoError(t, err)
			require.Len(t, res.Signals, 1)
			require.Empty(t, res.Signals[0].Description)
			require.Equal(t, new(true), res.Signals[0].ContentWithheld)
		})
	}

	t.Run("granted_session", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestRiskService(t)
		from, to := seedSignal(t, ctx, ti)
		grantedCtx := orgAdminAndChatReadGrants(t, ctx, ti)

		res, err := ti.service.GetRiskSignals(grantedCtx, &gen.GetRiskSignalsPayload{From: &from, To: &to})
		require.NoError(t, err)
		require.Len(t, res.Signals, 1)
		require.Equal(t, contentGateRationale, res.Signals[0].Description)
		require.Equal(t, new(false), res.Signals[0].ContentWithheld)
	})
}

func TestSessionQuarantines_ContentGates(t *testing.T) {
	t.Parallel()

	seedQuarantine := func(t *testing.T, ctx context.Context, ti *testInstance) riskrepo.SessionQuarantine {
		t.Helper()
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		row, err := riskrepo.New(ti.conn).CreateSessionQuarantine(ctx, riskrepo.CreateSessionQuarantineParams{
			OrganizationID: authCtx.ActiveOrganizationID,
			ProjectID:      *authCtx.ProjectID,
			SessionID:      "quarantine-" + uuid.NewString(),
			RiskPolicyID:   uuid.NullUUID{},
			RiskPolicyName: "Block secrets",
			UserID:         uuid.NewString(),
			Reason:         contentGateQuarReason,
		})
		require.NoError(t, err)
		return row
	}

	for _, tc := range withheldContentCallers() {
		t.Run("list_withheld/"+tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			seedQuarantine(t, ctx, ti)
			callerCtx := tc.callerCtx(t, ctx, ti)

			res, err := ti.service.ListSessionQuarantines(callerCtx, &gen.ListSessionQuarantinesPayload{})
			require.NoError(t, err)
			require.Len(t, res.Quarantines, 1)
			require.Empty(t, res.Quarantines[0].Reason)
			require.Equal(t, new(true), res.Quarantines[0].ContentWithheld)
		})
	}

	for _, tc := range withheldContentCallers() {
		t.Run("release_withheld/"+tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			row := seedQuarantine(t, ctx, ti)
			callerCtx := tc.callerCtx(t, ctx, ti)

			res, err := ti.service.ReleaseSessionQuarantine(callerCtx, &gen.ReleaseSessionQuarantinePayload{ID: row.ID.String()})
			if tc.mutationRefused {
				requireOopsCode(t, err, oops.CodeForbidden)
				require.Nil(t, res)
				return
			}
			require.NoError(t, err)
			require.Empty(t, res.Reason)
			require.Equal(t, new(true), res.ContentWithheld)
		})
	}

	t.Run("granted_session", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestRiskService(t)
		row := seedQuarantine(t, ctx, ti)
		grantedCtx := orgAdminAndChatReadGrants(t, ctx, ti)

		listRes, err := ti.service.ListSessionQuarantines(grantedCtx, &gen.ListSessionQuarantinesPayload{})
		require.NoError(t, err)
		require.Len(t, listRes.Quarantines, 1)
		require.Equal(t, contentGateQuarReason, listRes.Quarantines[0].Reason)
		require.Equal(t, new(false), listRes.Quarantines[0].ContentWithheld)

		released, err := ti.service.ReleaseSessionQuarantine(grantedCtx, &gen.ReleaseSessionQuarantinePayload{ID: row.ID.String()})
		require.NoError(t, err)
		require.Equal(t, contentGateQuarReason, released.Reason)
		require.Equal(t, new(false), released.ContentWithheld)
	})
}

func TestRiskBlocks_ContentGatesAndUnownedRestriction(t *testing.T) {
	t.Parallel()

	t.Run("unowned_block_refused_for_member_and_admin_without_chat_read_and_api_key", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []contentGateCaller{
			{
				name: "member_no_grants",
				callerCtx: func(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
					t.Helper()
					return withExactAccessGrants(t, ctx, ti.conn)
				},
			},
			{
				name: "org_admin_without_chat_read",
				callerCtx: func(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
					t.Helper()
					authCtx, ok := contextvalues.GetAuthContext(ctx)
					require.True(t, ok)
					return withExactAccessGrants(t, ctx, ti.conn,
						authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
					)
				},
			},
			{
				name: "producer_api_key",
				callerCtx: func(t *testing.T, ctx context.Context, _ *testInstance) context.Context {
					t.Helper()
					return producerAPIKeyContext(t, ctx)
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				ctx, ti := newTestRiskService(t)
				authCtx, ok := contextvalues.GetAuthContext(ctx)
				require.True(t, ok)
				blockID := seedToolCallBlock(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, contentGateBlockReason, "Bash")
				callerCtx := tc.callerCtx(t, ctx, ti)

				got, err := ti.service.GetRiskBlock(callerCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
				requireOopsCode(t, err, oops.CodeForbidden)
				require.Nil(t, got)

				fb, err := ti.service.SubmitRiskBlockFeedback(callerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
				requireOopsCode(t, err, oops.CodeForbidden)
				require.Nil(t, fb)
			})
		}
	})

	t.Run("unowned_block_withholds_reason_in_support_and_impersonated_sessions", func(t *testing.T) {
		t.Parallel()

		for _, sessionKind := range []string{"support", "impersonated"} {
			t.Run(sessionKind, func(t *testing.T) {
				t.Parallel()

				ctx, ti := newTestRiskService(t)
				authCtx, ok := contextvalues.GetAuthContext(ctx)
				require.True(t, ok)
				blockID := seedToolCallBlock(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, contentGateBlockReason, "Bash")

				callerCtx := orgAdminAndChatReadGrants(t, ctx, ti)
				if sessionKind == "support" {
					callerCtx = supportSessionContext(t, callerCtx)
				} else {
					callerCtx = impersonatedSessionContext(t, callerCtx)
				}

				got, err := ti.service.GetRiskBlock(callerCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
				require.NoError(t, err)
				require.Empty(t, got.Reason)
				require.Equal(t, new(true), got.ContentWithheld)

				fb, err := ti.service.SubmitRiskBlockFeedback(callerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
				require.NoError(t, err)
				require.Empty(t, fb.Reason)
				require.Equal(t, new(true), fb.ContentWithheld)
			})
		}
	})

	t.Run("unowned_block_allows_admin_with_chat_read", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestRiskService(t)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		blockID := seedToolCallBlock(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, contentGateBlockReason, "Bash")
		grantedCtx := orgAdminAndChatReadGrants(t, ctx, ti)

		got, err := ti.service.GetRiskBlock(grantedCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
		require.NoError(t, err)
		require.Equal(t, contentGateBlockReason, got.Reason)
		require.Equal(t, new(false), got.ContentWithheld)

		fb, err := ti.service.SubmitRiskBlockFeedback(grantedCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
		require.NoError(t, err)
		require.Equal(t, contentGateBlockReason, fb.Reason)
		require.Equal(t, new(false), fb.ContentWithheld)
	})

	t.Run("owned_block_withholds_reason_without_gates", func(t *testing.T) {
		t.Parallel()

		t.Run("producer_api_key_refused", func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID, contentGateBlockReason, "Bash")
			callerCtx := producerAPIKeyContext(t, ctx)

			got, err := ti.service.GetRiskBlock(callerCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, got)

			fb, err := ti.service.SubmitRiskBlockFeedback(callerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, fb)
		})

		t.Run("support_session_withholds_reason", func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.NewString(), contentGateBlockReason, "Bash")
			callerCtx := supportSessionContext(t, withExactAccessGrants(t, ctx, ti.conn,
				authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
				authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
			))

			got, err := ti.service.GetRiskBlock(callerCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
			require.NoError(t, err)
			require.Empty(t, got.Reason)
			require.Equal(t, new(true), got.ContentWithheld)

			fb, err := ti.service.SubmitRiskBlockFeedback(callerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
			require.NoError(t, err)
			require.Empty(t, fb.Reason)
			require.Equal(t, new(true), fb.ContentWithheld)
		})

		t.Run("support_session_owner_withholds_reason", func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID, contentGateBlockReason, "Bash")
			callerCtx := supportSessionContext(t, withExactAccessGrants(t, ctx, ti.conn))

			got, err := ti.service.GetRiskBlock(callerCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
			require.NoError(t, err)
			require.Empty(t, got.Reason)
			require.Equal(t, new(true), got.ContentWithheld)

			fb, err := ti.service.SubmitRiskBlockFeedback(callerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
			require.NoError(t, err)
			require.Empty(t, fb.Reason)
			require.Equal(t, new(true), fb.ContentWithheld)
		})

		t.Run("project_admin_without_chat_read_withholds_reason", func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.NewString(), contentGateBlockReason, "Bash")
			callerCtx := withExactAccessGrants(t, ctx, ti.conn,
				authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
			)

			got, err := ti.service.GetRiskBlock(callerCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
			require.NoError(t, err)
			require.Empty(t, got.Reason)
			require.Equal(t, new(true), got.ContentWithheld)

			fb, err := ti.service.SubmitRiskBlockFeedback(callerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
			require.NoError(t, err)
			require.Empty(t, fb.Reason)
			require.Equal(t, new(true), fb.ContentWithheld)
		})

		t.Run("project_admin_with_chat_read_sees_reason", func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.NewString(), contentGateBlockReason, "Bash")
			callerCtx := withExactAccessGrants(t, ctx, ti.conn,
				authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
				authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
			)

			got, err := ti.service.GetRiskBlock(callerCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
			require.NoError(t, err)
			require.Equal(t, contentGateBlockReason, got.Reason)
			require.Equal(t, new(false), got.ContentWithheld)

			fb, err := ti.service.SubmitRiskBlockFeedback(callerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
			require.NoError(t, err)
			require.Equal(t, contentGateBlockReason, fb.Reason)
			require.Equal(t, new(false), fb.ContentWithheld)
		})
	})
}

func TestRiskPolicyBypassRequests_ContentGates(t *testing.T) {
	t.Parallel()

	seedBypassRequest := func(t *testing.T, ctx context.Context, ti *testInstance) string {
		t.Helper()
		adminCtx := orgAdminAndChatReadGrants(t, ctx, ti)
		authCtx, ok := contextvalues.GetAuthContext(adminCtx)
		require.True(t, ok)
		policy, err := ti.service.CreateRiskPolicy(adminCtx, &gen.CreateRiskPolicyPayload{
			Name: new("Bypass content gate policy"),
		})
		require.NoError(t, err)
		token := riskPolicyBypassRequestToken(t, ti, authCtx, policy.ID, "https://mcp.example.com/server")
		redemption, err := ti.service.CreateRiskPolicyBypassRequest(adminCtx, &gen.CreateRiskPolicyBypassRequestPayload{
			RequestToken: token,
			Note:         new(contentGateBypassNote),
		})
		require.NoError(t, err)
		return redemption.ID
	}

	for _, tc := range withheldContentCallers() {
		t.Run("list_withheld/"+tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			seedBypassRequest(t, ctx, ti)
			callerCtx := tc.callerCtx(t, ctx, ti)

			listRes, err := ti.service.ListRiskPolicyBypassRequests(callerCtx, &gen.ListRiskPolicyBypassRequestsPayload{})
			require.NoError(t, err)
			require.Len(t, listRes.Requests, 1)
			require.Nil(t, listRes.Requests[0].Note)
			require.Equal(t, new(true), listRes.Requests[0].ContentWithheld)
		})
	}

	for _, tc := range withheldContentCallers() {
		t.Run("mutations_withheld/"+tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			reqID := seedBypassRequest(t, ctx, ti)
			denyReqID := seedBypassRequest(t, ctx, ti)
			callerCtx := tc.callerCtx(t, ctx, ti)

			approved, err := ti.service.ApproveRiskPolicyBypassRequest(callerCtx, &gen.ApproveRiskPolicyBypassRequestPayload{ID: reqID})
			if tc.mutationRefused {
				requireOopsCode(t, err, oops.CodeForbidden)
				require.Nil(t, approved)

				denied, err := ti.service.DenyRiskPolicyBypassRequest(callerCtx, &gen.DenyRiskPolicyBypassRequestPayload{ID: denyReqID})
				requireOopsCode(t, err, oops.CodeForbidden)
				require.Nil(t, denied)
				return
			}
			require.NoError(t, err)
			require.Nil(t, approved.Note)
			require.Equal(t, new(true), approved.ContentWithheld)

			revoked, err := ti.service.RevokeRiskPolicyBypassRequest(callerCtx, &gen.RevokeRiskPolicyBypassRequestPayload{ID: reqID})
			require.NoError(t, err)
			require.Nil(t, revoked.Note)
			require.Equal(t, new(true), revoked.ContentWithheld)

			denied, err := ti.service.DenyRiskPolicyBypassRequest(callerCtx, &gen.DenyRiskPolicyBypassRequestPayload{ID: denyReqID})
			require.NoError(t, err)
			require.Nil(t, denied.Note)
			require.Equal(t, new(true), denied.ContentWithheld)
		})
	}

	t.Run("granted_session", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestRiskService(t)
		reqID := seedBypassRequest(t, ctx, ti)
		denyReqID := seedBypassRequest(t, ctx, ti)
		grantedCtx := orgAdminAndChatReadGrants(t, ctx, ti)

		listRes, err := ti.service.ListRiskPolicyBypassRequests(grantedCtx, &gen.ListRiskPolicyBypassRequestsPayload{})
		require.NoError(t, err)
		require.Len(t, listRes.Requests, 2)
		for _, r := range listRes.Requests {
			require.NotNil(t, r.Note)
			require.Equal(t, contentGateBypassNote, *r.Note)
			require.Equal(t, new(false), r.ContentWithheld)
		}

		approved, err := ti.service.ApproveRiskPolicyBypassRequest(grantedCtx, &gen.ApproveRiskPolicyBypassRequestPayload{ID: reqID})
		require.NoError(t, err)
		require.NotNil(t, approved.Note)
		require.Equal(t, contentGateBypassNote, *approved.Note)
		require.Equal(t, new(false), approved.ContentWithheld)

		revoked, err := ti.service.RevokeRiskPolicyBypassRequest(grantedCtx, &gen.RevokeRiskPolicyBypassRequestPayload{ID: reqID})
		require.NoError(t, err)
		require.NotNil(t, revoked.Note)
		require.Equal(t, contentGateBypassNote, *revoked.Note)
		require.Equal(t, new(false), revoked.ContentWithheld)

		denied, err := ti.service.DenyRiskPolicyBypassRequest(grantedCtx, &gen.DenyRiskPolicyBypassRequestPayload{ID: denyReqID})
		require.NoError(t, err)
		require.NotNil(t, denied.Note)
		require.Equal(t, contentGateBypassNote, *denied.Note)
		require.Equal(t, new(false), denied.ContentWithheld)

		// Audit entries are read with org:read, so they never carry the note.
		for _, action := range []audit.Action{
			audit.ActionRiskPolicyBypassRequestCreate,
			audit.ActionRiskPolicyBypassRequestApprove,
			audit.ActionRiskPolicyBypassRequestRevoke,
			audit.ActionRiskPolicyBypassRequestDeny,
		} {
			rec, err := audittest.LatestAuditLogByAction(ctx, ti.conn, action)
			require.NoError(t, err)
			require.NotContains(t, string(rec.BeforeSnapshot)+string(rec.AfterSnapshot), contentGateBypassNote, action)
		}
	})
}

func TestRiskFindingListings_PerChatReadGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID
	policyID := seedUnmaskPolicy(t, ti, projectID, orgID, true)

	chatA, msgA := seedChatWithUser(t, ti, projectID, orgID, "")
	chatB, msgB := seedChatWithUser(t, ti, projectID, orgID, "")
	seedContentGateFindings(t, ctx, ti, orgID, projectID, policyID, chatA, msgA)
	seedContentGateFindings(t, ctx, ti, orgID, projectID, policyID, chatB, msgB)

	// Grant chat:read only on chatA, alongside org:admin.
	callerCtx := withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, orgID),
		authz.NewGrant(authz.ScopeChatRead, chatA.String()),
	)

	live, err := ti.service.ListRiskResults(callerCtx, &gen.ListRiskResultsPayload{})
	require.NoError(t, err)
	require.Len(t, live.Results, 2)
	for _, r := range live.Results {
		require.NotNil(t, r.ChatID)
		if *r.ChatID == chatA.String() {
			require.Equal(t, new(false), r.ContentWithheld)
			require.NotNil(t, r.Description)
			require.Equal(t, contentGateRationale, *r.Description)
			require.NotNil(t, r.MatchRedacted)
			require.NotEmpty(t, *r.MatchRedacted)
			require.NotNil(t, r.ChatTitle)
		} else {
			require.Equal(t, chatB.String(), *r.ChatID)
			require.Equal(t, new(true), r.ContentWithheld)
			require.Nil(t, r.Description)
			require.Nil(t, r.MatchRedacted)
			require.Nil(t, r.ChatTitle)
		}
	}

	agent, err := ti.service.ListRiskResultsForAgent(callerCtx, &gen.ListRiskResultsForAgentPayload{})
	require.NoError(t, err)
	require.Len(t, agent.Results, 2)
	for _, r := range agent.Results {
		require.NotNil(t, r.ChatID)
		if *r.ChatID == chatA.String() {
			require.Equal(t, new(false), r.ContentWithheld)
			require.NotNil(t, r.Description)
			require.NotEmpty(t, r.MatchRedacted)
			require.NotNil(t, r.ChatTitle)
		} else {
			require.Equal(t, chatB.String(), *r.ChatID)
			require.Equal(t, new(true), r.ContentWithheld)
			require.Nil(t, r.Description)
			require.Empty(t, r.MatchRedacted)
			require.Nil(t, r.ChatTitle)
		}
	}

	dismissed, err := ti.service.ListDismissedRiskResults(callerCtx, &gen.ListDismissedRiskResultsPayload{})
	require.NoError(t, err)
	require.Len(t, dismissed.Results, 2)
	for _, r := range dismissed.Results {
		require.NotNil(t, r.ChatID)
		if *r.ChatID == chatA.String() {
			require.Equal(t, new(false), r.ContentWithheld)
			require.NotNil(t, r.Description)
			require.NotNil(t, r.MatchRedacted)
			require.NotNil(t, r.ChatTitle)
		} else {
			require.Equal(t, chatB.String(), *r.ChatID)
			require.Equal(t, new(true), r.ContentWithheld)
			require.Nil(t, r.Description)
			require.Nil(t, r.MatchRedacted)
			require.Nil(t, r.ChatTitle)
		}
	}

	byChat, err := ti.service.ListRiskResultsByChat(callerCtx, &gen.ListRiskResultsByChatPayload{})
	require.NoError(t, err)
	require.Len(t, byChat.Chats, 2)
	for _, c := range byChat.Chats {
		if c.ChatID == chatA.String() {
			require.Equal(t, new(false), c.ContentWithheld)
			require.NotNil(t, c.ChatTitle)
		} else {
			require.Equal(t, chatB.String(), c.ChatID)
			require.Equal(t, new(true), c.ContentWithheld)
			require.Nil(t, c.ChatTitle)
		}
	}
}

func TestRiskFindingListings_BatchedOwnershipAndLookahead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID
	policyID := seedUnmaskPolicy(t, ti, projectID, orgID, true)
	repo := riskrepo.New(ti.conn)

	ownedChats := make(map[string]bool)
	unownedChats := make(map[string]bool)
	base := time.Now().UTC().Add(-2 * time.Hour)
	var rows []chrepo.RiskFindingRow

	for i := range 12 {
		owner := uuid.NewString()
		isOwn := i%2 == 0
		if isOwn {
			owner = authCtx.UserID
		}
		chatID, err := repo.CreateChatForTest(ctx, riskrepo.CreateChatForTestParams{
			ProjectID:      projectID,
			OrganizationID: orgID,
			UserID:         pgtype.Text{String: owner, Valid: true},
			ExternalUserID: pgtype.Text{},
		})
		require.NoError(t, err)
		msgID, err := repo.CreateChatMessageForTest(ctx, riskrepo.CreateChatMessageForTestParams{
			ChatID:         chatID,
			ProjectID:      uuid.NullUUID{UUID: projectID, Valid: true},
			Content:        "message",
			UserID:         pgtype.Text{String: owner, Valid: true},
			ExternalUserID: pgtype.Text{},
		})
		require.NoError(t, err)

		if isOwn {
			ownedChats[chatID.String()] = true
		} else {
			unownedChats[chatID.String()] = true
		}

		at := base.Add(time.Duration(i) * time.Minute)
		row := chOverviewFinding(t, projectID, orgID, chatID, msgID, at, "llm_judge", "llm_judge", "")
		row.MessageCreatedAt = at
		row.RiskPolicyID = policyID.String()
		row.Description = contentGateRationale
		row.MatchLen = uint32(len(contentGatePartialMatch))
		row.MatchRedacted = contentGatePartialMatch
		rows = append(rows, row)
	}
	require.NoError(t, chrepo.New(ti.chConn).InsertRiskFindings(ctx, rows))

	// Org admin without chat:read: owned chats are visible via batched ownership,
	// unowned chats are withheld, and pagination cursor advances past page 1.
	callerCtx := withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, orgID),
	)

	limit := 10
	page1, err := ti.service.ListRiskResults(callerCtx, &gen.ListRiskResultsPayload{Limit: &limit})
	require.NoError(t, err)
	require.Len(t, page1.Results, 10)
	require.NotNil(t, page1.NextCursor)

	page2, err := ti.service.ListRiskResults(callerCtx, &gen.ListRiskResultsPayload{Limit: &limit, Cursor: page1.NextCursor})
	require.NoError(t, err)
	require.Len(t, page2.Results, 2)
	require.Nil(t, page2.NextCursor)

	all := slices.Concat(page1.Results, page2.Results)
	require.Len(t, all, 12)
	for _, r := range all {
		require.NotNil(t, r.ChatID)
		if ownedChats[*r.ChatID] {
			require.Equal(t, new(false), r.ContentWithheld)
			require.NotNil(t, r.Description)
			require.NotNil(t, r.MatchRedacted)
		} else {
			require.True(t, unownedChats[*r.ChatID])
			require.Equal(t, new(true), r.ContentWithheld)
			require.Nil(t, r.Description)
			require.Nil(t, r.MatchRedacted)
		}
	}
}
