package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/mv/orgaccount"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	tunneledmcprepo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func attributeMCPBandwidthServer(ctx context.Context, mcpServer *mcpserversrepo.McpServer, metaServer *metamcprepo.MetaMcpServer, serverSlug string) {
	if mcpServer != nil && mcpServer.Slug.Valid && mcpServer.Slug.String != "" {
		serverSlug = mcpServer.Slug.String
	}
	switch {
	case metaServer != nil:
		metering.AttributeMCPBandwidthServer(ctx, metering.MCPServerTypeMeta, metaServer.ID.String(), serverSlug)
	case mcpServer == nil:
		return
	case mcpServer.RemoteMcpServerID.Valid:
		metering.AttributeMCPBandwidthServer(ctx, metering.MCPServerTypeRemote, mcpServer.ID.String(), serverSlug)
	case mcpServer.TunneledMcpServerID.Valid:
		metering.AttributeMCPBandwidthServer(ctx, metering.MCPServerTypeTunneled, mcpServer.ID.String(), serverSlug)
	case mcpServer.ToolsetID.Valid:
		metering.AttributeMCPBandwidthServer(ctx, metering.MCPServerTypeHosted, mcpServer.ID.String(), serverSlug)
	}
}

// enforceCustomDomainLockdown 403s a public-host MCP request when the owning
// org's custom domain carries a non-empty IP allowlist. Such orgs require all
// MCP traffic to flow through their custom domain, where the allowlist is
// enforced at the ingress/gateway. Requests that arrived via a custom-domain
// context are allowed through unconditionally — the ingress already enforced
// the allowlist for that hostname. The lockdown engages as soon as an allowlist
// is configured, regardless of whether the domain is verified/activated yet.
//
// This guard is wired into runtime MCP dispatch (ServePublic) and the
// consent-scoped MCP transport, which can enumerate
// live inventories. The install page (ServeInstallPage / HandleGetServer's
// inline browser path), consent HTML, and OAuth metadata routes are
// intentionally left ungated: private-MCP install and consent pages must keep
// working on the platform host (app.getgram.ai), where the dashboard session
// cookie lives, even when the org's custom domain has an allowlist.
func (s *Service) enforceCustomDomainLockdown(ctx context.Context, logger *slog.Logger, projectID uuid.UUID) error {
	lockedDown, err := s.customDomainLockdownApplies(ctx, logger, projectID)
	if err != nil {
		return err
	}
	if lockedDown {
		return oops.E(oops.CodeForbidden, nil, "this MCP server is only accessible via its custom domain")
	}
	return nil
}

// customDomainLockdownApplies reports whether a platform-origin request must
// be kept away from runtime-like MCP surfaces. Once project ownership is known,
// it also attributes an active bandwidth exchange; calls from non-runtime
// surfaces are no-ops. Requests already carrying a custom-domain context passed
// through the ingress allowlist and are never locked down here.
func (s *Service) customDomainLockdownApplies(ctx context.Context, logger *slog.Logger, projectID uuid.UUID) (bool, error) {
	if origin, ok := requestorigin.FromContext(ctx); ok && origin.Surface == requestorigin.SurfacePrivateNetwork {
		// The private ingress has already established its own network admission,
		// workload identity, organization, namespace, and Host authority. A custom
		// domain's public-edge IP allowlist does not govern this separate surface.
		// Endpoint resolution on this surface only admits endpoints owned by
		// the ingress's organization, so it attributes the exchange directly.
		metering.AttributeMCPBandwidth(ctx, origin.OrganizationID, projectID)
		return false, nil
	}
	if domainCtx := customdomains.FromContext(ctx); domainCtx != nil {
		metering.AttributeMCPBandwidth(ctx, domainCtx.OrganizationID, projectID)
		return false, nil
	}

	project, err := projectsrepo.New(s.db).GetProjectByID(ctx, projectID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, oops.E(oops.CodeNotFound, err, "project not found")
	case err != nil:
		return false, oops.E(oops.CodeUnexpected, err, "load project for custom domain lockdown").LogError(ctx, logger)
	}
	metering.AttributeMCPBandwidth(ctx, project.OrganizationID, projectID)

	return s.organizationCustomDomainLockdown(ctx, logger, project.OrganizationID)
}

// endpointCustomDomainLockdown is customDomainLockdownApplies for a resolved
// endpoint. The organization gateway has no project, so it asks at its
// organization's scope with the exemptions the agent gateway applies.
func (s *Service) endpointCustomDomainLockdown(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint) (bool, error) {
	if !endpoint.IsOrganizationGateway() {
		return s.customDomainLockdownApplies(ctx, logger, endpoint.ProjectID)
	}
	if origin, ok := requestorigin.FromContext(ctx); ok && origin.Surface == requestorigin.SurfacePrivateNetwork {
		return false, nil
	}
	if domainCtx := customdomains.FromContext(ctx); domainCtx != nil && domainCtx.OrganizationID == endpoint.OrganizationID {
		return false, nil
	}
	return s.organizationCustomDomainLockdown(ctx, logger, endpoint.OrganizationID)
}

// organizationCustomDomainLockdown is the lockdown rule itself: whether the
// organization's custom domain carries an IP allowlist. The policy is owned by
// the organization, not the project — enforceCustomDomainLockdown takes a
// project only to read the organization off it — so surfaces that know their
// organization directly can ask at that scope.
func (s *Service) organizationCustomDomainLockdown(ctx context.Context, logger *slog.Logger, organizationID string) (bool, error) {
	lockdown, err := s.organizationLockdown(ctx, logger, organizationID)
	if err != nil {
		return false, err
	}
	return lockdown.LockedDown, nil
}

// organizationLockdown reads the organization's custom-domain lockdown,
// including the host its traffic must use once the domain is serving.
func (s *Service) organizationLockdown(ctx context.Context, logger *slog.Logger, organizationID string) (customdomains.Lockdown, error) {
	lockdown, err := customdomains.OrganizationLockdown(ctx, s.db, organizationID)
	if err != nil {
		return customdomains.Lockdown{}, oops.E(oops.CodeUnexpected, err, "load custom domain for lockdown").LogError(ctx, logger)
	}
	return lockdown, nil
}

// serveResolvedMCPEndpoint dispatches an already-resolved (mcp_endpoint,
// mcp_server) pair: it runs the issuer gate when the mcp_server is
// issuer-gated and then dispatches to the appropriate backend.
//
// ServePublic tries mcp_endpoints first and falls back to the legacy
// toolsets lookup on miss; only the hit case needs dispatch.
func (s *Service) serveResolvedMCPEndpoint(
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	mcpEndpoint *mcpendpointsrepo.McpEndpoint,
	mcpServer *mcpserversrepo.McpServer,
	feedbackToolEnabled bool,
	slug string, mcpRouteBase mcproute.Base,
) error {
	ctx := r.Context()

	s.recordMCPNetworkRequest(ctx, mcpEndpoint.ProjectID, mcpServer.ID, uuid.Nil, "")
	logger = logger.With(attr.SlogMcpServerID(mcpServer.ID.String()))

	// Speakeasy no longer serves the approvals server, the only server with a
	// first-party backend. Its rows stay until a cleanup migration deletes
	// them, and answer as not found until then.
	if mcpServer.BuiltinBackend.Valid {
		return oops.E(oops.CodeNotFound, nil, "mcp server not found")
	}

	var prepared *preparedMCPRequest
	if mcpServer.ToolsetID.Valid {
		var handled bool
		var err error
		prepared, handled, err = s.prepareTerminatedMCPRequest(
			w,
			r,
			logger,
			1<<20,
			mcpversions.SupportedHostedToolset(),
			mcpmetrics.SurfaceHosting,
		)
		if err != nil || handled {
			return err
		}
	}

	issuerGated := mcpServer.UserSessionIssuerID.Valid

	// Public tunneled servers serve anonymously: no OAuth handshake, so the
	// issuer gate is skipped even though the issuer column is populated.
	// Gate on owner consent before dispatch so ungated callers are never
	// challenged for a server that will not serve them.
	if isTunneledPublic(mcpServer) {
		if _, err := s.requireTunneledPublicConsent(ctx, logger, mcpEndpoint, mcpServer); err != nil {
			return err
		}
		issuerGated = false
	}

	// Issuer-gated mcp_servers run the JWT-validation branch here, before
	// backend dispatch. ServeToolsetResolved then skips its in-toolset
	// gate (skipIssuerGate=true) so the same request isn't gated twice.
	// Credential resolution stays pending until backend dispatch: remote
	// backends resolve immediately, while hosted tools/call waits until after
	// kill-switch evaluation.
	var pendingIssuerGate *issuerGateAuthentication
	var err error
	var upstreamResource string
	var sessionToolSelection *toolfilter.SessionSelection
	var wwwAuthenticate string
	if issuerGated {
		resolvedEndpoint, err := s.BuildResolvedMcpEndpointForServer(ctx, logger, mcpEndpoint, mcpServer, mcpRouteBase)
		if err != nil {
			return err
		}
		upstreamResource = resolvedEndpoint.UpstreamResource
		newCtx, authentication, toolSelection, err := s.authenticateIssuerGate(ctx, w, r, httpheaders.AuthorizationBearerToken(r), s.BaseURLForRequest(r), resolvedEndpoint)
		if err != nil {
			return fmt.Errorf("apply issuer gate: %w", err)
		}
		ctx = withMandatoryAdmission(newCtx)
		r = r.WithContext(ctx)
		pendingIssuerGate = authentication
		if toolSelection != nil {
			sessionToolSelection = toolSelection.Selection
		}

		// Issuer-gated clients authenticate with this server's AS, so an
		// upstream 401/403 relayed by the proxy must challenge them with
		// this endpoint's resource metadata — the upstream's own challenge
		// would misdirect their re-auth at the upstream's AS. It names no
		// scope: the caller already holds an MCP Sign-In token, so asking for
		// mcp:connect again cannot resolve an upstream denial.
		protectedResourceURL, err := resolvedEndpoint.ProtectedResourceURL(s.BaseURLForRequest(r))
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "build protected-resource URL").LogError(ctx, logger)
		}
		wwwAuthenticate = resourceMetadataChallengeHeader(protectedResourceURL)
	}

	switch {
	case mcpServer.RemoteMcpServerID.Valid, mcpServer.TunneledMcpServerID.Valid:
		var upstreamToken remotesessions.UpstreamToken
		var upstreamIssuer uuid.NullUUID
		if pendingIssuerGate != nil {
			pendingIssuerGate.directWorkloadHandoff = true
			upstreamToken, upstreamIssuer, err = s.resolveDirectUpstreamToken(ctx, w, logger, pendingIssuerGate, upstreamResource, mcpServer.TunneledMcpServerID.Valid, mcpServer.RemoteSessionIssuerID)
			if errors.Is(err, errWorkloadReconnectRequired) {
				return s.serveWorkloadReconnect(w, r, pendingIssuerGate, sessionToolSelection)
			}
			if err != nil {
				return err
			}
		}
		buildOptions := authClientBuildOptions(pendingIssuerGate)
		if mcpServer.RemoteMcpServerID.Valid {
			return s.serveRemoteBackend(w, r, logger, mcpEndpoint, mcpServer, upstreamToken, upstreamIssuer, wwwAuthenticate, sessionToolSelection, buildOptions...)
		}
		return s.serveTunneledBackend(w, r, logger, mcpEndpoint, mcpServer, upstreamResource, upstreamToken, upstreamIssuer, wwwAuthenticate, sessionToolSelection, buildOptions...)
	case mcpServer.ToolsetID.Valid:
		// Wrapper-governed dispatch (AIS-633): visibility, issuer gating, the
		// RBAC resource id, and the variation-group override come from the
		// mcp_servers row; the toolset supplies only what remains a toolset
		// concern (tools, resources, prompts, environment, tool selection
		// mode, external OAuth). A soft-deleted toolset behind a live wrapper
		// surfaces as not found here.
		toolset, err := toolsetsrepo.New(s.db).GetToolsetByIDAndProject(ctx, toolsetsrepo.GetToolsetByIDAndProjectParams{
			ID:        mcpServer.ToolsetID.UUID,
			ProjectID: mcpEndpoint.ProjectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return oops.E(oops.CodeNotFound, err, "toolset not found")
		case err != nil:
			return oops.E(oops.CodeUnexpected, err, "load toolset").LogError(ctx, logger)
		}

		// Re-read after issuer auth: a hosted server disabled meanwhile stops serving, and one whose access changed
		// meanwhile is refused rather than served under the access it had when the request resolved.
		if mcpServer.ID == mcpServer.ToolsetID.UUID {
			fresh, err := mcpserversrepo.New(s.db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: mcpServer.ID, ProjectID: mcpEndpoint.ProjectID})
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				return oops.E(oops.CodeNotFound, err, "mcp server not found")
			case err != nil:
				return oops.E(oops.CodeUnexpected, err, "reload hosted MCP server").LogError(ctx, logger)
			case fresh.Visibility == mcpservers.VisibilityDisabled:
				return oops.E(oops.CodeNotFound, nil, "mcp server not found")
			case fresh.Visibility != mcpServer.Visibility || fresh.UserSessionIssuerID != mcpServer.UserSessionIssuerID:
				return oops.E(oops.CodeConflict, nil, "mcp server access changed during the request; retry")
			}
		}
		if err := s.serveToolsetResolved(w, r, &toolset, slug, mcpRouteBase, hostedServingFromWrapper(mcpEndpoint.ID, mcpServer, issuerGated, feedbackToolEnabled), nil, sessionToolSelection, pendingIssuerGate, prepared); err != nil {
			return fmt.Errorf("serve toolset-backed mcp: %w", err)
		}
		return nil
	default:
		// CHECK constraint mcp_servers_backend_exclusivity_check guarantees
		// exactly one backend is set; this is defensive.
		return oops.E(oops.CodeUnexpected, nil, "mcp server has no backend configured").LogError(ctx, logger)
	}
}

// hostedServingFromWrapper derives the hosting configuration for a request
// that resolved through an mcp_endpoints → mcp_servers pair: the wrapper row
// governs visibility, issuer gating, RBAC, and the variation group (AIS-633).
// callerGated reports whether the caller already ran the issuer gate keyed on
// mcp_servers.user_session_issuer_id. feedbackToolEnabled is the endpoint
// resolution's ResolutionResult.FeedbackToolEnabled.
func hostedServingFromWrapper(endpointID uuid.UUID, mcpServer *mcpserversrepo.McpServer, callerGated, feedbackToolEnabled bool) *hostedServing {
	var groupID *uuid.UUID
	if mcpServer.ToolVariationsGroupID.Valid {
		id := mcpServer.ToolVariationsGroupID.UUID
		groupID = &id
	}
	serverID := mcpServer.ID
	return &hostedServing{
		wrapperName:           mcpServer.Name.String,
		isPublic:              mcpServer.Visibility == mcpservers.VisibilityPublic,
		callerGated:           callerGated,
		rbacResourceID:        mcpServer.ID,
		toolVariationsGroupID: groupID,
		mcpServerID:           &serverID,
		mcpEndpointID:         &endpointID,
		feedbackToolEnabled:   feedbackToolEnabled,
		environmentID:         mcpServer.EnvironmentID,
	}
}

// routeUpstreamToken selects the one credential a proxied (remote or
// tunneled) MCP backend forwards upstream, from the per-remote-issuer token
// map ApplyIssuerGate resolved. The zero UpstreamToken means an anonymous
// call.
//
// A proxied mcp_server talks to exactly one upstream, so exactly one entry is
// meaningful. A user_session_issuer may bind clients for several upstreams,
// so the map can hold several entries; selection is by qualified identity —
// the RFC 8707 resource recorded on each credential at grant time must match
// the backend's own upstream resource. There is no lone-token shortcut: an
// unmatched credential is never forwarded regardless of how few there are.
//
// backendIssuerID is the backend's own derived remote_session_issuer. A
// tunneled backend is routed by that identity alone rather than by scanning
// recorded resources: its dial target is the tunnel, decoupled from whatever
// resource its identifier claims, so an operator-supplied identifier
// colliding with a sibling's upstream would otherwise deliver that sibling's
// bearer into the tunnel. A remote backend's routing key is the URL the proxy
// dials, so matching across the map returns each credential to the audience
// it names. A self client's credential additionally routes to a remote
// backend by the same issuer identity (upstreamTokenRoutes).
//
// A tunneled backend with no usable entry, or no derived issuer, calls
// anonymously; an unmatched or ambiguous resource on a remote backend fails
// closed so a mismatched bearer is never forwarded. A selected self client
// whose credential could not be obtained returns its classified
// UpstreamToken.ClientCredentialErr.
func routeUpstreamToken(ctx context.Context, logger *slog.Logger, tokens map[uuid.UUID]remotesessions.UpstreamToken, upstreamResource string, tunneled bool, backendIssuerID uuid.NullUUID) (remotesessions.UpstreamToken, error) {
	var none remotesessions.UpstreamToken
	want := strings.TrimRight(upstreamResource, "/")
	if len(tokens) == 0 {
		return none, nil
	}

	if tunneled {
		return tunneledIssuerToken(tokens, backendIssuerID, want)
	}
	if want == "" {
		return none, nil
	}

	var match, held remotesessions.UpstreamToken
	var heldIssuer uuid.UUID
	found, nullResources := 0, 0
	for issuerID, entry := range tokens {
		if entry.CredentialOwner != remotesessions.CredentialOwnerSelf && entry.Resource == "" {
			nullResources++
		}
		if !upstreamTokenRoutes(issuerID, entry, want, backendIssuerID) {
			continue
		}
		if entry.HeldWithoutToken() {
			if heldOutranks(entry, issuerID, held, heldIssuer) {
				held, heldIssuer = entry, issuerID
			}
			continue
		}
		found++
		match = entry
	}
	switch {
	case found == 0 && held.HeldWithoutToken():
		return none, held.ClientCredentialErr
	case found == 1:
		if err := match.ClientCredentialErr; err != nil {
			return none, err
		}
		return match, nil
	case found > 1:
		return none, routeFailClosed(ctx, logger, "duplicate_resource", tokens, upstreamResource,
			fmt.Sprintf("%d of %d resolved remote_session tokens match the backend's upstream resource", found, len(tokens)))
	}
	return none, routeFailClosed(ctx, logger, unroutedReason(tokens, nullResources, backendIssuerID), tokens, upstreamResource,
		fmt.Sprintf("0 of %d resolved remote_session tokens match the backend's upstream resource", len(tokens)))
}

// unroutedReason names why no credential routed to a remote backend: a self
// client credential bound to its issuer but requested for another resource,
// self client credentials with no backend issuer to route by (the backend's
// sign-in binds clients from several issuers), legacy grants minted before the
// resource column, or genuinely unmatched credentials.
func unroutedReason(tokens map[uuid.UUID]remotesessions.UpstreamToken, nullResources int, backendIssuerID uuid.NullUUID) string {
	if backendIssuerID.Valid {
		if entry, ok := tokens[backendIssuerID.UUID]; ok && entry.CredentialOwner == remotesessions.CredentialOwnerSelf {
			return "client_credential_resource_mismatch"
		}
	} else {
		for _, entry := range tokens {
			if entry.CredentialOwner == remotesessions.CredentialOwnerSelf {
				return "client_credential_without_backend_issuer"
			}
		}
	}
	if nullResources > 0 {
		return "legacy_null_resource"
	}
	return "no_match"
}

// upstreamTokenRoutes reports whether the entry keyed by issuerID serves a
// remote backend dialing want whose own derived remote_session_issuer is
// backendIssuerID. A subject's grant routes by the resource recorded at grant
// time. A self client's credential is bound to the backend by identity, since
// one client serves every caller: the issuer it is keyed under must be the
// backend's. It must also be audience-bound to the backend when its grant
// requested a resource, so a sibling trusting the same issuer never receives
// a credential minted for another upstream.
func upstreamTokenRoutes(issuerID uuid.UUID, entry remotesessions.UpstreamToken, want string, backendIssuerID uuid.NullUUID) bool {
	if entry.CredentialOwner == remotesessions.CredentialOwnerSelf {
		return backendIssuerID.Valid && issuerID == backendIssuerID.UUID &&
			(entry.Resource == "" || grantRoutesToUpstream(entry.Resource, want, false))
	}
	return grantRoutesToUpstream(entry.Resource, want, false)
}

// heldOutranks reports whether held entry candidate, keyed under candidateIssuer,
// answers instead of current, so the answer never depends on map order: an
// outage, which a retry can clear, comes first, then the lower issuer id.
func heldOutranks(candidate remotesessions.UpstreamToken, candidateIssuer uuid.UUID, current remotesessions.UpstreamToken, currentIssuer uuid.UUID) bool {
	if !current.HeldWithoutToken() {
		return true
	}
	if candidate.SessionUnavailable() != current.SessionUnavailable() {
		return candidate.SessionUnavailable()
	}
	return bytes.Compare(candidateIssuer[:], currentIssuer[:]) < 0
}

// tunneledIssuerToken selects a tunneled backend's credential from the entry
// keyed by its own derived remote_session_issuer. The grant is accepted when
// it is unqualified — the backend records no resource identifier, or the
// grant was minted before it did or requested none — or when it names the
// identifier passed as want. A grant audience-bound elsewhere, a
// missing entry, and a backend with no derived issuer all yield the zero
// UpstreamToken for an anonymous call; a self client whose credential could
// not be obtained yields its ClientCredentialErr. hostedMemberTokens applies
// the same identity rule to hosted members.
func tunneledIssuerToken(tokens map[uuid.UUID]remotesessions.UpstreamToken, issuerID uuid.NullUUID, want string) (remotesessions.UpstreamToken, error) {
	var none remotesessions.UpstreamToken
	if !issuerID.Valid {
		return none, nil
	}
	entry, ok := tokens[issuerID.UUID]
	if !ok || !grantRoutesToUpstream(entry.Resource, want, true) {
		return none, nil
	}
	if err := entry.ClientCredentialErr; err != nil {
		return none, err
	}
	return entry, nil
}

// grantRoutesToUpstream is the per-grant half of credential routing, shared
// by the runtime selectors above and the consent page so the two cannot
// drift: a remote backend needs the grant to name its URL; a tunneled
// backend also accepts an unqualified grant.
func grantRoutesToUpstream(resource, upstream string, tunneled bool) bool {
	if tunneled && resource == "" {
		return true
	}
	// Whole-string trim on both sides: grants record the upstream's resource
	// verbatim, and older grants recorded it trimmed, so stored grants and live
	// upstreams compare under one rule. An encoded slash is untouched and stays
	// a distinct audience.
	want := strings.TrimRight(upstream, "/")
	return want != "" && strings.TrimRight(resource, "/") == want
}

// upstreamRoutingError is a fail-closed routing outcome: the endpoint's
// credentials are ambiguous for this backend, which is a configuration state
// an operator must resolve rather than a runtime fault. Call sites map it to a
// precondition failure so a misconfigured tenant does not page as a 500.
type upstreamRoutingError struct {
	reason string
	detail string
}

func (e *upstreamRoutingError) Error() string {
	return "outbound token routing failed closed (" + e.reason + "): " + e.detail
}

// routeFailClosed emits the one structured line per fail-closed routing
// outcome — so legacy-NULL, unmatched, and duplicate causes are
// distinguishable in aggregate — and returns the typed error. Call sites do
// not log it again.
func routeFailClosed(ctx context.Context, logger *slog.Logger, reason string, tokens map[uuid.UUID]remotesessions.UpstreamToken, upstreamResource, detail string) error {
	recorded := make([]string, 0, len(tokens))
	for _, entry := range tokens {
		recorded = append(recorded, entry.Resource)
	}
	slices.Sort(recorded)
	logger.WarnContext(ctx, "remote_session token routing failed closed",
		attr.SlogReason(reason),
		attr.SlogResourceURI(upstreamResource),
		attr.SlogOAuthResource(strings.Join(recorded, ",")),
	)
	return &upstreamRoutingError{reason: reason, detail: detail}
}

// ResolveMCPEndpointAndServer walks the runtime addressing chain shared by
// the /mcp slug handler and the .well-known routes. Public and
// custom-domain requests use the ordinary context-derived namespace. Private
// requests re-load their live ingress authority and supply its pinned namespace,
// organization, and surface explicitly to the centralized resolver.
//
// A private namespace miss or policy mismatch is always authoritative.
// Transient ingress lookup failures return 503;
// stale, deleted, disabled, or mismatched authority remains externally 404 while
// being warning-logged. logger should already carry the slug attribute.
func (s *Service) ResolveMCPEndpointAndServer(ctx context.Context, logger *slog.Logger, slug string) (mcpendpoints.ResolutionResult, error) {
	origin, ok := requestorigin.FromContext(ctx)
	if !ok || origin.Surface != requestorigin.SurfacePrivateNetwork {
		return mcpendpoints.ResolveFromContext(ctx, s.db, logger, slug) //nolint:wrapcheck // thin passthrough; underlying error already carries context.
	}

	started := time.Now()
	record := func(result, reason string) {
		s.networkIngressTelemetry.Record(ctx, networkingress.OperationResolution, result, reason, "unknown", time.Since(started))
	}
	authority, err := networkingress.LoadRequestAuthority(ctx, s.db)
	if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
		record(networkingress.ResultError, networkingress.ReasonAuthorityUnavailable)
		return mcpendpoints.ResolutionResult{}, oops.E(oops.CodeUnavailable, err, "private network ingress authority is unavailable").LogError(ctx, logger)
	}
	if err != nil {
		record(networkingress.ResultDenied, networkingress.ReasonAuthorityRejected)
		logger.WarnContext(ctx, "private network ingress authority rejected", attr.SlogError(err))
		return mcpendpoints.ResolutionResult{}, oops.E(oops.CodeNotFound, errors.Join(mcpendpoints.ErrPolicyDenied, err), "mcp endpoint not found")
	}
	namespaceKind, err := privateEndpointNamespace(authority.NamespaceKind)
	if err != nil {
		record(networkingress.ResultDenied, networkingress.ReasonNamespaceRejected)
		logger.WarnContext(ctx, "private network ingress namespace rejected", attr.SlogError(err))
		return mcpendpoints.ResolutionResult{}, oops.E(oops.CodeNotFound, errors.Join(mcpendpoints.ErrPolicyDenied, err), "mcp endpoint not found")
	}
	result, err := mcpendpoints.Resolve(ctx, s.db, logger, mcpendpoints.ResolutionInput{
		Slug:                 slug,
		NamespaceKind:        namespaceKind,
		CustomDomainID:       authority.CustomDomainID,
		ExpectedOrganization: authority.OrganizationID,
		Surface:              networkaccess.SurfacePrivate,
	})
	if err != nil {
		record(networkingress.ResultError, networkingress.ReasonDependencyFailed)
		return mcpendpoints.ResolutionResult{}, fmt.Errorf("resolve private MCP endpoint: %w", err)
	}
	if !result.Found {
		record(networkingress.ResultDenied, networkingress.ReasonEndpointNotFound)
		return mcpendpoints.ResolutionResult{}, oops.E(oops.CodeNotFound, mcpendpoints.ErrPolicyDenied, "mcp endpoint not found")
	}
	if !result.Allowed {
		record(networkingress.ResultDenied, networkingress.ReasonPolicyDenied)
		return mcpendpoints.ResolutionResult{}, oops.E(oops.CodeNotFound, mcpendpoints.ErrPolicyDenied, "mcp endpoint not found")
	}
	record(networkingress.ResultAllowed, networkingress.ReasonNone)
	return result, nil
}

func privateEndpointNamespace(kind string) (mcpendpoints.NamespaceKind, error) {
	switch kind {
	case networkingress.NamespacePlatform:
		return mcpendpoints.NamespacePlatform, nil
	case networkingress.NamespaceCustomDomain:
		return mcpendpoints.NamespaceCustomDomain, nil
	default:
		return "", fmt.Errorf("unsupported private endpoint namespace %q", kind)
	}
}

// LoadResolvedMcpEndpointBySlug resolves a slug to a *ResolvedMcpEndpoint
// for the issuer-gated OAuth handlers. It mirrors the well-known handlers' resolution model:
//
//   - Addressing hit, issuer-gated: build the endpoint from the
//     (mcp_endpoint, mcp_server) pair.
//   - Addressing hit, not issuer-gated: CodeNotFound. The mcp_server is
//     authoritative for the slug and is not an OAuth endpoint, so we do
//     NOT fall back — this keeps non-issuer-gated remote-backed servers
//     returning not-found, matching the well-known surface.
//   - Addressing miss: CodeNotFound.
//   - Policy denial: CodeNotFound with the same public message as a miss, so
//     the response does not reveal that the endpoint exists.
//
// mcpRouteBase propagates into the resolved endpoint's URL building.
//
// mcpRouteBase mcproute.OrganizationGateway resolves slug as an organization slug to that
// organization's gateway instead.
func (s *Service) LoadResolvedMcpEndpointBySlug(ctx context.Context, logger *slog.Logger, slug string, mcpRouteBase mcproute.Base) (*ResolvedMcpEndpoint, error) {
	if mcpRouteBase == mcproute.OrganizationGateway {
		gateway, err := s.loadOrganizationGateway(ctx, slug)
		if err != nil {
			return nil, err
		}
		return gateway.resolved, nil
	}
	resolved, err := s.ResolveMCPEndpointAndServer(ctx, logger, slug)
	mcpEndpoint, mcpServer, metaServer := resolved.Endpoint, resolved.Server, resolved.MetaServer
	switch {
	case err == nil:
		if metaServer != nil {
			// Meta-backed endpoints expose OAuth handlers only on the
			// canonical /mcp surface, and only when issuer-gated.
			if mcpRouteBase != mcproute.MCP || !metaServer.UserSessionIssuerID.Valid {
				return nil, oops.E(oops.CodeNotFound, nil, "not found")
			}
			return s.BuildResolvedMcpEndpointForMetaServer(ctx, logger, mcpEndpoint, metaServer, mcpRouteBase)
		}
		// Public tunneled servers serve anonymously and expose no OAuth
		// surface: every issuer-gated handler resolving through here
		// (authorize, token, register, revoke, consent) must 404 even
		// though the issuer column is populated.
		if !mcpServer.UserSessionIssuerID.Valid || isTunneledPublic(mcpServer) {
			return nil, oops.E(oops.CodeNotFound, nil, "not found")
		}
		return s.BuildResolvedMcpEndpointForServer(ctx, logger, mcpEndpoint, mcpServer, mcpRouteBase)
	case mcpendpoints.IsAddressMiss(err), mcpendpoints.IsPolicyDenied(err):
		// A denial must answer exactly as a miss, or it reveals the endpoint.
		return nil, oops.E(oops.CodeNotFound, err, publicMCPNotFoundMessage)
	default:
		return nil, err
	}
}

// BuildResolvedMcpEndpointForServer materialises a ResolvedMcpEndpoint
// from a resolved (mcp_endpoint, mcp_server) pair and verifies its
// issuer FK is still live. Loads the owning project for its
// organization id (not carried on mcp_servers directly). Caller is
// responsible for first checking mcpServer.UserSessionIssuerID.Valid;
// this helper assumes the column has been validated and 404s if the FK
// target row has since been deleted. mcpRouteBase is applied to the
// resolved endpoint so subsequent URL building lands on the request's
// surface.
//
// Lets callers that already hold the (mcp_endpoint, mcp_server) pair
// build a ResolvedMcpEndpoint without re-querying.
func (s *Service) BuildResolvedMcpEndpointForServer(
	ctx context.Context,
	logger *slog.Logger,
	mcpEndpoint *mcpendpointsrepo.McpEndpoint,
	mcpServer *mcpserversrepo.McpServer,
	mcpRouteBase mcproute.Base,
) (*ResolvedMcpEndpoint, error) {
	project, err := projectsrepo.New(s.db).GetProjectByID(ctx, mcpEndpoint.ProjectID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "project not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "load project").LogError(ctx, logger)
	}
	resolved := NewResolvedMcpEndpointFromMcpServer(mcpEndpoint, mcpServer, project.OrganizationID, mcpRouteBase)
	upstreamResource, err := s.resolveUpstreamResource(ctx, logger, mcpEndpoint.ProjectID, mcpServer)
	if err != nil {
		return nil, err
	}
	resolved.UpstreamResource = upstreamResource
	if err := s.RequireUserSessionIssuer(ctx, resolved); err != nil {
		return nil, fmt.Errorf("require inbound session issuer: %w", err)
	}
	return resolved, nil
}

// resolveUpstreamResource derives the RFC 8707 resource indicator for an
// mcp_server's upstream: the remote backend URL or the tunneled backend's saved
// resource identifier, both verbatim. The value may be sent upstream as the
// resource, and a provider may match it exactly, trailing slash included;
// credential routing ignores trailing slashes when comparing. Other backends
// have no upstream resource.
func (s *Service) resolveUpstreamResource(
	ctx context.Context,
	logger *slog.Logger,
	projectID uuid.UUID,
	mcpServer *mcpserversrepo.McpServer,
) (string, error) {
	switch {
	case mcpServer.RemoteMcpServerID.Valid:
		remote, err := remotemcprepo.New(s.db).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{
			ID:        mcpServer.RemoteMcpServerID.UUID,
			ProjectID: projectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return "", oops.E(oops.CodeNotFound, err, "remote mcp server not found")
		case err != nil:
			return "", oops.E(oops.CodeUnexpected, err, "load remote mcp server").LogError(ctx, logger)
		}
		return remote.Url, nil
	case mcpServer.TunneledMcpServerID.Valid:
		tunneled, err := tunneledmcprepo.New(s.db).GetServerByID(ctx, tunneledmcprepo.GetServerByIDParams{
			ID:        mcpServer.TunneledMcpServerID.UUID,
			ProjectID: projectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return "", oops.E(oops.CodeNotFound, err, "tunneled mcp server not found")
		case err != nil:
			return "", oops.E(oops.CodeUnexpected, err, "load tunneled mcp server").LogError(ctx, logger)
		}
		return tunneled.ResourceIdentifier.String, nil
	default:
		return "", nil
	}
}

// serveRemoteBackend handles an mcp_server backed by a remote_mcp_server.
// Auth and visibility come from the mcp_servers row; AuthN flow mirrors a
// strict subset of /mcp's identity-auth handling (skipping OAuth-proxy
// refresh, custom-OAuth validation, and per-tool security since those
// are toolset-only concerns — the upstream Remote MCP server handles
// its own OAuth where applicable).
//
// upstream is the resolved credential forwarded to the remote server. It's
// populated by issuer-gated resolution or a selected ungated agent key.
// Without a credential, the proxy forwards no Authorization header. A self
// client's credential is replaced and retried once when the upstream rejects
// it, and a rejection that survives answers with the administrator's repair.
//
// selection is the session's consent-screen tool selection; non-nil attaches
// the proxy's exact-name enforcement interceptors.
func (s *Service) serveRemoteBackend(
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	endpoint *mcpendpointsrepo.McpEndpoint,
	mcpServer *mcpserversrepo.McpServer,
	upstream remotesessions.UpstreamToken,
	upstreamIssuer uuid.NullUUID,
	wwwAuthenticate string,
	selection *toolfilter.SessionSelection,
	buildOptions ...remotemcp.BuildOption,
) error {
	ctx := r.Context()
	logger = logger.With(attr.SlogRemoteMCPServerID(mcpServer.RemoteMcpServerID.UUID.String()))

	ctx, organizationID, err := s.prepareProxyBackendContext(ctx, w, r, logger, endpoint, mcpServer)
	if err != nil {
		return err
	}
	if upstream, upstreamIssuer, buildOptions, err = s.agentKeyUngatedUpstream(ctx, w, r, logger, s.BaseURLForRequest(r), endpoint, mcpServer, organizationID, upstream, upstreamIssuer, buildOptions); err != nil {
		return err
	}

	buildOptions = append(buildOptions, directConnectionOptions(ctx, s.aiCatalog.SnapshotFor(ctx), r, organizationID, endpoint.ProjectID, mcpServer, upstream, upstreamIssuer, s.reportedClient(ctx, r, endpoint.ProjectID, mcpServerClientInfoScope(mcpServer)))...)

	// Identity auth above stamps an AuthContext for every caller that
	// presented a Speakeasy credential, so its absence marks an anonymous caller.
	if authCtx, ok := contextvalues.GetAuthContext(ctx); !ok || authCtx == nil {
		buildOptions = append(buildOptions, remotemcp.WithAnonymousCaller())
	}

	build, err := s.remoteBackendProxyBuilder(ctx, logger, endpoint.ProjectID, organizationID, mcpServer, upstream.Token, wwwAuthenticate, selection, buildOptions...)
	if err != nil {
		return err
	}
	p, err := build(ctx)
	if err != nil {
		return err
	}
	// An anonymous caller of a public server must not reach the upstream with
	// the organization's stored credentials while the organization blocks it.
	// The check reads the headers this request sends.
	if mcpServer.Visibility == mcpservers.VisibilityPublic && !callerInOrganization(ctx, organizationID) {
		if err := refuseAnonymousRemoteCredentials(ctx, logger, s.db, organizationID, mcpServer.ID, p.Headers, p.AuthorizationOverride != ""); err != nil {
			return err
		}
	}
	renewal := s.renewClientCredentialOnRejection(p, logger, upstream)
	rejectSurvivingClientCredentialRejection(w, p, logger, upstream, renewal)
	s.attachProxiedSkills(ctx, logger, r, p, organizationID, endpoint.ProjectID, mcpServer)

	// The proxied request carries upstream's token, so its grant is used
	// whatever the upstream answers.
	recordGrantUse(ctx, logger, s.db, upstream)
	return serveProxyBackend(w, r.WithContext(ctx), p)
}

// agentKeyUngatedUpstream serves an agent key's credential choice for a
// server reached without an issuer gate, through the same resolution as a
// gated request. Any other caller,
// server or organization keeps upstream and buildOptions as given.
func (s *Service) agentKeyUngatedUpstream(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	baseURL string,
	endpoint *mcpendpointsrepo.McpEndpoint,
	mcpServer *mcpserversrepo.McpServer,
	organizationID string,
	upstream remotesessions.UpstreamToken,
	upstreamIssuer uuid.NullUUID,
	buildOptions []remotemcp.BuildOption,
) (remotesessions.UpstreamToken, uuid.NullUUID, []remotemcp.BuildOption, error) {
	if mcpServer.UserSessionIssuerID.Valid && !isTunneledPublic(mcpServer) {
		return upstream, upstreamIssuer, buildOptions, nil
	}
	actor, ok := contextvalues.AuthenticatedActor(ctx)
	if !ok || actor.Type != urn.PrincipalTypeAgent {
		return upstream, upstreamIssuer, buildOptions, nil
	}
	agentID, err := uuid.Parse(actor.ID)
	if err != nil {
		return upstream, upstreamIssuer, buildOptions, nil //nolint:nilerr // an actor id that does not parse is no agent key
	}
	resolved := NewResolvedMcpEndpointFromMcpServer(endpoint, mcpServer, organizationID, mcproute.MCP)
	selector, err := s.agentKeySelectorFor(ctx, resolved)
	if err != nil {
		return upstream, upstreamIssuer, buildOptions, oops.E(oops.CodeUnexpected, err, "load agent key credential choice").LogError(ctx, logger)
	}
	if selector == nil {
		return upstream, upstreamIssuer, buildOptions, nil
	}
	upstreamResource, err := s.resolveUpstreamResource(ctx, logger, endpoint.ProjectID, mcpServer)
	if err != nil {
		return upstream, upstreamIssuer, buildOptions, err
	}
	protectedResourceURL, err := resolved.ProtectedResourceURL(baseURL)
	if err != nil {
		return upstream, upstreamIssuer, buildOptions, oops.E(oops.CodeUnexpected, err, "build protected-resource URL").LogError(ctx, logger)
	}
	host := ""
	if requestContext, _ := contextvalues.GetRequestContext(ctx); requestContext != nil {
		host = requestContext.Host
	}
	authentication := &issuerGateAuthentication{
		endpoint:               resolved,
		protectedResourceURL:   protectedResourceURL,
		mcpURL:                 host + "/" + resolved.RouteBase.String() + "/" + resolved.Slug,
		surface:                mcpmetrics.SurfaceHosting,
		subject:                urn.NewAgentSubject(agentID),
		refreshableUserSession: false,
		directWorkloadHandoff:  false,
		ownClientsOnly:         false,
		chosenClient:           uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		chosenNoAuth:           false,
		authClient:             nil,
		chainingAuthClient:     nil,
		attachedSession:        uuid.Nil,
		authorizerOwner:        "",
		skippedUpstreams:       nil,
		request:                r,
		agentKeyClients:        nil,
		checkedRegistration:    false,
		serverAssociation:      nil,
	}
	token, issuer, err := s.resolveDirectUpstreamToken(ctx, w, logger, authentication, upstreamResource, mcpServer.TunneledMcpServerID.Valid, mcpServer.RemoteSessionIssuerID)
	if err != nil {
		return upstream, upstreamIssuer, buildOptions, err
	}
	return token, issuer, authClientBuildOptions(authentication), nil
}

// authClientBuildOptions sends the typed auth client's headers with the
// server's; none when the outbound client choice governs the request without
// one.
func authClientBuildOptions(authentication *issuerGateAuthentication) []remotemcp.BuildOption {
	switch {
	case authentication == nil:
		return nil
	case authentication.authClient != nil:
		return []remotemcp.BuildOption{remotemcp.WithAuthClientHeaders(authentication.authClient.headers)}
	case authentication.chainingAuthClient != nil && !authentication.chosenNoAuth:
		// A no-auth choice sends no client's headers.
		return []remotemcp.BuildOption{remotemcp.WithAuthClientHeaders(authentication.chainingAuthClient.headers)}
	default:
		return nil
	}
}

// remoteBackendProxyBuilder loads a remote-backed server once and yields fresh one-request proxies for it.
func (s *Service) remoteBackendProxyBuilder(
	ctx context.Context,
	logger *slog.Logger,
	projectID uuid.UUID,
	organizationID string,
	mcpServer *mcpserversrepo.McpServer,
	upstreamAuth string,
	wwwAuthenticate string,
	selection *toolfilter.SessionSelection,
	options ...remotemcp.BuildOption,
) (memberProxyBuilder, error) {
	server, err := remotemcprepo.New(s.db).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{
		ID:        mcpServer.RemoteMcpServerID.UUID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "remote mcp server not found").LogWarn(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "load remote mcp server").LogError(ctx, logger)
	}

	headers, err := remotemcp.NewHeaders(s.logger, s.db, s.enc).ListHeaders(ctx, server.ID, false)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load remote mcp server headers").LogError(ctx, logger)
	}

	if s.remoteProxyManager == nil {
		return nil, oops.E(oops.CodeUnexpected, nil, "remote MCP proxy manager is unavailable").LogError(ctx, logger)
	}

	options = append(slices.Clip(options), remotemcp.WithOwnerSlugs(ctx, organizationID, projectID, "", mcpServer.Slug.String))
	return func(context.Context) (*proxy.Proxy, error) {
		return s.remoteProxyManager.Build(logger, &server, mcpServer.ID.String(), headers, mcpServer.Visibility, organizationID, projectID.String(), upstreamAuth, wwwAuthenticate, selection, options...), nil
	}, nil
}

// StartDrain starts the shutdown drain. Relayed remote and tunneled streams
// that only carry server-initiated messages end now, so their clients
// reconnect to a replica that is still serving. Requests still waiting after
// interruptAfter on a remote MCP server, or on a tool call or resource read
// the gateway runs itself, are answered with a JSON-RPC error. Call it when
// the server starts shutting down, before waiting for in-flight requests.
func (s *Service) StartDrain(interruptAfter time.Duration) {
	// shutdownDrain is the remote proxy manager's own drain when there is
	// one, so starting it once reaches both paths.
	s.shutdownDrain.Start(interruptAfter)
}

func serveProxyBackend(w http.ResponseWriter, r *http.Request, p *proxy.Proxy) error {
	switch r.Method {
	case http.MethodDelete:
		if err := p.Delete(w, r); err != nil {
			return fmt.Errorf("proxy delete: %w", err)
		}
		return nil
	case http.MethodGet:
		if err := p.Get(w, r); err != nil {
			return fmt.Errorf("proxy get: %w", err)
		}
		return nil
	case http.MethodPost:
		if err := p.Post(w, r); err != nil {
			return fmt.Errorf("proxy post: %w", err)
		}
		return nil
	default:
		return oops.E(oops.CodeBadRequest, nil, "unsupported method %s", r.Method)
	}
}

// Tunneled MCP reuses the remote proxy stack; Speakeasy injects the tunnel ID header server-side.
func (s *Service) serveTunneledBackend(
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	endpoint *mcpendpointsrepo.McpEndpoint,
	mcpServer *mcpserversrepo.McpServer,
	resourceIdentifier string,
	upstream remotesessions.UpstreamToken,
	upstreamIssuer uuid.NullUUID,
	wwwAuthenticate string,
	selection *toolfilter.SessionSelection,
	buildOptions ...remotemcp.BuildOption,
) error {
	ctx := r.Context()
	logger = logger.With(attr.SlogTunneledMCPServerID(mcpServer.TunneledMcpServerID.UUID.String()))

	if mcpServer.Visibility == mcpservers.VisibilityPublic {
		return s.serveTunneledPublicBackend(w, r, logger, endpoint, mcpServer)
	}

	ctx, organizationID, err := s.prepareProxyBackendContext(ctx, w, r, logger, endpoint, mcpServer)
	if err != nil {
		return err
	}
	if upstream, upstreamIssuer, buildOptions, err = s.agentKeyUngatedUpstream(ctx, w, r, logger, s.BaseURLForRequest(r), endpoint, mcpServer, organizationID, upstream, upstreamIssuer, buildOptions); err != nil {
		return err
	}

	if !mcpServer.UserSessionIssuerID.Valid && mcpServer.Visibility == mcpservers.VisibilityPrivate {
		resourceIdentifier, err = s.resolveUpstreamResource(ctx, logger, endpoint.ProjectID, mcpServer)
		if err != nil {
			return err
		}
	}

	buildOptions = append(buildOptions, directConnectionOptions(ctx, s.aiCatalog.SnapshotFor(ctx), r, organizationID, endpoint.ProjectID, mcpServer, upstream, upstreamIssuer, s.reportedClient(ctx, r, endpoint.ProjectID, mcpServerClientInfoScope(mcpServer)))...)
	p, err := s.tunnelManager.buildProxy(ctx, logger, buildProxyParams{
		ClientAffinityKey:  tunnelrouting.ClientAffinityKeyFromRequest(r),
		ProjectID:          endpoint.ProjectID,
		OrganizationID:     organizationID,
		MCPServer:          mcpServer,
		ResourceIdentifier: resourceIdentifier,
		UpstreamAuth:       upstream.Token,
		WWWAuthenticate:    wwwAuthenticate,
		Selection:          selection,
		Request:            r,
	}, buildOptions...)
	if err != nil {
		if errors.Is(err, errTunnelNoRoute) {
			s.recordRequestOutcome(ctx, mcpconnectionattempts.ServerScope(organizationID, endpoint.ProjectID, mcpServer.ID, requestApp(ctx, s.aiCatalog.SnapshotFor(ctx))), mcpconnectionattempts.CodeTunnelUnavailable, r, callerSubject(ctx, organizationID), s.reportedClient(ctx, r, endpoint.ProjectID, mcpServerClientInfoScope(mcpServer)))
		}
		tagTunnelOutage(w, err)
		return err
	}
	// Only observed traffic needs attribution; otherwise skip the Redis work.
	if p.RequestObserver != nil {
		p.SessionClients = s.tunnelClientFamilies.forServer(logger, endpoint.ProjectID, mcpServer.ID)
	}
	renewal := s.renewClientCredentialOnRejection(p, logger, upstream)
	rejectSurvivingClientCredentialRejection(w, p, logger, upstream, renewal)
	s.attachProxiedSkills(ctx, logger, r, p, organizationID, endpoint.ProjectID, mcpServer)

	// The proxied request carries upstream's token, so its grant is used
	// whatever the upstream answers.
	recordGrantUse(ctx, logger, s.db, upstream)
	return serveProxyBackend(w, r.WithContext(ctx), p)
}

func (s *Service) prepareProxyBackendContext(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	endpoint *mcpendpointsrepo.McpEndpoint,
	mcpServer *mcpserversrepo.McpServer,
) (context.Context, string, error) {
	projectWithOrganization, err := projectsrepo.New(s.db).GetProjectWithOrganizationMetadata(ctx, endpoint.ProjectID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, "", oops.E(oops.CodeNotFound, err, "mcp server project not found")
	case err != nil:
		return nil, "", oops.E(oops.CodeUnexpected, err, "load mcp server project").LogError(ctx, logger)
	}

	// Identity auth + access checks, mirroring the relevant cases of
	// mcp.ServeToolsetResolved. Unrecognised visibility values fail closed
	// in the default branch — disabled was already filtered upstream in
	// ResolveMCPEndpointAndServer.
	//
	// Issuer-gated requests have already been authenticated by
	// authenticateIssuerGate in serveResolvedMCPEndpoint: the bearer is a
	// inbound session JWT validated against the issuer's audience, and the
	// AuthContext on ctx is stamped from it. Re-running the legacy identity-auth chain here
	// would only know how to validate API keys / OAuth tokens / chat
	// sessions, and would reject a perfectly valid inbound session JWT. Skip
	// it and trust the gate.
	issuerGated := mcpServer.UserSessionIssuerID.Valid && !isTunneledPublic(mcpServer)
	organizationID := projectWithOrganization.ID
	connect := authz.MCPServer(authz.MCPServerIDOf(mcpServer.ID), authz.ProjectIDOf(endpoint.ProjectID)).Connect()
	denied := func(err error) (context.Context, string, error) {
		s.newMandatoryShadow(ctx, organizationID).shadowRequire(ctx, mandatorySurfaceProxiedConnect, err, connect)
		return nil, "", err
	}
	if issuerGated {
		// Public issuer-gated endpoints may carry an anonymous subject, which
		// intentionally has no dashboard AuthContext. Private endpoints still
		// require one; when present, always bind it to the owning organization
		// before exposing a project context to the proxy.
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		if !ok || authCtx == nil {
			if mcpServer.Visibility == mcpservers.VisibilityPrivate {
				return denied(oops.C(oops.CodeUnauthorized))
			}
		} else {
			if projectWithOrganization.ID != authCtx.ActiveOrganizationID {
				return denied(oops.C(oops.CodeUnauthorized))
			}
			ctx = setProxyBackendProjectContext(ctx, authCtx, projectWithOrganization.ProjectID, projectWithOrganization.ProjectSlug)
		}
	}
	switch mcpServer.Visibility {
	case mcpservers.VisibilityPrivate:
		// Private mcp_servers require identity auth, that the caller's
		// active org owns the project that owns the server, and an
		// mcp:connect grant. RBAC enforcement only applies to RBAC-gated
		// callers — API keys bypass RBAC by design (they have their own
		// scoping), so the org-membership and key-project checks are the
		// meaningful gate for API-key callers.
		if !issuerGated {
			ctx, err = s.RequirePrivateIdentityAuth(ctx, w, r, false, mcpServer.ID, "")
			if err != nil {
				return denied(fmt.Errorf("private identity auth: %w", err))
			}

			authCtx, ok := contextvalues.GetAuthContext(ctx)
			if !ok || authCtx == nil || projectWithOrganization.ID != authCtx.ActiveOrganizationID {
				return denied(oops.C(oops.CodeUnauthorized))
			}
			if err := requireCredentialProject(ctx, projectWithOrganization.ProjectID, "MCP server"); err != nil {
				return denied(err)
			}
			ctx = setProxyBackendProjectContext(ctx, authCtx, projectWithOrganization.ProjectID, projectWithOrganization.ProjectSlug)
		}
	case mcpservers.VisibilityPublic:
		// Public, no OAuth: optionally probe Speakeasy identity if the
		// caller supplied an Authorization or Gram-Chat-Session
		// token so authenticated callers carry the right context
		// downstream. Nothing meaningful to forward upstream.
		if !issuerGated {
			ctx, err = s.TryPublicIdentityAuth(ctx, r, false, mcpServer.ID)
			if err != nil {
				return denied(fmt.Errorf("public identity auth: %w", err))
			}
			if err := s.refuseForeignCaller(ctx, organizationID); err != nil {
				return denied(err)
			}
			if err := requireCredentialProject(ctx, projectWithOrganization.ProjectID, "MCP server"); err != nil {
				return denied(err)
			}
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			if ok && authCtx != nil && authCtx.ProjectID == nil && projectWithOrganization.ID == authCtx.ActiveOrganizationID {
				ctx = setProxyBackendProjectContext(ctx, authCtx, projectWithOrganization.ProjectID, projectWithOrganization.ProjectSlug)
			}
		}
	default:
		return nil, "", oops.E(oops.CodeUnexpected, nil, "unrecognized mcp server visibility %q", mcpServer.Visibility).LogError(ctx, logger)
	}

	ctx = withMandatoryAdmission(ctx)
	authorized, err := s.authorizeProxyBackendAccess(ctx, logger, mandatorySurfaceProxiedConnect, organizationID, endpoint.ProjectID, mcpServer)
	if err != nil {
		if mcpaccess.IsServerPermissionDenied(err) {
			s.recordRequestOutcome(ctx, mcpconnectionattempts.ServerScope(organizationID, endpoint.ProjectID, mcpServer.ID, requestApp(ctx, s.aiCatalog.SnapshotFor(ctx))), mcpconnectionattempts.CodeNoServerAccess, r, callerSubject(ctx, organizationID), s.reportedClient(ctx, r, endpoint.ProjectID, mcpServerClientInfoScope(mcpServer)))
		}
		return nil, "", err
	}
	ctx = authorized

	accountType, _ := orgaccount.ResolveTier(ctx, logger, s.billingRepository, projectWithOrganization.ID, billing.Tier(projectWithOrganization.GramAccountType))
	ctx = remotemcp.WithServerContext(ctx, remotemcp.ServerContext{
		OrganizationID:   projectWithOrganization.ID,
		OrganizationSlug: projectWithOrganization.Slug,
		ProjectID:        projectWithOrganization.ProjectID,
		ProjectSlug:      projectWithOrganization.ProjectSlug,
		AccountType:      string(accountType),
	})
	return ctx, projectWithOrganization.ID, nil
}

// authorizeProxyBackendAccess runs the visibility-scoped RBAC gate for a
// proxied MCP backend after identity/AuthContext setup, shared by the
// runtime dispatch path and consent-time tool enumeration.
//
// For private servers it prepares RBAC grants for both the issuer-gated and
// non-issuer-gated paths: the proxy attaches the private-visibility
// mcp:connect interceptors (tools/list filter, tools/call authz) regardless
// of how the caller authenticated, and for RBAC-enforced callers those run
// Decide / Require, which fail with ErrMissingGrants unless grants are
// in context. Issuer-gated callers were authenticated by ApplyIssuerGate,
// which stamps the principal but does not load grants, so without this they
// hit that failure (AGE-2672). PrepareContext runs after identity auth has
// stamped the auth context. Principal credentials repeat live admission even
// when grants are already loaded or organization RBAC is disabled.
//
// Public servers bypass server-level RBAC by design; unknown visibility
// fails closed.
func (s *Service) authorizeProxyBackendAccess(
	ctx context.Context,
	logger *slog.Logger,
	surface string,
	organizationID string,
	projectID uuid.UUID,
	mcpServer *mcpserversrepo.McpServer,
) (context.Context, error) {
	// mcp:connect covers non-tool proxy methods; tool interceptors still enforce per-tool scopes.
	connect := authz.MCPServer(authz.MCPServerIDOf(mcpServer.ID), authz.ProjectIDOf(projectID)).Connect()
	prepared, err := s.prepareProxyBackendAccess(ctx, logger, mcpServer.Visibility)
	if err != nil {
		s.newMandatoryShadow(ctx, organizationID).shadowRequireServer(ctx, surface, err, mandatoryVisibility(mcpServer.Visibility == mcpservers.VisibilityPublic), connect)
		return nil, err
	}
	refusal, err := s.memberConnectDecision(prepared, s.newMandatoryShadow(prepared, organizationID), surface, mcpServer.Visibility, connect)
	if err != nil {
		return nil, fmt.Errorf("authorize MCP server access: %w", err)
	}
	if refusal != nil {
		serverName := ""
		if mcpServer.Name.Valid {
			serverName = mcpServer.Name.String
		}
		return nil, fmt.Errorf("authorize MCP server access: %w", mcpaccess.ServerPermissionDenied(refusal, s.requestAccessURL(prepared, mcpServer.ID.String(), serverName)))
	}
	return prepared, nil
}

// prepareProxyBackendAccess loads grants for a private backend, which the
// connect check needs. A public backend needs none, and an unknown visibility
// fails closed.
func (s *Service) prepareProxyBackendAccess(ctx context.Context, logger *slog.Logger, visibility string) (context.Context, error) {
	switch visibility {
	case mcpservers.VisibilityPrivate:
		prepared, err := s.authz.PrepareContext(ctx)
		if err == nil {
			return prepared, nil
		}
		var shareable *oops.ShareableError
		if errors.As(err, &shareable) && shareable.Code != oops.CodeUnexpected {
			return nil, fmt.Errorf("principal credential admission: %w", err)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "load access grants").LogError(ctx, logger)
	case mcpservers.VisibilityPublic:
		return ctx, nil
	default:
		return nil, oops.E(oops.CodeUnexpected, nil, "unrecognized mcp server visibility %q", visibility).LogError(ctx, logger)
	}
}

func setProxyBackendProjectContext(ctx context.Context, authCtx *contextvalues.AuthContext, projectID uuid.UUID, projectSlug string) context.Context {
	projectAuth := *authCtx
	if projectAuth.ProjectID == nil {
		id := projectID
		projectAuth.ProjectID = &id
	}
	if projectAuth.ProjectSlug == nil || *projectAuth.ProjectSlug == "" {
		slug := projectSlug
		projectAuth.ProjectSlug = &slug
	}
	return contextvalues.SetAuthContext(ctx, &projectAuth)
}

// BuildResolvedMcpEndpointForMetaServer materialises a ResolvedMcpEndpoint
// from a resolved (mcp_endpoint, meta_mcp_server) pair and verifies its
// issuer FK is still live. Caller is responsible for first checking
// metaServer.UserSessionIssuerID.Valid. Unlike the generic-server builder no
// project lookup is needed: meta_mcp_servers carries the organization id
// directly.
func (s *Service) BuildResolvedMcpEndpointForMetaServer(
	ctx context.Context,
	logger *slog.Logger,
	mcpEndpoint *mcpendpointsrepo.McpEndpoint,
	metaServer *metamcprepo.MetaMcpServer,
	mcpRouteBase mcproute.Base,
) (*ResolvedMcpEndpoint, error) {
	resolved := NewResolvedMcpEndpointFromMetaMcpServer(mcpEndpoint, metaServer, metaServer.OrganizationID, mcpRouteBase)
	if err := s.RequireUserSessionIssuer(ctx, resolved); err != nil {
		return nil, err
	}
	logger.DebugContext(ctx, "resolved meta mcp endpoint", attr.SlogMetaMcpServerID(metaServer.ID.String()))
	return resolved, nil
}
