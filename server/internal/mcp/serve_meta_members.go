// Member snapshot resolution for the meta-server MCP surface: one
// project-scoped query per request, classified by backend and RBAC-filtered
// before anything is exposed.

package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/hiddenmcpservers"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
)

// metaMemberBackend classifies how the meta MCP reaches one member.
type metaMemberBackend int

const (
	// Toolset-backed: executes in-process.
	metaMemberBackendHosted metaMemberBackend = iota
	// Remote/tunneled: dispatched through the member's own upstream (AIM-87).
	metaMemberBackendProxied
	// Platform built-in toolset: synthetic member served in-process with no
	// persisted toolsets or mcp_servers row.
	metaMemberBackendPlatform
)

// metaMember is one servable, authorized member in a request's snapshot.
type metaMember struct {
	serverID uuid.UUID
	// configuration is loaded with the request's approved member set.
	configuration memberConfiguration

	// otherConfiguration is configuration with the outbound issuer from the
	// source the organization's flag does not make authoritative.
	otherConfiguration memberConfiguration
	// The member's own project. A stored gateway's members all share the
	// gateway's project, but an agent gateway's can span several, so member
	// dispatch keys on this rather than on the request's project.
	projectID             uuid.UUID
	projectSlug           string
	slug                  string
	name                  string
	sortOrder             int32
	backend               metaMemberBackend
	toolsetID             uuid.NullUUID
	remoteServerID        uuid.NullUUID
	tunneledServerID      uuid.NullUUID
	platformToolsetSlug   string
	visibility            string
	environmentID         uuid.NullUUID
	toolVariationsGroupID uuid.NullUUID
	// The member server's own derived provider issuer (see
	// mcpserverissuersync.go). Token routing for tunneled members keys on it,
	// so NULL or stale degrades to an anonymous call, never a wrong bearer.
	remoteSessionIssuerID uuid.NullUUID

	// upstreamIssuer holds both of the member server's outbound issuer
	// sources, its column and its client associations, as listed. It does not
	// change when a choice replaces remoteSessionIssuerID.
	upstreamIssuer upstreamIssuerKeys

	// upstreamIssuerFromAssociations is the organization's outbound issuer
	// flag: remoteSessionIssuerID starts as the associations' provider when
	// set, and as the column otherwise.
	upstreamIssuerFromAssociations bool

	// A tunneled member's recorded RFC 8707 resource identifier, empty when it
	// records none. Routing accepts a grant qualified to this value; it never
	// selects across issuers, so it is not an address and is never dialed.
	tunneledResourceIdentifier string

	// feedbackToolEnabled reports whether the member server has its feedback
	// tool switched on, read with the member listing. The tool's name and
	// description are loaded only when it is true.
	feedbackToolEnabled bool

	// chosenClientID is the outbound client the request's credential chose
	// for a proxied member, when serving reads credential choices. When set,
	// remoteSessionIssuerID is that client's issuer rather than the derived
	// one.
	chosenClientID uuid.NullUUID

	// upstreamNoAuth reports that the credential chose no outbound
	// authentication for this member.
	upstreamNoAuth bool

	// upstreamUnavailable is why the credential cannot reach this member
	// under its choices, nil otherwise.
	upstreamUnavailable error
	authClient          *authClientResolution

	// associatedClients is a proxied member's associated outbound clients;
	// nil for a hosted member, which matches clients by authorization server
	// instead.
	associatedClients map[uuid.UUID]bool

	// typedRegistrations reports that associatedClients is exactly the
	// registrations the member offers through typed auth clients, so its
	// derived authorization server says nothing about how it signs in.
	typedRegistrations bool
}

// hostedConsentPresentationKey allows consent rendering to name a blocked member.
type hostedConsentPresentationKey struct{}

// memberStatus is the list_servers connection state. Hosted members execute
// in-process, so they are always available. A tunneled member's liveness is
// one route-store read; a remote member's would be a credentialed network
// probe per listing, so it stays unknown until cached health exists.
func (s *Service) memberStatus(ctx context.Context, member metaMember) string {
	switch {
	case member.backend == metaMemberBackendHosted, member.backend == metaMemberBackendPlatform:
		return metamcp.StatusAvailable
	case member.tunneledServerID.Valid:
		if s.tunnelManager == nil || s.tunnelManager.routes == nil {
			return metamcp.StatusUnknown
		}
		candidates, err := s.tunnelManager.routes.Candidates(ctx, member.tunneledServerID.UUID.String())
		if err != nil {
			return metamcp.StatusUnknown
		}
		if len(candidates) == 0 {
			return metamcp.StatusUnavailable
		}
		return metamcp.StatusAvailable
	default:
		return metamcp.StatusUnknown
	}
}

// metaMemberCandidate is one membership before admission: the member server's
// identity and backend wiring, carried independently of where the membership
// came from. Stored meta servers enumerate meta_mcp_server_members rows; an
// agent gateway enumerates the servers its delegated policy names. Admission
// is the same for both, so it must not be reimplemented per source.
type metaMemberCandidate struct {
	serverID                   uuid.UUID
	projectID                  uuid.UUID
	projectSlug                string
	slug                       string
	name                       string
	sortOrder                  int32
	visibility                 string
	toolsetID                  uuid.NullUUID
	remoteServerID             uuid.NullUUID
	tunneledServerID           uuid.NullUUID
	platformToolsetSlug        string
	environmentID              uuid.NullUUID
	toolVariationsGroupID      uuid.NullUUID
	upstreamIssuer             upstreamIssuerKeys
	tunneledResourceIdentifier string
	feedbackToolEnabled        bool
}

// memberUpstreamIssuer is a listed member's two outbound issuer sources: its
// column, and the providers its live client associations name.
func memberUpstreamIssuer(column uuid.NullUUID, associationProviderIDs []uuid.UUID) upstreamIssuerKeys {
	association := remotesessions.AssociationIssuerFromProviders(associationProviderIDs)
	return upstreamIssuerKeys{
		column:      column,
		association: associationUpstreamIssuer{Provider: association.Provider, Providers: association.Providers},
		known:       true,
	}
}

// resolveMetaMemberSnapshot loads a stored meta server's servable members and
// applies the per-member RBAC filter. Only hosted, remote, and tunneled backends
// have a gateway dispatch path; all other members are excluded, so pre-validation
// memberships degrade to invisibility.
func (s *Service) resolveMetaMemberSnapshot(
	ctx context.Context,
	logger *slog.Logger,
	surface string,
	organizationID string,
	metaServerID uuid.UUID,
	projectID uuid.UUID,
) (context.Context, []metaMember, []metaMember, error) {
	// Unconditional so later per-tool checks (member dispatch on a private
	// toolset) never hit an unprepared context; no-op for callers RBAC never
	// enforces (AGE-2672).
	ctx, err := s.authz.PrepareContext(ctx)
	if err != nil {
		return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "load access grants").LogError(ctx, logger)
	}

	rows, err := metamcprepo.New(s.db).ListServableMetaMCPMembers(ctx, metamcprepo.ListServableMetaMCPMembersParams{
		MetaMcpServerID: metaServerID,
		ProjectID:       projectID,
	})
	if err != nil {
		return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "list meta mcp members").LogError(ctx, logger)
	}

	candidates := make([]metaMemberCandidate, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, storedMemberCandidate(row, projectID))
	}

	return s.admitMetaMembers(ctx, logger, surface, organizationID, candidates)
}

// storedMemberCandidate is a stored gateway's membership row as a candidate.
func storedMemberCandidate(row metamcprepo.ListServableMetaMCPMembersRow, projectID uuid.UUID) metaMemberCandidate {
	return metaMemberCandidate{
		serverID: row.McpServerID,
		// A stored gateway's members are all in its own project, which the
		// membership query already constrains. Its slugs are unique within
		// that project, so they need no qualifying prefix.
		projectID:                  projectID,
		projectSlug:                "",
		slug:                       conv.PtrValOr(conv.FromPGText[string](row.McpServerSlug), ""),
		name:                       conv.PtrValOr(conv.FromPGText[string](row.McpServerName), ""),
		sortOrder:                  row.SortOrder,
		visibility:                 row.McpServerVisibility,
		toolsetID:                  row.McpServerToolsetID,
		remoteServerID:             row.McpServerRemoteMcpServerID,
		tunneledServerID:           row.McpServerTunneledMcpServerID,
		platformToolsetSlug:        "",
		environmentID:              row.McpServerEnvironmentID,
		toolVariationsGroupID:      row.McpServerToolVariationsGroupID,
		upstreamIssuer:             memberUpstreamIssuer(row.McpServerRemoteSessionIssuerID, row.McpServerAssociationProviderIds),
		tunneledResourceIdentifier: row.TunneledResourceIdentifier,
		feedbackToolEnabled:        row.McpServerFeedbackToolEnabled,
	}
}

// resolveGatewayMembers resolves a gateway's members for any gateway kind: a
// stored gateway's membership rows, or a derived gateway's members from the
// caller's access across its organization or project. person is set when a
// signed-in person is the caller: a derived gateway then matches sign-in
// eligibility to its issuer and leaves out servers backed by toolsets with
// Platform tools. serving is set for
// a request that answers from the members rather than an OAuth flow. recheck,
// when set, narrows a derived gateway to the rechecked member and its project;
// a stored gateway's membership rows already name each member.
func (s *Service) resolveGatewayMembers(ctx context.Context, logger *slog.Logger, surface string, kind gatewayKind, organizationID string, metaServerID, projectID, userSessionIssuerID uuid.UUID, person, serving bool, recheck *recheckMemberScope) (context.Context, []metaMember, []metaMember, error) {
	if !kind.derived() {
		return s.resolveMetaMemberSnapshot(ctx, logger, surface, organizationID, metaServerID, projectID)
	}
	if !person {
		userSessionIssuerID = uuid.Nil
	}
	if recheck != nil {
		projectID = recheck.projectID
	}
	return s.resolveOrganizationMemberSnapshotWithRecheck(ctx, logger, surface, organizationID, person, userSessionIssuerID, projectID, serving, recheck)
}

// resolveEndpointMemberSnapshot resolves the members an OAuth flow for a
// gateway endpoint authorizes against, and the private members it may not
// connect to. People run OAuth flows, so a derived gateway resolves the
// signed-in person's members.
func (s *Service) resolveEndpointMemberSnapshot(ctx context.Context, logger *slog.Logger, surface string, endpoint *ResolvedMcpEndpoint) (context.Context, []metaMember, []metaMember, error) {
	kind := endpoint.gatewayKind()
	ctx, members, denied, err := s.resolveGatewayMembers(ctx, logger, surface, kind, endpoint.OrganizationID, endpoint.MetaMcpServerID.UUID, endpoint.ProjectID, endpoint.UserSessionIssuerID, true, false, nil)
	if err != nil {
		return ctx, nil, nil, err
	}
	switch {
	case kind.derived():
		// Derived members carry their typed offers and clients already.
	case surface == mandatorySurfaceConsent:
		if err := s.withTypedMemberRegistrations(ctx, endpoint.OrganizationID, members); err != nil {
			return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "load gateway member offers").LogError(ctx, logger)
		}
	case endpoint.UserSessionIssuerID != uuid.Nil:
		if err := s.attachAssociatedClients(ctx, endpoint.OrganizationID, members); err != nil {
			return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "load gateway member clients").LogError(ctx, logger)
		}
	}
	return ctx, members, denied, nil
}

// resolveGateMemberSnapshot resolves the members a serving request answers
// from: a derived gateway's from the caller's access, a stored gateway's from
// its membership rows, each proxied member narrowed to the credential's
// chosen client.
func (s *Service) resolveGateMemberSnapshot(ctx context.Context, logger *slog.Logger, gate *metaGateContext, metaServerID, projectID uuid.UUID) (context.Context, []metaMember, error) {
	ctx, members, denied, err := s.resolveGatewayMembers(ctx, logger, mandatorySurfaceGatewayMember, gate.kind, gate.organizationID, metaServerID, projectID, gate.userSessionIssuerID, gate.caller.kind == gatewayCallerPerson, true, nil)
	gate.deniedMembers = denied
	if err == nil && gate.userID != "" && !isAssistantRequest(ctx) {
		members, gate.hiddenMembers = s.splitHiddenMembers(ctx, logger, gate.organizationID, gate.userID, members)
	}
	if err == nil && gate.catalog != nil {
		members, gate.unapprovedMembers = gate.catalog.approvedMembers(members)
		// A hidden member stays reported as hidden whether or not the
		// catalog approved it; approved ones take their approved slug.
		approvedHidden, unapprovedHidden := gate.catalog.approvedMembers(gate.hiddenMembers)
		gate.hiddenMembers = slices.Concat(approvedHidden, unapprovedHidden)
	}
	if err == nil && gate.catalog != nil {
		ids := make([]uuid.UUID, 0, len(members))
		for _, member := range members {
			if member.backend == metaMemberBackendPlatform {
				continue
			}
			ids = append(ids, member.serverID)
		}
		hashes, otherHashes, hashErr := s.catalogMemberConfigurations(ctx, gate.organizationID, ids)
		if hashErr != nil {
			return ctx, nil, hashErr
		}
		for i := range members {
			members[i].configuration = hashes[members[i].serverID]
			members[i].otherConfiguration = otherHashes[members[i].serverID]
		}
	}
	if err == nil && gate.memberChoices != nil {
		if gate.catalog == nil || gate.catalogRef.Mode != toolfilter.CatalogModeCached || gate.execute {
			gate.memberChoices.apply(ctx, logger, members)
		}
	}
	return ctx, members, err
}

// resolveOrganizationMemberSnapshot derives a gateway's members from the
// caller's own access rather than from stored membership rows: every servable
// server in the organization is a candidate, and the caller's grants decide
// which survive admission. It serves the organization gateway using grants of
// the signed-in caller. Nothing is persisted, so a grant revoked in the
// dashboard stops appearing on the caller's very next request with nothing to
// redistribute or re-install.
//
// userSessionIssuerID limits legacy sign-in eligibility to the gateway's clients;
// uuid.Nil skips issuer matching for the agent gateway and Platform MCP.
// In serving, typed offers decide proxied members, and pending setup is not
// eligible without an offer. The consent preview retains its legacy check.
// A nonzero scopeProjectID restricts candidates before admission for project
// gateways.
//
// organizationGateway drops servers backed by a toolset with Platform tools,
// mirroring automatic plugin delivery: those toolsets serve assistants and
// explicit MCP consumers, never a broad distribution surface. The agent
// gateway keeps them: its members are what an agent key was explicitly
// granted.
func (s *Service) resolveOrganizationMemberSnapshot(
	ctx context.Context,
	logger *slog.Logger,
	authzSurface string,
	organizationID string,
	organizationGateway bool,
	userSessionIssuerID uuid.UUID,
	scopeProjectID uuid.UUID,
	serving bool,
) (context.Context, []metaMember, []metaMember, error) {
	return s.resolveOrganizationMemberSnapshotWithRecheck(ctx, logger, authzSurface, organizationID, organizationGateway, userSessionIssuerID, scopeProjectID, serving, nil)
}

func (s *Service) resolveOrganizationMemberSnapshotWithRecheck(
	ctx context.Context,
	logger *slog.Logger,
	authzSurface string,
	organizationID string,
	organizationGateway bool,
	userSessionIssuerID uuid.UUID,
	scopeProjectID uuid.UUID,
	serving bool,
	recheck *recheckMemberScope,
) (context.Context, []metaMember, []metaMember, error) {
	// Unconditional for the same reason resolveMetaMemberSnapshot prepares it.
	ctx, err := s.authz.PrepareContext(ctx)
	if err != nil {
		return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "load access grants").LogError(ctx, logger)
	}

	rows, err := mcpserversrepo.New(s.db).ListServableMCPServersByOrganizationID(ctx, organizationID)
	if err != nil {
		return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "list derived gateway members").LogError(ctx, logger)
	}

	// The gateway is mounted on both the public and the private listener, but a
	// member's own network access mode decides which of them may reach it. The
	// stored serving path enforces this when it resolves an endpoint by slug
	// (mcpendpoints.Resolve); a derived snapshot resolves nothing by slug, so
	// the same rule has to be applied to each candidate here or a private_only
	// server would list and dispatch over the public ingress.
	surface := requestNetworkSurface(ctx)

	candidates := make([]metaMemberCandidate, 0, len(rows))
	for _, row := range rows {
		if scopeProjectID != uuid.Nil && row.McpServerProjectID != scopeProjectID {
			continue
		}
		if !servableOnSurface(row.McpServerNetworkAccessMode, surface) {
			continue
		}
		if organizationGateway && row.HasPlatformTool {
			continue
		}
		candidates = append(candidates, derivedMemberCandidate(row))
	}

	if !organizationGateway && scopeProjectID != uuid.Nil && recheck == nil {
		platformCandidates, err := s.platformGatewayCandidates(ctx, scopeProjectID)
		if err != nil {
			return ctx, nil, nil, err
		}
		candidates = append(candidates, platformCandidates...)
	}

	ctx, members, denied, err := s.admitMetaMembers(ctx, logger, authzSurface, organizationID, candidates)
	if err != nil {
		return ctx, nil, nil, err
	}
	// Only the signed-in organization gateway uses typed capability here.
	// Hosted members and issuerless agent gateways retain their legacy rules.
	var offers map[uuid.UUID]configuredAuthOffer
	var offerMetadata gatewayOfferMetadata
	typedOffers := (recheck != nil && recheck.typedOffer) || (recheck == nil && userSessionIssuerID != uuid.Nil)
	if typedOffers {
		ids := make([]uuid.UUID, 0, len(members))
		for _, member := range members {
			if member.backend == metaMemberBackendProxied && (recheck == nil || member.serverID == recheck.serverID) {
				ids = append(ids, member.serverID)
			}
		}
		offers, err = s.configuredAuthOffers(ctx, organizationID, ids)
		if err != nil {
			return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "load gateway auth offers").LogError(ctx, logger)
		}
	}
	if recheck != nil && recheck.typedOffer {
		if offer, known := offers[recheck.serverID]; known {
			offers[recheck.serverID] = offer.forPersonalRegistration(recheck.registrationID)
		}
	}
	if offers != nil {
		offerMetadata, err = s.loadGatewayOfferMetadata(ctx, organizationID, members, offers)
		if err != nil {
			return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "load gateway auth metadata").LogError(ctx, logger)
		}
	}

	var clients []remotesessions.Client
	typedConsent := authzSurface == mandatorySurfaceConsent
	if recheck == nil && !serving && userSessionIssuerID != uuid.Nil {
		if typedConsent {
			applyTypedMemberRegistrations(members, offers)
		}
		// The agent gateway signs nobody in, so its callers never read
		// associations and its members keep the derived match.
		if !typedConsent {
			if err := s.attachAssociatedClients(ctx, organizationID, members); err != nil {
				return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "load gateway member clients").LogError(ctx, logger)
			}
		}
		if !typedConsent {
			clients, err = s.remoteChallengeMgr.ListOrganizationClients(ctx, organizationID, userSessionIssuerID)
			if err != nil {
				return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "list gateway sign-in clients").LogError(ctx, logger)
			}
		}
	}
	shadow := s.newMandatoryShadow(ctx, organizationID)
	eligible := make([]metaMember, 0, len(members))
	for _, member := range members {
		if recheck != nil && (member.serverID != recheck.serverID || member.backend != metaMemberBackendProxied) {
			continue
		}
		offer, known := offers[member.serverID]
		if recheck != nil && recheck.typedOffer && (!known || len(offer.clients) == 0) {
			continue
		}
		if offers != nil && member.backend == metaMemberBackendProxied {
			if !known {
				continue
			}
			// An unanswered upstream requirement is not a serving offer. A
			// server that needs no auth may still serve with no enabled client.
			if serving && len(offer.clients) == 0 && offer.pending {
				continue
			}
			// Keep the existing transport checks for members that need no
			// credential and for the legacy consent preview.
			if len(offer.clients) > 0 {
				supported := gatewayOfferCapability(member, offer, offerMetadata)
				if supported {
					eligible = append(eligible, member)
				}
				continue
			}
		}
		var supported, needsOAuth bool
		if known && !offer.pending && member.backend == metaMemberBackendProxied {
			// With no pending setup or live offer, a leftover issuer link
			// cannot turn typed no-auth into an OAuth requirement. Still
			// enforce transport and caller-header limits.
			needsSignIn := !serving && memberNeedsSignIn(member)
			supported, needsOAuth = remoteMemberAuth(offerMetadata.source[member.remoteServerID.UUID], needsSignIn)
		} else {
			supported, needsOAuth, err = s.derivedMemberAuth(ctx, shadow, authzSurface, member)
			if errors.Is(err, errMemberToolsetDenied) {
				// Keep denied toolsets aside so a named call records their denial.
				denied = append(denied, member)
				continue
			}
			if err != nil {
				return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "check gateway member authentication").LogError(ctx, logger)
			}
		}
		if !supported || (serving && known && len(offer.clients) == 0 && needsOAuth) {
			continue
		}
		if recheck == nil && member.backend != metaMemberBackendHosted && needsOAuth && userSessionIssuerID != uuid.Nil && !slices.ContainsFunc(clients, func(client remotesessions.Client) bool {
			return !typedConsent && memberUsesClient(member, client.ID, client.RemoteSessionIssuerID, client.ProjectID)
		}) {
			continue
		}

		eligible = append(eligible, member)
	}
	return ctx, qualifyMemberSlugsByProject(eligible), denied, nil
}

// derivedMemberCandidate is a servable server as a derived gateway lists it.
func derivedMemberCandidate(row mcpserversrepo.ListServableMCPServersByOrganizationIDRow) metaMemberCandidate {
	return metaMemberCandidate{
		serverID:    row.McpServerID,
		projectID:   row.McpServerProjectID,
		projectSlug: row.McpServerProjectSlug,
		slug:        conv.PtrValOr(conv.FromPGText[string](row.McpServerSlug), ""),
		name:        conv.PtrValOr(conv.FromPGText[string](row.McpServerName), ""),
		// A derived gateway has no operator-authored ordering; the query
		// orders by project and slug so the listing is stable across
		// requests.
		sortOrder:                  0,
		visibility:                 row.McpServerVisibility,
		toolsetID:                  row.McpServerToolsetID,
		remoteServerID:             row.McpServerRemoteMcpServerID,
		tunneledServerID:           row.McpServerTunneledMcpServerID,
		platformToolsetSlug:        "",
		environmentID:              row.McpServerEnvironmentID,
		toolVariationsGroupID:      row.McpServerToolVariationsGroupID,
		upstreamIssuer:             memberUpstreamIssuer(row.McpServerRemoteSessionIssuerID, row.McpServerAssociationProviderIds),
		tunneledResourceIdentifier: row.TunneledResourceIdentifier,
		feedbackToolEnabled:        row.McpServerFeedbackToolEnabled,
	}
}

// requestNetworkSurface is the ingress surface the request arrived on.
func requestNetworkSurface(ctx context.Context) networkaccess.Surface {
	if origin, ok := requestorigin.FromContext(ctx); ok && origin.Surface == requestorigin.SurfacePrivateNetwork {
		return networkaccess.SurfacePrivate
	}
	return networkaccess.SurfacePublic
}

// servableOnSurface reports whether a server with the given network access
// mode may be reached on surface. A mode this build cannot parse is not a mode
// it can serve: fail closed, exactly as the endpoint resolver does.
func servableOnSurface(networkAccessMode pgtype.Text, surface networkaccess.Surface) bool {
	mode, err := networkaccess.Effective(networkAccessMode)
	return err == nil && mode.Allows(surface)
}

// qualifyMemberSlugsByProject prefixes a member slug with its project's only
// when another member shares it.
//
// Slugs are unique per project, not per organization, and a derived gateway can
// span projects, so two members could answer to the same slug and the
// serverslug--toolname contract would resolve to whichever came first. Every
// member with a shared slug is qualified, so neither silently wins; the rest
// keep their plain slug, which is what Direct and Code Mode expose as names.
func qualifyMemberSlugsByProject(members []metaMember) []metaMember {
	counts := make(map[string]int, len(members))
	for _, member := range members {
		counts[member.slug]++
	}
	qualified := make([]metaMember, 0, len(members))
	for _, member := range members {
		if counts[member.slug] > 1 && member.projectSlug != "" {
			member.slug = member.projectSlug + "." + member.slug
		}
		qualified = append(qualified, member)
	}
	return qualified
}

// admitMetaMembers applies the visibility and RBAC filter every meta surface
// shares, returning the admitted members and the private members the caller
// may not connect to. The caller must have prepared the authz context;
// admission is not the place to discover an unprepared one.
func (s *Service) admitMetaMembers(
	ctx context.Context,
	logger *slog.Logger,
	surface string,
	organizationID string,
	candidates []metaMemberCandidate,
) (context.Context, []metaMember, []metaMember, error) {
	shadow := s.newMandatoryShadow(ctx, organizationID)
	fromAssociations := feature.UpstreamIssuerFromAssociations(ctx, s.features, organizationID)
	members := make([]metaMember, 0, len(candidates))
	var denied []metaMember
	for _, candidate := range candidates {
		backend, dispatchable := candidateBackend(candidate)
		if !dispatchable {
			continue
		}

		// Visibility gates exposure and fails closed: public members are open,
		// private members require mcp:connect (as authorizeProxyBackendAccess)
		// with denied members filtered so unauthorized reads as nonexistent,
		// and any other value (malformed or future) is filtered the same way.
		// This gates on the member server's own visibility only: a hosted
		// member whose toolset is private still lists here (its endpoint is
		// public), then reads as nonexistent on drill-down (loadMemberToolset).
		//
		// Admission records no authorization check: it filters every server
		// the caller could reach, not one it asked for. The check is recorded
		// when a call names the member (findNamedMember), so denied members
		// are kept aside for that.
		connect := memberConnectCheck(candidate.serverID, candidate.toolsetID, candidate.projectID)
		refusal, err := s.memberConnectDecision(authz.WithoutChallenges(ctx), shadow, surface, candidate.visibility, connect)
		if err != nil {
			return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "check member authz").LogError(ctx, logger)
		}

		member := newMetaMember(candidate, backend, fromAssociations)
		switch {
		case refusal == nil:
			members = append(members, member)
			if member.backend != metaMemberBackendPlatform {
				s.recordMemberIssuerParity(ctx, logger, organizationID, member)
			}
		case candidate.visibility == mcpservers.VisibilityPrivate:
			// Kept aside so a call that names it records its denied check.
			// Any other visibility (malformed or future) is simply dropped.
			denied = append(denied, member)
		}
	}

	var hostedIDs []uuid.UUID
	for _, member := range members {
		if member.backend == metaMemberBackendHosted {
			hostedIDs = append(hostedIDs, member.serverID)
		}
	}
	assignments, err := s.hostedAssignments(ctx, organizationID, hostedIDs)
	if err != nil {
		return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "load hosted member sign-in placement").LogError(ctx, logger)
	}
	ready := members[:0]
	for _, member := range members {
		if member.backend == metaMemberBackendHosted {
			if err := placeHostedMember(&member, assignments[member.serverID]); err != nil {
				logger.WarnContext(ctx, "hosted member upstream assignment unavailable", attr.SlogMcpServerID(member.serverID.String()), attr.SlogError(err))
				if ctx.Value(hostedConsentPresentationKey{}) == true {
					member.upstreamUnavailable = errHostedConsentSetupIncomplete
					ready = append(ready, member)
				}
				continue
			}
		}
		ready = append(ready, member)
	}
	members = ready

	return ctx, members, denied, nil
}

// candidateBackend classifies how a gateway reaches candidate. Only platform,
// hosted, remote, and tunneled backends have a gateway dispatch path.
func candidateBackend(candidate metaMemberCandidate) (metaMemberBackend, bool) {
	switch {
	case candidate.platformToolsetSlug != "":
		return metaMemberBackendPlatform, true
	case candidate.toolsetID.Valid:
		return metaMemberBackendHosted, true
	case candidate.remoteServerID.Valid || candidate.tunneledServerID.Valid:
		return metaMemberBackendProxied, true
	default:
		return metaMemberBackendHosted, false
	}
}

// newMetaMember is candidate as an admitted member, before any credential
// choice or sign-in placement is applied.
func newMetaMember(candidate metaMemberCandidate, backend metaMemberBackend, fromAssociations bool) metaMember {
	return metaMember{
		serverID:                       candidate.serverID,
		configuration:                  memberConfiguration{hash: "", typedHash: ""},
		otherConfiguration:             memberConfiguration{hash: "", typedHash: ""},
		authClient:                     nil,
		projectID:                      candidate.projectID,
		projectSlug:                    candidate.projectSlug,
		slug:                           candidate.slug,
		name:                           candidate.name,
		sortOrder:                      candidate.sortOrder,
		backend:                        backend,
		toolsetID:                      candidate.toolsetID,
		remoteServerID:                 candidate.remoteServerID,
		tunneledServerID:               candidate.tunneledServerID,
		platformToolsetSlug:            candidate.platformToolsetSlug,
		visibility:                     candidate.visibility,
		environmentID:                  candidate.environmentID,
		toolVariationsGroupID:          candidate.toolVariationsGroupID,
		remoteSessionIssuerID:          candidate.upstreamIssuer.authoritative(fromAssociations),
		upstreamIssuer:                 candidate.upstreamIssuer,
		upstreamIssuerFromAssociations: fromAssociations,
		tunneledResourceIdentifier:     candidate.tunneledResourceIdentifier,
		feedbackToolEnabled:            candidate.feedbackToolEnabled,
		chosenClientID:                 uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		upstreamNoAuth:                 false,
		upstreamUnavailable:            nil,
		associatedClients:              nil,
		typedRegistrations:             false,
	}
}

// placeHostedMember records the upstream registration a hosted member signs
// people in through. It fails when the server has no unambiguous upstream
// configuration, which leaves the member off every gateway.
func placeHostedMember(member *metaMember, assignment hostedAssignment) error {
	registration, err := assignment.registration(member.projectID)
	if err != nil {
		return err
	}
	member.associatedClients = make(map[uuid.UUID]bool, 1)
	if registration != uuid.Nil {
		member.associatedClients[registration] = true
	}
	return nil
}

// memberConnectDecision is the one connect decision for a server a caller
// reaches through another surface: a gateway member, a member's own toolset,
// a consent candidate, or a proxied backend. A public server is open. A
// private one needs connect. Any other visibility fails closed without a
// check. The decision is recorded in the mandatory shadow under surface.
//
// It returns a non-nil refusal when the caller may not connect, and err only
// when the check could not be evaluated. A refusal is Forbidden, or
// Unauthorized for an anonymous caller on an ungated endpoint, which carries
// no AuthContext. Whether the check is recorded as an authorization check
// follows ctx: callers that filter or list pass authz.WithoutChallenges.
// The caller must have prepared the authz context.
func (s *Service) memberConnectDecision(ctx context.Context, shadow *mandatoryShadow, surface string, visibility string, connect authz.Check) (refusal error, err error) {
	if !recognizedMemberVisibility(visibility) {
		return oops.E(oops.CodeForbidden, nil, "unrecognized server visibility %q", visibility), nil
	}
	if visibility == mcpservers.VisibilityPublic {
		shadow.recordServer(ctx, surface, true, authz.MandatoryServerPublic, connect)
		return nil, nil
	}
	requireErr := s.authz.Require(ctx, connect)
	if requireErr != nil && !isAccessDenial(requireErr) {
		return nil, fmt.Errorf("require member connect: %w", requireErr)
	}
	shadow.recordServer(ctx, surface, requireErr == nil, authz.MandatoryServerPrivate, connect)
	return requireErr, nil
}

// recognizedMemberVisibility reports whether a caller may ever reach a member
// with this stored visibility: public is open, private needs connect, and any
// other value (malformed or future) fails closed for everyone.
func recognizedMemberVisibility(visibility string) bool {
	return visibility == mcpservers.VisibilityPublic || visibility == mcpservers.VisibilityPrivate
}

// memberConnectCheck is the mcp:connect check a member's grants answer.
// Grants are keyed on the toolset id for toolset-backed servers and the
// mcp_servers id for proxy backends. Checking the wrong one silently hides the
// member from every resource-scoped grant the dashboard writes (see
// grantResourceIdForMcpServer).
func memberConnectCheck(serverID uuid.UUID, toolsetID uuid.NullUUID, projectID uuid.UUID) authz.Check {
	return authz.MCPServer(authz.MCPServerIDOf(memberConnectResourceID(serverID, toolsetID)), authz.ProjectIDOf(projectID)).Connect()
}

// memberConnectResourceID is the resource a member's mcp:connect grant names:
// the toolset for a toolset-backed server, the server otherwise.
func memberConnectResourceID(serverID uuid.UUID, toolsetID uuid.NullUUID) uuid.UUID {
	if toolsetID.Valid {
		return toolsetID.UUID
	}
	return serverID
}

// connectResourceID is the resource the member's mcp:connect grant names.
func (m metaMember) connectResourceID() uuid.UUID {
	return memberConnectResourceID(m.serverID, m.toolsetID)
}

// findNamedMember resolves the server a call names and records the one
// authorization check the request makes for it: allowed for an admitted or
// hidden private member, denied for a member admission turned away. Admitted
// public members need no grant and record nothing here; a private toolset
// behind one records when the call loads it (loadMemberToolset). A slug that
// names no server records nothing.
func (s *Service) findNamedMember(ctx context.Context, gate *metaGateContext, members []metaMember, slug string) (metaMember, bool) {
	member, ok := findMetaMember(members, slug)
	if ok {
		s.recordNamedPrivateMemberCheck(ctx, member)
		return member, true
	}
	// A turned-away member was refused either its own connect or, behind a
	// public server on a derived gateway, its private toolset's. Both are
	// keyed on the same resource (memberConnectCheck), so this records the
	// refusal that kept it out.
	if denied, found := findDeniedMember(gate.deniedMembers, slug); found {
		s.recordNamedMemberCheck(ctx, denied)
	}
	// A server the caller hid is still one it may use: its check is
	// recorded, though the call is refused as hidden.
	if hidden, found := findMetaMember(gate.hiddenMembers, slug); found {
		s.recordNamedPrivateMemberCheck(ctx, hidden)
	}
	return member, false
}

// recordNamedPrivateMemberCheck records a private member's mcp:connect check.
// A public member needs no grant, so it records nothing.
func (s *Service) recordNamedPrivateMemberCheck(ctx context.Context, member metaMember) {
	if member.visibility != mcpservers.VisibilityPrivate {
		return
	}
	s.recordNamedMemberCheck(ctx, member)
}

// recordNamedMemberCheck records member's mcp:connect check. Admission
// already decided it without recording, so the outcome here only names it.
func (s *Service) recordNamedMemberCheck(ctx context.Context, member metaMember) {
	_ = s.authz.Require(ctx, memberConnectCheck(member.serverID, member.toolsetID, member.projectID))
}

// findDeniedMember matches a slug against members admission turned away.
// Their slugs were never qualified by project, so a qualified slug matches too.
func findDeniedMember(denied []metaMember, slug string) (metaMember, bool) {
	for _, member := range denied {
		if member.slug == slug || (member.projectSlug != "" && member.projectSlug+"."+member.slug == slug) {
			return member, true
		}
	}
	var none metaMember
	return none, false
}

// findMetaMember resolves a slug against the snapshot; nonexistent,
// disabled, excluded, and unauthorized members all miss identically.
func findMetaMember(members []metaMember, serverSlug string) (metaMember, bool) {
	for _, member := range members {
		if member.slug == serverSlug {
			return member, true
		}
	}
	var none metaMember
	return none, false
}

// isAssistantRequest reports an assistant run, which acts for its owner but
// must not inherit the owner's hidden servers.
func isAssistantRequest(ctx context.Context) bool {
	_, ok := contextvalues.GetAssistantPrincipal(ctx)
	return ok
}

// splitHiddenMembers separates the servers the user hid from those served.
// Hiding is a preference, so a failed lookup serves every member rather than
// failing the request.
func (s *Service) splitHiddenMembers(ctx context.Context, logger *slog.Logger, organizationID, userID string, members []metaMember) ([]metaMember, []metaMember) {
	hidden, err := hiddenmcpservers.HiddenServerIDs(ctx, s.db, organizationID, userID)
	if err != nil {
		if ctx.Err() == nil {
			logger.WarnContext(ctx, "load hidden gateway members", attr.SlogError(err))
		}
		return members, nil
	}
	if len(hidden) == 0 {
		return members, nil
	}
	served := make([]metaMember, 0, len(members))
	var removed []metaMember
	for _, member := range members {
		if hidden[member.serverID] {
			removed = append(removed, member)
		} else {
			served = append(served, member)
		}
	}
	return served, removed
}
