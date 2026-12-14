package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	access_repo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	metamcp_repo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projects_repo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	remotemcp_repo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	tunneledmcp_repo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
)

// consentTestTenant reads the project and organization the test service's auth
// context was seeded with.
func consentTestTenant(t *testing.T, ctx context.Context) (uuid.UUID, string) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	return *authCtx.ProjectID, authCtx.ActiveOrganizationID
}

// clientRemoteIssuerID reads back the remote_session_issuer a seeded client
// authenticates against, so a member can be stamped with the same row. Row
// identity is what the lookup matches on, not the issuer URL.
func clientRemoteIssuerID(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, organizationID string, clientID uuid.UUID) uuid.UUID {
	t.Helper()
	client, err := remotesessions_repo.New(conn).GetRemoteSessionClientByID(ctx, remotesessions_repo.GetRemoteSessionClientByIDParams{
		ID:             clientID,
		ProjectID:      projectID,
		OrganizationID: organizationID,
	})
	require.NoError(t, err)
	return client.RemoteSessionClient.RemoteSessionIssuerID
}

// seededMetaMember identifies a seeded member so a test can disable, detach, or
// tombstone it after the fact.
type seededMetaMember struct {
	mcpServerID    uuid.UUID
	remoteServerID uuid.UUID
	memberID       uuid.UUID
}

// createMetaMember attaches a remote-backed member to metaServerID, carrying
// both its own inbound session issuer and the outbound session issuer its upstream
// authenticates against — the pair the dropped exclusivity CHECK forbade.
func createMetaMember(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, metaServerID uuid.UUID, slug, serverURL string, remoteIssuerID uuid.NullUUID, sortOrder int32) seededMetaMember {
	t.Helper()
	return createMetaMemberWithVisibility(t, ctx, conn, projectID, metaServerID, slug, serverURL, remoteIssuerID, sortOrder, "public")
}

func createMetaMemberWithVisibility(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, metaServerID uuid.UUID, slug, serverURL string, remoteIssuerID uuid.NullUUID, sortOrder int32, visibility string) seededMetaMember {
	t.Helper()
	return createMetaMemberWithUpstreamIn(t, ctx, conn, projectID, projectID, metaServerID, slug, serverURL, remoteIssuerID, sortOrder, visibility)
}

// createMetaMemberWithUpstreamIn puts the member's remote_mcp_servers row in
// upstreamProjectID, normally its own project. Pointing it elsewhere reproduces
// a cross-tenant upstream: remote_mcp_server_id is a single-column FK, so
// nothing in the schema requires the two projects to agree.
func createMetaMemberWithUpstreamIn(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, upstreamProjectID, metaServerID uuid.UUID, slug, serverURL string, remoteIssuerID uuid.NullUUID, sortOrder int32, visibility string) seededMetaMember {
	t.Helper()

	remoteServer, err := remotemcp_repo.New(conn).CreateServer(ctx, remotemcp_repo.CreateServerParams{
		ID:            uuid.New(),
		ProjectID:     upstreamProjectID,
		TransportType: "sse",
		Url:           serverURL,
	})
	require.NoError(t, err)

	mcpServer, err := mcpservers_repo.New(conn).CreateMCPServer(ctx, mcpservers_repo.CreateMCPServerParams{
		ID:                  uuid.New(),
		ProjectID:           projectID,
		Name:                conv.ToPGText(slug),
		Slug:                conv.ToPGText(slug),
		RemoteMcpServerID:   conv.ToNullUUID(remoteServer.ID),
		Visibility:          visibility,
		UserSessionIssuerID: conv.ToNullUUID(createUserSessionIssuer(t, ctx, conn, projectID)),
	})
	require.NoError(t, err)
	stampRemoteSessionIssuer(t, ctx, conn, projectID, mcpServer.ID, remoteIssuerID)

	return seededMetaMember{
		mcpServerID:    mcpServer.ID,
		remoteServerID: remoteServer.ID,
		memberID:       attachMetaMemberRow(t, ctx, conn, projectID, metaServerID, mcpServer.ID, sortOrder),
	}
}

// createSiblingProject creates a second project in the same organization, so a
// test can plant a row that only the query's project predicates keep out.
func createSiblingProject(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) uuid.UUID {
	t.Helper()
	slug := "aim87-sibling-" + uuid.NewString()[:8]
	project, err := projects_repo.New(conn).CreateProject(ctx, projects_repo.CreateProjectParams{
		Name:           slug,
		Slug:           slug,
		OrganizationID: organizationID,
	})
	require.NoError(t, err)
	return project.ID
}

// seedMetaMemberConnectGrant grants mcp:connect on one member to every user
// in the organization — the principal a consent subject resolves through, since
// the subject is a session user and a grant on its own URN would never load.
func seedMetaMemberConnectGrant(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, mcpServerID uuid.UUID) {
	t.Helper()
	selectors, err := authz.NewSelector(authz.ScopeMCPConnect, mcpServerID.String()).MarshalJSON()
	require.NoError(t, err)
	_, err = access_repo.New(conn).UpsertPrincipalGrant(ctx, access_repo.UpsertPrincipalGrantParams{
		OrganizationID: organizationID,
		PrincipalUrn:   authz.AllUsersPrincipal(),
		Scope:          string(authz.ScopeMCPConnect),
		Selectors:      selectors,
	})
	require.NoError(t, err)
}

// stampRemoteSessionIssuer writes the column the way the binding resync does,
// after creation, since a new server has no client bindings yet. Insists it
// landed on exactly one row: a stamp that matched nothing would leave a negative
// test asserting the absence of a member it never created.
func stampRemoteSessionIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, mcpServerID uuid.UUID, remoteIssuerID uuid.NullUUID) {
	t.Helper()
	if !remoteIssuerID.Valid {
		return
	}
	stamped, err := testrepo.New(conn).SetMCPServerRemoteSessionIssuerFixture(ctx, testrepo.SetMCPServerRemoteSessionIssuerFixtureParams{
		RemoteSessionIssuerID: remoteIssuerID,
		ID:                    mcpServerID,
		ProjectID:             projectID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), stamped, "the issuer stamp must land on exactly one live server")
}

// createTunneledMetaMember attaches a tunneled member stamped with an issuer.
// Its upstream resource is the recorded resource identifier — empty
// resourceIdentifier records none, so the member claims its issuer's
// credential but qualifies it to nothing.
func createTunneledMetaMember(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, metaServerID uuid.UUID, slug, resourceIdentifier string, remoteIssuerID uuid.NullUUID, sortOrder int32) seededMetaMember {
	t.Helper()

	tunneled, err := tunneledmcp_repo.New(conn).CreateServer(ctx, tunneledmcp_repo.CreateServerParams{
		ID:                 uuid.New(),
		ProjectID:          projectID,
		Name:               slug,
		KeyHash:            "hash-" + slug,
		KeyPrefix:          "pfx",
		ResourceIdentifier: conv.ToPGTextEmpty(resourceIdentifier),
	})
	require.NoError(t, err)

	mcpServer, err := mcpservers_repo.New(conn).CreateMCPServer(ctx, mcpservers_repo.CreateMCPServerParams{
		ID:                  uuid.New(),
		ProjectID:           projectID,
		Name:                conv.ToPGText(slug),
		Slug:                conv.ToPGText(slug),
		TunneledMcpServerID: conv.ToNullUUID(tunneled.ID),
		Visibility:          "public",
		UserSessionIssuerID: conv.ToNullUUID(createUserSessionIssuer(t, ctx, conn, projectID)),
	})
	require.NoError(t, err)
	stampRemoteSessionIssuer(t, ctx, conn, projectID, mcpServer.ID, remoteIssuerID)

	return seededMetaMember{
		mcpServerID:    mcpServer.ID,
		remoteServerID: uuid.Nil,
		memberID:       attachMetaMemberRow(t, ctx, conn, projectID, metaServerID, mcpServer.ID, sortOrder),
	}
}

func attachMetaMemberRow(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, metaServerID, mcpServerID uuid.UUID, sortOrder int32) uuid.UUID {
	t.Helper()
	member, err := metamcp_repo.New(conn).CreateMetaMCPMember(ctx, metamcp_repo.CreateMetaMCPMemberParams{
		ProjectID:       projectID,
		MetaMcpServerID: metaServerID,
		McpServerID:     mcpServerID,
		SortOrder:       sortOrder,
	})
	require.NoError(t, err)
	return member.ID
}

// createMetaServer creates the meta_mcp_servers row a meta MCP endpoint
// resolves through.
func createMetaServer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, organizationID, name string, userSessionIssuerID uuid.UUID) uuid.UUID {
	t.Helper()
	metaServer, err := metamcp_repo.New(conn).CreateMetaMCPServer(ctx, metamcp_repo.CreateMetaMCPServerParams{
		OrganizationID:      organizationID,
		ProjectID:           projectID,
		Name:                name,
		UserSessionIssuerID: conv.ToNullUUID(userSessionIssuerID),
	})
	require.NoError(t, err)
	return metaServer.ID
}

// seedMetaConsentEndpoint builds a meta MCP endpoint over one shared user
// session issuer, so every client the consent screen offers hangs off the
// meta MCP rather than a member — which is why the stored derivation finds
// nothing and the member lookup has to answer.
func seedMetaConsentEndpoint(t *testing.T, slug string) (context.Context, consentActionFixture, uuid.UUID) {
	t.Helper()

	ctx, ti := newTestMCPService(t)
	return seedMetaConsentEndpointWithService(t, ctx, ti, slug)
}

func seedMetaConsentEndpointWithService(t *testing.T, ctx context.Context, ti *testInstance, slug string) (context.Context, consentActionFixture, uuid.UUID) {
	t.Helper()
	projectID, orgID := consentTestTenant(t, ctx)

	shared := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	metaServerID := createMetaServer(t, ctx, ti.conn, projectID, orgID, slug, shared)
	endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, shared, slug)
	endpoint.MetaMcpServerID = conv.ToNullUUID(metaServerID)
	seedUserMCPConnectGrant(t, ctx, ti.conn, orgID, subject.ID, metaServerID.String())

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
	}, metaServerID
}

// The member that offers the connecting registration qualifies the credential.
// seedAuthorizedMetaConsentOffer creates a typed offer and grants its consent
// subject access. Public visibility alone does not admit a represented user.
func seedAuthorizedMetaConsentOffer(t *testing.T, ctx context.Context, fx consentActionFixture, member seededMetaMember, clientID uuid.UUID) {
	t.Helper()
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, member.mcpServerID, clientID, "remote_session")
	seedUserMCPConnectGrant(t, ctx, fx.ti.conn, fx.orgID, fx.subject.ID, member.mcpServerID.String())
}

func TestServeConsentAction_MetaMCPConnectResolvesMemberByTypedOffer(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-lookup-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-lookup", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	const matched = "https://matched.example.com/mcp"
	match := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-lookup-match", matched, conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, match, clientID)
	// A sibling that offers a different registration must not be chosen.
	other := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-lookup-other", "")
	otherIssuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, other)
	sibling := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-lookup-sibling", "https://sibling.example.com/mcp", conv.ToNullUUID(otherIssuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, sibling, other)

	loc := postConnectAction(t, fx, clientID)
	require.Equal(t, matched, loc.Query().Get("resource"), "the credential must be qualified to the member that offers its registration")
	require.Equal(t, matched, mintedRemoteLoginState(t, ctx, fx, loc.Query().Get("state")).Resource, "and the resolved member must survive onto the login state")
}

// A member with no derived authorization server is associated with no
// gateway client, so the gateway offers none for it.
func TestServeConsentAction_MetaMCPConnectRefusesAClientNoMemberIsAssociatedWith(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-null-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-null", "")
	createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-null-member", "https://unstamped.example.com/mcp", uuid.NullUUID{}, 0)

	requireConnectRefused(t, fx, clientID, "a member with no derived authorization server is associated with no client, rather than with every one")
}

// A hosted member must explicitly place the registration. A sign-in issuer
// link on its own does not authorize the gateway to start a hosted login.
func TestServeConsentAction_MetaMCPConnectAllowsAClientOnlyAHostedMemberUses(t *testing.T) {
	t.Parallel()
	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-hosted-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-hosted", "")
	hosted := seedHostedMetaMember(t, ctx, fx.ti, metaServerID, "Hosted", 0, "public")
	requireConnectRefused(t, fx, clientID, "an issuer link alone cannot authorize a hosted login")
	_, err := authclientbackfill.New(fx.ti.conn).SeedAssociationFixture(ctx, authclientbackfill.SeedAssociationFixtureParams{
		ProjectID: fx.projectID, OrganizationID: fx.orgID, McpServerID: hosted.serverID, RemoteSessionClientID: clientID,
	})
	require.NoError(t, err)
	target := postConnectAction(t, fx, clientID)
	require.False(t, target.Query().Has("resource"), "the hosted member does not borrow a resource")
}

// One registration serving members at two different resources is ambiguous:
// a typed login must identify one server, rather than mint an unqualified grant.
func TestServeConsentAction_MetaMCPConnectRejectsSharedRegistrationAcrossResources(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-shared-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-shared", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	memberA := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-shared-a", "https://shared-a.example.com/mcp", conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberA, clientID)
	memberB := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-shared-b", "https://shared-b.example.com/mcp", conv.ToNullUUID(issuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberB, clientID)

	// The page's re-check asks the same member resolution and returns to the page before any sign-in.
	requireBackToPage(t, fx, postCardAction(t, fx, "connect", clientID))
}

// An ambiguous typed offer cannot fall back to a server outside the gateway.
func TestServeConsentAction_MetaMCPConnectAmbiguityDoesNotFallBack(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-ambig-fb-gw")

	// A member-owned issuer that the stored derivation can resolve on its own.
	memberIssuer := createUserSessionIssuer(t, ctx, fx.ti.conn, fx.projectID)
	outsideServerID := attachConsentRemoteMcpServer(t, ctx, fx.ti.conn, fx.projectID, memberIssuer, "aim87-ambig-fb-srv", consentUpstreamA)

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-ambig-fb", "")
	require.NoError(t, testrepo.New(fx.ti.conn).InsertMCPServerRemoteSessionClientFixture(ctx, testrepo.InsertMCPServerRemoteSessionClientFixtureParams{
		ProjectID: fx.projectID, OrganizationID: fx.orgID, McpServerID: outsideServerID, RemoteSessionClientID: clientID,
	}))
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	requireConnectRefused(t, fx, clientID, "a server outside the gateway never qualifies a gateway credential")

	// Now two members behind that one authorization server.
	memberA := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-ambig-fb-a", "https://ambig-a.example.com/mcp", conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberA, clientID)
	memberB := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-ambig-fb-b", "https://ambig-b.example.com/mcp", conv.ToNullUUID(issuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberB, clientID)

	// The page's re-check asks the same member resolution and returns to the page before any sign-in.
	requireBackToPage(t, fx, postCardAction(t, fx, "connect", clientID))
}

// A member the caller cannot see offers its client to nobody, and nothing
// outside the gateway qualifies the client on that member's behalf.
func TestServeConsentAction_MetaMCPConnectInvisibleMemberQualifiesNothing(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-invis-gw")

	memberIssuer := createUserSessionIssuer(t, ctx, fx.ti.conn, fx.projectID)
	outsideServerID := attachConsentRemoteMcpServer(t, ctx, fx.ti.conn, fx.projectID, memberIssuer, "aim87-invis-srv", consentUpstreamA)

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-invis", "")
	require.NoError(t, testrepo.New(fx.ti.conn).InsertMCPServerRemoteSessionClientFixture(ctx, testrepo.InsertMCPServerRemoteSessionClientFixtureParams{
		ProjectID: fx.projectID, OrganizationID: fx.orgID, McpServerID: outsideServerID, RemoteSessionClientID: clientID,
	}))
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	requireConnectRefused(t, fx, clientID, "a server outside the gateway never qualifies a gateway credential")

	invisible := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-invis-member", "https://invisible.example.com/mcp", conv.ToNullUUID(issuerID), 0, "private")
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, invisible.mcpServerID, clientID, "remote_session")

	requireConnectBackToPage(t, fx, clientID, "a member the subject cannot see offers nothing, so nothing weaker may qualify the client")
}

// Two members fronting one URL are one routing destination, so they collapse
// rather than reading as ambiguous: routeUpstreamToken keys on the URL.
func TestServeConsentAction_MetaMCPConnectMembersSharingOneURLCollapse(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-dupe-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-dupe", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	const upstream = "https://dupe.example.com/mcp"
	memberA := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-dupe-a", upstream, conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberA, clientID)
	// The trailing slash is the same destination once routing trims it.
	memberB := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-dupe-b", upstream+"/", conv.ToNullUUID(issuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberB, clientID)

	require.Equal(t, upstream, postConnectAction(t, fx, clientID).Query().Get("resource"))
}

// A member the caller cannot connect to must neither claim their credential —
// the resolved URL is echoed back and sent to the authorization server — nor
// contest the claim of a member they can reach.
func TestServeConsentAction_MetaMCPConnectExcludesMembersTheSubjectCannotConnectTo(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-rbac-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-rbac", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	// Private, and the consent subject holds no mcp:connect on it. A denial, not a
	// missing AuthContext: a genuinely anonymous subject would carry none and
	// Require would answer CodeUnauthorized, which fails the consent instead of
	// excluding the member. Unreachable here — a meta endpoint always has an issuer,
	// so /authorize forces the IDP first.
	private := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-rbac-private", "https://private.example.com/mcp", conv.ToNullUUID(issuerID), 0, "private")
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, private.mcpServerID, clientID, "remote_session")

	requireConnectBackToPage(t, fx, clientID, "an unreachable member must not claim the credential")

	// A reachable member offering the same client does resolve, so the
	// ungranted member neither claims the client nor makes it ambiguous.
	public := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-rbac-public", "https://public.example.com/mcp", conv.ToNullUUID(issuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, public, clientID)
	require.Equal(t, "https://public.example.com/mcp", postConnectAction(t, fx, clientID).Query().Get("resource"))
}

// The exclusion above is per-subject, not a blanket refusal of private members:
// a subject that does hold mcp:connect has that member qualify its credential,
// and an unreachable private sibling neither claims it nor makes it ambiguous.
func TestServeConsentAction_MetaMCPConnectResolvesAPrivateMemberTheSubjectCanConnectTo(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-grant-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-grant", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	const granted = "https://granted.example.com/mcp"
	reachable := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-grant-reachable", granted, conv.ToNullUUID(issuerID), 0, "private")
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, reachable.mcpServerID, clientID, "remote_session")
	// Behind the same authorization server and left ungranted, so it stays
	// unreachable throughout and must never contest the claim of the member the
	// subject can reach.
	unreachable := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-grant-unreachable", "https://ungranted.example.com/mcp", conv.ToNullUUID(issuerID), 1, "private")
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, unreachable.mcpServerID, clientID, "remote_session")

	requireConnectBackToPage(t, fx, clientID, "neither member is reachable yet, so the grant below is what changes the answer")

	seedMetaMemberConnectGrant(t, ctx, fx.ti.conn, fx.orgID, reachable.mcpServerID)

	loc := postConnectAction(t, fx, clientID)
	require.Equal(t, granted, loc.Query().Get("resource"), "a private member the subject holds mcp:connect on must qualify the credential")
	require.Equal(t, granted, mintedRemoteLoginState(t, ctx, fx, loc.Query().Get("state")).Resource)
}

// The member associated with the client decides the resource, even when a
// server outside the gateway would derive one of its own for that client.
func TestServeConsentAction_MetaMCPConnectAssociatedMemberDecidesTheResource(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-precedence-gw")

	memberIssuer := createUserSessionIssuer(t, ctx, fx.ti.conn, fx.projectID)
	fallback := attachConsentRemoteMcpServer(t, ctx, fx.ti.conn, fx.projectID, memberIssuer, "aim87-precedence-srv", consentUpstreamA)

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-precedence", "")
	associateServerRegistration(t, ctx, fx.ti.conn, fx.orgID, fx.projectID, fallback, clientID)
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	// Without a member associated with the client the gateway refuses it,
	// even though a server outside the gateway would derive a resource.
	requireConnectRefused(t, fx, clientID, "a server outside the gateway never qualifies a gateway credential")

	const claimed = "https://claimed.example.com/mcp"
	member := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-precedence-member", claimed, conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, member, clientID)

	loc := postConnectAction(t, fx, clientID)
	require.Equal(t, claimed, loc.Query().Get("resource"), "the member associated with the client decides the resource")
	require.Equal(t, claimed, mintedRemoteLoginState(t, ctx, fx, loc.Query().Get("state")).Resource,
		"and the claim must survive onto the login state, not just the redirect")
}

// A disabled member does not exist for the serving path, so it must not
// qualify a credential even if the subject still holds mcp:connect.
func TestServeConsentAction_MetaMCPConnectIgnoresDisabledMembers(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-disabled-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-disabled", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	member := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-disabled-member", "https://disabled.example.com/mcp", conv.ToNullUUID(issuerID), 0, "disabled")
	seedAuthorizedMetaConsentOffer(t, ctx, fx, member, clientID)

	requireConnectRefused(t, fx, clientID, "a disabled member must not qualify a credential")
}

// An unknown visibility must fail closed. The query excludes only the value it
// names, so a visibility added later reaches the authorization switch, and
// admitting it there would let a member nobody can evaluate claim a credential.
func TestServeConsentAction_MetaMCPConnectIgnoresUnknownVisibility(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-unknown-vis-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-unknown-vis", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	// mcp_servers.visibility is only constrained to be non-empty, so a value
	// outside the known set is storable exactly as a future migration would
	// introduce one.
	member := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-unknown-vis-member", "https://unknown-visibility.example.com/mcp", conv.ToNullUUID(issuerID), 0, "unlisted")
	seedAuthorizedMetaConsentOffer(t, ctx, fx, member, clientID)

	requireConnectRefused(t, fx, clientID, "a visibility the authorization switch cannot evaluate must not qualify a credential")
}

// The upstream URL must come from this project's own remote server row.
// remote_mcp_server_id is a single-column FK, so the schema permits a member
// pointing at another tenant's upstream and only the lookup's project predicate
// keeps that URL out of a credential's resource.
func TestServeConsentAction_MetaMCPConnectIgnoresAnotherProjectsUpstream(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-tenancy-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-tenancy", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	sibling := createSiblingProject(t, ctx, fx.ti.conn, fx.orgID)
	foreign := createMetaMemberWithUpstreamIn(t, ctx, fx.ti.conn, fx.projectID, sibling, metaServerID, "aim87-tenancy-foreign", "https://another-tenant.example.com/mcp", conv.ToNullUUID(issuerID), 0, "public")
	seedAuthorizedMetaConsentOffer(t, ctx, fx, foreign, clientID)

	requireConnectRefused(t, fx, clientID, "an upstream row owned by another project must not qualify this project's credential")

	// The same member with its upstream in this project does resolve, so the
	// exclusion above was the project predicate and not the stamp or the join.
	mine := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-tenancy-mine", "https://mine.example.com/mcp", conv.ToNullUUID(issuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, mine, clientID)
	require.Equal(t, "https://mine.example.com/mcp", postConnectAction(t, fx, clientID).Query().Get("resource"))
}

// Soft deletes on either side of the member join must stop it from qualifying
// credentials: the mcp_servers row (membership rows survive server deletion)
// and the remote_mcp_servers row each carry their own tombstone.
func TestServeConsentAction_MetaMCPConnectIgnoresTombstonedRows(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-dead-rows-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-dead-rows", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	const upstreamA = "https://dead-srv.example.com/mcp"
	memberA := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-dead-srv-member", upstreamA, conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberA, clientID)
	require.Equal(t, upstreamA, postConnectAction(t, fx, clientID).Query().Get("resource"), "the member must resolve while it is live")

	_, err := mcpservers_repo.New(fx.ti.conn).DeleteMCPServer(ctx, mcpservers_repo.DeleteMCPServerParams{
		ID:        memberA.mcpServerID,
		ProjectID: fx.projectID,
	})
	require.NoError(t, err)

	requireConnectRefused(t, fx, clientID, "a tombstoned member server must stop qualifying credentials")

	// A second live member still resolves, so the exclusions here are the
	// tombstone predicates and not general breakage.
	const upstreamB = "https://dead-upstream.example.com/mcp"
	memberB := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-dead-upstream-member", upstreamB, conv.ToNullUUID(issuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberB, clientID)
	require.Equal(t, upstreamB, postConnectAction(t, fx, clientID).Query().Get("resource"), "the member must resolve while its upstream is live")

	_, err = remotemcp_repo.New(fx.ti.conn).DeleteServer(ctx, remotemcp_repo.DeleteServerParams{
		ID:        memberB.remoteServerID,
		ProjectID: fx.projectID,
	})
	require.NoError(t, err)

	requireConnectRefused(t, fx, clientID, "a tombstoned upstream must stop qualifying credentials")
}

// requireConnectActionFailsClosed drives one client's connect action and
// asserts it errored before minting anything: no upstream redirect, no login
// state, and therefore no grant that could carry a wrongly derived resource.
func requireConnectActionFailsClosed(t *testing.T, fx consentActionFixture, clientID uuid.UUID, code oops.Code) error {
	t.Helper()

	form := url.Values{}
	form.Set("state", fx.stateID)
	form.Set("csrf_token", "csrf-token")
	form.Set("action", "connect")
	form.Set("client_id", clientID.String())

	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	err := fx.ti.service.ServeConsentAction(w, req, fx.endpoint)
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, code, oopsErr.Code)
	require.Empty(t, w.Header().Get("Location"), "fail closed: no upstream redirect may be minted")
	return err
}

// requireConnectRefused asserts the gateway refuses to connect a client that
// no member the subject reaches is associated with: the client is not one the
// consent page offers, and nothing weaker qualifies it instead.
func requireConnectRefused(t *testing.T, fx consentActionFixture, clientID uuid.UUID, msg string) {
	t.Helper()

	form := url.Values{}
	form.Set("state", fx.stateID)
	form.Set("csrf_token", "csrf-token")
	form.Set("action", "connect")
	form.Set("client_id", clientID.String())

	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	err := fx.ti.service.ServeConsentAction(w, req, fx.endpoint)
	require.Error(t, err, msg)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code, "%s: %+v", msg, err)
	require.Empty(t, w.Header().Get("Location"), msg)
}

// requireConnectBackToPage asserts a connect from a person who reaches none
// of the gateway's servers returns to the page, which says why, and starts no
// sign-in: the gateway has no connection of its own to fall back on.
func requireConnectBackToPage(t *testing.T, fx consentActionFixture, clientID uuid.UUID, msg string) {
	t.Helper()

	form := url.Values{}
	form.Set("state", fx.stateID)
	form.Set("csrf_token", "csrf-token")
	form.Set("action", "connect")
	form.Set("client_id", clientID.String())

	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	require.NoError(t, fx.ti.service.ServeConsentAction(w, req, fx.endpoint), msg)
	require.Equal(t, http.StatusSeeOther, w.Code, msg)
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err, msg)
	requireBackToPage(t, fx, loc)
}

type queryFailureTracer struct {
	query string
	hits  *atomic.Int32
}

func (tracer queryFailureTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "-- name: "+tracer.query+" ") {
		if tracer.hits != nil {
			tracer.hits.Add(1)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return canceled
	}
	return ctx
}

func (queryFailureTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

// A member lookup that faults must fail the connect closed. Treating the fault
// as "no member claimed this" would hand the question to the weaker per-client
// derivation, which answers for a different reason entirely.
func TestServeConsentAction_MetaMCPConnectLookupErrorFailsClosed(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	ctx, ti := newTestMCPServiceWithPoolConfig(t, testenv.NewLogger(t), testenv.NewMeterProvider(t),
		&mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{}, nil,
		func(config *pgxpool.Config) {
			config.ConnConfig.Tracer = queryFailureTracer{query: "ListServableMetaMCPMembers", hits: &hits}
		}, mcp.MetaRuntimeConfig{})
	ctx, fx, metaServerID := seedMetaConsentEndpointWithService(t, ctx, ti, "aim87-lookup-fault-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-lookup-fault", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)
	member := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-lookup-fault-member", "https://lookup-fault.example.com/mcp", conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, member, clientID)

	_ = requireConnectActionFailsClosed(t, fx, clientID, oops.CodeUnexpected)
	// The access check and the client lookup each resolve the members.
	require.Positive(t, hits.Load(), "the injected fault must reach the member lookup")
}

// A tunneled member with no recorded resource identifier still claims its
// issuer's credential — blocking any weaker derivation — but qualifies it to
// nothing, so the grant is minted unqualified and serving routes it by the
// member's own issuer identity instead.
func TestServeConsentAction_MetaMCPConnectTunneledMemberWithoutIdentifierSendsNoResource(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-tunnel-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-tunnel", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	member := createTunneledMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-tunnel-member", "", conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, member, clientID)
	// A derivable per-client resource exists, so an omitted one proves the
	// claim happened and suppressed it — without this the assertion would
	// hold even if the tunneled member stopped claiming altogether.
	fallback := attachConsentRemoteMcpServer(t, ctx, fx.ti.conn, fx.projectID, fx.shared, "aim87-tunnel-fallback", "https://fallback.example.com/mcp")

	associateServerRegistration(t, ctx, fx.ti.conn, fx.orgID, fx.projectID, fallback, clientID)

	loc := postConnectAction(t, fx, clientID)
	_, hasResource := loc.Query()["resource"]
	require.False(t, hasResource, "a tunneled member recording no resource identifier qualifies the credential to nothing")
}

// A tunneled member with a recorded resource identifier claims its issuer's
// credential and qualifies it to that identifier, exactly as a remote member
// qualifies to its URL (AIM-151).
func TestServeConsentAction_MetaMCPConnectResolvesTunneledMemberIdentifier(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim151-tunnel-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim151-tunnel", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	member := createTunneledMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim151-tunnel-member", "https://tunneled.internal/mcp", conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, member, clientID)

	require.Equal(t, "https://tunneled.internal/mcp", postConnectAction(t, fx, clientID).Query().Get("resource"),
		"the credential must be qualified to the tunneled member's recorded resource identifier")
}

// A member of another meta MCP, on the same issuer, must not be reachable from
// this endpoint.
func TestServeConsentAction_MetaMCPConnectIgnoresAnotherMetasMembers(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-scope-gw")

	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-scope", "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)

	otherMeta := createMetaServer(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "aim87-scope-other", createUserSessionIssuer(t, ctx, fx.ti.conn, fx.projectID))
	elsewhere := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, otherMeta, "aim87-scope-elsewhere", "https://elsewhere.example.com/mcp", conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, elsewhere, clientID)

	requireConnectRefused(t, fx, clientID, "the lookup must be scoped to this meta MCP's members")

	// An equivalent member attached to this meta MCP does resolve, so the
	// exclusion above was the scoping and not the stamp being unreadable.
	mine := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "aim87-scope-mine", "https://mine.example.com/mcp", conv.ToNullUUID(issuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, mine, clientID)
	require.Equal(t, "https://mine.example.com/mcp", postConnectAction(t, fx, clientID).Query().Get("resource"))
}

// A non-meta MCP endpoint keeps the stored per-client derivation untouched.
func TestServeConsentAction_NonMetaEndpointKeepsPerClientDerivation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	projectID, orgID := consentTestTenant(t, ctx)

	shared := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	memberIssuer := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	server := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, memberIssuer, "aim87-plain-srv", consentUpstreamA)

	endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, shared, "aim87-plain")
	fx := consentActionFixture{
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
	}

	clientID := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, "aim87-plain", "")
	seedConsentSignInPlacement(t, ctx, ti, shared, clientID)
	associateServerRegistration(t, ctx, ti.conn, orgID, projectID, server, clientID)
	require.Equal(t, consentUpstreamA, postConnectAction(t, fx, clientID).Query().Get("resource"))
}

// The restamped issuer cannot authorize login after its typed offers
// are removed. Adding an exact offer makes that registration eligible again.
func TestServeConsentAction_MetaMCPConnectRequiresATypedOfferAfterRestamp(t *testing.T) {
	t.Parallel()

	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "aim87-composed-gw")
	projectID, orgID := consentTestTenant(t, ctx)

	// Unstamped on purpose: only the resync may write the column here.
	member := createMetaMember(t, ctx, fx.ti.conn, projectID, metaServerID, "aim87-composed-member", "https://aim87-composed.example.com/mcp", uuid.NullUUID{}, 0)

	// The gateway's connecting registration shares the member's outbound provider.
	gatewayClientID := createConsentRemoteClient(t, ctx, fx.ti.conn, projectID, orgID, "aim87-composed", "")
	rsiID := clientRemoteIssuerID(t, ctx, fx.ti.conn, projectID, orgID, gatewayClientID)

	// The member's own identity-provider config: a client on the same
	// authorization server, associated directly with the member.
	memberServer, err := mcpservers_repo.New(fx.ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpservers_repo.GetMCPServerByIDAndProjectIDParams{
		ID:        member.mcpServerID,
		ProjectID: projectID,
	})
	require.NoError(t, err)
	require.True(t, memberServer.UserSessionIssuerID.Valid)
	memberIssuerID := memberServer.UserSessionIssuerID.UUID

	memberClient, err := remotesessions_repo.New(fx.ti.conn).CreateRemoteSessionClient(ctx, remotesessions_repo.CreateRemoteSessionClientParams{
		ProjectID:             conv.ToNullUUID(projectID),
		OrganizationID:        conv.ToPGTextEmpty(orgID),
		RemoteSessionIssuerID: rsiID,
		ClientID:              "aim87-composed-member-client",
	})
	require.NoError(t, err)
	associateServerRegistration(t, ctx, fx.ti.conn, orgID, projectID, member.mcpServerID, memberClient.ID)
	seedServerAuthOffer(t, ctx, fx.ti.conn, orgID, projectID, member.mcpServerID, memberClient.ID, "remote_session")

	// Derive routing from the member’s typed offer.
	seedUserMCPConnectGrant(t, ctx, fx.ti.conn, orgID, fx.subject.ID, member.mcpServerID.String())
	authClientID := seedConsentAuthOffer(t, ctx, fx.ti, orgID, projectID, member.mcpServerID, gatewayClientID, "remote_session")
	require.NoError(t, remotesessions.RestampMCPServerRemoteSessionIssuers(ctx, fx.ti.conn, orgID, projectID, []uuid.UUID{memberIssuerID}))

	server, err := mcpservers_repo.New(fx.ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpservers_repo.GetMCPServerByIDAndProjectIDParams{ID: member.mcpServerID, ProjectID: projectID})
	require.NoError(t, err)
	require.Equal(t, conv.ToNullUUID(rsiID), server.RemoteSessionIssuerID)
	assertOfferedLogin := func() {
		t.Helper()
		location := postConnectAction(t, fx, gatewayClientID)
		require.Equal(t, "https://aim87-composed.example.com/mcp", location.Query().Get("resource"))
		login := mintedRemoteLoginState(t, ctx, fx, location.Query().Get("state"))
		require.NotNil(t, login.TypedAuthorization)
		require.Equal(t, authClientID, login.TypedAuthorization.AuthClientID)
	}
	assertOfferedLogin()

	// Keep the derived issuer but remove the member’s offers. The column
	// alone must not qualify the registration for browser consent.
	require.NoError(t, authclientbackfill.New(fx.ti.conn).SoftDeleteServerAuthClientLinksFixture(ctx, member.mcpServerID))
	err = requireConnectActionFailsClosed(t, fx, gatewayClientID, oops.CodeBadRequest)
	require.ErrorContains(t, err, "unknown Client for this MCP server")

	require.NoError(t, authclientbackfill.New(fx.ti.conn).SeedServerAuthClientLinkFixture(ctx, authclientbackfill.SeedServerAuthClientLinkFixtureParams{
		OrganizationID: orgID, ProjectID: projectID, McpServerID: member.mcpServerID, AuthClientID: authClientID, Source: "admin",
	}))
	assertOfferedLogin()
}

// A second server whose offer the person can't use leaves the login one server, so Connect stays.
func TestGatewayConnect_SharedServiceWithOneOfferDeniedStaysEnabled(t *testing.T) {
	t.Parallel()
	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "denied-gw-"+uuid.NewString()[:8])
	registerPageClient(t, ctx, fx)
	registration := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "denied-"+uuid.NewString()[:8], "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, registration)
	slugA := "denied-a-" + uuid.NewString()[:8]
	memberA := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, slugA, "https://denied-a.example.com/mcp", conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberA, registration)
	memberB := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "denied-b-"+uuid.NewString()[:8], "https://denied-b.example.com/mcp", conv.ToNullUUID(issuerID), 1, "private")
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, memberB.mcpServerID, registration, "remote_session")

	status, page := renderPage(t, fx)

	require.Equal(t, http.StatusOK, status, page)
	require.NotContains(t, page, "data-connect-block")
	require.NotEmpty(t, postRowConnect(t, fx, registration, slugA).Host, "the sign-in starts")
}

// A hosted server and a tunneled server with no recorded resource share a service: the login signs in
// through the tunneled one alone, so Connect stays.
func TestGatewayConnect_HostedAndUnqualifiedTunnelShareAServiceStaysEnabled(t *testing.T) {
	t.Parallel()
	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "hosted-tunnel-gw-"+uuid.NewString()[:8])
	registerPageClient(t, ctx, fx)
	registration := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "hosted-tunnel-"+uuid.NewString()[:8], "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, registration)
	tunnelSlug := "tunnel-" + uuid.NewString()[:8]
	tunnel := createTunneledMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, tunnelSlug, "", conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, tunnel, registration)
	hosted := seedHostedMetaMember(t, ctx, fx.ti, metaServerID, "Hosted", 1, "public")
	seedUserMCPConnectGrant(t, ctx, fx.ti.conn, fx.orgID, fx.subject.ID, hosted.serverID.String())
	_, err := authclientbackfill.New(fx.ti.conn).SeedAssociationFixture(ctx, authclientbackfill.SeedAssociationFixtureParams{
		ProjectID: fx.projectID, OrganizationID: fx.orgID, McpServerID: hosted.serverID, RemoteSessionClientID: registration,
	})
	require.NoError(t, err)

	status, page := renderPage(t, fx)

	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, `name="row" value="`+tunnelSlug+`"`)
	require.NotContains(t, page, "data-connect-block")
	require.NotEmpty(t, postRowConnect(t, fx, registration, tunnelSlug).Host, "the sign-in starts")
}

// A hosted server sharing the service with two servers at different resources: its own page posts it, so the
// login picks its placement and Connect works; the gateway's rows and a proxied server's page still can't.
func TestGatewayConnect_HostedServerPageKeepsSharedServiceWorking(t *testing.T) {
	t.Parallel()
	ctx, fx, registration, _, slugA, _ := seedSharedRegistrationGateway(t, "https://shared-a.example.com/mcp", "https://shared-b.example.com/mcp")
	hosted := seedHostedMetaMember(t, ctx, fx.ti, fx.endpoint.MetaMcpServerID.UUID, "Hosted", 2, "public")
	seedUserMCPConnectGrant(t, ctx, fx.ti.conn, fx.orgID, fx.subject.ID, hosted.serverID.String())
	_, err := authclientbackfill.New(fx.ti.conn).SeedAssociationFixture(ctx, authclientbackfill.SeedAssociationFixtureParams{
		ProjectID: fx.projectID, OrganizationID: fx.orgID, McpServerID: hosted.serverID, RemoteSessionClientID: registration,
	})
	require.NoError(t, err)

	_, page := renderPage(t, fx)
	require.Contains(t, page, `disabled aria-describedby="connect-block-`+slugA+`"`, "no server is posted, so the login can't pick one")
	requireBackToPage(t, fx, postRowConnect(t, fx, registration, slugA))

	fx.server = slugA
	_, page = renderPage(t, fx)
	require.Contains(t, page, `disabled aria-describedby="connect-block-`+registration.String()+`"`, "a proxied server's page posts a server the login can't place")
	requireBackToPage(t, fx, postCardAction(t, fx, "connect", registration))

	fx.server = hosted.slug
	status, page := renderPage(t, fx)
	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, `name="server" value="`+hosted.slug+`"`)
	require.NotContains(t, page, "data-connect-block")
	loc := postCardAction(t, fx, "connect", registration)
	require.NotEmpty(t, loc.Host, "the hosted sign-in starts")
	require.False(t, loc.Query().Has("resource"), "the hosted server borrows no resource")
}
