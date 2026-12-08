package agentmanagement

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/agents"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	ownerConnectAllowed = "allowed"
	ownerConnectMissing = "missing"
	ownerConnectBlocked = "blocked"
)

// CheckServerAccess answers, for each server, whether the agent's own rules
// and its owner's live access allow Connect on it now. A run on a private
// server needs both, and nothing re-checks the agent when the owner's access
// shrinks or a broad agent rule starts covering a new server, so this is how
// a person sees that gap before a run is refused. It answers the policy
// question only: the caller picks the servers whose runs check Connect (a
// fully public server's do not). It loads both policies the way workload
// admission does and writes nothing.
func (s *Service) CheckServerAccess(ctx context.Context, payload *gen.CheckServerAccessPayload) (*gen.CheckAgentServerAccessResult, error) {
	agentID, err := parseAgentID(payload.AgentID)
	if err != nil {
		return nil, err
	}
	checks := make([]authz.Check, 0, len(payload.Servers))
	for _, server := range payload.Servers {
		if server == nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "server is required")
		}
		resourceID, err := uuid.Parse(server.ResourceID)
		if err != nil || resourceID == uuid.Nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid server resource id")
		}
		projectID, err := uuid.Parse(server.ProjectID)
		if err != nil || projectID == uuid.Nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid server project id")
		}
		checks = append(checks, authz.MCPServer(authz.MCPServerIDOf(resourceID), authz.ProjectIDOf(projectID)).Connect())
	}

	results := make([]*gen.AgentServerAccess, 0, len(checks))
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		human, agent, err := s.authorizer.RequireAgent(ctx, tx, agentID, OwnedAgentSetup)
		if err != nil {
			return err
		}
		organizationID := human.Auth.ActiveOrganizationID
		agentPolicy, err := runtimepolicy.LoadAgentPolicy(ctx, tx, organizationID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()))
		if err != nil {
			return fmt.Errorf("load agent policy: %w", err)
		}
		ownerPrincipals, ownerEligible, err := runtimepolicy.ResolveEligibleUser(ctx, tx, organizationID, agent.OwnerUserID)
		if err != nil {
			return fmt.Errorf("resolve agent owner: %w", err)
		}
		var ownerPolicy []authz.Grant
		if ownerEligible {
			ownerPolicy, err = authz.LoadGrants(ctx, tx, organizationID, ownerPrincipals)
			if err != nil {
				return fmt.Errorf("load agent owner policy: %w", err)
			}
		}
		for _, check := range checks {
			agentAccess, err := authz.ExplainGrantCheck(agentPolicy, check)
			if err != nil {
				return fmt.Errorf("explain agent connect: %w", err)
			}
			ownerAccess, err := authz.ExplainGrantCheck(ownerPolicy, check)
			if err != nil {
				return fmt.Errorf("explain owner connect: %w", err)
			}
			results = append(results, &gen.AgentServerAccess{AgentAllowed: agentAccess.Allowed, Owner: ownerConnect(ownerAccess)})
		}
		return nil
	})
	if err != nil {
		return nil, s.serviceError(ctx, err, "check agent server access")
	}
	return &gen.CheckAgentServerAccessResult{Results: results}, nil
}

func ownerConnect(explanation authz.GrantCheckExplanation) string {
	if explanation.Allowed {
		return ownerConnectAllowed
	}
	for _, contribution := range explanation.Contributions {
		if contribution.Effect == authz.GrantEffectBlocks {
			return ownerConnectBlocked
		}
	}
	return ownerConnectMissing
}
