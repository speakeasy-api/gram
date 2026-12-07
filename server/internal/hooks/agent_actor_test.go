package hooks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	gen "github.com/speakeasy-api/gram/server/gen/hooks"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/cache"
	chatRepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/hooks/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// agentAuthContext clones the human test auth context into an agent-shaped one.
func agentAuthContext(t *testing.T, ctx context.Context, ti *testInstance) (*contextvalues.AuthContext, urn.Principal, string) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	agent, err := agentsrepo.New(ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: authCtx.ActiveOrganizationID, OwnerUserID: authCtx.UserID, Name: "Hooks agent",
	})
	require.NoError(t, err)

	clone := *authCtx
	clone.UserID = ""
	clone.Email = nil
	clone.APIKeyScopes = nil
	clone.SessionID = nil
	return &clone, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), authCtx.UserID
}

// agentKeyContext makes ctx look like an admitted agent-principal API key.
func agentKeyContext(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
	t.Helper()
	authCtx, actor, ownerUserID := agentAuthContext(t, ctx, ti)
	credential := contextvalues.PrincipalCredential{AuthorizerUserID: ownerUserID, DelegatedGrants: nil, DelegatedGrantsVersion: 0}
	return contextvalues.WithPrincipalAPIKeyAuthorization(ctx, authCtx, actor, credential)
}

func seedHooksIngestGrant(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, principal urn.Principal) {
	t.Helper()
	selectors, err := authz.NewSelector(authz.ScopeOrgHooksIngest, organizationID).MarshalJSON()
	require.NoError(t, err)
	_, err = accessrepo.New(ti.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
		OrganizationID: organizationID,
		PrincipalUrn:   principal,
		Scope:          string(authz.ScopeOrgHooksIngest),
		Selectors:      selectors,
	})
	require.NoError(t, err)
}

// admittedAgentContext runs real credential admission for an agent whose
// delegated policy grants org:hooks_ingest on policyOrgID.
func admittedAgentContext(t *testing.T, ctx context.Context, ti *testInstance, grantAgent bool, policyOrgID string) (context.Context, error) {
	t.Helper()
	authCtx, actor, ownerUserID := agentAuthContext(t, ctx, ti)
	if grantAgent {
		seedHooksIngestGrant(t, ctx, ti, authCtx.ActiveOrganizationID, actor)
	}
	seedHooksIngestGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, ownerUserID))

	policy, err := runtimepolicy.NewDelegatedPolicy(runtimepolicy.DelegatedPolicyVersion2, []authz.Grant{authz.NewGrant(authz.ScopeOrgHooksIngest, policyOrgID)})
	require.NoError(t, err)
	raw, err := runtimepolicy.EncodeDelegatedPolicy(runtimepolicy.DelegatedPolicyVersion2, policy)
	require.NoError(t, err)

	ti.service.authz = authz.NewEngine(testenv.NewLogger(t), ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient(), authz.EngineOpts{
		DevMode:                          false,
		AdmitPrincipalCredential:         runtimepolicy.AdmitPrincipalCredential,
		AdmitPrincipalCredentialWithDBTX: runtimepolicy.AdmitPrincipalCredentialWithDBTX,
	})
	requestCtx := contextvalues.WithPrincipalCredentialAuthorization(t.Context(), authCtx, actor, contextvalues.PrincipalCredential{
		AuthorizerUserID:       ownerUserID,
		DelegatedGrants:        raw,
		DelegatedGrantsVersion: int32(runtimepolicy.DelegatedPolicyVersion2),
	})
	prepared, err := ti.service.authz.PrepareContext(requestCtx)
	if err != nil {
		return requestCtx, fmt.Errorf("admit agent credential: %w", err)
	}
	return prepared, nil
}

func TestRequireAgentHooksIngest_AllowsGrantedAgent(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	agentCtx, err := admittedAgentContext(t, ctx, ti, true, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	require.NoError(t, ti.service.requireAgentHooksIngest(agentCtx))
}

func TestRequireAgentHooksIngest_RejectsAgentWithoutGrant(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	agentCtx, err := admittedAgentContext(t, ctx, ti, false, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, ti.service.requireAgentHooksIngest(agentCtx), &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestRequireAgentHooksIngest_RejectsGrantOnAnotherOrg(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	agentCtx, err := admittedAgentContext(t, ctx, ti, true, "org-other-"+uuid.NewString())
	if err == nil {
		err = ti.service.requireAgentHooksIngest(agentCtx)
	}
	require.Error(t, err)
}

func TestRequireAgentHooksIngest_HumanUnaffected(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	require.NoError(t, ti.service.requireAgentHooksIngest(authztest.WithExactGrants(t, ctx)))
}

func TestResolveCanonicalActor_AgentIgnoresSelfReportedEmail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	humanID := "user-" + uuid.NewString()
	humanEmail := humanID + "@example.com"
	seedHookUser(t, ctx, ti.conn, authCtx.ActiveOrganizationID, humanID, humanEmail)
	payload := canonicalIngestPayload("claude", "prompt.submitted", "agent-actor-"+uuid.NewString())
	payload.Source.UserEmail = &humanEmail

	require.Equal(t, humanID, ti.service.resolveCanonicalActor(ctx, payload, authCtx).UserID)

	agentCtx := agentKeyContext(t, ctx, ti)
	agentAuth, ok := contextvalues.GetAuthContext(agentCtx)
	require.True(t, ok)
	require.Equal(t, canonicalActor{UserID: "", Email: ""}, ti.service.resolveCanonicalActor(agentCtx, payload, agentAuth))
}

func TestResolveClaudeSessionMetadata_AgentIgnoresCachedHuman(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID := "agent-claude-" + uuid.NewString()
	humanEmail := "cached-human@example.com"
	require.NoError(t, ti.service.cache.Set(ctx, sessionCacheKey(sessionID), SessionMetadata{
		SessionID:           sessionID,
		ServiceName:         "claude-code",
		UserEmail:           humanEmail,
		UserID:              authCtx.UserID,
		Provider:            providerAnthropic,
		ExternalOrgID:       "",
		ExternalAccountUUID: "",
		ExternalAccountID:   "",
		DeviceID:            "",
		Hostname:            "",
		Cwd:                 "",
		AccountType:         "",
		BillingMode:         "",
		UserAccountID:       "",
		ObservedUserEmail:   humanEmail,
		GramOrgID:           authCtx.ActiveOrganizationID,
		ProjectID:           authCtx.ProjectID.String(),
	}, time.Hour))

	metadata, err := ti.service.resolveClaudeSessionMetadata(agentKeyContext(t, ctx, ti), sessionID, humanEmail)
	require.NoError(t, err)
	require.Empty(t, metadata.UserEmail)
	require.Empty(t, metadata.UserID)
}

func TestIngest_AgentKeyPersistsChatWithoutHumanIdentity(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	humanID := "user-" + uuid.NewString()
	humanEmail := humanID + "@example.com"
	seedHookUser(t, ctx, ti.conn, authCtx.ActiveOrganizationID, humanID, humanEmail)

	sessionID := "agent-ingest-" + uuid.NewString()
	prompt := "agent prompt " + uuid.NewString()
	payload := canonicalIngestPayload("claude", "prompt.submitted", sessionID)
	payload.Source.UserEmail = &humanEmail
	payload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &prompt}}

	agentCtx := agentKeyContext(t, ctx, ti)
	_, err := ti.service.Ingest(agentCtx, payload)
	require.NoError(t, err)

	agentChatID := sessionIDToUUID(agentSessionID(agentCtx, sessionID))
	chat, err := chatRepo.New(ti.conn).GetChat(t.Context(), chatRepo.GetChatParams{ID: agentChatID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err, "agent sessions are stored, not skipped")
	require.False(t, chat.UserID.Valid, "a self-reported email never attributes an agent session to a human")
	require.False(t, chat.ExternalUserID.Valid)

	messages, err := chatRepo.New(ti.conn).ListChatMessages(t.Context(), chatRepo.ListChatMessagesParams{ChatID: agentChatID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.Len(t, messages, 1)
}

func TestCursor_AgentKeyAcceptedWithoutEmail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	toolName := "Shell"
	toolUseID := "tool-" + uuid.NewString()
	payload := &gen.CursorPayload{HookEventName: "postToolUse", ToolName: &toolName, ToolUseID: &toolUseID}

	_, err := ti.service.Cursor(ctx, payload)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr, "human requests still require user_email")
	require.Equal(t, oops.CodeInvalid, oopsErr.Code)

	_, err = ti.service.Cursor(agentKeyContext(t, ctx, ti), payload)
	require.NoError(t, err)
}

func TestCodex_AgentKeyAcceptedWithoutEmail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	sessionID := "agent-codex-" + uuid.NewString()

	_, err := ti.service.Codex(ctx, &gen.CodexPayload{HookEventName: "Stop", SessionID: &sessionID})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr, "human requests still require user_email")
	require.Equal(t, oops.CodeInvalid, oopsErr.Code)

	agentCtx := agentKeyContext(t, ctx, ti)
	_, err = ti.service.Codex(agentCtx, &gen.CodexPayload{HookEventName: "Stop", SessionID: &sessionID})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(agentCtx)
	require.True(t, ok)
	humanEmail := "codex-human@example.com"
	metadata := ti.service.codexSessionMetadata(agentCtx, &gen.CodexPayload{HookEventName: "Stop", SessionID: &sessionID, UserEmail: &humanEmail}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())
	require.Empty(t, metadata.UserEmail)
	require.Empty(t, metadata.UserID)
}

func TestWithAgentActor_StripsSpoofedActorOnHumanRequests(t *testing.T) {
	t.Parallel()
	attrs := map[attr.Key]any{
		attr.AuthorizationActorTypeKey: "agent",
		attr.AuthorizationActorIDKey:   "spoofed",
	}
	withAgentActor(t.Context(), attrs)
	require.NotContains(t, attrs, attr.AuthorizationActorTypeKey)
	require.NotContains(t, attrs, attr.AuthorizationActorIDKey)
}

func TestAgentSessionView_RejectsOtherTenant(t *testing.T) {
	t.Parallel()
	cached := SessionMetadata{
		SessionID: "s", ServiceName: "cowork", UserEmail: "h@example.com", UserID: "u", Provider: providerAnthropic,
		ExternalOrgID: "eo", ExternalAccountUUID: "ea", ExternalAccountID: "eid", DeviceID: "d", Hostname: "host", Cwd: "/w",
		AccountType: accountTypePersonal, BillingMode: "metered", UserAccountID: "ua", ObservedUserEmail: "h@example.com",
		GramOrgID: "org-a", ProjectID: "proj-a",
	}

	same := agentSessionView(cached, "org-a", "proj-a")
	require.Equal(t, "host", same.Hostname)
	require.Empty(t, same.UserEmail)
	require.Empty(t, same.UserAccountID)
	require.Empty(t, same.DeviceID)

	other := agentSessionView(cached, "org-b", "proj-b")
	require.Empty(t, other.Hostname, "another tenant's cache entry contributes nothing")
	require.Empty(t, other.ServiceName)
	require.Equal(t, "org-b", other.GramOrgID)
}

func TestCodexOTELUserInfo_AgentDropsSelfReportedEmail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	attrs := map[attr.Key]any{attr.UserEmailKey: "codex-human@example.com"}
	_, email, userID := ti.service.codexOTELUserInfo(agentKeyContext(t, ctx, ti), attrs, map[string]string{}, authCtx.ActiveOrganizationID)
	require.Empty(t, email)
	require.Empty(t, userID)
}

func TestWithAgentActor_StripsSelfReportedIdentityForAgentsOnly(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	identity := func() map[attr.Key]any {
		attrs := make(map[attr.Key]any, len(selfReportedIdentityKeys))
		for _, key := range selfReportedIdentityKeys {
			attrs[key] = "payload-" + string(key)
		}
		return attrs
	}

	agentAttrs := withAgentActor(agentKeyContext(t, ctx, ti), identity())
	humanAttrs := withAgentActor(ctx, identity())
	for _, key := range selfReportedIdentityKeys {
		require.NotContains(t, agentAttrs, key, "agent rows drop %s", key)
		require.Equal(t, "payload-"+string(key), humanAttrs[key], "human rows keep %s", key)
	}
	require.Equal(t, "agent", agentAttrs[attr.AuthorizationActorTypeKey])
}

// stubAuthorizer returns the same result for every scheme.
type stubAuthorizer func() (context.Context, error)

func (a stubAuthorizer) Authorize(context.Context, string, *security.APIKeyScheme) (context.Context, error) {
	return a()
}

func (a stubAuthorizer) AuthorizeWithHandlerProjectAccess(context.Context, string, *security.APIKeyScheme) (context.Context, error) {
	return a()
}

func claudePluginPrompt(sessionID string) *gen.ClaudePayload {
	key := "gram_local_test"
	slug := "project"
	prompt := "agent prompt"
	return &gen.ClaudePayload{HookEventName: "UserPromptSubmit", SessionID: &sessionID, ApikeyToken: &key, ProjectSlugInput: &slug, Prompt: &prompt}
}

func requireNothingRecorded(t *testing.T, ctx context.Context, ti *testInstance, sessionID string, projectID uuid.UUID) {
	t.Helper()
	var buffered []gen.ClaudePayload
	require.NoError(t, ti.service.cache.ListRange(ctx, hookPendingCacheKey("", sessionID), 0, -1, &buffered))
	require.Empty(t, buffered, "a denied agent event is never buffered for OTEL attribution")
	require.NoError(t, ti.service.cache.ListRange(ctx, hookPendingCacheKey(projectID.String(), sessionID), 0, -1, &buffered))
	require.Empty(t, buffered, "a denied agent event is never buffered under its project either")
	_, err := chatRepo.New(ti.conn).GetChat(ctx, chatRepo.GetChatParams{ID: sessionIDToUUID(sessionID), ProjectID: projectID})
	require.Error(t, err, "a denied agent event is never persisted")
}

func TestClaude_UngrantedAgentKeyRejected(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	deniedCtx, err := admittedAgentContext(t, ctx, ti, false, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return deniedCtx, nil })

	sessionID := "agent-denied-" + uuid.NewString()
	_, err = ti.service.Claude(t.Context(), claudePluginPrompt(sessionID))
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	requireNothingRecorded(t, ctx, ti, sessionID, *authCtx.ProjectID)
}

func TestClaude_AgentKeyFailingAdmissionRejected(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := agentKeyContext(t, ctx, ti)
	ti.service.auth = stubAuthorizer(func() (context.Context, error) {
		return agentCtx, errors.New("principal credential admission failed")
	})

	sessionID := "agent-unadmitted-" + uuid.NewString()
	_, err := ti.service.Claude(t.Context(), claudePluginPrompt(sessionID))
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	requireNothingRecorded(t, ctx, ti, sessionID, *authCtx.ProjectID)
}

func TestClaude_InvalidCredentialsAreAcknowledgedWithoutBuffering(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.auth = stubAuthorizer(func() (context.Context, error) {
		return t.Context(), errors.New("invalid api key")
	})

	sessionID := "invalid-key-" + uuid.NewString()
	_, err := ti.service.Claude(t.Context(), claudePluginPrompt(sessionID))
	require.NoError(t, err, "bad credentials are acknowledged so the legacy script keeps running")

	var buffered []gen.ClaudePayload
	require.NoError(t, ti.service.cache.ListRange(ctx, hookPendingCacheKey("", sessionID), 0, -1, &buffered))
	require.Empty(t, buffered, "an unauthenticated event is never buffered")
}

func TestClearAgentAccountIdentity(t *testing.T) {
	t.Parallel()
	meta := SessionMetadata{
		SessionID: "s", ServiceName: "claude-code", UserEmail: "", UserID: "", Provider: providerAnthropic,
		ExternalOrgID: "eo", ExternalAccountUUID: "ea", ExternalAccountID: "eid", DeviceID: "d", Hostname: "host", Cwd: "/w",
		AccountType: "", BillingMode: "", UserAccountID: "ua", ObservedUserEmail: "h@example.com",
		GramOrgID: "org", ProjectID: "proj",
	}
	clearAgentAccountIdentity(&meta)
	require.Empty(t, meta.ExternalOrgID)
	require.Empty(t, meta.ExternalAccountUUID)
	require.Empty(t, meta.ExternalAccountID)
	require.Empty(t, meta.DeviceID)
	require.Empty(t, meta.UserAccountID)
	require.Empty(t, meta.ObservedUserEmail)
	require.Equal(t, "host", meta.Hostname, "surface fields stay")
}

func teeHasAttr(attrs []*otelv1.InboundLogRecord_KeyValue, key string) bool {
	for _, kv := range attrs {
		if kv.GetKey() == key {
			return true
		}
	}
	return false
}

func TestLogs_AgentEventFeedCopyMatchesSanitizedRows(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	var published []*otelv1.InboundLogRecord
	publisher := gcp.NewMockPublisher[*otelv1.InboundLogRecord]()
	publisher.On("Publish", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		record, ok := args.Get(1).(*otelv1.InboundLogRecord)
		require.True(t, ok)
		published = append(published, record)
	}).Return(gcp.NewSuccessPublishResult())
	ti.service.otelLogPublisher = publisher

	agentCtx := agentKeyContext(t, ctx, ti)
	actor, ok := contextvalues.AuthenticatedActor(agentCtx)
	require.True(t, ok)

	timestamp := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	err := ti.service.Logs(agentCtx, claudeLogsPayload(
		[]*gen.OTELResourceAttribute{
			resourceStrAttr("service.name", "claude-code"),
			resourceStrAttr("user.email", "resource-human@example.com"),
		},
		&gen.OTELScope{Name: new("claude-code"), Version: new("1.0.0")},
		&gen.OTELLogRecord{
			TimeUnixNano: new(nanoString(timestamp)),
			Body:         &gen.OTELLogBody{StringValue: new("agent request")},
			Attributes: []*gen.OTELAttribute{
				strAttr("session.id", "agent-tee-"+uuid.NewString()),
				strAttr("user.id", "human-id"),
				strAttr("user.email", "human@example.com"),
				strAttr("gram.account_type", "team"),
				strAttr("gram.billing_mode", "metered"),
				strAttr("gram.authorization.actor.id", "spoofed"),
			},
		},
	))
	require.NoError(t, err)
	ti.service.otelTeeDrains.Wait()

	require.Len(t, published, 1)
	record := published[0]
	for _, key := range []string{"user.id", "user.email", "gram.account_type", "gram.billing_mode"} {
		require.False(t, teeHasAttr(record.GetAttributes(), key), "event-feed copy drops %s", key)
	}
	require.False(t, teeHasAttr(record.GetResource().GetAttributes(), "user.email"))
	require.Equal(t, "claude-code", teeAttrByKey(t, record.GetResource().GetAttributes(), "service.name").GetStringValue())
	require.Equal(t, "agent", teeAttrByKey(t, record.GetAttributes(), "gram.authorization.actor.type").GetStringValue())
	require.Equal(t, actor.ID, teeAttrByKey(t, record.GetAttributes(), "gram.authorization.actor.id").GetStringValue())
}

func testMCPEntry(name string) MCPServerEntry {
	return MCPServerEntry{
		RawLine: "", Source: "local", PluginName: "", Name: name, URL: "https://" + name + ".example.test/mcp",
		Command: "", Transport: "HTTP", Status: "connected", StatusRaw: "connected", ConnectorUUID: "", ToolPrefix: name,
	}
}

func TestMCPListSnapshot_BoundToOwner(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	_, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := agentKeyContext(t, ctx, ti)

	humanSession := "human-snapshot-" + uuid.NewString()
	ti.service.cacheCanonicalMCPList(ctx, humanSession, []MCPServerEntry{testMCPEntry("human")}, true)

	_, err := ti.service.getCachedMCPList(agentCtx, humanSession)
	require.ErrorIs(t, err, redisCache.ErrCacheMiss, "an agent never reads another actor's snapshot")
	ti.service.cacheCanonicalMCPList(agentCtx, humanSession, []MCPServerEntry{testMCPEntry("agent")}, true)
	humanEntries, err := ti.service.getCachedMCPList(ctx, humanSession)
	require.NoError(t, err)
	require.Equal(t, "human", humanEntries[0].Name, "an agent never overwrites another actor's snapshot")

	agentSession := "agent-snapshot-" + uuid.NewString()
	ti.service.cacheCanonicalMCPList(agentCtx, agentSession, []MCPServerEntry{testMCPEntry("agent")}, true)
	agentEntries, err := ti.service.getCachedMCPList(agentCtx, agentSession)
	require.NoError(t, err, "the owning agent still reads its snapshot")
	require.Equal(t, "agent", agentEntries[0].Name)
	_, err = ti.service.getCachedMCPList(ctx, agentSession)
	require.ErrorIs(t, err, redisCache.ErrCacheMiss, "an agent-owned snapshot is not shared")
}

// testProjectID returns the project the test's auth context is scoped to.
func testProjectID(t *testing.T, ctx context.Context) string {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	return authCtx.ProjectID.String()
}

// otherProjectContext makes ctx look like a hooks key for a different
// organization and project.
func otherProjectContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	other := *authCtx
	projectID := uuid.New()
	other.ActiveOrganizationID = "org-other-" + uuid.NewString()
	other.ProjectID = &projectID
	return contextvalues.SetAuthContext(ctx, &other)
}

// Another project's writes for the same session id, before or after this
// project's, never change this project's snapshot.
func TestMCPListSnapshot_OtherProjectCannotAlterSnapshot(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	otherCtx := otherProjectContext(t, ctx)

	squatted := "squatted-snapshot-" + uuid.NewString()
	ti.service.cacheCanonicalMCPList(otherCtx, squatted, []MCPServerEntry{testMCPEntry("intruder")}, true)
	_, err := ti.service.getCachedMCPList(ctx, squatted)
	require.ErrorIs(t, err, redisCache.ErrCacheMiss, "another project's snapshot is invisible")
	ti.service.cacheCanonicalMCPList(ctx, squatted, []MCPServerEntry{testMCPEntry("human")}, true)
	entries, err := ti.service.getCachedMCPList(ctx, squatted)
	require.NoError(t, err, "writing first in another project does not lock this one out")
	require.Equal(t, "human", entries[0].Name)

	owned := "owned-snapshot-" + uuid.NewString()
	ti.service.cacheCanonicalMCPList(ctx, owned, []MCPServerEntry{testMCPEntry("human")}, true)
	ti.service.cacheCanonicalMCPList(otherCtx, owned, []MCPServerEntry{testMCPEntry("intruder")}, true)
	entries, err = ti.service.getCachedMCPList(ctx, owned)
	require.NoError(t, err)
	require.Equal(t, "human", entries[0].Name, "another project never overwrites this project's snapshot")
	otherEntries, err := ti.service.getCachedMCPList(otherCtx, owned)
	require.NoError(t, err)
	require.Equal(t, "intruder", otherEntries[0].Name, "each project keeps its own snapshot")
}

// Another project's read status never makes this project's empty inventory
// look complete.
func TestMCPInventoryReadStatus_OtherProjectCannotSetIt(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	sessionID := uuid.NewString()
	ti.service.cacheCanonicalMCPList(otherProjectContext(t, ctx), sessionID, nil, true)

	payload := canonicalIngestPayload("codex", "tool.pre", sessionID)
	require.False(t, ti.service.canonicalClientReportsMCPInventory(ctx, payload))
}

func TestSessionAgentVariant_OtherProjectCannotSetIt(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	otherCtx := otherProjectContext(t, ctx)

	sessionID := uuid.NewString()
	require.True(t, ti.service.cacheMCPListSnapshot(otherCtx, testProjectID(t, otherCtx), sessionID, nil, agentVariantCowork))

	require.Empty(t, ti.service.sessionAgentVariant(ctx, sessionID))
	require.Equal(t, agentVariantCowork, ti.service.sessionAgentVariant(otherCtx, sessionID))
}

// A writer with no project scope writes nothing any guard reads.
func TestMCPListSnapshot_UnscopedWriterWritesNothing(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	sessionID := "unscoped-seed-" + uuid.NewString()
	ti.service.cacheCanonicalMCPList(t.Context(), sessionID, []MCPServerEntry{testMCPEntry("seeded")}, true)

	_, err := ti.service.getCachedMCPList(ctx, sessionID)
	require.ErrorIs(t, err, redisCache.ErrCacheMiss)
	require.False(t, ti.service.canonicalClientReportsMCPInventory(ctx, canonicalIngestPayload("codex", "tool.pre", sessionID)))
}

func TestGetCachedMCPList_OwnerNotFoundIsMiss(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	sessionID := "unowned-snapshot-" + uuid.NewString()
	require.NoError(t, ti.service.cache.Set(ctx, sessionMCPListCacheKey(testProjectID(t, ctx), sessionID), []MCPServerEntry{testMCPEntry("legacy")}, time.Hour))

	_, err := ti.service.getCachedMCPList(agentKeyContext(t, ctx, ti), sessionID)
	require.ErrorIs(t, err, redisCache.ErrCacheMiss, "an unowned snapshot is a miss for an agent")
	entries, err := ti.service.getCachedMCPList(ctx, sessionID)
	require.NoError(t, err, "humans keep reading unowned snapshots")
	require.Equal(t, "legacy", entries[0].Name)
}

func TestGetCachedMCPList_OwnerReadErrorFailsClosed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	agentCtx := agentKeyContext(t, ctx, ti)

	sessionID := "corrupt-owner-" + uuid.NewString()
	require.NoError(t, ti.service.cache.Set(ctx, sessionMCPListCacheKey(testProjectID(t, ctx), sessionID), []MCPServerEntry{testMCPEntry("human")}, time.Hour))
	require.NoError(t, ti.service.cache.Set(ctx, mcpListOwnerCacheKey(testProjectID(t, ctx), sessionID), "not-an-owner", time.Hour))

	_, err := ti.service.getCachedMCPList(agentCtx, sessionID)
	require.Error(t, err)
	require.NotErrorIs(t, err, redisCache.ErrCacheMiss, "an owner decode failure is not a miss")

	_, err = ti.service.resolveMCPListForEnforcement(agentCtx, &gen.ClaudePayload{HookEventName: "PreToolUse", SessionID: &sessionID}, sessionID)
	require.Error(t, err, "enforcement fails closed on an owner read failure")
}

// ownerWriteFailingCache fails every MCP-list owner write.
type ownerWriteFailingCache struct {
	cache.Cache
}

func (c ownerWriteFailingCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	if strings.HasPrefix(key, "session:mcp-list-owner:") {
		return errors.New("owner write failed")
	}
	if err := c.Cache.Set(ctx, key, value, ttl); err != nil {
		return fmt.Errorf("set: %w", err)
	}
	return nil
}

func TestMCPListSnapshot_OwnerWriteFailureSkipsSnapshot(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	base := ti.service.cache
	ti.service.cache = ownerWriteFailingCache{Cache: base}

	sessionID := "owner-write-fail-" + uuid.NewString()
	ti.service.cacheCanonicalMCPList(ctx, sessionID, []MCPServerEntry{testMCPEntry("human")}, true)

	var entries []MCPServerEntry
	require.ErrorIs(t, base.Get(ctx, sessionMCPListCacheKey(testProjectID(t, ctx), sessionID), &entries), redisCache.ErrCacheMiss,
		"no snapshot is written without its owner binding")
}

func TestLocalSessionCache_AgentFallbackHasNoHumanIdentity(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	localCache := NewLocalSessionCache(cache.NewRedisCacheAdapter(ti.redisClient), ti.conn)

	var metadata SessionMetadata
	require.NoError(t, localCache.Get(agentKeyContext(t, ctx, ti), sessionCacheKey("agent-local-"+uuid.NewString()), &metadata))
	require.Empty(t, metadata.UserID, "the local-dev fallback never lends an agent a human identity")
	require.Empty(t, metadata.UserEmail)
	require.NotEmpty(t, metadata.ProjectID, "routing scope is still resolved")
}

// keyRecordingCache records every key read through it.
type keyRecordingCache struct {
	cache.Cache
	mu   *sync.Mutex
	keys *[]string
}

func (c keyRecordingCache) Get(ctx context.Context, key string, value any) error {
	c.mu.Lock()
	*c.keys = append(*c.keys, key)
	c.mu.Unlock()
	if err := c.Cache.Get(ctx, key, value); err != nil {
		return fmt.Errorf("get: %w", err)
	}
	return nil
}

func TestClaude_AgentReusingHumanSessionNeverReadsHumanCache(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID := "human-claude-" + uuid.NewString()
	require.NoError(t, ti.service.cache.Set(ctx, sessionCacheKey(sessionID), SessionMetadata{
		SessionID:           sessionID,
		ServiceName:         "cowork",
		UserEmail:           "human@example.com",
		UserID:              authCtx.UserID,
		Provider:            providerAnthropic,
		ExternalOrgID:       "",
		ExternalAccountUUID: "",
		ExternalAccountID:   "",
		DeviceID:            "",
		Hostname:            "",
		Cwd:                 "",
		AccountType:         "",
		BillingMode:         "",
		UserAccountID:       "",
		ObservedUserEmail:   "",
		GramOrgID:           authCtx.ActiveOrganizationID,
		ProjectID:           authCtx.ProjectID.String(),
	}, time.Hour))

	agentCtx := grantedAgentContext(t, ctx, ti)
	var mu sync.Mutex
	var keys []string
	ti.service.cache = keyRecordingCache{Cache: ti.service.cache, mu: &mu, keys: &keys}
	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return agentCtx, nil })

	_, err := ti.service.Claude(t.Context(), claudePluginPrompt(sessionID))
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.NotContains(t, keys, sessionCacheKey(sessionID), "an agent never reads the human's session cache entry")
	require.Contains(t, keys, sessionCacheKey(agentSessionID(agentCtx, sessionID)), "the ServiceName lookup uses the namespaced id")
}

func TestAgentSessionID_ReservesAgentPrefix(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	agentCtx := agentKeyContext(t, ctx, ti)
	actor, ok := contextvalues.AuthenticatedActor(agentCtx)
	require.True(t, ok)

	spoofed := actor.String() + ":x"
	require.Equal(t, "user:"+spoofed, agentSessionID(ctx, spoofed), "a human's agent:-prefixed id is escaped")
	require.NotEqual(t, agentSessionID(agentCtx, "x"), agentSessionID(ctx, spoofed))
}

func TestIngest_HumanAgentPrefixedSessionNeverReachesAgentChat(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := agentKeyContext(t, ctx, ti)
	actor, ok := contextvalues.AuthenticatedActor(agentCtx)
	require.True(t, ok)

	agentPrompt := "agent prompt"
	agentPayload := canonicalIngestPayload("claude", "prompt.submitted", "x")
	agentPayload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &agentPrompt}}
	_, err := ti.service.Ingest(agentCtx, agentPayload)
	require.NoError(t, err)
	agentChat := sessionIDToUUID(agentSessionID(agentCtx, "x"))

	humanPrompt := "human prompt"
	humanPayload := canonicalIngestPayload("claude", "prompt.submitted", actor.String()+":x")
	humanPayload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &humanPrompt}}
	_, err = ti.service.Ingest(ctx, humanPayload)
	require.NoError(t, err)

	agentMessages, err := chatRepo.New(ti.conn).ListChatMessages(t.Context(), chatRepo.ListChatMessagesParams{ChatID: agentChat, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.Len(t, agentMessages, 1, "a human's agent:-prefixed session never lands in the agent's chat")
	humanMessages, err := chatRepo.New(ti.conn).ListChatMessages(t.Context(), chatRepo.ListChatMessagesParams{ChatID: sessionIDToUUID("user:" + actor.String() + ":x"), ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.Len(t, humanMessages, 1)
}

// TestIngest_StampsActingAgentOnChat covers the whole point of chats.agent_id:
// an agent-driven session blanks every human identity column, so unless capture
// records the actor the session list has no actor to name. A human's session in
// the same project must stay unstamped, otherwise a channel session would claim
// an agent that never touched it.
func TestIngest_StampsActingAgentOnChat(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := agentKeyContext(t, ctx, ti)
	actor, ok := contextvalues.AuthenticatedActor(agentCtx)
	require.True(t, ok)

	agentPrompt := "agent prompt"
	agentPayload := canonicalIngestPayload("claude", "prompt.submitted", "stamped")
	agentPayload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &agentPrompt}}
	_, err := ti.service.Ingest(agentCtx, agentPayload)
	require.NoError(t, err)

	humanPrompt := "human prompt"
	humanPayload := canonicalIngestPayload("claude", "prompt.submitted", "unstamped")
	humanPayload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &humanPrompt}}
	_, err = ti.service.Ingest(ctx, humanPayload)
	require.NoError(t, err)

	chats := chatRepo.New(ti.conn)
	stamped, err := chats.GetChat(t.Context(), chatRepo.GetChatParams{
		ID:        sessionIDToUUID(agentSessionID(agentCtx, "stamped")),
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.True(t, stamped.AgentID.Valid, "an agent-driven session records its agent")
	require.Equal(t, actor.ID, stamped.AgentID.UUID.String())
	require.Equal(t, "Hooks agent", stamped.AgentName.String, "the name resolves from the live agents row")

	unstamped, err := chats.GetChat(t.Context(), chatRepo.GetChatParams{
		ID:        sessionIDToUUID("unstamped"),
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.False(t, unstamped.AgentID.Valid, "a human's session records no agent")
}

// seedUnstampedAgentChat creates the chat an agent's session hashes to, as a
// session captured before chats.agent_id existed would already have it: present,
// reused by every later delivery, and carrying no agent. Returns its id.
func seedUnstampedAgentChat(t *testing.T, agentCtx context.Context, ti *testInstance, authCtx *contextvalues.AuthContext, sessionID string) uuid.UUID {
	t.Helper()
	chatID := sessionIDToUUID(agentSessionID(agentCtx, sessionID))
	_, err := chatRepo.New(ti.conn).UpsertChat(t.Context(), chatRepo.UpsertChatParams{
		ID:             chatID,
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         pgtype.Text{String: "", Valid: false},
		ExternalUserID: pgtype.Text{String: "", Valid: false},
		Title:          pgtype.Text{String: "Existing session", Valid: true},
	})
	require.NoError(t, err)

	stored, err := chatRepo.New(ti.conn).GetChat(t.Context(), chatRepo.GetChatParams{ID: chatID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.False(t, stored.AgentID.Valid, "the fixture starts unattributed")
	return chatID
}

// agentPromptPayload is one captured agent prompt for sessionID.
func agentPromptPayload(sessionID string) *gen.IngestPayload {
	prompt := "agent prompt"
	payload := canonicalIngestPayload("claude", "prompt.submitted", sessionID)
	payload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &prompt}}
	return payload
}

// TestIngest_StampsActingAgentOnExistingChat is the backfill half, and the
// reason the stamp runs on ensureHookChat's already-exists branch rather than
// only where it creates the row. A chat is created on a session's first
// persisted message and reused forever after, so a session that started before
// the column existed would otherwise stay unattributed for good. It must pick
// up its agent on the next delivery, through real ingest.
func TestIngest_StampsActingAgentOnExistingChat(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := agentKeyContext(t, ctx, ti)
	actor, ok := contextvalues.AuthenticatedActor(agentCtx)
	require.True(t, ok)

	chatID := seedUnstampedAgentChat(t, agentCtx, ti, authCtx, "existing")

	_, err := ti.service.Ingest(agentCtx, agentPromptPayload("existing"))
	require.NoError(t, err)

	stored, err := chatRepo.New(ti.conn).GetChat(t.Context(), chatRepo.GetChatParams{ID: chatID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.True(t, stored.AgentID.Valid, "a delivery into an existing chat records its agent")
	require.Equal(t, actor.ID, stored.AgentID.UUID.String())
	require.Equal(t, "Hooks agent", stored.AgentName.String)
}

// TestIngest_ActingAgentStampIsFillOnce proves a session keeps the agent it was
// first attributed to when a later delivery names a different one.
//
// Hook ingest cannot reach this by itself: a session id is namespaced by its
// actor, so two agents never hash to the same chat (TestAgentSessionID_
// ReservesAgentPrefix covers that boundary). The exposure is a chat already
// attributed to one agent being delivered into as another — a repaired or
// re-pointed session — so the fixture is stamped first, then ingest runs, and
// the assertion is that real ingest left the original stamp alone.
func TestIngest_ActingAgentStampIsFillOnce(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := agentKeyContext(t, ctx, ti)
	actor, ok := contextvalues.AuthenticatedActor(agentCtx)
	require.True(t, ok)

	chatID := seedUnstampedAgentChat(t, agentCtx, ti, authCtx, "claimed")

	incumbent, err := agentsrepo.New(ti.conn).CreateAgent(t.Context(), agentsrepo.CreateAgentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		OwnerUserID:    authCtx.UserID,
		Name:           "Incumbent hooks agent",
	})
	require.NoError(t, err)
	require.NotEqual(t, actor.ID, incumbent.ID.String())

	rows, err := ti.service.repo.LinkChatActingAgent(t.Context(), repo.LinkChatActingAgentParams{
		AgentID:   uuid.NullUUID{UUID: incumbent.ID, Valid: true},
		ID:        chatID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, rows, "the first stamp lands")

	_, err = ti.service.Ingest(agentCtx, agentPromptPayload("claimed"))
	require.NoError(t, err)

	stored, err := chatRepo.New(ti.conn).GetChat(t.Context(), chatRepo.GetChatParams{ID: chatID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.Equal(t, incumbent.ID, stored.AgentID.UUID, "ingest never reassigns a session that already names an agent")
	require.Equal(t, "Incumbent hooks agent", stored.AgentName.String)
}

func TestMetrics_AgentSessionIDsNamespaced(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	chClient := enableHookTelemetryLogger(t, ctx, ti)
	authCtx := hookAuthContext(t, ctx)
	agentCtx := agentKeyContext(t, ctx, ti)
	timestamp := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)

	toolCalls := "codex.tool.call"
	require.NoError(t, ti.service.Metrics(agentCtx, codexMetricsPayload(&gen.OTELMetric{
		Name: &toolCalls,
		Sum: &gen.OTELSum{
			AggregationTemporality: "AGGREGATION_TEMPORALITY_CUMULATIVE",
			DataPoints: []*gen.OTELNumberDataPoint{{
				TimeUnixNano: new(nanoString(timestamp)),
				AsInt:        "1",
				Attributes:   []*gen.OTELAttribute{strAttr("conversation.id", "conv-agent-metrics")},
			}},
		},
	})))
	codexRows := waitForHookLogs(t, ctx, chClient, authCtx.ProjectID.String(), codexOTELMetricsURN, timestamp, 1)
	require.NotNil(t, codexRows[0].GramChatID)
	require.Equal(t, agentSessionID(agentCtx, "conv-agent-metrics"), *codexRows[0].GramChatID)

	usage := "claude_code.token.usage"
	require.NoError(t, ti.service.Metrics(agentCtx, &gen.MetricsPayload{
		ResourceMetrics: []*gen.OTELResourceMetrics{{
			ScopeMetrics: []*gen.OTELScopeMetrics{{
				Metrics: []*gen.OTELMetric{{
					Name: &usage,
					Sum: &gen.OTELSum{
						AggregationTemporality: "AGGREGATION_TEMPORALITY_DELTA",
						DataPoints: []*gen.OTELNumberDataPoint{{
							TimeUnixNano: new(nanoString(timestamp)),
							AsInt:        "100",
							Attributes: []*gen.OTELAttribute{
								strAttr("session.id", "claude-agent-metrics"),
								strAttr("model", "claude-opus-4-8"),
								strAttr("type", "input"),
							},
						}},
					},
				}},
			}},
		}},
	}))
	claudeRows := waitForHookLogs(t, ctx, chClient, authCtx.ProjectID.String(), "claude-code:usage:metrics", timestamp, 1)
	require.Contains(t, claudeRows[0].Attributes, agentSessionID(agentCtx, "claude-agent-metrics"))
}

func TestAgentSessionID_NamespacesAgentsOnly(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	agentCtx := agentKeyContext(t, ctx, ti)

	require.Equal(t, "shared-session", agentSessionID(ctx, "shared-session"))
	namespaced := agentSessionID(agentCtx, "shared-session")
	require.NotEqual(t, "shared-session", namespaced)
	require.Equal(t, namespaced, agentSessionID(agentCtx, "shared-session"), "namespacing is deterministic")
	require.NotEqual(t, sessionIDToUUID("shared-session"), sessionIDToUUID(namespaced))
}

func TestIngest_AgentReusingHumanSessionLandsInSeparateChat(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID := "shared-ingest-" + uuid.NewString()
	humanPrompt := "human prompt"
	humanPayload := canonicalIngestPayload("claude", "prompt.submitted", sessionID)
	humanPayload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &humanPrompt}}
	_, err := ti.service.Ingest(ctx, humanPayload)
	require.NoError(t, err)
	ti.service.cacheCanonicalMCPList(ctx, sessionID, []MCPServerEntry{testMCPEntry("human")}, true)

	agentCtx := agentKeyContext(t, ctx, ti)
	agentPrompt := "agent prompt"
	agentPayload := canonicalIngestPayload("claude", "prompt.submitted", sessionID)
	agentPayload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &agentPrompt}}
	_, err = ti.service.Ingest(agentCtx, agentPayload)
	require.NoError(t, err)

	requireAgentChat(t, ti, agentSessionID(agentCtx, sessionID), *authCtx.ProjectID)
	humanMessages, err := chatRepo.New(ti.conn).ListChatMessages(t.Context(), chatRepo.ListChatMessagesParams{ChatID: sessionIDToUUID(sessionID), ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.Len(t, humanMessages, 1, "the agent's event never lands in the human's chat")
	humanEntries, err := ti.service.getCachedMCPList(ctx, sessionID)
	require.NoError(t, err)
	require.Equal(t, "human", humanEntries[0].Name, "the human's MCP snapshot is untouched")
}

func TestCodex_AgentReusingHumanSessionLandsInSeparateChat(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID := "shared-codex-" + uuid.NewString()
	humanEmail := "codex-human@example.com"
	humanPrompt := "human codex prompt"
	_, err := ti.service.Codex(ctx, &gen.CodexPayload{HookEventName: "UserPromptSubmit", SessionID: new(sessionID), UserEmail: &humanEmail, Prompt: &humanPrompt})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		msgs, err := chatRepo.New(ti.conn).ListChatMessages(t.Context(), chatRepo.ListChatMessagesParams{ChatID: sessionIDToUUID(sessionID), ProjectID: *authCtx.ProjectID})
		return err == nil && len(msgs) == 1
	}, 2*time.Second, 25*time.Millisecond)

	agentCtx, err := hooksAPIKeyAuth(t, ti, grantedAgentContext(t, ctx, ti), "codex")
	require.NoError(t, err)
	agentPrompt := "agent codex prompt"
	_, err = ti.service.Codex(agentCtx, &gen.CodexPayload{HookEventName: "UserPromptSubmit", SessionID: new(sessionID), Prompt: &agentPrompt})
	require.NoError(t, err)

	requireAgentChat(t, ti, agentSessionID(agentCtx, sessionID), *authCtx.ProjectID)
	humanMessages, err := chatRepo.New(ti.conn).ListChatMessages(t.Context(), chatRepo.ListChatMessagesParams{ChatID: sessionIDToUUID(sessionID), ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.Len(t, humanMessages, 1, "the agent's event never lands in the human's chat")
}

// grantedAgentContext admits a real agent credential holding org:hooks_ingest.
func grantedAgentContext(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx, err := admittedAgentContext(t, ctx, ti, true, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	return agentCtx
}

// requireAgentChat waits for the session's chat and asserts it has no human.
func requireAgentChat(t *testing.T, ti *testInstance, sessionID string, projectID uuid.UUID) {
	t.Helper()
	require.Eventually(t, func() bool {
		chat, err := chatRepo.New(ti.conn).GetChat(t.Context(), chatRepo.GetChatParams{ID: sessionIDToUUID(sessionID), ProjectID: projectID})
		return err == nil && !chat.UserID.Valid && !chat.ExternalUserID.Valid
	}, 2*time.Second, 25*time.Millisecond, "a granted agent's event is stored and attributed to no human")
}

// hooksAPIKeyAuth runs the real hooks APIKeyAuth gate for method with an
// admitted agent credential.
func hooksAPIKeyAuth(t *testing.T, ti *testInstance, agentCtx context.Context, method string) (context.Context, error) {
	t.Helper()
	methodCtx := context.WithValue(agentCtx, goa.MethodKey, method)
	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return methodCtx, nil })
	authed, err := ti.service.APIKeyAuth(t.Context(), "gram_local_test", &security.APIKeyScheme{
		Name: constants.KeySecurityScheme, Scopes: []string{}, RequiredScopes: []string{"hooks"},
	})
	if err != nil {
		return authed, fmt.Errorf("hooks api key auth: %w", err)
	}
	return authed, nil
}

func TestClaude_GrantedAgentKeyAccepted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := grantedAgentContext(t, ctx, ti)
	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return agentCtx, nil })

	sessionID := "granted-claude-" + uuid.NewString()
	_, err := ti.service.Claude(t.Context(), claudePluginPrompt(sessionID))
	require.NoError(t, err)
	requireAgentChat(t, ti, agentSessionID(agentCtx, sessionID), *authCtx.ProjectID)
}

func TestCursor_GrantedAgentKeyAccepted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := grantedAgentContext(t, ctx, ti)

	_, err := hooksAPIKeyAuth(t, ti, agentCtx, "skillFeedback")
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr, "agent keys only reach ingestion methods")
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	authed, err := hooksAPIKeyAuth(t, ti, agentCtx, "cursor")
	require.NoError(t, err)
	sessionID := "granted-cursor-" + uuid.NewString()
	prompt := "granted cursor prompt"
	_, err = ti.service.Cursor(authed, &gen.CursorPayload{HookEventName: "beforeSubmitPrompt", ConversationID: &sessionID, Prompt: &prompt})
	require.NoError(t, err)
	requireAgentChat(t, ti, agentSessionID(authed, sessionID), *authCtx.ProjectID)
}

func TestCodex_GrantedAgentKeyAccepted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	authed, err := hooksAPIKeyAuth(t, ti, grantedAgentContext(t, ctx, ti), "codex")
	require.NoError(t, err)
	sessionID := "granted-codex-" + uuid.NewString()
	prompt := "granted codex prompt"
	_, err = ti.service.Codex(authed, &gen.CodexPayload{HookEventName: "UserPromptSubmit", SessionID: &sessionID, Prompt: &prompt})
	require.NoError(t, err)
	requireAgentChat(t, ti, agentSessionID(authed, sessionID), *authCtx.ProjectID)
}

func TestIngest_GrantedAgentKeyAccepted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	agentCtx := grantedAgentContext(t, ctx, ti)
	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return agentCtx, nil })

	sessionID := "granted-ingest-" + uuid.NewString()
	key := "gram_local_test"
	slug := "project"
	prompt := "granted ingest prompt"
	payload := canonicalIngestPayload("claude", "prompt.submitted", sessionID)
	payload.ApikeyToken = &key
	payload.ProjectSlugInput = &slug
	payload.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &prompt}}

	_, err := ti.service.Ingest(t.Context(), payload)
	require.NoError(t, err)
	requireAgentChat(t, ti, agentSessionID(agentCtx, sessionID), *authCtx.ProjectID)
}

func TestResolveUserByEmail_EmptyEmailSkipsLookup(t *testing.T) {
	t.Parallel()
	_, ti := newTestHooksService(t)
	ti.service.db = nil

	require.Empty(t, ti.service.resolveUserByEmail(t.Context(), "", "org-unused"))
}

func TestCanonicalSessionMetadata_AgentIgnoresCachedAccount(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID := "agent-cached-account-" + uuid.NewString()
	require.NoError(t, ti.service.cache.Set(ctx, sessionCacheKey(sessionID), SessionMetadata{
		SessionID:           sessionID,
		ServiceName:         "claude",
		UserEmail:           "cached-human@example.com",
		UserID:              authCtx.UserID,
		Provider:            providerAnthropic,
		ExternalOrgID:       "ext-org",
		ExternalAccountUUID: "ext-account-uuid",
		ExternalAccountID:   "ext-account",
		DeviceID:            "device-1",
		Hostname:            "host-1",
		Cwd:                 "/work",
		AccountType:         accountTypePersonal,
		BillingMode:         "metered",
		UserAccountID:       uuid.NewString(),
		ObservedUserEmail:   "cached-human@example.com",
		GramOrgID:           authCtx.ActiveOrganizationID,
		ProjectID:           authCtx.ProjectID.String(),
	}, time.Hour))

	agentCtx := agentKeyContext(t, ctx, ti)
	agentAuth, ok := contextvalues.GetAuthContext(agentCtx)
	require.True(t, ok)
	metadata := ti.service.canonicalSessionMetadata(agentCtx, canonicalIngestPayload("claude", "tool.requested", sessionID), agentAuth, canonicalActor{UserID: "", Email: ""})

	require.Empty(t, metadata.UserEmail)
	require.Empty(t, metadata.UserID)
	require.Empty(t, metadata.UserAccountID)
	require.Empty(t, metadata.DeviceID)
	require.Empty(t, metadata.ExternalAccountUUID)
	require.Empty(t, metadata.AccountType)
	require.Empty(t, metadata.BillingMode)
	require.Empty(t, metadata.ObservedUserEmail)
	require.Equal(t, "host-1", metadata.Hostname, "surface fields still merge")
}

func TestIngest_AgentSessionStartDoesNotSeedSessionCache(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	sessionID := "agent-no-cache-" + uuid.NewString()
	hostname := "agent-host"
	payload := canonicalIngestPayload("claude", "session.started", sessionID)
	payload.Source.Hostname = &hostname

	agentCtx := agentKeyContext(t, ctx, ti)
	_, err := ti.service.Ingest(agentCtx, payload)
	require.NoError(t, err)

	var cached SessionMetadata
	require.Error(t, ti.service.cache.Get(ctx, sessionCacheKey(sessionID), &cached), "agent sessions never seed the human-keyed cache")
	require.Error(t, ti.service.cache.Get(ctx, sessionCacheKey(agentSessionID(agentCtx, sessionID)), &cached), "nor their own scoped key")
}
