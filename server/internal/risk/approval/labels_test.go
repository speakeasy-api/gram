package approval

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/risk/approval/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestLabelsNamesEachAgentOnceAndSkipsUnknownOnes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	named := map[string]uuid.UUID{}
	for _, name := range []string{"Claude Code", "Codex"} {
		var id uuid.UUID
		err := f.db.QueryRow(ctx, `INSERT INTO agents (organization_id, project_id, owner_user_id, name) VALUES ($1, $2, $3, $4) RETURNING id`, f.organizationID, f.projectID, f.approverID, name).Scan(&id) //nolint:glint // notestingrawsql: minimal agent rows for approval labels.
		require.NoError(t, err)
		named[name] = id
	}
	missing := uuid.New()
	row := func(agentID uuid.UUID) repo.RiskPolicyApproval {
		return repo.RiskPolicyApproval{OrganizationID: f.organizationID, ProjectID: f.projectID, RequesterUrn: urn.NewPrincipal(urn.PrincipalTypeAgent, agentID.String()).String()}
	}
	// A page repeats agents and names one that does not exist.
	rows := []repo.RiskPolicyApproval{row(named["Claude Code"]), row(named["Codex"]), row(named["Claude Code"]), row(missing)}

	labels, err := f.service.Labels(ctx, rows...)
	require.NoError(t, err)
	require.Len(t, labels.Agents, 2)
	agent, ok := labels.Agent(rows[2])
	require.True(t, ok)
	require.Equal(t, AgentLabel{Name: "Claude Code", OwnerUserID: f.approverID}, agent)
	_, ok = labels.Agent(rows[3])
	require.False(t, ok)
	require.Empty(t, labels.Servers)

	// Another organization's agent is never named.
	foreign := row(named["Codex"])
	foreign.OrganizationID = "other-org"
	labels, err = f.service.Labels(ctx, foreign)
	require.NoError(t, err)
	require.Empty(t, labels.Agents)
}
