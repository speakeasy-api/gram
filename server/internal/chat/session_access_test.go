package chat_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func TestSessionAccess_CanAccess_SupportSessionRefused(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx, userID := memberSessionCtx(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	logger := testenv.NewLogger(t)
	access := chat.NewSessionAccess(logger, ti.conn, authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()))
	own := seedChat(t, ctx, ti, userID, "", "my session")

	answers, err := access.CanAccess(ctx, own)
	require.NoError(t, err)
	require.True(t, answers, "a member answers for their own session")

	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &support)
	require.True(t, contextvalues.IsSupportSession(supportCtx))

	answers, err = access.CanAccess(supportCtx, own)
	require.NoError(t, err)
	require.False(t, answers, "impersonation answers for no session")
}

func TestSessionAccess_OwnedSessions(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx, userID := memberSessionCtx(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	otherUser := uuid.NewString()
	ownedAgent := seedAgent(t, ctx, ti, userID, "Owned Agent")
	editorAgent := seedAgent(t, ctx, ti, otherUser, "Editor Agent")

	ownChat := seedChat(t, ctx, ti, userID, "", "own")
	otherChat := seedChat(t, ctx, ti, otherUser, "", "other")
	ownedAgentChat := seedAgentChat(t, ctx, ti, ownedAgent, "owned agent chat")
	editorAgentChat := seedAgentChat(t, ctx, ti, editorAgent, "editor agent chat")
	batch := []uuid.UUID{ownChat, otherChat, ownedAgentChat, editorAgentChat, uuid.New()}

	engine := authz.NewEngine(testenv.NewLogger(t), ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	access := chat.NewSessionAccess(testenv.NewLogger(t), ti.conn, engine)

	// agent:write reads the editor's agent sessions elsewhere, but is not ownership.
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeAgentWrite, editorAgent.String()))
	canAccess, err := access.CanAccess(ctx, editorAgentChat)
	require.NoError(t, err)
	require.True(t, canAccess)

	owned, err := access.OwnedSessions(ctx, batch)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{ownChat, ownedAgentChat}, owned)

	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = authCtx.ActiveOrganizationID
	owned, err = access.OwnedSessions(contextvalues.WithValidatedSupportSession(ctx, &support), batch)
	require.NoError(t, err)
	require.Empty(t, owned)
}
