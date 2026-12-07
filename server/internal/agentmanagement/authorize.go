package agentmanagement

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/agents"
	"github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

// OwnerPredicate names one of the intrinsic, nondelegable owner capabilities.
type OwnerPredicate string

const (
	OwnedAgentRead      OwnerPredicate = "owned_agent_read"
	OwnedAgentSetup     OwnerPredicate = "owned_agent_setup"
	OwnedAgentAuthorize OwnerPredicate = "owned_agent_authorize"
	OwnedAgentTransfer  OwnerPredicate = "owned_agent_transfer"
)

// HumanContext is identity proven by an ordinary, nonsupport Speakeasy session or
// scoped OAuth consent and an active organization membership.
type HumanContext struct {
	Auth   *contextvalues.AuthContext
	grants []authz.Grant
	// A permitted RBAC scope override only narrows agent management checks:
	// they must pass both grants and overrideGrants. Delegation containment
	// and LiveGrants always use the live grants, so an override never widens.
	overridden     bool
	overrideGrants []authz.Grant
}

// LiveGrants returns an isolated copy of the caller grants loaded by the
// authorizer from the database, not session-cached grants. Reuse this snapshot
// only within the operation/transaction that obtained the HumanContext.
func (h HumanContext) LiveGrants() []authz.Grant {
	grants := slices.Clone(h.grants)
	for i := range grants {
		grants[i].Selector = maps.Clone(grants[i].Selector)
	}
	return grants
}

// AgentPermissions reports the four independent management decisions for a
// selected agent. It is suitable for driving disabled UI states, but mutations
// must always authorize again server-side.
type AgentPermissions struct {
	Read      bool
	Write     bool
	Authorize bool
	Transfer  bool
}

type authorizationEngine interface {
	EvaluateLoadedGrants(context.Context, []authz.Grant, ...authz.Check) error
	GetScopeOverrides(context.Context) ([]authz.RoleGrant, bool)
}

// Authorizer implements the reusable human-only agent management seam.
type Authorizer struct {
	authz authorizationEngine
}

func NewAuthorizer(engine authorizationEngine) *Authorizer {
	return &Authorizer{authz: engine}
}

// RequireHuman rejects credentials that only carry human attribution. Only an
// ordinary validated Speakeasy session with an active membership is accepted.
func (a *Authorizer) RequireHuman(ctx context.Context, dbtx repo.DBTX) (HumanContext, error) {
	return a.requireHumanWithMemberships(ctx, dbtx)
}

// ordinaryHumanAuth validates the session without acquiring any database locks.
func ordinaryHumanAuth(ctx context.Context) (*contextvalues.AuthContext, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || !contextvalues.HasValidatedGramSession(ctx) || authCtx.SessionID == nil || *authCtx.SessionID == "" || authCtx.UserID == "" || authCtx.ActiveOrganizationID == "" {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if authCtx.APIKeyID != "" || authCtx.APIKeyName != "" || len(authCtx.APIKeyScopes) != 0 || authCtx.OrgWidePluginHooksKey {
		return nil, oops.C(oops.CodeForbidden)
	}
	if _, ok := contextvalues.PrincipalCredentialAuthorization(ctx); ok {
		return nil, oops.C(oops.CodeForbidden)
	}
	if _, ok := contextvalues.GetAssistantPrincipal(ctx); ok {
		return nil, oops.C(oops.CodeForbidden)
	}
	if _, ok := contextvalues.GetOAuthClientID(ctx); ok {
		return nil, oops.C(oops.CodeForbidden)
	}
	if _, ok := contextvalues.GetActingSurface(ctx); ok {
		return nil, oops.C(oops.CodeForbidden)
	}
	if contextvalues.IsSupportSession(ctx) || contextvalues.IsLegacyImpersonatedSession(ctx) {
		return nil, oops.C(oops.CodeForbidden)
	}

	return authCtx, nil
}

// requireHumanWithMemberships must be called before acquiring any membership or
// agent lock. Sort the complete membership set first, including the caller, so
// opposing create/transfer/credential operations cannot reverse the lock order.
func (a *Authorizer) requireHumanWithMemberships(ctx context.Context, dbtx repo.DBTX, otherUserIDs ...string) (HumanContext, error) {
	authCtx, err := ordinaryHumanAuth(ctx)
	if err != nil {
		return HumanContext{}, err
	}
	return a.lockHumanMemberships(ctx, dbtx, authCtx, otherUserIDs...)
}

// Both validated dashboard sessions and scoped consent use the same live
// membership locks and grants. Authentication stays at their separate entry points.
func (a *Authorizer) lockHumanMemberships(ctx context.Context, dbtx repo.DBTX, authCtx *contextvalues.AuthContext, otherUserIDs ...string) (HumanContext, error) {
	// The shared demo organization has no membership rows to lock or roles to
	// load. Its sessions hold the read-only DemoScopeGrants that the engine
	// prepares for them, without overrides. Every write entry point calls
	// RequireWritable, so no membership needs pinning here.
	if authCtx.ActiveOrganizationID == constants.DemoOrganizationID {
		return HumanContext{Auth: authCtx, grants: authz.DemoScopeGrants(), overridden: false, overrideGrants: nil}, nil
	}

	userIDs := append([]string{authCtx.UserID}, otherUserIDs...)
	slices.Sort(userIDs)
	for _, userID := range slices.Compact(userIDs) {
		_, err := orgrepo.New(dbtx).LockActiveOrganizationUser(ctx, orgrepo.LockActiveOrganizationUserParams{
			UserID:         conv.ToPGText(userID),
			OrganizationID: authCtx.ActiveOrganizationID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return HumanContext{}, oops.C(oops.CodeForbidden)
		}
		if err != nil {
			return HumanContext{}, fmt.Errorf("lock active organization membership: %w", err)
		}
	}

	principals, err := authz.ResolveUserPrincipals(ctx, dbtx, authCtx.ActiveOrganizationID, authCtx.UserID)
	if err != nil {
		return HumanContext{}, fmt.Errorf("resolve live authorization principals: %w", err)
	}
	grants, err := authz.LoadGrants(ctx, dbtx, authCtx.ActiveOrganizationID, principals)
	if err != nil {
		return HumanContext{}, fmt.Errorf("load live authorization grants: %w", err)
	}

	human := HumanContext{Auth: authCtx, grants: grants, overridden: false, overrideGrants: nil}
	if a.authz != nil {
		if overrides, ok := a.authz.GetScopeOverrides(ctx); ok {
			human.overridden = true
			human.overrideGrants = authz.GrantsFromOverrides(overrides)
		}
	}
	return human, nil
}

func (a *Authorizer) evaluate(ctx context.Context, human HumanContext, check authz.Check) error {
	if err := a.authz.EvaluateLoadedGrants(ctx, human.grants, check); err != nil {
		return fmt.Errorf("evaluate live grants: %w", err)
	}
	if !human.overridden {
		return nil
	}
	if err := a.authz.EvaluateLoadedGrants(ctx, human.overrideGrants, check); err != nil {
		return fmt.Errorf("evaluate scope override: %w", err)
	}
	return nil
}

func (h HumanContext) satisfies(check authz.Check) bool {
	if !authz.GrantsSatisfy(h.grants, check) {
		return false
	}
	return !h.overridden || authz.GrantsSatisfy(h.overrideGrants, check)
}

// RequireCreate authorizes a prospective agent ID and locks the eligible owner
// membership until the insert commits. Self-owned creation is intrinsic; any
// other owner requires agent:write evaluated against the prospective agent.
func (a *Authorizer) RequireCreate(ctx context.Context, dbtx repo.DBTX, agentID uuid.UUID, ownerUserID string) (HumanContext, error) {
	if err := authz.RequireWritable(ctx); err != nil {
		return HumanContext{}, err
	}
	human, err := a.requireHumanWithMemberships(ctx, dbtx, ownerUserID)
	if err != nil {
		return HumanContext{}, err
	}

	if ownerUserID == human.Auth.UserID {
		return human, nil
	}
	if a.authz == nil {
		return HumanContext{}, errors.New("agent authorization engine is unavailable")
	}
	if err := a.evaluate(ctx, human, agentCheck(authz.AgentRef.Write, agentID)); err != nil {
		return HumanContext{}, fmt.Errorf("authorize agent creation for another owner: %w", err)
	}
	return human, nil
}

// RequireAgent authorizes a selected tenant-bound agent without locking it.
func (a *Authorizer) RequireAgent(ctx context.Context, dbtx repo.DBTX, agentID uuid.UUID, predicate OwnerPredicate) (HumanContext, repo.Agent, error) {
	return a.requireAgent(ctx, dbtx, agentID, predicate, false)
}

// RequireAgentForUpdate locks and authorizes a selected tenant-bound agent so
// ownership, latch, and lifecycle cannot change before the mutation commits.
// The owner shortcut checks no write scope, so a read-only organization is
// refused here.
func (a *Authorizer) RequireAgentForUpdate(ctx context.Context, dbtx repo.DBTX, agentID uuid.UUID, predicate OwnerPredicate) (HumanContext, repo.Agent, error) {
	if err := authz.RequireWritable(ctx); err != nil {
		return HumanContext{}, repo.Agent{}, err
	}
	return a.requireAgent(ctx, dbtx, agentID, predicate, true)
}

// RequireTransfer pins the replacement owner's active user and membership
// rows, then locks and authorizes the selected agent until commit.
func (a *Authorizer) RequireTransfer(ctx context.Context, dbtx repo.DBTX, agentID uuid.UUID, ownerUserID string) (HumanContext, repo.Agent, error) {
	if err := authz.RequireWritable(ctx); err != nil {
		return HumanContext{}, repo.Agent{}, err
	}
	human, err := a.requireHumanWithMemberships(ctx, dbtx, ownerUserID)
	if err != nil {
		return HumanContext{}, repo.Agent{}, err
	}
	return a.requireAgentWithHuman(ctx, dbtx, human, agentID, OwnedAgentTransfer, true)
}

func (a *Authorizer) requireAgent(ctx context.Context, dbtx repo.DBTX, agentID uuid.UUID, predicate OwnerPredicate, forUpdate bool) (HumanContext, repo.Agent, error) {
	human, err := a.RequireHuman(ctx, dbtx)
	if err != nil {
		return HumanContext{}, repo.Agent{}, err
	}
	return a.requireAgentWithHuman(ctx, dbtx, human, agentID, predicate, forUpdate)
}

// RequireAgentOwnerForUpdate pins the caller and observed active owner before
// locking the agent. Call this at the start of a transaction, before any other
// membership locks. Ownership changes during acquisition fail closed rather than
// acquiring another membership out of order. Owner-loss recovery uses
// RequireTransfer instead, which does not require an active previous owner.
// Scoped OAuth consent is accepted only for the selected agent and authorize
// predicate; it cannot authenticate general dashboard management operations.
// A read-only organization is refused, as in RequireAgentForUpdate.
func (a *Authorizer) RequireAgentOwnerForUpdate(ctx context.Context, dbtx repo.DBTX, agentID uuid.UUID, predicate OwnerPredicate) (HumanContext, repo.Agent, error) {
	if err := authz.RequireWritable(ctx); err != nil {
		return HumanContext{}, repo.Agent{}, err
	}
	authCtx, err := ordinaryHumanAuth(ctx)
	if consent, ok := contextvalues.GetConsentBindingAuthorization(ctx); ok && (predicate == OwnedAgentAuthorize || predicate == OwnedAgentSetup) && consent.AgentID == agentID {
		authCtx, _ = contextvalues.GetAuthContext(ctx)
		err = nil
	}
	if err != nil {
		return HumanContext{}, repo.Agent{}, err
	}
	observed, err := repo.New(dbtx).GetAgentByID(ctx, repo.GetAgentByIDParams{OrganizationID: authCtx.ActiveOrganizationID, ID: agentID})
	if errors.Is(err, pgx.ErrNoRows) {
		return HumanContext{}, repo.Agent{}, oops.C(oops.CodeForbidden)
	}
	if err != nil {
		return HumanContext{}, repo.Agent{}, fmt.Errorf("observe selected agent owner: %w", err)
	}
	human, err := a.lockHumanMemberships(ctx, dbtx, authCtx, observed.OwnerUserID)
	if err != nil {
		return HumanContext{}, repo.Agent{}, err
	}
	human, agent, err := a.requireAgentWithHuman(ctx, dbtx, human, agentID, predicate, true)
	if err != nil {
		return HumanContext{}, repo.Agent{}, err
	}
	if agent.OwnerUserID != observed.OwnerUserID {
		return HumanContext{}, repo.Agent{}, oops.C(oops.CodeForbidden)
	}
	return human, agent, nil
}

func (a *Authorizer) requireAgentWithHuman(ctx context.Context, dbtx repo.DBTX, human HumanContext, agentID uuid.UUID, predicate OwnerPredicate, forUpdate bool) (HumanContext, repo.Agent, error) {
	permission, ok := permissionForOwnerPredicate(predicate)
	if !ok {
		return HumanContext{}, repo.Agent{}, fmt.Errorf("unknown owner predicate %q", predicate)
	}
	var err error

	params := repo.GetAgentByIDParams{OrganizationID: human.Auth.ActiveOrganizationID, ID: agentID}
	var agent repo.Agent
	if forUpdate {
		agent, err = repo.New(dbtx).GetAgentByIDForUpdate(ctx, repo.GetAgentByIDForUpdateParams(params))
	} else {
		agent, err = repo.New(dbtx).GetAgentByID(ctx, params)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return HumanContext{}, repo.Agent{}, oops.C(oops.CodeForbidden)
	}
	if err != nil {
		return HumanContext{}, repo.Agent{}, fmt.Errorf("load selected agent: %w", err)
	}

	if ownsUnblockedAgent(human, agent) {
		return human, agent, nil
	}
	if a.authz == nil {
		return HumanContext{}, repo.Agent{}, errors.New("agent authorization engine is unavailable")
	}
	if err := a.evaluate(ctx, human, agentCheck(permission, agent.ID)); err != nil {
		// Selected-agent denials deliberately do not distinguish absent,
		// cross-tenant, or unauthorized resources.
		return HumanContext{}, repo.Agent{}, oops.C(oops.CodeForbidden)
	}
	return human, agent, nil
}

func (a *Authorizer) Permissions(ctx context.Context, human HumanContext, agent repo.Agent) (AgentPermissions, error) {
	if ownsUnblockedAgent(human, agent) {
		return AgentPermissions{Read: true, Write: true, Authorize: true, Transfer: true}, nil
	}
	if a.authz == nil {
		return AgentPermissions{}, errors.New("agent authorization engine is unavailable")
	}

	return AgentPermissions{
		Read:      human.satisfies(agentCheck(authz.AgentRef.Read, agent.ID)),
		Write:     human.satisfies(agentCheck(authz.AgentRef.Write, agent.ID)),
		Authorize: human.satisfies(agentCheck(authz.AgentRef.Authorize, agent.ID)),
		Transfer:  human.satisfies(agentCheck(authz.AgentRef.Transfer, agent.ID)),
	}, nil
}

// The demo organization is read-only, so owning an agent there grants nothing
// beyond the demo grants and the dashboard never offers owner-only writes.
func ownsUnblockedAgent(human HumanContext, agent repo.Agent) bool {
	return human.Auth != nil && human.Auth.ActiveOrganizationID != constants.DemoOrganizationID && agents.OwnsUnblocked(human.Auth.UserID, agent.OwnerUserID, agent.OwnerReassignmentRequiredAt)
}

func permissionForOwnerPredicate(predicate OwnerPredicate) (func(authz.AgentRef) authz.Check, bool) {
	switch predicate {
	case OwnedAgentRead:
		return authz.AgentRef.Read, true
	case OwnedAgentSetup:
		return authz.AgentRef.Write, true
	case OwnedAgentAuthorize:
		return authz.AgentRef.Authorize, true
	case OwnedAgentTransfer:
		return authz.AgentRef.Transfer, true
	default:
		return nil, false
	}
}

func agentCheck(permission func(authz.AgentRef) authz.Check, agentID uuid.UUID) authz.Check {
	return permission(authz.Agent(authz.AgentIDOf(agentID)))
}
