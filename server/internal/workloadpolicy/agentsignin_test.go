package workloadpolicy_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/workload_identities"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
)

func agentSignIn(ctx context.Context, ti *testInstance, agentID uuid.UUID) (*gen.AgentWorkloadSignIn, error) {
	result, err := ti.service.AgentSignIn(ctx, &gen.AgentSignInPayload{
		AgentID:          agentID.String(),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	return result, refusal(err)
}

func TestAgentSignIn_ListsAProjectOnlyRuleFromEveryProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{OrganizationID: ti.orgID, Name: "Other project", Slug: "other-project"})
	require.NoError(t, err)
	_, err = admitInProject(ctx, ti, &other.Slug, channelOne, workloadidentity.MatchKindExact, agentID)
	require.NoError(t, err)

	// The browsed project's policy does not list it.
	policy, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: selectedProject(t, ctx, ti)})
	require.NoError(t, err)
	require.Empty(t, policy.Admissions)

	result, err := agentSignIn(ctx, ti, agentID)
	require.NoError(t, err)
	require.True(t, result.Complete)
	require.Len(t, result.Admissions, 1)
	require.Equal(t, other.ID.String(), result.Admissions[0].ProjectID)
	require.Equal(t, "other-project", result.Admissions[0].ProjectSlug)
	require.Equal(t, agentID.String(), result.Admissions[0].AgentID)
	require.True(t, result.Admissions[0].WildcardActive)
}

func TestAgentSignIn_ListsAnOrganizationRuleAndNotOtherAgents(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	otherAgent := newAgent(t, ctx, ti, "someone-else")
	_, err := admit(t, ctx, ti, channelOne, string(workloadidentity.MatchKindExact), agentID)
	require.NoError(t, err)
	_, err = admit(t, ctx, ti, fleetStem+"agent-222", string(workloadidentity.MatchKindExact), otherAgent)
	require.NoError(t, err)

	result, err := agentSignIn(ctx, ti, agentID)
	require.NoError(t, err)
	require.True(t, result.Complete)
	require.Len(t, result.Admissions, 1)
	require.Equal(t, channelOne, result.Admissions[0].Subject)
	require.Empty(t, result.Admissions[0].ProjectID)
	require.Empty(t, result.Admissions[0].ProjectSlug)

	none, err := agentSignIn(ctx, ti, newAgent(t, ctx, ti, "unassigned"))
	require.NoError(t, err)
	require.True(t, none.Complete)
	require.Empty(t, none.Admissions)
}

func TestAgentSignIn_MarksADormantWildcardRule(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	issuer := onlyIssuer(t, registerAnthropic(t, ctx, ti, true).Issuers)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	_, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), agentID)
	require.NoError(t, err)
	_, err = testrepo.New(ti.conn).SetWorkloadIssuerWildcardAdmissionForTest(ctx, testrepo.SetWorkloadIssuerWildcardAdmissionForTestParams{
		AllowWildcardAdmission: false,
		OrganizationID:         ti.orgID,
		ProjectID:              uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ID:                     uuid.MustParse(issuer.ID),
	})
	require.NoError(t, err)

	result, err := agentSignIn(ctx, ti, agentID)
	require.NoError(t, err)
	require.Len(t, result.Admissions, 1)
	require.False(t, result.Admissions[0].WildcardActive)
}

func TestAgentSignIn_AnAPIKeySeesOnlyItsProjectAndSaysSo(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{OrganizationID: ti.orgID, Name: "Other project", Slug: "other-project"})
	require.NoError(t, err)
	_, err = admitInProject(ctx, ti, &other.Slug, channelOne, workloadidentity.MatchKindExact, agentID)
	require.NoError(t, err)

	result, err := agentSignIn(asAPIKey(t, ctx), ti, agentID)
	require.NoError(t, err)
	require.False(t, result.Complete)
	require.Empty(t, result.Admissions)
}

func TestAgentSignIn_RequiresWorkloadRead(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	_, err := agentSignIn(withScopes(t, ctx, ti, authz.ScopeAgentRead), ti, agentID)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestAgentSignIn_RequiresReadingTheAgent(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	_, err := admit(t, ctx, ti, channelOne, string(workloadidentity.MatchKindExact), agentID)
	require.NoError(t, err)

	otherUser := "user_" + uuid.NewString()
	_, err = usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{ID: otherUser, Email: otherUser + "@example.com", DisplayName: "Other owner"})
	require.NoError(t, err)
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{OrganizationID: ti.orgID, UserID: conv.ToPGText(otherUser)})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(ti.conn).SetAgentOwnerFixture(ctx, testrepo.SetAgentOwnerFixtureParams{OwnerUserID: otherUser, OrganizationID: ti.orgID, ID: agentID}))
	seedSubjectAssignmentGrant(t, ctx, ti, authz.ScopeWorkloadRead, ti.orgID)

	principals, err := authz.ResolveUserPrincipals(ctx, ti.conn, ti.orgID, ti.userID)
	require.NoError(t, err)
	grants, err := authz.LoadGrants(ctx, ti.conn, ti.orgID, principals)
	require.NoError(t, err)
	require.False(t, authz.GrantsSatisfy(grants, authz.Check{Scope: authz.ScopeAgentRead, ResourceKind: authz.ResourceKindAgent, ResourceID: agentID.String()}))

	_, err = agentSignIn(withScopes(t, ctx, ti, authz.ScopeWorkloadRead), ti, agentID)
	requireOopsCode(t, err, oops.CodeForbidden)

	seedSubjectAssignmentGrant(t, ctx, ti, authz.ScopeAgentRead, agentID.String())
	result, err := agentSignIn(withScopes(t, ctx, ti, authz.ScopeWorkloadRead, authz.ScopeAgentRead), ti, agentID)
	require.NoError(t, err)
	require.Len(t, result.Admissions, 1)
}

func TestAgentSignIn_LeavesOutADeletedProjectsRules(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{OrganizationID: ti.orgID, Name: "Other project", Slug: "other-project"})
	require.NoError(t, err)
	_, err = admitInProject(ctx, ti, &other.Slug, channelOne, workloadidentity.MatchKindExact, agentID)
	require.NoError(t, err)
	_, err = admit(t, ctx, ti, fleetStem+"agent-222", string(workloadidentity.MatchKindExact), agentID)
	require.NoError(t, err)

	_, err = projectsrepo.New(ti.conn).DeleteProject(ctx, other.ID)
	require.NoError(t, err)

	result, err := agentSignIn(ctx, ti, agentID)
	require.NoError(t, err)
	require.Len(t, result.Admissions, 1)
	require.Empty(t, result.Admissions[0].ProjectID)
}

func TestAgentSignIn_MarksAProjectRuleItsOwnIssuerOverrides(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	_, err := admitInProject(ctx, ti, selectedProject(t, ctx, ti), channelOne, workloadidentity.MatchKindExact, agentID)
	require.NoError(t, err)
	_, err = admit(t, ctx, ti, fleetStem+"agent-222", string(workloadidentity.MatchKindExact), agentID)
	require.NoError(t, err)

	shadowedBy := func() map[string]bool {
		result, err := agentSignIn(ctx, ti, agentID)
		require.NoError(t, err)
		bySubject := map[string]bool{}
		for _, admission := range result.Admissions {
			bySubject[admission.Subject] = admission.Shadowed
		}
		return bySubject
	}
	require.Equal(t, map[string]bool{channelOne: false, fleetStem + "agent-222": false}, shadowedBy())

	// Assertions in the project now resolve to its own issuer, which has no rule.
	registerNamed(t, ctx, ti, "Project Claude Tag", anthropicIssuer, true)
	require.Equal(t, map[string]bool{channelOne: true, fleetStem + "agent-222": false}, shadowedBy())
}

func TestAgentSignIn_ShadowsOnlyInTheProjectWhoseIssuerMatches(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{OrganizationID: ti.orgID, Name: "Other project", Slug: "other-project"})
	require.NoError(t, err)
	_, err = admitInProject(ctx, ti, selectedProject(t, ctx, ti), channelOne, workloadidentity.MatchKindExact, agentID)
	require.NoError(t, err)
	_, err = admitInProject(ctx, ti, &other.Slug, channelOne, workloadidentity.MatchKindExact, agentID)
	require.NoError(t, err)

	// The other project trusts a different URL, which no Claude Tag token resolves to.
	_, err = ti.service.RegisterIssuer(ctx, &gen.RegisterIssuerPayload{Name: "GitHub", Issuer: githubIssuer, JwksURI: githubJWKS, ProjectScoped: true, ProjectSlugInput: &other.Slug})
	require.NoError(t, err)
	registerNamed(t, ctx, ti, "Project Claude Tag", anthropicIssuer+"/", true)

	result, err := agentSignIn(ctx, ti, agentID)
	require.NoError(t, err)
	byProject := map[string]bool{}
	for _, admission := range result.Admissions {
		byProject[admission.ProjectID] = admission.Shadowed
	}
	require.Equal(t, map[string]bool{ti.projectID.String(): true, other.ID.String(): false}, byProject)
}
