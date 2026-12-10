package auth_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auth"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	featureRepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func organizationIssuers(t *testing.T, ctx context.Context, inst *e2eInstance, organizationID string) []usersessionsrepo.ListOrganizationUserSessionIssuersRow {
	t.Helper()
	rows, err := usersessionsrepo.New(inst.conn).ListOrganizationUserSessionIssuers(ctx, usersessionsrepo.ListOrganizationUserSessionIssuersParams{
		OrganizationID: organizationID, IncludeOrganizational: true, IncludeProjectSpecific: false,
		Cursor: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, LimitValue: 10,
	})
	require.NoError(t, err)
	return rows
}

// Signup creates the organization-level issuer in the transaction that creates
// the organization, so the organization gateway has one issuer to sign in
// through from the start.
func TestRegisterCreatesOrganizationIssuer(t *testing.T) {
	t.Parallel()
	const name = "Issuer Signup Fixture"
	fetcher := &mockWorkOSFetcher{members: map[string][]workos.Member{}, orgs: map[string]*workos.Organization{}}
	info := &MockUserInfo{UserID: "user_issuer_signup_fixture", Email: "issuer-signup@example.test", Organizations: []MockOrganizationEntry{}}
	ctx, inst := newE2EAuthService(t, info, fetcher)
	callback, err := inst.callbackWithNonce(ctx, t)
	require.NoError(t, err)
	ctx, err = inst.sessionManager.Authenticate(ctx, callback.SessionToken)
	require.NoError(t, err)
	before, err := audittest.AuditLogCountByAction(ctx, inst.conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)
	require.NoError(t, inst.service.Register(ctx, &gen.RegisterPayload{OrgName: name}))
	organizationID := orgid.FromWorkOSID("workos_org_" + name)
	_, err = orgrepo.New(inst.conn).GetOrganizationMetadata(ctx, organizationID)
	require.NoError(t, err)

	issuers := organizationIssuers(t, ctx, inst, organizationID)
	require.Len(t, issuers, 1)
	issuer := issuers[0].UserSessionIssuer
	require.Equal(t, usersessions.NewOrganizationIssuerSlug, issuer.Slug)
	after, err := audittest.AuditLogCountByAction(ctx, inst.conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)
	require.Equal(t, before+1, after)
	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, inst.conn, audit.ActionUserSessionIssuerCreate, issuer.ID.String())
	require.NoError(t, err)
	require.Equal(t, organizationID, record.OrganizationID)
	require.Equal(t, string(urn.PrincipalTypeUser), record.ActorType)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.Equal(t, authCtx.UserID, record.ActorID)

	gatewayIssuer, unavailable, err := orggateway.Resolve(ctx, usersessionsrepo.New(inst.conn), organizationID)
	require.NoError(t, err)
	require.Equal(t, orggateway.UnavailabilityNone, unavailable)
	require.Equal(t, issuer.ID, gatewayIssuer)
}

// A login can sync a membership before WorkOS reports the organization's
// creation. That event then finds the row and skips creation, so the login
// provisions the organization as the event would have.
func TestLoginFirstOrganizationIsProvisionedAsNew(t *testing.T) {
	t.Parallel()
	const (
		workosUserID = "user_login_first_fixture"
		workosOrgID  = "org_login_first_fixture"
		orgName      = "Login First Fixture"
	)
	fetcher := &mockWorkOSFetcher{
		members: map[string][]workos.Member{
			workosUserID: {{ID: "om_login_first_fixture", UserID: workosUserID, OrganizationID: workosOrgID, Organization: orgName, RoleSlugs: []string{"member"}}},
		},
		orgs: map[string]*workos.Organization{workosOrgID: {ID: workosOrgID, Name: orgName}},
	}
	info := &MockUserInfo{UserID: workosUserID, Email: "login-first@example.test", Organizations: []MockOrganizationEntry{}}
	ctx, inst := newE2EAuthService(t, info, fetcher)
	_, err := inst.callbackWithNonce(ctx, t)
	require.NoError(t, err)
	organizationID := orgid.FromWorkOSID(workosOrgID)

	seeded, err := featureRepo.New(inst.conn).IsFeatureEnabled(ctx, featureRepo.IsFeatureEnabledParams{
		OrganizationID: organizationID,
		FeatureName:    string(productfeatures.FeaturePlatformMCP),
	})
	require.NoError(t, err)
	require.True(t, seeded, "the default entitlements are seeded")

	grants, err := authz.LoadGrants(ctx, inst.conn, organizationID, []urn.Principal{authz.AllUsersPrincipal()})
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, authz.ScopeMCPAuth, grants[0].Scope)
	require.Equal(t, authz.PersonalAuthClientSelector(), grants[0].Selector)

	issuers := organizationIssuers(t, ctx, inst, organizationID)
	require.Len(t, issuers, 1)
	require.Equal(t, usersessions.NewOrganizationIssuerSlug, issuers[0].UserSessionIssuer.Slug)
	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, inst.conn, audit.ActionUserSessionIssuerCreate, issuers[0].UserSessionIssuer.ID.String())
	require.NoError(t, err)
	require.Equal(t, string(urn.PrincipalTypeSystem), record.ActorType)
}
