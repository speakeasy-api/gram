package mcp_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/metamcp/visibility"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	networkingressrepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/remotemcptest"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	tunneledmcprepo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	unproxiedmcprepo "github.com/speakeasy-api/gram/server/internal/unproxiedmcp/repo"
)

// addressFixture is one organization and project to resolve addresses in.
type addressFixture struct {
	ti             *testInstance
	organizationID string
	projectID      uuid.UUID
}

func newAddressFixture(t *testing.T) addressFixture {
	t.Helper()
	_, f := newAddressFixtureWithContext(t)
	return f
}

// newAddressFixtureWithContext also returns the context the fixture's caller
// is authenticated in, for helpers that act as that caller.
func newAddressFixtureWithContext(t *testing.T) (context.Context, addressFixture) {
	t.Helper()
	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	return ctx, addressFixture{ti: ti, organizationID: authCtx.ActiveOrganizationID, projectID: *authCtx.ProjectID}
}

// server creates a remote-backed server with no endpoint. An empty slug
// leaves the server's slug unset, as on rows that predate server slugs.
func (f addressFixture) server(t *testing.T, slug, visibility string, mode networkaccess.Mode) mcpserversrepo.McpServer {
	t.Helper()
	remote := remotemcptest.SeedServer(t, t.Context(), f.ti.conn, remotemcprepo.CreateServerParams{
		ProjectID:     f.projectID,
		TransportType: "streamable-http",
		Url:           "https://upstream.example.com/mcp/" + uuid.NewString(),
	})
	id, err := uuid.NewV7()
	require.NoError(t, err)
	serverSlug := pgtype.Text{String: "", Valid: false}
	if slug != "" {
		serverSlug = conv.ToPGText(slug)
	}
	server, err := mcpserversrepo.New(f.ti.conn).CreateMCPServer(t.Context(), mcpserversrepo.CreateMCPServerParams{
		ID:                  id,
		ProjectID:           f.projectID,
		Name:                conv.ToPGText("server " + id.String()[:8]),
		Slug:                serverSlug,
		UserSessionIssuerID: uuid.NullUUID{UUID: createUserSessionIssuer(t, t.Context(), f.ti.conn, f.projectID), Valid: true},
		RemoteMcpServerID:   uuid.NullUUID{UUID: remote.ID, Valid: true},
		Visibility:          visibility,
		NetworkAccessMode:   networkaccess.Storage(mode),
	})
	require.NoError(t, err)
	return server
}

func (f addressFixture) endpoint(t *testing.T, serverID, gatewayID, domainID uuid.UUID, slug string) mcpendpointsrepo.McpEndpoint {
	t.Helper()
	endpoint, err := mcpendpointsrepo.New(f.ti.conn).CreateMCPEndpoint(t.Context(), mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:       f.projectID,
		CustomDomainID:  uuid.NullUUID{UUID: domainID, Valid: domainID != uuid.Nil},
		McpServerID:     uuid.NullUUID{UUID: serverID, Valid: serverID != uuid.Nil},
		MetaMcpServerID: uuid.NullUUID{UUID: gatewayID, Valid: gatewayID != uuid.Nil},
		Slug:            slug,
	})
	require.NoError(t, err)
	return endpoint
}

// domain registers the organization's custom domain.
func (f addressFixture) domain(t *testing.T, name string, serving bool, allowlist []string) customdomainsrepo.CustomDomain {
	t.Helper()
	queries := customdomainsrepo.New(f.ti.conn)
	domain, err := queries.CreateCustomDomain(t.Context(), customdomainsrepo.CreateCustomDomainParams{
		OrganizationID:  f.organizationID,
		Domain:          name,
		ProvisionerKind: "ingress",
		IpAllowlist:     allowlist,
	})
	require.NoError(t, err)
	if !serving {
		return domain
	}
	domain, err = queries.UpdateCustomDomain(t.Context(), customdomainsrepo.UpdateCustomDomainParams{ID: domain.ID, Verified: true, Activated: true})
	require.NoError(t, err)
	return domain
}

// gateway creates a stored public-only gateway with one platform endpoint
// that serves the given servers. issuerID gates it when set.
func (f addressFixture) gateway(t *testing.T, name string, issuerID uuid.UUID, members ...mcpserversrepo.McpServer) (metamcprepo.MetaMcpServer, string) {
	t.Helper()
	return f.gatewayOn(t, name, issuerID, networkaccess.ModePublicOnly, uuid.Nil, members...)
}

// gatewayOn creates a stored gateway with the given network access mode and
// one endpoint, on domainID when set, that serves the given servers.
func (f addressFixture) gatewayOn(t *testing.T, name string, issuerID uuid.UUID, mode networkaccess.Mode, domainID uuid.UUID, members ...mcpserversrepo.McpServer) (metamcprepo.MetaMcpServer, string) {
	t.Helper()
	gateway, err := metamcprepo.New(f.ti.conn).CreateMetaMCPServer(t.Context(), metamcprepo.CreateMetaMCPServerParams{
		OrganizationID:      f.organizationID,
		ProjectID:           f.projectID,
		Name:                name,
		UserSessionIssuerID: uuid.NullUUID{UUID: issuerID, Valid: issuerID != uuid.Nil},
		Visibility:          visibility.Private,
		NetworkAccessMode:   networkaccess.Storage(mode),
	})
	require.NoError(t, err)
	slug := "gw-" + uuid.NewString()[:8]
	f.endpoint(t, uuid.Nil, gateway.ID, domainID, slug)
	for i, member := range members {
		_, err := metamcprepo.New(f.ti.conn).CreateMetaMCPMember(t.Context(), metamcprepo.CreateMetaMCPMemberParams{
			ProjectID:       f.projectID,
			MetaMcpServerID: gateway.ID,
			McpServerID:     member.ID,
			SortOrder:       conv.SafeInt32(i),
		})
		require.NoError(t, err)
	}
	return gateway, slug
}

// issuer creates an inbound session issuer to gate a gateway with.
func (f addressFixture) issuer(t *testing.T) uuid.UUID {
	t.Helper()
	return createUserSessionIssuer(t, t.Context(), f.ti.conn, f.projectID)
}

// ingress records the organization's private ingress, online at dnsName.
// runtime is the network_ingresses.runtime value; empty leaves it unset, as
// on rows from before the gateway runtime.
func (f addressFixture) ingress(t *testing.T, dnsName, runtime, namespace string, domainID uuid.UUID) {
	t.Helper()
	queries := networkingressrepo.New(f.ti.conn)
	ingressID := uuid.New()
	runtimeText := pgtype.Text{String: "", Valid: false}
	if runtime != "" {
		runtimeText = conv.ToPGText(runtime)
	}
	ingress, err := queries.CreateNetworkIngress(t.Context(), networkingressrepo.CreateNetworkIngressParams{
		ID: ingressID, OrganizationID: f.organizationID, Provider: "tailscale", Hostname: "private-test",
		EndpointNamespaceKind: namespace, CustomDomainID: uuid.NullUUID{UUID: domainID, Valid: domainID != uuid.Nil},
		Enabled: true, Runtime: runtimeText,
		AttestorNamespace: "private-test", AttestorServiceAccount: "private-test", ProviderResources: []byte(`{}`),
	})
	require.NoError(t, err)
	_, err = queries.RecordNetworkIngressObservation(t.Context(), networkingressrepo.RecordNetworkIngressObservationParams{
		ID: ingressID, OrganizationID: f.organizationID, ExpectedUpdatedAt: ingress.UpdatedAt,
		Status: "online", DnsName: conv.ToPGText(dnsName),
	})
	require.NoError(t, err)
}

func (f addressFixture) resolve(t *testing.T, query agentmanagement.ServerAddressQuery) map[uuid.UUID]agentmanagement.ResolvedServerAddresses {
	t.Helper()
	if query.OrganizationID == "" {
		query.OrganizationID = f.organizationID
	}
	resolved, err := f.ti.service.ResolveAgentServerAddresses(t.Context(), query)
	require.NoError(t, err)
	return resolved
}

func (f addressFixture) platformURL(slug string) string {
	return f.ti.serverURL.String() + "/mcp/" + slug
}

func publicAddress(url string) *agentmanagement.ResolvedServerAddress {
	return &agentmanagement.ResolvedServerAddress{URL: url, Network: "public"}
}

func privateAddress(url string) *agentmanagement.ResolvedServerAddress {
	return &agentmanagement.ResolvedServerAddress{URL: url, Network: "private"}
}

func otherProject(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) uuid.UUID {
	t.Helper()
	slug := "other-" + uuid.NewString()[:8]
	project, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: slug, Slug: slug, OrganizationID: organizationID})
	require.NoError(t, err)
	return project.ID
}

// The address is the server's primary endpoint, the one agent setup hands
// out: the oldest platform endpoint, not an alias added later.
func TestResolveAgentServerAddresses_PrefersThePrimaryEndpoint(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := f.server(t, "primary-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
	primary := f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "first-"+uuid.NewString()[:8])
	f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "alias-"+uuid.NewString()[:8])

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{server}})

	require.Equal(t, publicAddress(f.platformURL(primary.Slug)), resolved[server.ID].Address)
	require.Empty(t, resolved[server.ID].Gateways)
}

// A custom-domain endpoint outranks a platform one once its domain serves.
// Until then the domain refuses every request, so the next eligible endpoint
// is given instead.
func TestResolveAgentServerAddresses_FallsBackWhenThePrimaryIsNotServed(t *testing.T) {
	t.Parallel()

	t.Run("serving domain", func(t *testing.T) {
		t.Parallel()
		f := newAddressFixture(t)
		domain := f.domain(t, "mcp-"+uuid.NewString()[:8]+".example.test", true, []string{})
		server := f.server(t, "domain-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
		f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "platform-"+uuid.NewString()[:8])
		custom := f.endpoint(t, server.ID, uuid.Nil, domain.ID, "custom-"+uuid.NewString()[:8])

		resolved := f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{server}})

		require.Equal(t, publicAddress("https://"+domain.Domain+"/mcp/"+custom.Slug), resolved[server.ID].Address)
	})

	t.Run("domain not serving yet", func(t *testing.T) {
		t.Parallel()
		f := newAddressFixture(t)
		domain := f.domain(t, "mcp-"+uuid.NewString()[:8]+".example.test", false, []string{})
		server := f.server(t, "pending-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
		platform := f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "platform-"+uuid.NewString()[:8])
		f.endpoint(t, server.ID, uuid.Nil, domain.ID, "custom-"+uuid.NewString()[:8])

		resolved := f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{server}})

		require.Equal(t, publicAddress(f.platformURL(platform.Slug)), resolved[server.ID].Address)
	})
}

// The endpoint chosen as its custom domain's root is given at its own path
// on that domain, which is served as soon as the domain is.
func TestResolveAgentServerAddresses_CustomDomainRootIsGivenAtItsPath(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	domain := f.domain(t, "root-"+uuid.NewString()[:8]+".example.test", true, []string{})
	server := f.server(t, "root-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
	root := f.endpoint(t, server.ID, uuid.Nil, domain.ID, "root-"+uuid.NewString()[:8])
	require.NoError(t, customdomainsrepo.New(f.ti.conn).SetRootMcpEndpoint(t.Context(), customdomainsrepo.SetRootMcpEndpointParams{McpEndpointID: root.ID, CustomDomainID: domain.ID}))

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{server}})

	require.Equal(t, publicAddress("https://"+domain.Domain+"/mcp/"+root.Slug), resolved[server.ID].Address)
}

// An IP allowlist on the organization's custom domain closes the platform
// hosts to its MCP traffic, serving or not, so a platform endpoint has no
// address and a custom-domain endpoint keeps its own.
func TestResolveAgentServerAddresses_LockdownClosesThePlatformHost(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	domain := f.domain(t, "locked-"+uuid.NewString()[:8]+".example.test", true, []string{"203.0.113.0/24"})
	platformOnly := f.server(t, "platform-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
	f.endpoint(t, platformOnly.ID, uuid.Nil, uuid.Nil, "platform-"+uuid.NewString()[:8])
	onDomain := f.server(t, "domain-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
	f.endpoint(t, onDomain.ID, uuid.Nil, uuid.Nil, "platform-"+uuid.NewString()[:8])
	custom := f.endpoint(t, onDomain.ID, uuid.Nil, domain.ID, "custom-"+uuid.NewString()[:8])
	_, gatewaySlug := f.gateway(t, "gateway", uuid.Nil, platformOnly)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{platformOnly, onDomain}})

	require.Nil(t, resolved[platformOnly.ID].Address)
	require.Empty(t, resolved[platformOnly.ID].Gateways, "the gateway %q is on the platform host too", gatewaySlug)
	require.Equal(t, publicAddress("https://"+domain.Domain+"/mcp/"+custom.Slug), resolved[onDomain.ID].Address)
}

// The runtime serves nothing for a disabled server: not its own endpoint,
// and not as a gateway member.
func TestResolveAgentServerAddresses_DisabledServerHasNoAddress(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := f.server(t, "disabled-"+uuid.NewString()[:8], mcpservers.VisibilityDisabled, networkaccess.ModePublicOnly)
	f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "disabled-"+uuid.NewString()[:8])
	f.gateway(t, "gateway", uuid.Nil, server)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{server}})

	require.Nil(t, resolved[server.ID].Address)
	require.Empty(t, resolved[server.ID].Gateways)
}

// A private-only server answers on no public address, its own or a
// gateway's. Its private address is given only to a caller who may read the
// organization's private ingress, and only while that ingress is online.
// Anyone else is told only that a private address is withheld.
func TestResolveAgentServerAddresses_PrivateOnlyServerHasNoPublicAddress(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := f.server(t, "private-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePrivateOnly)
	endpoint := f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "private-"+uuid.NewString()[:8])
	f.gateway(t, "public gateway", f.issuer(t), server)
	query := agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{server}}

	resolved := f.resolve(t, query)
	require.Nil(t, resolved[server.ID].Address)
	require.False(t, resolved[server.ID].PrivateAddressWithheld, "no private ingress to serve it yet")
	require.Empty(t, resolved[server.ID].Gateways)

	query.IncludePrivate = true
	resolved = f.resolve(t, query)
	require.Nil(t, resolved[server.ID].Address, "no private ingress to serve it yet")

	f.ingress(t, "private.example.ts.net", networkingress.RuntimeGateway, "platform", uuid.Nil)

	resolved = f.resolve(t, query)
	require.Equal(t, privateAddress("https://private.example.ts.net/mcp/"+endpoint.Slug), resolved[server.ID].Address)
	require.False(t, resolved[server.ID].PrivateAddressWithheld)
	require.Empty(t, resolved[server.ID].Gateways, "the gateway answers on the public network only")

	query.IncludePrivate = false
	resolved = f.resolve(t, query)
	require.Nil(t, resolved[server.ID].Address, "the private host is not shown to a caller who may not read the ingress")
	require.True(t, resolved[server.ID].PrivateAddressWithheld, "the caller is told an address exists")
}

// The private listener serves only an enabled ingress on the gateway runtime
// whose host it can match. An online row left from before that runtime has no
// private address to give.
func TestResolveAgentServerAddresses_PrivateAddressNeedsTheListenersIngress(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := f.server(t, "legacy-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePrivateOnly)
	f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "legacy-"+uuid.NewString()[:8])
	f.ingress(t, "legacy-"+uuid.NewString()[:8]+".example.ts.net", "", "platform", uuid.Nil)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{IncludePrivate: true, Servers: []mcpserversrepo.McpServer{server}})

	require.Nil(t, resolved[server.ID].Address)

	resolved = f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{server}})
	require.False(t, resolved[server.ID].PrivateAddressWithheld, "nothing is served there to withhold")
}

// The private listener resolves slugs in the custom-domain namespace its
// ingress is pinned to, whether or not that domain serves publicly yet. A
// server and a gateway on that domain have private addresses while the
// domain still has no public one.
func TestResolveAgentServerAddresses_PrivateAddressOnADomainNotServingPublicly(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	domain := f.domain(t, "pinned-"+uuid.NewString()[:8]+".example.test", false, []string{})
	server := f.server(t, "pinned-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePrivateOnly)
	endpoint := f.endpoint(t, server.ID, uuid.Nil, domain.ID, "pinned-"+uuid.NewString()[:8])
	_, gatewaySlug := f.gatewayOn(t, "private gateway", f.issuer(t), networkaccess.ModePrivateOnly, domain.ID, server)
	host := "pinned-" + uuid.NewString()[:8] + ".example.ts.net"
	f.ingress(t, host, networkingress.RuntimeGateway, "custom_domain", domain.ID)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{IncludePrivate: true, Servers: []mcpserversrepo.McpServer{server}})

	require.Equal(t, privateAddress("https://"+host+"/mcp/"+endpoint.Slug), resolved[server.ID].Address)
	require.Len(t, resolved[server.ID].Gateways, 1)
	require.Equal(t, *privateAddress("https://" + host + "/mcp/" + gatewaySlug), resolved[server.ID].Gateways[0].Address)
}

// A gateway lists every member, but serves only those whose server has a
// slug. A gateway that is disabled, or has no endpoint, serves nothing.
func TestResolveAgentServerAddresses_ListsOnlyGatewaysThatServeTheServer(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	served := f.server(t, "served-"+uuid.NewString()[:8], mcpservers.VisibilityPublic, networkaccess.ModePublicOnly)
	slugless := f.server(t, "", mcpservers.VisibilityPublic, networkaccess.ModePublicOnly)
	gateway, gatewaySlug := f.gateway(t, "gateway", uuid.Nil, served, slugless)
	disabled, _ := f.gateway(t, "disabled gateway", uuid.Nil, served)
	_, err := metamcprepo.New(f.ti.conn).UpdateMetaMCPServer(t.Context(), metamcprepo.UpdateMetaMCPServerParams{
		ID: disabled.ID, OrganizationID: f.organizationID, ProjectID: f.projectID,
		Name: disabled.Name, UserSessionIssuerID: disabled.UserSessionIssuerID,
		Visibility: conv.ToPGText(mcpservers.VisibilityDisabled),
	})
	require.NoError(t, err)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{served, slugless}})

	require.Equal(t, []agentmanagement.ResolvedGatewayAddress{{
		ID:                   gateway.ID,
		ProjectID:            f.projectID,
		Name:                 gateway.Name,
		Address:              *publicAddress(f.platformURL(gatewaySlug)),
		AdmitsMachineCallers: true,
	}}, resolved[served.ID].Gateways)
	require.Empty(t, resolved[slugless.ID].Gateways)
}

// Whether the agent's credentials may enter a gateway is gateway admission's
// answer. A gateway with no inbound issuer runs no caller admission. A gated
// one admits an agent acting in the gateway's project, and refuses one bound
// to another project.
func TestResolveAgentServerAddresses_GatewayAdmissionOfTheAgent(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := f.server(t, "member-"+uuid.NewString()[:8], mcpservers.VisibilityPublic, networkaccess.ModePublicOnly)
	open, _ := f.gateway(t, "open", uuid.Nil, server)
	gated, _ := f.gateway(t, "gated", createUserSessionIssuer(t, t.Context(), f.ti.conn, f.projectID), server)
	elsewhere := otherProject(t, t.Context(), f.ti.conn, f.organizationID)

	type admission struct{ admits, dependsOnCredential bool }
	admits := func(agentProject uuid.NullUUID) map[uuid.UUID]admission {
		resolved := f.resolve(t, agentmanagement.ServerAddressQuery{AgentProjectID: agentProject, Servers: []mcpserversrepo.McpServer{server}})
		out := map[uuid.UUID]admission{}
		for _, gateway := range resolved[server.ID].Gateways {
			out[gateway.ID] = admission{admits: gateway.AdmitsMachineCallers, dependsOnCredential: gateway.AdmissionDependsOnCredential}
		}
		return out
	}

	// An agent bound to no project acts in its credential's project, which
	// the gated gateway checks and the resolver cannot know.
	require.Equal(t, map[uuid.UUID]admission{open.ID: {admits: true}, gated.ID: {dependsOnCredential: true}}, admits(uuid.NullUUID{}), "an agent bound to no project")
	require.Equal(t, map[uuid.UUID]admission{open.ID: {admits: true}, gated.ID: {admits: true}}, admits(uuid.NullUUID{UUID: f.projectID, Valid: true}), "an agent bound to the gateway's project")
	require.Equal(t, map[uuid.UUID]admission{open.ID: {admits: true}, gated.ID: {}}, admits(uuid.NullUUID{UUID: elsewhere, Valid: true}), "an agent bound to another project")
}

// Addresses are resolved inside the organization asked about: a server row
// from another organization resolves to nothing there.
func TestResolveAgentServerAddresses_AnotherOrganizationResolvesNothing(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := f.server(t, "tenant-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
	f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "tenant-"+uuid.NewString()[:8])
	f.gateway(t, "gateway", uuid.Nil, server)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{OrganizationID: "another-organization", Servers: []mcpserversrepo.McpServer{server}})

	require.Nil(t, resolved[server.ID].Address)
	require.Empty(t, resolved[server.ID].Gateways)
}

// A gateway without an inbound issuer runs no caller admission, so the agent
// calls it anonymously whatever credential it holds. It serves the agent only
// a member an anonymous caller may reach: a public server, and for a
// toolset-backed one only while its toolset is hosted publicly. A gated
// gateway serves the same private members to an admitted agent.
func TestResolveAgentServerAddresses_AnonymousGatewayServesOnlyAnonymousMembers(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	public := f.server(t, "open-"+uuid.NewString()[:8], mcpservers.VisibilityPublic, networkaccess.ModePublicOnly)
	private := f.server(t, "closed-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
	open, _ := f.gateway(t, "open", uuid.Nil, public, private)
	gated, _ := f.gateway(t, "gated", f.issuer(t), public, private)
	hosted := seedHostedMetaMember(t, ctx, f.ti, open.ID, "hosted member", 3, mcpservers.VisibilityPublic, "alpha_tool")
	setToolsetMcpPrivate(t, ctx, f.ti, hosted.toolsetID, f.projectID)
	hostedServer, err := mcpserversrepo.New(f.ti.conn).GetMCPServerByIDAndProjectID(t.Context(), mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: hosted.serverID, ProjectID: f.projectID})
	require.NoError(t, err)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{public, private, hostedServer}})

	gatewayIDs := func(serverID uuid.UUID) []uuid.UUID {
		var ids []uuid.UUID
		for _, gateway := range resolved[serverID].Gateways {
			ids = append(ids, gateway.ID)
		}
		return ids
	}
	require.ElementsMatch(t, []uuid.UUID{open.ID, gated.ID}, gatewayIDs(public.ID))
	require.Equal(t, []uuid.UUID{gated.ID}, gatewayIDs(private.ID), "the open gateway serves a private server to no anonymous caller")
	require.Empty(t, gatewayIDs(hostedServer.ID), "the open gateway hides a member whose toolset is hosted privately")
}

// The runtime serves a public tunneled server only while the tunnel's owner
// consents to public serving. Revoking consent closes its address though the
// server and its endpoint stay in place.
func TestResolveAgentServerAddresses_TunnelConsentRevokedClosesTheAddress(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	tunneledID, err := uuid.NewV7()
	require.NoError(t, err)
	tunnel, err := tunneledmcprepo.New(f.ti.conn).CreateServer(t.Context(), tunneledmcprepo.CreateServerParams{
		ID:                 tunneledID,
		ProjectID:          f.projectID,
		Name:               "tunnel-" + uuid.NewString()[:8],
		KeyHash:            uuid.NewString(),
		KeyPrefix:          "gram_tunnel_test",
		ResourceIdentifier: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	setConsent := func(allow bool) {
		_, err := tunneledmcprepo.New(f.ti.conn).UpdateServer(t.Context(), tunneledmcprepo.UpdateServerParams{
			Name:        conv.ToPGText(tunnel.Name),
			AllowPublic: pgtype.Bool{Bool: allow, Valid: true},
			ID:          tunnel.ID,
			ProjectID:   f.projectID,
		})
		require.NoError(t, err)
	}
	serverID, err := uuid.NewV7()
	require.NoError(t, err)
	server, err := mcpserversrepo.New(f.ti.conn).CreateMCPServer(t.Context(), mcpserversrepo.CreateMCPServerParams{
		ID:                  serverID,
		ProjectID:           f.projectID,
		Name:                conv.ToPGText("tunneled server"),
		Slug:                conv.ToPGText("tunneled-" + uuid.NewString()[:8]),
		UserSessionIssuerID: uuid.NullUUID{UUID: f.issuer(t), Valid: true},
		TunneledMcpServerID: uuid.NullUUID{UUID: tunnel.ID, Valid: true},
		Visibility:          mcpservers.VisibilityPublic,
	})
	require.NoError(t, err)
	endpoint := f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "tunneled-"+uuid.NewString()[:8])
	query := agentmanagement.ServerAddressQuery{Servers: []mcpserversrepo.McpServer{server}}

	setConsent(true)
	require.Equal(t, publicAddress(f.platformURL(endpoint.Slug)), f.resolve(t, query)[server.ID].Address)

	setConsent(false)
	require.Nil(t, f.resolve(t, query)[server.ID].Address)
}

// A gateway resolves once per network in a request and serves every member
// the same way: each member that shares it gets the same address.
func TestResolveAgentServerAddresses_SharedGatewayAnswersEveryMember(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	members := make([]mcpserversrepo.McpServer, 0, 3)
	for range 3 {
		members = append(members, f.server(t, "shared-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly))
	}
	gateway, gatewaySlug := f.gateway(t, "shared", f.issuer(t), members...)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: members})

	for _, member := range members {
		require.Equal(t, []agentmanagement.ResolvedGatewayAddress{{
			ID:                   gateway.ID,
			ProjectID:            f.projectID,
			Name:                 gateway.Name,
			Address:              *publicAddress(f.platformURL(gatewaySlug)),
			AdmitsMachineCallers: true,
		}}, resolved[member.ID].Gateways)
	}
}

// hostedServer creates a public server over a new hosted toolset, separate
// from the toolset's own server. issuerID, when set, signs people in to it.
func (f addressFixture) hostedServer(t *testing.T, ctx context.Context, issuerID uuid.UUID) (mcpserversrepo.McpServer, hostedToolset) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	toolset := createPublicMCPToolset(t, ctx, f.ti, authCtx, "hosted-ts-"+uuid.NewString()[:8])
	id, err := uuid.NewV7()
	require.NoError(t, err)
	server, err := mcpserversrepo.New(f.ti.conn).CreateMCPServer(t.Context(), mcpserversrepo.CreateMCPServerParams{
		ID:                  id,
		ProjectID:           f.projectID,
		Name:                conv.ToPGText("hosted " + id.String()[:8]),
		Slug:                conv.ToPGText("hosted-" + uuid.NewString()[:8]),
		UserSessionIssuerID: uuid.NullUUID{UUID: issuerID, Valid: issuerID != uuid.Nil},
		ToolsetID:           uuid.NullUUID{UUID: toolset.ID, Valid: true},
		Visibility:          mcpservers.VisibilityPublic,
	})
	require.NoError(t, err)
	return server, toolset
}

// remoteMember creates a public server over a remote MCP server whose upstream
// signs each caller in, with the given required headers.
func (f addressFixture) remoteMember(t *testing.T, ctx context.Context, headers ...remoteHeader) mcpserversrepo.McpServer {
	t.Helper()
	server := f.server(t, "remote-"+uuid.NewString()[:8], mcpservers.VisibilityPublic, networkaccess.ModePublicOnly)
	client := createConsentRemoteClient(t, ctx, f.ti.conn, f.projectID, f.organizationID, "addr-"+uuid.NewString()[:8], "")
	stampRemoteSessionIssuer(t, ctx, f.ti.conn, f.projectID, server.ID, conv.ToNullUUID(clientRemoteIssuerID(t, ctx, f.ti.conn, f.projectID, f.organizationID, client)))
	for _, header := range headers {
		_, err := remotemcp.NewHeaders(f.ti.logger, f.ti.conn, f.ti.enc).CreateServerHeader(ctx, remotemcprepo.CreateServerHeaderParams{
			RemoteMcpServerID:      server.RemoteMcpServerID.UUID,
			ProjectID:              f.projectID,
			Name:                   header.name,
			Description:            conv.PtrToPGText(nil),
			IsRequired:             true,
			IsSecret:               header.secret,
			Value:                  conv.PtrToPGTextEmpty(&header.value),
			ValueFromRequestHeader: conv.PtrToPGTextEmpty(&header.fromRequest),
		})
		require.NoError(t, err)
	}
	return server
}

func gatewayIDsOf(resolved agentmanagement.ResolvedServerAddresses) []uuid.UUID {
	ids := []uuid.UUID{}
	for _, gateway := range resolved.Gateways {
		ids = append(ids, gateway.ID)
	}
	return ids
}

// Deleting a toolset leaves a server that wraps it, other than the toolset's
// own, in place with its endpoint and gateway membership. Dispatch serves it
// through neither, so it has no address at all.
func TestResolveAgentServerAddresses_DeletedBackingToolsetClosesEveryRoute(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	server, toolset := f.hostedServer(t, ctx, uuid.Nil)
	endpoint := f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "wrapper-"+uuid.NewString()[:8])
	gated, _ := f.gateway(t, "gated", f.issuer(t), server)
	query := agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{server}}

	before := f.resolve(t, query)[server.ID]
	require.Equal(t, publicAddress(f.platformURL(endpoint.Slug)), before.Address)
	require.Equal(t, []uuid.UUID{gated.ID}, gatewayIDsOf(before))

	_, err := toolsetsrepo.New(f.ti.conn).DeleteToolset(t.Context(), toolsetsrepo.DeleteToolsetParams{Slug: toolset.Slug, ProjectID: f.projectID})
	require.NoError(t, err)

	after := f.resolve(t, query)[server.ID]
	require.Nil(t, after.Address)
	require.Empty(t, after.Gateways)
}

// A gateway leaves out a hosted member with no unambiguous upstream
// assignment (placeHostedMember), so it gives no route to it: here a server
// that signs people in with no upstream decision recorded.
func TestResolveAgentServerAddresses_GatewayOmitsAnUnplacedHostedMember(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	placed, _ := f.hostedServer(t, ctx, uuid.Nil)
	unplaced, _ := f.hostedServer(t, ctx, f.issuer(t))
	gated, _ := f.gateway(t, "gated", f.issuer(t), placed, unplaced)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{placed, unplaced}})

	require.Equal(t, []uuid.UUID{gated.ID}, gatewayIDsOf(resolved[placed.ID]))
	require.Empty(t, resolved[unplaced.ID].Gateways)
}

// gatewayRoute is how a resolved gateway is offered to the agent.
type gatewayRoute struct{ admits, dependsOnSignIn bool }

func gatewayRoutesOf(resolved agentmanagement.ResolvedServerAddresses) map[uuid.UUID]gatewayRoute {
	out := map[uuid.UUID]gatewayRoute{}
	for _, gateway := range resolved.Gateways {
		out[gateway.ID] = gatewayRoute{admits: gateway.AdmitsMachineCallers, dependsOnSignIn: gateway.DependsOnServerSignIn}
	}
	return out
}

// A gateway without an inbound issuer sends no caller credential upstream.
// Whether an anonymous call reaches a member whose upstream signs each caller
// in turns on that member's headers and tools, which dispatch settles call by
// call, so the route is listed as depending on the server's sign-in rather
// than claimed or hidden: with no headers, with a required header that is no
// credential, and with an optional stored credential alike. A gated gateway
// signs the agent in, and the organization blocking anonymous use of a stored
// credential closes the open route outright.
func TestResolveAgentServerAddresses_AnonymousGatewayRouteToASignInMemberDependsOnSignIn(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	signIn := f.remoteMember(t, ctx)
	stored := f.remoteMember(t, ctx, remoteHeader{name: "X-Api-Key", value: "stored-key", fromRequest: "", secret: true})
	versioned := f.remoteMember(t, ctx, remoteHeader{name: "X-Api-Version", value: "2", fromRequest: "", secret: false})
	optional := f.remoteMember(t, ctx)
	_, err := remotemcp.NewHeaders(f.ti.logger, f.ti.conn, f.ti.enc).CreateServerHeader(ctx, remotemcprepo.CreateServerHeaderParams{
		RemoteMcpServerID:      optional.RemoteMcpServerID.UUID,
		ProjectID:              f.projectID,
		Name:                   "X-Api-Key",
		Description:            conv.PtrToPGText(nil),
		IsRequired:             false,
		IsSecret:               true,
		Value:                  conv.ToPGText("optional-key"),
		ValueFromRequestHeader: conv.PtrToPGTextEmpty(nil),
	})
	require.NoError(t, err)
	anonymous := f.server(t, "anon-"+uuid.NewString()[:8], mcpservers.VisibilityPublic, networkaccess.ModePublicOnly)
	open, _ := f.gateway(t, "open", uuid.Nil, signIn, stored, versioned, optional, anonymous)
	gated, _ := f.gateway(t, "gated", f.issuer(t), signIn, stored, versioned, optional, anonymous)
	query := agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{signIn, stored, versioned, optional, anonymous}}

	setPublicSecretsBlocked(t, ctx, f.ti, f.organizationID, false)
	resolved := f.resolve(t, query)
	dependsOnSignIn := map[uuid.UUID]gatewayRoute{open.ID: {admits: true, dependsOnSignIn: true}, gated.ID: {admits: true}}
	for name, member := range map[string]mcpserversrepo.McpServer{"no headers": signIn, "stored credential": stored, "required non-credential header": versioned, "optional credential": optional} {
		require.Equal(t, dependsOnSignIn, gatewayRoutesOf(resolved[member.ID]), name)
	}
	require.Equal(t, map[uuid.UUID]gatewayRoute{open.ID: {admits: true}, gated.ID: {admits: true}}, gatewayRoutesOf(resolved[anonymous.ID]), "a member with no upstream sign-in is served anonymously")

	setPublicSecretsBlocked(t, ctx, f.ti, f.organizationID, true)
	resolved = f.resolve(t, query)
	require.Equal(t, []uuid.UUID{gated.ID}, gatewayIDsOf(resolved[stored.ID]), "the organization blocks anonymous use of the stored credential")
}

// Dispatch decides tool by tool whether a hosted member's call needs its
// upstream sign-in, so a gateway without an inbound issuer lists a public
// hosted member with an upstream registration as depending on that sign-in
// instead of dropping it.
func TestResolveAgentServerAddresses_AnonymousGatewayRouteToASignInHostedMemberDependsOnSignIn(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	plain, _ := f.hostedServer(t, ctx, uuid.Nil)
	registered, _ := f.hostedServer(t, ctx, uuid.Nil)
	client := createConsentRemoteClient(t, ctx, f.ti.conn, f.projectID, f.organizationID, "hosted-"+uuid.NewString()[:8], "")
	assignHostedOAuth(t, ctx, f.ti.conn, f.organizationID, f.projectID, registered.ID, client)
	open, _ := f.gateway(t, "open", uuid.Nil, plain, registered)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{plain, registered}})

	require.Equal(t, map[uuid.UUID]gatewayRoute{open.ID: {admits: true}}, gatewayRoutesOf(resolved[plain.ID]))
	require.Equal(t, map[uuid.UUID]gatewayRoute{open.ID: {admits: true, dependsOnSignIn: true}}, gatewayRoutesOf(resolved[registered.ID]))
}

// A gateway without an inbound issuer obtains no outbound token, so nothing
// stands in for a required Authorization header taken from a caller header
// its synthesized request does not carry: the proxy refuses the call before
// dialing. Only the gated gateway, which signs the agent in, is a route.
func TestResolveAgentServerAddresses_AnonymousGatewayOmitsAnUnsatisfiableAuthorizationHeader(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	passthrough := f.remoteMember(t, ctx, remoteHeader{name: "Authorization", value: "", fromRequest: "X-Upstream-Authorization", secret: false})
	_, _ = f.gateway(t, "open", uuid.Nil, passthrough)
	gated, _ := f.gateway(t, "gated", f.issuer(t), passthrough)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{passthrough}})

	require.Equal(t, []uuid.UUID{gated.ID}, gatewayIDsOf(resolved[passthrough.ID]))
}

// The member request a gateway sends clones the headers the MCP SDK's
// client transport sets on a tool call, so a required pass-through from one
// of those resolves at dispatch, and the anonymous gateway is a route: the
// content type of every POST, and the protocol version negotiated at
// initialize. The proxy never applies a configured row under an unowned name,
// so a legacy required one imposes nothing either.
func TestResolveAgentServerAddresses_AnonymousGatewayResolvesHeadersItsTransportSets(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	format := f.remoteMember(t, ctx, remoteHeader{name: "X-Body-Format", value: "", fromRequest: "Content-Type", secret: false})
	negotiated := f.remoteMember(t, ctx, remoteHeader{name: "X-Upstream-Version", value: "", fromRequest: "Mcp-Protocol-Version", secret: false})
	unowned := f.remoteMember(t, ctx, remoteHeader{name: "Mcp-Method", value: "", fromRequest: "X-Caller-Method", secret: false})
	open, _ := f.gateway(t, "open", uuid.Nil, format, negotiated, unowned)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{format, negotiated, unowned}})

	for name, member := range map[string]mcpserversrepo.McpServer{"content type": format, "protocol version": negotiated, "unowned row": unowned} {
		require.Equal(t, map[uuid.UUID]gatewayRoute{open.ID: {admits: true, dependsOnSignIn: true}}, gatewayRoutesOf(resolved[member.ID]), name)
	}
}

// Dispatch refuses an anonymous call whose system environment still sends a
// stored secret while the organization blocks that. A public hosted member
// whose only tool sends one is no route through a gateway without an inbound
// issuer while the block is on, and is once it is off. The check reads secret
// names only, so an unreadable stored value does not fail the lookup, and an
// enabled feedback tool, answered before any environment is loaded, keeps the
// route under the block.
func TestResolveAgentServerAddresses_AnonymousGatewayFollowsTheStoredSecretPolicy(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	serveFeedback(t, f.ti)
	fx := setupPublicSecretsFixture(t, ctx, f.ti, true)
	// A gateway serves only members with a slug, so a public wrapper over the
	// fixture's toolset stands in for its own server, which has none.
	id, err := uuid.NewV7()
	require.NoError(t, err)
	server, err := mcpserversrepo.New(f.ti.conn).CreateMCPServer(t.Context(), mcpserversrepo.CreateMCPServerParams{
		ID:         id,
		ProjectID:  f.projectID,
		Name:       conv.ToPGText("secrets " + id.String()[:8]),
		Slug:       conv.ToPGText("secrets-" + uuid.NewString()[:8]),
		ToolsetID:  uuid.NullUUID{UUID: fx.toolset.ID, Valid: true},
		Visibility: mcpservers.VisibilityPublic,
	})
	require.NoError(t, err)
	open, _ := f.gateway(t, "open", uuid.Nil, server)
	query := agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{server}}

	setPublicSecretsBlocked(t, ctx, f.ti, f.organizationID, true)
	require.Empty(t, f.resolve(t, query)[server.ID].Gateways, "the policy blocks the member's only tool")

	setFeedbackTool(t, ctx, f.ti, server.ID, true, "")
	require.Equal(t, map[uuid.UUID]gatewayRoute{open.ID: {admits: true}}, gatewayRoutesOf(f.resolve(t, query)[server.ID]), "the feedback tool is callable under the block")
	setFeedbackTool(t, ctx, f.ti, server.ID, false, "")

	setPublicSecretsBlocked(t, ctx, f.ti, f.organizationID, false)
	require.Equal(t, map[uuid.UUID]gatewayRoute{open.ID: {admits: true}}, gatewayRoutesOf(f.resolve(t, query)[server.ID]))

	// Dispatch cannot complete a call over a secret it cannot decrypt, so the
	// member is no route; the rest of the answer is unaffected.
	other, _ := f.hostedServer(t, ctx, uuid.Nil)
	otherGateway, _ := f.gateway(t, "other", uuid.Nil, other)
	_, err = f.ti.conn.Exec(t.Context(), "UPDATE environment_entries SET value = 'unreadable' WHERE name = 'TEST_API_KEY' AND environment_id IN (SELECT id FROM environments WHERE project_id = $1)", f.projectID) //nolint:glint // notestingrawsql: no query stores a value that cannot be decrypted; this stands in for a corrupted secret
	require.NoError(t, err)
	query.Servers = []mcpserversrepo.McpServer{server, other}
	resolved := f.resolve(t, query)
	require.Empty(t, resolved[server.ID].Gateways, "an unreadable secret closes its own member")
	require.Equal(t, []uuid.UUID{otherGateway.ID}, gatewayIDsOf(resolved[other.ID]), "and leaves the other servers in the answer")
}

// serveResolvedMCPEndpoint has no branch for an unproxied server, so a
// managed endpoint that references one answers an error. It has no address.
func TestResolveAgentServerAddresses_UnproxiedServerHasNoAddress(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	unproxiedID, err := uuid.NewV7()
	require.NoError(t, err)
	unproxied, err := unproxiedmcprepo.New(f.ti.conn).CreateServer(t.Context(), unproxiedmcprepo.CreateServerParams{
		ID:          unproxiedID,
		ProjectID:   f.projectID,
		Name:        conv.ToPGText("unproxied"),
		Slug:        conv.ToPGText("unproxied-" + uuid.NewString()[:8]),
		Url:         "https://upstream.example.com/mcp/" + uuid.NewString(),
		Description: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	serverID, err := uuid.NewV7()
	require.NoError(t, err)
	server, err := mcpserversrepo.New(f.ti.conn).CreateMCPServer(t.Context(), mcpserversrepo.CreateMCPServerParams{
		ID:                   serverID,
		ProjectID:            f.projectID,
		Name:                 conv.ToPGText("unproxied server"),
		Slug:                 conv.ToPGText("unproxied-" + uuid.NewString()[:8]),
		UnproxiedMcpServerID: uuid.NullUUID{UUID: unproxied.ID, Valid: true},
		Visibility:           mcpservers.VisibilityPublic,
	})
	require.NoError(t, err)
	f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "unproxied-"+uuid.NewString()[:8])

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{server}})[server.ID]

	require.Nil(t, resolved.Address)
	require.Empty(t, resolved.Gateways)
}

// Dispatch checks a hosted member's toolset security before every call. An
// anonymous caller through a gateway without an inbound issuer brings no
// environment, so a toolset whose only scheme is an API key with no value
// configured fails every call there, and the gateway is no route to it. The
// gated gateway signs the agent in and still is.
func TestResolveAgentServerAddresses_AnonymousGatewayOmitsAHostedMemberItsToolsetSecurityRefuses(t *testing.T) {
	t.Parallel()
	ctx, f := newAddressFixtureWithContext(t)
	plain, _ := f.hostedServer(t, ctx, uuid.Nil)
	secured, toolset := f.hostedServer(t, ctx, uuid.Nil)
	f.ti.addToolWithSecurity(ctx, t, toolset.ID, f.projectID, f.organizationID)
	open, _ := f.gateway(t, "open", uuid.Nil, plain, secured)
	gated, _ := f.gateway(t, "gated", f.issuer(t), plain, secured)

	resolved := f.resolve(t, agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{plain, secured}})

	require.Equal(t, map[uuid.UUID]gatewayRoute{open.ID: {admits: true}, gated.ID: {admits: true}}, gatewayRoutesOf(resolved[plain.ID]))
	require.Equal(t, []uuid.UUID{gated.ID}, gatewayIDsOf(resolved[secured.ID]))
}

// The retired approvals server's rows stay, with their endpoints and gateway
// memberships, until a cleanup migration deletes them, and dispatch answers
// them as not found. Such a server has no address at all.
func TestResolveAgentServerAddresses_RetiredApprovalsServerHasNoAddress(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := f.server(t, "approvals-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
	endpoint := f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "approvals-"+uuid.NewString()[:8])
	gated, _ := f.gateway(t, "gated", f.issuer(t), server)
	query := agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{server}}

	before := f.resolve(t, query)[server.ID]
	require.Equal(t, publicAddress(f.platformURL(endpoint.Slug)), before.Address)
	require.Equal(t, []uuid.UUID{gated.ID}, gatewayIDsOf(before))

	_, err := f.ti.conn.Exec(t.Context(), "UPDATE mcp_servers SET builtin_backend = 'approvals', remote_mcp_server_id = NULL WHERE id = $1", server.ID) //nolint:glint // notestingrawsql: no query creates a first-party server any more; this stands in for a retained approvals row
	require.NoError(t, err)
	server.BuiltinBackend = conv.ToPGText("approvals")
	server.RemoteMcpServerID = uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	query.Servers = []mcpserversrepo.McpServer{server}

	after := f.resolve(t, query)[server.ID]
	require.Nil(t, after.Address)
	require.Empty(t, after.Gateways)
}

// Deleting a remote server or a tunnel leaves the server that wraps it in
// place with its endpoint and gateway membership. Dispatch cannot reach the
// source through either, so the server has no address at all.
func TestResolveAgentServerAddresses_DeletedProxySourceClosesEveryRoute(t *testing.T) {
	t.Parallel()
	t.Run("remote", func(t *testing.T) {
		t.Parallel()
		f := newAddressFixture(t)
		server := f.server(t, "remote-"+uuid.NewString()[:8], mcpservers.VisibilityPrivate, networkaccess.ModePublicOnly)
		f.assertDeletingSourceClosesEveryRoute(t, server, func() {
			_, err := remotemcprepo.New(f.ti.conn).DeleteServer(t.Context(), remotemcprepo.DeleteServerParams{ID: server.RemoteMcpServerID.UUID, ProjectID: f.projectID})
			require.NoError(t, err)
		})
	})
	t.Run("tunnel", func(t *testing.T) {
		t.Parallel()
		f := newAddressFixture(t)
		tunnelID, err := uuid.NewV7()
		require.NoError(t, err)
		tunnel, err := tunneledmcprepo.New(f.ti.conn).CreateServer(t.Context(), tunneledmcprepo.CreateServerParams{
			ID:                 tunnelID,
			ProjectID:          f.projectID,
			Name:               "tunnel-" + uuid.NewString()[:8],
			KeyHash:            uuid.NewString(),
			KeyPrefix:          "gram_tunnel_test",
			ResourceIdentifier: pgtype.Text{String: "", Valid: false},
		})
		require.NoError(t, err)
		serverID, err := uuid.NewV7()
		require.NoError(t, err)
		server, err := mcpserversrepo.New(f.ti.conn).CreateMCPServer(t.Context(), mcpserversrepo.CreateMCPServerParams{
			ID:                  serverID,
			ProjectID:           f.projectID,
			Name:                conv.ToPGText("tunneled server"),
			Slug:                conv.ToPGText("tunneled-" + uuid.NewString()[:8]),
			UserSessionIssuerID: uuid.NullUUID{UUID: f.issuer(t), Valid: true},
			TunneledMcpServerID: uuid.NullUUID{UUID: tunnel.ID, Valid: true},
			Visibility:          mcpservers.VisibilityPrivate,
		})
		require.NoError(t, err)
		f.assertDeletingSourceClosesEveryRoute(t, server, func() {
			_, err := tunneledmcprepo.New(f.ti.conn).DeleteServer(t.Context(), tunneledmcprepo.DeleteServerParams{ID: tunnel.ID, ProjectID: f.projectID})
			require.NoError(t, err)
		})
	})
}

// assertDeletingSourceClosesEveryRoute gives server an endpoint and a gated
// gateway, checks both are offered, runs deleteSource, and checks neither is.
func (f addressFixture) assertDeletingSourceClosesEveryRoute(t *testing.T, server mcpserversrepo.McpServer, deleteSource func()) {
	t.Helper()
	endpoint := f.endpoint(t, server.ID, uuid.Nil, uuid.Nil, "wrapper-"+uuid.NewString()[:8])
	gated, _ := f.gateway(t, "gated", f.issuer(t), server)
	query := agentmanagement.ServerAddressQuery{AgentProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, Servers: []mcpserversrepo.McpServer{server}}

	before := f.resolve(t, query)[server.ID]
	require.Equal(t, publicAddress(f.platformURL(endpoint.Slug)), before.Address)
	require.Equal(t, []uuid.UUID{gated.ID}, gatewayIDsOf(before))

	deleteSource()

	after := f.resolve(t, query)[server.ID]
	require.Nil(t, after.Address)
	require.Empty(t, after.Gateways)
}
