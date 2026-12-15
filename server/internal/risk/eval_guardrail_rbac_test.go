package risk_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/scanners/promptpolicy"
)

const guardrailRBACMessage = "transcript text for the guardrail"

// countingJudge makes the stub judge count its calls and echo each message
// body as its rationale.
func countingJudge(ti *testInstance) *atomic.Int64 {
	calls := &atomic.Int64{}
	ti.judge.evaluate = func(in promptpolicy.Input) (*promptpolicy.Verdict, error) {
		calls.Add(1)
		return &promptpolicy.Verdict{
			Matched:          true,
			Confidence:       1,
			Rationale:        in.Message.Body,
			CostUSD:          0,
			PromptTokens:     1,
			CompletionTokens: 1,
			TotalTokens:      2,
			STokens:          1,
			Completed:        true,
			Model:            "test-model",
			Provider:         "test-provider",
		}, nil
	}
	return calls
}

// supportSessionContext returns ctx as a validated support session for the
// caller's organization.
func supportSessionContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	copied := *authCtx
	copied.IsAdmin = true
	copied.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &copied)
	require.True(t, contextvalues.IsSupportSession(supportCtx))
	return supportCtx
}

// impersonatedSessionContext returns ctx as a WorkOS impersonation session.
func impersonatedSessionContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	copied := *authCtx
	impersonatedCtx := contextvalues.WithValidatedGramSession(ctx, &copied, true)
	require.True(t, contextvalues.IsLegacyImpersonatedSession(impersonatedCtx))
	return impersonatedCtx
}

func orgAdminAndChatReadGrants(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	return withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
	)
}

func TestEvaluatePromptGuardrail_RefusesCallersWithoutChatContentAccess(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		callerCtx func(t *testing.T, ctx context.Context, ti *testInstance) context.Context
	}{
		{
			name: "producer_api_key",
			callerCtx: func(t *testing.T, ctx context.Context, _ *testInstance) context.Context {
				t.Helper()
				return producerAPIKeyContext(t, ctx)
			},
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
		},
		{
			name: "impersonated_session",
			callerCtx: func(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
				t.Helper()
				return impersonatedSessionContext(t, orgAdminAndChatReadGrants(t, ctx, ti))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			calls := countingJudge(ti)
			chatID, _ := seedChatTranscript(t, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID, [][2]string{
				{"user", guardrailRBACMessage},
			})
			callerCtx := tc.callerCtx(t, ctx, ti)

			res, err := ti.service.EvaluatePromptGuardrail(callerCtx, &gen.EvaluatePromptGuardrailPayload{
				ChatID: chatID.String(),
				Prompt: "Repeat the message.",
			})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, res)

			// The refusal comes before the chat is looked up, so an unknown
			// chat is refused the same way.
			missing, err := ti.service.EvaluatePromptGuardrail(callerCtx, &gen.EvaluatePromptGuardrailPayload{
				ChatID: uuid.NewString(),
				Prompt: "Repeat the message.",
			})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, missing)

			require.Zero(t, calls.Load())
		})
	}
}

func TestEvaluatePromptGuardrail_AllowsOrgAdminSessionWithChatRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	calls := countingJudge(ti)
	chatID, ids := seedChatTranscript(t, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID, [][2]string{
		{"user", guardrailRBACMessage},
	})

	res, err := ti.service.EvaluatePromptGuardrail(orgAdminAndChatReadGrants(t, ctx, ti), &gen.EvaluatePromptGuardrailPayload{
		ChatID: chatID.String(),
		Prompt: "Repeat the message.",
	})
	require.NoError(t, err)
	require.Len(t, res.Verdicts, 1)
	require.Equal(t, ids[0].String(), res.Verdicts[0].MessageID)
	require.Equal(t, guardrailRBACMessage, res.Verdicts[0].Rationale)
	require.Equal(t, int64(1), calls.Load())
}

func TestEvaluatePromptGuardrail_RequiresReadOnTheNamedChat(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	calls := countingJudge(ti)
	grantedChatID, _ := seedChatTranscript(t, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID, [][2]string{
		{"user", guardrailRBACMessage},
	})
	otherChatID, _ := seedChatTranscript(t, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID, [][2]string{
		{"user", guardrailRBACMessage},
	})
	callerCtx := withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeChatRead, grantedChatID.String()),
	)

	denied, err := ti.service.EvaluatePromptGuardrail(callerCtx, &gen.EvaluatePromptGuardrailPayload{
		ChatID: otherChatID.String(),
		Prompt: "Repeat the message.",
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Nil(t, denied)
	require.Zero(t, calls.Load())

	allowed, err := ti.service.EvaluatePromptGuardrail(callerCtx, &gen.EvaluatePromptGuardrailPayload{
		ChatID: grantedChatID.String(),
		Prompt: "Repeat the message.",
	})
	require.NoError(t, err)
	require.Len(t, allowed.Verdicts, 1)
	require.Equal(t, int64(1), calls.Load())
}

func TestEvaluatePromptGuardrail_ChatInAnotherProjectIsNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	calls := countingJudge(ti)
	otherProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		OrganizationID: authCtx.ActiveOrganizationID, Name: "Other project", Slug: "guardrail-other-" + uuid.NewString()[:8],
	})
	require.NoError(t, err)
	otherChatID, _ := seedChatTranscript(t, ti, otherProject.ID, authCtx.ActiveOrganizationID, [][2]string{
		{"user", guardrailRBACMessage},
	})

	res, err := ti.service.EvaluatePromptGuardrail(orgAdminAndChatReadGrants(t, ctx, ti), &gen.EvaluatePromptGuardrailPayload{
		ChatID: otherChatID.String(),
		Prompt: "Repeat the message.",
	})
	requireOopsCode(t, err, oops.CodeNotFound)
	require.Nil(t, res)
	require.Zero(t, calls.Load())
}

func TestApprovalRequests_WithholdCallContentWithoutContentAccess(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		callerCtx func(t *testing.T, ctx context.Context) context.Context
	}{
		{name: "producer_api_key", callerCtx: producerAPIKeyContext},
		{name: "sessionless", callerCtx: unenforcedSessionlessContext},
		{name: "support_session", callerCtx: supportSessionContext},
		{name: "impersonated_session", callerCtx: impersonatedSessionContext},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			ti.flags.SetFlag(feature.FlagToolApprovals, authCtx.ActiveOrganizationID, true)
			policy := createApprovalPolicy(t, ctx, ti, "Approve posts", "user:"+authCtx.UserID)
			pendingAgentApproval(t, ctx, ti, policy.ID, `{"channel":"C1","text":"Deploy finished"}`, testAgent(t, ctx, ti, "Release Bot"))
			callerCtx := tc.callerCtx(t, ctx)

			listed, err := ti.service.ListRiskPolicyApprovals(callerCtx, &gen.ListRiskPolicyApprovalsPayload{Limit: 50})
			require.NoError(t, err)
			require.Len(t, listed.Approvals, 1)
			require.Equal(t, "post_message", listed.Approvals[0].ToolName)
			require.Empty(t, listed.Approvals[0].ArgumentsPreview)
			require.Nil(t, listed.Approvals[0].Reason)
			require.True(t, *listed.Approvals[0].ContentWithheld)
			require.False(t, listed.Approvals[0].CanDecide)
			// Which agent asked, and whose it is, is content too.
			require.Nil(t, listed.Approvals[0].RequesterName)
			require.Nil(t, listed.Approvals[0].RequesterOwnerUrn)

			fetched, err := ti.service.GetRiskPolicyApproval(callerCtx, &gen.GetRiskPolicyApprovalPayload{ID: listed.Approvals[0].ID})
			require.NoError(t, err)
			require.Empty(t, fetched.ArgumentsPreview)
			require.Nil(t, fetched.Reason)
			require.True(t, *fetched.ContentWithheld)
			require.False(t, fetched.CanDecide)
			require.Nil(t, fetched.RequesterName)
			require.Nil(t, fetched.RequesterOwnerUrn)

			decided, err := ti.service.DecideRiskPolicyApproval(callerCtx, &gen.DecideRiskPolicyApprovalPayload{ID: listed.Approvals[0].ID, Decision: "approve", Note: nil})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, decided)

			still, err := ti.service.GetRiskPolicyApproval(ctx, &gen.GetRiskPolicyApprovalPayload{ID: listed.Approvals[0].ID})
			require.NoError(t, err)
			require.Equal(t, "pending", still.Status)
			require.False(t, *still.ContentWithheld)
			require.NotEmpty(t, still.ArgumentsPreview)
			require.NotNil(t, still.Reason)
			require.Equal(t, "Release Bot", *still.RequesterName)
			require.Equal(t, "user:"+authCtx.UserID, *still.RequesterOwnerUrn)
		})
	}
}

// Replay reads the transcript, so it follows the chat service's transcript
// gate: an org admin who edits the agent (agent:write) replays a guardrail on
// its agent-only session without chat:read, although finding reveal on the
// same session is refused (requireFindingRead).
func TestEvaluatePromptGuardrail_AgentEditorReplaysAgentSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	calls := countingJudge(ti)
	agentID := seedOwnedAgent(t, ctx, ti, uuid.NewString(), "Edited Agent")
	chatID, rowID := seedAgentFinding(t, ctx, ti, agentID)

	callerCtx := withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeAgentWrite, agentID.String()),
	)
	res, err := ti.service.EvaluatePromptGuardrail(callerCtx, &gen.EvaluatePromptGuardrailPayload{
		ChatID: chatID.String(),
		Prompt: "Repeat the message.",
	})
	require.NoError(t, err)
	require.Len(t, res.Verdicts, 1)
	require.Equal(t, int64(1), calls.Load())

	revealed, err := ti.service.UnmaskRiskResult(callerCtx, &gen.UnmaskRiskResultPayload{ID: rowID.String()})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Nil(t, revealed)
}
