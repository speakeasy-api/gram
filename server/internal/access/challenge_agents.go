package access

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	chrepo "github.com/speakeasy-api/gram/server/internal/authz/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// workloadChallengePrincipalBatch is how many candidate workloads an agent
// filter reads and resolves at a time. Batches continue until the candidates
// run out, so the batch size bounds each query, not the result.
const workloadChallengePrincipalBatch = 1000

// workloadChallengeAgents maps each workload principal among principalURNs to
// the id of the live agent it signs in as. A workload with no assignment, or
// whose agent was deleted, is left out.
func (s *Service) workloadChallengeAgents(ctx context.Context, organizationID string, principalURNs []string) (map[string]string, error) {
	workloads := make([]string, 0, len(principalURNs))
	seen := make(map[string]struct{}, len(principalURNs))
	for _, principalURN := range principalURNs {
		if !strings.HasPrefix(principalURN, string(urn.PrincipalTypeWorkload)+":") {
			continue
		}
		if _, ok := seen[principalURN]; ok {
			continue
		}
		seen[principalURN] = struct{}{}
		workloads = append(workloads, principalURN)
	}
	agents := make(map[string]string, len(workloads))
	if len(workloads) == 0 {
		return agents, nil
	}

	rows, err := repo.New(s.db).ResolveChallengeWorkloadAgents(ctx, repo.ResolveChallengeWorkloadAgentsParams{
		PrincipalUrns:  workloads,
		OrganizationID: organizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve workload agents: %w", err)
	}
	for _, row := range rows {
		agents[row.PrincipalUrn] = row.AgentID.String()
	}
	return agents, nil
}

// challengeRowAgents resolves the agents behind the workload principals on a
// page of challenges. A failed lookup leaves every workload unresolved rather
// than failing the list: the page then names those rows as an unknown agent.
func (s *Service) challengeRowAgents(ctx context.Context, organizationID string, principalURNs []string) map[string]string {
	agents, err := s.workloadChallengeAgents(ctx, organizationID, principalURNs)
	if err != nil {
		s.logger.WarnContext(ctx, "failed to resolve workload agents for challenge enrichment", attr.SlogError(err))
		return map[string]string{}
	}
	return agents
}

// challengeAgentID is the agent a challenge's principal acts as: the agent
// itself, or the agent its workload signs in as.
func challengeAgentID(principalType, principalURN string, workloadAgents map[string]string) *string {
	switch principalType {
	case string(chrepo.PrincipalTypeAgent):
		principal, err := urn.ParsePrincipal(principalURN)
		if err != nil || principal.Type != urn.PrincipalTypeAgent {
			return nil
		}
		return &principal.ID
	case string(chrepo.PrincipalTypeWorkload):
		if agentID, ok := workloadAgents[principalURN]; ok {
			return &agentID
		}
	}
	return nil
}

// challengePrincipalURNs widens a filter on an agent to the agent and every
// workload that signs in as it, since a workload's challenges are the agent's.
// It returns nil when the filter names anything else, or an agent with no
// workloads, leaving the single-principal filter in place.
//
// Candidates are only the workloads the agent's own assignments match, read
// from the raw challenge rows when raw is set (they include checks the bucket
// summaries leave out) and from the summaries otherwise. Each candidate is
// confirmed against the full resolution, because an exact or longer rule can
// sign a matching workload in as another agent.
func (s *Service) challengePrincipalURNs(ctx context.Context, organizationID string, principalURN *string, raw bool) ([]string, error) {
	if principalURN == nil {
		return nil, nil
	}
	principal, err := urn.ParsePrincipal(*principalURN)
	if err != nil || principal.Type != urn.PrincipalTypeAgent {
		return nil, nil
	}
	agentID, err := uuid.Parse(principal.ID)
	if err != nil {
		return nil, nil
	}

	assignments, err := repo.New(s.db).ListAgentWorkloadAssignments(ctx, repo.ListAgentWorkloadAssignmentsParams{
		OrganizationID: organizationID,
		AgentID:        agentID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list agent workload assignments").LogError(ctx, s.logger)
	}
	match := chrepo.WorkloadPrincipalMatch{URNs: []string{}, Prefixes: []string{}}
	for _, assignment := range assignments {
		switch assignment.MatchKind {
		case "exact":
			match.URNs = append(match.URNs, urn.NewWorkloadPrincipal(assignment.WorkloadIssuerID, assignment.Subject).String())
		case "wildcard":
			stem := strings.TrimSuffix(assignment.Subject, "*")
			match.Prefixes = append(match.Prefixes, urn.NewWorkloadPrincipal(assignment.WorkloadIssuerID, stem).String())
		}
	}

	principals := []string{}
	after := ""
	for {
		candidates, err := chrepo.New(s.chReadConn).ListWorkloadChallengePrincipals(ctx, organizationID, raw, match, after, workloadChallengePrincipalBatch)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list workload challenge principals").LogError(ctx, s.logger)
		}
		if len(candidates) == 0 {
			break
		}
		agents, err := s.workloadChallengeAgents(ctx, organizationID, candidates)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "resolve workload agents").LogError(ctx, s.logger)
		}
		for _, candidate := range candidates {
			if agents[candidate] == agentID.String() {
				principals = append(principals, candidate)
			}
		}
		if len(candidates) < workloadChallengePrincipalBatch {
			break
		}
		after = candidates[len(candidates)-1]
	}
	if len(principals) == 0 {
		return nil, nil
	}
	return append([]string{*principalURN}, principals...), nil
}
