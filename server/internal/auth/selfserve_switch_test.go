package auth_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auth"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgcap"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/platformswitches"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	usersRepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func TestRegister_RefusedWhileSelfServeDisabled(t *testing.T) {
	t.Parallel()

	userInfo := defaultMockUserInfo()
	userInfo.Organizations = []MockOrganizationEntry{}
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
	_, err := platformswitches.Set(ctx, instance.conn, platformswitches.KeySelfServeDisabled, true, "operator@example.com")
	require.NoError(t, err)

	session := sessions.Session{
		SessionID:            t.Name(),
		UserID:               userInfo.UserID,
		ActiveOrganizationID: "",
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	}
	require.NoError(t, instance.sessionManager.StoreSession(ctx, session))
	ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
		SessionID:            &session.SessionID,
		UserID:               session.UserID,
		ActiveOrganizationID: "",
		ProjectID:            nil,
		OrganizationSlug:     "",
		Email:                &userInfo.Email,
		AccountType:          "test",
		ProjectSlug:          nil,
		APIKeyScopes:         nil,
	})

	err = instance.service.Register(ctx, &gen.RegisterPayload{OrgName: "Blocked Organization", SessionToken: nil})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorIs(t, err, auth.ErrSelfServeDisabled)

	stored, err := instance.sessionManager.GetSession(ctx, session.SessionID)
	require.NoError(t, err)
	require.Empty(t, stored.ActiveOrganizationID)
	require.Empty(t, instance.trialNotifier.trialStarted)
	orgs, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userInfo.UserID))
	require.NoError(t, err)
	require.Empty(t, orgs, "a refused registration must not persist an organization")

	_, err = platformswitches.Set(ctx, instance.conn, platformswitches.KeySelfServeDisabled, false, "operator@example.com")
	require.NoError(t, err)
	require.NoError(t, instance.service.Register(ctx, &gen.RegisterPayload{OrgName: "Allowed Organization", SessionToken: nil}))
}

func TestProvisionPlatformMCPWorkspace_RefusedWhileSelfServeDisabled(t *testing.T) {
	t.Parallel()

	userInfo := platformMCPWorkspaceUser()
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
	_, err := platformswitches.Set(ctx, instance.conn, platformswitches.KeySelfServeDisabled, true, "operator@example.com")
	require.NoError(t, err)

	_, _, err = instance.service.ProvisionPlatformMCPWorkspace(ctx, userInfo.UserID, "Blocked Workspace", "Claude Code")
	require.ErrorIs(t, err, auth.ErrSelfServeDisabled)
	require.Empty(t, instance.trialNotifier.trialStarted)
}

func TestCallback_LoginDoesNotArmTrialWhileSelfServeDisabled(t *testing.T) {
	t.Parallel()

	const (
		email          = "switch-off-signup@example.com"
		organizationID = "org-switch-off-signup"
		workosOrgID    = "org_01SWITCH_OFF_SIGNUP"
	)
	userInfo := &MockUserInfo{
		UserID:        "user_01SWITCH_OFF_SIGNUP",
		Email:         email,
		Organizations: nil,
	}
	ctx, instance := newTestAuthServiceWithWorkOSClient(t, userInfo, &mockWorkOSFetcher{
		members: map[string][]workos.Member{
			userInfo.UserID: {{
				ID:             "om_switch_off_signup",
				UserID:         userInfo.UserID,
				OrganizationID: workosOrgID,
				Organization:   "Gated Org",
				RoleSlugs:      []string{"admin"},
			}},
		},
		orgs: map[string]*workos.Organization{
			workosOrgID: {ID: workosOrgID, Name: "Gated Org"},
		},
	})
	require.NoError(t, instance.createTestUser(ctx, userInfo))
	require.NoError(t, instance.createTestOrganization(ctx, MockOrganizationEntry{
		ID:                 organizationID,
		Name:               "Gated Org",
		Slug:               organizationID,
		WorkosID:           new(workosOrgID),
		UserWorkspaceSlugs: nil,
	}, userInfo.UserID))
	_, err := platformswitches.Set(ctx, instance.conn, platformswitches.KeySelfServeDisabled, true, "operator@example.com")
	require.NoError(t, err)

	result, err := instance.callbackWithNonce(ctx, t)
	require.NoError(t, err)
	require.NotContains(t, result.Location, "signin_error=")

	ctx, err = instance.sessionManager.Authenticate(ctx, result.SessionToken)
	require.NoError(t, err)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.Equal(t, organizationID, authCtx.ActiveOrganizationID)
	require.False(t, authCtx.Whitelisted)
	require.Empty(t, instance.trialNotifier.trialStarted)
}

// A returning Speakeasy identity that signs up with a company name normally has
// its existing organization whitelisted. That organization can have been made
// elsewhere (for example in the Registry), so while self-serve is off the
// signup must not whitelist it.
func TestCallback_ReactivatedSignupDoesNotWhitelistWhileSelfServeDisabled(t *testing.T) {
	t.Parallel()

	const (
		email       = "switch-off-reactivated@example.com"
		oldWorkosID = "user_01SWITCH_OFF_REACT_OLD"
		newWorkosID = "user_01SWITCH_OFF_REACT_NEW"
		staleOrgID  = "org-switch-off-reactivated"
	)
	gramUserID := uuid.New().String()
	workosOrgID := "workos_org_switch_off_reactivated"

	userInfo := &MockUserInfo{
		UserID:        newWorkosID,
		Email:         email,
		Organizations: nil,
	}
	ctx, instance := newTestAuthService(t, userInfo)
	usersQueries := usersRepo.New(instance.conn)

	_, err := usersQueries.UpsertUser(ctx, usersRepo.UpsertUserParams{
		ID:          gramUserID,
		Email:       email,
		DisplayName: "Deleted User",
		PhotoUrl:    pgtype.Text{},
		Admin:       false,
	})
	require.NoError(t, err)
	require.NoError(t, usersQueries.OverwriteUserWorkosID(ctx, usersRepo.OverwriteUserWorkosIDParams{
		ID:       gramUserID,
		WorkosID: conv.ToPGText(oldWorkosID),
	}))
	require.NoError(t, instance.createTestOrganization(ctx, MockOrganizationEntry{
		ID:                 staleOrgID,
		Name:               "Made Elsewhere",
		Slug:               staleOrgID,
		WorkosID:           &workosOrgID,
		UserWorkspaceSlugs: nil,
	}, gramUserID))
	_, err = usersQueries.DisableUser(ctx, usersRepo.DisableUserParams{
		WorkosUpdatedAt: conv.ToPGTimestamptz(time.Now().UTC()),
		WorkosDeletedAt: conv.ToPGTimestamptz(time.Now().UTC()),
		WorkosID:        conv.ToPGText(oldWorkosID),
	})
	require.NoError(t, err)

	_, err = platformswitches.Set(ctx, instance.conn, platformswitches.KeySelfServeDisabled, true, "operator@example.com")
	require.NoError(t, err)

	ctx, stateParam := instance.stateWithSignupIntent(ctx, t, "", "Fresh Signup Corp")
	_, err = instance.service.Callback(ctx, &gen.CallbackPayload{
		Code:  new("mock_code"),
		State: &stateParam,
	})
	require.NoError(t, err)

	org, err := orgRepo.New(instance.conn).GetOrganizationMetadata(ctx, staleOrgID)
	require.NoError(t, err)
	require.False(t, org.Whitelisted, "a signup must not whitelist an existing organization while self-serve is off")
}

// Signing in can be the first time Speakeasy hears of a WorkOS organization:
// the membership mirror then creates its row. While self-serve is off, that
// row must start disabled, so an organization made elsewhere (for example in
// the Registry) cannot be used through Speakeasy.
func TestSyncMembershipsFromWorkOS_CreatesDisabledOrgWhileSelfServeDisabled(t *testing.T) {
	t.Parallel()

	const (
		gramUserID   = "user-switch-off-mirror"
		workosUserID = "user_01SWITCH_OFF_MIRROR"
		workosOrgID  = "org_01SWITCH_OFF_MIRROR"
	)
	userInfo := &MockUserInfo{UserID: gramUserID, Email: "switch-off-mirror@example.com"}
	ctx, inst := newE2EAuthService(t, userInfo, adminMembershipFetcher(workosUserID, workosOrgID, "Registry Made Org"))
	require.NoError(t, inst.createTestUser(ctx, userInfo))

	_, err := platformswitches.Set(ctx, inst.conn, platformswitches.KeySelfServeDisabled, true, "operator@example.com")
	require.NoError(t, err)

	require.NoError(t, inst.identityResolver.SyncMembershipsFromWorkOS(ctx, gramUserID, workosUserID))

	org, err := orgRepo.New(inst.conn).GetOrganizationByWorkosID(ctx, conv.ToPGText(workosOrgID))
	require.NoError(t, err, "the membership mirror must have created the organization row")
	require.True(t, org.DisabledAt.Valid, "an organization first seen while self-serve is off must start disabled")
	require.False(t, org.Whitelisted)
}

// While self-serve is paused, a returning identity that signs up still lands in
// a membership that is already whitelisted: only the whitelist write waits.
func TestCallback_ReactivatedSignupKeepsWhitelistedMembershipWhileSelfServeDisabled(t *testing.T) {
	t.Parallel()

	const (
		email         = "paused-prefer-whitelisted@example.com"
		staleOrgID    = "org-paused-prefer-stale"
		whitelistedID = "org-paused-prefer-whitelisted"
	)

	userInfo := &MockUserInfo{
		UserID:        "user_01PAUSED_PREFER_WL",
		Email:         email,
		Organizations: nil,
	}
	ctx, instance := newTestAuthService(t, userInfo)
	require.NoError(t, instance.createTestUser(ctx, userInfo))
	usersQueries := usersRepo.New(instance.conn)
	require.NoError(t, usersQueries.OverwriteUserWorkosID(ctx, usersRepo.OverwriteUserWorkosIDParams{
		ID:       userInfo.UserID,
		WorkosID: conv.ToPGText(userInfo.UserID),
	}))
	_, err := usersQueries.DisableUser(ctx, usersRepo.DisableUserParams{
		WorkosUpdatedAt: conv.ToPGTimestamptz(time.Now().UTC()),
		WorkosDeletedAt: conv.ToPGTimestamptz(time.Now().UTC()),
		WorkosID:        conv.ToPGText(userInfo.UserID),
	})
	require.NoError(t, err)
	require.NoError(t, instance.createTestOrganization(ctx, MockOrganizationEntry{
		ID:                 staleOrgID,
		Name:               "Stale Org",
		Slug:               staleOrgID,
		WorkosID:           nil,
		UserWorkspaceSlugs: nil,
	}, userInfo.UserID))
	require.NoError(t, instance.createTestOrganization(ctx, MockOrganizationEntry{
		ID:                 whitelistedID,
		Name:               "Live Org",
		Slug:               whitelistedID,
		WorkosID:           nil,
		UserWorkspaceSlugs: nil,
	}, userInfo.UserID))
	_, err = orgRepo.New(instance.conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          whitelistedID,
		Name:        "Live Org",
		Slug:        whitelistedID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)

	_, err = platformswitches.Set(ctx, instance.conn, platformswitches.KeySelfServeDisabled, true, "operator@example.com")
	require.NoError(t, err)

	ctx, stateParam := instance.stateWithSignupIntent(ctx, t, "", "Should Not Create")
	result, err := instance.service.Callback(ctx, &gen.CallbackPayload{
		Code:  new("mock_code"),
		State: &stateParam,
	})
	require.NoError(t, err)
	require.NotContains(t, result.Location, "signin_error=")

	ctx, err = instance.sessionManager.Authenticate(ctx, result.SessionToken)
	require.NoError(t, err)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.Equal(t, whitelistedID, authCtx.ActiveOrganizationID, "an already-whitelisted membership is still chosen while self-serve is off")
	require.True(t, authCtx.Whitelisted)

	stale, err := orgRepo.New(instance.conn).GetOrganizationMetadata(ctx, staleOrgID)
	require.NoError(t, err)
	require.False(t, stale.Whitelisted)
}

// An organization quarantined during a pause is waiting for staff, not absent.
// After self-serve resumes, its member must not be able to self-serve a second
// organization beside it.
func TestRequireRoomForOrganization_CountsMembershipQuarantinedDuringPause(t *testing.T) {
	t.Parallel()

	const (
		gramUserID   = "user-quarantined-cap"
		workosUserID = "user_01QUARANTINED_CAP"
		workosOrgID  = "org_01QUARANTINED_CAP"
	)
	userInfo := &MockUserInfo{UserID: gramUserID, Email: "quarantined-cap@example.com"}
	ctx, inst := newE2EAuthService(t, userInfo, adminMembershipFetcher(workosUserID, workosOrgID, "Quarantined Org"))
	require.NoError(t, inst.createTestUser(ctx, userInfo))

	require.NoError(t, orgcap.RequireRoomForOrganization(ctx, inst.conn, gramUserID, ""), "a user with no organization has room")

	_, err := platformswitches.Set(ctx, inst.conn, platformswitches.KeySelfServeDisabled, true, "operator@example.com")
	require.NoError(t, err)
	require.NoError(t, inst.identityResolver.SyncMembershipsFromWorkOS(ctx, gramUserID, workosUserID))
	_, err = platformswitches.Set(ctx, inst.conn, platformswitches.KeySelfServeDisabled, false, "operator@example.com")
	require.NoError(t, err)

	err = orgcap.RequireRoomForOrganization(ctx, inst.conn, gramUserID, "")
	require.ErrorIs(t, err, orgcap.ErrUserHasOrganization, "a quarantined membership must still occupy the organization allowance")
}

// If self-serve is paused while a signup's WorkOS call is in flight, the row
// comes back disabled. Signup must refuse rather than hand out a session for an
// organization the user cannot enter.
func TestRegister_RefusedWhenSelfServePausedDuringProvisioning(t *testing.T) {
	t.Parallel()

	userInfo := defaultMockUserInfo()
	userInfo.Organizations = []MockOrganizationEntry{}
	fetcher := &mockWorkOSFetcher{
		members: map[string][]workos.Member{},
		orgs:    map[string]*workos.Organization{},
	}
	ctx, instance := newTestAuthServiceWithWorkOSClient(t, userInfo, fetcher)
	require.NoError(t, instance.createTestUser(ctx, userInfo))
	require.NoError(t, usersRepo.New(instance.conn).OverwriteUserWorkosID(ctx, usersRepo.OverwriteUserWorkosIDParams{
		ID:       userInfo.UserID,
		WorkosID: conv.ToPGText(userInfo.UserID),
	}))
	fetcher.onCreateOrganization = func() {
		_, err := platformswitches.Set(ctx, instance.conn, platformswitches.KeySelfServeDisabled, true, "operator@example.com")
		require.NoError(t, err)
	}

	session := sessions.Session{
		SessionID:            t.Name(),
		UserID:               userInfo.UserID,
		ActiveOrganizationID: "",
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	}
	require.NoError(t, instance.sessionManager.StoreSession(ctx, session))
	ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
		SessionID:            &session.SessionID,
		UserID:               session.UserID,
		ActiveOrganizationID: "",
		ProjectID:            nil,
		OrganizationSlug:     "",
		Email:                &userInfo.Email,
		AccountType:          "test",
		ProjectSlug:          nil,
		APIKeyScopes:         nil,
	})

	err := instance.service.Register(ctx, &gen.RegisterPayload{OrgName: "Paused Midway", SessionToken: nil})
	require.ErrorIs(t, err, auth.ErrSelfServeDisabled)
	require.Len(t, fetcher.createdOrgs, 1, "the WorkOS call was in flight when the pause landed")
	require.Equal(t, []string{"om_mock_" + userInfo.UserID}, fetcher.deletedMemberships,
		"the refused signup must release its WorkOS membership so it cannot block a retry")

	stored, err := instance.sessionManager.GetSession(ctx, session.SessionID)
	require.NoError(t, err)
	require.Empty(t, stored.ActiveOrganizationID, "no session may point at the quarantined organization")
	require.Empty(t, instance.trialNotifier.trialStarted)
	orgs, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userInfo.UserID))
	require.NoError(t, err)
	require.Empty(t, orgs)

	// Once self-serve resumes, the same user can sign up.
	fetcher.onCreateOrganization = nil
	_, err = platformswitches.Set(ctx, instance.conn, platformswitches.KeySelfServeDisabled, false, "operator@example.com")
	require.NoError(t, err)
	require.NoError(t, instance.service.Register(ctx, &gen.RegisterPayload{OrgName: "After The Pause", SessionToken: nil}))
}

// With self-serve on, the mirror creates the organization enabled, as before.
func TestSyncMembershipsFromWorkOS_CreatesEnabledOrgWhileSelfServeOn(t *testing.T) {
	t.Parallel()

	const (
		gramUserID   = "user-switch-on-mirror"
		workosUserID = "user_01SWITCH_ON_MIRROR"
		workosOrgID  = "org_01SWITCH_ON_MIRROR"
	)
	userInfo := &MockUserInfo{UserID: gramUserID, Email: "switch-on-mirror@example.com"}
	ctx, inst := newE2EAuthService(t, userInfo, adminMembershipFetcher(workosUserID, workosOrgID, "Mirrored Org"))
	require.NoError(t, inst.createTestUser(ctx, userInfo))

	require.NoError(t, inst.identityResolver.SyncMembershipsFromWorkOS(ctx, gramUserID, workosUserID))

	org, err := orgRepo.New(inst.conn).GetOrganizationByWorkosID(ctx, conv.ToPGText(workosOrgID))
	require.NoError(t, err, "the membership mirror must have created the organization row")
	require.False(t, org.DisabledAt.Valid)
}
