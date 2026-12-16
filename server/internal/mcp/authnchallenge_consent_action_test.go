package mcp_test

import (
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	authclientfixtures "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	remotemcp_repo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

type consentActionFixture struct {
	ti        *testInstance
	endpoint  *mcp.ResolvedMcpEndpoint
	stateID   string
	projectID uuid.UUID
	orgID     string
	shared    uuid.UUID
	subject   urn.SessionSubject
	// clientA/clientB derive distinct resources; clientC derives none;
	// clientD sees both upstreams so derivation is ambiguous.
	clientA uuid.UUID
	clientB uuid.UUID
	clientC uuid.UUID
	clientD uuid.UUID
	// server is the gateway server whose connect page a render opens, empty
	// for the endpoint's own consent page.
	server string
}

const (
	consentUpstreamA = "https://upstream-a.example.com"
	consentUpstreamB = "https://upstream-b.example.com"
)

// createConsentRemoteClient mints a remote_session_issuer plus a client
// without configuring a sign-in or offer.
// To configure sign-in behavior, seed server associations or typed offers.
// asBase "" uses fake AS
// endpoints (BuildAuthorizationUrl never contacts them); pass an httptest
// base URL to run a real code exchange against it.
func createConsentRemoteClient(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, organizationID, slug, asBase string) uuid.UUID {
	t.Helper()
	return createConsentRemoteClientWithCallback(t, ctx, conn, projectID, organizationID, slug, asBase, "")
}

// createConsentRemoteClientWithCallback is createConsentRemoteClient with the
// registration's callback landing on callbackBase, or on the default origin
// when it is empty.
func createConsentRemoteClientWithCallback(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, organizationID, slug, asBase string, callbackBase string) uuid.UUID {
	t.Helper()
	if asBase == "" {
		asBase = "https://" + slug + "-as.example.com"
	}
	q := remotesessions_repo.New(conn)
	rsi, err := q.CreateRemoteSessionIssuer(ctx, remotesessions_repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         uuid.NullUUID{UUID: projectID, Valid: true},
		Slug:                              slug + "-rsi",
		Issuer:                            asBase,
		AuthorizationEndpoint:             conv.ToPGText(asBase + "/authorize"),
		TokenEndpoint:                     conv.ToPGText(asBase + "/token"),
		ScopesSupported:                   []string{},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		CodeChallengeMethodsSupported:     []string{"S256"},
	})
	require.NoError(t, err)

	rsc, err := q.CreateRemoteSessionClient(ctx, remotesessions_repo.CreateRemoteSessionClientParams{
		ProjectID:             conv.ToNullUUID(projectID),
		OrganizationID:        conv.ToPGTextEmpty(organizationID),
		RemoteSessionIssuerID: rsi.ID,
		ClientID:              slug + "-external-client",
		ClientIDIssuedAt:      pgtype.Timestamptz{Time: time.Now(), Valid: true},
		CallbackBaseUrl:       conv.ToPGTextEmpty(callbackBase),
	})
	require.NoError(t, err)
	return rsc.ID
}

// seedConsentAuthOffer gives an interactive fixture a typed offer without
// relying on the registration's sign-in links to select authentication.
func seedConsentAuthOffer(t *testing.T, ctx context.Context, ti *testInstance, orgID string, projectID, serverID, registrationID uuid.UUID, clientType string) uuid.UUID {
	t.Helper()
	id := seedServerAuthOffer(t, ctx, ti.conn, orgID, projectID, serverID, registrationID, clientType)
	ti.service.SetAuthClientPermitted(true)
	return id
}

// attachConsentRemoteMcpServer binds a remote-backed mcp_server to issuerID
// so clients on that issuer derive serverURL as their resource.
func attachConsentRemoteMcpServer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, issuerID uuid.UUID, slug, serverURL string) uuid.UUID {
	t.Helper()
	remoteServer, err := remotemcp_repo.New(conn).CreateServer(ctx, remotemcp_repo.CreateServerParams{
		ID:            uuid.New(),
		ProjectID:     projectID,
		TransportType: "sse",
		Url:           serverURL,
	})
	require.NoError(t, err)
	server, err := mcpservers_repo.New(conn).CreateMCPServer(ctx, mcpservers_repo.CreateMCPServerParams{
		ID:                  uuid.New(),
		ProjectID:           projectID,
		Name:                conv.ToPGText(slug),
		Slug:                conv.ToPGText(slug),
		RemoteMcpServerID:   conv.ToNullUUID(remoteServer.ID),
		Visibility:          "private",
		UserSessionIssuerID: conv.ToNullUUID(issuerID),
	})
	require.NoError(t, err)
	return server.ID
}

// seedConsentSignInPlacement gives a synthetic issuer-only endpoint a placement
// without adding an upstream resource to any of its registrations.
func seedConsentSignInPlacement(t *testing.T, ctx context.Context, ti *testInstance, issuerID uuid.UUID, registrations ...uuid.UUID) {
	t.Helper()
	authCtx := requireProjectAuthContext(t, ctx)
	slug := "signin-" + uuid.NewString()[:8]
	toolset := createUnhostedToolset(t, ctx, ti, authCtx, slug)
	server := hostToolset(t, ctx, ti, toolset, slug, "private", conv.ToNullUUID(issuerID))
	for _, client := range registrations {
		associateServerRegistration(t, ctx, ti.conn, authCtx.ActiveOrganizationID, *authCtx.ProjectID, server.ID, client)
	}
}

// mintConsentEndpointState builds the resolved endpoint (with an endpoint-
// level UpstreamResource poison no client matches) and stores a consent
// challenge state for a fresh subject.
func mintConsentEndpointState(t *testing.T, ctx context.Context, ti *testInstance, projectID uuid.UUID, orgID string, shared uuid.UUID, slug string) (*mcp.ResolvedMcpEndpoint, string, urn.SessionSubject) {
	t.Helper()

	endpoint := &mcp.ResolvedMcpEndpoint{
		AudienceURN:          urn.NewUserSessionIssuer(shared).String(),
		CIMDAdmissionModeRaw: pgtype.Text{String: "", Valid: false},
		CustomDomainID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		IsPublic:             false,
		McpServerID:          uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		OrganizationID:       orgID,
		ProjectID:            projectID,
		RouteBase:            mcproute.MCP,
		Slug:                 slug,
		ToolsetID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		// Deliberately matches no client: the action must never thread it in.
		UpstreamResource:    "https://endpoint-level.example.com",
		UserSessionIssuerID: shared,
	}

	subject := createTestUser(t, ctx, ti, uuid.NewString())
	_, err := organizationsrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, organizationsrepo.UpsertOrganizationUserRelationshipParams{OrganizationID: orgID, UserID: conv.ToPGText(subject.ID)})
	require.NoError(t, err)
	stateID := uuid.NewString()
	require.NoError(t, ti.authnChallengeCache.Store(ctx, mcp.AuthnChallengeState{
		ID:                  stateID,
		UserSessionIssuerID: shared,
		Endpoint: mcp.EndpointRef{
			McpSlug:        endpoint.Slug,
			RouteBase:      endpoint.RouteBase,
			CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		},
		ClientID:            "age3328-mcp-client",
		RedirectURI:         "http://example.com/cb",
		CodeChallenge:       "",
		CodeChallengeMethod: "",
		CSRFToken:           "csrf-token",
		Subject:             &subject,
		CreatedAt:           time.Now(),
	}))
	return endpoint, stateID, subject
}

// seedMultiClientConsentEndpoint: one shared user_session_issuer with four
// bound clients, two pinned to distinct upstreams via their server associations.
func seedMultiClientConsentEndpoint(t *testing.T) (context.Context, consentActionFixture) {
	t.Helper()

	ctx, ti := newTestMCPService(t)
	return seedMultiClientConsentEndpointWithService(t, ctx, ti)
}

func seedMultiClientConsentEndpointWithService(t *testing.T, ctx context.Context, ti *testInstance) (context.Context, consentActionFixture) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	shared := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	issuerA := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	issuerB := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	serverA := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, issuerA, "age3328-srv-a", consentUpstreamA+"/")
	serverB := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, issuerB, "age3328-srv-b", consentUpstreamB)

	clientA := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "age3328-a", "")
	clientB := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "age3328-b", "")
	clientC := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "age3328-c", "")
	clientD := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "age3328-d", "")

	seedConsentSignInPlacement(t, ctx, ti, shared, clientA, clientB, clientC, clientD)
	for _, target := range []struct{ server, client uuid.UUID }{{serverA, clientA}, {serverB, clientB}, {serverA, clientD}, {serverB, clientD}} {
		associateServerRegistration(t, ctx, ti.conn, orgID, projectID, target.server, target.client)
	}

	endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, shared, "age3328-consent")

	return ctx, consentActionFixture{
		ti:        ti,
		endpoint:  endpoint,
		stateID:   stateID,
		projectID: projectID,
		orgID:     orgID,
		shared:    shared,
		subject:   subject,
		clientA:   clientA,
		clientB:   clientB,
		clientC:   clientC,
		clientD:   clientD,
	}
}

// postConnectAction drives one client's connect action and returns the
// outbound authorize redirect URL.
func postConnectAction(t *testing.T, fx consentActionFixture, clientID uuid.UUID) *url.URL {
	t.Helper()

	form := url.Values{}
	form.Set("state", fx.stateID)
	form.Set("csrf_token", "csrf-token")
	form.Set("action", "connect")
	form.Set("client_id", clientID.String())
	if fx.server != "" {
		form.Set("server", fx.server)
	}

	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	require.NoError(t, fx.ti.service.ServeConsentAction(w, req, fx.endpoint))
	require.Equal(t, http.StatusSeeOther, w.Code)

	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	return loc
}

// mintedRemoteLoginState reads back the stored RemoteLoginState — its
// Resource is what the code exchange records onto the grant.
func mintedRemoteLoginState(t *testing.T, ctx context.Context, fx consentActionFixture, upstreamState string) remotesessions.RemoteLoginState {
	t.Helper()
	loginCache := cache.NewTypedObjectCache[remotesessions.RemoteLoginState](fx.ti.logger, fx.ti.cacheAdapter, cache.SuffixNone)
	state, err := loginCache.Get(ctx, "remoteLogin:"+upstreamState)
	require.NoError(t, err)
	return state
}

func TestServeConsentAction_ConnectSendsPerClientResource(t *testing.T) {
	t.Parallel()

	ctx, fx := seedMultiClientConsentEndpoint(t)

	// Upstream A is registered with a trailing slash and is sent as registered.
	locA := postConnectAction(t, fx, fx.clientA)
	require.Equal(t, "age3328-a-as.example.com", locA.Host)
	require.Equal(t, consentUpstreamA+"/", locA.Query().Get("resource"))
	stateA := mintedRemoteLoginState(t, ctx, fx, locA.Query().Get("state"))
	require.Equal(t, consentUpstreamA+"/", stateA.Resource)
	require.Equal(t, fx.clientA, stateA.RemoteSessionClientID)

	locB := postConnectAction(t, fx, fx.clientB)
	require.Equal(t, "age3328-b-as.example.com", locB.Host)
	require.Equal(t, consentUpstreamB, locB.Query().Get("resource"))
	stateB := mintedRemoteLoginState(t, ctx, fx, locB.Query().Get("state"))
	require.Equal(t, consentUpstreamB, stateB.Resource)
	require.Equal(t, fx.clientB, stateB.RemoteSessionClientID)
}

func TestServeConsentAction_ConnectForwardsClientNameOnlyForAnonymousOptIn(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		optIn       bool
		anonymous   bool
		noClientID  bool
		noClientRow bool
		clientName  string
		want        string
	}{
		{name: "anonymous and opted in", optIn: true, anonymous: true, want: "Example Client"},
		{name: "anonymous without opt-in", optIn: false, anonymous: true, want: ""},
		{name: "signed-in subject shares its grant", optIn: true, anonymous: false, want: ""},
		{name: "no MCP client", optIn: true, anonymous: true, noClientID: true, want: ""},
		{name: "long name is capped before it is stored", optIn: true, anonymous: true, clientName: strings.Repeat("a", 64<<10), want: strings.Repeat("a", 256)},
		{name: "failed lookup only loses the label", optIn: true, anonymous: true, noClientRow: true, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, fx := seedMultiClientConsentEndpoint(t)
			_, err := remotesessions_repo.New(fx.ti.conn).UpdateRemoteSessionClient(ctx, remotesessions_repo.UpdateRemoteSessionClientParams{
				ID:                fx.clientA,
				ProjectID:         uuid.NullUUID{UUID: fx.projectID, Valid: true},
				ForwardClientName: pgtype.Bool{Bool: tc.optIn, Valid: true},
			})
			require.NoError(t, err)

			state, err := fx.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
			require.NoError(t, err)
			if !tc.noClientRow {
				_, err = usersessions_repo.New(fx.ti.conn).CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
					UserSessionIssuerID:     fx.shared,
					ClientID:                state.ClientID,
					ClientSecretHash:        pgtype.Text{String: "", Valid: false},
					ClientName:              cmp.Or(tc.clientName, "Example Client"),
					RedirectUris:            []string{"http://example.com/cb"},
					ClientSecretExpiresAt:   pgtype.Timestamptz{},
					TokenEndpointAuthMethod: "none",
					ClientJwks:              nil,
					ClientJwksUri:           pgtype.Text{String: "", Valid: false},
				})
				require.NoError(t, err)
			}
			if tc.noClientID {
				state.ClientID = ""
			}
			if tc.anonymous {
				subject := urn.NewAnonymousSubject(uuid.NewString())
				state.Subject = &subject
			}
			require.NoError(t, fx.ti.authnChallengeCache.Store(ctx, state))

			loc := postConnectAction(t, fx, fx.clientA)
			require.Equal(t, tc.want != "", loc.Query().Has("speakeasy_client_name"))
			require.Equal(t, tc.want, loc.Query().Get("speakeasy_client_name"))
			require.Equal(t, tc.want, mintedRemoteLoginState(t, ctx, fx, loc.Query().Get("state")).ClientName)
		})
	}
}

func TestServeConsentAction_ConnectWithoutDerivableResourceSendsNone(t *testing.T) {
	t.Parallel()

	ctx, fx := seedMultiClientConsentEndpoint(t)

	loc := postConnectAction(t, fx, fx.clientC)
	require.Equal(t, "age3328-c-as.example.com", loc.Host)
	_, hasResource := loc.Query()["resource"]
	require.False(t, hasResource, "a client with no derivable resource must send none — not the endpoint-level one")
	state := mintedRemoteLoginState(t, ctx, fx, loc.Query().Get("state"))
	require.Empty(t, state.Resource)
}

// A client whose attached upstreams disagree on URL derives "" — no resource
// is sent upstream and none is recorded on the login state.
func TestServeConsentAction_ConnectAmbiguousUpstreamsSendsNoResource(t *testing.T) {
	t.Parallel()

	ctx, fx := seedMultiClientConsentEndpoint(t)

	loc := postConnectAction(t, fx, fx.clientD)
	require.Equal(t, "age3328-d-as.example.com", loc.Host)
	_, hasResource := loc.Query()["resource"]
	require.False(t, hasResource, "distinct upstream URLs make derivation ambiguous — send no resource")
	state := mintedRemoteLoginState(t, ctx, fx, loc.Query().Get("state"))
	require.Empty(t, state.Resource)
}

// seedSharedUpstreamEndpoint seeds the real remote-backed topology: the
// endpoint's own server (upstream A) on the shared issuer, and a second
// issuer hosting upstream B. Every client bound to the endpoint therefore
// sees upstream A among its attached servers.
func seedSharedUpstreamEndpoint(t *testing.T, slug string) (context.Context, consentActionFixture, uuid.UUID) {
	t.Helper()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	shared := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	other := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	serverA := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, shared, slug+"-srv-a", consentUpstreamA+"/")
	attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, other, slug+"-srv-b", consentUpstreamB)

	endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, shared, slug)
	// As the endpoint resolves: server A, and the registered URL, verbatim.
	endpoint.McpServerID = conv.ToNullUUID(serverA)
	endpoint.UpstreamResource = consentUpstreamA + "/"
	seedPrincipalMCPConnectGrant(t, ctx, ti, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, subject.ID), serverA)

	return ctx, consentActionFixture{
		ti:        ti,
		endpoint:  endpoint,
		stateID:   stateID,
		projectID: projectID,
		orgID:     orgID,
		shared:    shared,
		subject:   subject,
		clientA:   uuid.Nil,
		clientB:   uuid.Nil,
		clientC:   uuid.Nil,
		clientD:   uuid.Nil,
	}, other
}

// AIM-362: the endpoint's only client, shared with a server on a different
// upstream, records the endpoint's upstream — not "", which no remote
// backend routes to and loops the consent page.
func TestServeConsentAction_ConnectSharedClientRecordsEndpointUpstream(t *testing.T) {
	t.Parallel()

	ctx, fx, _ := seedSharedUpstreamEndpoint(t, "aim362-sole")
	shared := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim362-sole", "")

	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, shared, "remote_session")
	loc := postConnectAction(t, fx, shared)
	require.Equal(t, consentUpstreamA+"/", loc.Query().Get("resource"))
	state := mintedRemoteLoginState(t, ctx, fx, loc.Query().Get("state"))
	require.Equal(t, consentUpstreamA+"/", state.Resource)
}

// An explicit offer pins the resource even when another provider serves it.
func TestServeConsentAction_ConnectSharedClientUsesItsExplicitOffer(t *testing.T) {
	t.Parallel()

	ctx, fx, _ := seedSharedUpstreamEndpoint(t, "aim362-owned")
	owner := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim362-owner", "")
	shared := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim362-shared", "")

	for _, id := range []uuid.UUID{owner, shared} {
		seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, id, "remote_session")
	}
	locOwner := postConnectAction(t, fx, owner)
	require.Equal(t, consentUpstreamA+"/", locOwner.Query().Get("resource"))

	locShared := postConnectAction(t, fx, shared)
	require.Equal(t, consentUpstreamA+"/", locShared.Query().Get("resource"))
	require.Equal(t, consentUpstreamA+"/", mintedRemoteLoginState(t, ctx, fx, locShared.Query().Get("state")).Resource)
}

// Two registrations may independently offer the same direct target.
func TestServeConsentAction_ConnectTwoOffersKeepTheSameTarget(t *testing.T) {
	t.Parallel()

	ctx, fx, _ := seedSharedUpstreamEndpoint(t, "aim362-two")
	first := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim362-first", "")
	second := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim362-second", "")

	for _, id := range []uuid.UUID{first, second} {
		seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, id, "remote_session")
		loc := postConnectAction(t, fx, id)
		require.Equal(t, consentUpstreamA+"/", loc.Query().Get("resource"))
	}
}

// A refused connect reads as what went wrong and agrees with the log, never that the MCP client isn't allowed.
func TestServeConsentAction_ConnectRefusalPage(t *testing.T) {
	t.Parallel()

	const generic = "Your MCP client couldn't connect to this MCP server. The connection could not be completed."
	for _, tc := range []struct {
		name     string
		offer    bool
		grant    bool
		disable  bool
		recorded mcpconnectionattempts.Code
		want     []string
	}{
		{name: "connection changed", offer: true, grant: true, disable: true, recorded: mcpconnectionattempts.CodeConnectionChanged, want: []string{generic, "Try connecting again from your MCP client."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestMCPService(t)
			rec := mcpconnectionattemptstest.New(t)
			ti.service.SetConnectionRecorder(rec.Recorder)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			require.NotNil(t, authCtx.ProjectID)
			projectID := *authCtx.ProjectID
			orgID := authCtx.ActiveOrganizationID

			slug := "refused-" + uuid.NewString()[:8]
			issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
			serverID := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, issuerID, slug, consentUpstreamA+"/")
			endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, issuerID, slug)
			endpoint.McpServerID = conv.ToNullUUID(serverID)
			endpoint.UpstreamResource = consentUpstreamA + "/"
			clientID := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, slug, "")
			if tc.offer {
				seedConsentAuthOffer(t, ctx, ti, orgID, projectID, serverID, clientID, "remote_session")
			}
			if tc.grant {
				seedPrincipalMCPConnectGrant(t, ctx, ti, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, subject.ID), serverID)
			}
			if tc.disable {
				require.NoError(t, testrepo.New(ti.conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: mcpservers.VisibilityDisabled, ID: serverID, ProjectID: projectID}))
			}

			form := url.Values{"state": {stateID}, "csrf_token": {"csrf-token"}, "action": {"connect"}, "client_id": {clientID.String()}}
			req := httptest.NewRequest(http.MethodPost, "/mcp/"+endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			oops.BrowserErrHandle(ti.logger, func(w http.ResponseWriter, r *http.Request) error {
				return ti.service.ServeConsentAction(w, r, endpoint)
			}).ServeHTTP(w, req)

			require.Equal(t, http.StatusForbidden, w.Code, "the status is unchanged")
			require.Empty(t, w.Header().Get("Location"))
			rec.RequireEnded(mcpconnectionattempts.StepProviderSignIn, tc.recorded)
			page := strings.ReplaceAll(strings.Join(strings.Fields(w.Body.String()), " "), "&#39;", "'")
			for _, want := range tc.want {
				require.Contains(t, page, want)
			}
			require.NotContains(t, page, "isn't allowed")
			require.NotContains(t, page, "problem on our side")
		})
	}
}

// A failed dashboard reauthentication names the dashboard, not an MCP client, as where to try again.
func TestRemoteLoginCallback_DashboardReauthenticationRefusalPage(t *testing.T) {
	t.Parallel()

	ctx, fx, _ := seedChainedConsentEndpoint(t, "reauth-refused-"+uuid.NewString()[:6])
	state, err := fx.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	state.FirstParty = true
	state.ReauthenticateClientID = fx.clientA
	require.NoError(t, fx.ti.authnChallengeCache.Store(ctx, state))
	authorization := postConnectAction(t, fx, fx.clientA)

	callback := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mcp/remote_login_callback?error=invalid_client&state="+url.QueryEscape(authorization.Query().Get("state")), nil)
	w := httptest.NewRecorder()
	oops.BrowserErrHandle(fx.ti.logger, fx.ti.service.HandleRemoteLoginCallback).ServeHTTP(w, callback)

	require.Equal(t, http.StatusUnauthorized, w.Code, "the status is unchanged")
	page := strings.ReplaceAll(strings.Join(strings.Fields(w.Body.String()), " "), "&#39;", "'")
	require.Contains(t, page, "Speakeasy dashboard")
	require.Contains(t, page, "Close this tab and try again from the Speakeasy dashboard.")
	require.Contains(t, page, "You can close this tab.")
	require.NotContains(t, page, "Return to dashboard", "navigating the popup would strand the dashboard's next attempt")
	require.NotContains(t, page, "Try connecting again from your MCP client")
	require.NotContains(t, page, "start again from your MCP client")
}

// A derivation failure must fail the connect closed: error out before any
// upstream redirect or login state exists.
func TestServeConsentAction_ConnectDerivationErrorFailsClosed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithPoolConfig(t, testenv.NewLogger(t), testenv.NewMeterProvider(t),
		&mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{}, nil,
		func(config *pgxpool.Config) {
			config.ConnConfig.Tracer = queryFailureTracer{query: "ListOrganizationMcpServersForClients", hits: nil}
		}, mcp.MetaRuntimeConfig{})
	_, fx := seedMultiClientConsentEndpointWithService(t, ctx, ti)

	form := url.Values{}
	form.Set("state", fx.stateID)
	form.Set("csrf_token", "csrf-token")
	form.Set("action", "connect")
	form.Set("client_id", fx.clientA.String())
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	err := fx.ti.service.ServeConsentAction(w, req, fx.endpoint)
	require.Error(t, err)
	require.ErrorContains(t, err, "derive client resource for the Authorization Server")
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnexpected, oopsErr.Code)
	require.Empty(t, w.Header().Get("Location"), "fail closed: no upstream redirect may be minted")
}

// A connect to an authorization server with no authorization endpoint is a 400
// that names the problem, and mints no upstream redirect.
// A service whose provider offers no browser sign-in can't be connected, so a
// click returns to the page, which says to ask the administrator.
func TestServeConsentAction_ConnectWithoutAuthorizationEndpointReturnsToThePage(t *testing.T) {
	t.Parallel()

	ctx, fx := seedMultiClientConsentEndpoint(t)

	q := remotesessions_repo.New(fx.ti.conn)
	rsi, err := q.CreateRemoteSessionIssuer(ctx, remotesessions_repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         uuid.NullUUID{UUID: fx.projectID, Valid: true},
		Slug:                              "noauthz-rsi",
		Issuer:                            "https://noauthz-as.example.com",
		TokenEndpoint:                     conv.ToPGText("https://noauthz-as.example.com/token"),
		ScopesSupported:                   []string{},
		GrantTypesSupported:               []string{"authorization_code"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		CodeChallengeMethodsSupported:     []string{"S256"},
	})
	require.NoError(t, err)
	rsc, err := q.CreateRemoteSessionClient(ctx, remotesessions_repo.CreateRemoteSessionClientParams{
		ProjectID:             conv.ToNullUUID(fx.projectID),
		OrganizationID:        conv.ToPGTextEmpty(fx.orgID),
		RemoteSessionIssuerID: rsi.ID,
		ClientID:              "noauthz-external-client",
		ClientIDIssuedAt:      pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	require.NoError(t, err)
	seedConsentSignInPlacement(t, ctx, fx.ti, fx.shared, rsc.ID)

	form := url.Values{}
	form.Set("state", fx.stateID)
	form.Set("csrf_token", "csrf-token")
	form.Set("action", "connect")
	form.Set("client_id", rsc.ID.String())
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	require.NoError(t, fx.ti.service.ServeConsentAction(w, req, fx.endpoint))
	require.Equal(t, http.StatusSeeOther, w.Code)
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	require.Empty(t, loc.Host, "no sign-in starts")
	require.Equal(t, fx.stateID, loc.Query().Get("state"))
}

// consentExchangeCapture records the resource param of a token POST.
type consentExchangeCapture struct {
	HasResource bool
	Resource    string
}

// newConsentExchangeAS is a live fake authorization server: its /token
// endpoint captures the RFC 8707 resource and returns a token pair.
func newConsentExchangeAS(t *testing.T, captured *atomic.Value, accessToken string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/token" || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "authorization_code" {
			http.NotFound(w, r)
			return
		}
		_, has := r.PostForm["resource"]
		captured.Store(consentExchangeCapture{HasResource: has, Resource: r.PostForm.Get("resource")})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"` + accessToken + `","token_type":"Bearer","expires_in":3600,"refresh_token":"rt-` + accessToken + `"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newConsentCallbackManager builds a ChallengeManager over the mcp test
// instance's own db/enc/cache so it can finish flows the service started.
func newConsentCallbackManager(t *testing.T, ti *testInstance) *remotesessions.ChallengeManager {
	t.Helper()
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	return remotesessions.NewChallengeManager(ti.logger, testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), ti.conn, ti.enc, policy, nil, ti.cacheAdapter, ti.serverURL, remotesessions.WithTypedAuthorizationValidator(ti.service.ValidateRemoteLoginTypedAuthorization), remotesessions.WithClientSecrets(clientsecretstest.New(t, ti.conn, ti.enc)), remotesessions.WithUpstreamTokens(upstreamtokenstest.New(t, ti.conn, ti.enc)))
}

// completeRemoteLogin drives the code-exchange callback for one authorize
// redirect, as the upstream AS would after the user approves.
func completeRemoteLogin(t *testing.T, mgr *remotesessions.ChallengeManager, loc *url.URL) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/mcp/remote_login_callback?state="+url.QueryEscape(loc.Query().Get("state"))+"&code=fake-code", nil)
	w := httptest.NewRecorder()
	require.NoError(t, mgr.HandleRemoteLoginCallback(w, req))
	require.Equal(t, http.StatusSeeOther, w.Code)
}

// The AGE-3328 routing-poison regression: two clients with distinct upstreams
// connected through ONE endpoint must each exchange with, persist, and serve
// their own resource — never a shared or endpoint-level one.
func TestServeConsentAction_MultiBindingExchangePersistsPerClientResource(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	shared := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	issuerA := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	issuerB := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	serverA := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, issuerA, "age3328-x-srv-a", consentUpstreamA)
	serverB := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, issuerB, "age3328-x-srv-b", consentUpstreamB)

	var postedA, postedB atomic.Value
	asA := newConsentExchangeAS(t, &postedA, "exchanged-a")
	asB := newConsentExchangeAS(t, &postedB, "exchanged-b")
	clientA := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "age3328-xa", asA.URL)
	clientB := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "age3328-xb", asB.URL)

	seedConsentSignInPlacement(t, ctx, ti, shared, clientA, clientB)
	associateServerRegistration(t, ctx, ti.conn, orgID, projectID, serverA, clientA)
	associateServerRegistration(t, ctx, ti.conn, orgID, projectID, serverB, clientB)

	endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, shared, "age3328-exchange")
	fx := consentActionFixture{
		ti:        ti,
		endpoint:  endpoint,
		stateID:   stateID,
		projectID: projectID,
		orgID:     orgID,
		shared:    shared,
		subject:   subject,
		clientA:   clientA,
		clientB:   clientB,
		clientC:   uuid.Nil,
		clientD:   uuid.Nil,
	}

	mgr := newConsentCallbackManager(t, ti)
	completeRemoteLogin(t, mgr, postConnectAction(t, fx, clientA))
	completeRemoteLogin(t, mgr, postConnectAction(t, fx, clientB))

	// Each code exchange carried its own client's resource.
	require.Equal(t, consentExchangeCapture{HasResource: true, Resource: consentUpstreamA}, postedA.Load())
	require.Equal(t, consentExchangeCapture{HasResource: true, Resource: consentUpstreamB}, postedB.Load())

	// Each credential row persisted its own resource.
	q := remotesessions_repo.New(ti.conn)
	sessA, err := q.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientA})
	require.NoError(t, err)
	require.Equal(t, consentUpstreamA, sessA.Resource.String)
	sessB, err := q.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientB})
	require.NoError(t, err)
	require.Equal(t, consentUpstreamB, sessB.Resource.String)

	// The routing layer serves both, each token qualified by its own resource.
	tokens, err := mgr.ResolveAccessTokens(ctx, remotesessions.RefreshAttribution{}, projectID, orgID, shared, subject)
	require.NoError(t, err)
	require.Len(t, tokens, 2)
	byClient := map[uuid.UUID]remotesessions.UpstreamToken{}
	for _, tok := range tokens {
		byClient[tok.RemoteSessionClientID] = tok
	}
	require.Equal(t, "exchanged-a", byClient[clientA].Token)
	require.Equal(t, consentUpstreamA, byClient[clientA].Resource)
	require.Equal(t, "exchanged-b", byClient[clientB].Token)
	require.Equal(t, consentUpstreamB, byClient[clientB].Resource)
}

// GRW-253: an upstream that publishes its RFC 9728 resource with a trailing
// slash and matches the RFC 8707 resource exactly rejects a trimmed one. The
// registered URL reaches the authorize and token legs, and the grant, exactly
// as registered; one registered without a trailing slash never gains one.
func TestServeConsentAction_ConnectSendsRegisteredResourceVerbatim(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		slug     string
		resource string
	}{
		{name: "trailing slash kept", slug: "grw253-slash", resource: "https://upstream-exact.example.com/"},
		{name: "no trailing slash added", slug: "grw253-bare", resource: "https://upstream-exact.example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestMCPService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			require.NotNil(t, authCtx.ProjectID)
			projectID := *authCtx.ProjectID
			orgID := authCtx.ActiveOrganizationID

			shared := createUserSessionIssuer(t, ctx, ti.conn, projectID)
			server := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, shared, tc.slug+"-srv", tc.resource)

			var posted atomic.Value
			as := newConsentExchangeAS(t, &posted, "exchanged-"+tc.slug)
			clientID := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, tc.slug, as.URL)
			associateServerRegistration(t, ctx, ti.conn, orgID, projectID, server, clientID)

			endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, shared, tc.slug+"-consent")
			fx := consentActionFixture{
				ti:        ti,
				endpoint:  endpoint,
				stateID:   stateID,
				projectID: projectID,
				orgID:     orgID,
				shared:    shared,
				subject:   subject,
				clientA:   clientID,
				clientB:   uuid.Nil,
				clientC:   uuid.Nil,
				clientD:   uuid.Nil,
			}

			loc := postConnectAction(t, fx, clientID)
			require.Equal(t, tc.resource, loc.Query().Get("resource"), "authorize leg")

			completeRemoteLogin(t, newConsentCallbackManager(t, ti), loc)
			require.Equal(t, consentExchangeCapture{HasResource: true, Resource: tc.resource}, posted.Load(), "token leg")

			sess, err := remotesessions_repo.New(ti.conn).GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientID})
			require.NoError(t, err)
			require.Equal(t, tc.resource, sess.Resource.String, "refresh replays the recorded resource")
		})
	}
}

// ResourceOwners is the ownership surfaces without a challenge manager read
// (Okta readiness): the owning sibling owns the upstream, the shared client
// does not, matching what the connect arm sends.
func TestResourceOwners_MatchesConnectOwnership(t *testing.T) {
	t.Parallel()

	ctx, fx, _ := seedSharedUpstreamEndpoint(t, "aim431-owners")
	owner := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim431-owner", "")
	shared := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim431-shared", "")

	_, err := authclientfixtures.New(fx.ti.conn).SeedAssociationFixture(ctx, authclientfixtures.SeedAssociationFixtureParams{
		ProjectID: fx.projectID, OrganizationID: fx.orgID,
		McpServerID: fx.endpoint.McpServerID.UUID, RemoteSessionClientID: owner,
	})
	require.NoError(t, err)
	owners, err := remotesessions.ResourceOwners(ctx, fx.ti.conn, fx.projectID, fx.orgID, fx.shared, consentUpstreamA, false)
	require.NoError(t, err)
	require.True(t, owners[owner])
	require.NotContains(t, owners, shared, "a junction-only registration is not a candidate")

	// The batch answers per server from one listing and one attachment load,
	// and only for projects in the caller's organization.
	here, elsewhere := uuid.New(), uuid.New()
	batch, err := remotesessions.ResourceOwnersForServers(ctx, fx.ti.conn, fx.orgID, []remotesessions.ResourceOwnerQuery{
		{ServerID: here, ProjectID: fx.projectID, UserSessionIssuerID: fx.shared, Upstream: consentUpstreamA},
		{ServerID: elsewhere, ProjectID: fx.projectID, UserSessionIssuerID: fx.shared, Upstream: consentUpstreamA},
	}, false)
	require.NoError(t, err)
	require.Equal(t, owners, batch[here])
	require.Equal(t, owners, batch[elsewhere])
	foreign, err := remotesessions.ResourceOwnersForServers(ctx, fx.ti.conn, "org-not-"+fx.orgID, []remotesessions.ResourceOwnerQuery{
		{ServerID: here, ProjectID: fx.projectID, UserSessionIssuerID: fx.shared, Upstream: consentUpstreamA},
	}, false)
	require.NoError(t, err)
	require.Empty(t, foreign[here], "another organization's caller sees no clients")
}
