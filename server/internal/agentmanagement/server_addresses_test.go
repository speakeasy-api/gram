package agentmanagement

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/agents"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/remotemcptest"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const addressOrganization = "org-addresses"

// addressResolver stands in for the runtime. It records what the handler let
// through and answers a fixed address and gateway for every server asked.
// With privateOnly it serves every server on the private network only, which
// it withholds from a query that may not include private addresses.
type addressResolver struct {
	queries     []ServerAddressQuery
	gateways    []ResolvedGatewayAddress
	privateOnly bool
	err         error
}

func (r *addressResolver) resolve(_ context.Context, query ServerAddressQuery) (map[uuid.UUID]ResolvedServerAddresses, error) {
	r.queries = append(r.queries, query)
	if r.err != nil {
		return nil, r.err
	}
	out := map[uuid.UUID]ResolvedServerAddresses{}
	for _, server := range query.Servers {
		network := "public"
		if query.IncludePrivate {
			network = "private"
		}
		if r.privateOnly && !query.IncludePrivate {
			out[server.ID] = ResolvedServerAddresses{Address: nil, PrivateAddressWithheld: true, Gateways: r.gateways}
			continue
		}
		out[server.ID] = ResolvedServerAddresses{
			Address:                &ResolvedServerAddress{URL: "https://mcp.example.test/mcp/" + server.ID.String(), Network: network},
			PrivateAddressWithheld: false,
			Gateways:               r.gateways,
		}
	}
	return out, nil
}

type addressFixture struct {
	db       *pgxpool.Pool
	service  *Service
	resolver *addressResolver
	agent    agentsrepo.Agent
	project  uuid.UUID
}

func newAddressFixture(t *testing.T) addressFixture {
	t.Helper()
	db := newTestDB(t)
	seedOrganization(t, db, addressOrganization)
	seedOrganizationUser(t, db, addressOrganization, "owner")
	seedOrganizationUser(t, db, addressOrganization, "stranger")
	project := seedProject(t, db, addressOrganization, "addresses")
	agent, err := agentsrepo.New(db).CreateAgent(t.Context(), agentsrepo.CreateAgentParams{
		OrganizationID: addressOrganization, OwnerUserID: "owner", ProjectID: conv.ToNullUUID(project.ID), Name: "Addressed agent",
	})
	require.NoError(t, err)
	engine := authz.NewEngine(testenv.NewLogger(t), db, func(context.Context, string) (bool, error) { return false, nil }, nil)
	resolver := &addressResolver{}
	service := newTestService(db, engine).WithServerAddresses(resolver.resolve)
	service.authz = engine
	return addressFixture{db: db, service: service, resolver: resolver, agent: agent, project: project.ID}
}

func seedAddressedServer(t *testing.T, db *pgxpool.Pool, organizationID string, projectID uuid.UUID) mcpserversrepo.McpServer {
	t.Helper()
	ctx := t.Context()
	remote := remotemcptest.SeedServer(t, ctx, db, remotemcprepo.CreateServerParams{
		ProjectID: projectID, TransportType: "streamable-http", Url: "https://upstream.example.test/mcp/" + uuid.NewString(),
	})
	issuer, err := usersessionsrepo.New(db).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID: projectID, OrganizationID: conv.ToPGText(organizationID), Slug: "issuer-" + uuid.NewString(),
		AuthnChallengeMode: "chain",
		SessionDuration:    pgtype.Interval{Microseconds: time.Hour.Microseconds(), Valid: true},
	})
	require.NoError(t, err)
	id, err := uuid.NewV7()
	require.NoError(t, err)
	server, err := mcpserversrepo.New(db).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID: id, ProjectID: projectID,
		Name: conv.ToPGText("server " + id.String()[:8]), Slug: conv.ToPGText("server-" + id.String()[24:]),
		UserSessionIssuerID: uuid.NullUUID{UUID: issuer.ID, Valid: true},
		RemoteMcpServerID:   uuid.NullUUID{UUID: remote.ID, Valid: true},
		Visibility:          "private",
	})
	require.NoError(t, err)
	return server
}

func (f addressFixture) list(t *testing.T, userID string, grants []authz.Grant, serverIDs ...uuid.UUID) (*gen.ListAgentServerAddressesResult, error) {
	t.Helper()
	ids := make([]string, 0, len(serverIDs))
	for _, id := range serverIDs {
		ids = append(ids, id.String())
	}
	ctx := authz.GrantsToContext(validatedHumanContext(t, addressOrganization, userID), grants)
	return f.service.ListServerAddresses(ctx, &gen.ListServerAddressesPayload{AgentID: f.agent.ID.String(), McpServerIds: ids})
}

func mcpRead(id uuid.UUID) authz.Grant {
	return authz.NewGrant(authz.ScopeMCPRead, id.String())
}

// The agent's owner gets the address of each server they can read, resolved
// for the agent's own project binding, and nothing for one they cannot.
func TestListServerAddressesAnswersOnlyReadableServers(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	readable := seedAddressedServer(t, f.db, addressOrganization, f.project)
	hidden := seedAddressedServer(t, f.db, addressOrganization, f.project)

	result, err := f.list(t, "owner", []authz.Grant{mcpRead(readable.ID)}, readable.ID, hidden.ID, readable.ID)

	require.NoError(t, err)
	require.Equal(t, []*gen.AgentServerAddresses{{
		McpServerID: readable.ID.String(),
		Address:     &gen.AgentServerAddress{URL: "https://mcp.example.test/mcp/" + readable.ID.String(), Network: "public"},
		Gateways:    []*gen.AgentServerGatewayAddress{},
	}}, result.Servers)
	require.Len(t, f.resolver.queries, 1)
	query := f.resolver.queries[0]
	require.Equal(t, addressOrganization, query.OrganizationID)
	require.Equal(t, uuid.NullUUID{UUID: f.project, Valid: true}, query.AgentProjectID)
	require.Len(t, query.Servers, 1, "the runtime is asked about readable servers only, each once")
	require.Equal(t, readable.ID, query.Servers[0].ID)
	require.False(t, query.IncludePrivate)
}

// Someone who may not read the agent learns nothing, even about a server
// they can read.
func TestListServerAddressesRequiresAgentRead(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := seedAddressedServer(t, f.db, addressOrganization, f.project)

	_, err := f.list(t, "stranger", []authz.Grant{mcpRead(server.ID)}, server.ID)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Empty(t, f.resolver.queries)

	seedGrant(t, t.Context(), f.db, addressOrganization, urn.NewPrincipal(urn.PrincipalTypeUser, "stranger"), authz.ScopeAgentRead, f.agent.ID.String())
	result, err := f.list(t, "stranger", []authz.Grant{mcpRead(server.ID)}, server.ID)
	require.NoError(t, err)
	require.Len(t, result.Servers, 1)
}

// A server in another organization reads as absent, whatever the caller's
// grants name. A server in another project of the caller's organization is
// answered only with read on that server.
func TestListServerAddressesKeepsTenantsAndProjectsApart(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	seedOrganization(t, f.db, "org-addresses-other")
	foreignProject := seedProject(t, f.db, "org-addresses-other", "foreign")
	foreign := seedAddressedServer(t, f.db, "org-addresses-other", foreignProject.ID)
	siblingProject := seedProject(t, f.db, addressOrganization, "sibling")
	sibling := seedAddressedServer(t, f.db, addressOrganization, siblingProject.ID)
	everyServerHere := authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   authz.WildcardResource,
		authz.SelectorKeyProjectID:    f.project.String(),
	})

	result, err := f.list(t, "owner", []authz.Grant{authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource)}, foreign.ID)
	require.NoError(t, err)
	require.Empty(t, result.Servers)
	require.Empty(t, f.resolver.queries, "the runtime is never asked about another organization's server")

	result, err = f.list(t, "owner", []authz.Grant{everyServerHere}, sibling.ID)
	require.NoError(t, err)
	require.Empty(t, result.Servers)
	require.Empty(t, f.resolver.queries)

	result, err = f.list(t, "owner", []authz.Grant{everyServerHere, mcpRead(sibling.ID)}, sibling.ID)
	require.NoError(t, err)
	require.Len(t, result.Servers, 1)
}

// A gateway is named only to a caller who can read it, and in a stable order.
func TestListServerAddressesHidesUnreadableGateways(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := seedAddressedServer(t, f.db, addressOrganization, f.project)
	visible, hidden, first := uuid.New(), uuid.New(), uuid.New()
	gateway := func(id uuid.UUID, name string, admits bool) ResolvedGatewayAddress {
		return ResolvedGatewayAddress{
			ID: id, ProjectID: f.project, Name: name, AdmitsMachineCallers: admits,
			Address: ResolvedServerAddress{URL: "https://mcp.example.test/mcp/" + name, Network: "public"},
		}
	}
	support := gateway(visible, "support", false)
	support.AdmissionDependsOnCredential = true
	billing := gateway(first, "billing", true)
	billing.DependsOnServerSignIn = true
	f.resolver.gateways = []ResolvedGatewayAddress{support, gateway(hidden, "finance", true), billing}

	result, err := f.list(t, "owner", []authz.Grant{mcpRead(server.ID), mcpRead(visible), mcpRead(first)}, server.ID)

	require.NoError(t, err)
	require.Len(t, result.Servers, 1)
	require.Equal(t, []*gen.AgentServerGatewayAddress{
		{ID: first.String(), ProjectID: f.project.String(), Name: "billing", AdmitsMachineCallers: true, DependsOnServerSignIn: true, Address: &gen.AgentServerAddress{URL: "https://mcp.example.test/mcp/billing", Network: "public"}},
		{ID: visible.String(), ProjectID: f.project.String(), Name: "support", AdmitsMachineCallers: false, AdmissionDependsOnCredential: true, Address: &gen.AgentServerAddress{URL: "https://mcp.example.test/mcp/support", Network: "public"}},
	}, result.Servers[0].Gateways)
}

// Private-network addresses carry the organization's ingress host, which
// only an organization admin may read. Anyone else is told that a private
// address is withheld, without the address.
func TestListServerAddressesAsksForPrivateAddressesOnlyForOrganizationAdmins(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	f.resolver.privateOnly = true
	server := seedAddressedServer(t, f.db, addressOrganization, f.project)

	reader, err := f.list(t, "owner", []authz.Grant{mcpRead(server.ID), authz.NewGrant(authz.ScopeOrgRead, addressOrganization)}, server.ID)
	require.NoError(t, err)
	admin, err := f.list(t, "owner", []authz.Grant{mcpRead(server.ID), authz.NewGrant(authz.ScopeOrgAdmin, addressOrganization)}, server.ID)
	require.NoError(t, err)

	require.Len(t, f.resolver.queries, 2)
	require.False(t, f.resolver.queries[0].IncludePrivate)
	require.True(t, f.resolver.queries[1].IncludePrivate)
	require.Nil(t, reader.Servers[0].Address)
	require.True(t, reader.Servers[0].PrivateAddressWithheld)
	require.Equal(t, &gen.AgentServerAddress{URL: "https://mcp.example.test/mcp/" + server.ID.String(), Network: "private"}, admin.Servers[0].Address)
	require.False(t, admin.Servers[0].PrivateAddressWithheld)
}

// A runtime failure is an error, never an empty or partial answer, and a
// server started without the runtime fails closed.
func TestListServerAddressesFailsWhenTheRuntimeCannotAnswer(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	server := seedAddressedServer(t, f.db, addressOrganization, f.project)

	f.resolver.err = errors.New("resolve endpoints")
	result, err := f.list(t, "owner", []authz.Grant{mcpRead(server.ID)}, server.ID)
	require.Error(t, err)
	require.Nil(t, result)

	f.service.WithServerAddresses(nil)
	result, err = f.list(t, "owner", []authz.Grant{mcpRead(server.ID)}, server.ID)
	require.Error(t, err)
	require.Nil(t, result)
}

func TestListServerAddressesRejectsMalformedIDs(t *testing.T) {
	t.Parallel()
	f := newAddressFixture(t)
	ctx := validatedHumanContext(t, addressOrganization, "owner")

	_, err := f.service.ListServerAddresses(ctx, &gen.ListServerAddressesPayload{AgentID: f.agent.ID.String(), McpServerIds: []string{"not-a-uuid"}})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = f.service.ListServerAddresses(ctx, &gen.ListServerAddressesPayload{AgentID: f.agent.ID.String(), McpServerIds: []string{uuid.Nil.String()}})
	requireOopsCode(t, err, oops.CodeBadRequest)
}
