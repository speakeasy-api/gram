package organizations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

// supportSessionCtx returns ctx as a platform administrator's support session
// for the same organization arrives.
func supportSessionCtx(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = authCtx.ActiveOrganizationID
	return contextvalues.WithValidatedSupportSession(ctx, &support)
}

func requireForbidden(t *testing.T, err error) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code, "error: %v", err)
}

func TestService_UpdateInviteRole_RefusesSupportSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	row, err := orgrepo.New(ti.conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		Email:          "invitee@example.com",
		TokenHash:      "support-update-role-hash",
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText("member"),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	adminRoleID := seedLocalRole(t, ctx, ti.conn, authCtx.ActiveOrganizationID, "admin", "Admin")

	res, err := ti.service.UpdateInviteRole(supportSessionCtx(t, ctx), &gen.UpdateInviteRolePayload{
		InvitationID: row.ID.String(),
		RoleID:       adminRoleID,
	})
	require.Nil(t, res)
	requireForbidden(t, err)

	stored, err := orgrepo.New(ti.conn).GetInvitationByID(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, "member", stored.RoleSlug.String)
}

func TestService_EnableWebhooks_RefusesSupportSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	seedSvixApp(t, ti, authCtx)
	_, err := orgrepo.New(ti.conn).SetWebhooksEnabled(ctx, orgrepo.SetWebhooksEnabledParams{Enabled: pgtype.Bool{Bool: false, Valid: true}, ID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)

	err = ti.service.EnableWebhooks(supportSessionCtx(t, ctx), &gen.EnableWebhooksPayload{})
	requireForbidden(t, err)

	org, err := orgrepo.New(ti.conn).GetOrganizationMetadata(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	require.False(t, org.WebhooksEnabled.Bool)
	ti.svixSrv.AssertNotCalled(t, "GetOrCreateApp", mock.Anything, mock.Anything)
}

func TestService_CreatePortalSession_RefusesSupportSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	seedSvixApp(t, ti, authCtx)
	ti.svixSrv.On("CreateAppPortalSession", mock.Anything, testSvixAppID).Return(nil, nil).Maybe()

	res, err := ti.service.CreatePortalSession(supportSessionCtx(t, ctx), &gen.CreatePortalSessionPayload{})
	require.Nil(t, res)
	requireForbidden(t, err)
	ti.svixSrv.AssertNotCalled(t, "CreateAppPortalSession", mock.Anything, testSvixAppID)
}

// A platform administrator whose support session targets another organization
// manages webhooks in their own organization like any other admin.
func TestService_CreatePortalSession_AllowsAdminWithSupportSessionOnAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	seedSvixApp(t, ti, authCtx)
	expectPortalSession(t, ti)

	own := *authCtx
	own.IsAdmin = true
	own.SupportOrganizationID = "other-organization"
	ownCtx := contextvalues.WithValidatedSupportSession(ctx, &own)

	res, err := ti.service.CreatePortalSession(ownCtx, &gen.CreatePortalSessionPayload{})
	require.NoError(t, err)
	require.Equal(t, testPortalURL, res.URL)
	ti.svixSrv.AssertExpectations(t)
}

func TestService_SendInvite_RefusesLegacyImpersonatedSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	recordLoopsSends(t, ti.loops)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	legacyCtx := contextvalues.WithValidatedGramSession(ctx, authCtx, true)
	res, err := ti.service.SendInvite(legacyCtx, &gen.SendInvitePayload{Email: "impersonated-invitee@example.com"})
	require.Nil(t, res)
	requireForbidden(t, err)

	pending, err := orgrepo.New(ti.conn).ListPendingInvitations(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	for _, invitation := range pending {
		require.NotEqual(t, "impersonated-invitee@example.com", invitation.Email)
	}

	// Staff invite the first member of an organization they set up.
	res, err = ti.service.SendInvite(supportSessionCtx(t, ctx), &gen.SendInvitePayload{Email: "support-invitee@example.com"})
	require.NoError(t, err)
	require.Equal(t, "support-invitee@example.com", res.Email)
}
