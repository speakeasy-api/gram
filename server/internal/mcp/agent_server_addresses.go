package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints/endpointaddr"
	endpointrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/netingress"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	networkingressrepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	tunneledmcprepo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// agentAddressScope is what every address in one answer is resolved against:
// the organization's custom-domain lockdown and its private network ingress.
type agentAddressScope struct {
	organizationID string
	lockdown       customdomains.Lockdown
	// ingress is the organization's private ingress while the private
	// listener serves it, nil otherwise.
	ingress *servingIngress
	// showPrivate allows a private address in the answer. Without it a
	// private address is only reported as withheld.
	showPrivate bool
	// domains names the custom domain of each endpoint on one.
	domains map[uuid.UUID]endpointDomain
}

// endpointDomain is the custom domain an endpoint is on.
type endpointDomain struct {
	name string
	// serving is set once the custom-domain middleware serves the domain
	// publicly: verified and activated.
	serving bool
}

// servingIngress is a private network ingress the private listener serves.
type servingIngress struct {
	row networkingressrepo.NetworkIngress
	// host is the ingress's host as the listener matches it.
	host string
}

// surfaceAddress is where one server or gateway is served on one network:
// address is nil when it is served at none of its endpoints there.
type surfaceAddress struct {
	address    *agentmanagement.ResolvedServerAddress
	metaServer *metamcprepo.MetaMcpServer
}

// gatewaySurface keys a gateway's resolution on one network.
type gatewaySurface struct {
	gatewayID uuid.UUID
	surface   networkaccess.Surface
}

// ResolveAgentServerAddresses answers where the runtime serves each server in
// the query: at its own endpoints, and through each stored gateway that serves
// it as a member. It is the management API's view of the serving path, so it
// decides nothing itself:
//
//   - an endpoint counts only when mcpendpoints.Resolve, the resolver every
//     MCP request goes through, allows it in its own namespace on that
//     network. That covers a disabled server or gateway, the network access
//     mode, the organization's serving state and tenant ownership;
//   - a public tunneled server counts only while its owner consents to public
//     serving (tunneledPublicConsent, the check serveResolvedMCPEndpoint makes);
//   - a public custom-domain endpoint counts only while its domain serves,
//     and a platform-host endpoint is refused while the organization's custom
//     domain lockdown applies, the rule endpointCustomDomainLockdown enforces;
//   - a private endpoint counts only in the namespace the organization's
//     ingress is pinned to, on a host the private listener serves
//     (netingress.IngressLookup.ByDNSName);
//   - a server whose backing toolset, remote server or tunnel is gone, or a
//     retired first-party server, has no address at all (backingSourceLive);
//   - a gateway serves a member only on a network the member's own mode
//     allows (servableOnSurface), only while its serving snapshot would keep
//     the member (storedGatewayServesMember), and admits the agent only when
//     gatewayTarget.admits does. A gateway without an inbound issuer runs no
//     caller admission, so it serves the agent only a member an anonymous
//     caller may reach; one that signs callers in upstream is listed as
//     depending on that sign-in rather than claimed or hidden.
//
// Only stored gateways are answered. The Project Gateway is derived from the
// caller's access rather than from membership, and agents.getRuntimeGateway
// already gives its address; the Organization Gateway admits people only.
func (s *Service) ResolveAgentServerAddresses(ctx context.Context, query agentmanagement.ServerAddressQuery) (map[uuid.UUID]agentmanagement.ResolvedServerAddresses, error) {
	lockdown, err := s.organizationLockdown(ctx, s.logger, query.OrganizationID)
	if err != nil {
		return nil, err
	}
	ingress, err := s.servingPrivateIngress(ctx, query.OrganizationID)
	if err != nil {
		return nil, err
	}
	scope := agentAddressScope{
		organizationID: query.OrganizationID,
		lockdown:       lockdown,
		ingress:        ingress,
		showPrivate:    query.IncludePrivate,
		domains:        map[uuid.UUID]endpointDomain{},
	}

	byProject := map[uuid.UUID][]mcpserversrepo.McpServer{}
	for _, server := range query.Servers {
		byProject[server.ProjectID] = append(byProject[server.ProjectID], server)
	}

	out := make(map[uuid.UUID]agentmanagement.ResolvedServerAddresses, len(query.Servers))
	for projectID, servers := range byProject {
		serverIDs := make([]uuid.UUID, 0, len(servers))
		for _, server := range servers {
			serverIDs = append(serverIDs, server.ID)
		}

		ownRows, err := endpointrepo.New(s.db).ListAgentAddressMCPEndpointsByMCPServerIDs(ctx, endpointrepo.ListAgentAddressMCPEndpointsByMCPServerIDsParams{
			OrganizationID: query.OrganizationID,
			ProjectID:      projectID,
			McpServerIds:   serverIDs,
		})
		if err != nil {
			return nil, fmt.Errorf("list server endpoints: %w", err)
		}
		own := map[uuid.UUID][]endpointrepo.McpEndpoint{}
		for _, row := range ownRows {
			own[row.McpEndpoint.McpServerID.UUID] = append(own[row.McpEndpoint.McpServerID.UUID], row.McpEndpoint)
			if row.CustomDomain.Valid {
				scope.domains[row.McpEndpoint.ID] = endpointDomain{name: row.CustomDomain.String, serving: row.CustomDomainServing}
			}
		}

		// The members a gateway serves, filtered as the serving path filters
		// them: a member whose server is disabled or has no slug is not served.
		gatewayRows, err := endpointrepo.New(s.db).ListAgentAddressGatewayEndpointsByMemberMCPServerIDs(ctx, endpointrepo.ListAgentAddressGatewayEndpointsByMemberMCPServerIDsParams{
			OrganizationID: query.OrganizationID,
			ProjectID:      projectID,
			McpServerIds:   serverIDs,
		})
		if err != nil {
			return nil, fmt.Errorf("list gateway endpoints: %w", err)
		}
		type servingGateway struct {
			id   uuid.UUID
			name string
		}
		serving := map[uuid.UUID][]servingGateway{}
		gatewayEndpoints := map[uuid.UUID][]endpointrepo.McpEndpoint{}
		for _, row := range gatewayRows {
			gatewayID := row.McpEndpoint.MetaMcpServerID.UUID
			if !slices.ContainsFunc(serving[row.MemberMcpServerID], func(g servingGateway) bool { return g.id == gatewayID }) {
				serving[row.MemberMcpServerID] = append(serving[row.MemberMcpServerID], servingGateway{id: gatewayID, name: row.GatewayName})
			}
			if !slices.ContainsFunc(gatewayEndpoints[gatewayID], func(e endpointrepo.McpEndpoint) bool { return e.ID == row.McpEndpoint.ID }) {
				gatewayEndpoints[gatewayID] = append(gatewayEndpoints[gatewayID], row.McpEndpoint)
			}
			if row.CustomDomain.Valid {
				scope.domains[row.McpEndpoint.ID] = endpointDomain{name: row.CustomDomain.String, serving: row.CustomDomainServing}
			}
		}

		// Hosted members are placed as the serving snapshot places them, from
		// assignments loaded once for the project.
		var hostedIDs []uuid.UUID
		for _, server := range servers {
			if server.ToolsetID.Valid {
				hostedIDs = append(hostedIDs, server.ID)
			}
		}
		assignments, err := s.hostedAssignments(ctx, query.OrganizationID, hostedIDs)
		if err != nil {
			return nil, err
		}

		// Each gateway's members as its serving snapshot lists them, loaded
		// once per gateway in a request.
		gatewayMembers := map[uuid.UUID]map[uuid.UUID]metaMember{}
		membersOf := func(gatewayID uuid.UUID) (map[uuid.UUID]metaMember, error) {
			if members, ok := gatewayMembers[gatewayID]; ok {
				return members, nil
			}
			members, err := s.storedGatewayMembers(ctx, query.OrganizationID, gatewayID, projectID)
			if err != nil {
				return nil, err
			}
			gatewayMembers[gatewayID] = members
			return members, nil
		}

		// A gateway resolves the same way for every member it serves, so each
		// is resolved at most once per network in a request.
		resolvedGateways := map[gatewaySurface]surfaceAddress{}
		gatewayOn := func(gatewayID uuid.UUID, surface networkaccess.Surface) (surfaceAddress, error) {
			key := gatewaySurface{gatewayID: gatewayID, surface: surface}
			if resolved, ok := resolvedGateways[key]; ok {
				return resolved, nil
			}
			resolved, err := s.addressOnSurface(ctx, scope, gatewayEndpoints[gatewayID], surface)
			if err != nil {
				return surfaceAddress{}, err
			}
			resolvedGateways[key] = resolved
			return resolved, nil
		}

		for _, server := range servers {
			resolved := agentmanagement.ResolvedServerAddresses{Address: nil, PrivateAddressWithheld: false, Gateways: nil}
			// A server whose backing toolset, remote server or tunnel is gone
			// is served neither at its own address nor through a gateway.
			live, err := s.backingSourceLive(ctx, &server)
			if err != nil {
				return nil, err
			}
			if !live {
				out[server.ID] = resolved
				continue
			}
			public, err := s.addressOnSurface(ctx, scope, own[server.ID], networkaccess.SurfacePublic)
			if err != nil {
				return nil, err
			}
			resolved.Address = public.address
			if resolved.Address == nil {
				private, err := s.addressOnSurface(ctx, scope, own[server.ID], networkaccess.SurfacePrivate)
				if err != nil {
					return nil, err
				}
				switch {
				case private.address == nil:
				case scope.showPrivate:
					resolved.Address = private.address
				default:
					resolved.PrivateAddressWithheld = true
				}
			}

			for _, gateway := range serving[server.ID] {
				var found surfaceAddress
				if servableOnSurface(server.NetworkAccessMode, networkaccess.SurfacePublic) {
					found, err = gatewayOn(gateway.id, networkaccess.SurfacePublic)
					if err != nil {
						return nil, err
					}
				}
				if found.address == nil && scope.showPrivate && servableOnSurface(server.NetworkAccessMode, networkaccess.SurfacePrivate) {
					found, err = gatewayOn(gateway.id, networkaccess.SurfacePrivate)
					if err != nil {
						return nil, err
					}
				}
				if found.address == nil || found.metaServer == nil {
					continue
				}
				members, err := membersOf(gateway.id)
				if err != nil {
					return nil, err
				}
				member, listed := members[server.ID]
				if !listed {
					continue
				}
				reach, err := s.storedGatewayServesMember(ctx, query.OrganizationID, member, assignments[server.ID], !found.metaServer.UserSessionIssuerID.Valid)
				if err != nil {
					return nil, err
				}
				if reach == memberNotServed {
					continue
				}
				// Admission is the gateway's alone; whether a call it admits
				// reaches the member is answered separately.
				admission, err := storedGatewayAdmitsAgent(found.metaServer, projectID, query.AgentProjectID)
				if err != nil {
					return nil, err
				}
				resolved.Gateways = append(resolved.Gateways, agentmanagement.ResolvedGatewayAddress{
					ID:                           gateway.id,
					ProjectID:                    projectID,
					Name:                         gateway.name,
					Address:                      *found.address,
					AdmitsMachineCallers:         admission.admits,
					AdmissionDependsOnCredential: admission.dependsOnCredential,
					DependsOnServerSignIn:        reach == memberDependsOnSignIn,
				})
			}
			out[server.ID] = resolved
		}
	}
	return out, nil
}

// addressOnSurface picks the one address to give for a server's or a
// gateway's endpoints on one network: the primary endpoint when the runtime
// serves it there, and the next eligible endpoint in primary order otherwise.
// The meta server row is returned for a gateway endpoint.
func (s *Service) addressOnSurface(ctx context.Context, scope agentAddressScope, endpoints []endpointrepo.McpEndpoint, surface networkaccess.Surface) (surfaceAddress, error) {
	none := surfaceAddress{address: nil, metaServer: nil}
	privateNamespace := mcpendpoints.NamespacePlatform
	if surface == networkaccess.SurfacePrivate {
		if scope.ingress == nil {
			return none, nil
		}
		namespace, err := privateEndpointNamespace(scope.ingress.row.EndpointNamespaceKind)
		if err != nil {
			// A namespace this build does not know is one the listener refuses.
			return none, nil
		}
		privateNamespace = namespace
	}

	for _, endpoint := range endpointsInPrimaryOrder(endpoints) {
		input := mcpendpoints.ResolutionInput{
			Slug:                 endpoint.Slug,
			NamespaceKind:        mcpendpoints.NamespacePlatform,
			CustomDomainID:       endpoint.CustomDomainID,
			ExpectedOrganization: scope.organizationID,
			Surface:              surface,
		}
		if surface == networkaccess.SurfacePrivate {
			// The private listener resolves slugs in its ingress's namespace
			// only, whether or not that domain serves publicly.
			if endpoint.CustomDomainID != scope.ingress.row.CustomDomainID {
				continue
			}
			input.NamespaceKind = privateNamespace
			input.CustomDomainID = scope.ingress.row.CustomDomainID
		} else if endpoint.CustomDomainID.Valid {
			if !scope.domains[endpoint.ID].serving {
				// The custom-domain middleware refuses every request to it.
				continue
			}
			input.NamespaceKind = mcpendpoints.NamespaceCustomDomain
		} else if scope.lockdown.LockedDown {
			// The platform hosts refuse the organization's MCP traffic.
			continue
		}

		result, err := mcpendpoints.Resolve(ctx, s.db, s.logger, input)
		if err != nil {
			return none, fmt.Errorf("resolve %s endpoint: %w", surface, err)
		}
		if !servesEndpoint(result, &endpoint) {
			continue
		}
		if result.Server != nil && isTunneledPublic(result.Server) {
			_, refusal, err := s.tunneledPublicConsent(ctx, &endpoint, result.Server)
			if err != nil {
				return none, err
			}
			if refusal != "" {
				// serveResolvedMCPEndpoint answers not found.
				continue
			}
		}

		address := ""
		if surface == networkaccess.SurfacePrivate {
			address, err = url.JoinPath("https://"+scope.ingress.host, "mcp", endpoint.Slug)
			if err != nil {
				return none, fmt.Errorf("build private endpoint URL: %w", err)
			}
		} else {
			address, err = s.publicEndpointURL(&endpoint, scope.domains[endpoint.ID].name)
			if err != nil {
				return none, err
			}
		}
		if address == "" {
			continue
		}
		return surfaceAddress{
			address:    &agentmanagement.ResolvedServerAddress{URL: address, Network: string(surface)},
			metaServer: result.MetaServer,
		}, nil
	}
	return none, nil
}

// servesEndpoint reports whether the resolver serves this endpoint row at its
// own address.
func servesEndpoint(result mcpendpoints.ResolutionResult, endpoint *endpointrepo.McpEndpoint) bool {
	return result.Found && result.Allowed && result.Endpoint != nil && result.Endpoint.ID == endpoint.ID
}

// backingSourceLive reports whether the toolset, remote server or tunnel a
// server wraps still exists, read with the lookups dispatch makes. Dispatch
// cannot serve a server whose source is gone, at its own address or as a
// gateway member, whichever server wraps it:
//
//   - a toolset is loaded by serveResolvedMCPEndpoint and loadMemberToolset;
//   - a remote server by remoteBackendProxyBuilder;
//   - a tunnel by resolveUpstreamResource and tunneledPublicConsent.
//
// A retired first-party server (the approvals server) has no live source:
// its rows stay until a cleanup migration deletes them, and
// serveResolvedMCPEndpoint answers them as not found. Neither has an
// unproxied server: serveResolvedMCPEndpoint has no branch for it, and a
// gateway leaves it out (candidateBackend).
func (s *Service) backingSourceLive(ctx context.Context, server *mcpserversrepo.McpServer) (bool, error) {
	var err error
	switch {
	case server.BuiltinBackend.Valid, server.UnproxiedMcpServerID.Valid:
		return false, nil
	case server.ToolsetID.Valid:
		_, err = toolsets_repo.New(s.db).GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{
			ID:        server.ToolsetID.UUID,
			ProjectID: server.ProjectID,
		})
	case server.RemoteMcpServerID.Valid:
		_, err = remotemcprepo.New(s.db).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{
			ID:        server.RemoteMcpServerID.UUID,
			ProjectID: server.ProjectID,
		})
	case server.TunneledMcpServerID.Valid:
		_, err = tunneledmcprepo.New(s.db).GetServerByID(ctx, tunneledmcprepo.GetServerByIDParams{
			ID:        server.TunneledMcpServerID.UUID,
			ProjectID: server.ProjectID,
		})
	default:
		return true, nil
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("load backing source: %w", err)
	}
	return true, nil
}

// storedGatewayMembers is a stored gateway's members as its serving snapshot
// lists them (resolveMetaMemberSnapshot), keyed by server, before caller
// admission. A member with no gateway dispatch path is left out, as there.
func (s *Service) storedGatewayMembers(ctx context.Context, organizationID string, gatewayID, projectID uuid.UUID) (map[uuid.UUID]metaMember, error) {
	rows, err := metamcprepo.New(s.db).ListServableMetaMCPMembers(ctx, metamcprepo.ListServableMetaMCPMembersParams{
		MetaMcpServerID: gatewayID,
		ProjectID:       projectID,
	})
	if err != nil {
		return nil, fmt.Errorf("list gateway members: %w", err)
	}
	fromAssociations := feature.UpstreamIssuerFromAssociations(ctx, s.features, organizationID)
	members := make(map[uuid.UUID]metaMember, len(rows))
	for _, row := range rows {
		candidate := storedMemberCandidate(row, projectID)
		backend, dispatchable := candidateBackend(candidate)
		if !dispatchable {
			continue
		}
		members[candidate.serverID] = newMetaMember(candidate, backend, fromAssociations)
	}
	return members, nil
}

// memberReach is how a stored gateway serves one member to the agent.
type memberReach int

const (
	// memberNotServed: the gateway gives the agent no route to the member.
	memberNotServed memberReach = iota
	// memberServed: the gateway serves the member to the agent.
	memberServed
	// memberDependsOnSignIn: a gateway without an inbound issuer serves the
	// member, but whether an anonymous call reaches anything turns on the
	// member's upstream sign-in, which dispatch settles per header and per
	// tool. The route is listed without being claimed.
	memberDependsOnSignIn
)

// storedGatewayServesMember reports how a stored gateway serves member, by
// the checks its serving path makes:
//
//   - a hosted member is placed by its upstream assignment (placeHostedMember)
//     and needs a servable toolset (servableMemberToolset);
//   - a gateway without an inbound issuer runs no caller admission
//     (admitMetaGate), so it serves only what an anonymous caller reaches: a
//     public server (memberConnectDecision) whose toolset, if any, is hosted
//     publicly (memberToolsetConnectAllowed) and whose toolset security an
//     anonymous caller satisfies (checkToolsetSecurity), whose required
//     headers resolve without a caller or an outbound token
//     (remoteMemberAuth), and whose stored credential headers the
//     organization lets anonymous callers send
//     (refuseAnonymousRemoteCredentials). Such a member that signs callers in
//     upstream (memberNeedsSignIn) depends on that sign-in.
func (s *Service) storedGatewayServesMember(ctx context.Context, organizationID string, member metaMember, assignment hostedAssignment, issuerless bool) (memberReach, error) {
	if member.backend == metaMemberBackendHosted {
		if err := placeHostedMember(&member, assignment); err != nil {
			return memberNotServed, nil
		}
		toolset, public, servable, err := s.servableMemberToolset(ctx, member)
		if err != nil || !servable {
			return memberNotServed, err
		}
		if !issuerless {
			return memberServed, nil
		}
		if member.visibility != mcpservers.VisibilityPublic || !public {
			return memberNotServed, nil
		}
		// Dispatch checks the toolset's security before every call, with the
		// inputs an anonymous caller brings (buildMemberDispatch). A toolset
		// that check refuses fails every call, whatever the member's sign-in.
		satisfied, err := s.anonymousHostedSecuritySatisfied(ctx, member, &toolset, public)
		if err != nil {
			return memberNotServed, err
		}
		if !satisfied {
			return memberNotServed, nil
		}
		allowed, err := s.anonymousHostedStoredSecretsAllowed(ctx, organizationID, member, &toolset)
		if err != nil {
			return memberNotServed, err
		}
		if !allowed {
			return memberNotServed, nil
		}
		return anonymousReach(memberNeedsSignIn(member)), nil
	}
	if !issuerless {
		return memberServed, nil
	}
	if member.visibility != mcpservers.VisibilityPublic {
		return memberNotServed, nil
	}
	if !member.remoteServerID.Valid {
		return anonymousReach(memberNeedsSignIn(member)), nil
	}
	rows, err := remotemcp.NewHeaders(s.logger, s.db, s.enc).ListHeaders(ctx, member.remoteServerID.UUID, false)
	if err != nil {
		return memberNotServed, fmt.Errorf("load member headers: %w", err)
	}
	// No caller token reaches the upstream, so the configured headers are
	// what the gateway sends. The gateway obtains no outbound token either,
	// so nothing stands in for a required Authorization header that does
	// not resolve on its own: the proxy refuses it before dialing.
	headers := remotemcp.SentHeaders(rows)
	if !requiredHeadersResolveOnGatewayRequest(headers) {
		return memberNotServed, nil
	}
	err = publicsecrets.CheckAnonymousCall(ctx, s.db, organizationID, storedCredentialHeaderNames(headers, false))
	switch {
	case errors.Is(err, publicsecrets.ErrAnonymousCallBlocked):
		return memberNotServed, nil
	case err != nil:
		return memberNotServed, fmt.Errorf("check member stored credentials: %w", err)
	}
	return anonymousReach(memberNeedsSignIn(member)), nil
}

// anonymousHostedSecuritySatisfied runs the toolset security check dispatch
// runs before a hosted member's call through a gateway without an inbound
// issuer: an unauthenticated caller brings no environment and no upstream
// token (buildMemberDispatch), and the gateway sends no challenge.
func (s *Service) anonymousHostedSecuritySatisfied(ctx context.Context, member metaMember, toolset *toolsets_repo.Toolset, public bool) (bool, error) {
	// Only the fields checkToolsetSecurity reads; these inputs never reach
	// tool dispatch.
	var inputs mcpInputs
	inputs.projectID = member.projectID
	inputs.toolset = toolset.Slug
	inputs.authenticated = false
	satisfied, err := s.checkToolsetSecurity(ctx, toolset, public, &inputs)
	if err != nil {
		// Dispatch fails every call whose check cannot complete, such as one
		// over an environment entry that cannot be decrypted, so the member is
		// no route. It must not fail the answer for every other server.
		s.logger.WarnContext(ctx, "check member toolset security for agent server addresses", attr.SlogMcpServerID(member.serverID.String()), attr.SlogError(err))
		return false, nil
	}
	return satisfied, nil
}

// anonymousHostedStoredSecretsAllowed reports whether the organization's
// stored-secret policy leaves an anonymous caller at least one callable tool
// on a hosted member through a gateway without an inbound issuer. Dispatch
// (refuseAnonymousStoredSecrets) refuses a call whose system environment,
// loaded for the tool's source with the server's variable settings applied,
// still sends a stored secret while the organization blocks that. One tool
// the policy blocks does not hide the member's other tools.
//
// The callable tools follow the serving catalog: a local tool, such as an
// enabled feedback tool, is answered before any tool environment is loaded
// and takes its name from the member's own tools, and a name two of the
// member's tools share is refused as ambiguous. Secrets are judged by name
// (environments.LoadSystemEnvEntryNames), so no value is decrypted and an
// unreadable entry cannot fail the lookup.
func (s *Service) anonymousHostedStoredSecretsAllowed(ctx context.Context, organizationID string, member metaMember, toolset *toolsets_repo.Toolset) (bool, error) {
	blocked, err := publicsecrets.Blocked(ctx, s.db, organizationID)
	if err != nil {
		return false, fmt.Errorf("check member stored secret policy: %w", err)
	}
	if !blocked {
		return true, nil
	}

	local := s.localTools(ctx, s.logger, localToolServer{organizationID: organizationID, projectID: member.projectID, mcpServerID: member.serverID, feedbackToolEnabled: member.feedbackToolEnabled})
	if len(local) > 0 {
		return true, nil
	}

	// The tools the member exposes, as buildMemberDispatch lists them.
	var variationsGroupID *uuid.UUID
	if member.toolVariationsGroupID.Valid {
		variationsGroupID = &member.toolVariationsGroupID.UUID
	} else if toolset.ToolVariationsGroupID.Valid {
		variationsGroupID = &toolset.ToolVariationsGroupID.UUID
	}
	described, err := mv.DescribeToolset(ctx, s.logger, s.db, mv.ProjectID(member.projectID), mv.ToolsetSlug(conv.ToLower(toolset.Slug)), &s.toolsetCache, variationsGroupID, s.platformExtras...)
	if err != nil {
		return false, fmt.Errorf("describe member toolset: %w", err)
	}
	if len(described.Tools) == 0 {
		// No tool call to refuse.
		return true, nil
	}

	type namedTool struct {
		name   string
		source environments.SystemSource
	}
	var tools []namedTool
	named := map[string]int{}
	for _, tool := range described.Tools {
		base, err := conv.ToBaseTool(tool)
		if err != nil {
			continue
		}
		parsed, err := urn.ParseTool(base.ToolUrn)
		if err != nil {
			continue
		}
		named[base.Name]++
		tools = append(tools, namedTool{name: base.Name, source: environments.SystemSource{Kind: string(parsed.Kind), Slug: parsed.Source}})
	}
	// The system environment depends only on a tool's source.
	var sources []environments.SystemSource
	for _, tool := range tools {
		if named[tool.name] == 1 && !slices.Contains(sources, tool.source) {
			sources = append(sources, tool.source)
		}
	}
	if len(sources) == 0 {
		return false, nil
	}
	bySource, err := environments.LoadSystemEnvEntryNames(ctx, s.db, member.projectID, toolset.ID, sources)
	if err != nil {
		return false, fmt.Errorf("load member system environment names: %w", err)
	}
	for _, entries := range bySource {
		if len(environments.StoredSecretNames(entries)) == 0 {
			return true, nil
		}
	}
	return false, nil
}

// requiredHeadersResolveOnGatewayRequest reports whether every required
// configured header resolves on the request a gateway sends a member, by the
// proxy's own rules (proxy.RequiredRemoteHeadersResolve). That request carries
// no caller headers and no outbound token, only what the MCP SDK's client
// transport sets on a tool call (member_client.go clones them): the content
// type and accept headers of every POST, and the protocol version negotiated
// at initialize, which every later request carries.
func requiredHeadersResolveOnGatewayRequest(headers []proxy.ConfiguredHeader) bool {
	var req http.Request
	req.Header = make(http.Header)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", mcpversions.Latest())
	return proxy.RequiredRemoteHeadersResolve(headers, &req)
}

// anonymousReach is how a gateway without an inbound issuer serves a member
// an anonymous caller may otherwise reach.
func anonymousReach(needsSignIn bool) memberReach {
	if needsSignIn {
		return memberDependsOnSignIn
	}
	return memberServed
}

// publicEndpointURL renders an endpoint's public address. An endpoint chosen
// as its custom domain's root is given at its own path on that domain: the
// path is served as soon as the domain is, while the bare domain is served
// only once the ingress applies its root route, which is not known here.
// domain is empty for a platform endpoint, which has no address when the
// server URL is unset.
func (s *Service) publicEndpointURL(endpoint *endpointrepo.McpEndpoint, domain string) (string, error) {
	base := ""
	if s.serverURL != nil {
		base = s.serverURL.String()
	}
	if domain == "" && base == "" {
		return "", nil
	}
	atPath := *endpoint
	atPath.IsDomainRoot = pgtype.Bool{Bool: false, Valid: false}
	address, err := endpointaddr.EndpointURL(&atPath, domain, base)
	if err != nil {
		return "", fmt.Errorf("build public endpoint URL: %w", err)
	}
	return address, nil
}

// endpointsInPrimaryOrder sorts endpoints as endpointaddr.PrimaryEndpoint
// ranks them, so the first is the primary and the rest are its fallbacks.
func endpointsInPrimaryOrder(endpoints []endpointrepo.McpEndpoint) []endpointrepo.McpEndpoint {
	remaining := slices.Clone(endpoints)
	ordered := make([]endpointrepo.McpEndpoint, 0, len(remaining))
	for len(remaining) > 0 {
		primary := endpointaddr.PrimaryEndpoint(remaining)
		ordered = append(ordered, *primary)
		remaining = slices.DeleteFunc(remaining, func(e endpointrepo.McpEndpoint) bool { return e.ID == primary.ID })
	}
	return ordered
}

// servingPrivateIngress is the organization's private network ingress while
// it can carry a request: enabled, online, named, and the ingress the private
// listener's host lookup (netingress.IngressLookup.ByDNSName) selects for its
// name. nil otherwise.
func (s *Service) servingPrivateIngress(ctx context.Context, organizationID string) (*servingIngress, error) {
	ingress, err := networkingressrepo.New(s.db).GetNetworkIngressByOrganization(ctx, organizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load private network ingress: %w", err)
	}
	if !ingress.Enabled || ingress.Status != k8s.NetworkIngressStatusOnline || !ingress.DnsName.Valid || ingress.DnsName.String == "" {
		return nil, nil
	}
	switch ingress.EndpointNamespaceKind {
	case networkingress.NamespacePlatform, networkingress.NamespaceCustomDomain:
	default:
		return nil, nil
	}
	listened, err := netingress.NewIngressLookup(s.db).ByDNSName(ctx, ingress.DnsName.String)
	if errors.Is(err, netingress.ErrIngressUnavailable) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look up private network ingress host: %w", err)
	}
	if listened.ID != ingress.ID || listened.OrganizationID != organizationID {
		return nil, nil
	}
	return &servingIngress{row: ingress, host: listened.DNSName}, nil
}

// agentGatewayAdmission is gateway admission's answer for an agent.
type agentGatewayAdmission struct {
	admits bool
	// dependsOnCredential is set, with admits false, when the answer turns on
	// the project of the credential the agent presents.
	dependsOnCredential bool
}

// storedGatewayAdmitsAgent reports whether gateway admission lets an agent's
// credential into a stored gateway. A gateway without an inbound session
// issuer runs no caller admission (admitMetaGate), so it turns no caller away.
// Otherwise the answer is gatewayTarget.admits for an agent caller acting in
// the agent's bound project, the decision admitGatewayCaller makes. An agent
// bound to no project acts in the project its presented credential is scoped
// to (gatewayCallerFromContext), which is not known here: a gateway that
// would admit an unscoped caller then depends on the credential.
func storedGatewayAdmitsAgent(metaServer *metamcprepo.MetaMcpServer, projectID uuid.UUID, agentProjectID uuid.NullUUID) (agentGatewayAdmission, error) {
	if !metaServer.UserSessionIssuerID.Valid {
		return agentGatewayAdmission{admits: true, dependsOnCredential: false}, nil
	}
	target := gatewayTarget{
		organizationID:      metaServer.OrganizationID,
		userSessionIssuerID: metaServer.UserSessionIssuerID.UUID,
		kind:                gatewayKindStored,
		id:                  metaServer.ID,
	}
	caller := newGatewayCaller(gatewayCallerAgent)
	if agentProjectID.Valid {
		caller.projectScope = &agentProjectID.UUID
	}
	decision, err := target.admits(caller, projectID)
	if err != nil {
		return agentGatewayAdmission{admits: false, dependsOnCredential: false}, fmt.Errorf("evaluate gateway admission: %w", err)
	}
	if decision.admitted && !agentProjectID.Valid {
		return agentGatewayAdmission{admits: false, dependsOnCredential: true}, nil
	}
	return agentGatewayAdmission{admits: decision.admitted, dependsOnCredential: false}, nil
}
