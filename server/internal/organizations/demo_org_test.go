package organizations_test

import (
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

func requireDemoForbidden(t *testing.T, err error) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
}

func TestOrganizationsService_DemoOrganizationRefusesExternalAndOutboundActions(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)

	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGText("org_workos_demo"),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)

	roleID := seedLocalRole(t, ctx, ti.conn, constants.DemoOrganizationID, "member", "Member")

	sessionID := "session-demo-org"
	email := "visitor@example.com"
	demoCtx := contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID: constants.DemoOrganizationID,
		OrganizationSlug:     "acme-demo",
		UserID:               "user_demo_visitor",
		Email:                &email,
		SessionID:            &sessionID,
		AccountType:          "demo",
	})
	demoCtx = authz.GrantsToContext(demoCtx, authz.DemoScopeGrants())

	t.Run("sendInvite", func(t *testing.T) {
		t.Parallel()
		_, err := ti.service.SendInvite(demoCtx, &gen.SendInvitePayload{
			Email:  "target@example.com",
			RoleID: &roleID,
		})
		requireDemoForbidden(t, err)
	})

	t.Run("generateWorkOSAdminPortalLink", func(t *testing.T) {
		t.Parallel()
		_, err := ti.service.GenerateWorkOSAdminPortalLink(demoCtx, &gen.GenerateWorkOSAdminPortalLinkPayload{
			Intent: "sso",
		})
		requireDemoForbidden(t, err)
	})

	t.Run("enableWebhooks", func(t *testing.T) {
		t.Parallel()
		requireDemoForbidden(t, ti.service.EnableWebhooks(demoCtx, &gen.EnableWebhooksPayload{}))
	})

	t.Run("removeUser", func(t *testing.T) {
		t.Parallel()
		requireDemoForbidden(t, ti.service.RemoveUser(demoCtx, &gen.RemoveUserPayload{UserID: "user_demo_amara"}))
	})

	t.Run("revokeMemberSignIns", func(t *testing.T) {
		t.Parallel()
		_, err := ti.service.RevokeMemberSignIns(demoCtx, &gen.RevokeMemberSignInsPayload{UserID: "user_demo_amara"})
		requireDemoForbidden(t, err)
	})

	t.Cleanup(func() {
		ti.orgs.AssertNotCalled(t, "GenerateAdminPortalLink", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		ti.orgs.AssertNotCalled(t, "DeleteOrganizationMembership", mock.Anything, mock.Anything)
		ti.loops.AssertNotCalled(t, "SendTransactional", mock.Anything, mock.Anything)
	})
}
