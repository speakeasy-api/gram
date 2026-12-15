package access

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	thirdpartyworkos "github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// asLegacyAPIKey returns ctx as a legacy producer key of the same
// organization arrives: no session, transport scopes, no grants.
func asLegacyAPIKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx := testAccessAuthContext(t, ctx)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer", "consumer"}
	keyed.SessionID = nil

	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

// legacyAPIKeyRefused calls each method that changes roles, role assignments,
// directory role mappings or audiences. Every one accepts an API key at the
// transport and must refuse a legacy key in the handler.
var legacyAPIKeyRefused = map[string]func(context.Context, *Service) error{
	"createRole": func(ctx context.Context, s *Service) error {
		_, err := s.CreateRole(ctx, &gen.CreateRolePayload{Name: "backdoor", Grants: []*gen.RoleGrant{{Scope: "org:admin"}}})
		return err
	},
	"updateRole": func(ctx context.Context, s *Service) error {
		_, err := s.UpdateRole(ctx, &gen.UpdateRolePayload{ID: "role_custom"})
		return err
	},
	"deleteRole": func(ctx context.Context, s *Service) error {
		return s.DeleteRole(ctx, &gen.DeleteRolePayload{ID: "role_custom"})
	},
	"updateMemberRoles": func(ctx context.Context, s *Service) error {
		_, err := s.UpdateMemberRoles(ctx, &gen.UpdateMemberRolesPayload{UserID: "local_user_1", RoleIds: []string{"role_admin"}})
		return err
	},
	"syncDirectoryGroups": func(ctx context.Context, s *Service) error {
		_, err := s.SyncDirectoryGroups(ctx, &gen.SyncDirectoryGroupsPayload{})
		return err
	},
	"setDirectoryRoleMapping": func(ctx context.Context, s *Service) error {
		_, err := s.SetDirectoryRoleMapping(ctx, &gen.SetDirectoryRoleMappingPayload{})
		return err
	},
	"setDirectoryRoleMappings": func(ctx context.Context, s *Service) error {
		_, err := s.SetDirectoryRoleMappings(ctx, &gen.SetDirectoryRoleMappingsPayload{})
		return err
	},
	"deleteDirectoryRoleMapping": func(ctx context.Context, s *Service) error {
		return s.DeleteDirectoryRoleMapping(ctx, &gen.DeleteDirectoryRoleMappingPayload{})
	},
	"applyDirectoryRoleSetup": func(ctx context.Context, s *Service) error {
		_, err := s.ApplyDirectoryRoleSetup(ctx, &gen.ApplyDirectoryRoleSetupPayload{})
		return err
	},
	"resolveDirectoryReviewItem": func(ctx context.Context, s *Service) error {
		_, err := s.ResolveDirectoryReviewItem(ctx, &gen.ResolveDirectoryReviewItemPayload{})
		return err
	},
	"updateDirectoryReviewSettings": func(ctx context.Context, s *Service) error {
		_, err := s.UpdateDirectoryReviewSettings(ctx, &gen.UpdateDirectoryReviewSettingsPayload{})
		return err
	},
	"setResourceAudience": func(ctx context.Context, s *Service) error {
		_, err := s.SetResourceAudience(ctx, &gen.SetResourceAudiencePayload{})
		return err
	},
	"resolveChallenge": func(ctx context.Context, s *Service) error {
		_, err := s.ResolveChallenge(ctx, &gen.ResolveChallengePayload{})
		return err
	},
	"requestAccess": func(ctx context.Context, s *Service) error {
		_, err := s.RequestAccess(ctx, &gen.RequestAccessPayload{Scope: "chat:read"})
		return err
	},
}

// legacyAPIKeyOpen lists the read methods a legacy key reaches.
var legacyAPIKeyOpen = []string{
	"listRoles", "getRole", "listDirectoryRoleMappings", "previewDirectoryRoleSetup", "listDirectoryReviewItems",
	"getDirectoryReviewSettings", "listScopes", "listMembers", "listGrants", "listResourceAudience",
	"listAudienceOptions", "listChallenges", "listChallengeBuckets",
}

// sessionOnly lists the methods whose design accepts no API key.
var sessionOnly = []string{
	"listDirectoryPeople", "listAgentPolicyScopes", "listShadowMCPInventory", "getShadowMCPInventoryServer",
	"findShadowMCPInventoryServers", "updateShadowMCPInventoryServerName", "setShadowMCPOfficialServer",
	"listShadowMCPInventoryUsers", "listShadowMCPInventoryServersForUser", "resolveShadowMCPInventoryRequest",
	"listAIDetections", "searchAIDetections", "listEmployeeAIDetections", "listAIDetectionUsers", "setAIToolDecision",
	"explainResourceAccess", "listIdentityAccess", "createTemporaryGrant", "listTemporaryGrants",
	"renewTemporaryGrant", "revokeTemporaryGrant", "listAccessRequests", "decideAccessRequest", "withdrawAccessRequest",
}

func TestService_OrgAdminMutations_RefuseLegacyAPIKey(t *testing.T) {
	t.Parallel()

	for name, call := range legacyAPIKeyRefused {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestAccessService(t)

			err := call(asLegacyAPIKey(t, ctx), ti.service)
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code)
		})
	}
}

// A method added to the access service has to be placed in one of the three
// lists. A mutation that accepts an API key belongs in legacyAPIKeyRefused and
// authorizes with RequireOrgAdminMutation.
func TestService_EveryMethodIsClassifiedForLegacyAPIKeys(t *testing.T) {
	t.Parallel()

	classified := slices.Concat(legacyAPIKeyOpen, sessionOnly)
	for name := range legacyAPIKeyRefused {
		classified = append(classified, name)
	}
	slices.Sort(classified)

	methods := slices.Clone(gen.MethodNames[:])
	slices.Sort(methods)

	require.Equal(t, methods, classified)
}

func TestService_UpdateMemberRoles_LegacyAPIKeyRefusedAndSessionAdminAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx := testAccessAuthContext(t, ctx)

	adminID := seedRole(t, ctx, ti.conn, authCtx.ActiveOrganizationID, mockSystemRole("role_admin", "Admin", "admin"))
	memberID := seedRole(t, ctx, ti.conn, authCtx.ActiveOrganizationID, mockSystemRole("role_member", "Member", "member"))
	seedConnectedUser(t, ctx, ti.conn, authCtx.ActiveOrganizationID, "local_user_1", "mallory@acme.example", "Mallory Member", "user_1", "membership_1")
	seedRoleAssignment(t, ctx, ti.conn, authCtx.ActiveOrganizationID, "local_user_1", mockMember("", "membership_1", "user_1", "member"))

	payload := &gen.UpdateMemberRolesPayload{UserID: "local_user_1", RoleIds: []string{adminID}}

	// No role provider call is expected yet, so a key that got past the handler
	// would fail the mock as well as this assertion.
	_, err := ti.service.UpdateMemberRoles(asLegacyAPIKey(t, ctx), payload)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	members, err := ti.service.ListMembers(ctx, &gen.ListMembersPayload{})
	require.NoError(t, err)
	for _, member := range members.Members {
		if member.ID == "local_user_1" {
			require.Equal(t, []string{memberID}, member.RoleIds)
		}
	}

	ti.roles.On("UpdateMemberRoles", mock.Anything, "membership_1", []string{"admin"}).Return(&thirdpartyworkos.Member{
		ID:             "membership_1",
		UserID:         "user_1",
		OrganizationID: mockidp.MockOrgID,
		RoleSlugs:      []string{"admin"},
		CreatedAt:      mockMembershipTimestamp,
	}, nil).Once()

	member, err := ti.service.UpdateMemberRoles(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, []string{adminID}, member.RoleIds)
}

// withUnlinkedOrganization returns ctx as the same caller arrives in an
// organization with no WorkOS link.
func withUnlinkedOrganization(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
	t.Helper()

	unlinkedOrgID := "org_" + uuid.NewString()
	seedOrganization(t, ctx, ti.conn, unlinkedOrgID)

	unlinked := *testAccessAuthContext(t, ctx)
	unlinked.ActiveOrganizationID = unlinkedOrgID
	return contextvalues.SetAuthContext(ctx, &unlinked)
}

// A legacy key gets the credential denial, not the WorkOS prerequisite's 400,
// in an organization that has no WorkOS link.
func TestService_OrgAdminMutations_RefuseLegacyAPIKeyBeforeTheWorkOSLink(t *testing.T) {
	t.Parallel()

	for name, call := range legacyAPIKeyRefused {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestAccessService(t)

			err := call(asLegacyAPIKey(t, withUnlinkedOrganization(t, ctx, ti)), ti.service)
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code, "error: %v", err)
		})
	}
}

// A session keeps the WorkOS prerequisite ahead of the admin check.
func TestService_CreateRole_SessionStillNeedsTheWorkOSLinkFirst(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)

	_, err := ti.service.CreateRole(withUnlinkedOrganization(t, ctx, ti), &gen.CreateRolePayload{Name: "auditors"})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code, "error: %v", err)
}
