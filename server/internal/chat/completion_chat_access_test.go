package chat_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// completionReply is the text the scripted model streams back.
const completionReply = "written by the caller's model"

// completionEndpoint runs HandleCompletion end to end against a scripted
// model: callers authenticate with real chat session tokens, replies are
// republished on a real turn stream, and the model records whether it was
// reached.
type completionEndpoint struct {
	ti      *chatTestInstance
	manager *chatsessions.Manager
	stream  *chat.TurnStream
	model   *mockCompletionClient
}

func newCompletionEndpoint(t *testing.T) *completionEndpoint {
	t.Helper()

	model := &mockCompletionClient{}
	model.Test(t)
	ti := newTestChatServiceWithCompletion(t, model)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	ti.service.TestingCompletionTokens()
	manager := chatsessions.NewManager(testenv.NewLogger(t), ti.conn, redisClient, "test-secret", ti.sessions)
	ti.service.TestingSetChatSessions(manager)

	stream := chat.NewTurnStream(redisClient)
	ti.service.TestingServeCompletions(t.Context(), stream)

	return &completionEndpoint{ti: ti, manager: manager, stream: stream, model: model}
}

// endUserToken mints the token an embed's backend requests for one of its end
// users in the given project.
func (e *completionEndpoint) endUserToken(t *testing.T, orgID string, projectID uuid.UUID, projectSlug, userIdentifier string) string {
	t.Helper()

	_, err := usersrepo.New(e.ti.conn).UpsertUser(t.Context(), usersrepo.UpsertUserParams{ID: "embed-key-creator", Email: "embed-key-creator@example.invalid", DisplayName: "Embed key creator"})
	require.NoError(t, err)
	key, err := keysrepo.New(e.ti.conn).CreateAPIKey(t.Context(), keysrepo.CreateAPIKeyParams{OrganizationID: orgID, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, CreatedByUserID: "embed-key-creator", Name: "embedded-chat", KeyPrefix: "test", KeyHash: uuid.NewString(), Scopes: []string{"chat"}})
	require.NoError(t, err)
	token, _, err := e.manager.GenerateToken(t.Context(), chatsessions.ChatSessionClaims{
		OrgID:            orgID,
		ProjectID:        projectID.String(),
		OrganizationSlug: orgID,
		ProjectSlug:      projectSlug,
		ExternalUserID:   &userIdentifier,
		APIKeyID:         key.ID.String(),
		UserID:           "embed-key-creator",
	}, "https://shop.example", 3600)
	require.NoError(t, err)

	return token
}

// modelReplies scripts one streamed reply. Without it, a completion that
// reaches the model fails the test.
func (e *completionEndpoint) modelReplies() {
	body := `data: {"id":"gen-1","model":"test/model","choices":[{"delta":{"content":"` + completionReply + `"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	e.model.On("GetCompletionStream", mock.Anything, mock.Anything).
		Return(io.NopCloser(strings.NewReader(body)), nil).
		Once()
}

// complete posts one completion that names chatID and returns the response
// body with the handler's error.
func (e *completionEndpoint) complete(t *testing.T, token, projectSlug string, chatID uuid.UUID, skipCapture bool) (string, error) {
	t.Helper()

	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/chat/completions",
		strings.NewReader(`{"model":"test/model","messages":[{"role":"user","content":"hello"}]}`))
	request.Header.Set(constants.ChatSessionsTokenHeader, token)
	request.Header.Set(constants.ProjectHeader, projectSlug)
	request.Header.Set("Gram-Chat-ID", chatID.String())
	if skipCapture {
		request.Header.Set("Gram-Skip-Capture", "1")
	}

	recorder := httptest.NewRecorder()
	err := e.ti.service.HandleCompletion(recorder, request)

	return recorder.Body.String(), err
}

// publishedText returns the reply text republished on a chat's turn stream.
func (e *completionEndpoint) publishedText(t *testing.T, chatID uuid.UUID) string {
	t.Helper()

	frames, err := e.stream.Replay(t.Context(), chatID, "")
	require.NoError(t, err)

	var text strings.Builder
	for _, frame := range frames {
		text.WriteString(frame.Text)
	}

	return text.String()
}

// An end user of an embed names another end user's chat in the same project.
// The completion is refused before the model is called, so nothing is stored
// on the chat and nothing reaches its turn stream.
func TestHandleCompletion_EndUserCannotWriteToAnotherEndUsersChat(t *testing.T) {
	t.Parallel()
	e := newCompletionEndpoint(t)
	ti := e.ti

	victim := seedChat(t, t.Context(), ti, "embed-key-creator", "alice", "Alice's chat")
	seedNMessages(t, t.Context(), ti, victim, 2)

	bob := e.endUserToken(t, ti.orgID, ti.projectID, ti.projectSlug, "bob")
	_, err := e.complete(t, bob, ti.projectSlug, victim, false)
	requireOopsCode(t, err, oops.CodeUnauthorized)

	e.model.AssertNotCalled(t, "GetCompletionStream", mock.Anything, mock.Anything)
	require.Empty(t, e.publishedText(t, victim))
}

// An end user's token also carries the user id of the key's creator. That id
// must not let the end user write to the creator's own dashboard chat.
func TestHandleCompletion_EndUserCannotWriteToKeyCreatorsChat(t *testing.T) {
	t.Parallel()
	e := newCompletionEndpoint(t)
	ti := e.ti

	creatorChat := seedChat(t, t.Context(), ti, "embed-key-creator", "", "Key creator's chat")
	seedNMessages(t, t.Context(), ti, creatorChat, 2)

	alice := e.endUserToken(t, ti.orgID, ti.projectID, ti.projectSlug, "alice")
	for _, skipCapture := range []bool{true, false} {
		_, err := e.complete(t, alice, ti.projectSlug, creatorChat, skipCapture)
		requireOopsCode(t, err, oops.CodeUnauthorized)
	}

	e.model.AssertNotCalled(t, "GetCompletionStream", mock.Anything, mock.Anything)
	require.Empty(t, e.publishedText(t, creatorChat))
}

// A caller in another organization names a chat it cannot see and asks for
// the turn not to be stored, which skips the chat upsert and its project
// check. The reply must still not reach the chat's turn stream, which is keyed
// by chat id alone.
func TestHandleCompletion_SkipCaptureCannotReachAnotherOrganizationsTurnStream(t *testing.T) {
	t.Parallel()
	e := newCompletionEndpoint(t)
	ti := e.ti

	victim := seedChat(t, t.Context(), ti, "victim-user", "", "Victim's chat")

	attackerOrg := "org-" + uuid.NewString()[:8]
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          attackerOrg,
		Name:        "Attacker Org",
		Slug:        attackerOrg,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)
	attackerProject, err := projectsrepo.New(ti.conn).CreateProject(t.Context(), projectsrepo.CreateProjectParams{
		Name:           "Attacker Project",
		Slug:           "attacker-" + uuid.NewString()[:8],
		OrganizationID: attackerOrg,
	})
	require.NoError(t, err)

	attacker := e.endUserToken(t, attackerOrg, attackerProject.ID, attackerProject.Slug, "mallory")
	for _, skipCapture := range []bool{true, false} {
		_, err = e.complete(t, attacker, attackerProject.Slug, victim, skipCapture)
		requireOopsCode(t, err, oops.CodeNotFound)
	}

	e.model.AssertNotCalled(t, "GetCompletionStream", mock.Anything, mock.Anything)
	require.Empty(t, e.publishedText(t, victim))
}

// The end user who owns a chat continues it, with a token minted later for
// the same user identifier, and the reply is republished for anyone watching
// the chat.
func TestHandleCompletion_OwnerContinuesChat(t *testing.T) {
	t.Parallel()
	e := newCompletionEndpoint(t)
	ti := e.ti

	own := seedChat(t, t.Context(), ti, "embed-key-creator", "alice", "Alice's chat")
	seedNMessages(t, t.Context(), ti, own, 2)

	e.modelReplies()
	refreshed := e.endUserToken(t, ti.orgID, ti.projectID, ti.projectSlug, "alice")
	body, err := e.complete(t, refreshed, ti.projectSlug, own, false)
	require.NoError(t, err)
	require.Contains(t, body, completionReply)

	e.model.AssertExpectations(t)
	require.Equal(t, completionReply, e.publishedText(t, own))
}

// The first message of a conversation carries a chat id the client generated,
// which names no chat yet.
func TestHandleCompletion_NewChatIDReachesTheModel(t *testing.T) {
	t.Parallel()
	e := newCompletionEndpoint(t)
	ti := e.ti

	e.modelReplies()
	alice := e.endUserToken(t, ti.orgID, ti.projectID, ti.projectSlug, "alice")
	body, err := e.complete(t, alice, ti.projectSlug, uuid.New(), false)
	require.NoError(t, err)
	require.Contains(t, body, completionReply)

	e.model.AssertExpectations(t)
}

// A project member with no chat grants can use /chat/completions, and could
// name a colleague's chat. Appending to it needs chat:write, as deleting it
// does.
func TestCompletionChat_MemberCannotWriteToAnotherMembersChat(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	victim := seedChat(t, initSessionCtx(t, ti), ti, "another-member", "", "their private session")

	memberCtx, _ := memberSessionCtx(t, ti)
	requireOopsCode(t, ti.service.TestingAuthorizeCompletionChat(memberCtx, victim), oops.CodeForbidden)
}

func TestCompletionChat_MemberContinuesOwnChat(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	memberCtx, userID := memberSessionCtx(t, ti)
	own := seedChat(t, memberCtx, ti, userID, "", "my own session")

	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(memberCtx, own))
}

func TestCompletionChat_ChatWriteHolderMayWriteToAnotherMembersChat(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	other := seedChat(t, ctx, ti, "another-member", "", "their session")

	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(grantOrgAdminWithChatWrite(t, ctx), other))

	readOnly := grantOrgAdminWithChatRead(t, ctx)
	requireOopsCode(t, ti.service.TestingAuthorizeCompletionChat(readOnly, other), oops.CodeForbidden)
}

func TestCompletionChat_NewChatIDIsAllowed(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	memberCtx, _ := memberSessionCtx(t, ti)

	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(memberCtx, uuid.New()))
	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(memberCtx, uuid.Nil))
}

// A chat in another project is reported as missing even to a caller who could
// write to any chat in their own project.
func TestCompletionChat_ChatInAnotherProjectIsNotFound(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	foreign := seedChatInProject(t, ti, createProjectInSameOrg(t, ti), "other project session")

	requireOopsCode(t, ti.service.TestingAuthorizeCompletionChat(initSessionCtx(t, ti), foreign), oops.CodeNotFound)
	requireOopsCode(t, ti.service.TestingAuthorizeCompletionChat(apiKeyCtx(t, ti), foreign), oops.CodeNotFound)
}

// Deleting a chat does not hand it to the rest of the project: the id still
// belongs to its owner.
func TestCompletionChat_DeletedChatKeepsItsOwner(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ownerCtx, ownerID := memberSessionCtx(t, ti)
	deleted := seedChat(t, ownerCtx, ti, ownerID, "", "deleted session")
	_, err := repo.New(ti.conn).SoftDeleteChat(t.Context(), repo.SoftDeleteChatParams{ProjectID: ti.projectID, ID: deleted})
	require.NoError(t, err)

	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(ownerCtx, deleted))

	otherCtx := memberCtxForUser(t, ti, "other-member-"+uuid.NewString())
	requireOopsCode(t, ti.service.TestingAuthorizeCompletionChat(otherCtx, deleted), oops.CodeForbidden)
}

// A project API key is a first-party credential for every chat in its
// project, as it is for reads.
func TestCompletionChat_ProjectAPIKeyWritesAnyProjectChat(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	endUserChat := seedChat(t, initSessionCtx(t, ti), ti, "", "external-user-A", "end user chat")

	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(apiKeyCtx(t, ti), endUserChat))
}

// An agent continues the session it drives without holding chat:write. Any
// other session goes to the shared gate, which this credential cannot pass: it
// carries no admitted policy.
func TestCompletionChat_AgentContinuesOnlyItsOwnSession(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	agentID := seedAgent(t, ctx, ti, authCtx.UserID, "Completion agent")
	otherAgentID := seedAgent(t, ctx, ti, authCtx.UserID, "Other agent")
	ownSession := seedAgentChat(t, ctx, ti, agentID, "agent session")
	otherSession := seedAgentChat(t, ctx, ti, otherAgentID, "other agent session")
	memberSession := seedChat(t, ctx, ti, "a-member", "", "member session")

	agentCtx := agentCredentialCtx(t, ctx, agentID, authCtx.UserID)
	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(agentCtx, ownSession))
	require.Error(t, ti.service.TestingAuthorizeCompletionChat(agentCtx, otherSession))
	require.Error(t, ti.service.TestingAuthorizeCompletionChat(agentCtx, memberSession))
}

// A support session holds every grant, chat:write included. Outside the demo
// organization it still cannot add turns to an existing transcript, as it
// cannot read one. A new chat id is not a transcript yet.
func TestCompletionChat_SupportSessionCannotWriteToExistingChat(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	existing := seedChat(t, ctx, ti, "a-member", "", "customer session")

	supportCtx := grantOrgAdminWithChatWrite(t, ctx)
	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(supportCtx, existing))

	authCtx, ok := contextvalues.GetAuthContext(supportCtx)
	require.True(t, ok)
	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = support.ActiveOrganizationID
	supportCtx = contextvalues.WithValidatedSupportSession(contextvalues.SetAuthContext(supportCtx, &support), &support)
	require.True(t, contextvalues.IsSupportSession(supportCtx))

	requireOopsCode(t, ti.service.TestingAuthorizeCompletionChat(supportCtx, existing), oops.CodeForbidden)
	require.NoError(t, ti.service.TestingAuthorizeCompletionChat(supportCtx, uuid.New()))
}
