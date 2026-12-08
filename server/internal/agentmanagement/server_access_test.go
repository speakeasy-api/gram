package agentmanagement

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/agents"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// The agent may connect to every server in the project, but its owner was
// narrowed to named servers. A server added later is open to the agent's own
// rule and closed to the owner, so its runs there are refused: the check says
// which side is missing.
func TestCheckServerAccessNamesTheOwnersMissingConnect(t *testing.T) {
	t.Parallel()
	f := newDelegableFixture(t)
	projectID := uuid.NewString()
	listed, added, blocked := uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.grant(t, "caller", authz.ScopeAgentWrite, authz.NewSelector(authz.ScopeAgentWrite, authz.WildcardResource))
	f.grant(t, "agent", authz.ScopeMCPConnect, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   authz.WildcardResource,
		authz.SelectorKeyProjectID:    projectID,
	})
	for _, server := range []string{listed, blocked} {
		f.grant(t, "owner", authz.ScopeMCPConnect, authz.NewSelector(authz.ScopeMCPConnect, server))
	}
	f.grant(t, "owner", authz.ScopeMCPBlockedConnect, blockedServer(blocked, ""))
	ctx := validatedHumanContext(t, "org-delegable", "caller")

	result, err := f.service.CheckServerAccess(ctx, &gen.CheckServerAccessPayload{
		AgentID: f.agentID.String(),
		Servers: []*gen.AgentServerRef{
			{ResourceID: listed, ProjectID: projectID},
			{ResourceID: added, ProjectID: projectID},
			{ResourceID: blocked, ProjectID: projectID},
			{ResourceID: listed, ProjectID: uuid.NewString()},
		},
	})

	require.NoError(t, err)
	require.Equal(t, []*gen.AgentServerAccess{
		{AgentAllowed: true, Owner: ownerConnectAllowed},
		{AgentAllowed: true, Owner: ownerConnectMissing},
		{AgentAllowed: true, Owner: ownerConnectBlocked},
		{AgentAllowed: false, Owner: ownerConnectAllowed},
	}, result.Results)
}

// Only people who can change the agent's policy see what its owner can reach.
func TestCheckServerAccessRefusesPeopleWhoCannotChangeTheAgent(t *testing.T) {
	t.Parallel()
	f := newDelegableFixture(t)
	ctx := validatedHumanContext(t, "org-delegable", "caller")

	_, err := f.service.CheckServerAccess(ctx, &gen.CheckServerAccessPayload{
		AgentID: f.agentID.String(),
		Servers: []*gen.AgentServerRef{{ResourceID: uuid.NewString(), ProjectID: uuid.NewString()}},
	})

	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestCheckServerAccessRejectsNilServerIDs(t *testing.T) {
	t.Parallel()
	f := newDelegableFixture(t)
	ctx := validatedHumanContext(t, "org-delegable", "caller")

	for _, ref := range []*gen.AgentServerRef{
		{ResourceID: uuid.Nil.String(), ProjectID: uuid.NewString()},
		{ResourceID: uuid.NewString(), ProjectID: uuid.Nil.String()},
	} {
		_, err := f.service.CheckServerAccess(ctx, &gen.CheckServerAccessPayload{
			AgentID: f.agentID.String(),
			Servers: []*gen.AgentServerRef{ref},
		})
		requireOopsCode(t, err, oops.CodeBadRequest)
	}
}
