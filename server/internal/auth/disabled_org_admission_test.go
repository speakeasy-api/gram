package auth_test

import (
	"github.com/google/uuid"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/deviceagenttoken"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz/mcpauthztest"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestAuthenticateDisabledOrganizationDoesNotBlockOtherMembership(t *testing.T) {
	t.Parallel()
	user := defaultMockUserInfo()
	other := MockOrganizationEntry{ID: "org-other-enabled", Name: "Other enabled organization", Slug: "other-enabled"}
	user.Organizations = append(user.Organizations, other)
	ctx, instance := newTestAuthService(t, user)
	require.NoError(t, instance.createTestUser(ctx, user))
	for _, org := range user.Organizations {
		require.NoError(t, instance.createTestOrganization(ctx, org, user.UserID))
	}
	for _, org := range user.Organizations {
		require.NoError(t, instance.sessionManager.StoreSession(ctx, sessions.Session{SessionID: "admission-" + org.ID, UserID: user.UserID, ActiveOrganizationID: org.ID}))
		admitted, err := instance.sessionManager.Authenticate(ctx, "admission-"+org.ID)
		require.NoError(t, err)
		ac, ok := contextvalues.GetAuthContext(admitted)
		require.True(t, ok)
		require.Equal(t, org.ID, ac.ActiveOrganizationID)
	}
	_, err := adminrepo.New(instance.conn).AdminDisableOrganization(ctx, user.Organizations[0].ID)
	require.NoError(t, err)
	_, err = instance.sessionManager.Authenticate(ctx, "admission-"+user.Organizations[0].ID)
	var denied *oops.ShareableError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, oops.CodeUnauthorized, denied.Code)
	admitted, err := instance.sessionManager.Authenticate(ctx, "admission-"+other.ID)
	require.NoError(t, err)
	ac, ok := contextvalues.GetAuthContext(admitted)
	require.True(t, ok)
	require.Equal(t, other.ID, ac.ActiveOrganizationID)
	require.Equal(t, user.UserID, ac.UserID)
}

func TestKeyBasedAuthRejectsDisabledOrganization(t *testing.T) {
	t.Parallel()
	ctx, instance, projects := newProjectAccessTest(t, "admission-project")
	key := createTestAPIKey(t, ctx, instance, &projects[0].ID)
	keys := auth.NewKeyAuth(instance.conn, testenv.NewLogger(t), instance.sessionManager.Billing())
	admitted, err := keys.KeyBasedAuth(ctx, key, []string{"producer"})
	require.NoError(t, err)
	ac, ok := contextvalues.GetAuthContext(admitted)
	require.True(t, ok)
	require.Equal(t, projects[0].OrganizationID, ac.ActiveOrganizationID)
	require.Equal(t, projects[0].ID, *ac.ProjectID)
	_, err = adminrepo.New(instance.conn).AdminDisableOrganization(ctx, projects[0].OrganizationID)
	require.NoError(t, err)
	_, err = keys.KeyBasedAuth(ctx, key, []string{"producer"})
	var denied *oops.ShareableError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, oops.CodeUnauthorized, denied.Code)
}

func TestDeviceTokenAuthenticateRejectsDisabledOrganization(t *testing.T) {
	t.Parallel()
	ctx, instance, projects := newProjectAccessTest(t, "device-admission-project")
	issuer := deviceagenttoken.New(mcpauthztest.NewIssuer(t), instance.conn)
	raw, _, err := issuer.Mint(projects[0].OrganizationID, urn.NewWorkloadPrincipal(uuid.New(), "device:"+uuid.NewString()), time.Now())
	require.NoError(t, err)
	admitted, err := issuer.Authenticate(ctx, raw)
	require.NoError(t, err)
	ac, ok := contextvalues.GetAuthContext(admitted)
	require.True(t, ok)
	require.Equal(t, projects[0].OrganizationID, ac.ActiveOrganizationID)
	_, err = adminrepo.New(instance.conn).AdminDisableOrganization(ctx, projects[0].OrganizationID)
	require.NoError(t, err)
	_, err = issuer.Authenticate(ctx, raw)
	require.ErrorIs(t, err, deviceagenttoken.ErrInvalid)
}
