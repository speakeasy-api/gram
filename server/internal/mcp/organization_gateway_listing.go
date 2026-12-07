package mcp

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/feature"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
)

// OrganizationGatewayListingReason is the rule that leaves a server off the
// organization gateway. It is empty when the gateway lists the server.
type OrganizationGatewayListingReason string

const (
	// OrganizationGatewayListed means the gateway lists the server to each
	// person allowed to connect to it.
	OrganizationGatewayListed OrganizationGatewayListingReason = ""

	// OrganizationGatewayNotServable means the server is disabled, has no
	// slug, or is not in the project.
	OrganizationGatewayNotServable OrganizationGatewayListingReason = "not_servable"

	// OrganizationGatewayPrivateNetworkOnly means the server's network access
	// does not allow the public network, the only one the organization
	// gateway is served on.
	OrganizationGatewayPrivateNetworkOnly OrganizationGatewayListingReason = "private_network_only"

	// OrganizationGatewayInvalidNetworkMode means the server's stored network
	// access mode is not one Speakeasy recognizes, so no network serves it.
	OrganizationGatewayInvalidNetworkMode OrganizationGatewayListingReason = "invalid_network_mode"

	// OrganizationGatewayPlatformTools means the server's toolset has Platform
	// tools, which the organization gateway never distributes.
	OrganizationGatewayPlatformTools OrganizationGatewayListingReason = "platform_tools"

	// OrganizationGatewayUnsupportedBackend means the gateway has no way to
	// dispatch to the server's backend.
	OrganizationGatewayUnsupportedBackend OrganizationGatewayListingReason = "unsupported_backend"

	// OrganizationGatewayUnrecognizedVisibility means the server's stored
	// visibility is neither public nor private, which no caller may reach.
	OrganizationGatewayUnrecognizedVisibility OrganizationGatewayListingReason = "unrecognized_visibility"

	// OrganizationGatewayUpstreamSetupIncomplete means the server has upstream
	// credentials that no auth client records yet, so it offers nothing the
	// gateway can use.
	OrganizationGatewayUpstreamSetupIncomplete OrganizationGatewayListingReason = "upstream_setup_incomplete"

	// OrganizationGatewayUnsupportedAuthClients means none of the auth
	// clients the server offers can authenticate a call the gateway makes.
	OrganizationGatewayUnsupportedAuthClients OrganizationGatewayListingReason = "unsupported_auth_clients"

	// OrganizationGatewayCallerHeadersRequired means the server offers no
	// auth client and requires a header the gateway's caller would have to
	// send.
	OrganizationGatewayCallerHeadersRequired OrganizationGatewayListingReason = "caller_headers_required"

	// OrganizationGatewayHostedSetupIncomplete means a hosted server has no
	// unambiguous upstream sign-in configuration.
	OrganizationGatewayHostedSetupIncomplete OrganizationGatewayListingReason = "hosted_setup_incomplete"

	// OrganizationGatewayHostedUnavailable means a hosted server's toolset is
	// gone or its hosting is turned off.
	OrganizationGatewayHostedUnavailable OrganizationGatewayListingReason = "hosted_unavailable"

	// OrganizationGatewayHostedAuthUnsatisfied means a hosted server's toolset
	// security cannot be satisfied for a signed-in person.
	OrganizationGatewayHostedAuthUnsatisfied OrganizationGatewayListingReason = "hosted_auth_unsatisfied"
)

// organizationGatewaySurface is the only ingress the organization gateway is
// mounted on: attachOrganizationGateway attaches it to the public listener.
const organizationGatewaySurface = networkaccess.SurfacePublic

// OrganizationGatewayListing applies the organization gateway's serving rules
// to one server in projectID, ignoring who is asking: the gateway still shows
// a listed server only to people allowed to connect to it. It reads the same
// rows and makes the same decisions as the serving resolver,
// resolveOrganizationMemberSnapshotWithRecheck with serving set, and skips
// only the caller's grant checks. It does not check whether the organization
// serves a gateway at all.
func (s *Service) OrganizationGatewayListing(ctx context.Context, organizationID string, projectID, serverID uuid.UUID) (OrganizationGatewayListingReason, error) {
	rows, err := mcpserversrepo.New(s.db).ListServableMCPServersByOrganizationID(ctx, organizationID)
	if err != nil {
		return "", fmt.Errorf("list organization gateway candidates: %w", err)
	}
	for _, row := range rows {
		if row.McpServerID == serverID && row.McpServerProjectID == projectID {
			return s.organizationGatewayListingReason(ctx, organizationID, row)
		}
	}
	return OrganizationGatewayNotServable, nil
}

func (s *Service) organizationGatewayListingReason(ctx context.Context, organizationID string, row mcpserversrepo.ListServableMCPServersByOrganizationIDRow) (OrganizationGatewayListingReason, error) {
	// The same decision as servableOnSurface, split so an unreadable mode is
	// not reported as private-only.
	mode, err := networkaccess.Effective(row.McpServerNetworkAccessMode)
	if err != nil {
		return OrganizationGatewayInvalidNetworkMode, nil
	}
	if !mode.Allows(organizationGatewaySurface) {
		return OrganizationGatewayPrivateNetworkOnly, nil
	}
	if row.HasPlatformTool {
		return OrganizationGatewayPlatformTools, nil
	}

	candidate := derivedMemberCandidate(row)
	backend, dispatchable := candidateBackend(candidate)
	if !dispatchable {
		return OrganizationGatewayUnsupportedBackend, nil
	}
	if !recognizedMemberVisibility(candidate.visibility) {
		return OrganizationGatewayUnrecognizedVisibility, nil
	}
	member := newMetaMember(candidate, backend, feature.UpstreamIssuerFromAssociations(ctx, s.features, organizationID))

	if backend == metaMemberBackendHosted {
		return s.hostedListingReason(ctx, organizationID, member)
	}

	offers, err := s.configuredAuthOffers(ctx, organizationID, []uuid.UUID{member.serverID})
	if err != nil {
		return "", fmt.Errorf("load organization gateway auth offer: %w", err)
	}
	offer, known := offers[member.serverID]
	if !known {
		return OrganizationGatewayNotServable, nil
	}
	if len(offer.clients) == 0 && offer.pending {
		return OrganizationGatewayUpstreamSetupIncomplete, nil
	}

	metadata, err := s.loadGatewayOfferMetadata(ctx, organizationID, []metaMember{member}, offers)
	if err != nil {
		return "", fmt.Errorf("load organization gateway auth metadata: %w", err)
	}
	if len(offer.clients) > 0 {
		if gatewayOfferCapability(member, offer, metadata) {
			return OrganizationGatewayListed, nil
		}
		return OrganizationGatewayUnsupportedAuthClients, nil
	}
	// A serving gateway never needs a sign-in for a member that offers no
	// client, so only the server's own headers can leave it off.
	if supported, _ := remoteMemberAuth(metadata.source[member.remoteServerID.UUID], false); !supported {
		return OrganizationGatewayCallerHeadersRequired, nil
	}
	return OrganizationGatewayListed, nil
}

// hostedListingReason applies admission's sign-in placement and the hosted
// branch of derivedMemberAuth, skipping only the toolset connect check.
func (s *Service) hostedListingReason(ctx context.Context, organizationID string, member metaMember) (OrganizationGatewayListingReason, error) {
	assignments, err := s.hostedAssignments(ctx, organizationID, []uuid.UUID{member.serverID})
	if err != nil {
		return "", fmt.Errorf("load organization gateway hosted placement: %w", err)
	}
	// An unplaceable member is a listing reason, not a read failure.
	if placeHostedMember(&member, assignments[member.serverID]) != nil {
		return OrganizationGatewayHostedSetupIncomplete, nil
	}

	toolset, public, servable, err := s.servableMemberToolset(ctx, member)
	if err != nil {
		return "", err
	}
	if !servable {
		return OrganizationGatewayHostedUnavailable, nil
	}
	supported, _, err := s.hostedMemberAuth(ctx, member, &toolset, public, memberNeedsSignIn(member))
	if err != nil {
		return "", err
	}
	if !supported {
		return OrganizationGatewayHostedAuthUnsatisfied, nil
	}
	return OrganizationGatewayListed, nil
}
