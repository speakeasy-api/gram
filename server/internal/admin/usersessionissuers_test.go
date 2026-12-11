package admin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

// An organization never gets a second organization MCP sign-in from
// Consolidation Station: once one exists, create is refused.
func TestCreateOrganizationUserSessionIssuerRefusesSecond(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	hosts := authserver.Hosts{ServerURL: "https://app.example.test", AuthenticationHostBaseURL: "https://id.example.test", PlatformHosts: nil}
	svc.SetOrganizationIssuerService(usersessions.NewOrganizationIssuerService(testenv.NewLogger(t), testenv.NewTracerProvider(t), conn, audit.NewLogger(), hosts), hosts, nil)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{Email: "operator@example.test", OIDCSubject: "staff-subject"})

	const orgID = "org_consolidation_station"
	now := time.Now().UTC()
	require.NoError(t, testrepo.New(conn).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID: orgID, Name: "Consolidation Org", Slug: "consolidation-org", GramAccountType: "enterprise",
		FreeTrialStartedAt: conv.ToPGTimestamptz(now), FreeTrialEndsAt: conv.ToPGTimestamptz(now.Add(14 * 24 * time.Hour)),
	}))

	created, err := svc.CreateOrganizationUserSessionIssuer(ctx, &gen.CreateOrganizationUserSessionIssuerPayload{OrganizationID: orgID, Slug: "default"})
	require.NoError(t, err)
	require.Equal(t, "default", created.Slug)
	require.Equal(t, "shared", created.AuthorizationServerMode)
	require.False(t, created.UseAuthenticationHost)

	_, err = svc.CreateOrganizationUserSessionIssuer(ctx, &gen.CreateOrganizationUserSessionIssuerPayload{OrganizationID: orgID, Slug: "another"})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "Rename to default")
}
