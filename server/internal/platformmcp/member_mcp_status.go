package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/authz"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/netingress"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	tunneledmcprepo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	MCPConnectionStateActive                  = "active"
	MCPConnectionStateNotConnected            = "not_connected"
	MCPConnectionStateReauthorizationRequired = "reauthorization_required"
	MCPConnectionStateSetupRequired           = "setup_required"
	MCPConnectionStateNotApplicable           = "not_applicable"

	// MCPConnectionReasonPermissionRequired marks a member who lacks
	// mcp:connect on the server, so no sign-in can make it usable.
	MCPConnectionReasonPermissionRequired = "permission_required"

	// MCPConnectionReasonIdentityChaining marks an active connection served by
	// a usable identity chaining credential rather than an interactive one.
	MCPConnectionReasonIdentityChaining = "identity_chaining"
)

var ErrMemberMCPStatusTargetNotFound = errors.New("member MCP status target not found")

type MemberMCPConnectionReader interface {
	ListClients(ctx context.Context, projectID uuid.UUID, organizationID string, userSessionIssuerID uuid.UUID) ([]remotesessions.Client, error)
	RemoteSessionStatuses(ctx context.Context, subject urn.SessionSubject, projectID uuid.UUID, organizationID string, userSessionIssuerID uuid.UUID) (map[uuid.UUID]remotesessions.RemoteSessionState, error)
	ListAuthClientRegistrations(ctx context.Context, projectID uuid.UUID, organizationID string, ids []uuid.UUID) ([]remotesessions.Client, error)
	HostedRegistrationNeedsReconnect(context.Context, remotesessions.AuthClientTokenRequest) (remotesessions.Reconnect, error)
	AuthClientRemoteSessionStatuses(ctx context.Context, subject urn.SessionSubject, projectID uuid.UUID, organizationID string, clientIDs []uuid.UUID) (map[uuid.UUID]remotesessions.RemoteSessionState, error)
}

type GetMyMCPStatusInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	MCPID     string `json:"mcp_id" jsonschema:"exact configured MCP server ID"`
}

type GetMyMCPAccessOutput struct {
	ProjectID        string `json:"project_id"`
	MCPID            string `json:"mcp_id"`
	MCPName          string `json:"mcp_name"`
	CanRead          bool   `json:"can_read"`
	CanConnect       bool   `json:"can_connect"`
	RequiredScope    string `json:"required_scope,omitempty"`
	RequestAccessURL string `json:"request_access_url,omitempty"`
	NextAction       string `json:"next_action"`
}

type GetMyMCPConnectionStatusOutput struct {
	ProjectID        string `json:"project_id"`
	MCPID            string `json:"mcp_id"`
	MCPName          string `json:"mcp_name"`
	State            string `json:"state"`
	Reason           string `json:"reason,omitempty"`
	RequiredScope    string `json:"required_scope,omitempty"`
	RequestAccessURL string `json:"request_access_url,omitempty"`
	ConnectionURL    string `json:"connection_url,omitempty"`
	NextAction       string `json:"next_action"`
}

type memberMCPStatusTarget struct {
	projectID    uuid.UUID
	mcpID        uuid.UUID
	name         string
	endpointSlug string
	// networkAccessMode decides whether members connect through the public
	// host or the organization's private network address.
	networkAccessMode   pgtype.Text
	canRead             bool
	canConnect          bool
	userSessionIssuerID uuid.UUID
	// remoteSessionIssuerID is the one provider the server's live client
	// associations name, or uuid.Nil when they name none or several.
	remoteSessionIssuerID uuid.UUID
	remoteMCPServerID     uuid.NullUUID
	tunneledMCPServerID   uuid.NullUUID
	// associatedClients is a proxied server's outbound session clients: its
	// associated ones or, with typed, the registrations its personal and
	// identity-provider auth clients offer. A hosted server has at most one
	// exact placement. nil is reserved for the other legacy targets.
	associatedClients map[uuid.UUID]bool

	// typed reports a proxied server whose organization chooses outbound
	// authentication through typed auth clients, so its status is read as
	// the auth client resolver serves it, without the sign-in link, the
	// server's associations or its derived authorization server.
	typed bool

	// sharedCredential reports that the server offers an auth client every
	// caller shares, which a member uses without connecting anything.
	sharedCredential bool

	// upstreamAuthPending reports outbound credentials no auth client
	// records yet, which an administrator has to finish setting up.
	upstreamAuthPending bool
	hosted              bool
}

// signInRequired reports whether the server authenticates upstream through a
// client the member connects.
func (t memberMCPStatusTarget) signInRequired() bool {
	if t.associatedClients != nil {
		return len(t.associatedClients) > 0
	}
	return t.remoteSessionIssuerID != uuid.Nil
}

func (s *PluginsService) GetMyMCPAccess(ctx context.Context, principal Principal, input GetMyMCPStatusInput) (GetMyMCPAccessOutput, error) {
	target, err := s.memberMCPStatusTarget(ctx, principal, input)
	if err != nil {
		return GetMyMCPAccessOutput{}, err
	}
	output := GetMyMCPAccessOutput{
		ProjectID: target.projectID.String(), MCPID: target.mcpID.String(), MCPName: target.name,
		CanRead: target.canRead, CanConnect: target.canConnect,
		RequiredScope: "", RequestAccessURL: "", NextAction: "connect",
	}
	if !target.canConnect {
		output.RequiredScope = string(authz.ScopeMCPConnect)
		output.RequestAccessURL = s.requestMCPAccessURL(ctx, principal.OrganizationID, target.mcpID.String(), target.name)
		output.NextAction = memberMCPAccessNextAction(output.RequestAccessURL)
	}
	return output, nil
}

func (s *PluginsService) GetMyMCPConnectionStatus(ctx context.Context, principal Principal, input GetMyMCPStatusInput) (GetMyMCPConnectionStatusOutput, error) {
	target, err := s.memberMCPStatusTarget(ctx, principal, input)
	if err != nil {
		return GetMyMCPConnectionStatusOutput{}, err
	}
	return s.memberConnectionStatus(ctx, principal, target)
}

// MemberConnectionStatus reports the member's sign-in state for one MCP server
// from grants the caller already loaded, outside the Platform MCP operation
// budget. The device agent's menu bar reads it for each server in the
// member's plugins.
func (s *PluginsService) MemberConnectionStatus(ctx context.Context, principal Principal, grants []authz.Grant, projectID, mcpID uuid.UUID) (GetMyMCPConnectionStatusOutput, error) {
	if s == nil || s.db == nil || s.now == nil || s.authorization == nil {
		return GetMyMCPConnectionStatusOutput{}, ErrUnavailable
	}
	target, err := s.resolveMemberMCPStatusTarget(ctx, principal, grants, projectID, mcpID)
	if err != nil {
		return GetMyMCPConnectionStatusOutput{}, err
	}
	return s.memberConnectionStatus(ctx, principal, target)
}

func (s *PluginsService) memberConnectionStatus(ctx context.Context, principal Principal, target memberMCPStatusTarget) (GetMyMCPConnectionStatusOutput, error) {
	output := GetMyMCPConnectionStatusOutput{
		ProjectID: target.projectID.String(), MCPID: target.mcpID.String(), MCPName: target.name,
		State: MCPConnectionStateNotConnected, Reason: "", RequiredScope: "", RequestAccessURL: "", ConnectionURL: "", NextAction: "connect",
	}
	if !target.canConnect {
		output.State = MCPConnectionStateNotApplicable
		output.Reason = MCPConnectionReasonPermissionRequired
		output.RequiredScope = string(authz.ScopeMCPConnect)
		output.RequestAccessURL = s.requestMCPAccessURL(ctx, principal.OrganizationID, target.mcpID.String(), target.name)
		output.NextAction = memberMCPAccessNextAction(output.RequestAccessURL)
		return output, nil
	}
	private, err := s.privateMCPAddress(ctx, principal.OrganizationID, target.projectID, target.mcpID, target.networkAccessMode)
	if err != nil {
		return GetMyMCPConnectionStatusOutput{}, err
	}
	switch {
	case private.privateOnly && private.url == "":
		output.State = MCPConnectionStateSetupRequired
		output.Reason = "private_network_address_unavailable"
		output.NextAction = "ask_administrator"
		return output, nil
	case private.privateOnly:
		output.ConnectionURL = private.url
	case target.endpointSlug == "" || s.serverURL == nil:
		output.State = MCPConnectionStateSetupRequired
		output.Reason = "connection_endpoint_unavailable"
		output.NextAction = "ask_administrator"
		return output, nil
	default:
		serverURL, _ := s.memberLinkBases(ctx, principal.OrganizationID)
		output.ConnectionURL = serverURL.JoinPath("mcp", target.endpointSlug).String()
	}
	if (target.typed || target.hosted) && len(target.associatedClients) == 0 {
		switch {
		case target.sharedCredential:
			output.State = MCPConnectionStateNotApplicable
			output.Reason = "upstream_credential_managed"
			output.NextAction = "use_mcp"
			return output, nil
		case target.upstreamAuthPending:
			output.State = MCPConnectionStateSetupRequired
			output.Reason = "upstream_authorization_not_configured"
			output.NextAction = "ask_administrator"
			return output, nil
		}
	}
	if !target.signInRequired() {
		// Identity chaining serves a server only through a client the
		// caller's sign-in chooses, so one without a client needs none.
		output.State = MCPConnectionStateNotApplicable
		output.Reason = "authorization_not_required"
		output.NextAction = "use_mcp"
		return output, nil
	}
	if !target.typed && target.userSessionIssuerID == uuid.Nil {
		output.State = MCPConnectionStateSetupRequired
		output.Reason = "authorization_status_unavailable"
		output.NextAction = "ask_administrator"
		return output, nil
	}
	if s.remoteSessions == nil {
		return GetMyMCPConnectionStatusOutput{}, ErrUnavailable
	}

	// For proxied servers, read offered registrations and member grants
	// without the legacy sign-in link.
	resolver := target.typed || target.hosted
	clients, err := s.memberMCPConnectionClients(ctx, principal, target, resolver)
	if err != nil {
		return GetMyMCPConnectionStatusOutput{}, err
	}
	if resolver && len(clients) > 0 && (len(clients) > 1 || target.sharedCredential) {
		// The member chooses among the server's credentials when connecting;
		// any connection of theirs that is active serves.
		ids := make([]uuid.UUID, 0, len(clients))
		for _, c := range clients {
			ids = append(ids, c.ID)
		}
		statuses, err := s.remoteSessions.AuthClientRemoteSessionStatuses(ctx, urn.NewUserSubject(principal.UserID), target.projectID, principal.OrganizationID, ids)
		if err != nil {
			return GetMyMCPConnectionStatusOutput{}, fmt.Errorf("read MCP authorization status: %w", err)
		}
		for _, status := range statuses {
			if status.Status == remotesessions.RemoteSessionActive && status.ValidationStatus != remotesessions.ValidationOutcomeRejectedByMember && status.ValidationStatus != remotesessions.ValidationOutcomeInactive {
				output.State = MCPConnectionStateActive
				output.NextAction = "use_mcp"
				return output, nil
			}
		}
		// A member whose one earlier connection a Client limit now blocks
		// learns why. A shared credential may still serve them, and the
		// status reader cannot tell which option they use, so the limit is
		// only a diagnostic about the personal connection there: the member
		// keeps the choice. Without a shared credential nothing else serves,
		// so the personal connection needs renewing.
		if reason, ok := memberMCPOnlyGrantLimitReason(statuses, s.now()); ok {
			output.Reason = reason
			if !target.sharedCredential {
				output.State = MCPConnectionStateReauthorizationRequired
				output.NextAction = "reconnect"
			}
			return output, nil
		}
		output.Reason = "choose_on_connect"
		return output, nil
	}
	if len(clients) > 1 {
		output.State = MCPConnectionStateSetupRequired
		output.Reason = "multiple_authorization_clients"
		output.NextAction = "ask_administrator"
		return output, nil
	}
	if len(clients) == 0 && target.sharedCredential {
		// None of the server's registrations is within reach, and the
		// credential every caller shares still serves.
		output.State = MCPConnectionStateNotApplicable
		output.Reason = "upstream_credential_managed"
		output.NextAction = "use_mcp"
		return output, nil
	}
	if len(clients) == 0 {
		output.State = MCPConnectionStateSetupRequired
		output.Reason = "upstream_authorization_not_configured"
		output.NextAction = "ask_administrator"
		return output, nil
	}
	if target.hosted {
		reconnect, err := s.remoteSessions.HostedRegistrationNeedsReconnect(ctx, remotesessions.AuthClientTokenRequest{
			ProjectID: target.projectID, OrganizationID: principal.OrganizationID, UserSessionIssuerID: target.userSessionIssuerID,
			Subject: urn.NewUserSubject(principal.UserID), RegistrationID: clients[0].ID, SkipUnusable: false, Attribution: remotesessions.RefreshAttribution{},
		})
		if err != nil {
			return GetMyMCPConnectionStatusOutput{}, fmt.Errorf("read exact hosted authorization status: %w", err)
		}
		needsReconnect := reconnect.Needed
		if clients[0].CredentialOwner != remotesessions.CredentialOwnerSelf {
			statuses, err := s.remoteSessions.AuthClientRemoteSessionStatuses(ctx, urn.NewUserSubject(principal.UserID), target.projectID, principal.OrganizationID, []uuid.UUID{clients[0].ID})
			if err != nil {
				return GetMyMCPConnectionStatusOutput{}, fmt.Errorf("read hosted grant state: %w", err)
			}
			if status, ok := statuses[clients[0].ID]; ok && status.Resource == "" && (needsReconnect || status.SignInUnreadable) {
				output.State = MCPConnectionStateReauthorizationRequired
				output.Reason = memberMCPReauthorizationReason(status, s.now())
				output.NextAction = "reconnect"
				return output, nil
			}
		}
		if !needsReconnect {
			output.State = MCPConnectionStateActive
			if clients[0].CredentialOwner == remotesessions.CredentialOwnerSelf {
				output.State = MCPConnectionStateNotApplicable
				output.Reason = "upstream_credential_managed"
			}
			output.NextAction = "use_mcp"
		}
		return output, nil
	}
	if clients[0].CredentialOwner == remotesessions.CredentialOwnerSelf {
		// The MCP server presents its own outbound credential for every
		// caller, so the member has nothing to connect.
		output.State = MCPConnectionStateNotApplicable
		output.Reason = "upstream_credential_managed"
		output.NextAction = "use_mcp"
		return output, nil
	}
	clientID := clients[0].ID
	subject := urn.NewUserSubject(principal.UserID)
	var statuses map[uuid.UUID]remotesessions.RemoteSessionState
	if resolver {
		statuses, err = s.remoteSessions.AuthClientRemoteSessionStatuses(ctx, subject, target.projectID, principal.OrganizationID, []uuid.UUID{clientID})
	} else {
		statuses, err = s.remoteSessions.RemoteSessionStatuses(ctx, subject, target.projectID, principal.OrganizationID, target.userSessionIssuerID)
	}
	if err != nil {
		return GetMyMCPConnectionStatusOutput{}, fmt.Errorf("read MCP authorization status: %w", err)
	}
	status, ok := statuses[clientID]
	if ok && status.Status == remotesessions.RemoteSessionActive {
		// The runtime forwards an active interactive token even when validation rejected it, and never chains around it.
		if status.ValidationStatus != remotesessions.ValidationOutcomeRejectedByMember && status.ValidationStatus != remotesessions.ValidationOutcomeInactive {
			output.State = MCPConnectionStateActive
			output.NextAction = "use_mcp"
			return output, nil
		}
		output.State = MCPConnectionStateReauthorizationRequired
		output.Reason = memberMCPReauthorizationReason(status, s.now())
		output.NextAction = "reconnect"
		return output, nil
	}
	if ok {
		output.State = MCPConnectionStateReauthorizationRequired
		output.Reason = memberMCPReauthorizationReason(status, s.now())
		output.NextAction = "reconnect"
	}
	if _, err := s.memberMCPChainedStatus(ctx, principal, target, clients[0], &output); err != nil {
		return GetMyMCPConnectionStatusOutput{}, err
	}
	return output, nil
}

// memberMCPChainedStatus applies identity chaining to output when it serves
// the target's upstream: active on a usable chained credential, otherwise the
// first call through the server obtains access and Connect stays a fallback.
func (s *PluginsService) memberMCPChainedStatus(ctx context.Context, principal Principal, target memberMCPStatusTarget, chosen remotesessions.Client, output *GetMyMCPConnectionStatusOutput) (bool, error) {
	served, usable, err := s.memberMCPIdentityChaining(ctx, principal, target, chosen)
	switch {
	case err != nil:
		return false, err
	case usable:
		output.State = MCPConnectionStateActive
		output.Reason = MCPConnectionReasonIdentityChaining
	case served:
		output.Reason = ReadinessEvidenceIdentityChainingConfigured
	default:
		return false, nil
	}
	output.NextAction = "use_mcp"
	return true, nil
}

func (s *PluginsService) memberMCPStatusTarget(ctx context.Context, principal Principal, input GetMyMCPStatusInput) (memberMCPStatusTarget, error) {
	if !s.valid() || s.authorization == nil {
		return memberMCPStatusTarget{}, ErrUnavailable
	}
	projectID, err := uuid.Parse(strings.TrimSpace(input.ProjectID))
	if err != nil {
		return memberMCPStatusTarget{}, ErrMemberMCPStatusTargetNotFound
	}
	mcpID, err := uuid.Parse(strings.TrimSpace(input.MCPID))
	if err != nil {
		return memberMCPStatusTarget{}, ErrMemberMCPStatusTargetNotFound
	}
	if err := s.budget.Allow(ctx, principal); err != nil {
		return memberMCPStatusTarget{}, err
	}
	grants, ok := authz.GrantsFromContext(ctx)
	if !ok {
		return memberMCPStatusTarget{}, ErrUnavailable
	}
	return s.resolveMemberMCPStatusTarget(ctx, principal, grants, projectID, mcpID)
}

func (s *PluginsService) resolveMemberMCPStatusTarget(ctx context.Context, principal Principal, grants []authz.Grant, projectID, mcpID uuid.UUID) (memberMCPStatusTarget, error) {
	row, err := platformrepo.New(s.db).GetPlatformMCPInstallTarget(ctx, platformrepo.GetPlatformMCPInstallTargetParams{
		OrganizationID: principal.OrganizationID, McpServerID: mcpID, ProjectID: projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return memberMCPStatusTarget{}, ErrMemberMCPStatusTargetNotFound
	}
	if err != nil {
		return memberMCPStatusTarget{}, fmt.Errorf("get member MCP status target: %w", err)
	}
	canRead, err := authz.GrantsAuthorize(grants, authz.MCPServer(authz.MCPServerIDOf(mcpID), authz.ProjectIDOf(projectID)).Read())
	if err != nil {
		return memberMCPStatusTarget{}, fmt.Errorf("evaluate MCP read access: %w", err)
	}
	canConnect, err := authz.GrantsAuthorize(grants, authz.MCPServer(authz.MCPServerIDOf(mcpID), authz.ProjectIDOf(projectID)).Connect())
	if err != nil {
		return memberMCPStatusTarget{}, fmt.Errorf("evaluate MCP connection access: %w", err)
	}
	if !canRead && !canConnect {
		return memberMCPStatusTarget{}, ErrMemberMCPStatusTargetNotFound
	}
	server, err := mcpserversrepo.New(s.db).GetMCPServerByLiveProjectForOrganization(ctx, mcpserversrepo.GetMCPServerByLiveProjectForOrganizationParams{
		OrganizationID: principal.OrganizationID, ID: mcpID, ProjectID: projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return memberMCPStatusTarget{}, ErrMemberMCPStatusTargetNotFound
	}
	if err != nil {
		return memberMCPStatusTarget{}, fmt.Errorf("load member MCP authorization target: %w", err)
	}

	target := memberMCPStatusTarget{
		projectID: projectID, mcpID: mcpID, name: "", endpointSlug: row.EndpointSlug,
		networkAccessMode: server.NetworkAccessMode,
		canRead:           canRead, canConnect: canConnect,
		userSessionIssuerID:   server.UserSessionIssuerID.UUID,
		remoteSessionIssuerID: uuid.Nil,
		remoteMCPServerID:     server.RemoteMcpServerID,
		tunneledMCPServerID:   server.TunneledMcpServerID,
		associatedClients:     nil,
		typed:                 server.RemoteMcpServerID.Valid || server.TunneledMcpServerID.Valid,
		sharedCredential:      false,
		upstreamAuthPending:   false,
		hosted:                server.ToolsetID.Valid,
	}
	if target.hosted {
		rows, err := upstreamclientsrepo.New(s.db).ListHostedUpstreamAssignments(ctx, upstreamclientsrepo.ListHostedUpstreamAssignmentsParams{OrganizationID: principal.OrganizationID, ServerIds: []uuid.UUID{server.ID}})
		if err != nil {
			return memberMCPStatusTarget{}, fmt.Errorf("list hosted MCP registration placements: %w", err)
		}
		target.associatedClients = make(map[uuid.UUID]bool, 1)
		switch {
		case len(rows) != 1:
			target.upstreamAuthPending = true
		case rows[0].RegistrationID.Valid && server.UserSessionIssuerID.Valid:
			target.associatedClients[rows[0].RegistrationID.UUID] = true
		case rows[0].RegistrationID.Valid:
			target.upstreamAuthPending = true
		default:
			required := rows[0].RequiresUpstreamAuth
			target.upstreamAuthPending = required.Bool || (!required.Valid && server.UserSessionIssuerID.Valid)
		}
	} else if target.typed {
		offered, err := upstreamclientsrepo.New(s.db).ListServerConsentAuthClients(ctx, upstreamclientsrepo.ListServerConsentAuthClientsParams{
			OrganizationID: principal.OrganizationID,
			McpServerIds:   []uuid.UUID{server.ID},
		})
		if err != nil {
			return memberMCPStatusTarget{}, fmt.Errorf("list server auth clients: %w", err)
		}
		target.associatedClients = make(map[uuid.UUID]bool, len(offered))
		for _, client := range offered {
			target.upstreamAuthPending = target.upstreamAuthPending || client.UpstreamAuthPending
			switch {
			case !client.AuthClientID.Valid:
			case client.ClientType.String == authz.AuthClientTypeRemoteSession || client.ClientType.String == authz.AuthClientTypeEMA:
				if client.RemoteSessionClientID.Valid {
					target.associatedClients[client.RemoteSessionClientID.UUID] = true
				}
			case authz.IsAgentKeyAuthClientType(client.ClientType.String):
				target.sharedCredential = true
			}
		}
	} else {
		providerIDs, err := mcpserversrepo.New(s.db).ListMCPServerAssociationProviders(ctx, mcpserversrepo.ListMCPServerAssociationProvidersParams{
			ID: server.ID, ProjectID: projectID,
		})
		if err != nil {
			return memberMCPStatusTarget{}, fmt.Errorf("list member MCP association providers: %w", err)
		}
		upstreamIssuer := remotesessions.AssociationIssuerFromProviders(providerIDs).Provider
		target.remoteSessionIssuerID = upstreamIssuer.UUID
	}
	name := row.Name.String
	if name == "" {
		name = row.Slug.String
	}
	if name == "" {
		name = mcpID.String()
	}
	target.name = name
	return target, nil
}

// memberMCPIdentityChaining reports whether identity chaining is configured
// to serve the target's upstream for the caller, and whether a stored chained
// credential is usable now. It resolves the upstream as the MCP runtime does
// and never acquires a token, through the one client the caller's sign-in
// chooses for it.
func (s *PluginsService) memberMCPIdentityChaining(ctx context.Context, principal Principal, target memberMCPStatusTarget, chosen remotesessions.Client) (bool, bool, error) {
	if s.identityChaining == nil {
		return false, false, nil
	}
	var upstream string
	tunneled := false
	switch {
	case target.remoteMCPServerID.Valid:
		remote, err := remotemcprepo.New(s.db).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{ID: target.remoteMCPServerID.UUID, ProjectID: target.projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, nil
		}
		if err != nil {
			return false, false, fmt.Errorf("load member MCP remote upstream: %w", err)
		}
		upstream = remote.Url
	case target.tunneledMCPServerID.Valid:
		server, err := tunneledmcprepo.New(s.db).GetServerByID(ctx, tunneledmcprepo.GetServerByIDParams{ID: target.tunneledMCPServerID.UUID, ProjectID: target.projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, nil
		}
		if err != nil {
			return false, false, fmt.Errorf("load member MCP tunneled upstream: %w", err)
		}
		upstream = server.ResourceIdentifier.String
		tunneled = true
	default:
		return false, false, nil
	}
	tunnelIssuer := uuid.NullUUID{UUID: target.remoteSessionIssuerID, Valid: target.remoteSessionIssuerID != uuid.Nil}
	if tunneled {
		// A tunneled upstream routes, and chains, by the chosen client's own
		// issuer.
		tunnelIssuer = uuid.NullUUID{UUID: chosen.RemoteSessionIssuerID, Valid: true}
	}
	req, ok := identitychaining.NewRequest(principal.OrganizationID, target.projectID, target.userSessionIssuerID, principal.UserID, upstream, tunneled, tunnelIssuer)
	if !ok {
		return false, false, nil
	}
	req.RemoteSessionClientID = uuid.NullUUID{UUID: chosen.ID, Valid: true}
	if _, served := s.identityChaining.Serves(ctx, req); !served {
		return false, false, nil
	}
	return true, s.identityChaining.HasUsableCredential(ctx, req), nil
}

func memberMCPAccessNextAction(requestAccessURL string) string {
	if requestAccessURL == "" {
		return "ask_administrator"
	}
	return "request_access"
}

// memberMCPConnectionClients returns the clients that can serve the target:
// those linked to its sign-in or, for the auth client resolver, the reachable
// registrations its auth clients offer.
func (s *PluginsService) memberMCPConnectionClients(ctx context.Context, principal Principal, target memberMCPStatusTarget, resolver bool) ([]remotesessions.Client, error) {
	if resolver {
		ids := make([]uuid.UUID, 0, len(target.associatedClients))
		for id := range target.associatedClients {
			ids = append(ids, id)
		}
		clients, err := s.remoteSessions.ListAuthClientRegistrations(ctx, target.projectID, principal.OrganizationID, ids)
		if err != nil {
			return nil, fmt.Errorf("list MCP auth client registrations: %w", err)
		}
		return clients, nil
	}
	clients, err := s.remoteSessions.ListClients(ctx, target.projectID, principal.OrganizationID, target.userSessionIssuerID)
	if err != nil {
		return nil, fmt.Errorf("list MCP authorization clients: %w", err)
	}
	return matchTargetClients(clients, target), nil
}

func matchTargetClients(clients []remotesessions.Client, target memberMCPStatusTarget) []remotesessions.Client {
	matched := make([]remotesessions.Client, 0, 1)
	for _, client := range clients {
		if target.associatedClients != nil && target.associatedClients[client.ID] ||
			target.associatedClients == nil && client.RemoteSessionIssuerID == target.remoteSessionIssuerID {
			matched = append(matched, client)
		}
	}
	return matched
}

// serverAssociatedClients returns the live clients associated with a proxied
// server; nil for a hosted server, which matches clients by its
// associations' one provider.
// memberMCPOnlyGrantLimitReason reports the limit reason when the member has
// exactly one earlier connection among a server's Clients and a Client's
// connection limit is what currently blocks it.
func memberMCPOnlyGrantLimitReason(statuses map[uuid.UUID]remotesessions.RemoteSessionState, now time.Time) (string, bool) {
	if len(statuses) != 1 {
		return "", false
	}
	for _, status := range statuses {
		if status.Status == remotesessions.RemoteSessionActive {
			return "", false
		}
		switch reason := memberMCPReauthorizationReason(status, now); reason {
		case memberMCPReasonConnectionMaximum, memberMCPReasonConnectionInactivity:
			return reason, true
		}
	}
	return "", false
}

const (
	memberMCPReasonConnectionMaximum    = "connection_maximum_reached"
	memberMCPReasonConnectionInactivity = "connection_inactivity_timeout"
)

func memberMCPReauthorizationReason(status remotesessions.RemoteSessionState, now time.Time) string {
	if status.AuthorizationExpiresAt != nil && !now.Before(*status.AuthorizationExpiresAt) {
		return "authorization_expired"
	}
	// A Client's connection limit that currently blocks the connection is
	// named rather than reported as a token lifetime. It is the current
	// blocker, not necessarily what first stopped the connection.
	switch status.ExpiredBecause {
	case remotesessions.ExpiryMaximumDuration:
		return memberMCPReasonConnectionMaximum
	case remotesessions.ExpiryInactivityLimit:
		return memberMCPReasonConnectionInactivity
	case remotesessions.ExpiryNone, remotesessions.ExpirySignInUnreadable, remotesessions.ExpiryAuthorizationEnded,
		remotesessions.ExpiryRefreshExpired, remotesessions.ExpiryRegistrationRejected, remotesessions.ExpiryNoRefreshToken:
	}
	if status.RefreshExpiresAt != nil && !now.Before(*status.RefreshExpiresAt) {
		return "refresh_expired"
	}
	if status.ValidationStatus == remotesessions.ValidationOutcomeRejectedByMember || status.ValidationStatus == remotesessions.ValidationOutcomeInactive {
		return "authorization_rejected"
	}
	if status.SignInUnreadable {
		return "sign_in_unreadable"
	}
	return "access_expired"
}

// privateMCPAddress is where members reach a server the public host refuses:
// the organization's private network ingress host and the server's endpoint
// in the namespace that ingress serves. url is "" when there is none, and an
// unreadable mode fails closed as private-only.
type privateMCPAddress struct {
	privateOnly  bool
	endpointSlug string
	url          string
}

func (s *PluginsService) privateMCPAddress(ctx context.Context, organizationID string, projectID, mcpID uuid.UUID, storedMode pgtype.Text) (privateMCPAddress, error) {
	mode, err := networkaccess.Effective(storedMode)
	if err == nil && mode.Allows(networkaccess.SurfacePublic) {
		return privateMCPAddress{privateOnly: false, endpointSlug: "", url: ""}, nil
	}
	address := privateMCPAddress{privateOnly: true, endpointSlug: "", url: ""}
	if err != nil {
		return address, nil
	}
	rows, err := platformrepo.New(s.db).ListPlatformMCPPrivateConnectAddresses(ctx, platformrepo.ListPlatformMCPPrivateConnectAddressesParams{
		OrganizationID: organizationID, McpServerID: mcpID, ProjectID: projectID,
	})
	if err != nil {
		return privateMCPAddress{}, fmt.Errorf("list private MCP addresses: %w", err)
	}
	for _, row := range rows {
		// The private listener reserves some paths that are valid slugs.
		runtime := "/mcp/" + row.Slug
		if !netingress.IsPrivateRoute(http.MethodGet, runtime) || !netingress.IsPrivateRoute(http.MethodGet, runtime+"/connect/first-party") {
			continue
		}
		base, err := requestorigin.HTTPSBaseURL(row.DnsName)
		if err != nil {
			return address, nil
		}
		link, err := url.JoinPath(base, "mcp", row.Slug)
		if err != nil {
			continue
		}
		address.endpointSlug = row.Slug
		address.url = link
		return address, nil
	}
	return address, nil
}
