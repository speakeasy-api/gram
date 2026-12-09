package access

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// seedChallengeAgent creates a live agent in the organization, owned by a new
// member.
func seedChallengeAgent(t *testing.T, ctx context.Context, ti *testInstance, orgID, name string) agentsrepo.Agent {
	t.Helper()

	ownerID := seedOrgMember(t, ctx, ti, orgID, uuid.NewString()+"@example.com")
	agent, err := agentsrepo.New(ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: orgID,
		OwnerUserID:    ownerID,
		Name:           name,
	})
	require.NoError(t, err)
	return agent
}

// seedAssignedWorkload creates a workload issuer and assigns the given subject
// to the agent, returning the workload's principal URN.
func seedAssignedWorkload(t *testing.T, ctx context.Context, ti *testInstance, orgID string, agentID uuid.UUID, subject string) string {
	t.Helper()

	issuerID := seedWorkloadIssuer(t, ctx, ti, orgID)
	err := testrepo.New(ti.conn).CreateWorkloadAgentAssignmentFixture(ctx, testrepo.CreateWorkloadAgentAssignmentFixtureParams{
		OrganizationID:   orgID,
		WorkloadIssuerID: issuerID,
		Subject:          subject,
		MatchKind:        "exact",
		AgentID:          agentID,
	})
	require.NoError(t, err)
	return urn.NewWorkloadPrincipal(issuerID, subject).String()
}

func seedWorkloadIssuer(t *testing.T, ctx context.Context, ti *testInstance, orgID string) uuid.UUID {
	t.Helper()

	issuerID, err := testrepo.New(ti.conn).CreateWorkloadIssuerFixture(ctx, testrepo.CreateWorkloadIssuerFixtureParams{
		OrganizationID: orgID,
		ProjectID:      uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Name:           "issuer-" + uuid.NewString()[:8],
		Issuer:         "https://issuer-" + uuid.NewString()[:8] + ".example.test",
		JwksUri:        "https://issuer.example.test/jwks.json",
	})
	require.NoError(t, err)
	return issuerID
}

func insertPrincipalChallenge(t *testing.T, ti *testInstance, orgID, principalURN, principalType, scope string) {
	t.Helper()
	insertCHChallengeRowAs(t, ti, orgID, uuid.NewString(), "deny", principalURN, principalType, scope, "org", orgID, "", nil, nil)
}

func listAllChallengeBuckets(ctx context.Context, ti *testInstance, principalURN *string) (*gen.ListChallengeBucketsResult, error) {
	return ti.service.ListChallengeBuckets(ctx, &gen.ListChallengeBucketsPayload{
		Outcome:      nil,
		PrincipalUrn: principalURN,
		Scope:        nil,
		ProjectID:    nil,
		Resolved:     nil,
		Limit:        50,
		Offset:       0,
		ApikeyToken:  nil,
		SessionToken: nil,
	})
}

func bucketsByPrincipal(buckets []*gen.ChallengeBucket) map[string]*gen.ChallengeBucket {
	m := make(map[string]*gen.ChallengeBucket, len(buckets))
	for _, b := range buckets {
		m[b.PrincipalUrn] = b
	}
	return m
}

func TestListChallengeBuckets_WorkloadNamesItsAgent(t *testing.T) {
	t.Parallel()

	ctx, ti := newChallengeTestService(t)
	orgID := challengeAuthContext(t, ctx).ActiveOrganizationID

	agent := seedChallengeAgent(t, ctx, ti, orgID, "Release agent")
	workloadURN := seedAssignedWorkload(t, ctx, ti, orgID, agent.ID, "ci-runner")
	agentURN := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()).String()

	insertPrincipalChallenge(t, ti, orgID, workloadURN, "workload", "mcp:connect")
	insertPrincipalChallenge(t, ti, orgID, agentURN, "agent", "mcp:connect")
	insertPrincipalChallenge(t, ti, orgID, "user:u1", "user", "mcp:connect")
	insertPrincipalChallenge(t, ti, orgID, "api_key:k1", "api_key", "mcp:connect")

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		result, err := listAllChallengeBuckets(ctx, ti, nil)
		if !assert.NoError(c, err) {
			return
		}
		byPrincipal := bucketsByPrincipal(result.Buckets)
		if !assert.Len(c, byPrincipal, 4) {
			return
		}
		assert.Equal(c, new(agent.ID.String()), byPrincipal[workloadURN].AgentID)
		assert.Equal(c, "workload", byPrincipal[workloadURN].PrincipalType)
		assert.Equal(c, new(agent.ID.String()), byPrincipal[agentURN].AgentID)
		assert.Nil(c, byPrincipal["user:u1"].AgentID)
		assert.Nil(c, byPrincipal["api_key:k1"].AgentID)
	}, 10*time.Second, 100*time.Millisecond)
}

func TestListChallengeBuckets_WorkloadWithoutLiveAgentHasNoAgent(t *testing.T) {
	t.Parallel()

	ctx, ti := newChallengeTestService(t)
	orgID := challengeAuthContext(t, ctx).ActiveOrganizationID

	deleted := seedChallengeAgent(t, ctx, ti, orgID, "Retired agent")
	orphanURN := seedAssignedWorkload(t, ctx, ti, orgID, deleted.ID, "old-runner")
	_, err := agentsrepo.New(ti.conn).DeleteAgent(ctx, agentsrepo.DeleteAgentParams{OrganizationID: orgID, ID: deleted.ID})
	require.NoError(t, err)

	unassignedURN := urn.NewWorkloadPrincipal(seedWorkloadIssuer(t, ctx, ti, orgID), "stray-runner").String()

	insertPrincipalChallenge(t, ti, orgID, orphanURN, "workload", "mcp:connect")
	insertPrincipalChallenge(t, ti, orgID, unassignedURN, "workload", "mcp:connect")

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		result, err := listAllChallengeBuckets(ctx, ti, nil)
		if !assert.NoError(c, err) {
			return
		}
		byPrincipal := bucketsByPrincipal(result.Buckets)
		if !assert.Len(c, byPrincipal, 2) {
			return
		}
		assert.Nil(c, byPrincipal[orphanURN].AgentID)
		assert.Nil(c, byPrincipal[unassignedURN].AgentID)
	}, 10*time.Second, 100*time.Millisecond)
}

func TestListChallengeBuckets_AgentFilterIncludesItsWorkloads(t *testing.T) {
	t.Parallel()

	ctx, ti := newChallengeTestService(t)
	orgID := challengeAuthContext(t, ctx).ActiveOrganizationID

	agent := seedChallengeAgent(t, ctx, ti, orgID, "Release agent")
	other := seedChallengeAgent(t, ctx, ti, orgID, "Other agent")
	agentURN := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()).String()
	workloadURN := seedAssignedWorkload(t, ctx, ti, orgID, agent.ID, "ci-runner")
	otherWorkloadURN := seedAssignedWorkload(t, ctx, ti, orgID, other.ID, "batch-runner")

	insertPrincipalChallenge(t, ti, orgID, agentURN, "agent", "mcp:connect")
	insertPrincipalChallenge(t, ti, orgID, workloadURN, "workload", "mcp:connect")
	insertPrincipalChallenge(t, ti, orgID, otherWorkloadURN, "workload", "mcp:connect")
	insertPrincipalChallenge(t, ti, orgID, "user:u1", "user", "mcp:connect")

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		result, err := listAllChallengeBuckets(ctx, ti, &agentURN)
		if !assert.NoError(c, err) {
			return
		}
		byPrincipal := bucketsByPrincipal(result.Buckets)
		assert.Len(c, byPrincipal, 2)
		assert.Contains(c, byPrincipal, agentURN)
		assert.Contains(c, byPrincipal, workloadURN)
		assert.Equal(c, 2, result.Total)
	}, 10*time.Second, 100*time.Millisecond)
}

// insertUnassignedWorkloadChallenges inserts one denied challenge for each of
// count workloads under the issuer, whose subjects sort before "b".
func insertUnassignedWorkloadChallenges(t *testing.T, ti *testInstance, orgID string, issuerID uuid.UUID, count int) {
	t.Helper()

	err := ti.chConn.Exec(t.Context(), `
		INSERT INTO authz_challenges (
			id, timestamp, organization_id, project_id,
			trace_id, span_id,
			principal_urn, principal_type,
			user_id, user_email,
			role_slugs,
			operation, outcome, reason,
			scope, resource_kind, resource_id, selector,
			expanded_scopes,
			"requested_checks.scope", "requested_checks.resource_kind", "requested_checks.resource_id", "requested_checks.selector",
			"matched_grants.principal_urn", "matched_grants.scope", "matched_grants.selector", "matched_grants.matched_via_check_scope",
			evaluated_grant_count, filter_candidate_count, filter_allowed_count
		)
		SELECT
			generateUUIDv4(), now64(9), ?, '',
			'00000000000000000000000000000000', '0000000000000000',
			concat('workload:', ?, ':a-', leftPad(toString(number), 6, '0')), 'workload',
			NULL, NULL,
			array(),
			'require', 'deny', 'no_grants',
			'mcp:connect', 'org', ?, '',
			array(),
			array(), array(), array(), array(),
			array(), array(), array(), array(),
			0, 0, 0
		FROM numbers(?)`,
		orgID, issuerID.String(), orgID, count,
	)
	require.NoError(t, err)
}

func listAgentChallenges(ctx context.Context, ti *testInstance, principalURN string) (*gen.ListChallengesResult, error) {
	return ti.service.ListChallenges(ctx, &gen.ListChallengesPayload{
		Outcome:       nil,
		PrincipalUrn:  &principalURN,
		Scope:         nil,
		ExcludeScopes: nil,
		ProjectID:     nil,
		Resolved:      nil,
		Ids:           nil,
		From:          nil,
		To:            nil,
		Limit:         50,
		Offset:        0,
		ApikeyToken:   nil,
		SessionToken:  nil,
	})
}

func TestListChallengeBuckets_AgentFilterFindsWorkloadPastManyOthers(t *testing.T) {
	t.Parallel()

	ctx, ti := newChallengeTestService(t)
	orgID := challengeAuthContext(t, ctx).ActiveOrganizationID

	agent := seedChallengeAgent(t, ctx, ti, orgID, "Release agent")
	agentURN := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()).String()
	issuerID := seedWorkloadIssuer(t, ctx, ti, orgID)
	err := testrepo.New(ti.conn).CreateWorkloadAgentAssignmentFixture(ctx, testrepo.CreateWorkloadAgentAssignmentFixtureParams{
		OrganizationID:   orgID,
		WorkloadIssuerID: issuerID,
		Subject:          "z-target",
		MatchKind:        "exact",
		AgentID:          agent.ID,
	})
	require.NoError(t, err)
	targetURN := urn.NewWorkloadPrincipal(issuerID, "z-target").String()

	// More unassigned workloads than one discovery batch, all sorting before
	// the agent's workload.
	insertUnassignedWorkloadChallenges(t, ti, orgID, issuerID, workloadChallengePrincipalBatch+1)
	insertPrincipalChallenge(t, ti, orgID, targetURN, "workload", "mcp:connect")

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		result, err := listAllChallengeBuckets(ctx, ti, &agentURN)
		if !assert.NoError(c, err) {
			return
		}
		if !assert.Len(c, result.Buckets, 1) {
			return
		}
		assert.Equal(c, targetURN, result.Buckets[0].PrincipalUrn)
		assert.Equal(c, 1, result.Total)
	}, 10*time.Second, 100*time.Millisecond)
}

func TestListChallenges_AgentFilterIncludesWorkloadMissingFromSummaries(t *testing.T) {
	t.Parallel()

	ctx, ti := newChallengeTestService(t)
	orgID := challengeAuthContext(t, ctx).ActiveOrganizationID

	agent := seedChallengeAgent(t, ctx, ti, orgID, "Release agent")
	agentURN := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()).String()
	workloadURN := seedAssignedWorkload(t, ctx, ti, orgID, agent.ID, "raw-only")

	// No scope or resource: the bucket summaries leave this row out.
	challengeID := uuid.NewString()
	insertCHChallengeRowAs(t, ti, orgID, challengeID, "deny", workloadURN, "workload", "", "", "", "", nil, nil)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		result, err := listAgentChallenges(ctx, ti, agentURN)
		if !assert.NoError(c, err) {
			return
		}
		if !assert.Len(c, result.Challenges, 1) {
			return
		}
		assert.Equal(c, challengeID, result.Challenges[0].ID)
		assert.Equal(c, workloadURN, result.Challenges[0].PrincipalUrn)
		assert.Equal(c, 1, result.Total)
	}, 10*time.Second, 100*time.Millisecond)
}

func TestListChallenges_WorkloadNamesItsAgent(t *testing.T) {
	t.Parallel()

	ctx, ti := newChallengeTestService(t)
	orgID := challengeAuthContext(t, ctx).ActiveOrganizationID

	agent := seedChallengeAgent(t, ctx, ti, orgID, "Release agent")
	agentURN := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()).String()
	workloadURN := seedAssignedWorkload(t, ctx, ti, orgID, agent.ID, "ci-runner")

	insertPrincipalChallenge(t, ti, orgID, workloadURN, "workload", "mcp:connect")
	insertPrincipalChallenge(t, ti, orgID, "user:u1", "user", "mcp:connect")

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		result, err := ti.service.ListChallenges(ctx, &gen.ListChallengesPayload{
			Outcome:       nil,
			PrincipalUrn:  &agentURN,
			Scope:         nil,
			ExcludeScopes: nil,
			ProjectID:     nil,
			Resolved:      nil,
			Ids:           nil,
			From:          nil,
			To:            nil,
			Limit:         50,
			Offset:        0,
			ApikeyToken:   nil,
			SessionToken:  nil,
		})
		if !assert.NoError(c, err) {
			return
		}
		if !assert.Len(c, result.Challenges, 1) {
			return
		}
		assert.Equal(c, workloadURN, result.Challenges[0].PrincipalUrn)
		assert.Equal(c, new(agent.ID.String()), result.Challenges[0].AgentID)
	}, 10*time.Second, 100*time.Millisecond)
}
