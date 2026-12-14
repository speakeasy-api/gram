package mcpconnectionhealth_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// inDemoOrganization moves the test instance into the demo organization: a
// fresh project, provider and gateway there, and a caller acting as visitorID.
func (ti *testInstance) inDemoOrganization(t *testing.T, ctx context.Context, visitorID string) context.Context {
	t.Helper()
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)
	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Acme Demo Project",
		Slug:           "acme-demo-" + uuid.NewString()[:8],
		OrganizationID: constants.DemoOrganizationID,
	})
	require.NoError(t, err)
	issuer, err := usersessionsrepo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          project.ID,
		OrganizationID:     pgtype.Text{String: constants.DemoOrganizationID, Valid: true},
		Slug:               "demo-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: 0, Days: 14, Months: 0, Valid: true},
	})
	require.NoError(t, err)
	ti.org, ti.project, ti.issuer = constants.DemoOrganizationID, project.ID, issuer.ID
	ti.server = ti.gateway(t, "Demo gateway")

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	visitor := *authCtx
	visitor.ActiveOrganizationID = constants.DemoOrganizationID
	visitor.ProjectID = &project.ID
	visitor.ProjectSlug = &project.Slug
	visitor.UserID = visitorID
	visitor.Email = new(visitorID + "@visitors.example.com")
	ti.userID = visitorID
	return contextvalues.SetAuthContext(ctx, &visitor)
}

// In the demo organization, connection health names no person: not another
// visitor, and not a member either.
func TestDemoOrganization_ConnectionHealthNamesNoPerson(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	visitorA := "user_demo_visitor_a_" + uuid.NewString()[:8]
	ctx = ti.inDemoOrganization(t, ctx, visitorA)

	var secrets []string
	for _, p := range []struct {
		id     string
		member bool
	}{
		{id: "user_demo_member_" + uuid.NewString()[:8], member: true},
		{id: "user_demo_visitor_b_" + uuid.NewString()[:8], member: false},
	} {
		email := p.id + "@visitors.example.com"
		_, err := usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{ID: p.id, Email: email, DisplayName: "Name of " + p.id, PhotoUrl: conv.PtrToPGText(nil), Admin: false})
		require.NoError(t, err)
		if p.member {
			_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{OrganizationID: constants.DemoOrganizationID, UserID: conv.ToPGText(p.id)})
			require.NoError(t, err)
		}
		subject := urn.NewUserSubject(p.id)
		ti.failOn(t, ti.org, ti.project, ti.server, subject, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer))
		secrets = append(secrets, p.id, subject.String(), email, "Name of "+p.id)
	}
	ti.failOn(t, ti.org, ti.project, ti.server, urn.NewUserSubject(visitorA), 2*time.Hour, mcpconnectionattempts.CodeStaticKeyRejected, mcpconnectionattempts.UserSessionIssuer(ti.issuer))

	responses := ti.walkResponses(t, ctx)
	all := strings.Join(mapValues(responses), "\n")
	require.Contains(t, all, "A person", "the attempts are listed with people hidden")
	for name, body := range responses {
		for _, secret := range secrets {
			require.NotContains(t, body, secret, "%s names a person", name)
		}
		if name != "getSessionActivity" {
			require.Contains(t, body, `"PeopleHidden":true`, name)
		}
	}

	// A filter on another visitor is refused rather than matched.
	_, err := ti.service.ListAttempts(ctx, &gen.ListAttemptsPayload{
		UserSessionIssuerID: ti.issuer.String(),
		From:                ti.rangeFrom(),
		To:                  ti.rangeTo(),
		Filters:             &gen.ConnectionAttemptFilters{People: []string{urn.NewUserSubject(secrets[4]).String()}},
	})
	require.Error(t, err)
}
