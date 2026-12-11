package auditapi_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auditlogs"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func demoVisitorContext(t *testing.T, ctx context.Context, ti *testInstance, userID, email string) context.Context {
	t.Helper()

	sessionID := "session-" + userID
	demoCtx := contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID: constants.DemoOrganizationID,
		OrganizationSlug:     "acme-demo",
		UserID:               userID,
		Email:                &email,
		SessionID:            &sessionID,
		AccountType:          "demo",
	})
	prepared, err := ti.authzEngine.PrepareContext(demoCtx)
	require.NoError(t, err)
	return prepared
}

func TestAuditService_DemoOrganizationBlanksOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAuditService(t)

	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)

	// Seed a synthetic demo member (member of the demo org) to ensure seeded
	// demo personas remain visible while non-member visitors are masked.
	const seededUserID = "user_demo_amara"
	_, err = usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID:          seededUserID,
		Email:       "amara@example.com",
		DisplayName: "Amara Okafor",
	})
	require.NoError(t, err)
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGText(seededUserID),
	})
	require.NoError(t, err)

	const (
		visitorAID    = "user_visitor_alpha"
		visitorAEmail = "visitor-a@example.com"
		visitorBID    = "user_visitor_beta"
		visitorBEmail = "visitor-b@example.com"
	)

	visitorALogID := insertAuditLog(t, ctx, ti, auditLogSeed{
		organizationID:   constants.DemoOrganizationID,
		actorID:          visitorAID,
		actorType:        "user",
		actorDisplayName: new(visitorAEmail),
		actorSlug:        new("visitor-a"),
		action:           "toolset:update",
		subjectID:        "toolset-1",
		subjectType:      "toolset",
	})

	seededLogID := insertAuditLog(t, ctx, ti, auditLogSeed{
		organizationID:   constants.DemoOrganizationID,
		actorID:          seededUserID,
		actorType:        "user",
		actorDisplayName: new("Amara Okafor"),
		action:           "toolset:update",
		subjectID:        "toolset-2",
		subjectType:      "toolset",
	})

	visitorACtx := demoVisitorContext(t, ctx, ti, visitorAID, visitorAEmail)
	visitorBCtx := demoVisitorContext(t, ctx, ti, visitorBID, visitorBEmail)

	// Visitor B lists the audit log: sees no email, user id, or slug for visitor A,
	// and sees the seeded demo member.
	bList, err := ti.service.List(visitorBCtx, &gen.ListPayload{})
	require.NoError(t, err)
	require.Len(t, bList.Logs, 2)

	bByID := make(map[string]*gen.AuditLog, len(bList.Logs))
	for _, entry := range bList.Logs {
		bByID[entry.ID] = entry
	}
	aRowForB := bByID[visitorALogID.String()]
	require.NotNil(t, aRowForB)
	require.Empty(t, aRowForB.ActorID)
	require.Nil(t, aRowForB.ActorDisplayName)
	require.Nil(t, aRowForB.ActorSlug)

	seededRowForB := bByID[seededLogID.String()]
	require.NotNil(t, seededRowForB)
	require.Equal(t, seededUserID, seededRowForB.ActorID)
	require.NotNil(t, seededRowForB.ActorDisplayName)
	require.Equal(t, "Amara Okafor", *seededRowForB.ActorDisplayName)

	// Visitor B filtering by visitor A's user id learns nothing.
	bFiltered, err := ti.service.List(visitorBCtx, &gen.ListPayload{ActorID: new(visitorAID)})
	require.NoError(t, err)
	require.Empty(t, bFiltered.Logs)

	// Visitor B listing facets omits visitor A and retains the seeded member.
	bFacets, err := ti.service.ListFacets(visitorBCtx, &gen.ListFacetsPayload{})
	require.NoError(t, err)
	for _, actor := range bFacets.Actors {
		require.NotEqual(t, visitorAID, actor.Value)
		require.NotEqual(t, visitorAEmail, actor.DisplayName)
	}
	require.Len(t, bFacets.Actors, 1)
	require.Equal(t, seededUserID, bFacets.Actors[0].Value)

	// Visitor A sees their own identity in List and ListFacets.
	aList, err := ti.service.List(visitorACtx, &gen.ListPayload{})
	require.NoError(t, err)
	aByID := make(map[string]*gen.AuditLog, len(aList.Logs))
	for _, entry := range aList.Logs {
		aByID[entry.ID] = entry
	}
	aRowForA := aByID[visitorALogID.String()]
	require.NotNil(t, aRowForA)
	require.Equal(t, visitorAID, aRowForA.ActorID)
	require.NotNil(t, aRowForA.ActorDisplayName)
	require.Equal(t, visitorAEmail, *aRowForA.ActorDisplayName)

	aFacets, err := ti.service.ListFacets(visitorACtx, &gen.ListFacetsPayload{})
	require.NoError(t, err)
	require.Len(t, aFacets.Actors, 2)

	// Security audit category applies the same demo-visitor masking.
	secCategory := string(audit.CategorySecurity)
	bSecList, err := ti.service.List(visitorBCtx, &gen.ListPayload{Category: secCategory})
	require.NoError(t, err)
	require.Empty(t, bSecList.Logs)
}

func TestAuditService_DemoOrganizationBlanksHiddenChatOwnerAndStaffActorID(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAuditService(t)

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
		staffID    = "user_staff_visitor"
	)
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGText(memberID),
	})
	require.NoError(t, err)
	seedSpeakeasyMember(t, ctx, ti, staffID)

	hiddenOwnerLogID := insertAuditLog(t, ctx, ti, auditLogSeed{
		organizationID:   constants.DemoOrganizationID,
		actorID:          visitorBID,
		actorType:        "user",
		actorDisplayName: new("visitor-b@example.com"),
		action:           "chat_session:access",
		subjectID:        "chat-hidden-owner",
		subjectType:      "chat_session",
		subjectSlug:      new(visitorAID),
	})
	memberOwnerLogID := insertAuditLog(t, ctx, ti, auditLogSeed{
		organizationID:   constants.DemoOrganizationID,
		actorID:          visitorBID,
		actorType:        "user",
		actorDisplayName: new("visitor-b@example.com"),
		action:           "chat_session:access",
		subjectID:        "chat-member-owner",
		subjectType:      "chat_session",
		subjectSlug:      new(memberID),
	})
	staffLogID := insertAuditLog(t, ctx, ti, auditLogSeed{
		organizationID:   constants.DemoOrganizationID,
		actorID:          staffID,
		actorType:        "user",
		actorDisplayName: new("staff@example.com"),
		action:           "toolset:update",
		subjectID:        "toolset-staff",
		subjectType:      "toolset",
	})

	visitorBCtx := demoVisitorContext(t, ctx, ti, visitorBID, "visitor-b@example.com")
	listed, err := ti.service.List(visitorBCtx, &gen.ListPayload{})
	require.NoError(t, err)
	byID := make(map[string]*gen.AuditLog, len(listed.Logs))
	for _, entry := range listed.Logs {
		byID[entry.ID] = entry
	}

	hiddenOwner := byID[hiddenOwnerLogID.String()]
	require.NotNil(t, hiddenOwner)
	require.Equal(t, visitorBID, hiddenOwner.ActorID, "the caller's own actor stays visible")
	require.Nil(t, hiddenOwner.SubjectSlug, "another visitor's chat owner id is blanked")
	require.Equal(t, "chat-hidden-owner", hiddenOwner.SubjectID)

	memberOwner := byID[memberOwnerLogID.String()]
	require.NotNil(t, memberOwner)
	require.NotNil(t, memberOwner.SubjectSlug)
	require.Equal(t, memberID, *memberOwner.SubjectSlug)

	staff := byID[staffLogID.String()]
	require.NotNil(t, staff)
	require.Empty(t, staff.ActorID, "a staff actor's id is blanked like any other non-member")
	require.Nil(t, staff.ActorSlug)

	filtered, err := ti.service.List(visitorBCtx, &gen.ListPayload{ActorID: new(staffID)})
	require.NoError(t, err)
	require.Empty(t, filtered.Logs)
}
