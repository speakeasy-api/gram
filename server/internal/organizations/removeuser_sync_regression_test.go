package organizations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	svix "github.com/svix/svix-webhooks/go"
	"github.com/workos/workos-go/v6/pkg/events"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/svix/svixtest"
	thirdpartyworkos "github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	userrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

// testOrganizationIssuerHosts are the hosts a new organization's MCP sign-in
// is served on in these tests.
var testOrganizationIssuerHosts = authserver.Hosts{ServerURL: "https://app.example.test", AuthenticationHostBaseURL: "https://id.example.test", PlatformHosts: nil}

// requireStarted waits for a hooked provider call to begin, failing if the
// operation that makes the call finishes first.
func requireStarted(t *testing.T, started <-chan struct{}, done <-chan error) {
	t.Helper()

	select {
	case <-started:
	case err := <-done:
		require.FailNow(t, "operation finished before reaching the paused provider call", "error: %v", err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "timed out waiting for the paused provider call")
	}
}

func TestRemoveUser_AcceptInviteRemoveSyncAndEventKeepMemberDeleted(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{
		ID:         orgID,
		Name:       "Test Org",
		ExternalID: orgID,
	})

	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub)
	auditLogger := audit.NewLogger()
	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, workosStub,
		stubUserProvisioner{}, enabledFeatures(), nil, authzEngine, nil,
		&fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), auditLogger, svixClient,
	)

	const inviteeUserID = "user_removed_invitee"
	const inviteeWorkOSID = "user_01REMOVEDINVITEE"
	const inviteeEmail = "removed-invitee@example.com"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          inviteeUserID,
		Email:       inviteeEmail,
		DisplayName: "Removed Invitee",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       inviteeUserID,
		WorkosID: conv.ToPGText(inviteeWorkOSID),
	}))
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

	invite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          inviteeEmail,
		TokenHash:      inviteTokenHash("token-remove-sync-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleAdmin),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)

	_, err = svc.AcceptPendingInvitationForUser(ctx, inviteeUserID, inviteeEmail, "", invite.ID.String())
	require.NoError(t, err)

	members, err := workosStub.ListUserMemberships(ctx, inviteeWorkOSID)
	require.NoError(t, err)
	require.Len(t, members, 1)
	membershipID := members[0].ID

	relAfterAccept, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(inviteeUserID),
	})
	require.NoError(t, err)
	require.Equal(t, membershipID, relAfterAccept.WorkosMembershipID.String)

	// Populate the user-info cache before removal (sign-in enforcement is off).
	cached, hit, err := sessionManager.GetUserInfo(ctx, inviteeUserID)
	require.NoError(t, err)
	require.False(t, hit)
	require.Len(t, cached.Organizations, 1)
	_, hit, err = sessionManager.GetUserInfo(ctx, inviteeUserID)
	require.NoError(t, err)
	require.True(t, hit)

	// Remove the member before any WorkOS event is delivered.
	require.NoError(t, svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: inviteeUserID}))

	// The fake WorkOS provider recorded the membership delete.
	require.Equal(t, []string{membershipID}, workosStub.DeletedMemberships())

	// The user-info cache entry is gone immediately after removal.
	userInfoCache := cache.NewTypedObjectCache[sessions.CachedUserInfo](logger, cacheAdapter, cache.Suffix("gram-local"))
	_, cacheErr := userInfoCache.Get(ctx, sessions.UserInfoCacheKey(inviteeUserID))
	require.Error(t, cacheErr)

	// Run login sync with the fake provider (and also with a stale snapshot carrying the membership).
	resolver := identity.NewResolver(
		logger, tracerProvider, cacheAdapter,
		"http://localhost:8080", "client_test", nil, workosStub,
		orgrepo.New(conn), userrepo.New(conn), nil, nil, nil, cache.Suffix("gram-local"),
	)
	require.NoError(t, resolver.SyncMembershipsFromWorkOS(ctx, inviteeUserID, inviteeWorkOSID))

	// Even if a stale login sync snapshot reports a membership for this user and org, it cannot restore the removed row.
	staleStub := thirdpartyworkos.NewStubClient()
	staleStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})
	staleStub.UpsertOrganizationMembership(thirdpartyworkos.Member{
		ID:             "om_stale_after_remove",
		UserID:         inviteeWorkOSID,
		OrganizationID: orgID,
		RoleSlugs:      []string{authz.SystemRoleAdmin},
		Status:         "active",
	})
	staleResolver := identity.NewResolver(
		logger, tracerProvider, cacheAdapter,
		"http://localhost:8080", "client_test", nil, staleStub,
		orgrepo.New(conn), userrepo.New(conn), nil, nil, nil, cache.Suffix("gram-local"),
	)
	require.NoError(t, staleResolver.SyncMembershipsFromWorkOS(ctx, inviteeUserID, inviteeWorkOSID))

	// Deliver a delayed WorkOS organization_membership.created event from acceptance.
	eventData, err := json.Marshal(map[string]any{
		"id":              membershipID,
		"object":          "organization_membership",
		"organization_id": orgID,
		"user_id":         inviteeWorkOSID,
		"role":            map[string]string{"slug": authz.SystemRoleAdmin},
		"roles":           []map[string]string{{"slug": authz.SystemRoleAdmin}},
		"status":          "active",
		"updated_at":      time.Now().UTC(),
	})
	require.NoError(t, err)
	workosStub.SetEventPages([][]events.Event{{
		{
			ID:        "event_01REMOVED_MEM_CREATED",
			Event:     string(thirdpartyworkos.EventKindOrganizationMembershipCreated),
			CreatedAt: time.Now().UTC(),
			Data:      eventData,
		},
	}})
	orgEventsActivity := activities.NewProcessWorkOSOrganizationEvents(logger, conn, workosStub, cacheAdapter, nil, testOrganizationIssuerHosts)
	_, err = orgEventsActivity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: orgID})
	require.NoError(t, err)

	// The local relationship stays deleted and holds no active role assignments.
	storedRel, err := orgrepo.New(conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(inviteeUserID),
	})
	require.NoError(t, err)
	require.True(t, storedRel.Deleted)

	active, err := orgrepo.New(conn).HasActiveOrganizationUser(ctx, orgrepo.HasActiveOrganizationUserParams{
		OrganizationID: orgID,
		UserID:         inviteeUserID,
	})
	require.NoError(t, err)
	require.False(t, active)

	roles, err := accessrepo.New(conn).ListMemberRolePrincipalsByUser(ctx, accessrepo.ListMemberRolePrincipalsByUserParams{
		OrganizationID: orgID,
		UserID:         inviteeUserID,
	})
	require.NoError(t, err)
	require.Empty(t, roles)
}

func TestRemoveUser_MissingMembershipIDLooksUpAndDeletesInWorkOS(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	const memberUserID = "user_missing_mem_id"
	const memberWorkOSID = "user_01MISSINGMEMID"
	const remoteMembershipID = "om_remote_lookup_1"

	_, err := userrepo.New(ti.conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       "missing-mem@example.com",
		DisplayName: "Missing Mem",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(ti.conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)

	ti.orgs.On("GetOrgMembership", mock.Anything, memberWorkOSID, authCtx.ActiveOrganizationID).
		Return(&thirdpartyworkos.Member{ID: remoteMembershipID, UserID: memberWorkOSID, OrganizationID: authCtx.ActiveOrganizationID}, nil).Once()
	ti.orgs.On("DeleteOrganizationMembership", mock.Anything, remoteMembershipID).Return(nil).Once()

	require.NoError(t, ti.service.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))

	storedRel, err := orgrepo.New(ti.conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.True(t, storedRel.Deleted)
	require.Equal(t, remoteMembershipID, storedRel.WorkosMembershipID.String)
	ti.orgs.AssertExpectations(t)
}

func TestRemoveUser_LookupFailureRollsBackRemoval(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	const memberUserID = "user_lookup_fail"
	const memberWorkOSID = "user_01LOOKUPFAIL"

	_, err := userrepo.New(ti.conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       "lookup-fail@example.com",
		DisplayName: "Lookup Fail",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(ti.conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)

	lookupErr := errors.New("workos lookup error")
	ti.orgs.On("GetOrgMembership", mock.Anything, memberWorkOSID, authCtx.ActiveOrganizationID).Return(nil, lookupErr).Once()

	err = ti.service.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID})
	require.Error(t, err)
	require.ErrorIs(t, err, lookupErr)

	active, err := orgrepo.New(ti.conn).HasActiveOrganizationUser(ctx, orgrepo.HasActiveOrganizationUserParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         memberUserID,
	})
	require.NoError(t, err)
	require.True(t, active)
	ti.orgs.AssertExpectations(t)
}

func TestRemoveUser_LookedUpDeleteFailureRollsBackRemoval(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	const memberUserID = "user_delete_fail"
	const memberWorkOSID = "user_01DELETEFAIL"
	const remoteMembershipID = "om_delete_fail_1"

	_, err := userrepo.New(ti.conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       "delete-fail@example.com",
		DisplayName: "Delete Fail",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(ti.conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)

	deleteErr := errors.New("workos delete error")
	ti.orgs.On("GetOrgMembership", mock.Anything, memberWorkOSID, authCtx.ActiveOrganizationID).
		Return(&thirdpartyworkos.Member{ID: remoteMembershipID, UserID: memberWorkOSID, OrganizationID: authCtx.ActiveOrganizationID}, nil).Once()
	ti.orgs.On("DeleteOrganizationMembership", mock.Anything, remoteMembershipID).Return(deleteErr).Once()

	err = ti.service.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID})
	require.Error(t, err)
	require.ErrorIs(t, err, deleteErr)

	active, err := orgrepo.New(ti.conn).HasActiveOrganizationUser(ctx, orgrepo.HasActiveOrganizationUserParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         memberUserID,
	})
	require.NoError(t, err)
	require.True(t, active)
	ti.orgs.AssertExpectations(t)
}

func TestRemoveUser_ReinviteRestoresAdminRemovedMember(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub)
	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, workosStub,
		stubUserProvisioner{}, enabledFeatures(), nil, authzEngine, nil,
		&fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	const memberUserID = "user_reinvited_member"
	const memberWorkOSID = "user_01REINVITED"
	const memberEmail = "reinvited@example.com"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       memberEmail,
		DisplayName: "Reinvited Member",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

	firstInvite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-reinvite-1-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleAdmin),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", firstInvite.ID.String())
	require.NoError(t, err)

	require.NoError(t, svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))

	secondInvite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-reinvite-2-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleMember),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", secondInvite.ID.String())
	require.NoError(t, err)

	members, err := workosStub.ListUserMemberships(ctx, memberWorkOSID)
	require.NoError(t, err)
	require.Len(t, members, 1)

	rel, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.False(t, rel.Deleted)
	require.Equal(t, members[0].ID, rel.WorkosMembershipID.String)
	require.NotEqual(t, workosStub.DeletedMemberships()[0], rel.WorkosMembershipID.String)

	roles, err := accessrepo.New(conn).ListMemberRolePrincipalsByUser(ctx, accessrepo.ListMemberRolePrincipalsByUserParams{
		OrganizationID: orgID,
		UserID:         memberUserID,
	})
	require.NoError(t, err)
	require.Len(t, roles, 1)
	require.Equal(t, authz.SystemRoleMember, roles[0].RoleSlug)
}

func TestRemoveUser_LinkRelationshipsToUserRefusesAdminRemovedRow(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)

	const memberUserID = "user_link_refused"
	const memberWorkOSID = "user_01LINKREFUSED"

	_, err := userrepo.New(ti.conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       "link-refused@example.com",
		DisplayName: "Link Refused",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(ti.conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)

	// No remote WorkOS membership exists during removal.
	ti.orgs.On("GetOrgMembership", mock.Anything, memberWorkOSID, authCtx.ActiveOrganizationID).Return(nil, nil).Once()
	require.NoError(t, ti.service.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))

	// A pending placeholder with user_id NULL cannot be created over an admin-removed row by UpsertWorkOSMembership.
	applied, err := orgrepo.New(ti.conn).UpsertWorkOSMembership(ctx, orgrepo.UpsertWorkOSMembershipParams{
		OrganizationID:     authCtx.ActiveOrganizationID,
		UserID:             conv.ToPGTextEmpty(""),
		WorkosUserID:       conv.ToPGText(memberWorkOSID),
		WorkosMembershipID: conv.ToPGText("om_pending_after_remove"),
		WorkosUpdatedAt:    conv.ToPGTimestamptz(time.Now().UTC()),
		WorkosLastEventID:  conv.ToPGText("event_01PENDING_AFTER_REMOVE"),
	})
	require.NoError(t, err)
	require.False(t, applied)

	// Even if LinkRelationshipsToUser runs, the admin-removed row stays deleted.
	require.NoError(t, orgrepo.New(ti.conn).LinkRelationshipsToUser(ctx, orgrepo.LinkRelationshipsToUserParams{
		UserID:       conv.ToPGText(memberUserID),
		WorkosUserID: conv.ToPGText(memberWorkOSID),
	}))

	storedRel, err := orgrepo.New(ti.conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.True(t, storedRel.Deleted)
	require.True(t, storedRel.AdminRemovedAt.Valid)
	ti.orgs.AssertExpectations(t)
}

func TestRemoveUser_ConcurrentWorkOSDeprovisionSetsAdminRemovedAt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	const memberUserID = "user_concurrent_deprov"
	const memberWorkOSID = "user_01CONCURRENTDEPROV"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       "concurrent-deprov@example.com",
		DisplayName: "Concurrent Deprov",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	_, err = orgrepo.New(conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)

	lookupStarted := make(chan struct{})
	releaseLookup := make(chan struct{})
	resumeLookup := sync.OnceFunc(func() { close(releaseLookup) })
	// Unblock the paused provider call even when an assertion fails first.
	t.Cleanup(resumeLookup)
	var lookupOnce sync.Once
	provider := &hookedOrganizationProvider{
		OrganizationProvider: thirdpartyworkos.NewStubClient(),
		onGetOrgMembership: func(_ context.Context, _, _ string) (*thirdpartyworkos.Member, error) {
			lookupOnce.Do(func() {
				close(lookupStarted)
				<-releaseLookup
			})
			return nil, nil
		},
	}

	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, provider,
		stubUserProvisioner{}, enabledFeatures(), nil,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, thirdpartyworkos.NewStubClient()),
		nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	removeErr := make(chan error, 1)
	go func() {
		removeErr <- svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID})
	}()

	requireStarted(t, lookupStarted, removeErr)

	// Simulate WorkOS deprovisioning soft-deleting the row while RemoveUser's lookup is in flight.
	deprovTime := time.Now().UTC()
	_, err = orgrepo.New(conn).MarkWorkOSMembershipDeleted(ctx, orgrepo.MarkWorkOSMembershipDeletedParams{
		OrganizationID:     orgID,
		UserID:             conv.ToPGText(memberUserID),
		WorkosUserID:       conv.ToPGText(memberWorkOSID),
		WorkosMembershipID: conv.ToPGText("om_concurrent_deprov"),
		WorkosUpdatedAt:    conv.ToPGTimestamptz(deprovTime),
		WorkosLastEventID:  conv.ToPGText("event_01CONCURRENT_INACT"),
	})
	require.NoError(t, err)

	resumeLookup()
	require.NoError(t, <-removeErr)

	// A newer WorkOS active event cannot restore the administrator-removed row.
	reactivateData, err := json.Marshal(map[string]any{
		"id":              "om_concurrent_deprov",
		"object":          "organization_membership",
		"organization_id": orgID,
		"user_id":         memberWorkOSID,
		"role":            map[string]string{"slug": authz.SystemRoleAdmin},
		"roles":           []map[string]string{{"slug": authz.SystemRoleAdmin}},
		"status":          "active",
		"updated_at":      deprovTime.Add(time.Minute),
	})
	require.NoError(t, err)
	eventStub := thirdpartyworkos.NewStubClient()
	eventStub.SetEventPages([][]events.Event{{
		{
			ID:        "event_02CONCURRENT_REACT",
			Event:     string(thirdpartyworkos.EventKindOrganizationMembershipUpdated),
			CreatedAt: deprovTime.Add(time.Minute),
			Data:      reactivateData,
		},
	}})
	orgEventsActivity := activities.NewProcessWorkOSOrganizationEvents(logger, conn, eventStub, cacheAdapter, nil, testOrganizationIssuerHosts)
	_, err = orgEventsActivity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: orgID})
	require.NoError(t, err)

	storedRel, err := orgrepo.New(conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.True(t, storedRel.Deleted)
	require.True(t, storedRel.AdminRemovedAt.Valid)
}

func TestRemoveUser_DelayedEventsForRetiredMembershipDoNotAffectReinvite(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})
	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, workosStub,
		stubUserProvisioner{}, enabledFeatures(), nil,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub),
		nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	const memberUserID = "user_delayed_retired"
	const memberWorkOSID = "user_01DELAYEDRETIRED"
	const memberEmail = "delayed-retired@example.com"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       memberEmail,
		DisplayName: "Delayed Retired",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

	firstInvite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-retired-1-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleAdmin),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", firstInvite.ID.String())
	require.NoError(t, err)

	oldRel, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	retiredMembershipID := oldRel.WorkosMembershipID.String
	retiredCreatedTime := oldRel.CreatedAt.Time

	require.NoError(t, svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))

	secondInvite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-retired-2-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleMember),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", secondInvite.ID.String())
	require.NoError(t, err)

	replacementRel, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	replacementMembershipID := replacementRel.WorkosMembershipID.String
	require.NotEqual(t, retiredMembershipID, replacementMembershipID)

	// Deliver delayed active and deleted events for the retired membership.
	delayedActive, err := json.Marshal(map[string]any{
		"id":              retiredMembershipID,
		"object":          "organization_membership",
		"organization_id": orgID,
		"user_id":         memberWorkOSID,
		"role":            map[string]string{"slug": authz.SystemRoleAdmin},
		"roles":           []map[string]string{{"slug": authz.SystemRoleAdmin}},
		"status":          "active",
		"updated_at":      retiredCreatedTime,
	})
	require.NoError(t, err)
	delayedDelete, err := json.Marshal(map[string]any{
		"id":              retiredMembershipID,
		"object":          "organization_membership",
		"organization_id": orgID,
		"user_id":         memberWorkOSID,
		"status":          "inactive",
		"updated_at":      replacementRel.CreatedAt.Time.Add(time.Minute),
	})
	require.NoError(t, err)
	workosStub.SetEventPages([][]events.Event{{
		{
			ID:        "event_01RETIRED_ACTIVE",
			Event:     string(thirdpartyworkos.EventKindOrganizationMembershipCreated),
			CreatedAt: retiredCreatedTime,
			Data:      delayedActive,
		},
		{
			ID:        "event_02RETIRED_DELETE",
			Event:     string(thirdpartyworkos.EventKindOrganizationMembershipDeleted),
			CreatedAt: replacementRel.CreatedAt.Time.Add(time.Minute),
			Data:      delayedDelete,
		},
	}})

	orgEventsActivity := activities.NewProcessWorkOSOrganizationEvents(logger, conn, workosStub, cacheAdapter, nil, testOrganizationIssuerHosts)
	_, err = orgEventsActivity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: orgID})
	require.NoError(t, err)

	afterRel, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.False(t, afterRel.Deleted)
	require.Equal(t, replacementMembershipID, afterRel.WorkosMembershipID.String)

	roles, err := accessrepo.New(conn).ListMemberRolePrincipalsByUser(ctx, accessrepo.ListMemberRolePrincipalsByUserParams{
		OrganizationID: orgID,
		UserID:         memberUserID,
	})
	require.NoError(t, err)
	require.Len(t, roles, 1)
	require.Equal(t, authz.SystemRoleMember, roles[0].RoleSlug)
}

func TestRemoveUser_ConcurrentInviteProvisioningSerializesWithRemoval(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})

	createStarted := make(chan struct{})
	releaseCreate := make(chan struct{})
	resumeCreate := sync.OnceFunc(func() { close(releaseCreate) })
	// Unblock the paused provider call even when an assertion fails first.
	t.Cleanup(resumeCreate)
	var pauseOnce sync.Once
	provider := &hookedOrganizationProvider{
		OrganizationProvider: workosStub,
		onCreateMembership: func(ctx context.Context, workosUserID, workosOrgID, roleSlug string) (*thirdpartyworkos.Member, error) {
			pauseOnce.Do(func() {
				close(createStarted)
				<-releaseCreate
			})
			return workosStub.CreateOrganizationMembership(ctx, workosUserID, workosOrgID, roleSlug)
		},
	}

	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, provider,
		stubUserProvisioner{}, enabledFeatures(), nil,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub),
		nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	const memberUserID = "user_late_workos_create"
	const memberWorkOSID = "user_01LATECREATE"
	const memberEmail = "late-create@example.com"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       memberEmail,
		DisplayName: "Late Create",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

	adminInvite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-late-admin-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleAdmin),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)

	acceptDone := make(chan error, 1)
	go func() {
		_, acceptErr := svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", adminInvite.ID.String())
		acceptDone <- acceptErr
	}()

	requireStarted(t, createStarted, acceptDone)

	// Start removal while invitation acceptance holds the membership lock.
	removeDone := make(chan error, 1)
	go func() {
		removeDone <- svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID})
	}()

	// Removal waits for invitation acceptance to finish before executing.
	select {
	case err := <-removeDone:
		require.FailNowf(t, "RemoveUser returned before invitation provisioning released the membership lock", "err=%v", err)
	case <-time.After(100 * time.Millisecond):
	}

	// Resume invitation provisioning; removal then deletes the recorded membership.
	resumeCreate()
	require.NoError(t, <-acceptDone)
	require.NoError(t, <-removeDone)

	members, err := workosStub.ListUserMemberships(ctx, memberWorkOSID)
	require.NoError(t, err)
	require.Empty(t, members)
	require.Len(t, workosStub.DeletedMemberships(), 1)

	storedRel, err := orgrepo.New(conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.True(t, storedRel.Deleted)
	require.True(t, storedRel.AdminRemovedAt.Valid)

	// A subsequent lower-role invitation grants only the invited role.
	memberInvite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-late-member-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleMember),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", memberInvite.ID.String())
	require.NoError(t, err)

	roles, err := accessrepo.New(conn).ListMemberRolePrincipalsByUser(ctx, accessrepo.ListMemberRolePrincipalsByUserParams{
		OrganizationID: orgID,
		UserID:         memberUserID,
	})
	require.NoError(t, err)
	require.Len(t, roles, 1)
	require.Equal(t, authz.SystemRoleMember, roles[0].RoleSlug)
}

func TestRemoveUser_DeletesWorkOSMembershipRecordedBeforeTombstone(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	const memberUserID = "user_recorded_before_tombstone"
	const memberWorkOSID = "user_01RECORDEDBEFORETOMB"
	const recordedMembershipID = "om_recorded_before_tombstone"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       "recorded-before-tombstone@example.com",
		DisplayName: "Recorded Before Tombstone",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	_, err = orgrepo.New(conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})

	lookupStarted := make(chan struct{})
	releaseLookup := make(chan struct{})
	resumeLookup := sync.OnceFunc(func() { close(releaseLookup) })
	// Unblock the paused provider call even when an assertion fails first.
	t.Cleanup(resumeLookup)
	var lookupOnce sync.Once
	provider := &hookedOrganizationProvider{
		OrganizationProvider: workosStub,
		onGetOrgMembership: func(_ context.Context, _, _ string) (*thirdpartyworkos.Member, error) {
			lookupOnce.Do(func() {
				close(lookupStarted)
				<-releaseLookup
			})
			return nil, nil
		},
	}

	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, provider,
		stubUserProvisioner{}, enabledFeatures(), nil,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub),
		nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	removeErr := make(chan error, 1)
	go func() {
		removeErr <- svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID})
	}()

	requireStarted(t, lookupStarted, removeErr)

	// Simulate an out-of-band writer recording a membership ID on the active row
	// after RemoveUser's empty WorkOS lookup and before its tombstone update.
	workosStub.UpsertOrganizationMembership(thirdpartyworkos.Member{
		ID:             recordedMembershipID,
		UserID:         memberWorkOSID,
		OrganizationID: orgID,
		RoleSlugs:      []string{authz.SystemRoleAdmin},
		Status:         "active",
	})
	require.NoError(t, orgrepo.New(conn).RecordWorkOSMembershipOnActiveRelationship(ctx, orgrepo.RecordWorkOSMembershipOnActiveRelationshipParams{
		OrganizationID:     orgID,
		UserID:             conv.ToPGText(memberUserID),
		WorkosUserID:       conv.ToPGText(memberWorkOSID),
		WorkosMembershipID: conv.ToPGText(recordedMembershipID),
	}))

	resumeLookup()
	require.NoError(t, <-removeErr)

	members, err := workosStub.ListUserMemberships(ctx, memberWorkOSID)
	require.NoError(t, err)
	require.Empty(t, members)
	require.Equal(t, []string{recordedMembershipID}, workosStub.DeletedMemberships())
}

func TestRemoveUser_DelayedRetiredDeleteSerializesWithReinvite(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})

	reinviteStarted := make(chan struct{})
	releaseReinvite := make(chan struct{})
	resumeReinvite := sync.OnceFunc(func() { close(releaseReinvite) })
	// Unblock the paused provider call even when an assertion fails first.
	t.Cleanup(resumeReinvite)
	pauseNextCreate := false
	provider := &hookedOrganizationProvider{
		OrganizationProvider: workosStub,
		onCreateMembership: func(ctx context.Context, workosUserID, workosOrgID, roleSlug string) (*thirdpartyworkos.Member, error) {
			if pauseNextCreate {
				pauseNextCreate = false
				close(reinviteStarted)
				<-releaseReinvite
			}
			return workosStub.CreateOrganizationMembership(ctx, workosUserID, workosOrgID, roleSlug)
		},
	}

	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, provider,
		stubUserProvisioner{}, enabledFeatures(), nil,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub),
		nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	const memberUserID = "user_serialized_reinvite_delete"
	const memberWorkOSID = "user_01SERIALIZEDREINVITE"
	const memberEmail = "serialized-reinvite@example.com"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       memberEmail,
		DisplayName: "Serialized Reinvite",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

	firstInvite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-ser-1-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleAdmin),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", firstInvite.ID.String())
	require.NoError(t, err)

	oldRel, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	retiredMembershipID := oldRel.WorkosMembershipID.String

	require.NoError(t, svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))

	secondInvite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-ser-2-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleMember),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)

	pauseNextCreate = true
	reinviteDone := make(chan error, 1)
	go func() {
		_, reinviteErr := svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", secondInvite.ID.String())
		reinviteDone <- reinviteErr
	}()

	requireStarted(t, reinviteStarted, reinviteDone)

	// Start a delayed delete event for the retired membership while reinvite holds the lock.
	delayedDelete, err := json.Marshal(map[string]any{
		"id":              retiredMembershipID,
		"object":          "organization_membership",
		"organization_id": orgID,
		"user_id":         memberWorkOSID,
		"status":          "inactive",
		"updated_at":      time.Now().UTC().Add(time.Minute),
	})
	require.NoError(t, err)
	workosStub.SetEventPages([][]events.Event{{
		{
			ID:        "event_01SERIALIZED_RETIRED_DELETE",
			Event:     string(thirdpartyworkos.EventKindOrganizationMembershipDeleted),
			CreatedAt: time.Now().UTC().Add(time.Minute),
			Data:      delayedDelete,
		},
	}})

	eventDone := make(chan error, 1)
	go func() {
		orgEventsActivity := activities.NewProcessWorkOSOrganizationEvents(logger, conn, workosStub, cacheAdapter, nil, testOrganizationIssuerHosts)
		_, eventErr := orgEventsActivity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: orgID})
		eventDone <- eventErr
	}()

	select {
	case err := <-eventDone:
		require.FailNowf(t, "membership delete event ran before reinvite released the membership lock", "err=%v", err)
	case <-time.After(100 * time.Millisecond):
	}

	resumeReinvite()
	require.NoError(t, <-reinviteDone)
	require.NoError(t, <-eventDone)

	afterRel, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.False(t, afterRel.Deleted)
	require.NotEqual(t, retiredMembershipID, afterRel.WorkosMembershipID.String)

	roles, err := accessrepo.New(conn).ListMemberRolePrincipalsByUser(ctx, accessrepo.ListMemberRolePrincipalsByUserParams{
		OrganizationID: orgID,
		UserID:         memberUserID,
	})
	require.NoError(t, err)
	require.Len(t, roles, 1)
	require.Equal(t, authz.SystemRoleMember, roles[0].RoleSlug)
}

func TestRemoveUser_UnlinkedHistoricalTombstoneDeleteDoesNotTeardownReplacement(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})
	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, workosStub,
		stubUserProvisioner{}, enabledFeatures(), nil,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub),
		nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	const memberUserID = "user_historical_tombstone"
	const memberWorkOSID = "user_01HISTTOMB"
	const memberEmail = "historical-tombstone@example.com"
	const retiredMembershipID = "om_unlinked_historical_tombstone"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       memberEmail,
		DisplayName: "Historical Tombstone",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

	// Seed an unlinked historical tombstone row for a retired membership ID.
	_, err = orgrepo.New(conn).MarkWorkOSMembershipDeleted(ctx, orgrepo.MarkWorkOSMembershipDeletedParams{
		OrganizationID:     orgID,
		UserID:             conv.ToPGTextEmpty(""),
		WorkosUserID:       conv.ToPGText(memberWorkOSID),
		WorkosMembershipID: conv.ToPGText(retiredMembershipID),
		WorkosUpdatedAt:    conv.ToPGTimestamptz(time.Now().UTC().Add(-time.Hour)),
		WorkosLastEventID:  conv.ToPGText("event_01HIST_SEED"),
	})
	require.NoError(t, err)

	invite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-hist-1-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleMember),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", invite.ID.String())
	require.NoError(t, err)

	replacementRel, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	replacementMembershipID := replacementRel.WorkosMembershipID.String
	require.NotEmpty(t, replacementMembershipID)

	// Deliver a newer delete event for the retired historical membership ID.
	retiredDelete, err := json.Marshal(map[string]any{
		"id":              retiredMembershipID,
		"object":          "organization_membership",
		"organization_id": orgID,
		"user_id":         memberWorkOSID,
		"status":          "inactive",
		"updated_at":      time.Now().UTC().Add(time.Minute),
	})
	require.NoError(t, err)
	workosStub.SetEventPages([][]events.Event{{
		{
			ID:        "event_02HIST_RETIRED_DELETE",
			Event:     string(thirdpartyworkos.EventKindOrganizationMembershipDeleted),
			CreatedAt: time.Now().UTC().Add(time.Minute),
			Data:      retiredDelete,
		},
	}})

	orgEventsActivity := activities.NewProcessWorkOSOrganizationEvents(logger, conn, workosStub, cacheAdapter, nil, testOrganizationIssuerHosts)
	_, err = orgEventsActivity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: orgID})
	require.NoError(t, err)

	afterRel, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.False(t, afterRel.Deleted)
	require.Equal(t, replacementMembershipID, afterRel.WorkosMembershipID.String)

	roles, err := accessrepo.New(conn).ListMemberRolePrincipalsByUser(ctx, accessrepo.ListMemberRolePrincipalsByUserParams{
		OrganizationID: orgID,
		UserID:         memberUserID,
	})
	require.NoError(t, err)
	require.Len(t, roles, 1)
	require.Equal(t, authz.SystemRoleMember, roles[0].RoleSlug)
}

func TestRemoveUser_InviteProvisioningDoesNotBlockUnrelatedOrgMetadataWrites(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})

	createStarted := make(chan struct{})
	releaseCreate := make(chan struct{})
	resumeCreate := sync.OnceFunc(func() { close(releaseCreate) })
	// Unblock the paused provider call even when an assertion fails first.
	t.Cleanup(resumeCreate)
	var pauseOnce sync.Once
	provider := &hookedOrganizationProvider{
		OrganizationProvider: workosStub,
		onCreateMembership: func(ctx context.Context, workosUserID, workosOrgID, roleSlug string) (*thirdpartyworkos.Member, error) {
			pauseOnce.Do(func() {
				close(createStarted)
				<-releaseCreate
			})
			return workosStub.CreateOrganizationMembership(ctx, workosUserID, workosOrgID, roleSlug)
		},
	}

	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, provider,
		stubUserProvisioner{}, enabledFeatures(), nil,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub),
		nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	const memberUserID = "user_nonblocking_org_lock"
	const memberWorkOSID = "user_01NONBLOCKORG"
	const memberEmail = "nonblocking-org@example.com"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       memberEmail,
		DisplayName: "Nonblocking Org",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

	invite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-nonblock-1-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleMember),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)

	acceptDone := make(chan error, 1)
	go func() {
		_, acceptErr := svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", invite.ID.String())
		acceptDone <- acceptErr
	}()

	requireStarted(t, createStarted, acceptDone)

	// Verify organization_metadata is not locked while WorkOS membership provisioning runs.
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	require.NoError(t, orgrepo.New(conn).SetVerifiedDomains(lockCtx, orgrepo.SetVerifiedDomainsParams{
		ID:              orgID,
		VerifiedDomains: []string{},
	}))

	resumeCreate()
	require.NoError(t, <-acceptDone)
}

func TestRemoveUser_NotFoundOnWorkOSDeleteCommitsLocalCleanup(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)

	const memberUserID = "user_vanished_membership"
	const memberWorkOSID = "user_01VANISHED"
	const vanishedMembershipID = "om_vanished_1"

	_, err := userrepo.New(ti.conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       "vanished@example.com",
		DisplayName: "Vanished",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(ti.conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)

	notFoundErr := &thirdpartyworkos.APIError{
		Method:     http.MethodDelete,
		Path:       "/user_management/organization_memberships/" + vanishedMembershipID,
		StatusCode: http.StatusNotFound,
		Body:       "not found",
	}
	ti.orgs.On("GetOrgMembership", mock.Anything, memberWorkOSID, authCtx.ActiveOrganizationID).
		Return(&thirdpartyworkos.Member{ID: vanishedMembershipID, UserID: memberWorkOSID, OrganizationID: authCtx.ActiveOrganizationID}, nil).Once()
	ti.orgs.On("DeleteOrganizationMembership", mock.Anything, vanishedMembershipID).Return(notFoundErr).Once()
	ti.orgs.On("GetOrgMembership", mock.Anything, memberWorkOSID, authCtx.ActiveOrganizationID).Return(nil, nil).Once()

	require.NoError(t, ti.service.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))

	storedRel, err := orgrepo.New(ti.conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.True(t, storedRel.Deleted)
	require.True(t, storedRel.AdminRemovedAt.Valid)
	ti.orgs.AssertExpectations(t)
}

type hookedOrganizationProvider struct {
	organizations.OrganizationProvider
	onGetOrgMembership func(ctx context.Context, workosUserID, workosOrgID string) (*thirdpartyworkos.Member, error)
	onCreateMembership func(ctx context.Context, workosUserID, workosOrgID, roleSlug string) (*thirdpartyworkos.Member, error)
}

func (h *hookedOrganizationProvider) GetOrgMembership(ctx context.Context, workosUserID, workosOrgID string) (*thirdpartyworkos.Member, error) {
	if h.onGetOrgMembership != nil {
		return h.onGetOrgMembership(ctx, workosUserID, workosOrgID)
	}
	member, err := h.OrganizationProvider.GetOrgMembership(ctx, workosUserID, workosOrgID)
	if err != nil {
		return nil, fmt.Errorf("delegate get org membership: %w", err)
	}
	return member, nil
}

func (h *hookedOrganizationProvider) CreateOrganizationMembership(ctx context.Context, workosUserID, workosOrgID, roleSlug string) (*thirdpartyworkos.Member, error) {
	if h.onCreateMembership != nil {
		return h.onCreateMembership(ctx, workosUserID, workosOrgID, roleSlug)
	}
	member, err := h.OrganizationProvider.CreateOrganizationMembership(ctx, workosUserID, workosOrgID, roleSlug)
	if err != nil {
		return nil, fmt.Errorf("delegate create org membership: %w", err)
	}
	return member, nil
}

// pausingMembershipLister holds a login's WorkOS membership read open after
// the snapshot is taken, until the test releases it.
type pausingMembershipLister struct {
	*thirdpartyworkos.StubClient

	snapshot []thirdpartyworkos.Member
	started  chan struct{}
	release  chan struct{}
}

func (p *pausingMembershipLister) ListUserMemberships(ctx context.Context, workOSUserID string) ([]thirdpartyworkos.Member, error) {
	members := p.snapshot
	if members == nil {
		listed, err := p.StubClient.ListUserMemberships(ctx, workOSUserID)
		if err != nil {
			return nil, fmt.Errorf("delegate list user memberships: %w", err)
		}
		members = listed
	}
	close(p.started)
	<-p.release
	return members, nil
}

func TestRemoveUser_StaleLoginSnapshotDoesNotOverwriteReinvite(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// staleMembership makes the paused login report the membership
		// retired by the removal; otherwise it reports none.
		staleMembership bool
	}{
		{name: "snapshot with the retired membership", staleMembership: true},
		{name: "empty snapshot", staleMembership: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			logger := testenv.NewLogger(t)
			tracerProvider := testenv.NewTracerProvider(t)
			conn, err := infra.CloneTestDatabase(t, "testdb")
			require.NoError(t, err)

			redisClient, err := infra.NewRedisClient(t, 0)
			require.NoError(t, err)
			cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
			billingClient := billing.NewStubClient(logger, tracerProvider)
			sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

			ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
			authCtx := requireAuthContext(t, ctx)
			orgID := authCtx.ActiveOrganizationID

			workosStub := thirdpartyworkos.NewStubClient()
			workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})
			svixSrv := svixtest.NewMockServer(logger)
			t.Cleanup(svixSrv.Close)
			svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
			require.NoError(t, err)

			svc := organizations.NewService(
				logger, tracerProvider, conn, cacheAdapter, sessionManager, workosStub,
				stubUserProvisioner{}, enabledFeatures(), nil,
				authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub),
				nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
				nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
			)

			const memberUserID = "user_stale_login_snapshot"
			const memberWorkOSID = "user_01STALELOGIN"
			const memberEmail = "stale-login@example.com"

			_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
				ID:          memberUserID,
				Email:       memberEmail,
				DisplayName: "Stale Login",
			})
			require.NoError(t, err)
			require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
				ID:       memberUserID,
				WorkosID: conv.ToPGText(memberWorkOSID),
			}))
			require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

			accept := func(role string) {
				t.Helper()
				invite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
					OrganizationID: orgID,
					Email:          memberEmail,
					TokenHash:      inviteTokenHash("token-stale-login-" + uuid.NewString()),
					InviterUserID:  conv.ToPGText(authCtx.UserID),
					RoleSlug:       conv.ToPGText(role),
					ExpiresInDays:  7,
				})
				require.NoError(t, err)
				_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", invite.ID.String())
				require.NoError(t, err)
			}

			accept(authz.SystemRoleAdmin)
			retired, err := workosStub.ListUserMemberships(ctx, memberWorkOSID)
			require.NoError(t, err)
			require.Len(t, retired, 1)

			lister := &pausingMembershipLister{
				StubClient: workosStub,
				snapshot:   nil,
				started:    make(chan struct{}),
				release:    make(chan struct{}),
			}
			resumeLogin := sync.OnceFunc(func() { close(lister.release) })
			// Unblock the paused login even when an assertion fails first.
			t.Cleanup(resumeLogin)
			if tt.staleMembership {
				lister.snapshot = retired
			} else {
				require.NoError(t, svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))
				lister.snapshot = []thirdpartyworkos.Member{}
			}

			resolver := identity.NewResolver(
				logger, tracerProvider, cacheAdapter,
				"http://localhost:8080", "client_test", nil, lister,
				orgrepo.New(conn), userrepo.New(conn), nil, nil, nil, cache.Suffix("gram-local"),
			)
			loginDone := make(chan error, 1)
			go func() {
				loginDone <- resolver.SyncMembershipsFromWorkOS(ctx, memberUserID, memberWorkOSID)
			}()
			requireStarted(t, lister.started, loginDone)

			if tt.staleMembership {
				require.NoError(t, svc.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))
			}
			accept(authz.SystemRoleMember)
			replacement, err := orgrepo.New(conn).GetOrganizationUserRelationship(ctx, orgrepo.GetOrganizationUserRelationshipParams{
				OrganizationID: orgID,
				UserID:         conv.ToPGText(memberUserID),
			})
			require.NoError(t, err)
			require.NotEqual(t, retired[0].ID, replacement.WorkosMembershipID.String)

			resumeLogin()
			require.NoError(t, <-loginDone)

			rel, err := orgrepo.New(conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
				OrganizationID: orgID,
				UserID:         conv.ToPGText(memberUserID),
			})
			require.NoError(t, err)
			require.False(t, rel.Deleted)
			require.Equal(t, replacement.WorkosMembershipID.String, rel.WorkosMembershipID.String)

			roles, err := accessrepo.New(conn).ListMemberRolePrincipalsByUser(ctx, accessrepo.ListMemberRolePrincipalsByUserParams{
				OrganizationID: orgID,
				UserID:         memberUserID,
			})
			require.NoError(t, err)
			require.Len(t, roles, 1)
			require.Equal(t, authz.SystemRoleMember, roles[0].RoleSlug)
		})
	}
}

func TestRemoveUser_InvitationIssuedBeforeRemovalCannotRestoreMember(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	const memberUserID = "user_invited_before_removal"
	const memberEmail = "invited-before-removal@example.com"
	const laterEmail = "invited-before-removal-new@example.com"

	_, err := userrepo.New(ti.conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       memberEmail,
		DisplayName: "Invited Before Removal",
	})
	require.NoError(t, err)
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID:     orgID,
		UserID:             conv.ToPGText(memberUserID),
		WorkosUserID:       pgtype.Text{String: "", Valid: false},
		WorkosMembershipID: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	newInvite := func(email string) orgrepo.OrganizationInvitation {
		t.Helper()
		invite, err := orgrepo.New(ti.conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
			OrganizationID: orgID,
			Email:          email,
			TokenHash:      inviteTokenHash("token-before-removal-" + uuid.NewString()),
			InviterUserID:  conv.ToPGText(authCtx.UserID),
			RoleSlug:       pgtype.Text{String: "", Valid: false},
			ExpiresInDays:  7,
		})
		require.NoError(t, err)
		return invite
	}
	accountInvite := newInvite(memberEmail)
	laterAddressInvite := newInvite(laterEmail)

	revocationsBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationInviteRevoke)
	require.NoError(t, err)

	require.NoError(t, ti.service.RemoveUser(ctx, &gen.RemoveUserPayload{UserID: memberUserID}))

	// Removal revokes the invitation to the account's address and audits it.
	revoked, err := orgrepo.New(ti.conn).GetInvitationByID(ctx, accountInvite.ID)
	require.NoError(t, err)
	require.Equal(t, "revoked", revoked.State)
	revocationsAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationInviteRevoke)
	require.NoError(t, err)
	require.Equal(t, revocationsBefore+1, revocationsAfter)

	// An invitation to an address the account takes on later was issued
	// before the removal too, so it cannot restore the member either.
	_, err = userrepo.New(ti.conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       laterEmail,
		DisplayName: "Invited Before Removal",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(ti.conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText("user_01INVITEDBEFOREREMOVAL"),
	}))
	_, err = ti.service.AcceptPendingInvitationForUser(ctx, memberUserID, laterEmail, "", laterAddressInvite.ID.String())
	require.Error(t, err)

	rel, err := orgrepo.New(ti.conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.True(t, rel.Deleted)
	require.True(t, rel.AdminRemovedAt.Valid)
	stillPending, err := orgrepo.New(ti.conn).GetInvitationByID(ctx, laterAddressInvite.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", stillPending.State)
}

func TestSyncMemberships_OlderRefreshDoesNotMaskRevocation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx := requireAuthContext(t, ctx)
	orgID := authCtx.ActiveOrganizationID

	workosStub := thirdpartyworkos.NewStubClient()
	workosStub.UpsertOrganization(thirdpartyworkos.Organization{ID: orgID, Name: "Test Org", ExternalID: orgID})
	svixSrv := svixtest.NewMockServer(logger)
	t.Cleanup(svixSrv.Close)
	svixClient, err := svix.New("test-token", &svix.SvixOptions{ServerUrl: svixSrv.URL()})
	require.NoError(t, err)

	svc := organizations.NewService(
		logger, tracerProvider, conn, cacheAdapter, sessionManager, workosStub,
		stubUserProvisioner{}, enabledFeatures(), nil,
		authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workosStub),
		nil, &fakeTrialNotifier{}, productfeatures.SeedEnterpriseTrialBundleTx,
		nil, nil, "http://localhost:5173", testOrgHosts(t), audit.NewLogger(), svixClient,
	)

	const memberUserID = "user_revoked_between_logins"
	const memberWorkOSID = "user_01REVOKEDBETWEEN"
	const memberEmail = "revoked-between@example.com"

	_, err = userrepo.New(conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          memberUserID,
		Email:       memberEmail,
		DisplayName: "Revoked Between Logins",
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       memberUserID,
		WorkosID: conv.ToPGText(memberWorkOSID),
	}))
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, orgID))

	invite, err := orgrepo.New(conn).CreateInvitation(ctx, orgrepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          memberEmail,
		TokenHash:      inviteTokenHash("token-revoked-between-" + uuid.NewString()),
		InviterUserID:  conv.ToPGText(authCtx.UserID),
		RoleSlug:       conv.ToPGText(authz.SystemRoleMember),
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
	_, err = svc.AcceptPendingInvitationForUser(ctx, memberUserID, memberEmail, "", invite.ID.String())
	require.NoError(t, err)

	startLogin := func(snapshot []thirdpartyworkos.Member) (*pausingMembershipLister, func(), chan error) {
		t.Helper()
		lister := &pausingMembershipLister{
			StubClient: workosStub,
			snapshot:   snapshot,
			started:    make(chan struct{}),
			release:    make(chan struct{}),
		}
		resume := sync.OnceFunc(func() { close(lister.release) })
		// Unblock the paused login even when an assertion fails first.
		t.Cleanup(resume)
		resolver := identity.NewResolver(
			logger, tracerProvider, cacheAdapter,
			"http://localhost:8080", "client_test", nil, lister,
			orgrepo.New(conn), userrepo.New(conn), nil, nil, nil, cache.Suffix("gram-local"),
		)
		done := make(chan error, 1)
		go func() {
			done <- resolver.SyncMembershipsFromWorkOS(ctx, memberUserID, memberWorkOSID)
		}()
		requireStarted(t, lister.started, done)
		return lister, resume, done
	}

	// The older login still sees the membership; the newer one sees it revoked.
	_, resumeOlder, olderDone := startLogin(nil)
	_, resumeNewer, newerDone := startLogin([]thirdpartyworkos.Member{})

	resumeOlder()
	require.NoError(t, <-olderDone)
	resumeNewer()
	require.NoError(t, <-newerDone)

	rel, err := orgrepo.New(conn).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: orgID,
		UserID:         conv.ToPGText(memberUserID),
	})
	require.NoError(t, err)
	require.True(t, rel.Deleted)
}
