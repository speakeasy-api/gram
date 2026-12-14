package risk_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
)

// seedChatMessage writes a chat owned by userID ("" for none) with one message.
func seedOwnedChatMessage(t *testing.T, ctx context.Context, ti *testInstance, userID string) (uuid.UUID, uuid.UUID) {
	t.Helper()
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	repo := riskrepo.New(ti.conn)
	chatID, err := repo.CreateChatForTest(ctx, riskrepo.CreateChatForTestParams{
		ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID, UserID: conv.ToPGTextEmpty(userID), ExternalUserID: pgtype.Text{},
	})
	require.NoError(t, err)
	msgID, err := repo.CreateChatMessageForTest(ctx, riskrepo.CreateChatMessageForTestParams{
		ChatID: chatID, ProjectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}, Content: "message",
		UserID: conv.ToPGTextEmpty(userID), ExternalUserID: pgtype.Text{},
	})
	require.NoError(t, err)
	return chatID, msgID
}

func listedByID(t *testing.T, ctx context.Context, ti *testInstance) map[string]*types.RiskResult {
	t.Helper()
	res, err := ti.service.ListRiskResults(ctx, &gen.ListRiskResultsPayload{})
	require.NoError(t, err)
	byID := make(map[string]*types.RiskResult, len(res.Results))
	for _, r := range res.Results {
		byID[r.ID] = r
	}
	return byID
}

// Listings attribute a finding to a chat the way the reveal does, so a page
// never shows content the reveal refuses, nor withholds it from the person the
// reveal admits.
func TestRiskFindingListings_ChatAttributionMatchesReveal(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	orgID, projectID := authCtx.ActiveOrganizationID, authCtx.ProjectID.String()

	ownChat, ownMsg := seedOwnedChatMessage(t, ctx, ti, authCtx.UserID)
	otherChat, otherMsg := seedOwnedChatMessage(t, ctx, ti, uuid.NewString())

	finding := func(msgID uuid.UUID, stampedChat string) uuid.UUID {
		return insertUnmaskFinding(t, ti, unmaskFinding{
			orgID: orgID, projectID: projectID, chatMessageID: msgID.String(), chatID: stampedChat,
			matchLen: 4, matchRedacted: "<redacted len=4 sha=deadbeef>", surface: "content",
		})
	}
	unstamped := finding(ownMsg, "")
	diverged := finding(otherMsg, ownChat.String())
	stampedOther := finding(otherMsg, otherChat.String())

	// An admin without chat:read reads their own session's findings only.
	orgAdmin := authz.NewGrant(authz.ScopeOrgAdmin, orgID)
	member := listedByID(t, withExactAccessGrants(t, ctx, ti.conn, orgAdmin), ti)
	require.Equal(t, new(false), member[unstamped.String()].ContentWithheld, "the anchored chat stands in for a missing stamp")
	require.Nil(t, member[unstamped.String()].ChatID, "a listing reports the stored chat, which the chat filter matches on")
	require.NotNil(t, member[unstamped.String()].MatchRedacted)
	require.Equal(t, new(true), member[diverged.String()].ContentWithheld, "a stamp that disagrees with the anchor is not trusted")
	require.Nil(t, member[diverged.String()].MatchRedacted)
	require.Equal(t, new(true), member[stampedOther.String()].ContentWithheld)

	// The reveal refuses the diverged finding even with every chat readable,
	// and so does the listing.
	reader := listedByID(t, withExactAccessGrants(t, ctx, ti.conn, orgAdmin, authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource)), ti)
	require.Equal(t, new(true), reader[diverged.String()].ContentWithheld)
	require.Equal(t, new(false), reader[stampedOther.String()].ContentWithheld)
	require.Equal(t, new(false), reader[unstamped.String()].ContentWithheld)

	// Every finding the listing reports under a chat is returned by that
	// chat's filtered listing.
	byChat, err := ti.service.ListRiskResults(withExactAccessGrants(t, ctx, ti.conn, orgAdmin), &gen.ListRiskResultsPayload{ChatID: new(ownChat.String())})
	require.NoError(t, err)
	filtered := make(map[string]bool, len(byChat.Results))
	for _, r := range byChat.Results {
		filtered[r.ID] = true
	}
	for id, r := range member {
		if r.ChatID != nil && *r.ChatID == ownChat.String() {
			require.True(t, filtered[id], "finding %s is listed under the chat but missing from its filtered listing", id)
		}
	}
}

// Editing an agent (agent:write) is not owning its sessions: listings withhold
// their content, while the agent's owner reads it.
func TestRiskFindingListings_AgentEditorIsNotOwner(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	editedAgent := seedOwnedAgent(t, ctx, ti, uuid.NewString(), "Edited Agent")
	ownedAgent := seedOwnedAgent(t, ctx, ti, authCtx.UserID, "Owned Agent")
	_, editedRow := seedAgentFinding(t, ctx, ti, editedAgent)
	_, ownedRow := seedAgentFinding(t, ctx, ti, ownedAgent)

	listed := listedByID(t, withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeAgentWrite, editedAgent.String()),
	), ti)
	require.Equal(t, new(true), listed[editedRow.String()].ContentWithheld)
	require.Equal(t, new(false), listed[ownedRow.String()].ContentWithheld)
}

// Grants are loaded for the active organization, so only a block's owner may
// open it with another organization active.
func TestRiskBlock_NonOwnerNeedsTheBlocksOrganizationActive(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	orgID, projectID := authCtx.ActiveOrganizationID, *authCtx.ProjectID

	othersBlock := seedToolCallBlockOwnedBy(t, ti, orgID, projectID, uuid.NewString(), contentGateBlockReason, "Bash")
	unownedBlock := seedToolCallBlock(t, ti, orgID, projectID, contentGateBlockReason, "Bash")
	ownBlock := seedToolCallBlockOwnedBy(t, ti, orgID, projectID, authCtx.UserID, contentGateBlockReason, "Bash")

	granted := withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, authz.WildcardResource),
		authz.NewGrant(authz.ScopeProjectWrite, authz.WildcardResource),
		authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
	)
	grantedAuth, _ := contextvalues.GetAuthContext(granted)
	switched := *grantedAuth
	switched.ActiveOrganizationID = uuid.NewString()
	switched.ProjectID = nil
	switchedCtx := contextvalues.SetAuthContext(granted, &switched)

	for _, id := range []uuid.UUID{othersBlock, unownedBlock} {
		got, err := ti.service.GetRiskBlock(switchedCtx, &gen.GetRiskBlockPayload{ID: id.String()})
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Nil(t, got)
		fb, err := ti.service.SubmitRiskBlockFeedback(switchedCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: id.String(), Sentiment: "up"})
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Nil(t, fb)

		got, err = ti.service.GetRiskBlock(granted, &gen.GetRiskBlockPayload{ID: id.String()})
		require.NoError(t, err)
		require.Equal(t, contentGateBlockReason, got.Reason)
	}

	got, err := ti.service.GetRiskBlock(switchedCtx, &gen.GetRiskBlockPayload{ID: ownBlock.String()})
	require.NoError(t, err)
	require.Equal(t, contentGateBlockReason, got.Reason)
}

// The challenge message can quote the matched value: the warned user reads it,
// a support session acting as them does not.
func TestGetRiskPolicyChallenge_MessageFollowsContentRule(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	const message = "618-27-4093 looks like sensitive information."

	issue := func() string {
		token, _, err := risk.GeneratePolicyAckToken(ctx, ti.cacheAdapter, risk.PolicyAckTokenInput{
			OrganizationID:   authCtx.ActiveOrganizationID,
			ProjectID:        authCtx.ProjectID.String(),
			UserID:           authCtx.UserID,
			RiskPolicyID:     uuid.NewString(),
			PolicyName:       "Government IDs (warn)",
			ToolName:         nil,
			CallFingerprint:  "fp",
			ChallengeMessage: message,
			RememberFor:      0,
		}, 0)
		require.NoError(t, err)
		return token
	}

	own, err := ti.service.GetRiskPolicyChallenge(ctx, &gen.GetRiskPolicyChallengePayload{AckToken: issue()})
	require.NoError(t, err)
	require.Equal(t, message, own.Message)
	require.Equal(t, new(false), own.ContentWithheld)

	support, err := ti.service.GetRiskPolicyChallenge(supportSessionContext(t, ctx), &gen.GetRiskPolicyChallengePayload{AckToken: issue()})
	require.NoError(t, err)
	require.Empty(t, support.Message)
	require.Equal(t, new(true), support.ContentWithheld)
}
