package access

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	envrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	skillsrepo "github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// storePendingRequest stores a pending request from the plain member the way
// a request filed before the current selector rules was stored.
func storePendingRequest(t *testing.T, ti *testInstance, orgID string, scope authz.Scope, resourceID string) string {
	t.Helper()
	selector, err := json.Marshal(authz.NewSelector(scope, resourceID))
	require.NoError(t, err)
	row, err := repo.New(ti.conn).InsertAccessRequest(t.Context(), repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(scope),
		Selector:        selector,
		ResourceName:    pgtype.Text{String: "", Valid: false},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	return row.ID.String()
}

func TestAccessRequest_GatewayTargetsCanBeRequested(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Gateway Project",
		Slug:           "gateway-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	gatewayID := uuid.New()
	_, err = testrepo.New(ti.conn).CreateMCPGatewayFixture(ctx, testrepo.CreateMCPGatewayFixtureParams{
		ID:             gatewayID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Requested Gateway",
	})
	require.NoError(t, err)

	file := func(scope authz.Scope) (*gen.RequestAccessResult, error) {
		return ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
			Scope: string(scope), ResourceID: new(gatewayID.String()), ResourceName: nil,
			Message: nil, SessionToken: nil, ApikeyToken: nil,
		})
	}
	for _, scope := range []authz.Scope{authz.ScopeMCPRead, authz.ScopeMCPWrite, authz.ScopeMCPConnect} {
		filed, err := file(scope)
		require.NoError(t, err)
		require.Equal(t, gatewayID.String(), filed.Request.Selector.ResourceID)
	}

	stored := storePendingRequest(t, ti, orgID, authz.ScopeMCPWrite, gatewayID.String())
	approved, err := decideAs(ctx, ti, orgID, stored, accessRequestAdminID, true)
	require.NoError(t, err)
	require.Equal(t, AccessRequestStatusApproved, approved.Status)

	// The approval opens the check the gateway management routes make.
	principals, err := authz.ResolveUserPrincipals(ctx, ti.conn, orgID, accessRequestNonAdminID)
	require.NoError(t, err)
	grants, err := authz.LoadGrants(ctx, ti.conn, orgID, principals)
	require.NoError(t, err)
	allowed, err := authz.GrantsAuthorize(grants, authz.MCPServer(authz.MCPServerIDOf(gatewayID), authz.ProjectIDOf(project.ID)).Write())
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestAccessRequest_SkillWriteTargetsAProject(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Skill Write Project",
		Slug:           "skill-write-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	skill, err := skillsrepo.New(ti.conn).CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID:   project.ID,
		Name:        "write-target-" + uuid.NewString()[:8],
		DisplayName: "Write Target",
		Summary:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	file := func(scope authz.Scope, resourceID string) (*gen.RequestAccessResult, error) {
		return ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
			Scope: string(scope), ResourceID: new(resourceID), ResourceName: nil,
			Message: nil, SessionToken: nil, ApikeyToken: nil,
		})
	}
	_, err = file(authz.ScopeSkillWrite, skill.ID.String())
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = file(authz.ScopeSkillRead, skill.ID.String())
	require.NoError(t, err, "one skill can be asked for to read")

	stored := storePendingRequest(t, ti, orgID, authz.ScopeSkillWrite, skill.ID.String())
	_, err = decideAs(ctx, ti, orgID, stored, accessRequestAdminID, true)
	requireOopsCode(t, err, oops.CodeBadRequest)

	onProject := storePendingRequest(t, ti, orgID, authz.ScopeSkillWrite, project.ID.String())
	approved, err := decideAs(ctx, ti, orgID, onProject, accessRequestAdminID, true)
	require.NoError(t, err)
	require.Equal(t, AccessRequestStatusApproved, approved.Status)

	// The approval opens the check every skill write route makes.
	principals, err := authz.ResolveUserPrincipals(ctx, ti.conn, orgID, accessRequestNonAdminID)
	require.NoError(t, err)
	grants, err := authz.LoadGrants(ctx, ti.conn, orgID, principals)
	require.NoError(t, err)
	allowed, err := authz.GrantsAuthorize(grants, authz.Skills(authz.ProjectIDOf(project.ID)).Write())
	require.NoError(t, err)
	require.True(t, allowed)
}

func TestAccessRequest_CompletedRequestsStoreTheResolvedName(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Completed Label Project",
		Slug:           "completed-label-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	env, err := envrepo.New(ti.conn).CreateEnvironment(ctx, envrepo.CreateEnvironmentParams{
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Completed Label Env",
		Slug:           "completed-label-env-" + uuid.NewString()[:8],
		Description:    conv.PtrToPGText(nil),
	})
	require.NoError(t, err)
	toolsetID := uuid.New()
	_, err = testrepo.New(ti.conn).CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             toolsetID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Completed Label Server",
		Slug:           "completed-label-" + toolsetID.String()[:8],
	})
	require.NoError(t, err)

	// The member may read neither target, so their own views show ids.
	memberAuth := *authCtx
	memberAuth.UserID = accessRequestNonAdminID
	memberAuth.Email = new(accessRequestMemberEmail)
	memberCtx := contextvalues.SetAuthContext(ctx, &memberAuth)
	memberCtx = authztest.WithExactGrants(t, memberCtx, authz.NewGrant(authz.ScopeOrgRead, orgID))

	device, _, err := ti.service.RequestAccessFromDevice(memberCtx, &memberAuth, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeMCPConnect), ResourceID: new(toolsetID.String()), ResourceName: nil,
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	_, err = decideAs(ctx, ti, orgID, device.Request.ID, accessRequestAdminID, false)
	require.NoError(t, err)

	// The decision stores the target's name. mcp:connect views show the live
	// name instead, so this reads the row of a request stored without a label.
	unlabelled := storePendingRequest(t, ti, orgID, authz.ScopeMCPConnect, toolsetID.String())
	_, err = decideAs(ctx, ti, orgID, unlabelled, accessRequestAdminID, false)
	require.NoError(t, err)
	row, err := repo.New(ti.conn).GetAccessRequest(ctx, repo.GetAccessRequestParams{OrganizationID: orgID, ID: uuid.MustParse(unlabelled)})
	require.NoError(t, err)
	require.Equal(t, "Completed Label Server", row.AccessRequest.ResourceName.String)

	withdrawn, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeEnvironmentWrite), ResourceID: new(env.ID.String()), ResourceName: nil,
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, env.ID.String(), *withdrawn.Request.ResourceName)
	_, err = ti.service.WithdrawAccessRequest(memberCtx, &gen.WithdrawAccessRequestPayload{ID: withdrawn.Request.ID, SessionToken: nil})
	require.NoError(t, err)

	// An administrator who may read both targets sees their names.
	list, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: nil, Mine: false})
	require.NoError(t, err)
	labels := make(map[string]string, len(list.Requests))
	for _, request := range list.Requests {
		labels[request.ID] = *request.ResourceName
	}
	require.Equal(t, "Completed Label Server", labels[device.Request.ID])
	require.Equal(t, "Completed Label Env", labels[withdrawn.Request.ID])

	// The member sees ids.
	mine, err := ti.service.ListAccessRequests(memberCtx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: nil, Mine: true})
	require.NoError(t, err)
	for _, request := range mine.Requests {
		require.NotContains(t, []string{"Completed Label Server", "Completed Label Env"}, *request.ResourceName)
	}
}

func TestAccessRequest_MCPManagementApprovalNeedsALiveTarget(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	for _, resourceID := range []string{uuid.NewString(), "not-a-resource-id"} {
		stored := storePendingRequest(t, ti, orgID, authz.ScopeMCPWrite, resourceID)
		_, err := decideAs(ctx, ti, orgID, stored, accessRequestAdminID, true)
		requireOopsCode(t, err, oops.CodeBadRequest)

		row, err := repo.New(ti.conn).GetAccessRequest(ctx, repo.GetAccessRequestParams{OrganizationID: orgID, ID: uuid.MustParse(stored)})
		require.NoError(t, err)
		require.Equal(t, AccessRequestStatusPending, row.AccessRequest.Status)
		require.False(t, row.AccessRequest.TemporaryGrantID.Valid)
	}
}

func TestAccessRequest_RequestsOutsideTheFilingRulesKeepTheirTargetsName(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Earlier Rules Project",
		Slug:           "earlier-rules-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	skill, err := skillsrepo.New(ti.conn).CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID:   project.ID,
		Name:        "earlier-rules-" + uuid.NewString()[:8],
		DisplayName: "Earlier Rules Skill",
		Summary:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, accessRequestAdminID), string(authz.ScopeSkillRead), project.ID.String())
	skillRequest := storePendingRequest(t, ti, orgID, authz.ScopeSkillWrite, skill.ID.String())

	labels := func() map[string]string {
		t.Helper()
		list, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: nil, Mine: false})
		require.NoError(t, err)
		out := make(map[string]string, len(list.Requests))
		for _, request := range list.Requests {
			out[request.ID] = *request.ResourceName
		}
		return out
	}
	pending := labels()
	require.Equal(t, "Earlier Rules Skill", pending[skillRequest])
	slackLabel, err := AccessRequestResourceLabel(ctx, ti.conn, orgID, authz.ScopeSkillWrite, authz.NewSelector(authz.ScopeSkillWrite, skill.ID.String()), AccessRequestStatusPending, pgtype.Text{String: "", Valid: false}, accessRequestAdminID)
	require.NoError(t, err)
	require.Equal(t, "Earlier Rules Skill", slackLabel, "the pending Slack label names the skill")

	_, err = decideAs(ctx, ti, orgID, skillRequest, accessRequestAdminID, false)
	require.NoError(t, err)
	completed := labels()
	require.Equal(t, "Earlier Rules Skill", completed[skillRequest])
}
