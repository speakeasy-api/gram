package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	endpointrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	metavisibility "github.com/speakeasy-api/gram/server/internal/metamcp/visibility"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// metaGateway is one gateway a meta request serves. Every gateway kind runs
// the same serving, admission, member resolution and discovery mode code;
// kind decides where members come from and which callers the gateway admits.
type metaGateway struct {
	// kind is gatewayKindStored for an operator-built gateway, and
	// gatewayKindOrganization or gatewayKindProject for one derived from the
	// caller's access.
	kind gatewayKind

	// metaServer is the stored meta_mcp_servers row, or the synthetic row a
	// derived gateway is shaped around. A synthetic row carries the derived
	// gateway's defaults, such as Progressive discovery.
	metaServer *metamcprepo.MetaMcpServer

	// endpoint is the stored mcp_endpoints row, or the synthetic one for a
	// derived gateway.
	endpoint *endpointrepo.McpEndpoint

	// resolved is the issuer-gate endpoint. A derived gateway is resolved with
	// it; a stored gateway leaves it nil and admission builds it when the
	// gateway is issuer-gated.
	resolved *ResolvedMcpEndpoint
}

// derived reports whether members come from the caller's access rather than
// from stored membership rows.
func (k gatewayKind) derived() bool {
	return k == gatewayKindOrganization || k == gatewayKindProject
}

// admitsMachineCallers reports whether agents and workloads may enter a
// gateway of this kind. The organization-wide gateway serves people only, each
// with the servers their own access reaches; machine callers use project or
// stored gateways instead.
func (k gatewayKind) admitsMachineCallers() bool {
	return k == gatewayKindStored || k == gatewayKindProject
}

// derivedGatewayDiscoveryMode is the discovery mode a derived gateway offers
// connections that do not choose one. A derived gateway has no stored row to
// hold an operator's default.
const derivedGatewayDiscoveryMode = metamcp.DiscoveryModeProgressive

// isGateway reports whether the endpoint serves a gateway of any kind rather
// than a single server or toolset.
func (e *ResolvedMcpEndpoint) isGateway() bool {
	return e.MetaMcpServerID.Valid || e.IsOrganizationGateway()
}

// gatewayKind is the kind of gateway the endpoint serves: derived when it is
// addressed by organization, and stored otherwise.
func (e *ResolvedMcpEndpoint) gatewayKind() gatewayKind {
	switch {
	case e.IsOrganizationWideGateway():
		return gatewayKindOrganization
	case e.IsProjectGateway():
		return gatewayKindProject
	default:
		return gatewayKindStored
	}
}

// errGatewayChanged reports that a gateway no longer serves what a request
// was admitted to.
var errGatewayChanged = errors.New("gateway changed since admission")

// reloadMetaGateway re-reads a gateway's definition for a request that
// outlives its admission, such as a Code Mode execution. It returns
// errGatewayChanged when the gateway no longer serves what was admitted: a
// changed endpoint binding, issuer or organization, a disabled gateway, or a
// network access mode that no longer allows surface. A stored gateway re-reads
// its rows; a derived gateway re-checks its organization and the gateway's
// availability.
func (s *Service) reloadMetaGateway(ctx context.Context, gw *metaGateway, surface networkaccess.Surface) (*metaGateway, error) {
	if gw.kind.derived() {
		fresh, err := s.loadOrganizationGateway(ctx, gw.endpoint.Slug)
		if err != nil {
			return nil, err
		}
		if fresh.metaServer.UserSessionIssuerID != gw.metaServer.UserSessionIssuerID {
			return nil, errGatewayChanged
		}
		return fresh, nil
	}

	endpoint, err := endpointrepo.New(s.db).GetMCPEndpointByID(ctx, endpointrepo.GetMCPEndpointByIDParams{ID: gw.endpoint.ID, ProjectID: gw.endpoint.ProjectID})
	if err != nil {
		return nil, fmt.Errorf("reload gateway endpoint: %w", err)
	}
	if endpoint.MetaMcpServerID != gw.endpoint.MetaMcpServerID || endpoint.Slug != gw.endpoint.Slug || endpoint.CustomDomainID != gw.endpoint.CustomDomainID {
		return nil, errGatewayChanged
	}

	server, err := metamcprepo.New(s.db).GetMetaMCPServerByIDAndProjectID(ctx, metamcprepo.GetMetaMCPServerByIDAndProjectIDParams{ID: gw.metaServer.ID, ProjectID: gw.endpoint.ProjectID})
	if err != nil {
		return nil, fmt.Errorf("reload gateway: %w", err)
	}
	if server.OrganizationID != gw.metaServer.OrganizationID || server.Visibility == metavisibility.Disabled || server.UserSessionIssuerID != gw.metaServer.UserSessionIssuerID {
		return nil, errGatewayChanged
	}

	if err := s.requireOrganizationServed(ctx, s.logger, server.OrganizationID); err != nil {
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code == oops.CodeNotFound {
			return nil, errGatewayChanged
		}
		return nil, err
	}

	// An unreadable network access mode serves no surface.
	if mode, err := networkaccess.Effective(server.NetworkAccessMode); err != nil || !mode.Allows(surface) {
		return nil, errGatewayChanged
	}

	// The endpoint row is unchanged in every field admission reads.
	return &metaGateway{kind: gw.kind, metaServer: &server, endpoint: gw.endpoint, resolved: nil}, nil
}
