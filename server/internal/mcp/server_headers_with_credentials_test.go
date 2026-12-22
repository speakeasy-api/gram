package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// consentInitializeBody opens a consent preview's MCP session.
const consentInitializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"consent-test","version":"1.0.0"}}}`

// serverHeaderCredential is one auth client an administrator offers beside a
// server's own headers, and the Authorization its caller's requests carry.
type serverHeaderCredential struct {
	name       string
	clientType string

	// authorization is the client's own Authorization header, if it sets one.
	authorization string

	want string
}

var serverHeaderCredentials = []serverHeaderCredential{
	{name: "oauth bearer replaces the server's authorization", clientType: authz.AuthClientTypeRemoteSession, authorization: "", want: "Bearer upstream-token"},
	{name: "static credential keeps the server's authorization", clientType: authz.AuthClientTypeStaticCredential, authorization: "", want: "Basic server"},
	{name: "static credential replaces the server's authorization", clientType: authz.AuthClientTypeStaticCredential, authorization: "Basic client", want: "Basic client"},
	{name: "pass-through credential keeps the server's authorization", clientType: authz.AuthClientTypePassThrough, authorization: "", want: "Basic server"},
}

// seedSecretServerHeader stores an encrypted secret header on a remote server.
func seedSecretServerHeader(t *testing.T, ctx context.Context, ti *testInstance, remoteID uuid.UUID, name, value string) {
	t.Helper()
	sealed, err := ti.enc.Encrypt([]byte(value))
	require.NoError(t, err)
	_, err = authclientbackfill.New(ti.conn).SeedRemoteHeaderFixture(ctx, authclientbackfill.SeedRemoteHeaderFixtureParams{RemoteMcpServerID: remoteID, Name: name, IsSecret: true, Value: conv.ToPGText(sealed), ValueFromRequestHeader: pgtype.Text{}})
	require.NoError(t, err)
}

// seedServerHeaders gives a remote server a secret, a caller-sourced and an
// Authorization header, and one whose name every credential also sets.
func seedServerHeaders(t *testing.T, ctx context.Context, ti *testInstance, projectID, remoteID uuid.UUID) {
	t.Helper()
	seedSecretServerHeader(t, ctx, ti, remoteID, "X-Api-Key", "server-secret")
	seedRemoteHeader(t, ctx, ti.conn, projectID, remoteID, "X-Tenant", "", "X-Tenant", false)
	seedRemoteHeader(t, ctx, ti.conn, projectID, remoteID, "Authorization", "Basic server", "", false)
	seedSecretServerHeader(t, ctx, ti, remoteID, "X-Shared", "server-shared")
}

// seedCredentialHeaders gives an auth client its own value for X-Shared, under
// another spelling, and its Authorization when the case sets one.
func seedCredentialHeaders(t *testing.T, ctx context.Context, ti *testInstance, orgID string, clientID uuid.UUID, credential serverHeaderCredential) {
	t.Helper()
	headers := map[string]string{"x_shared": "client-shared"}
	if credential.authorization != "" {
		headers["Authorization"] = credential.authorization
	}
	for name, value := range headers {
		require.NoError(t, authclientbackfill.New(ti.conn).SeedAuthClientHeaderFixture(ctx, authclientbackfill.SeedAuthClientHeaderFixtureParams{AuthClientID: clientID, OrganizationID: orgID, Name: name, IsRequired: false, IsSecret: false, Value: conv.ToPGText(value), ValueFromRequestHeader: pgtype.Text{}}))
	}
}

func requireServerHeadersSent(t *testing.T, upstream *headerRecordingUpstream, wantAuthorization string) {
	t.Helper()
	names, markers := upstream.requests()
	require.NotEmpty(t, markers, "the request must reach the upstream")
	for i, got := range markers {
		require.Equal(t, "server-secret", got["X-Api-Key"], "the server's secret header is sent")
		require.Equal(t, "acme", got["X-Tenant"], "the server's caller-sourced header is sent")
		require.Equal(t, wantAuthorization, got["Authorization"])
		require.Equal(t, "client-shared", got["X_shared"], "the credential wins a shared name")
		require.NotContains(t, names[i], "X-Shared", "the server's value for a shared name is not sent beside it")
	}
}

// Server headers and credentials are separate: every configured header is sent
// whichever credential the caller chose.
func TestServePublic_RemoteEndpoint_SendsServerHeadersWithEveryCredential(t *testing.T) {
	t.Parallel()
	for _, credential := range serverHeaderCredentials {
		t.Run(credential.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			auth := requireProjectAuthContext(t, ctx)
			projectID, orgID := *auth.ProjectID, auth.ActiveOrganizationID
			upstream := newHeaderRecordingUpstream(t, "X-Api-Key", "X-Tenant", "Authorization", "X_shared")
			slug := "server-headers-" + uuid.NewString()
			issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
			server, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream.server.URL, slug, "public", issuerID)
			seedServerHeaders(t, ctx, ti, projectID, remote.ID)

			subject := createTestUser(t, ctx, ti, "server-headers-"+uuid.NewString())
			clientID := seedServerHeaderClient(t, ctx, ti, orgID, projectID, server.ID, issuerID, credential, subject, upstream.server.URL)
			bearer := mintMetaIssuerBearer(t, ti, slug, issuerID, subject, metaServingChoice{organizationID: orgID, serverID: server.ID, clientID: clientID})

			w, err := servePublicHTTP(t, ctx, ti, slug, makeInitializeBody(), bearer, map[string]string{"X-Tenant": "acme"})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			requireServerHeadersSent(t, upstream, credential.want)
		})
	}
}

// seedServerHeaderClient offers the case's auth client on a server and, for an
// OAuth client, connects subject to it.
func seedServerHeaderClient(t *testing.T, ctx context.Context, ti *testInstance, orgID string, projectID, serverID, issuerID uuid.UUID, credential serverHeaderCredential, subject urn.SessionSubject, resource string) uuid.UUID {
	t.Helper()
	registration := uuid.Nil
	if credential.clientType == authz.AuthClientTypeRemoteSession {
		registration = createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "headers-"+uuid.NewString()[:8], "")
		insertQualifiedRemoteSessionToken(t, ctx, ti, issuerID, registration, subject, "upstream-token", resource)
	}
	clientID := seedTypedSessionClient(t, ctx, ti, orgID, projectID, serverID, registration, credential.clientType, subject)
	seedCredentialHeaders(t, ctx, ti, orgID, clientID, credential)
	return clientID
}

// The consent preview sends what serving sends, including a header copied from
// a request header of the same name.
func TestServeConsentMCP_SendsServerHeadersWithEveryCredential(t *testing.T) {
	t.Parallel()
	for _, credential := range serverHeaderCredentials {
		t.Run(credential.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
			orgID := requireProjectAuthContext(t, ctx).ActiveOrganizationID
			_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
			projectID := issuer.ProjectID.UUID
			upstream := newHeaderRecordingUpstream(t, "X-Api-Key", "X-Tenant", "Authorization", "X_shared")
			slug := "server-headers-consent-" + uuid.NewString()
			server, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream.server.URL, slug, "public", issuer.ID)
			seedServerHeaders(t, ctx, ti, projectID, remote.ID)

			stateID, csrf := seedModernConsentChallenge(t, ctx, ti, issuer.ID, client, server.ID, slug)
			state, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
			require.NoError(t, err)
			require.NotNil(t, state.Subject)
			clientID := seedServerHeaderClient(t, ctx, ti, orgID, projectID, server.ID, issuer.ID, credential, *state.Subject, upstream.server.URL)
			ti.service.SetAuthClientPermitted(true)
			endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
			require.NoError(t, err)

			serveConsentMCPRequest(t, ctx, ti, endpoint, stateID, csrf, uuid.NewString(), consentInitializeBody, map[string]string{"X-Tenant": "acme", "Gram-Consent-Auth-Client": clientID.String()})
			requireServerHeadersSent(t, upstream, credential.want)
		})
	}
}

// A gateway sends a member's configured headers beside the credential chosen
// for it. It carries no caller headers, so an optional caller-sourced header
// has no value there.
func TestServePublic_MetaEndpoint_SendsServerHeadersWithEveryCredential(t *testing.T) {
	t.Parallel()
	for _, credential := range serverHeaderCredentials {
		t.Run(credential.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			auth := requireProjectAuthContext(t, ctx)
			projectID, orgID := *auth.ProjectID, auth.ActiveOrganizationID
			issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
			slug := "server-headers-meta-" + uuid.NewString()[:8]
			gateway := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, slug, issuerID)
			upstream := newRecordingUpstream(t, "ping")
			member := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, gateway.ID, "Member", "member", 0, upstream.url)
			seedServerHeaders(t, ctx, ti, projectID, remoteServerIDOf(t, ctx, ti.conn, projectID, member))

			subject := createTestUser(t, ctx, ti, "server-headers-"+uuid.NewString())
			clientID := seedServerHeaderClient(t, ctx, ti, orgID, projectID, member, issuerID, credential, subject, upstream.url)
			bearer := mintMetaIssuerBearer(t, ti, slug, issuerID, subject, metaServingChoice{organizationID: orgID, serverID: member, clientID: clientID})

			text, isError := metaToolResultText(t, executeMetaTool(t, ti, slug, bearer, "member--ping"))
			require.False(t, isError, text)
			called := false
			for _, request := range upstream.journal() {
				if request.httpMethod != http.MethodPost {
					continue
				}
				called = called || request.rpcMethod == "tools/call"
				require.Equal(t, "server-secret", request.apiKey, request.rpcMethod)
				require.Equal(t, credential.want, request.authorization, request.rpcMethod)
			}
			require.True(t, called)
		})
	}
}

// A required caller-sourced header applies whichever credential is chosen, so
// a caller who does not send it is refused before the upstream is contacted.
func TestServePublic_RemoteEndpoint_RequiredCallerHeaderAppliesToEveryCredential(t *testing.T) {
	t.Parallel()
	for _, credential := range serverHeaderCredentials {
		t.Run(credential.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			auth := requireProjectAuthContext(t, ctx)
			projectID, orgID := *auth.ProjectID, auth.ActiveOrganizationID
			upstream := newHeaderRecordingUpstream(t, "X-Tenant")
			slug := "required-caller-" + uuid.NewString()
			issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
			server, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream.server.URL, slug, "public", issuerID)
			seedRemoteHeader(t, ctx, ti.conn, projectID, remote.ID, "X-Tenant", "", "X-Tenant", true)
			subject := createTestUser(t, ctx, ti, "required-caller-"+uuid.NewString())
			clientID := seedServerHeaderClient(t, ctx, ti, orgID, projectID, server.ID, issuerID, credential, subject, upstream.server.URL)
			bearer := mintMetaIssuerBearer(t, ti, slug, issuerID, subject, metaServingChoice{organizationID: orgID, serverID: server.ID, clientID: clientID})

			_, err := servePublicHTTP(t, ctx, ti, slug, makeInitializeBody(), bearer, nil)
			requireOopsCode(t, err, oops.CodeBadRequest)
			names, _ := upstream.requests()
			require.Empty(t, names, "the upstream must not be called")

			w, err := servePublicHTTP(t, ctx, ti, slug, makeInitializeBody(), bearer, map[string]string{"X-Tenant": "acme"})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		})
	}
}

// Headers configured on a tunneled server are not sent through the tunnel.
func TestServePublic_MetaEndpoint_TunneledMemberIsSentNoConfiguredHeaders(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	auth := requireProjectAuthContext(t, ctx)
	projectID, orgID := *auth.ProjectID, auth.ActiveOrganizationID
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	slug := "server-headers-tunnel-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, slug, issuerID)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-session"}
	tunnelID, memberIssuerID := seedTunneledMetaMember(t, ctx, ti, projectID, meta.ID, "Tunneled member", "member-tunnel", 0, "")
	gatewayServer := httptest.NewServer(gateway)
	t.Cleanup(gatewayServer.Close)
	require.NoError(t, ti.tunnelRoutes.Publish(ctx, tunnelID.String(), gatewayServer.URL, time.Hour))
	_, err := authclientbackfill.New(ti.conn).SeedTunneledHeaderFixture(ctx, authclientbackfill.SeedTunneledHeaderFixtureParams{TunneledMcpServerID: tunnelID, Name: "X-Workspace", IsSecret: false, Value: conv.ToPGText("configured"), ValueFromRequestHeader: pgtype.Text{}})
	require.NoError(t, err)

	registration := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "headers-tunnel", "")
	subject := createTestUser(t, ctx, ti, "server-headers-"+uuid.NewString())
	insertQualifiedRemoteSessionToken(t, ctx, ti, issuerID, registration, subject, "token-tunnel", "")
	member := tunneledFixtureMember(t, ctx, ti, projectID, meta.ID, "member-tunnel")
	associateServerRegistration(t, ctx, ti.conn, orgID, projectID, member, registration)
	typed := seedTypedSessionClient(t, ctx, ti, orgID, projectID, member, registration, authz.AuthClientTypeRemoteSession, subject)
	require.NoError(t, remotesessions.RestampMCPServerRemoteSessionIssuers(ctx, ti.conn, orgID, projectID, []uuid.UUID{memberIssuerID}))
	bearer := mintMetaIssuerBearer(t, ti, slug, issuerID, subject, metaServingChoice{organizationID: orgID, serverID: member, clientID: typed})

	text, isError := metaToolResultText(t, executeMetaTool(t, ti, slug, bearer, "member-tunnel--ping"))
	require.False(t, isError, text)
	forwarded := gateway.forwardFor(`"tools/call"`)
	require.Equal(t, "Bearer token-tunnel", forwarded.Get("Authorization"))
	require.Empty(t, forwarded.Get("X-Workspace"))
}

// A caller who chose no sign-in is sent every header of a server that never had
// a credential. Once a server with a credential header has had one, the choice
// is refused even after the credential is detached.
func TestServePublic_RemoteEndpoint_NoAuthChoiceAndServerHeaders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		everLinked bool
	}{
		{name: "never linked to a credential", everLinked: false},
		{name: "credential detached", everLinked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			auth := requireProjectAuthContext(t, ctx)
			projectID, orgID := *auth.ProjectID, auth.ActiveOrganizationID
			upstream := newHeaderRecordingUpstream(t, "X-Region", "X-Api-Key")
			slug := "no-auth-headers-" + uuid.NewString()
			issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
			server, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream.server.URL, slug, "public", issuerID)
			seedRemoteHeader(t, ctx, ti.conn, projectID, remote.ID, "X-Region", "eu", "", false)
			seedSecretServerHeader(t, ctx, ti, remote.ID, "X-Api-Key", "server-secret")
			if tc.everLinked {
				seedServerAuthOffer(t, ctx, ti.conn, orgID, projectID, server.ID, uuid.Nil, authz.AuthClientTypeStaticCredential)
				require.NoError(t, authclientbackfill.New(ti.conn).SoftDeleteServerAuthClientLinksFixture(ctx, server.ID))
			}
			subject := createTestUser(t, ctx, ti, "no-auth-headers-"+uuid.NewString())
			bearer := mintMetaIssuerBearer(t, ti, slug, issuerID, subject, metaServingChoice{organizationID: orgID, serverID: server.ID, clientID: uuid.Nil})

			w, err := servePublicHTTP(t, ctx, ti, slug, makeInitializeBody(), bearer, nil)
			_, markers := upstream.requests()
			if tc.everLinked {
				require.True(t, err != nil || w.Code >= http.StatusBadRequest, "status=%d body=%s", w.Code, w.Body.String())
				require.Empty(t, markers, "the upstream must not be called")
				return
			}
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.NotEmpty(t, markers)
			require.Equal(t, "eu", markers[0]["X-Region"])
			require.Equal(t, "server-secret", markers[0]["X-Api-Key"])
		})
	}
}

// Credentials that were once copied from a server's headers keep serving their
// users, who are sent the server's current header and never the old copy.
func TestServePublic_RemoteEndpoint_DerivedCredentialSendsTheServersCurrentHeader(t *testing.T) {
	t.Parallel()
	for _, clientType := range []string{authz.AuthClientTypeStaticCredential, authz.AuthClientTypeRemoteSession} {
		t.Run(clientType, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			auth := requireProjectAuthContext(t, ctx)
			projectID, orgID := *auth.ProjectID, auth.ActiveOrganizationID
			upstream := newHeaderRecordingUpstream(t, "X-Api-Key", "X-Added", "Authorization")
			slug := "derived-" + uuid.NewString()
			issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
			server, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream.server.URL, slug, "public", issuerID)
			subject := createTestUser(t, ctx, ti, "derived-"+uuid.NewString())
			registration, wantAuthorization := uuid.NullUUID{UUID: uuid.Nil, Valid: false}, ""
			if clientType == authz.AuthClientTypeRemoteSession {
				registration, wantAuthorization = conv.ToNullUUID(createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "derived-"+uuid.NewString()[:8], "")), "Bearer upstream-token"
				insertQualifiedRemoteSessionToken(t, ctx, ti, issuerID, registration.UUID, subject, "upstream-token", upstream.server.URL)
				associateServerRegistration(t, ctx, ti.conn, orgID, projectID, server.ID, registration.UUID)
			}

			q := authclientbackfill.New(ti.conn)
			copied, err := ti.enc.Encrypt([]byte("copied-secret"))
			require.NoError(t, err)
			seal := func(value string) pgtype.Text {
				sealed, err := ti.enc.Encrypt([]byte(value))
				require.NoError(t, err)
				return conv.ToPGText(sealed)
			}
			headerID, err := q.SeedRemoteHeaderFixture(ctx, authclientbackfill.SeedRemoteHeaderFixtureParams{RemoteMcpServerID: remote.ID, Name: "X-Api-Key", IsSecret: true, Value: conv.ToPGText(copied), ValueFromRequestHeader: pgtype.Text{}})
			require.NoError(t, err)
			clientID, err := q.SeedAuthClientFixture(ctx, authclientbackfill.SeedAuthClientFixtureParams{OrganizationID: orgID, ProjectID: conv.ToNullUUID(projectID), ClientType: clientType, Source: "backfill", RemoteSessionClientID: registration})
			require.NoError(t, err)
			require.NoError(t, q.SeedServerAuthClientLinkFixture(ctx, authclientbackfill.SeedServerAuthClientLinkFixtureParams{ProjectID: projectID, OrganizationID: orgID, McpServerID: server.ID, AuthClientID: clientID, Source: "backfill"}))
			require.NoError(t, q.SeedAuthClientHeaderFixture(ctx, authclientbackfill.SeedAuthClientHeaderFixtureParams{AuthClientID: clientID, OrganizationID: orgID, Name: "X-Api-Key", IsRequired: false, IsSecret: true, Value: conv.ToPGText(copied), ValueFromRequestHeader: pgtype.Text{}}))
			_, err = organizationsrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, organizationsrepo.UpsertOrganizationUserRelationshipParams{OrganizationID: orgID, UserID: conv.ToPGText(subject.ID)})
			require.NoError(t, err)
			seedPrincipalGrant(t, ctx, ti, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, subject.ID), authz.ScopeMCPAuth, clientID.String())
			bearer := mintMetaIssuerBearer(t, ti, slug, issuerID, subject, metaServingChoice{organizationID: orgID, serverID: server.ID, clientID: clientID})

			requireSent := func(apiKey, added string) {
				t.Helper()
				w, err := servePublicHTTP(t, ctx, ti, slug, makeInitializeBody(), bearer, nil)
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				_, markers := upstream.requests()
				require.NotEmpty(t, markers)
				last := markers[len(markers)-1]
				require.Equal(t, apiKey, last["X-Api-Key"])
				require.Equal(t, added, last["X-Added"])
				require.Equal(t, wantAuthorization, last["Authorization"])
			}

			requireSent("copied-secret", "")
			require.NoError(t, q.UpdateRemoteHeaderFixture(ctx, authclientbackfill.UpdateRemoteHeaderFixtureParams{Name: "X-Api-Key", Value: seal("rotated-secret"), ValueFromRequestHeader: pgtype.Text{}, IsSecret: true, ID: headerID}))
			requireSent("rotated-secret", "")
			seedSecretServerHeader(t, ctx, ti, remote.ID, "X-Added", "added-secret")
			requireSent("rotated-secret", "added-secret")
			require.NoError(t, q.SoftDeleteRemoteHeaderFixture(ctx, headerID))
			requireSent("", "added-secret")
		})
	}
}

// The consent page cannot send a header the person's own client sends, so a
// required one does not stop the preview.
func TestServeConsentMCP_RequiredCallerHeaderDoesNotBlockThePreview(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	orgID := requireProjectAuthContext(t, ctx).ActiveOrganizationID
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	projectID := issuer.ProjectID.UUID
	upstream := newHeaderRecordingUpstream(t, "X-Api-Key")
	slug := "preview-required-" + uuid.NewString()
	server, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream.server.URL, slug, "public", issuer.ID)
	seedSecretServerHeader(t, ctx, ti, remote.ID, "X-Api-Key", "server-secret")
	seedRemoteHeader(t, ctx, ti.conn, projectID, remote.ID, "X-Tenant", "", "X-Tenant", true)
	stateID, csrf := seedModernConsentChallenge(t, ctx, ti, issuer.ID, client, server.ID, slug)
	state, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	require.NoError(t, err)
	clientID := seedTypedSessionClient(t, ctx, ti, orgID, projectID, server.ID, uuid.Nil, authz.AuthClientTypeStaticCredential, *state.Subject)
	seedCredentialHeaders(t, ctx, ti, orgID, clientID, serverHeaderCredential{name: "", clientType: authz.AuthClientTypeStaticCredential, authorization: "", want: ""})
	ti.service.SetAuthClientPermitted(true)
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)

	serveConsentMCPRequest(t, ctx, ti, endpoint, stateID, csrf, uuid.NewString(), consentInitializeBody, map[string]string{"Gram-Consent-Auth-Client": clientID.String()})
	_, markers := upstream.requests()
	require.NotEmpty(t, markers)
	require.Equal(t, "server-secret", markers[0]["X-Api-Key"])
}

// The preview refuses an anonymous person the server's stored secrets where
// serving would.
func TestServeConsentMCP_AnonymousPreviewWithStoredSecretsRefusedUntilAllowed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	orgID := requireProjectAuthContext(t, ctx).ActiveOrganizationID
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	projectID := issuer.ProjectID.UUID
	upstream := newHeaderRecordingUpstream(t, "X-Api-Key")
	slug := "preview-anonymous-" + uuid.NewString()
	server, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream.server.URL, slug, "public", issuer.ID)
	seedSecretServerHeader(t, ctx, ti, remote.ID, "X-Api-Key", "server-secret")
	stateID, csrf := seedModernConsentChallenge(t, ctx, ti, issuer.ID, client, server.ID, slug)
	state, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	require.NoError(t, err)
	state.Subject = new(urn.NewAnonymousSubject(uuid.NewString()))
	require.NoError(t, ti.authnChallengeCache.Store(ctx, state))
	clientID := seedTypedSessionClient(t, ctx, ti, orgID, projectID, server.ID, uuid.Nil, authz.AuthClientTypeStaticCredential, *state.Subject)
	seedCredentialHeaders(t, ctx, ti, orgID, clientID, serverHeaderCredential{name: "", clientType: authz.AuthClientTypeStaticCredential, authorization: "", want: ""})
	ti.service.SetAuthClientPermitted(true)
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)

	preview := func() error {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/"+slug+"/connect/mcp", strings.NewReader(consentInitializeBody))
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Gram-Consent-State", stateID)
		req.Header.Set("Gram-Consent-Csrf", csrf)
		req.Header.Set("Gram-Consent-Inventory-Attempt", uuid.NewString())
		req.Header.Set("Gram-Consent-Auth-Client", clientID.String())
		return ti.service.ServeConsentMCP(httptest.NewRecorder(), req, endpoint)
	}

	require.ErrorIs(t, preview(), publicsecrets.ErrAnonymousCallBlocked)
	_, markers := upstream.requests()
	require.Empty(t, markers, "a refused preview must not reach the upstream")

	setPublicSecretsBlocked(t, ctx, ti, orgID, false)
	require.NoError(t, preview())
	_, markers = upstream.requests()
	require.NotEmpty(t, markers)
	require.Equal(t, "server-secret", markers[0]["X-Api-Key"])
}

// The server's stored secret is sent beside an anonymous caller's own
// credential, so an organization that blocks anonymous use of stored secrets
// refuses that caller too.
func TestPublicSecrets_RemoteAnonymousCallerWithOwnCredentialRefusedUntilAllowed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	auth := requireProjectAuthContext(t, ctx)
	projectID, orgID := *auth.ProjectID, auth.ActiveOrganizationID
	upstream := newHeaderRecordingUpstream(t, "X-Api-Key")
	slug := "public-secret-credential-" + uuid.NewString()
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	server, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream.server.URL, slug, "public", issuerID)
	seedSecretServerHeader(t, ctx, ti, remote.ID, "X-Api-Key", "server-secret")
	subject := urn.NewAnonymousSubject(uuid.NewString())
	clientID := seedTypedSessionClient(t, ctx, ti, orgID, projectID, server.ID, uuid.Nil, authz.AuthClientTypeStaticCredential, subject)
	seedCredentialHeaders(t, ctx, ti, orgID, clientID, serverHeaderCredential{name: "", clientType: "", authorization: "", want: ""})
	bearer := mintMetaIssuerBearer(t, ti, slug, issuerID, subject, metaServingChoice{organizationID: orgID, serverID: server.ID, clientID: clientID})
	headers := map[string]string{"Authorization": "Bearer " + bearer}

	resp := servePublicViaMCPErrHandle(t, ti, slug, makeInitializeBody(), headers)
	require.Contains(t, resp.Body.String(), "blocks anonymous use", "status=%d", resp.Code)
	_, markers := upstream.requests()
	require.Empty(t, markers, "a refused request must not reach the upstream")

	setPublicSecretsBlocked(t, ctx, ti, orgID, false)
	resp = servePublicViaMCPErrHandle(t, ti, slug, makeInitializeBody(), headers)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	_, markers = upstream.requests()
	require.NotEmpty(t, markers)
	require.Equal(t, "server-secret", markers[0]["X-Api-Key"])
}
