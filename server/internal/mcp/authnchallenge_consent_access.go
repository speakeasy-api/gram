package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
)

// consentAccess is what the person's own mcp:connect allows on a private
// server's connect page and on its approval.
type consentAccess int

const (
	// consentAccessOpen: the person may connect, the server is public, the
	// page is a stored gateway's connect-only page, or the check could not run.
	consentAccessOpen consentAccess = iota
	// consentAccessAgentOnly: the person may not connect, but may approve
	// for an agent that can.
	consentAccessAgentOnly
	// consentAccessRefused: the person may not connect and has no agent to
	// approve for.
	consentAccessRefused
	// consentAccessBlocked: staff blocked the person from the platform.
	consentAccessBlocked
	// consentAccessUnknown: the person's own check could not run. The page
	// renders as before; approving for themselves waits for a retry.
	consentAccessUnknown
	// consentAccessAgentsUnknown: the person may not connect, and whether an
	// agent they may approve for can is unknown because the lookup failed.
	// The page renders as before; the person still can't approve for
	// themselves.
	consentAccessAgentsUnknown
)

// consentAccessDecision is one decision of the person's access, shared by the
// connect page and its approval so they cannot drift.
type consentAccessDecision struct {
	access consentAccess

	// agents are the eligible agents, when agentsLoaded.
	agents []consentAgentOption

	// agentsLoaded reports agents were looked up without error.
	agentsLoaded bool

	// requestAccessURL links to asking for mcp:connect on the server.
	requestAccessURL string

	// requireConnect checks the person's mcp:connect again and records a
	// refusal for the admin to review; nil when there is nothing to refuse.
	requireConnect func() error

	// members are a gateway's members this decision resolved, for the page to reuse.
	members []metaMember
}

// openConsentAccess is a person the page doesn't refuse.
var openConsentAccess = consentAccessDecision{access: consentAccessOpen, agents: nil, agentsLoaded: false, requestAccessURL: "", requireConnect: nil, members: nil}

// decideConsentAccess decides mcp:connect for the person on a private
// server's own connect page, as serving the server decides it. It records no
// authorization challenge; refuse does that for a refusal the person sees.
// approves is a page or request that can approve; a stored gateway's page
// that approves nothing is left to its members.
func (s *Service) decideConsentAccess(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, approves bool) consentAccessDecision {
	open := openConsentAccess
	// Nothing to decide here: no authorization, a public server, a stored
	// gateway's page that approves nothing (its members decide; an older token
	// may still use them), an endpoint that names no single server (a shared
	// authorization server, decided by each server it serves), or no person.
	if s.authz == nil || endpoint.IsPublic || (endpoint.isGateway() && !endpoint.IsOrganizationGateway() && !approves) || endpoint.connectResourceID() == uuid.Nil ||
		state.Subject == nil || state.Subject.Kind == urn.SessionSubjectKindAnonymous {
		return open
	}
	authzCtx, err := s.contextForSessionSubject(ctx, endpoint, *state.Subject, consentSessionIDPrefix+state.ID, state.ClientID)
	if errors.Is(err, userblock.ErrBlocked) {
		open.access = consentAccessBlocked
		return open
	}
	// A gateway has no connection of its own: a person connects to its
	// servers. They may approve when they reach at least one of them, and the
	// servers they can't reach are left out, as serving the gateway does.
	if err == nil && endpoint.isGateway() {
		return s.decideGatewayMemberAccess(ctx, logger, endpoint, authzCtx)
	}
	if err == nil {
		authzCtx, err = s.authz.PrepareContext(authzCtx)
	}
	if err != nil {
		logger.WarnContext(ctx, "consent access check unavailable", attr.SlogError(err))
		open.access = consentAccessUnknown
		return open
	}
	resourceID := endpoint.connectResourceID()
	connect := authz.MCPServer(authz.MCPServerIDOf(resourceID), authz.ProjectIDOf(endpoint.ProjectID)).Connect()
	decision, err := s.authz.Decide(authz.WithoutChallenges(authzCtx), connect)
	if err != nil {
		logger.WarnContext(ctx, "consent access check unavailable", attr.SlogError(err))
		open.access = consentAccessUnknown
		return open
	}
	if decision.AllAllowed {
		return open
	}
	refused := consentAccessDecision{access: consentAccessRefused, agents: nil, agentsLoaded: false, requestAccessURL: s.requestAccessURL(authzCtx, resourceID.String(), consentServerName(endpoint)), requireConnect: func() error { return s.authz.Require(authzCtx, connect) }, members: nil}
	if state.FirstParty || state.AuthorizerUserID == "" {
		return refused
	}
	lookup := s.eligibleConsentAgents
	if s.consentAgentLookup != nil {
		lookup = s.consentAgentLookup
	}
	agents, err := lookup(ctx, state, endpoint)
	refused.access = accessWithAgents(agents, err)
	switch refused.access {
	case consentAccessAgentsUnknown:
		logger.WarnContext(ctx, "consent agent eligibility unavailable", attr.SlogError(err))
	case consentAccessAgentOnly:
		refused.agents, refused.agentsLoaded = agents, true
	case consentAccessOpen, consentAccessRefused, consentAccessBlocked, consentAccessUnknown:
	}
	return refused
}

// decideGatewayMemberAccess refuses a person a gateway only when it lists
// servers and they may connect to none. A gateway has no grant of its own,
// stored or derived: losing one server leaves the others reachable.
func (s *Service) decideGatewayMemberAccess(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, authzCtx context.Context) consentAccessDecision {
	decision := openConsentAccess
	reach, err := s.consentGatewayReach(authzCtx, logger, endpoint)
	if err != nil {
		logger.WarnContext(ctx, "consent access check unavailable", attr.SlogError(err))
		decision.access = consentAccessUnknown
		return decision
	}
	if !reach.refusesPerson() {
		decision.members = reach.reachable
		return decision
	}
	decision.access = consentAccessRefused
	if auth, ok := contextvalues.GetAuthContext(authzCtx); ok && auth != nil {
		decision.requestAccessURL = mcpaccess.AuthorizationChallengesURL(s.platformBaseURL(authzCtx), auth.OrganizationSlug)
		if !endpoint.IsOrganizationGateway() {
			// Ask for the grant that would admit the person, under the
			// gateway's name: never Connect on the gateway itself, which
			// admits nobody, and never an empty resource, which requests
			// every server.
			decision.requestAccessURL = mcpaccess.RequestAccessURL(s.platformBaseURL(authzCtx), auth.OrganizationSlug, mcpaccess.RequestAccessURLParams{
				Scope:        string(authz.ScopeMCPConnect),
				ResourceID:   reach.firstRefused().connectResourceID().String(),
				ResourceName: consentServerName(endpoint),
			})
		}
	}
	decision.requireConnect = func() error {
		return oops.E(oops.CodeForbidden, authz.ErrDenied, "subject cannot access any gateway members")
	}
	return decision
}

// gatewayReach is which of a gateway's servers one person may connect to.
type gatewayReach struct {
	reachable []metaMember
	refused   []metaMember
}

// refusesPerson reports a gateway that lists servers the person may connect
// to none of. A gateway that lists none refuses nobody here.
func (r gatewayReach) refusesPerson() bool {
	return len(r.reachable) == 0 && len(r.refused) > 0
}

// firstRefused is the refused server the gateway lists first. Call it only
// when refused is not empty.
func (r gatewayReach) firstRefused() metaMember {
	return slices.MinFunc(r.refused, func(a, b metaMember) int { return cmp.Compare(a.sortOrder, b.sortOrder) })
}

// consentGatewayReach resolves which of the gateway's servers the person
// signing in may connect to. Listing them names none, so it records no
// challenge.
func (s *Service) consentGatewayReach(authzCtx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint) (gatewayReach, error) {
	memberCtx := withMandatoryAdmission(context.WithValue(authz.WithoutChallenges(authzCtx), hostedConsentPresentationKey{}, true))
	memberCtx, members, refused, err := s.resolveEndpointMemberSnapshot(memberCtx, logger, mandatorySurfaceConsent, endpoint)
	if err != nil {
		return gatewayReach{}, err
	}
	reach := gatewayReach{reachable: members, refused: refused}
	if endpoint.gatewayKind().derived() {
		// A derived gateway's snapshot already checks the toolset behind a
		// hosted server.
		return reach, nil
	}
	// A stored gateway's snapshot admits a hosted server on the server's own
	// visibility. Check the toolset behind it too, so a server whose private
	// toolset the person may not connect to neither admits them nor lists.
	shadow := s.newMandatoryShadow(memberCtx, endpoint.OrganizationID)
	reach.reachable = make([]metaMember, 0, len(members))
	for _, member := range members {
		admitted, err := s.hostedToolsetAdmits(memberCtx, shadow, member)
		if err != nil {
			return gatewayReach{}, err
		}
		if admitted {
			reach.reachable = append(reach.reachable, member)
		} else {
			reach.refused = append(reach.refused, member)
		}
	}
	return reach, nil
}

// hostedToolsetAdmits reports whether the caller may connect to the toolset
// behind a hosted member. Any other member, and a hosted one whose toolset
// is not served, has no toolset to refuse it.
func (s *Service) hostedToolsetAdmits(ctx context.Context, shadow *mandatoryShadow, member metaMember) (bool, error) {
	if member.backend != metaMemberBackendHosted {
		return true, nil
	}
	toolset, public, servable, err := s.servableMemberToolset(ctx, member)
	if err != nil || !servable {
		return err == nil, err
	}
	allowed, err := s.memberToolsetConnectAllowed(authz.WithoutChallenges(ctx), shadow, mandatorySurfaceConsent, true, &toolset, public)
	if err != nil {
		return false, fmt.Errorf("check member toolset connect: %w", err)
	}
	return allowed, nil
}

// consentApproves reports a consent page, or a request from one, that can
// approve: an MCP client's page or a catalog review, but not one server's
// page on a gateway.
func consentApproves(state AuthnChallengeState, focus string) bool {
	return (!state.FirstParty || state.CodeReconnect.reviewReady()) && focus == ""
}

// consentFocus is the gateway server a consent page is for, empty for the
// gateway's own page and for other endpoints.
func consentFocus(endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, r *http.Request) string {
	if !endpoint.MetaMcpServerID.Valid {
		return ""
	}
	focus := state.FocusServer
	if state.CodeReconnect.reviewReady() {
		focus = ""
	}
	// A reconnect pins focus to its bound server until catalog review, where
	// the page links each server's own connect page.
	if (state.CodeReconnect == nil || state.CodeReconnect.reviewReady()) && r.URL.Query().Has("server") {
		focus = r.URL.Query().Get("server")
	}
	return focus
}

// accessWithAgents is the access of a person without their own, from the
// eligible-agent lookup. A lookup that failed leaves the agents unknown, not
// the person's own access.
func accessWithAgents(agents []consentAgentOption, err error) consentAccess {
	switch {
	case errors.Is(err, errConsentAgentDenied):
		return consentAccessRefused
	case err != nil:
		return consentAccessAgentsUnknown
	case len(agents) == 0:
		return consentAccessRefused
	}
	return consentAccessAgentOnly
}

// refusal records why the person may not continue and returns the page that
// says so, or nil when they may. Only a refused or blocked person is refused.
//
// selfApproval refuses a person who may approve only for an agent, for an
// approval of their own.
func (d consentAccessDecision) refusal(ctx context.Context, logger *slog.Logger, t *mcpconnectionattempts.Tracker, selfApproval bool) error {
	switch d.access {
	case consentAccessAgentOnly, consentAccessAgentsUnknown:
		// An agent approval checks the agent's eligibility again itself.
		if !selfApproval {
			return nil
		}
	case consentAccessBlocked:
		// Recorded and refused as sign-in refuses a blocked person, so nothing shows the block.
		t.Refuse(ctx, mcpconnectionattempts.CodeSignInProviderError, mcpconnectionattempts.Detail("code_rejected"))
		return oops.E(oops.CodeBadRequest, nil, "failed to exchange IDP code")
	case consentAccessUnknown:
		// The page renders as before; only the person's own approval waits.
		if !selfApproval {
			return nil
		}
		return accessCheckUnavailable(ctx, logger, t, nil)
	case consentAccessRefused:
	case consentAccessOpen:
		return nil
	default:
		return nil
	}
	// Require records the refusal for the admin to review.
	if d.requireConnect == nil {
		return nil
	}
	denied := mcpaccess.ServerPermissionDenied(d.requireConnect(), d.requestAccessURL)
	if denied == nil {
		// Access was granted since the first check.
		return nil
	}
	if !mcpaccess.IsServerPermissionDenied(denied) {
		logger.WarnContext(ctx, "consent access check unavailable", attr.SlogError(denied))
		if !selfApproval {
			return nil
		}
		return accessCheckUnavailable(ctx, logger, t, denied)
	}
	logger.WarnContext(ctx, "consent refused: no access to this server", attr.SlogError(denied))
	t.Refuse(ctx, mcpconnectionattempts.CodeNoServerAccess)
	refusal := oops.WithBrowserReason(denied, oauthui.ReasonNoServerAccess)
	if d.requestAccessURL != "" {
		refusal = oops.WithBrowserRecovery(refusal, &oauthui.RecoveryLink{URL: d.requestAccessURL, Label: "Request access", Fixes: true})
	}
	return fmt.Errorf("authorize consent: %w", refusal)
}

// selfApprovalProblem is what the page says to a person who may approve only
// for an agent.
func (d consentAccessDecision) selfApprovalProblem() *consentApprovalError {
	problem := &consentApprovalError{Message: "You don't have access to this MCP server yourself. You can authorize an agent instead, or ask your IT administrators for access.", ActionURL: d.requestAccessURL, ActionLabel: ""}
	if problem.ActionURL != "" {
		problem.ActionLabel = "Request access"
	}
	return problem
}

// eligibleAgents returns the agents this decision already looked up, or looks
// them up.
func (d consentAccessDecision) eligibleAgents(lookup func() ([]consentAgentOption, error)) ([]consentAgentOption, error) {
	if d.agentsLoaded {
		return d.agents, nil
	}
	return lookup()
}

// consentServerName is the server's or gateway's name as the dashboard shows it,
// or the endpoint's slug when it has none. An organization or project gateway's
// name is its organization's or project's, so it keeps its slug.
func consentServerName(endpoint *ResolvedMcpEndpoint) string {
	if name := endpoint.serverDisplayName; name != "" && !endpoint.IsOrganizationGateway() {
		return name
	}
	return endpoint.Slug
}

// accessCheckUnavailable answers an approval of the person's own while their
// access can't be checked: try again, with nothing consumed or stored.
func accessCheckUnavailable(ctx context.Context, logger *slog.Logger, t *mcpconnectionattempts.Tracker, cause error) error {
	t.Refuse(ctx, mcpconnectionattempts.CodeAuthCheckUnavailable, mcpconnectionattempts.Detail("server_access"))
	return fmt.Errorf("authorize consent: %w", oops.WithBrowserReason(oops.E(oops.CodeUnavailable, cause, "Speakeasy couldn't check your access. Try again in a moment.").LogWarn(ctx, logger), oauthui.ReasonUnavailable))
}
