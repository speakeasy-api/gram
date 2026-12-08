package access

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/access/repo"
	assistantsrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	envrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/feature"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	skillsrepo "github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	accessRequestAdminID     = "local_second_admin"
	accessRequestNonAdminID  = "local_plain_member"
	accessRequestAdminEmail  = "second-admin@example.com"
	accessRequestMemberEmail = "member@example.com"
)

// newAccessRequestService is the access service with the access requests
// rollout on, a second administrator who can decide the signed-in member's
// requests, and a member who is not an administrator.
func newAccessRequestService(t *testing.T) (context.Context, *testInstance, string) {
	t.Helper()
	ctx, ti := newTestAccessService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgID := authCtx.ActiveOrganizationID

	flags := &feature.InMemory{}
	flags.SetFlag(feature.FlagAccessRequests, orgID, true)
	ti.service.WithFeatures(flags)

	seedConnectedUser(t, ctx, ti.conn, orgID, accessRequestAdminID, accessRequestAdminEmail, "Second Admin", "user_second_admin", "membership_second_admin")
	seedRole(t, ctx, ti.conn, orgID, mockSystemRole("role_admin", "Admin", "admin"))
	seedRoleAssignment(t, ctx, ti.conn, orgID, accessRequestAdminID, mockMember("", "membership_second_admin", "user_second_admin", "admin"))
	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, accessRequestAdminID), string(authz.ScopeOrgAdmin), orgID)
	seedConnectedUser(t, ctx, ti.conn, orgID, accessRequestNonAdminID, accessRequestMemberEmail, "Plain Member", "user_plain_member", "membership_plain_member")

	return ctx, ti, orgID
}

func requestChatRead(t *testing.T, ctx context.Context, ti *testInstance) *gen.RequestAccessResult {
	t.Helper()
	result, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeChatRead),
		ResourceID:   nil,
		ResourceName: nil,
		Message:      new("Investigating a reported session"),
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	return result
}

func decideAs(ctx context.Context, ti *testInstance, orgID, requestID, deciderID string, approve bool) (*gen.AccessRequest, error) {
	return ti.service.DecideAccessRequestAs(ctx, DecideAccessRequestInput{
		OrganizationID: orgID,
		RequestID:      uuid.MustParse(requestID),
		DeciderUserID:  deciderID,
		DeciderEmail:   new(accessRequestAdminEmail),
		Approve:        approve,
		GrantExpiresAt: inOneHour(),
		Via:            AccessRequestDecidedViaSlack,
	})
}

func TestAccessRequest_NotStoredWithoutRollout(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAccessService(t)

	result := requestChatRead(t, ctx, ti)
	require.Nil(t, result.Request, "without the rollout requestAccess only emails")

	_, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: nil, Mine: false})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestAccessRequest_StoredOnceWhilePending(t *testing.T) {
	t.Parallel()
	ctx, ti, _ := newAccessRequestService(t)
	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAccessRequestCreate)
	require.NoError(t, err)

	first := requestChatRead(t, ctx, ti)
	require.NotNil(t, first.Request)
	require.Equal(t, AccessRequestStatusPending, first.Request.Status)
	require.Equal(t, string(authz.ScopeChatRead), first.Request.Scope)
	require.Equal(t, authz.WildcardResource, first.Request.Selector.ResourceID)
	require.Equal(t, "Investigating a reported session", *first.Request.Message)
	require.Equal(t, 1, first.SentToCount, "the second administrator is emailed")
	require.Contains(t, ti.emailSender.Sent()[0].DataVariables["manage_access_link"], "request="+first.Request.ID)

	second := requestChatRead(t, ctx, ti)
	require.Equal(t, first.Request.ID, second.Request.ID, "asking again returns the pending request")
	require.Zero(t, second.SentToCount, "nobody is notified twice")
	require.Len(t, ti.emailSender.Sent(), 1)

	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAccessRequestCreate)
	require.NoError(t, err)
	require.Equal(t, before+1, after)
}

func TestAccessRequest_DisabledEmailDoesNotCountAsSent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		store bool
	}{
		{name: "stored", store: true},
		{name: "email only", store: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti, orgID := newAccessRequestService(t)
			flags := &feature.InMemory{}
			flags.SetFlag(feature.FlagAccessRequests, orgID, tc.store)
			ti.service.WithFeatures(flags)
			ti.service.email = email.NewService(ti.service.logger, ti.emailSender, nil, false)

			result := requestChatRead(t, ctx, ti)
			require.Zero(t, result.SentToCount)
			if tc.store {
				require.NotNil(t, result.Request)
				require.Equal(t, AccessRequestStatusPending, result.Request.Status)
			} else {
				require.Nil(t, result.Request)
			}
			require.Empty(t, ti.emailSender.Attempts())
		})
	}
}

func TestAccessRequest_RefusesScopesThatCannotBeGivenTemporarily(t *testing.T) {
	t.Parallel()
	ctx, ti, _ := newAccessRequestService(t)

	_, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeOrgAdmin),
		ResourceID:   nil,
		ResourceName: nil,
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.Empty(t, ti.emailSender.Sent())
}

func TestAccessRequest_ApproveGivesTemporaryGrant(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	request := requestChatRead(t, ctx, ti).Request
	approvals, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAccessRequestApprove)
	require.NoError(t, err)
	grants, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAccessGrantCreateTemporary)
	require.NoError(t, err)

	decided, err := decideAs(ctx, ti, orgID, request.ID, accessRequestAdminID, true)
	require.NoError(t, err)
	require.Equal(t, AccessRequestStatusApproved, decided.Status)
	require.Equal(t, string(AccessRequestDecidedViaSlack), *decided.DecidedVia)
	require.Equal(t, accessRequestAdminID, *decided.DecidedByUserID)
	require.Equal(t, "Second Admin", *decided.DecidedByName)
	require.NotNil(t, decided.TemporaryGrantID)
	require.NotNil(t, decided.GrantExpiresAt)

	held, err := ti.service.ListTemporaryGrants(ctx, &gen.ListTemporaryGrantsPayload{SessionToken: nil, PrincipalUrn: userPrincipalURN(authCtx.UserID), IncludeExpired: false})
	require.NoError(t, err)
	require.Len(t, held.Grants, 1)
	require.Equal(t, *decided.TemporaryGrantID, held.Grants[0].ID)
	require.Equal(t, string(authz.ScopeChatRead), held.Grants[0].Scope)

	afterApprovals, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAccessRequestApprove)
	require.NoError(t, err)
	require.Equal(t, approvals+1, afterApprovals)
	afterGrants, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAccessGrantCreateTemporary)
	require.NoError(t, err)
	require.Equal(t, grants+1, afterGrants, "the grant is audited like any temporary grant")

	_, err = decideAs(ctx, ti, orgID, request.ID, accessRequestAdminID, false)
	require.ErrorIs(t, err, ErrAccessRequestNotPending, "a decided request cannot be decided again")

	again := requestChatRead(t, ctx, ti)
	require.NotEqual(t, request.ID, again.Request.ID, "a decided request does not block a new one")
}

func TestAccessRequest_ApproveResolvesTheRequestersMatchingDenials(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	requester := userPrincipalURN(authCtx.UserID)
	request := requestChatRead(t, ctx, ti).Request

	answered := insertChatReadDenial(t, ti, orgID, requester, uuid.NewString())
	otherPerson := insertChatReadDenial(t, ti, orgID, userPrincipalURN(accessRequestNonAdminID), uuid.NewString())
	otherScope := uuid.NewString()
	insertCHChallengeRow(t, ti, orgID, otherScope, "deny", requester, string(authz.ScopeLogRead), authz.ResourceKindProject, uuid.NewString(), nil, nil)

	_, err := decideAs(ctx, ti, orgID, request.ID, accessRequestAdminID, true)
	require.NoError(t, err)

	resolutions, err := repo.New(ti.conn).ListChallengeResolutions(ctx, repo.ListChallengeResolutionsParams{
		OrganizationID: orgID,
		ChallengeIds:   []string{answered, otherPerson, otherScope},
	})
	require.NoError(t, err)
	require.Len(t, resolutions, 1, "only the requester's denial of the approved access is resolved")
	require.Equal(t, answered, resolutions[0].ChallengeID)
	require.Equal(t, "temporary_grant", resolutions[0].ResolutionType)

	stored, err := repo.New(ti.conn).GetAccessRequest(ctx, repo.GetAccessRequestParams{OrganizationID: orgID, ID: uuid.MustParse(request.ID)})
	require.NoError(t, err)
	require.Equal(t, []string{answered}, stored.AccessRequest.ChallengeIds)
}

func TestAccessRequest_DenyGivesNoAccess(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	request := requestChatRead(t, ctx, ti).Request

	decided, err := decideAs(ctx, ti, orgID, request.ID, accessRequestAdminID, false)
	require.NoError(t, err)
	require.Equal(t, AccessRequestStatusDenied, decided.Status)
	require.Nil(t, decided.TemporaryGrantID)

	held, err := ti.service.ListTemporaryGrants(ctx, &gen.ListTemporaryGrantsPayload{SessionToken: nil, PrincipalUrn: userPrincipalURN(authCtx.UserID), IncludeExpired: true})
	require.NoError(t, err)
	require.Empty(t, held.Grants)
}

func TestAccessRequest_DeciderRules(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	request := requestChatRead(t, ctx, ti).Request

	_, err := ti.service.DecideAccessRequest(ctx, &gen.DecideAccessRequestPayload{SessionToken: nil, ID: request.ID, Approve: true, ExpiresAt: new(inOneHour())})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = decideAs(ctx, ti, orgID, request.ID, accessRequestNonAdminID, true)
	require.ErrorIs(t, err, ErrAccessRequestNotAdmin)

	_, err = decideAs(ctx, ti, orgID, uuid.NewString(), accessRequestAdminID, true)
	require.ErrorIs(t, err, ErrAccessRequestNotFound)

	memberCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgRead, orgID))
	_, err = ti.service.DecideAccessRequest(memberCtx, &gen.DecideAccessRequestPayload{SessionToken: nil, ID: request.ID, Approve: false, ExpiresAt: nil})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.DecideAccessRequest(ctx, &gen.DecideAccessRequestPayload{SessionToken: nil, ID: request.ID, Approve: true, ExpiresAt: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestAccessRequest_ApprovalKeepsTemporaryGrantLimits(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	request := requestChatRead(t, ctx, ti).Request

	_, err := ti.service.DecideAccessRequestAs(ctx, DecideAccessRequestInput{
		OrganizationID: orgID,
		RequestID:      uuid.MustParse(request.ID),
		DeciderUserID:  accessRequestAdminID,
		DeciderEmail:   nil,
		Approve:        true,
		GrantExpiresAt: time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339),
		Via:            AccessRequestDecidedViaDashboard,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)

	current, err := ti.service.GetAccessRequest(ctx, orgID, uuid.MustParse(request.ID))
	require.NoError(t, err)
	require.Equal(t, AccessRequestStatusPending, current.Status, "a refused approval leaves the request pending")
}

func TestAccessRequest_Withdraw(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	request := requestChatRead(t, ctx, ti).Request

	withdrawn, err := ti.service.WithdrawAccessRequest(ctx, &gen.WithdrawAccessRequestPayload{SessionToken: nil, ID: request.ID})
	require.NoError(t, err)
	require.Equal(t, AccessRequestStatusWithdrawn, withdrawn.Status)

	_, err = ti.service.WithdrawAccessRequest(ctx, &gen.WithdrawAccessRequestPayload{SessionToken: nil, ID: request.ID})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = decideAs(ctx, ti, orgID, request.ID, accessRequestAdminID, true)
	require.ErrorIs(t, err, ErrAccessRequestNotPending)
}

func TestAccessRequest_List(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	request := requestChatRead(t, ctx, ti).Request

	all, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: new(AccessRequestStatusPending), Mine: false})
	require.NoError(t, err)
	require.Len(t, all.Requests, 1)
	require.Equal(t, request.ID, all.Requests[0].ID)

	none, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: new(AccessRequestStatusApproved), Mine: false})
	require.NoError(t, err)
	require.Empty(t, none.Requests)

	// A member who is not an administrator only sees their own requests, not
	// another person's.
	otherSelector, err := json.Marshal(authz.NewSelector(authz.ScopeChatRead, authz.WildcardResource))
	require.NoError(t, err)
	_, err = repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestAdminID,
		Scope:           string(authz.ScopeChatRead),
		Selector:        otherSelector,
		ResourceName:    pgtype.Text{String: "", Valid: false},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	memberCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgRead, orgID))
	own, err := ti.service.ListAccessRequests(memberCtx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: nil, Mine: false})
	require.NoError(t, err)
	require.Len(t, own.Requests, 1)
	require.Equal(t, request.ID, own.Requests[0].ID)

	// An administrator sees everyone's requests.
	adminCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, orgID))
	everyone, err := ti.service.ListAccessRequests(adminCtx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: nil, Mine: false})
	require.NoError(t, err)
	require.Len(t, everyone.Requests, 2)

	_, err = ti.service.WithdrawAccessRequest(ctx, &gen.WithdrawAccessRequestPayload{SessionToken: nil, ID: request.ID})
	require.NoError(t, err)
	withdrawn, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: new(AccessRequestStatusWithdrawn), Mine: true})
	require.NoError(t, err)
	require.Len(t, withdrawn.Requests, 1)
	require.Equal(t, request.ID, withdrawn.Requests[0].ID)
}

func TestAccessRequest_DerivesWildcardResourceLabel(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	result, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeChatRead),
		ResourceID:   nil,
		ResourceName: new("Single chat label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.NotNil(t, result.Request)
	require.Equal(t, authz.WildcardResource, result.Request.Selector.ResourceID)
	require.NotNil(t, result.Request.ResourceName)
	require.Equal(t, AccessRequestWildcardLabel, *result.Request.ResourceName)

	stored, err := repo.New(ti.conn).GetAccessRequest(ctx, repo.GetAccessRequestParams{
		OrganizationID: orgID,
		ID:             uuid.MustParse(result.Request.ID),
	})
	require.NoError(t, err)
	require.Equal(t, AccessRequestWildcardLabel, stored.AccessRequest.ResourceName.String)

	// An explicit wildcard resource_id also receives the wildcard label.
	explicitWildcard, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeLogRead),
		ResourceID:   new(authz.WildcardResource),
		ResourceName: new("Single project label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.NotNil(t, explicitWildcard.Request)
	require.Equal(t, authz.WildcardResource, explicitWildcard.Request.Selector.ResourceID)
	require.NotNil(t, explicitWildcard.Request.ResourceName)
	require.Equal(t, AccessRequestWildcardLabel, *explicitWildcard.Request.ResourceName)

	// Existing rows with a wildcard selector always render as Every resource.
	legacySelector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPRead, authz.WildcardResource))
	require.NoError(t, err)
	legacyRow, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(authz.ScopeMCPRead),
		Selector:        legacySelector,
		ResourceName:    pgtype.Text{String: "Stale stored label", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	listed, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{
		SessionToken: nil,
		Status:       new(AccessRequestStatusPending),
		Mine:         false,
	})
	require.NoError(t, err)
	require.Len(t, listed.Requests, 3)
	for _, req := range listed.Requests {
		require.NotNil(t, req.ResourceName)
		require.Equal(t, AccessRequestWildcardLabel, *req.ResourceName)
	}

	legacyView, err := ti.service.GetAccessRequest(ctx, orgID, legacyRow.ID)
	require.NoError(t, err)
	require.NotNil(t, legacyView.ResourceName)
	require.Equal(t, AccessRequestWildcardLabel, *legacyView.ResourceName)

	decided, err := decideAs(ctx, ti, orgID, result.Request.ID, accessRequestAdminID, true)
	require.NoError(t, err)
	require.NotNil(t, decided.ResourceName)
	require.Equal(t, AccessRequestWildcardLabel, *decided.ResourceName)
}

func TestAccessRequest_DerivesConcreteResourceLabel(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Billing Project",
		Slug:           "billing-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	toolsetID := uuid.New()
	_, err = testrepo.New(ti.conn).CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             toolsetID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Linear MCP",
		Slug:           "linear-" + toolsetID.String()[:8],
	})
	require.NoError(t, err)

	env, err := envrepo.New(ti.conn).CreateEnvironment(ctx, envrepo.CreateEnvironmentParams{
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Production Env",
		Slug:           "prod-" + uuid.NewString()[:8],
		Description:    conv.PtrToPGText(nil),
	})
	require.NoError(t, err)

	cases := []struct {
		name       string
		scope      authz.Scope
		resourceID string
		wantLabel  string
	}{
		{
			name:       "project resource",
			scope:      authz.ScopeLogRead,
			resourceID: project.ID.String(),
			wantLabel:  "Billing Project",
		},
		{
			name:       "mcp resource",
			scope:      authz.ScopeMCPWrite,
			resourceID: toolsetID.String(),
			wantLabel:  "Linear MCP",
		},
		{
			name:       "environment resource",
			scope:      authz.ScopeEnvironmentWrite,
			resourceID: env.ID.String(),
			wantLabel:  "Production Env",
		},
		{
			name:       "project collection for skill scope",
			scope:      authz.ScopeSkillWrite,
			resourceID: project.ID.String(),
			wantLabel:  "Billing Project",
		},
		{
			name:       "organization resource",
			scope:      authz.ScopeOrgRead,
			resourceID: orgID,
			wantLabel:  "Local Dev Org",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
				Scope:        string(tc.scope),
				ResourceID:   new(tc.resourceID),
				ResourceName: new("Unrelated label"),
				Message:      nil,
				SessionToken: nil,
				ApikeyToken:  nil,
			})
			require.NoError(t, err)
			require.NotNil(t, result.Request)
			require.NotNil(t, result.Request.ResourceName)
			require.Equal(t, tc.wantLabel, *result.Request.ResourceName)

			stored, err := repo.New(ti.conn).GetAccessRequest(ctx, repo.GetAccessRequestParams{
				OrganizationID: orgID,
				ID:             uuid.MustParse(result.Request.ID),
			})
			require.NoError(t, err)
			require.Equal(t, tc.wantLabel, stored.AccessRequest.ResourceName.String)
		})
	}
}

func TestAccessRequest_RefusesUnresolvedOrOtherOrgResource(t *testing.T) {
	t.Parallel()
	ctx, ti, _ := newAccessRequestService(t)

	otherOrgID := "other-org-" + uuid.NewString()
	seedOrganization(t, ctx, ti.conn, otherOrgID)
	otherProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Other Org Project",
		Slug:           "other-" + uuid.NewString()[:8],
		OrganizationID: otherOrgID,
	})
	require.NoError(t, err)
	otherToolsetID := uuid.New()
	_, err = testrepo.New(ti.conn).CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             otherToolsetID,
		OrganizationID: otherOrgID,
		ProjectID:      otherProject.ID,
		Name:           "Other Org MCP",
		Slug:           "other-mcp-" + otherToolsetID.String()[:8],
	})
	require.NoError(t, err)
	otherEnv, err := envrepo.New(ti.conn).CreateEnvironment(ctx, envrepo.CreateEnvironmentParams{
		OrganizationID: otherOrgID,
		ProjectID:      otherProject.ID,
		Name:           "Other Org Env",
		Slug:           "other-env-" + uuid.NewString()[:8],
		Description:    conv.PtrToPGText(nil),
	})
	require.NoError(t, err)

	cases := []struct {
		name       string
		scope      authz.Scope
		resourceID string
		wantCode   oops.Code
	}{
		{
			name:       "other org project",
			scope:      authz.ScopeLogRead,
			resourceID: otherProject.ID.String(),
			wantCode:   oops.CodeNotFound,
		},
		{
			name:       "other org mcp server",
			scope:      authz.ScopeMCPWrite,
			resourceID: otherToolsetID.String(),
			wantCode:   oops.CodeNotFound,
		},
		{
			name:       "other org environment",
			scope:      authz.ScopeEnvironmentWrite,
			resourceID: otherEnv.ID.String(),
			wantCode:   oops.CodeNotFound,
		},
		{
			name:       "other org id",
			scope:      authz.ScopeOrgRead,
			resourceID: otherOrgID,
			wantCode:   oops.CodeNotFound,
		},
		{
			name:       "unknown uuid",
			scope:      authz.ScopeMCPConnect,
			resourceID: uuid.NewString(),
			wantCode:   oops.CodeNotFound,
		},
		{
			name:       "malformed resource id",
			scope:      authz.ScopeMCPConnect,
			resourceID: "not-a-uuid",
			wantCode:   oops.CodeBadRequest,
		},
		{
			name:       "nil uuid",
			scope:      authz.ScopeEnvironmentWrite,
			resourceID: uuid.Nil.String(),
			wantCode:   oops.CodeBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
				Scope:        string(tc.scope),
				ResourceID:   new(tc.resourceID),
				ResourceName: new("Any label"),
				Message:      nil,
				SessionToken: nil,
				ApikeyToken:  nil,
			})
			requireOopsCode(t, err, tc.wantCode)
			require.Empty(t, ti.emailSender.Sent())
		})
	}
}

func TestAccessRequest_ConcreteChatUsesSessionIDLabel(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Sessions Project",
		Slug:           "sessions-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	chatID := uuid.New()
	_, err = testrepo.New(ti.conn).SeedCapturedAgentChatFixture(ctx, testrepo.SeedCapturedAgentChatFixtureParams{
		ID:             chatID,
		ProjectID:      project.ID,
		OrganizationID: orgID,
		UserID:         conv.ToPGText(accessRequestAdminID),
		ExternalChatID: conv.ToPGText("ext-" + chatID.String()),
		Title:          conv.ToPGText("Private session title"),
		Cwd:            conv.PtrToPGText(nil),
		UserAccountID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	require.NoError(t, err)

	result, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeChatRead),
		ResourceID:   new(chatID.String()),
		ResourceName: new("Client label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.NotNil(t, result.Request)
	require.NotNil(t, result.Request.ResourceName)
	require.Equal(t, chatID.String(), *result.Request.ResourceName)

	stored, err := repo.New(ti.conn).GetAccessRequest(ctx, repo.GetAccessRequestParams{
		OrganizationID: orgID,
		ID:             uuid.MustParse(result.Request.ID),
	})
	require.NoError(t, err)
	require.Equal(t, chatID.String(), stored.AccessRequest.ResourceName.String)
}

func TestAccessRequest_WorkloadAcceptsOrgOrWildcardOnly(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	issuerID, err := testrepo.New(ti.conn).CreateWorkloadIssuerFixture(ctx, testrepo.CreateWorkloadIssuerFixtureParams{
		OrganizationID: orgID,
		ProjectID:      uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Name:           "CI Issuer",
		Issuer:         "https://issuer.example.test/" + uuid.NewString(),
		JwksUri:        "https://issuer.example.test/.well-known/jwks.json",
	})
	require.NoError(t, err)

	_, err = ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeWorkloadRead),
		ResourceID:   new(issuerID.String()),
		ResourceName: new("CI Issuer"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)

	orgReq, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeWorkloadRead),
		ResourceID:   new(orgID),
		ResourceName: new("Unrelated label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.NotNil(t, orgReq.Request)
	require.Equal(t, "Local Dev Org", *orgReq.Request.ResourceName)

	wildcardReq, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeWorkloadRead),
		ResourceID:   nil,
		ResourceName: new("Unrelated label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.NotNil(t, wildcardReq.Request)
	require.Equal(t, AccessRequestWildcardLabel, *wildcardReq.Request.ResourceName)

	// A previously stored pending issuer-scoped workload request cannot be approved.
	legacySelector, err := json.Marshal(authz.NewSelector(authz.ScopeWorkloadRead, issuerID.String()))
	require.NoError(t, err)
	legacyWorkload, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(authz.ScopeWorkloadRead),
		Selector:        legacySelector,
		ResourceName:    pgtype.Text{String: "CI Issuer", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	_, err = decideAs(ctx, ti, orgID, legacyWorkload.ID.String(), accessRequestAdminID, true)
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestAccessRequest_PendingConcreteRowsReplaceUnverifiedStoredLabels(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Core Project",
		Slug:           "core-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	toolsetID := uuid.New()
	_, err = testrepo.New(ti.conn).CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             toolsetID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Verified MCP",
		Slug:           "verified-" + toolsetID.String()[:8],
	})
	require.NoError(t, err)

	// Pre-existing pending row with a stale label for a live concrete server.
	liveSelector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPWrite, toolsetID.String()))
	require.NoError(t, err)
	staleLive, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: authCtx.UserID,
		Scope:           string(authz.ScopeMCPWrite),
		Selector:        liveSelector,
		ResourceName:    pgtype.Text{String: "Stale label", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	// Pre-existing pending concrete rows whose target no longer resolves:
	// neither NULL nor an unverified stored string may fall back to "Every resource"
	// or the stale label.
	unresolvedUnnamedID := uuid.NewString()
	unresolvedUnnamedSelector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPRead, unresolvedUnnamedID))
	require.NoError(t, err)
	unresolvedUnnamed, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(authz.ScopeMCPRead),
		Selector:        unresolvedUnnamedSelector,
		ResourceName:    pgtype.Text{String: "", Valid: false},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	unresolvedStaleID := uuid.NewString()
	unresolvedStaleSelector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPConnect, unresolvedStaleID))
	require.NoError(t, err)
	unresolvedStale, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(authz.ScopeMCPConnect),
		Selector:        unresolvedStaleSelector,
		ResourceName:    pgtype.Text{String: "Unverified label", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	// Re-filing the duplicate pending request returns the freshly resolved label.
	refiled, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeMCPWrite),
		ResourceID:   new(toolsetID.String()),
		ResourceName: new("Another label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.Equal(t, staleLive.ID.String(), refiled.Request.ID)
	require.Equal(t, "Verified MCP", *refiled.Request.ResourceName)

	listed, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{
		SessionToken: nil,
		Status:       new(AccessRequestStatusPending),
		Mine:         false,
	})
	require.NoError(t, err)
	byID := make(map[string]*gen.AccessRequest, len(listed.Requests))
	for _, req := range listed.Requests {
		byID[req.ID] = req
	}
	require.Equal(t, "Verified MCP", *byID[staleLive.ID.String()].ResourceName)
	require.Equal(t, unresolvedUnnamedID, *byID[unresolvedUnnamed.ID.String()].ResourceName)
	require.Equal(t, unresolvedStaleID, *byID[unresolvedStale.ID.String()].ResourceName)
}

func TestAccessRequest_ConcreteAgentUsesAgentIDLabel(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	agentID := uuid.New()
	_, err := testrepo.New(ti.conn).CreateAttachmentAgentFixture(ctx, testrepo.CreateAttachmentAgentFixtureParams{
		ID:             agentID,
		OrganizationID: orgID,
		OwnerUserID:    accessRequestAdminID,
		Name:           "Restricted Agent Name",
	})
	require.NoError(t, err)

	result, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeAgentRead),
		ResourceID:   new(agentID.String()),
		ResourceName: new("Client label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.NotNil(t, result.Request)
	require.NotNil(t, result.Request.ResourceName)
	require.Equal(t, agentID.String(), *result.Request.ResourceName)

	stored, err := repo.New(ti.conn).GetAccessRequest(ctx, repo.GetAccessRequestParams{
		OrganizationID: orgID,
		ID:             uuid.MustParse(result.Request.ID),
	})
	require.NoError(t, err)
	require.Equal(t, agentID.String(), stored.AccessRequest.ResourceName.String)
}

func TestAccessRequest_HiddenProjectUsesProjectIDForUnauthorizedViewer(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	hiddenProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Restricted Project Name",
		Slug:           "restricted-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	// Member without project:read submits requests targeting the project both
	// directly (project:read) and as a project collection (log:read).
	memberAuth := *authCtx
	memberAuth.UserID = accessRequestNonAdminID
	memberAuth.Email = new(accessRequestMemberEmail)
	memberCtx := contextvalues.SetAuthContext(ctx, &memberAuth)
	memberCtx = authztest.WithExactGrants(t, memberCtx, authz.NewGrant(authz.ScopeOrgRead, orgID))

	projectReadReq, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeProjectRead),
		ResourceID:   new(hiddenProject.ID.String()),
		ResourceName: new("Client label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.Equal(t, hiddenProject.ID.String(), *projectReadReq.Request.ResourceName)

	logReadReq, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeLogRead),
		ResourceID:   new(hiddenProject.ID.String()),
		ResourceName: new("Client label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.Equal(t, hiddenProject.ID.String(), *logReadReq.Request.ResourceName)

	// Requester listing their own pending requests still sees the project ID.
	ownList, err := ti.service.ListAccessRequests(memberCtx, &gen.ListAccessRequestsPayload{
		SessionToken: nil,
		Status:       new(AccessRequestStatusPending),
		Mine:         true,
	})
	require.NoError(t, err)
	for _, req := range ownList.Requests {
		require.Equal(t, hiddenProject.ID.String(), *req.ResourceName)
	}

	// An administrator who holds project:read sees the project's display name
	// on pending requests.
	adminList, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{
		SessionToken: nil,
		Status:       new(AccessRequestStatusPending),
		Mine:         false,
	})
	require.NoError(t, err)
	adminByID := make(map[string]*gen.AccessRequest, len(adminList.Requests))
	for _, req := range adminList.Requests {
		adminByID[req.ID] = req
	}
	require.Equal(t, "Restricted Project Name", *adminByID[projectReadReq.Request.ID].ResourceName)
	require.Equal(t, "Restricted Project Name", *adminByID[logReadReq.Request.ID].ResourceName)

	// Denying the request keeps the requester-safe ID in the completed snapshot.
	denied, err := decideAs(ctx, ti, orgID, projectReadReq.Request.ID, accessRequestAdminID, false)
	require.NoError(t, err)
	require.Equal(t, hiddenProject.ID.String(), *denied.ResourceName)

	ownDenied, err := ti.service.ListAccessRequests(memberCtx, &gen.ListAccessRequestsPayload{
		SessionToken: nil,
		Status:       new(AccessRequestStatusDenied),
		Mine:         true,
	})
	require.NoError(t, err)
	require.Len(t, ownDenied.Requests, 1)
	require.Equal(t, hiddenProject.ID.String(), *ownDenied.Requests[0].ResourceName)

	// Even when a completed project request carries a stored project display
	// name, a viewer without project:read sees only the project ID.
	storedNameSelector, err := json.Marshal(authz.NewSelector(authz.ScopeLogRead, hiddenProject.ID.String()))
	require.NoError(t, err)
	storedNamedRow, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: authCtx.UserID,
		Scope:           string(authz.ScopeLogRead),
		Selector:        storedNameSelector,
		ResourceName:    pgtype.Text{String: "Restricted Project Name", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	_, err = repo.New(ti.conn).DecideAccessRequest(ctx, repo.DecideAccessRequestParams{
		Status:           AccessRequestStatusDenied,
		ResourceName:     pgtype.Text{String: "Restricted Project Name", Valid: true},
		DecidedByUserID:  pgtype.Text{String: accessRequestAdminID, Valid: true},
		DecidedVia:       pgtype.Text{String: string(AccessRequestDecidedViaDashboard), Valid: true},
		TemporaryGrantID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ChallengeIds:     []string{},
		OrganizationID:   orgID,
		ID:               storedNamedRow.ID,
	})
	require.NoError(t, err)

	adminWithoutProjectRead := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, orgID))
	completedForAdminWithoutProjectRead, err := ti.service.ListAccessRequests(adminWithoutProjectRead, &gen.ListAccessRequestsPayload{
		SessionToken: nil,
		Status:       new(AccessRequestStatusDenied),
		Mine:         false,
	})
	require.NoError(t, err)
	completedByID := make(map[string]*gen.AccessRequest, len(completedForAdminWithoutProjectRead.Requests))
	for _, req := range completedForAdminWithoutProjectRead.Requests {
		completedByID[req.ID] = req
	}
	require.Equal(t, hiddenProject.ID.String(), *completedByID[storedNamedRow.ID.String()].ResourceName)
}

func TestAccessRequest_MCPConnectRejectsBareProjectID(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Connect Project",
		Slug:           "connect-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	toolsetID := uuid.New()
	_, err = testrepo.New(ti.conn).CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             toolsetID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Private MCP Endpoint",
		Slug:           "private-mcp-" + toolsetID.String()[:8],
	})
	require.NoError(t, err)

	// Bare project IDs are rejected for mcp:connect because admission checks the
	// endpoint/toolset resource ID.
	_, err = ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeMCPConnect),
		ResourceID:   new(project.ID.String()),
		ResourceName: new("Connect Project"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)

	// Concrete MCP endpoints remain accepted for mcp:connect.
	connectReq, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeMCPConnect),
		ResourceID:   new(toolsetID.String()),
		ResourceName: new("Unrelated label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.Equal(t, "Private MCP Endpoint", *connectReq.Request.ResourceName)

	// Project-collection scopes such as mcp:write still accept a project ID.
	writeReq, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeMCPWrite),
		ResourceID:   new(project.ID.String()),
		ResourceName: new("Unrelated label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	require.Equal(t, "Connect Project", *writeReq.Request.ResourceName)

	// A previously stored pending bare-project mcp:connect request cannot be approved.
	legacySelector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPConnect, project.ID.String()))
	require.NoError(t, err)
	legacyConnect, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(authz.ScopeMCPConnect),
		Selector:        legacySelector,
		ResourceName:    pgtype.Text{String: "Connect Project", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	_, err = decideAs(ctx, ti, orgID, legacyConnect.ID.String(), accessRequestAdminID, true)
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestAccessRequest_CompletedSnapshotPreservedAndLegacyDecisionSanitized(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Snapshot Project",
		Slug:           "snapshot-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	env, err := envrepo.New(ti.conn).CreateEnvironment(ctx, envrepo.CreateEnvironmentParams{
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Original Env",
		Slug:           "orig-env-" + uuid.NewString()[:8],
		Description:    conv.PtrToPGText(nil),
	})
	require.NoError(t, err)

	req, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeEnvironmentWrite),
		ResourceID:   new(env.ID.String()),
		ResourceName: new("Client label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), string(authz.ScopeProjectRead), authz.WildcardResource)
	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, accessRequestAdminID), string(authz.ScopeProjectRead), authz.WildcardResource)
	approved, err := decideAs(ctx, ti, orgID, req.Request.ID, accessRequestAdminID, true)
	require.NoError(t, err)
	require.Equal(t, "Original Env", *approved.ResourceName)

	// Renaming the environment after approval does not rewrite the completed
	// request's snapshot.
	_, err = envrepo.New(ti.conn).UpdateEnvironment(ctx, envrepo.UpdateEnvironmentParams{
		Name:        "Renamed Env",
		Description: conv.PtrToPGText(nil),
		Slug:        env.Slug,
		ProjectID:   project.ID,
	})
	require.NoError(t, err)

	listed, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{
		SessionToken: nil,
		Status:       new(AccessRequestStatusApproved),
		Mine:         false,
	})
	require.NoError(t, err)
	require.Len(t, listed.Requests, 1)
	require.Equal(t, "Original Env", *listed.Requests[0].ResourceName)

	// Denying a legacy pending row with an unresolvable target replaces the
	// unverified stored name with the concrete selector ID everywhere.
	unresolvedDenyID := uuid.NewString()
	denySelector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPRead, unresolvedDenyID))
	require.NoError(t, err)
	legacyDeny, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(authz.ScopeMCPRead),
		Selector:        denySelector,
		ResourceName:    pgtype.Text{String: "Unverified stored label", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	denied, err := decideAs(ctx, ti, orgID, legacyDeny.ID.String(), accessRequestAdminID, false)
	require.NoError(t, err)
	require.Equal(t, unresolvedDenyID, *denied.ResourceName)

	reloaded, err := ti.service.GetAccessRequest(ctx, orgID, legacyDeny.ID)
	require.NoError(t, err)
	require.Equal(t, unresolvedDenyID, *reloaded.ResourceName)

	// Withdrawing a legacy pending row with an unresolvable target similarly
	// replaces the unverified stored name with the concrete selector ID.
	unresolvedWithdrawID := uuid.NewString()
	withdrawSelector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPRead, unresolvedWithdrawID))
	require.NoError(t, err)
	legacyWithdraw, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: authCtx.UserID,
		Scope:           string(authz.ScopeMCPRead),
		Selector:        withdrawSelector,
		ResourceName:    pgtype.Text{String: "Unverified withdraw label", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	withdrawn, err := ti.service.WithdrawAccessRequest(ctx, &gen.WithdrawAccessRequestPayload{
		SessionToken: nil,
		ID:           legacyWithdraw.ID.String(),
	})
	require.NoError(t, err)
	require.Equal(t, unresolvedWithdrawID, *withdrawn.ResourceName)
}

type projectLookupQueryTracer struct {
	count atomic.Int64
}

func (tr *projectLookupQueryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "FindAccessRequestProjectNames") {
		tr.count.Add(1)
	}
	return ctx
}

func (*projectLookupQueryTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAccessRequest_ListBatchesLiveLabelLookups(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	const pendingCount = 5
	expectedByReqID := make(map[string]string, pendingCount+1)
	for i := range pendingCount {
		name := "Batch Project " + uuid.NewString()[:8]
		proj, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
			Name:           name,
			Slug:           "batch-" + uuid.NewString()[:8],
			OrganizationID: orgID,
		})
		require.NoError(t, err)
		selectorJSON, err := json.Marshal(authz.NewSelector(authz.ScopeLogRead, proj.ID.String()))
		require.NoError(t, err)
		row, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
			OrganizationID:  orgID,
			RequesterUserID: authCtx.UserID,
			Scope:           string(authz.ScopeLogRead),
			Selector:        selectorJSON,
			ResourceName:    pgtype.Text{String: "Stale " + string(rune('a'+i)), Valid: true},
			Message:         pgtype.Text{String: "", Valid: false},
			ChallengeIds:    []string{},
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		})
		require.NoError(t, err)
		expectedByReqID[row.ID.String()] = name
	}

	// Add a completed project request; it should render from its snapshot with no
	// live project lookup. Seed the requester's project:read grant in Postgres
	// so DecideAccessRequestAs sees the same live grant as the HTTP context.
	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), string(authz.ScopeProjectRead), authz.WildcardResource)
	completedProj, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Completed Batch Project",
		Slug:           "batch-done-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	completedReq, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeLogRead),
		ResourceID:   new(completedProj.ID.String()),
		ResourceName: new("Client label"),
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.NoError(t, err)
	_, err = decideAs(ctx, ti, orgID, completedReq.Request.ID, accessRequestAdminID, false)
	require.NoError(t, err)
	expectedByReqID[completedReq.Request.ID] = "Completed Batch Project"

	rows, err := repo.New(ti.conn).ListAccessRequests(ctx, repo.ListAccessRequestsParams{
		OrganizationID:  orgID,
		RequesterUserID: pgtype.Text{String: "", Valid: false},
		Status:          pgtype.Text{String: "", Valid: false},
		MaxRows:         maxAccessRequests,
	})
	require.NoError(t, err)

	tracer := &projectLookupQueryTracer{count: atomic.Int64{}}
	poolCfg := ti.conn.Config().Copy()
	poolCfg.ConnConfig.Tracer = tracer
	tracedPool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	require.NoError(t, err)
	t.Cleanup(tracedPool.Close)

	views, err := ti.service.accessRequestViews(ctx, tracedPool, rows, ti.service.contextReadChecker(ctx))
	require.NoError(t, err)
	require.Len(t, views, len(expectedByReqID))
	for _, view := range views {
		require.Equal(t, expectedByReqID[view.ID], *view.ResourceName)
	}
	require.Equal(t, int64(1), tracer.count.Load(), "all pending project labels should resolve in one batched query")
}

func TestAccessRequest_ConcreteEnvironmentSkillAssistantRespectReadPermissions(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Private Targets Project",
		Slug:           "private-targets-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	env, err := envrepo.New(ti.conn).CreateEnvironment(ctx, envrepo.CreateEnvironmentParams{
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Restricted Env",
		Slug:           "restricted-env-" + uuid.NewString()[:8],
		Description:    conv.PtrToPGText(nil),
	})
	require.NoError(t, err)
	skill, err := skillsrepo.New(ti.conn).CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID:   project.ID,
		Name:        "restricted-skill-" + uuid.NewString()[:8],
		DisplayName: "Restricted Skill",
		Summary:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	assistant, err := assistantsrepo.New(ti.conn).CreateAssistant(ctx, assistantsrepo.CreateAssistantParams{
		ProjectID:       project.ID,
		OrganizationID:  orgID,
		CreatedByUserID: conv.ToPGText(accessRequestAdminID),
		Name:            "Restricted Assistant",
		Model:           "gpt-4o",
		ReasoningEffort: "medium",
		Instructions:    "test",
		WarmTtlSeconds:  60,
		MaxConcurrency:  1,
		Status:          "active",
	})
	require.NoError(t, err)

	memberAuth := *authCtx
	memberAuth.UserID = accessRequestNonAdminID
	memberAuth.Email = new(accessRequestMemberEmail)
	memberCtx := contextvalues.SetAuthContext(ctx, &memberAuth)
	memberCtx = authztest.WithExactGrants(t, memberCtx, authz.NewGrant(authz.ScopeOrgRead, orgID))

	envReq, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeEnvironmentWrite), ResourceID: new(env.ID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, env.ID.String(), *envReq.Request.ResourceName)

	skillReq, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeSkillWrite), ResourceID: new(skill.ID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, skill.ID.String(), *skillReq.Request.ResourceName)

	assistantReq, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeAssistantWrite), ResourceID: new(assistant.ID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, assistant.ID.String(), *assistantReq.Request.ResourceName)

	// An administrator with read permissions sees the real display names.
	adminList, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{
		SessionToken: nil, Status: new(AccessRequestStatusPending), Mine: false,
	})
	require.NoError(t, err)
	byID := make(map[string]*gen.AccessRequest, len(adminList.Requests))
	for _, req := range adminList.Requests {
		byID[req.ID] = req
	}
	require.Equal(t, "Restricted Env", *byID[envReq.Request.ID].ResourceName)
	require.Equal(t, "Restricted Skill", *byID[skillReq.Request.ID].ResourceName)
	require.Equal(t, "Restricted Assistant", *byID[assistantReq.Request.ID].ResourceName)
}

func TestAccessRequest_DeviceFilingUsesFilingTransaction(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Single Conn Project",
		Slug:           "single-conn-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), string(authz.ScopeProjectRead), project.ID.String())

	poolCfg := ti.conn.Config().Copy()
	poolCfg.MaxConns = 1
	singlePool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	require.NoError(t, err)
	t.Cleanup(singlePool.Close)

	singleSvc := *ti.service
	singleSvc.db = singlePool

	filingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	first, created, err := singleSvc.RequestAccessFromDevice(filingCtx, authCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeLogRead), ResourceID: new(project.ID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, "Single Conn Project", *first.Request.ResourceName)

	dup, createdDup, err := singleSvc.RequestAccessFromDevice(filingCtx, authCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeLogRead), ResourceID: new(project.ID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.False(t, createdDup)
	require.Equal(t, first.Request.ID, dup.Request.ID)
	require.Equal(t, "Single Conn Project", *dup.Request.ResourceName)
}

func TestAccessRequest_ConcreteSkillCanBeApprovedAndDenied(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Skills Decision Project",
		Slug:           "skills-decision-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	skill, err := skillsrepo.New(ti.conn).CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID:   project.ID,
		Name:        "decide-skill-" + uuid.NewString()[:8],
		DisplayName: "Decide Skill",
		Summary:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	memberAuth := *authCtx
	memberAuth.UserID = accessRequestNonAdminID
	memberAuth.Email = new(accessRequestMemberEmail)
	memberCtx := contextvalues.SetAuthContext(ctx, &memberAuth)
	memberCtx = authztest.WithExactGrants(t, memberCtx, authz.NewGrant(authz.ScopeOrgRead, orgID))

	// Denying a concrete skill request evaluates the grouped skill read check cleanly.
	denyReq, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeSkillWrite), ResourceID: new(skill.ID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, skill.ID.String(), *denyReq.Request.ResourceName)

	denied, err := decideAs(ctx, ti, orgID, denyReq.Request.ID, accessRequestAdminID, false)
	require.NoError(t, err)
	require.Equal(t, AccessRequestStatusDenied, denied.Status)
	require.Equal(t, skill.ID.String(), *denied.ResourceName)

	// Approving a concrete skill request also succeeds cleanly.
	approveReq, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeSkillWrite), ResourceID: new(skill.ID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)

	approved, err := decideAs(ctx, ti, orgID, approveReq.Request.ID, accessRequestAdminID, true)
	require.NoError(t, err)
	require.Equal(t, AccessRequestStatusApproved, approved.Status)

	// Verify exclusion semantics in authorizeReadRequirement for skill alternatives.
	skillReq := accessRequestReadRequirement{
		alternatives: []authz.Check{
			authz.Skills(authz.ProjectIDOf(project.ID)).Read(),
			authz.Skill(authz.SkillIDOf(skill.ID)).Read(),
		},
	}
	ok, err := authorizeReadRequirement([]authz.Grant{authz.NewGrant(authz.ScopeSkillRead, project.ID.String())}, skillReq)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = authorizeReadRequirement([]authz.Grant{
		authz.NewGrant(authz.ScopeSkillRead, project.ID.String()),
		authz.NewGrant(authz.ScopeSkillBlockedRead, skill.ID.String()),
	}, skillReq)
	require.NoError(t, err)
	require.False(t, ok, "a concrete skill block refuses project-wide skill read")
	ok, err = authorizeReadRequirement([]authz.Grant{
		authz.NewGrant(authz.ScopeSkillRead, skill.ID.String()),
	}, skillReq)
	require.NoError(t, err)
	require.True(t, ok, "a concrete skill grant allows reading the skill without a project grant")
	ok, err = authorizeReadRequirement(nil, skillReq)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestAccessRequest_ToolsetBackedMCPServerCanonicalizesManagementSelector(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Toolset MCP Project",
		Slug:           "toolset-mcp-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	toolsetID := uuid.New()
	_, err = testrepo.New(ti.conn).CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             toolsetID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Backed Toolset MCP",
		Slug:           "backed-ts-" + toolsetID.String()[:8],
	})
	require.NoError(t, err)
	serverID := uuid.New()
	_, err = mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    serverID,
		ProjectID:             project.ID,
		Name:                  conv.ToPGText("Backed Toolset MCP"),
		Slug:                  conv.ToPGText("backed-srv-" + serverID.String()[:8]),
		EnvironmentID:         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		RemoteMcpServerID:     uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TunneledMcpServerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolsetID:             uuid.NullUUID{UUID: toolsetID, Valid: true},
		UnproxiedMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolVariationsGroupID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:            "private",
		NetworkAccessMode:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	// Management request filed with mcp_servers.id canonicalizes to the backing
	// toolset ID so approval grants match MCP management authorization.
	readReq, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeMCPRead), ResourceID: new(serverID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, toolsetID.String(), readReq.Request.Selector.ResourceID)
	require.Equal(t, "Backed Toolset MCP", *readReq.Request.ResourceName)

	// Connect request keeps the endpoint admission ID (mcp_servers.id).
	connectReq, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeMCPConnect), ResourceID: new(serverID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, serverID.String(), connectReq.Request.Selector.ResourceID)
	require.Equal(t, "Backed Toolset MCP", *connectReq.Request.ResourceName)

	// Member without mcp:read sees only the concrete ID, not the private MCP name.
	memberAuth := *authCtx
	memberAuth.UserID = accessRequestNonAdminID
	memberAuth.Email = new(accessRequestMemberEmail)
	memberCtx := contextvalues.SetAuthContext(ctx, &memberAuth)
	memberCtx = authztest.WithExactGrants(t, memberCtx, authz.NewGrant(authz.ScopeOrgRead, orgID))

	hiddenConnectReq, err := ti.service.RequestAccess(memberCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeMCPConnect), ResourceID: new(serverID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, serverID.String(), *hiddenConnectReq.Request.ResourceName)

	// A previously stored pending mcp:write row targeting mcp_servers.id instead
	// of its backing toolset ID is refused on approval.
	legacySelector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPWrite, serverID.String()))
	require.NoError(t, err)
	legacyWrite, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(authz.ScopeMCPWrite),
		Selector:        legacySelector,
		ResourceName:    pgtype.Text{String: "Backed Toolset MCP", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	_, err = decideAs(ctx, ti, orgID, legacyWrite.ID.String(), accessRequestAdminID, true)
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestAccessRequest_CompletedConcreteLabelsRespectViewerPermissions(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Completed Visibility Project",
		Slug:           "completed-vis-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	env, err := envrepo.New(ti.conn).CreateEnvironment(ctx, envrepo.CreateEnvironmentParams{
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Completed Secret Env",
		Slug:           "completed-env-" + uuid.NewString()[:8],
		Description:    conv.PtrToPGText(nil),
	})
	require.NoError(t, err)

	// Requester holds project:read so the persisted snapshot holds the env name.
	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), string(authz.ScopeProjectRead), project.ID.String())
	req, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeEnvironmentWrite), ResourceID: new(env.ID.String()), ResourceName: new("Client label"),
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "Completed Secret Env", *req.Request.ResourceName)

	// An org admin without project:read denying the request receives the
	// concrete env ID in both the decision response and subsequent list views.
	denied, err := decideAs(ctx, ti, orgID, req.Request.ID, accessRequestAdminID, false)
	require.NoError(t, err)
	require.Equal(t, env.ID.String(), *denied.ResourceName)

	adminWithoutProjectRead := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgAdmin, orgID))
	listedWithoutRead, err := ti.service.ListAccessRequests(adminWithoutProjectRead, &gen.ListAccessRequestsPayload{
		SessionToken: nil, Status: new(AccessRequestStatusDenied), Mine: false,
	})
	require.NoError(t, err)
	require.Len(t, listedWithoutRead.Requests, 1)
	require.Equal(t, env.ID.String(), *listedWithoutRead.Requests[0].ResourceName)

	// A viewer with project:read sees the persisted snapshot name.
	listedWithRead, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{
		SessionToken: nil, Status: new(AccessRequestStatusDenied), Mine: false,
	})
	require.NoError(t, err)
	require.Len(t, listedWithRead.Requests, 1)
	require.Equal(t, "Completed Secret Env", *listedWithRead.Requests[0].ResourceName)
}
