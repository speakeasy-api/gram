package auth_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func mirrorLogin(t *testing.T, workosOrgID, externalID string) (orgRepo.OrganizationMetadatum, identity.IDPLoginResult, *e2eInstance) {
	t.Helper()

	suffix := uuid.New().String()[:8]
	workosUserID := "user_01MIRROR" + suffix
	fetcher := &mockWorkOSFetcher{
		members: map[string][]workos.Member{
			workosUserID: {{ID: "om_01MIRROR" + suffix, UserID: workosUserID, OrganizationID: workosOrgID, Organization: "Mirror Org", RoleSlugs: []string{"admin"}}},
		},
		orgs: map[string]*workos.Organization{
			workosOrgID: {ID: workosOrgID, Name: "Mirror Org " + suffix, ExternalID: externalID},
		},
	}
	userInfo := &MockUserInfo{UserID: "user-mirror-" + suffix, Email: "mirror-" + suffix + "@example.com", Organizations: []MockOrganizationEntry{}}
	ctx, inst := newE2EAuthService(t, userInfo, fetcher)
	require.NoError(t, inst.createTestUser(ctx, userInfo))

	login, err := inst.identityResolver.CompleteIDPLogin(ctx, &identity.IDPUserInfo{Sub: workosUserID, Email: userInfo.Email, Name: "Mirror"}, identity.IDPLoginOptions{SkipMembershipSync: false})
	require.NoError(t, err)

	row, err := orgRepo.New(inst.conn).GetOrganizationByWorkosID(ctx, conv.ToPGText(workosOrgID))
	require.NoError(t, err)
	return row, login, inst
}

func TestCompleteIDPLogin_ForeignOrganizationStartsDisabled(t *testing.T) {
	t.Parallel()

	externalID := uuid.NewString()
	row, login, inst := mirrorLogin(t, "org_01MIRRORFOREIGN"+uuid.NewString()[:8], externalID)

	require.Equal(t, externalID, row.ID)
	require.True(t, row.DisabledAt.Valid, "an organization another application created starts disabled")
	require.False(t, row.Whitelisted)
	require.Empty(t, login.UserInfo.Organizations, "a disabled organization is not offered at login")

	entry, err := audittest.LatestAuditLogByActionAndSubject(t.Context(), inst.conn, audit.ActionOrganizationDisabledOnCreation, externalID)
	require.NoError(t, err)
	require.Equal(t, externalID, entry.OrganizationID)
}

func TestCompleteIDPLogin_SpeakeasyOrganizationStartsEnabled(t *testing.T) {
	t.Parallel()

	workosOrgID := "org_01MIRRORSPEAKEASY" + uuid.NewString()[:8]
	row, login, _ := mirrorLogin(t, workosOrgID, orgid.FromWorkOSID(workosOrgID))

	require.False(t, row.DisabledAt.Valid)
	require.Len(t, login.UserInfo.Organizations, 1)
}
