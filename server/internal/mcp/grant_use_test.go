package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// A hosted tool call records its upstream grant as used when it sends the
// grant's token, even when the upstream fails the call. Discovery resolves the
// grant but sends nothing, so it records nothing.
func TestServePublic_HostedToolCallRecordsTheSentGrantWhateverTheOutcome(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)

	var capturedAuth atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth.Store(r.Header.Get("Authorization"))
		http.Error(w, "upstream failure", http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)
	fixture := createIssuerGatedHTTPToolFixture(t, ctx, ti, authCtx, "grant-use-hosted", upstream.URL)
	slug := fixture.Toolset.McpSlug.String

	subject := urn.NewUserSubject("grant-use-user-" + uuid.NewString())
	grant := insertRemoteSessionAccessToken(t, ctx, ti, fixture.UserSessionIssuer.ID, fixture.RemoteSessionClient.ID, subject, "valid-upstream-token", time.Now().Add(time.Hour))
	bearer := mintUserSessionBearerForSubject(t, ti, fixture.Toolset, subject)

	used := func() bool {
		t.Helper()
		stamped, err := testrepo.New(ti.conn).AttachmentSourceWasUsedFixture(ctx, grant.ID)
		require.NoError(t, err)
		return stamped
	}
	post := func(body map[string]any) int {
		t.Helper()
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		w, err := servePublicHTTP(t, context.Background(), ti, slug, raw, bearer, nil)
		require.NoError(t, err)
		return w.Code
	}

	require.Equal(t, http.StatusOK, post(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test-client", "version": "1.0.0"}}}))
	require.Equal(t, http.StatusOK, post(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}}))
	require.False(t, used(), "a grant resolved for discovery was not sent")

	post(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{"name": fixture.ToolName, "arguments": map[string]any{}}})
	require.Equal(t, "Bearer valid-upstream-token", capturedAuth.Load())
	require.True(t, used(), "the grant sent with the failed tool call was used")
}

// A gateway resolves every member grant the caller holds, but a member call
// sends only its member's grant, so only that grant is recorded as used.
func TestServePublic_MetaEndpoint_MemberCallRecordsOnlyTheSentGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	sharedIssuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	metaSlug := "meta-grant-use-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, metaSlug, sharedIssuerID)

	upstreamA := newRecordingUpstream(t, "ping")
	upstreamB := newRecordingUpstream(t, "ping")
	memberA := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, meta.ID, "Member A", "member-a", 0, upstreamA.url)
	memberB := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, meta.ID, "Member B", "member-b", 1, upstreamB.url)
	clientA := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "meta-grant-use-a", "")
	clientB := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "meta-grant-use-b", "")

	subject := createTestUser(t, ctx, ti, "meta-grant-use-user-"+uuid.NewString())
	insertQualifiedRemoteSessionToken(t, ctx, ti, sharedIssuerID, clientA, subject, "token-member-a", upstreamA.url)
	insertQualifiedRemoteSessionToken(t, ctx, ti, sharedIssuerID, clientB, subject, "token-member-b", upstreamB.url)
	typedA := seedTypedSessionClient(t, ctx, ti, orgID, projectID, memberA, clientA, "remote_session", subject)
	typedB := seedTypedSessionClient(t, ctx, ti, orgID, projectID, memberB, clientB, "remote_session", subject)
	bearer := mintMetaIssuerBearer(t, ti, metaSlug, sharedIssuerID, subject, metaServingChoice{organizationID: orgID, serverID: memberA, clientID: typedA}, metaServingChoice{organizationID: orgID, serverID: memberB, clientID: typedB})

	q := testrepo.New(ti.conn)
	grantOf := func(client uuid.UUID) uuid.UUID {
		t.Helper()
		id, err := q.GetAttachmentSourceIDFixture(ctx, testrepo.GetAttachmentSourceIDFixtureParams{RemoteSessionClientID: client, SubjectUrn: subject})
		require.NoError(t, err)
		return id
	}
	grantA, grantB := grantOf(clientA), grantOf(clientB)
	used := func(id uuid.UUID) bool {
		t.Helper()
		stamped, err := q.AttachmentSourceWasUsedFixture(ctx, id)
		require.NoError(t, err)
		return stamped
	}

	rpc := executeMetaTool(t, ti, metaSlug, bearer, "member-a--ping")
	text, isError := metaToolResultText(t, rpc)
	require.False(t, isError, "member A execute_tool must succeed: %s", text)
	upstreamA.requireToolCallAuth(t, "Bearer token-member-a", "member A's upstream receives member A's bearer")
	require.True(t, used(grantA), "the grant sent to member A was used")
	require.False(t, used(grantB), "member B's grant was resolved but not sent")
}

// Live discovery lists a member's tools over a session that carries the
// member's grant upstream, so that grant is recorded as used.
func TestServePublic_MetaEndpoint_LiveDiscoveryRecordsTheListedMembersGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	sharedIssuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	metaSlug := "meta-grant-list-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, metaSlug, sharedIssuerID)

	upstreamA := newRecordingUpstream(t, "ping")
	upstreamB := newRecordingUpstream(t, "ping")
	memberA := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, meta.ID, "Member A", "member-a", 0, upstreamA.url)
	memberB := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, meta.ID, "Member B", "member-b", 1, upstreamB.url)
	clientA := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "meta-grant-list-a", "")
	clientB := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "meta-grant-list-b", "")

	subject := createTestUser(t, ctx, ti, "meta-grant-list-user-"+uuid.NewString())
	insertQualifiedRemoteSessionToken(t, ctx, ti, sharedIssuerID, clientA, subject, "token-member-a", upstreamA.url)
	insertQualifiedRemoteSessionToken(t, ctx, ti, sharedIssuerID, clientB, subject, "token-member-b", upstreamB.url)
	typedA := seedTypedSessionClient(t, ctx, ti, orgID, projectID, memberA, clientA, "remote_session", subject)
	typedB := seedTypedSessionClient(t, ctx, ti, orgID, projectID, memberB, clientB, "remote_session", subject)
	bearer := mintMetaIssuerBearer(t, ti, metaSlug, sharedIssuerID, subject, metaServingChoice{organizationID: orgID, serverID: memberA, clientID: typedA}, metaServingChoice{organizationID: orgID, serverID: memberB, clientID: typedB})

	q := testrepo.New(ti.conn)
	grantOf := func(client uuid.UUID) uuid.UUID {
		t.Helper()
		id, err := q.GetAttachmentSourceIDFixture(ctx, testrepo.GetAttachmentSourceIDFixtureParams{RemoteSessionClientID: client, SubjectUrn: subject})
		require.NoError(t, err)
		return id
	}
	grantA, grantB := grantOf(clientA), grantOf(clientB)
	used := func(id uuid.UUID) bool {
		t.Helper()
		stamped, err := q.AttachmentSourceWasUsedFixture(ctx, id)
		require.NoError(t, err)
		return stamped
	}

	body := makeMetaRPCBody(t, "tools/call", map[string]any{
		"name":      "describe_tools",
		"arguments": map[string]any{"tools": []string{"member-b--ping"}},
	})
	resp, err := servePublicHTTP(t, context.Background(), ti, metaSlug, body, bearer, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.Code, "describe_tools response: %s", resp.Body.String())
	require.True(t, used(grantB), "live discovery sent member B's grant upstream, so it was used")
	require.False(t, used(grantA), "member A was not listed, so its grant was not sent")
}

// A proxied server resolves the grant of every server sharing its issuer, but
// its request carries only its own client's token, so only that grant is
// recorded as used.
func TestServePublic_ProxiedRequestRecordsOnlyTheSentGrant(t *testing.T) {
	t.Parallel()
	ctx, f := newSelectionFixture(t)

	sharedIssuerID := createUserSessionIssuer(t, ctx, f.ti.conn, f.projectID)
	sentUpstream := newRecordingUpstream(t, "ping")
	otherUpstream := newRecordingUpstream(t, "ping")
	sentSlug := "grant-use-sent-" + uuid.NewString()[:8]
	otherSlug := "grant-use-other-" + uuid.NewString()[:8]
	sentServer, _ := createRemoteMcpEndpoint(t, ctx, f.ti.conn, f.projectID, sentUpstream.url, sentSlug, "public", sharedIssuerID)
	otherServer, _ := createRemoteMcpEndpoint(t, ctx, f.ti.conn, f.projectID, otherUpstream.url, otherSlug, "public", sharedIssuerID)
	sentClient := createConsentRemoteClient(t, ctx, f.ti.conn, f.projectID, f.orgID, "grant-use-sent", "")
	otherClient := createConsentRemoteClient(t, ctx, f.ti.conn, f.projectID, f.orgID, "grant-use-other", "")
	f.associate(t, ctx, sentServer.ID, sentClient)
	f.associate(t, ctx, otherServer.ID, otherClient)

	subject := createTestUser(t, ctx, f.ti, "grant-use-proxy-user-"+uuid.NewString())
	insertQualifiedRemoteSessionToken(t, ctx, f.ti, sharedIssuerID, sentClient, subject, "token-sent", sentUpstream.url)
	insertQualifiedRemoteSessionToken(t, ctx, f.ti, sharedIssuerID, otherClient, subject, "token-other", otherUpstream.url)
	seedTypedSessionClient(t, ctx, f.ti, f.orgID, f.projectID, sentServer.ID, sentClient, authz.AuthClientTypeRemoteSession, subject)
	seedTypedSessionClient(t, ctx, f.ti, f.orgID, f.projectID, otherServer.ID, otherClient, authz.AuthClientTypeRemoteSession, subject)
	bearer := f.issue(t, ctx, sentSlug, sharedIssuerID, subject)

	q := testrepo.New(f.ti.conn)
	used := func(client uuid.UUID) bool {
		t.Helper()
		id, err := q.GetAttachmentSourceIDFixture(ctx, testrepo.GetAttachmentSourceIDFixtureParams{RemoteSessionClientID: client, SubjectUrn: subject})
		require.NoError(t, err)
		stamped, err := q.AttachmentSourceWasUsedFixture(ctx, id)
		require.NoError(t, err)
		return stamped
	}

	resp, err := callTool(t, f.ti, sentSlug, bearer, "ping")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	sentUpstream.requireToolCallAuth(t, "Bearer token-sent")
	require.True(t, used(sentClient), "the grant the proxy sent was used")
	require.False(t, used(otherClient), "a sibling server's grant was not sent")
}
