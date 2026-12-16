package remotesessions_test

import (
	orgsessionsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_sessions"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_sessions"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestListRemoteSessions_DemoOrganizationOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)

	const (
		memberID   = "user_demo_member"
		visitorAID = "user_visitor_alpha"
		visitorBID = "user_visitor_beta"
	)
	seedUser(t, ctx, ti.conn, memberID, "member@example.com", "Demo Member")
	seedUser(t, ctx, ti.conn, visitorAID, "visitor-a@example.com", "Visitor Alpha")
	seedUser(t, ctx, ti.conn, visitorBID, "visitor-b@example.com", "Visitor Beta")
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGText(memberID),
	})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	visitorB := *authCtx
	visitorB.ActiveOrganizationID = constants.DemoOrganizationID
	visitorB.OrganizationSlug = "acme-demo"
	visitorB.UserID = visitorBID
	visitorB.Email = new("visitor-b@example.com")
	visitorB.AccountType = "demo"
	projectID := createProject(t, contextvalues.SetAuthContext(ctx, &visitorB), ti.conn, "acme-demo-project")
	visitorB.ProjectID = &projectID
	visitorBCtx := authz.GrantsToContext(contextvalues.SetAuthContext(ctx, &visitorB), authz.DemoScopeGrants())

	userIssuerID := createUserSessionIssuer(t, visitorBCtx, ti.conn, "acme-demo-sign-in")
	remoteIssuerID := createRemoteIssuerInProject(t, visitorBCtx, ti.conn, projectID, "acme-demo-upstream")
	clientID := seedRemoteClientAtTier(t, visitorBCtx, ti.conn, conv.ToNullUUID(projectID), conv.ToPGText(constants.DemoOrganizationID), remoteIssuerID, "acme-demo-client", userIssuerID)

	ciphertext := sealSessionToken(t, ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "fixture-access")
	sessionBySubject := make(map[string]string, 3)
	for _, userID := range []string{memberID, visitorAID, visitorBID} {
		row, err := repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
			SubjectUrn:               urn.NewUserSubject(userID),
			UserSessionIssuerID:      userIssuerID,
			RemoteSessionClientID:    clientID,
			AccessTokenOrgEncrypted:  ciphertext,
			AccessExpiresAt:          pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
			RefreshTokenOrgEncrypted: pgtype.Text{String: "", Valid: false},
			AuthorizationExpiresAt:   pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
			RefreshExpiresAt:         pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
			Scopes:                   []string{},
			Resource:                 pgtype.Text{String: "", Valid: false},
			AutoRefresh:              false,
			UpstreamSubject:          conv.ToPGText("upstream-" + userID),
			UpstreamEmail:            conv.ToPGText(userID + "@upstream.example.com"),
			UpstreamDisplayName:      conv.ToPGText("Upstream " + userID),
			IdentitySource:           pgtype.Text{String: "", Valid: false},
			Enrichment:               nil,
		})
		require.NoError(t, err)
		sessionBySubject[userID] = row.ID.String()
	}

	result, err := ti.service.ListRemoteSessions(visitorBCtx, &gen.ListRemoteSessionsPayload{
		SubjectUrn:            nil,
		RemoteSessionClientID: nil,
		Cursor:                nil,
		Limit:                 nil,
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
	})
	require.NoError(t, err)
	require.Len(t, result.Items, 3)

	byID := make(map[string]*types.RemoteSession, len(result.Items))
	for _, item := range result.Items {
		byID[item.ID] = item
	}

	visitorA := byID[sessionBySubject[visitorAID]]
	require.NotNil(t, visitorA)
	require.Empty(t, visitorA.SubjectUrn)
	require.Nil(t, visitorA.SubjectDisplayName)
	require.Nil(t, visitorA.SubjectEmail)
	require.Nil(t, visitorA.UpstreamEmail)
	require.Nil(t, visitorA.UpstreamDisplayName)

	member := byID[sessionBySubject[memberID]]
	require.NotNil(t, member)
	require.Equal(t, "user:"+memberID, member.SubjectUrn)
	require.Equal(t, new("Demo Member"), member.SubjectDisplayName)
	require.Equal(t, new("member@example.com"), member.SubjectEmail)
	require.Equal(t, new(memberID+"@upstream.example.com"), member.UpstreamEmail)

	own := byID[sessionBySubject[visitorBID]]
	require.NotNil(t, own)
	require.Equal(t, "user:"+visitorBID, own.SubjectUrn)
	require.Equal(t, new("Visitor Beta"), own.SubjectDisplayName)
	require.Equal(t, new("visitor-b@example.com"), own.SubjectEmail)
	require.Equal(t, new(visitorBID+"@upstream.example.com"), own.UpstreamEmail)

	listBySubject := func(t *testing.T, userID string) *gen.ListRemoteSessionsResult {
		t.Helper()
		result, err := ti.service.ListRemoteSessions(visitorBCtx, &gen.ListRemoteSessionsPayload{
			SubjectUrn:            new("user:" + userID),
			RemoteSessionClientID: nil,
			Cursor:                nil,
			Limit:                 nil,
			SessionToken:          nil,
			ApikeyToken:           nil,
			ProjectSlugInput:      nil,
		})
		require.NoError(t, err)
		return result
	}
	hidden := listBySubject(t, visitorAID)
	require.Empty(t, hidden.Items, "a filter on another visitor returns an empty page")
	require.Nil(t, hidden.NextCursor)
	require.Equal(t, listBySubject(t, "user_unknown_placeholder"), hidden)
	require.Len(t, listBySubject(t, memberID).Items, 1)
	require.Len(t, listBySubject(t, visitorBID).Items, 1)

	// A malformed cursor is rejected whatever the subject filter names.
	_, err = ti.service.ListRemoteSessions(visitorBCtx, &gen.ListRemoteSessionsPayload{
		SubjectUrn:            new("user:" + visitorAID),
		RemoteSessionClientID: nil,
		Cursor:                new("not-a-cursor"),
		Limit:                 nil,
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)

	searchClientSessions := func(t *testing.T, term *string) []*types.RemoteSession {
		t.Helper()
		result, err := ti.service.ListClientSessions(visitorBCtx, &orgsessionsgen.ListClientSessionsPayload{ClientID: clientID.String(), Search: term})
		require.NoError(t, err)
		return result.Items
	}
	inventory := searchClientSessions(t, nil)
	require.Len(t, inventory, 3)
	for _, item := range inventory {
		if item.ID == sessionBySubject[visitorAID] {
			require.Empty(t, item.SubjectUrn)
			require.Nil(t, item.SubjectEmail)
			require.Nil(t, item.UpstreamEmail)
		}
	}
	require.Empty(t, searchClientSessions(t, new("Visitor Alpha")), "a search on another visitor's name matches nothing")
	require.Empty(t, searchClientSessions(t, new("visitor-a@example.com")), "a search on another visitor's email matches nothing")
	memberMatches := searchClientSessions(t, new("Demo Member"))
	require.Len(t, memberMatches, 1)
	require.Equal(t, sessionBySubject[memberID], memberMatches[0].ID)
}
