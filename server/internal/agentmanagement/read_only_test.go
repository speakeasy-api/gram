package agentmanagement

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/agents"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// The owner shortcut checks no write scope, so the demo organization's
// read-only rule must refuse every mutating entry point even for a caller
// holding a membership row there. Reads keep working.
func TestDemoOrganizationRefusesAgentMutations(t *testing.T) {
	t.Parallel()

	conn := newTestDB(t)
	seedOrganization(t, conn, constants.DemoOrganizationID)
	seedOrganizationUser(t, conn, constants.DemoOrganizationID, "owner")
	agent := createAgent(t, conn, constants.DemoOrganizationID, "owner", "Demo agent")
	authorizer := NewAuthorizer(&fakeAuthorizationEngine{allowed: map[string]bool{}})
	ctx := validatedHumanContext(t, constants.DemoOrganizationID, "owner")

	human, got, err := authorizer.RequireAgent(ctx, conn, agent.ID, OwnedAgentRead)
	require.NoError(t, err)
	require.Equal(t, agent.ID, got.ID)
	// Owning a demo agent grants nothing beyond the read-only demo grants.
	permissions, err := authorizer.Permissions(ctx, human, got)
	require.NoError(t, err)
	require.Equal(t, AgentPermissions{Read: true, Write: false, Authorize: false, Transfer: false}, permissions)

	_, err = authorizer.RequireCreate(ctx, conn, uuid.New(), "owner")
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "read-only")
	_, _, err = authorizer.RequireAgentForUpdate(ctx, conn, agent.ID, OwnedAgentSetup)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "read-only")
	_, _, err = authorizer.RequireAgentOwnerForUpdate(ctx, conn, agent.ID, OwnedAgentSetup)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "read-only")
	_, _, err = authorizer.RequireTransfer(ctx, conn, agent.ID, "owner")
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "read-only")
}

// Demo visitors have no membership row in the demo organization. They read
// its agents with the demo grants instead of live membership grants, and are
// still refused writes and the reads that need more than agent:read.
func TestDemoVisitorReadsAgentsWithoutMembership(t *testing.T) {
	t.Parallel()

	conn := newTestDB(t)
	seedOrganization(t, conn, constants.DemoOrganizationID)
	seedOrganizationUser(t, conn, constants.DemoOrganizationID, "owner")
	agent := createAgent(t, conn, constants.DemoOrganizationID, "owner", "Demo agent")
	// Only the grants the authorizer loads count, so a pass proves the demo
	// grants reached the decision.
	service := newTestService(conn, &fakeAuthorizationEngine{allowed: map[string]bool{}, loadedGrantsOnly: true})
	ctx := validatedHumanContext(t, constants.DemoOrganizationID, "visitor")

	listed, err := service.List(ctx, &gen.ListPayload{})
	require.NoError(t, err)
	require.Len(t, listed.Items, 1)
	require.Equal(t, agent.ID.String(), listed.Items[0].ID)
	require.True(t, listed.Items[0].Permissions.Read)
	require.False(t, listed.Items[0].Permissions.Write)
	require.False(t, listed.Items[0].Permissions.Authorize)
	require.False(t, listed.Items[0].Permissions.Transfer)

	got, err := service.Get(ctx, &gen.GetPayload{ID: agent.ID.String()})
	require.NoError(t, err)
	require.Equal(t, agent.ID.String(), got.ID)

	_, err = service.ListSessions(ctx, &gen.ListSessionsPayload{AgentID: agent.ID.String(), Limit: 10})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, _, err = service.authorizer.RequireAgentForUpdate(ctx, conn, agent.ID, OwnedAgentSetup)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "read-only")
}
