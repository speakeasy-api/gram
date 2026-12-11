package usersessions_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gatewaysessionsgen "github.com/speakeasy-api/gram/server/gen/gateway_sessions"
	"github.com/speakeasy-api/gram/server/gen/types"
	consentsgen "github.com/speakeasy-api/gram/server/gen/user_session_consents"
	issuersgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	sessionsgen "github.com/speakeasy-api/gram/server/gen/user_sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func demoOrganizationContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	demoAC := *authCtx
	demoAC.ActiveOrganizationID = constants.DemoOrganizationID
	return authz.GrantsToContext(contextvalues.SetAuthContext(ctx, &demoAC), authz.DemoScopeGrants())
}

func TestUserSessions_DemoOrganizationRefusesIssuerAndClientMutations(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	demoCtx := demoOrganizationContext(t, ctx)

	cases := []struct {
		name string
		call func(t *testing.T)
	}{
		{
			name: "CreateUserSessionIssuer",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.CreateUserSessionIssuer(demoCtx, &issuersgen.CreateUserSessionIssuerPayload{
					SessionToken:         nil,
					ApikeyToken:          nil,
					ProjectSlugInput:     nil,
					Slug:                 "demo-issuer",
					AuthnChallengeMode:   "chain",
					SessionDurationHours: 24,
				})
				requireDemoIssuerForbidden(t, err)
			},
		},
		{
			name: "DeleteUserSessionIssuer",
			call: func(t *testing.T) {
				t.Helper()
				requireDemoIssuerForbidden(t, ti.service.DeleteUserSessionIssuer(demoCtx, &issuersgen.DeleteUserSessionIssuerPayload{
					ID: uuid.NewString(),
				}))
			},
		},
		{
			name: "RevokeUserSessionConsent",
			call: func(t *testing.T) {
				t.Helper()
				requireDemoIssuerForbidden(t, ti.service.RevokeUserSessionConsent(demoCtx, &consentsgen.RevokeUserSessionConsentPayload{
					ID: uuid.NewString(),
				}))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.call(t)
		})
	}
}

func requireDemoIssuerForbidden(t *testing.T, err error) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
}

const (
	demoSessionMemberID   = "user_demo_member"
	demoSessionVisitorAID = "user_visitor_alpha"
	demoSessionVisitorBID = "user_visitor_beta"
)

// demoSessionsFixture is the demo organization with one session each for a
// seeded member, another visitor, and the calling visitor.
type demoSessionsFixture struct {
	// sessionBySubject maps each seeded user id to its session id.
	sessionBySubject map[string]string

	// issuerID is the demo organization's organization-tier issuer.
	issuerID uuid.UUID
}

// seedDemoUserSessions seeds the fixture and returns a context acting as
// visitor B in the demo organization's project with the demo grant set.
func seedDemoUserSessions(t *testing.T, ctx context.Context, ti *testInstance) (context.Context, demoSessionsFixture) {
	t.Helper()

	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)

	for _, user := range []usersrepo.UpsertUserParams{
		{ID: demoSessionMemberID, Email: "member@example.com", DisplayName: "Demo Member", PhotoUrl: conv.ToPGText("https://profile.example.com/member.png"), Admin: false},
		{ID: demoSessionVisitorAID, Email: "visitor-a@example.com", DisplayName: "Visitor Alpha", PhotoUrl: conv.ToPGText("https://profile.example.com/visitor-a.png"), Admin: false},
		{ID: demoSessionVisitorBID, Email: "visitor-b@example.com", DisplayName: "Visitor Beta", PhotoUrl: conv.ToPGText("https://profile.example.com/visitor-b.png"), Admin: false},
	} {
		_, err := usersrepo.New(ti.conn).UpsertUser(ctx, user)
		require.NoError(t, err)
	}
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGText(demoSessionMemberID),
	})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	visitorB := *authCtx
	visitorB.ActiveOrganizationID = constants.DemoOrganizationID
	visitorB.OrganizationSlug = "acme-demo"
	visitorB.UserID = demoSessionVisitorBID
	visitorB.Email = new("visitor-b@example.com")
	visitorB.AccountType = "demo"
	visitorBCtx := contextvalues.SetAuthContext(ctx, &visitorB)

	projectID := createSiblingProject(t, visitorBCtx, ti.conn, "acme-demo-project")
	visitorB.ProjectID = &projectID
	visitorBCtx = authz.GrantsToContext(contextvalues.SetAuthContext(ctx, &visitorB), authz.DemoScopeGrants())

	issuerID := seedOrganizationTierIssuer(t, visitorBCtx, ti.conn, "acme-demo-sessions")
	sessionBySubject := make(map[string]string, 3)
	for _, userID := range []string{demoSessionMemberID, demoSessionVisitorAID, demoSessionVisitorBID} {
		session, err := seedUserSession(t, ctx, ti.conn, issuerID, urn.NewUserSubject(userID))
		require.NoError(t, err)
		sessionBySubject[userID] = session.ID.String()
	}

	return visitorBCtx, demoSessionsFixture{sessionBySubject: sessionBySubject, issuerID: issuerID}
}

func requireDemoUserSessionRedaction(t *testing.T, sessionBySubject map[string]string, items []*types.UserSession) {
	t.Helper()

	require.Len(t, items, 3)
	byID := make(map[string]*types.UserSession, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}

	visitorA := byID[sessionBySubject[demoSessionVisitorAID]]
	require.NotNil(t, visitorA)
	require.Empty(t, visitorA.SubjectUrn)
	require.Nil(t, visitorA.SubjectDisplayName)
	require.Nil(t, visitorA.SubjectPhotoURL)

	member := byID[sessionBySubject[demoSessionMemberID]]
	require.NotNil(t, member)
	require.Equal(t, "user:"+demoSessionMemberID, member.SubjectUrn)
	require.Equal(t, new("Demo Member"), member.SubjectDisplayName)

	own := byID[sessionBySubject[demoSessionVisitorBID]]
	require.NotNil(t, own)
	require.Equal(t, "user:"+demoSessionVisitorBID, own.SubjectUrn)
	require.Equal(t, new("Visitor Beta"), own.SubjectDisplayName)
}

func TestListUserSessions_DemoOrganizationOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	visitorBCtx, fixture := seedDemoUserSessions(t, ctx, ti)

	got, err := ti.service.ListUserSessions(visitorBCtx, &sessionsgen.ListUserSessionsPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		SubjectUrn:          nil,
		UserSessionIssuerID: nil,
		Status:              nil,
		Cursor:              nil,
		Limit:               nil,
	})
	require.NoError(t, err)
	requireDemoUserSessionRedaction(t, fixture.sessionBySubject, got.Items)

	listBySubject := func(t *testing.T, userID string) *sessionsgen.ListUserSessionsResult {
		t.Helper()
		result, err := ti.service.ListUserSessions(visitorBCtx, &sessionsgen.ListUserSessionsPayload{
			SessionToken:        nil,
			ApikeyToken:         nil,
			ProjectSlugInput:    nil,
			SubjectUrn:          new("user:" + userID),
			UserSessionIssuerID: nil,
			Status:              nil,
			Cursor:              nil,
			Limit:               nil,
		})
		require.NoError(t, err)
		return result
	}
	hidden := listBySubject(t, demoSessionVisitorAID)
	unknown := listBySubject(t, "user_unknown_placeholder")
	require.Empty(t, hidden.Items, "a filter on another visitor returns an empty page")
	require.Nil(t, hidden.NextCursor)
	require.Equal(t, unknown, hidden)
	require.Len(t, listBySubject(t, demoSessionMemberID).Items, 1)
	require.Len(t, listBySubject(t, demoSessionVisitorBID).Items, 1)
}

func TestListGatewaySessions_DemoOrganizationOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	visitorBCtx, fixture := seedDemoUserSessions(t, ctx, ti)

	got, err := ti.service.ListGatewaySessions(visitorBCtx, &gatewaysessionsgen.ListGatewaySessionsPayload{})
	require.NoError(t, err)
	requireDemoUserSessionRedaction(t, fixture.sessionBySubject, got.Items)

	search := func(t *testing.T, term string) []string {
		t.Helper()
		result, err := ti.service.ListGatewaySessions(visitorBCtx, &gatewaysessionsgen.ListGatewaySessionsPayload{Search: new(term)})
		require.NoError(t, err)
		ids := make([]string, 0, len(result.Items))
		for _, item := range result.Items {
			ids = append(ids, item.ID)
		}
		return ids
	}
	require.Empty(t, search(t, "Visitor Alpha"), "a search on another visitor's name matches nothing")
	require.Empty(t, search(t, "visitor-a@example.com"), "a search on another visitor's email matches nothing")
	require.Equal(t, []string{fixture.sessionBySubject[demoSessionMemberID]}, search(t, "Demo Member"))
	require.Equal(t, []string{fixture.sessionBySubject[demoSessionVisitorBID]}, search(t, "Visitor Beta"))
}

func TestListFacets_DemoOrganizationOmitsOtherVisitorUser(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	visitorBCtx, _ := seedDemoUserSessions(t, ctx, ti)

	got, err := ti.service.ListFacets(visitorBCtx, &sessionsgen.ListFacetsPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	values := make([]string, 0, len(got.Users))
	for _, user := range got.Users {
		values = append(values, user.Value)
	}
	require.ElementsMatch(t, []string{"user:" + demoSessionMemberID, "user:" + demoSessionVisitorBID}, values)
}

func TestListUserSessionConsents_DemoOrganizationOmitsOtherVisitorSubject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	visitorBCtx, fixture := seedDemoUserSessions(t, ctx, ti)

	client, err := seedUserSessionClient(t, ctx, ti.conn, fixture.issuerID, "acme-demo-consents-client")
	require.NoError(t, err)
	consentBySubject := make(map[string]string, 3)
	for _, userID := range []string{demoSessionMemberID, demoSessionVisitorAID, demoSessionVisitorBID} {
		consent, err := seedUserSessionConsent(t, ctx, ti.conn, client.ID, urn.NewUserSubject(userID))
		require.NoError(t, err)
		consentBySubject[userID] = consent.ID.String()
	}

	got, err := ti.service.ListUserSessionConsents(visitorBCtx, &consentsgen.ListUserSessionConsentsPayload{
		SessionToken:        nil,
		ApikeyToken:         nil,
		ProjectSlugInput:    nil,
		SubjectUrn:          nil,
		UserSessionClientID: nil,
		UserSessionIssuerID: nil,
		Cursor:              nil,
		Limit:               nil,
	})
	require.NoError(t, err)
	require.Len(t, got.Items, 3)

	byID := make(map[string]*types.UserSessionConsent, len(got.Items))
	for _, item := range got.Items {
		byID[item.ID] = item
	}
	visitorA := byID[consentBySubject[demoSessionVisitorAID]]
	require.NotNil(t, visitorA)
	require.Empty(t, visitorA.SubjectUrn)
	for _, visibleID := range []string{demoSessionMemberID, demoSessionVisitorBID} {
		item := byID[consentBySubject[visibleID]]
		require.NotNil(t, item)
		require.Equal(t, "user:"+visibleID, item.SubjectUrn)
	}

	listBySubject := func(t *testing.T, userID string) *consentsgen.ListUserSessionConsentsResult {
		t.Helper()
		result, err := ti.service.ListUserSessionConsents(visitorBCtx, &consentsgen.ListUserSessionConsentsPayload{
			SessionToken:        nil,
			ApikeyToken:         nil,
			ProjectSlugInput:    nil,
			SubjectUrn:          new("user:" + userID),
			UserSessionClientID: nil,
			UserSessionIssuerID: nil,
			Cursor:              nil,
			Limit:               nil,
		})
		require.NoError(t, err)
		return result
	}
	hidden := listBySubject(t, demoSessionVisitorAID)
	require.Empty(t, hidden.Items, "a filter on another visitor returns an empty page")
	require.Nil(t, hidden.NextCursor)
	require.Equal(t, listBySubject(t, "user_unknown_placeholder"), hidden)
	require.Len(t, listBySubject(t, demoSessionMemberID).Items, 1)
	require.Len(t, listBySubject(t, demoSessionVisitorBID).Items, 1)
}
