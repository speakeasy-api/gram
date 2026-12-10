package platformmcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/agents"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
)

// toolCallUserKindAgent and toolCallUserKindPerson are the actor kinds a tool
// call row reports. They say what kind of principal acted without naming a
// person: a person's identity stays omitted or masked, while an agent is a
// non-human principal reported by its ID.
const (
	toolCallUserKindAgent  = "agent"
	toolCallUserKindPerson = "person"
)

// agentNameLister reads the named live agents of an organization with the
// owner columns the agent visibility rule needs.
type agentNameLister interface {
	ListAgentNamesByIDs(ctx context.Context, arg agentsrepo.ListAgentNamesByIDsParams) ([]agentsrepo.ListAgentNamesByIDsRow, error)
}

// parseAgentFilter validates an optional agent_id filter. An omitted or empty
// value selects nothing; any other value must be exactly a nonzero agent UUID,
// so whitespace or padding is refused rather than trimmed into no filter or
// silently normalized. It returns the canonical lowercase UUID.
func parseAgentFilter(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	if strings.TrimSpace(raw) != raw {
		return "", false
	}
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return "", false
	}
	return id.String(), true
}

// toolCallActorKind maps a Tool Logs user kind onto the actor kind a tool call
// row reports, or "" when no actor was recorded.
func toolCallActorKind(userKind, userKey string) string {
	switch {
	case userKey == "" || userKind == "" || userKind == "unknown":
		return ""
	case userKind == "agent_id":
		return toolCallUserKindAgent
	default:
		return toolCallUserKindPerson
	}
}

// toolCallAgentID is the canonical agent UUID of an agent row, or "".
func toolCallAgentID(userKind, userKey string) string {
	if userKind != "agent_id" {
		return ""
	}
	id, err := uuid.Parse(userKey)
	if err != nil || id == uuid.Nil {
		return ""
	}
	return id.String()
}

// readableAgentNames names the agents among ids that the caller may read,
// keyed by agent UUID. It applies the agent visibility rule the dashboard's
// agent directory applies: an owner not awaiting reassignment reads their own
// agent, anyone else needs agent:read on it. A deleted agent, an agent of
// another organization, and an agent the caller may not read get no name, so
// a row reports its ID alone, as the dashboard Tool Logs shows it as
// agent:<id>. Without a lister nothing is named; without an engine only owned
// agents are. Only the distinct agents on the page are read, so a page costs
// what it shows rather than the size of the organization's agent directory.
func readableAgentNames(ctx context.Context, lister agentNameLister, engine *authz.Engine, principal Principal, ids []string) (map[string]string, error) {
	names := make(map[string]string)
	if lister == nil || len(ids) == 0 || principal.OrganizationID == "" {
		return names, nil
	}
	wanted := make([]uuid.UUID, 0, len(ids))
	seen := make(map[uuid.UUID]bool, len(ids))
	for _, raw := range ids {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil || seen[id] {
			continue
		}
		seen[id] = true
		wanted = append(wanted, id)
	}
	if len(wanted) == 0 {
		return names, nil
	}
	rows, err := lister.ListAgentNamesByIDs(ctx, agentsrepo.ListAgentNamesByIDsParams{OrganizationID: principal.OrganizationID, Ids: wanted})
	if err != nil {
		return nil, fmt.Errorf("list agent names: %w", err)
	}
	candidates := make([]agentsrepo.ListAgentNamesByIDsRow, 0, len(rows))
	checks := make([]authz.Check, 0, len(rows))
	for _, row := range rows {
		if !seen[row.ID] {
			continue
		}
		if agents.OwnsUnblocked(principal.UserID, row.OwnerUserID, row.OwnerReassignmentRequiredAt) {
			names[row.ID.String()] = row.Name
			continue
		}
		candidates = append(candidates, row)
		checks = append(checks, authz.Agent(authz.AgentIDOf(row.ID)).Read())
	}
	if len(checks) == 0 || engine == nil {
		return names, nil
	}
	decisions, err := engine.Decide(ctx, checks...)
	if err != nil {
		return nil, fmt.Errorf("authorize agent names: %w", err)
	}
	for i, decision := range decisions.Each {
		if i < len(candidates) && decision.Allowed {
			names[candidates[i].ID.String()] = candidates[i].Name
		}
	}
	return names, nil
}
