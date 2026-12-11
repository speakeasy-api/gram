package usersessions_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	featuresrepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

// seedResourceSession seeds a live session; an empty refreshTokenHash leaves
// it without a refresh token.
func seedResourceSession(t *testing.T, ctx context.Context, ti *testInstance, issuerID uuid.UUID, subject, resource, refreshTokenHash string) {
	t.Helper()

	_, err := testrepo.New(ti.conn).InsertUserSessionWithResourceFixture(ctx, testrepo.InsertUserSessionWithResourceFixtureParams{
		SubjectUrn:          subject,
		Resource:            pgtype.Text{String: resource, Valid: resource != ""},
		RefreshTokenHash:    pgtype.Text{String: refreshTokenHash, Valid: refreshTokenHash != ""},
		UserSessionIssuerID: issuerID,
	})
	require.NoError(t, err)
}

func modeImpact(t *testing.T, ctx context.Context, ti *testInstance, issuerID uuid.UUID, mode authserver.Mode) *orggen.UserSessionIssuerAuthorizationServerModeImpact {
	t.Helper()

	impact, err := ti.service.GetAuthorizationServerModeImpact(ctx, &orggen.GetAuthorizationServerModeImpactPayload{ID: issuerID.String(), AuthorizationServerMode: string(mode)})
	require.NoError(t, err)
	return impact
}

func setMode(ctx context.Context, ti *testInstance, issuerID uuid.UUID, mode authserver.Mode) (*types.UserSessionIssuer, error) {
	issuer, err := ti.service.SetAuthorizationServerMode(ctx, &orggen.SetAuthorizationServerModePayload{ID: issuerID.String(), AuthorizationServerMode: string(mode)})
	if err != nil {
		return nil, fmt.Errorf("set authorization server mode: %w", err)
	}
	return issuer, nil
}

// Entering shared mode keeps every session: per-endpoint authorization
// servers serve whatever the mode.
func TestSetAuthorizationServerModeToShared(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	issuerID := createOrganizationIssuer(t, ctx, ti, "to-shared")
	attachIssuerToolset(t, ctx, ti, *authCtx.ProjectID, issuerID, "to-shared-toolset")
	seedResourceSession(t, ctx, ti, issuerID, "user:endpoint-person", "", uuid.NewString())

	impact := modeImpact(t, ctx, ti, issuerID, authserver.ModeShared)
	require.True(t, impact.Changes)
	require.Equal(t, testServerURL, impact.AuthorizationServerBefore)
	require.Equal(t, testServerURL+authserver.SharedPath(issuerID), impact.AuthorizationServerAfter)
	require.Equal(t, 1, impact.McpServerCount)
	require.Zero(t, impact.ReauthorizationSessionCount)
	require.Nil(t, impact.UnavailableReason)
	require.False(t, impact.EnterpriseManagedAuthConfigured)

	switched, err := setMode(ctx, ti, issuerID, authserver.ModeShared)
	require.NoError(t, err)
	require.Equal(t, string(authserver.ModeShared), switched.AuthorizationServerMode)
	require.Equal(t, testServerURL+authserver.SharedPath(issuerID), *switched.IssuerURL)

	updateAudit, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	before, err := audittest.DecodeAuditData(updateAudit.BeforeSnapshot)
	require.NoError(t, err)
	after, err := audittest.DecodeAuditData(updateAudit.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, string(authserver.ModeEndpoint), before["AuthorizationServerMode"])
	require.Equal(t, string(authserver.ModeShared), after["AuthorizationServerMode"])

	require.False(t, modeImpact(t, ctx, ti, issuerID, authserver.ModeShared).Changes, "it is already shared")
}

// Leaving shared mode retires the shared authorization server's sessions, and
// keeps the pin so returning restores the same issuer URL.
func TestSetAuthorizationServerModeLeavingShared(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuerID := createOrganizationIssuer(t, ctx, ti, "leave-shared")
	pinned := testAuthenticationHostURL + authserver.SharedPath(issuerID)
	setIssuerShared(t, ctx, ti, issuerID, pinned)
	seedResourceSession(t, ctx, ti, issuerID, "user:shared-person", "https://mcp.example.test/mcp/one", uuid.NewString())
	seedResourceSession(t, ctx, ti, issuerID, "user:other-person", "https://mcp.example.test/mcp/two", uuid.NewString())
	// Never refreshable, so not counted: workload and ID-JAG sessions.
	seedResourceSession(t, ctx, ti, issuerID, "workload:"+uuid.NewString()+":ci", "https://mcp.example.test/mcp/one", "")
	seedResourceSession(t, ctx, ti, issuerID, "user:id-jag-person", "https://mcp.example.test/mcp/one", "id-jag:"+uuid.NewString())
	// A per-endpoint session keeps refreshing.
	seedResourceSession(t, ctx, ti, issuerID, "user:endpoint-person", "", uuid.NewString())

	impact := modeImpact(t, ctx, ti, issuerID, authserver.ModeEndpoint)
	require.True(t, impact.Changes)
	require.Equal(t, pinned, impact.AuthorizationServerBefore)
	require.Equal(t, 2, impact.ReauthorizationSessionCount)

	switched, err := setMode(ctx, ti, issuerID, authserver.ModeEndpoint)
	require.NoError(t, err)
	require.Equal(t, string(authserver.ModeEndpoint), switched.AuthorizationServerMode)
	require.Nil(t, switched.IssuerURL)
	require.False(t, switched.IssuerURLPinned)

	back, err := setMode(ctx, ti, issuerID, authserver.ModeShared)
	require.NoError(t, err)
	require.True(t, back.IssuerURLPinned)
	require.Equal(t, pinned, *back.IssuerURL)
}

func TestGetAuthorizationServerModeImpactReportsEnterpriseManagedAuth(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	target := seedTrustedRemoteSessionIssuerTarget(t, ctx, ti, "ema-target", uuid.NullUUID{}, pgtype.Text{String: authCtx.ActiveOrganizationID, Valid: true})
	targetID := target.String()
	created, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{Slug: "ema-mode", AuthnChallengeMode: "interactive", SessionDurationHours: 24, TrustedRemoteSessionIssuerID: &targetID})
	require.NoError(t, err)

	impact := modeImpact(t, ctx, ti, uuid.MustParse(created.ID), authserver.ModeShared)
	require.True(t, impact.EnterpriseManagedAuthConfigured)
}

func TestSetAuthorizationServerModeRejectsUnknownModes(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuerID := createOrganizationIssuer(t, ctx, ti, "unknown-mode")

	_, err := setMode(ctx, ti, issuerID, authserver.Mode("both"))
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestSetAuthorizationServerModeRBAC(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	issuerID := createOrganizationIssuer(t, ctx, ti, "rbac-mode")

	readCtx := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeOrgRead, authCtx.ActiveOrganizationID))
	modeImpact(t, readCtx, ti, issuerID, authserver.ModeShared)

	_, err := setMode(readCtx, ti, issuerID, authserver.ModeShared)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestSetAuthorizationServerModeHidesOtherOrganizations(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	foreignID := seedOtherOrganizationIssuer(t, ctx, ti)

	_, err := setMode(ctx, ti, foreignID, authserver.ModeShared)
	requireOopsCode(t, err, oops.CodeNotFound)

	_, err = ti.service.GetAuthorizationServerModeImpact(ctx, &orggen.GetAuthorizationServerModeImpactPayload{ID: foreignID.String(), AuthorizationServerMode: string(authserver.ModeShared)})
	requireOopsCode(t, err, oops.CodeNotFound)
}

// The organization's gateway signs clients in with its only organization-wide
// MCP sign-in, so the preview flags that one.
func TestGetAuthorizationServerModeImpactReportsOrganizationGateway(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	organizations := organizationsrepo.New(ti.conn)
	organization, err := organizations.GetOrganizationMetadata(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	_, err = organizations.UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          organization.ID,
		Name:        organization.Name,
		Slug:        organization.Slug,
		WorkosID:    organization.WorkosID,
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)
	// The gateway is off until an organization's setting is cleared.
	settings := featuresrepo.New(ti.conn)
	flag := featuresrepo.EnableFeatureParams{OrganizationID: organization.ID, FeatureName: string(productfeatures.FeatureOrganizationGatewayDisabled)}
	_, err = settings.EnableFeature(ctx, flag)
	require.NoError(t, err)
	_, err = settings.DeleteFeature(ctx, featuresrepo.DeleteFeatureParams(flag))
	require.NoError(t, err)
	issuerID := createOrganizationIssuer(t, ctx, ti, "gateway-mode")
	setIssuerShared(t, ctx, ti, issuerID, "")

	require.True(t, modeImpact(t, ctx, ti, issuerID, authserver.ModeEndpoint).ServesOrganizationGateway)

	createOrganizationIssuer(t, ctx, ti, "second-organization-issuer")
	require.False(t, modeImpact(t, ctx, ti, issuerID, authserver.ModeEndpoint).ServesOrganizationGateway, "two organization-wide sign-ins serve no gateway")
}
