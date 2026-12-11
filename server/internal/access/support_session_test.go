package access

import (
	"context"
	"maps"
	"testing"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	thirdpartyworkos "github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// asSupportSession returns ctx as a platform administrator's support session
// for the same organization arrives. A support session holds every scope.
func asSupportSession(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	support := *testAccessAuthContext(t, ctx)
	support.IsAdmin = true
	support.SupportOrganizationID = support.ActiveOrganizationID
	return contextvalues.WithValidatedSupportSession(ctx, &support)
}

// supportSessionRefusedGrantRoutes lists the access methods outside
// legacyAPIKeyRefused that grant access to a principal.
var supportSessionRefusedGrantRoutes = map[string]func(context.Context, *Service) error{
	"createTemporaryGrant": func(ctx context.Context, s *Service) error {
		_, err := s.CreateTemporaryGrant(ctx, &gen.CreateTemporaryGrantPayload{SessionToken: nil, PrincipalUrn: userPrincipalURN(temporaryGrantRecipientID), Scope: string(authz.ScopeChatRead), Selector: nil, ExpiresAt: inOneHour(), Reason: nil})
		return err
	},
	"renewTemporaryGrant": func(ctx context.Context, s *Service) error {
		_, err := s.RenewTemporaryGrant(ctx, &gen.RenewTemporaryGrantPayload{SessionToken: nil, ID: "00000000-0000-0000-0000-000000000000", ExpiresAt: inOneHour()})
		return err
	},
	"decideAccessRequest": func(ctx context.Context, s *Service) error {
		_, err := s.DecideAccessRequest(ctx, &gen.DecideAccessRequestPayload{SessionToken: nil, ID: "00000000-0000-0000-0000-000000000000", Approve: true, ExpiresAt: new(inOneHour())})
		return err
	},
}

func TestService_AccessMutations_RefuseSupportSessions(t *testing.T) {
	t.Parallel()

	routes := map[string]func(context.Context, *Service) error{}
	maps.Copy(routes, legacyAPIKeyRefused)
	maps.Copy(routes, supportSessionRefusedGrantRoutes)

	for name, call := range routes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestAccessService(t)

			err := call(asSupportSession(t, ctx), ti.service)
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code, "error: %v", err)
		})
	}
}

func TestService_UpdateMemberRoles_RefusesSupportSessionAndWritesNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx := testAccessAuthContext(t, ctx)

	adminID := seedRole(t, ctx, ti.conn, authCtx.ActiveOrganizationID, mockSystemRole("role_admin", "Admin", "admin"))
	memberID := seedRole(t, ctx, ti.conn, authCtx.ActiveOrganizationID, mockSystemRole("role_member", "Member", "member"))
	seedConnectedUser(t, ctx, ti.conn, authCtx.ActiveOrganizationID, "local_user_1", "member@example.com", "Example Member", "user_1", "membership_1")
	seedRoleAssignment(t, ctx, ti.conn, authCtx.ActiveOrganizationID, "local_user_1", mockMember("", "membership_1", "user_1", "member"))

	// A role provider call is mocked so a support session that passes the
	// handler checks changes the member's roles, as an admin session does.
	ti.roles.On("UpdateMemberRoles", mock.Anything, "membership_1", []string{"admin"}).Return(&thirdpartyworkos.Member{
		ID:             "membership_1",
		UserID:         "user_1",
		OrganizationID: mockidp.MockOrgID,
		RoleSlugs:      []string{"admin"},
		CreatedAt:      mockMembershipTimestamp,
	}, nil).Maybe()

	_, err := ti.service.UpdateMemberRoles(asSupportSession(t, ctx), &gen.UpdateMemberRolesPayload{UserID: "local_user_1", RoleIds: []string{adminID}})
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
}

func TestService_CreateTemporaryGrant_RefusesSupportSessionAndWritesNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx := testAccessAuthContext(t, ctx)
	seedTemporaryGrantRecipient(t, ctx, ti.conn, authCtx.ActiveOrganizationID)

	err := supportSessionRefusedGrantRoutes["createTemporaryGrant"](asSupportSession(t, ctx), ti.service)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	held, err := ti.service.ListTemporaryGrants(ctx, &gen.ListTemporaryGrantsPayload{SessionToken: nil, PrincipalUrn: userPrincipalURN(temporaryGrantRecipientID), IncludeExpired: true})
	require.NoError(t, err)
	require.Empty(t, held.Grants)
}

// A platform administrator whose support session targets another organization
// administers their own organization like any other admin.
func TestService_CreateTemporaryGrant_AllowsAdminWithSupportSessionOnAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx := testAccessAuthContext(t, ctx)
	seedTemporaryGrantRecipient(t, ctx, ti.conn, authCtx.ActiveOrganizationID)

	own := *authCtx
	own.IsAdmin = true
	own.SupportOrganizationID = "org_other"
	ownCtx := contextvalues.WithValidatedSupportSession(ctx, &own)

	grant := createTemporaryGrant(t, ownCtx, ti, temporaryGrantRecipientID, authz.ScopeChatRead, nil)
	require.Equal(t, "active", grant.Status)
}
