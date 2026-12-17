package agentmanagement

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/agents"
	"github.com/speakeasy-api/gram/server/internal/authz"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// errServerAddressesUnconfigured is returned when the server was started
// without the runtime resolver that answers where a server is served.
var errServerAddressesUnconfigured = errors.New("server address resolver is not configured")

// ServerAddressQuery asks the runtime where an agent can call servers. The
// caller has already authorized every server in it.
type ServerAddressQuery struct {
	OrganizationID string
	// AgentProjectID is the project the agent is bound to. Its credentials act
	// in that project only, which gateway admission checks.
	AgentProjectID uuid.NullUUID
	Servers        []mcpserversrepo.McpServer
	// IncludePrivate allows addresses on the organization's private network
	// ingress, whose host only an organization admin may read. Without it a
	// server served only there is reported as having a withheld address.
	IncludePrivate bool
}

// ResolvedServerAddress is one address the runtime serves.
type ResolvedServerAddress struct {
	URL string
	// Network is "public" or "private".
	Network string
}

// ResolvedGatewayAddress is a gateway that serves a server as a member.
type ResolvedGatewayAddress struct {
	ID                   uuid.UUID
	ProjectID            uuid.UUID
	Name                 string
	Address              ResolvedServerAddress
	AdmitsMachineCallers bool
	// AdmissionDependsOnCredential is set, with AdmitsMachineCallers false,
	// when admission turns on the project of the credential the agent
	// presents: an agent bound to no project acts in its credential's.
	AdmissionDependsOnCredential bool
	// DependsOnServerSignIn is set when a gateway that runs no caller
	// admission serves the server, but whether an anonymous call reaches it
	// turns on the server's own sign-in upstream. AdmitsMachineCallers still
	// reports the gateway's admission alone.
	DependsOnServerSignIn bool
}

// ResolvedServerAddresses is every address one server is served at.
type ResolvedServerAddresses struct {
	// Address is nil when the runtime serves the server at none of its own
	// endpoints, or only at a private one the caller may not see.
	Address *ResolvedServerAddress
	// PrivateAddressWithheld is set when Address is nil because the server's
	// own address is on the private network and the caller may not read it.
	PrivateAddressWithheld bool
	Gateways               []ResolvedGatewayAddress
}

// ServerAddressResolver answers where the runtime serves each server, keyed by
// server ID. The MCP runtime implements it with the endpoint resolution,
// lockdown and gateway admission code that serves requests, so this package
// holds no copy of those rules.
type ServerAddressResolver func(ctx context.Context, query ServerAddressQuery) (map[uuid.UUID]ResolvedServerAddresses, error)

// WithServerAddresses configures the runtime resolver behind
// ListServerAddresses. Without it the method fails closed.
func (s *Service) WithServerAddresses(resolver ServerAddressResolver) *Service {
	s.serverAddresses = resolver
	return s
}

// ListServerAddresses answers where the agent can call each requested server:
// at the server's own address, and through each gateway that serves it.
//
// It reveals nothing the caller could not already read. The agent needs the
// read predicate, each server and each gateway needs mcp:read (the checks
// behind mcpServers.list and metaMcp.list), and a private-network address
// needs org:admin (the check behind networkIngress.get): another caller is
// told only that a private address is withheld, never the address. A server
// or gateway that fails its check is left out, exactly like one that does not
// exist. Repeated server IDs are answered once, in first-occurrence order.
func (s *Service) ListServerAddresses(ctx context.Context, payload *gen.ListServerAddressesPayload) (*gen.ListAgentServerAddressesResult, error) {
	agentID, err := parseAgentID(payload.AgentID)
	if err != nil {
		return nil, err
	}
	serverIDs := make([]uuid.UUID, 0, len(payload.McpServerIds))
	for _, raw := range payload.McpServerIds {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server id")
		}
		if !slices.Contains(serverIDs, id) {
			serverIDs = append(serverIDs, id)
		}
	}

	human, agent, err := s.authorizer.RequireAgent(ctx, s.db, agentID, OwnedAgentRead)
	if err != nil {
		return nil, s.serviceError(ctx, err, "list agent server addresses")
	}
	if s.serverAddresses == nil {
		return nil, s.serviceError(ctx, errServerAddressesUnconfigured, "list agent server addresses")
	}
	organizationID := human.Auth.ActiveOrganizationID

	// Loaded inside the caller's organization: an id from another tenant
	// reads as absent.
	queries := mcpserversrepo.New(s.db)
	candidates := make([]mcpserversrepo.McpServer, 0, len(serverIDs))
	checks := make([]authz.Check, 0, len(serverIDs))
	for _, id := range serverIDs {
		server, err := queries.GetMCPServerByIDAndOrganizationID(ctx, mcpserversrepo.GetMCPServerByIDAndOrganizationIDParams{ID: id, OrganizationID: organizationID})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, s.serviceError(ctx, err, "load mcp server")
		}
		candidates = append(candidates, server)
		checks = append(checks, serveraccess.ReadCheck(server.ProjectID, server.ID, server.ToolsetID))
	}
	if len(candidates) == 0 {
		return &gen.ListAgentServerAddressesResult{Servers: []*gen.AgentServerAddresses{}}, nil
	}
	decisions, err := s.authz.Decide(ctx, checks...)
	if err != nil {
		return nil, s.serviceError(ctx, err, "authorize mcp servers")
	}
	readable := make([]mcpserversrepo.McpServer, 0, len(candidates))
	for i, server := range candidates {
		if decisions.Each[i].Allowed {
			readable = append(readable, server)
		}
	}
	if len(readable) == 0 {
		return &gen.ListAgentServerAddressesResult{Servers: []*gen.AgentServerAddresses{}}, nil
	}

	admin, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom(organizationID)).Admin())
	if err != nil {
		return nil, s.serviceError(ctx, err, "authorize private network addresses")
	}

	resolved, err := s.serverAddresses(ctx, ServerAddressQuery{
		OrganizationID: organizationID,
		AgentProjectID: agent.ProjectID,
		Servers:        readable,
		IncludePrivate: admin.AllAllowed,
	})
	if err != nil {
		return nil, s.serviceError(ctx, err, "resolve agent server addresses")
	}

	// One decision for every gateway named, each asked once.
	type gatewayKey struct{ id, projectID uuid.UUID }
	var gatewayKeys []gatewayKey
	for _, server := range readable {
		for _, gateway := range resolved[server.ID].Gateways {
			key := gatewayKey{id: gateway.ID, projectID: gateway.ProjectID}
			if !slices.Contains(gatewayKeys, key) {
				gatewayKeys = append(gatewayKeys, key)
			}
		}
	}
	readableGateways := make(map[gatewayKey]bool, len(gatewayKeys))
	if len(gatewayKeys) > 0 {
		gatewayChecks := make([]authz.Check, 0, len(gatewayKeys))
		for _, key := range gatewayKeys {
			gatewayChecks = append(gatewayChecks, authz.MCPServer(authz.MCPServerIDOf(key.id), authz.ProjectIDOf(key.projectID)).Read())
		}
		gatewayDecisions, err := s.authz.Decide(ctx, gatewayChecks...)
		if err != nil {
			return nil, s.serviceError(ctx, err, "authorize gateways")
		}
		for i, key := range gatewayKeys {
			readableGateways[key] = gatewayDecisions.Each[i].Allowed
		}
	}

	servers := make([]*gen.AgentServerAddresses, 0, len(readable))
	for _, server := range readable {
		addresses := resolved[server.ID]
		view := &gen.AgentServerAddresses{
			McpServerID:            server.ID.String(),
			Address:                serverAddressView(addresses.Address),
			PrivateAddressWithheld: addresses.PrivateAddressWithheld,
			Gateways:               make([]*gen.AgentServerGatewayAddress, 0, len(addresses.Gateways)),
		}
		for _, gateway := range addresses.Gateways {
			if !readableGateways[gatewayKey{id: gateway.ID, projectID: gateway.ProjectID}] {
				continue
			}
			view.Gateways = append(view.Gateways, &gen.AgentServerGatewayAddress{
				ID:                           gateway.ID.String(),
				ProjectID:                    gateway.ProjectID.String(),
				Name:                         gateway.Name,
				Address:                      serverAddressView(&gateway.Address),
				AdmitsMachineCallers:         gateway.AdmitsMachineCallers,
				AdmissionDependsOnCredential: gateway.AdmissionDependsOnCredential,
				DependsOnServerSignIn:        gateway.DependsOnServerSignIn,
			})
		}
		slices.SortStableFunc(view.Gateways, func(a, b *gen.AgentServerGatewayAddress) int {
			if byName := strings.Compare(a.Name, b.Name); byName != 0 {
				return byName
			}
			return strings.Compare(a.ID, b.ID)
		})
		servers = append(servers, view)
	}
	return &gen.ListAgentServerAddressesResult{Servers: servers}, nil
}

func serverAddressView(address *ResolvedServerAddress) *gen.AgentServerAddress {
	if address == nil {
		return nil
	}
	return &gen.AgentServerAddress{URL: address.URL, Network: address.Network}
}
