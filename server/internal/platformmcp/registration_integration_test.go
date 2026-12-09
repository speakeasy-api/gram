package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	audittestrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	platformoauth "github.com/speakeasy-api/gram/server/internal/platformmcp/oauth"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

var platformMCPInfra *testenv.Environment

func TestMain(m *testing.M) {
	// ClickHouse backs the analytics tools' end-to-end test.
	infra, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
	}
	platformMCPInfra = infra

	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
	}
	os.Exit(code)
}

func TestLiveOrgAdminAuthorizerAcceptsOnlySafeDashboardURL(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"http://app.example.test", "https://user@app.example.test"} {
		parsed, err := url.Parse(raw)
		require.NoError(t, err)
		authorizer := NewLiveOrgAdminAuthorizer(nil, nil).WithDashboardURL(parsed)
		require.Nil(t, authorizer.dashboardURL)
	}

	parsed, err := url.Parse("https://app.example.test/base")
	require.NoError(t, err)
	authorizer := NewLiveOrgAdminAuthorizer(nil, nil).WithDashboardURL(parsed)
	require.NotNil(t, authorizer.dashboardURL)
	parsed.Host = "mutated.example.test"
	require.Equal(t, "app.example.test", authorizer.dashboardURL.Host)
}

func TestLiveExternalAuthorizationUsesCurrentMemberGrants(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_member_authorization")
	require.NoError(t, err)
	organizationID := "org_" + uuid.NewString()
	organizationSlug := "org-" + uuid.NewString()[:8]
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          organizationID,
		Name:        "Platform MCP authorization test organization",
		Slug:        organizationSlug,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, organizationID))

	memberID := "member_" + uuid.NewString()
	seedPlatformMCPAuthorizationMember(t, ctx, conn, organizationID, memberID, authz.SystemRoleMember)
	dashboardURL, err := url.Parse("https://app.example.test")
	require.NoError(t, err)
	engine := authz.NewEngine(testenv.NewLogger(t), conn, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient())
	authorizer := NewLiveOrgAdminAuthorizer(conn, engine).WithDashboardURL(dashboardURL)
	principal := Principal{UserID: memberID, OrganizationID: organizationID, ConnectionID: uuid.NewString(), Generation: uuid.NewString(), ClientID: "client-test", Surface: SurfacePlatformMCP}

	// A caller context may already hold unrelated grants. The transport boundary
	// must replace them with this verified user's current grants.
	inherited := authz.GrantsToContext(ctx, []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, organizationID)})
	prepared, err := authorizer.PrepareExternalContext(inherited, principal)
	require.NoError(t, err)
	authCtx, ok := contextvalues.GetAuthContext(prepared)
	require.True(t, ok)
	require.Equal(t, organizationID, authCtx.ActiveOrganizationID)
	require.Equal(t, memberID, authCtx.UserID)
	require.Equal(t, organizationSlug, authCtx.OrganizationSlug)

	require.NoError(t, authorizer.AuthorizeExternalCall(prepared, principal, ExternalAuthorizationMember))
	require.ErrorIs(t, authorizer.AuthorizeExternalCall(contextvalues.SetAuthContext(ctx, authCtx), principal, ExternalAuthorizationMember), ErrUnavailable)
	err = authorizer.AuthorizeExternalCall(prepared, principal, ExternalAuthorizationOrgAdmin)
	var denied *ExternalAuthorizationError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, "org:admin", denied.RequiredScope)
	require.Equal(t, "https://app.example.test/"+organizationSlug+"/request-access?resource_id="+organizationID+"&scope=org%3Aadmin", denied.RequestAccessURL)
}

func TestMemberResourceDiscoveryUsesLiveRBAC(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_member_discovery")
	require.NoError(t, err)
	principal, allowedProject := seedRegistrationLifecycle(t, ctx, conn)
	seedPlatformMCPAuthorizationMember(t, ctx, conn, principal.OrganizationID, principal.UserID, authz.SystemRoleMember)
	deniedProject, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "Hidden project", Slug: "hidden-" + uuid.NewString()[:8], OrganizationID: principal.OrganizationID,
	})
	require.NoError(t, err)
	seedRegistrationEligibleCohort(t, ctx, conn, deniedProject.ID)

	allowedInventory, err := platformrepo.New(conn).ListPlatformMCPInventoryAuthorizationCandidates(ctx, principal.OrganizationID)
	require.NoError(t, err)
	var allowedMCPID, deniedMCPID uuid.UUID
	for _, candidate := range allowedInventory {
		switch candidate.ProjectID {
		case allowedProject.ID:
			allowedMCPID = candidate.ID
		case deniedProject.ID:
			deniedMCPID = candidate.ID
		}
	}
	require.NotEqual(t, uuid.Nil, allowedMCPID)
	require.NotEqual(t, uuid.Nil, deniedMCPID)

	grant := func(scope authz.Scope, selector authz.Selector) {
		encoded, encodeErr := selector.MarshalJSON()
		require.NoError(t, encodeErr)
		_, grantErr := accessrepo.New(conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
			OrganizationID: principal.OrganizationID,
			PrincipalUrn:   urn.NewPrincipal(urn.PrincipalTypeUser, principal.UserID),
			Scope:          string(scope),
			Selectors:      encoded,
		})
		require.NoError(t, grantErr)
	}
	grant(authz.ScopeProjectRead, authz.NewSelector(authz.ScopeProjectRead, allowedProject.ID.String()))
	// Put more than one internal page of hidden projects before a second visible
	// project. list_projects must keep scanning after the first 100 candidates,
	// without letting hidden rows consume the caller-visible response limit.
	for i := 1; i <= projectCandidatePageSize+1; i++ {
		_, err := testrepo.New(conn).CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
			ID:             uuid.MustParse(fmt.Sprintf("00000000-0000-4000-8000-%012x", i)),
			Name:           fmt.Sprintf("Hidden project %03d", i),
			Slug:           fmt.Sprintf("hidden-project-%03d", i),
			OrganizationID: principal.OrganizationID,
		})
		require.NoError(t, err)
	}
	lateVisibleID := uuid.MustParse("ffffffff-ffff-4fff-bfff-fffffffffffe")
	_, err = testrepo.New(conn).CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
		ID: lateVisibleID, Name: "Late visible project", Slug: "late-visible-project", OrganizationID: principal.OrganizationID,
	})
	require.NoError(t, err)
	grant(authz.ScopeProjectRead, authz.NewSelector(authz.ScopeProjectRead, lateVisibleID.String()))

	mcpSelector := authz.NewSelector(authz.ScopeMCPRead, allowedMCPID.String())
	mcpSelector[authz.SelectorKeyProjectID] = allowedProject.ID.String()
	grant(authz.ScopeMCPRead, mcpSelector)

	// A large unrelated catalogue must not expand the live RBAC check set for a
	// project-scoped lookup or a selective organization-wide search.
	unrelatedToolsetID := uuid.New()
	_, err = testrepo.New(conn).CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID: unrelatedToolsetID, OrganizationID: principal.OrganizationID, ProjectID: deniedProject.ID,
		Name: "Unrelated catalogue toolset", Slug: "unrelated-catalogue-toolset",
	})
	require.NoError(t, err)
	inserted, err := testrepo.New(conn).CreateMCPServerCatalogueFixtures(ctx, testrepo.CreateMCPServerCatalogueFixturesParams{
		ProjectID: deniedProject.ID, NamePrefix: "Unrelated server ", SlugPrefix: "unrelated-server-",
		ToolsetID: uuid.NullUUID{UUID: unrelatedToolsetID, Valid: true}, Visibility: "private", ServerCount: maxInventoryAuthorizationCandidates + 1,
	})
	require.NoError(t, err)
	require.EqualValues(t, maxInventoryAuthorizationCandidates+1, inserted)

	engine := authz.NewEngine(testenv.NewLogger(t), conn, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient())
	prepared, err := NewLiveOrgAdminAuthorizer(conn, engine).PrepareExternalContext(ctx, principal)
	require.NoError(t, err)
	reader := NewPostgresReader(testenv.NewLogger(t), conn).WithAuthorization(engine)
	reader.setInventoryCursorKey("member-discovery-key")

	projects, err := reader.ListProjects(prepared, principal, ListProjectsInput{Limit: 1})
	require.NoError(t, err)
	require.Equal(t, []Project{{ID: allowedProject.ID.String(), Name: allowedProject.Name, Slug: allowedProject.Slug}}, projects.Projects)
	require.True(t, projects.authorizationFiltered)
	require.True(t, projects.Truncated)
	encodedProjects, err := json.Marshal(projects)
	require.NoError(t, err)
	require.NotContains(t, string(encodedProjects), "filtered", "member responses must not disclose hidden projects")

	projects, err = reader.ListProjects(prepared, principal, ListProjectsInput{Limit: 2})
	require.NoError(t, err)
	require.Equal(t, []Project{
		{ID: allowedProject.ID.String(), Name: allowedProject.Name, Slug: allowedProject.Slug},
		{ID: lateVisibleID.String(), Name: "Late visible project", Slug: "late-visible-project"},
	}, projects.Projects)
	require.True(t, projects.authorizationFiltered)
	require.False(t, projects.Truncated)

	inventory, err := reader.FindMCP(prepared, principal, FindMCPInput{Query: "cohort"})
	require.NoError(t, err)
	require.Len(t, inventory.MCPs, 1)
	require.Equal(t, allowedMCPID.String(), inventory.MCPs[0].ID)

	_, err = reader.FindMCP(prepared, principal, FindMCPInput{Query: "unrelated server"})
	require.ErrorIs(t, err, ErrUnavailable, "an over-cap candidate set must fail closed")

	for _, query := range []string{"", "cohort"} {
		for _, selector := range []FindMCPInput{
			{ProjectID: allowedProject.ID.String(), Query: query},
			{ProjectSlug: allowedProject.Slug, Query: query},
		} {
			visible, err := reader.FindMCP(prepared, principal, selector)
			require.NoError(t, err)
			require.Len(t, visible.MCPs, 1)
			require.Equal(t, allowedMCPID.String(), visible.MCPs[0].ID)
		}
		for _, selector := range []FindMCPInput{
			{ProjectID: deniedProject.ID.String(), Query: query},
			{ProjectSlug: deniedProject.Slug, Query: query},
			{ProjectID: uuid.NewString(), Query: query},
			{ProjectSlug: "missing-project", Query: query},
		} {
			hidden, err := reader.FindMCP(prepared, principal, selector)
			require.ErrorIs(t, err, ErrForbidden, "hidden and missing projects must return the same error")
			require.Equal(t, FindMCPOutput{}, hidden)
		}
	}

	for _, target := range []GetMCPInput{
		{ProjectID: deniedProject.ID.String(), MCPID: deniedMCPID.String()},
		{ProjectID: deniedProject.ID.String(), MCPID: uuid.NewString()},
	} {
		_, err = reader.GetMCP(prepared, principal, target)
		require.ErrorIs(t, err, ErrForbidden, "hidden and missing MCPs must return the same error")
	}
}

func TestDelegatedDiagnosticsProjectReadAllowsCustomRoleAndDeniesOtherProjects(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_delegated_diagnostics_authorization")
	require.NoError(t, err)
	principal, allowedProject := seedRegistrationLifecycle(t, ctx, conn)
	seedPlatformMCPAuthorizationMember(t, ctx, conn, principal.OrganizationID, principal.UserID, authz.SystemRoleMember)
	deniedProject, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "Denied diagnostics project", Slug: "denied-diagnostics-" + uuid.NewString()[:8], OrganizationID: principal.OrganizationID,
	})
	require.NoError(t, err)

	role := seedAccessRole(t, ctx, conn, principal.OrganizationID, "diagnostics-reader", "Diagnostics Reader")
	_, err = accessrepo.New(conn).UpsertOrganizationRoleAssignment(ctx, accessrepo.UpsertOrganizationRoleAssignmentParams{
		OrganizationID: principal.OrganizationID, WorkosUserID: "workos-" + principal.UserID, WorkosRoleSlug: "diagnostics-reader",
		UserID: conv.ToPGText(principal.UserID), WorkosMembershipID: conv.ToPGText("membership-" + principal.UserID), WorkosUpdatedAt: conv.ToPGTimestamptz(time.Now().UTC()), WorkosLastEventID: pgtype.Text{},
	})
	require.NoError(t, err)
	selector := authz.NewSelector(authz.ScopeProjectRead, allowedProject.ID.String())
	encoded, err := selector.MarshalJSON()
	require.NoError(t, err)
	_, err = accessrepo.New(conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
		OrganizationID: principal.OrganizationID,
		PrincipalUrn:   role,
		Scope:          string(authz.ScopeProjectRead),
		Selectors:      encoded,
	})
	require.NoError(t, err)

	engine := authz.NewEngine(testenv.NewLogger(t), conn, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient())
	prepared, err := NewLiveOrgAdminAuthorizer(conn, engine).PrepareExternalContext(ctx, principal)
	require.NoError(t, err)
	reader := NewPostgresReader(testenv.NewLogger(t), conn).WithAuthorization(engine)

	resolved, err := reader.ResolveProjectRead(prepared, principal, FindMCPInput{ProjectID: allowedProject.ID.String()})
	require.NoError(t, err)
	require.Equal(t, allowedProject.ID, resolved.ID)

	_, err = reader.ResolveProjectRead(prepared, principal, FindMCPInput{ProjectID: deniedProject.ID.String()})
	require.ErrorIs(t, err, ErrForbidden)
}

func TestLiveOrganizationSelectorAdmitsMembersWithoutOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_member_org_selection")
	require.NoError(t, err)
	organizationID := "org_" + uuid.NewString()
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID: organizationID, Name: "Member organization", Slug: "org-" + uuid.NewString()[:8], WorkosID: pgtype.Text{}, Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, organizationID))
	memberID := "member_" + uuid.NewString()
	seedPlatformMCPAuthorizationMember(t, ctx, conn, organizationID, memberID, authz.SystemRoleMember)

	engine := authz.NewEngine(testenv.NewLogger(t), conn, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient())
	selector := NewLiveOrganizationSelector(conn, NewLiveOrgAdminAuthorizer(conn, engine))
	options, err := selector.EligibleOrganizations(ctx, memberID)
	require.NoError(t, err)
	require.Equal(t, []OrganizationOption{{ID: organizationID, Name: "Member organization"}}, options)
}

func TestLiveExternalAuthorizationPreservesAdminAndRejectsDepartedMember(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_admin_and_departed_authorization")
	require.NoError(t, err)
	organizationID := "org_" + uuid.NewString()
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID: organizationID, Name: "Platform MCP admission test organization", Slug: "org-" + uuid.NewString()[:8], WorkosID: pgtype.Text{}, Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, organizationID))
	adminID := "admin_" + uuid.NewString()
	departedID := "departed_" + uuid.NewString()
	seedPlatformMCPAuthorizationMember(t, ctx, conn, organizationID, adminID, authz.SystemRoleAdmin)
	seedPlatformMCPAuthorizationMember(t, ctx, conn, organizationID, departedID, authz.SystemRoleMember)
	require.NoError(t, organizationsrepo.New(conn).DeleteOrganizationUserRelationship(ctx, organizationsrepo.DeleteOrganizationUserRelationshipParams{OrganizationID: organizationID, UserID: conv.ToPGText(departedID)}))

	engine := authz.NewEngine(testenv.NewLogger(t), conn, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient())
	authorizer := NewLiveOrgAdminAuthorizer(conn, engine)
	admin := Principal{UserID: adminID, OrganizationID: organizationID, ConnectionID: uuid.NewString(), Generation: uuid.NewString(), ClientID: "client-test", Surface: SurfacePlatformMCP}
	prepared, err := authorizer.PrepareExternalContext(ctx, admin)
	require.NoError(t, err)
	require.NoError(t, authorizer.AuthorizeExternalCall(prepared, admin, ExternalAuthorizationOrgAdmin))

	departed := Principal{UserID: departedID, OrganizationID: organizationID, ConnectionID: uuid.NewString(), Generation: uuid.NewString(), ClientID: "client-test", Surface: SurfacePlatformMCP}
	_, err = authorizer.PrepareExternalContext(ctx, departed)
	require.ErrorIs(t, err, ErrForbidden)
}

func seedPlatformMCPAuthorizationMember(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID, userID, roleSlug string) {
	t.Helper()
	_, err := usersrepo.New(conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID: userID, Email: userID + "@example.test", DisplayName: userID, PhotoUrl: conv.PtrToPGText(nil), Admin: false,
	})
	require.NoError(t, err)
	_, err = organizationsrepo.New(conn).UpsertOrganizationUserRelationship(ctx, organizationsrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: organizationID, UserID: conv.ToPGText(userID),
	})
	require.NoError(t, err)
	_, err = accessrepo.New(conn).UpsertOrganizationRoleAssignment(ctx, accessrepo.UpsertOrganizationRoleAssignmentParams{
		OrganizationID: organizationID, WorkosUserID: userID, UserID: conv.ToPGText(userID), WorkosMembershipID: conv.ToPGText("membership_" + userID), WorkosUpdatedAt: conv.ToPGTimestamptz(time.Now().UTC()), WorkosLastEventID: conv.ToPGTextEmpty(""), WorkosRoleSlug: roleSlug,
	})
	require.NoError(t, err)
}

func TestPostgresOAuthStoreRefreshReplayRecordsTerminalTransitionOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_refresh_replay_terminal_metric")
	require.NoError(t, err)

	organizationID := "org_" + uuid.NewString()
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          organizationID,
		Name:        "Platform MCP OAuth test organization",
		Slug:        "org-" + uuid.NewString()[:8],
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	now := time.Now().UTC()
	telemetry := &testOAuthTelemetry{}
	store := NewPostgresOAuthStore(conn).WithTelemetry(telemetry)
	client := platformoauth.Client{ID: "client-" + uuid.NewString(), Name: "Platform MCP OAuth test client", RedirectURIs: []string{"https://client.example.test/callback"}}
	require.NoError(t, store.RegisterClient(ctx, client))
	connection := platformoauth.Connection{ID: uuid.NewString(), ClientID: client.ID, Subject: userSubjectURN("user_" + uuid.NewString()), OrganizationID: organizationID, Generation: uuid.NewString(), AuthorizationExpiresAt: now.Add(platformoauth.AuthorizationLifetime)}
	require.NoError(t, store.RegisterConnection(ctx, connection))
	parent := platformoauth.Session{ID: uuid.NewString(), ClientID: client.ID, Connection: connection, JTI: "jti-" + uuid.NewString(), RefreshHash: "refresh-" + uuid.NewString(), ExpiresAt: now.Add(time.Hour), RefreshExpiresAt: now.Add(30 * 24 * time.Hour)}
	require.NoError(t, store.CreateSession(ctx, parent))
	replacement := parent
	replacement.ID = uuid.NewString()
	replacement.JTI = "jti-" + uuid.NewString()
	replacement.RefreshHash = "refresh-" + uuid.NewString()
	_, err = store.RotateSession(ctx, platformoauth.RotateSessionInput{OrganizationID: organizationID, RefreshHash: parent.RefreshHash, ClientID: client.ID, Generation: connection.Generation, Now: now.Add(time.Minute), Replacement: replacement})
	require.NoError(t, err)

	_, err = store.PrepareRefresh(ctx, platformoauth.PrepareRefreshInput{OrganizationID: organizationID, RefreshHash: parent.RefreshHash, ClientID: client.ID, Now: now.Add(2 * time.Minute)})
	require.ErrorIs(t, err, platformoauth.ErrAlreadyUsed)
	_, err = store.RotateSession(ctx, platformoauth.RotateSessionInput{OrganizationID: organizationID, RefreshHash: parent.RefreshHash, ClientID: client.ID, Generation: connection.Generation, Now: now.Add(3 * time.Minute), Replacement: platformoauth.Session{ID: uuid.NewString(), ClientID: client.ID, Connection: connection, JTI: "jti-" + uuid.NewString(), RefreshHash: "refresh-" + uuid.NewString(), ExpiresAt: now.Add(time.Hour), RefreshExpiresAt: now.Add(30 * 24 * time.Hour)}})
	require.ErrorIs(t, err, platformoauth.ErrAlreadyUsed)
	require.Equal(t, []platformoauth.ReauthorizationReason{platformoauth.ReauthorizationReasonRefreshReuse}, telemetry.terminalTransitionReasons)
}

func TestPostgresOAuthStoreRefreshReplayAfterConnectionRevocationIsTerminal(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_refresh_replay_revoked_connection")
	require.NoError(t, err)

	organizationID := "org_" + uuid.NewString()
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          organizationID,
		Name:        "Platform MCP OAuth test organization",
		Slug:        "org-" + uuid.NewString()[:8],
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	now := time.Now().UTC()
	store := NewPostgresOAuthStore(conn)
	client := platformoauth.Client{ID: "client-" + uuid.NewString(), Name: "Platform MCP OAuth test client", RedirectURIs: []string{"https://client.example.test/callback"}}
	require.NoError(t, store.RegisterClient(ctx, client))
	connection := platformoauth.Connection{
		ID:                     uuid.NewString(),
		ClientID:               client.ID,
		Subject:                userSubjectURN("user_" + uuid.NewString()),
		OrganizationID:         organizationID,
		Generation:             uuid.NewString(),
		AuthorizationExpiresAt: now.Add(platformoauth.AuthorizationLifetime),
	}
	require.NoError(t, store.RegisterConnection(ctx, connection))
	parent := platformoauth.Session{
		ID:               uuid.NewString(),
		ClientID:         client.ID,
		Connection:       connection,
		JTI:              "jti-" + uuid.NewString(),
		RefreshHash:      "refresh-" + uuid.NewString(),
		ExpiresAt:        now.Add(time.Hour),
		RefreshExpiresAt: now.Add(30 * 24 * time.Hour),
	}
	require.NoError(t, store.CreateSession(ctx, parent))
	replacement := parent
	replacement.ID = uuid.NewString()
	replacement.JTI = "jti-" + uuid.NewString()
	replacement.RefreshHash = "refresh-" + uuid.NewString()
	_, err = store.RotateSession(ctx, platformoauth.RotateSessionInput{
		OrganizationID: organizationID,
		RefreshHash:    parent.RefreshHash,
		ClientID:       client.ID,
		Generation:     connection.Generation,
		Now:            now.Add(time.Minute),
		Replacement:    replacement,
	})
	require.NoError(t, err)
	require.NoError(t, store.RevokeConnection(ctx, organizationID, connection.ID, now.Add(2*time.Minute)))

	_, err = store.PrepareRefresh(ctx, platformoauth.PrepareRefreshInput{
		OrganizationID: organizationID,
		RefreshHash:    parent.RefreshHash,
		ClientID:       client.ID,
		Now:            now.Add(3 * time.Minute),
	})
	require.ErrorIs(t, err, platformoauth.ErrAlreadyUsed)

	_, err = store.PrepareRefresh(ctx, platformoauth.PrepareRefreshInput{
		OrganizationID: organizationID,
		RefreshHash:    replacement.RefreshHash,
		ClientID:       client.ID,
		Now:            now.Add(3 * time.Minute),
	})
	require.ErrorIs(t, err, platformoauth.ErrRevoked)
}

func TestPostgresOAuthStoreGenerationRotationRevokesGenerationCommittedWhileWaiting(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_generation_rotation_lock")
	require.NoError(t, err)

	organizationID := "org_" + uuid.NewString()
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          organizationID,
		Name:        "Platform MCP rotation test organization",
		Slug:        "org-" + uuid.NewString()[:8],
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	now := time.Now().UTC()
	store := NewPostgresOAuthStore(conn)
	client := platformoauth.Client{ID: "client-" + uuid.NewString(), Name: "Platform MCP rotation test client", RedirectURIs: []string{"https://client.example.test/callback"}}
	require.NoError(t, store.RegisterClient(ctx, client))
	connection := platformoauth.Connection{ID: uuid.NewString(), ClientID: client.ID, Subject: userSubjectURN("user_" + uuid.NewString()), OrganizationID: organizationID, Generation: uuid.NewString(), AuthorizationExpiresAt: now.Add(platformoauth.AuthorizationLifetime)}
	require.NoError(t, store.RegisterConnection(ctx, connection))

	connectionID := uuid.MustParse(connection.ID)
	intermediateGeneration := uuid.New()
	blockingTx := testenv.BeginTx(t, ctx, conn)
	blockingQueries := platformrepo.New(blockingTx)
	locked, err := blockingQueries.GetPlatformMCPConnectionForUpdate(ctx, platformrepo.GetPlatformMCPConnectionForUpdateParams{ID: connectionID, OrganizationID: organizationID})
	require.NoError(t, err)
	_, err = blockingQueries.RotatePlatformMCPConnectionGeneration(ctx, platformrepo.RotatePlatformMCPConnectionGenerationParams{ConnectionID: connectionID, OrganizationID: organizationID, ActiveGeneration: intermediateGeneration, ReauthorizedAt: timestamp(now.Add(time.Minute)), AuthorizationExpiresAt: timestamp(now.Add(time.Minute).Add(platformoauth.AuthorizationLifetime))})
	require.NoError(t, err)
	intermediateRefreshHash := "refresh-" + uuid.NewString()
	_, err = blockingQueries.CreatePlatformMCPSession(ctx, platformrepo.CreatePlatformMCPSessionParams{ID: uuid.New(), OrganizationID: organizationID, ConnectionID: connectionID, OauthClientID: locked.OauthClientID, ConnectionGeneration: intermediateGeneration, Jti: "jti-" + uuid.NewString(), RefreshTokenHash: intermediateRefreshHash, ExpiresAt: timestamp(now.Add(time.Hour)), RefreshExpiresAt: timestamp(now.Add(24 * time.Hour))})
	require.NoError(t, err)

	finalGeneration := uuid.New()
	rotationResult := make(chan error, 1)
	go func() {
		_, rotateErr := store.RotateConnectionGeneration(ctx, organizationID, connection.ID, finalGeneration.String(), now.Add(2*time.Minute))
		rotationResult <- rotateErr
	}()
	testenv.WaitForBackendsBlockedBy(t, ctx, conn, testenv.BackendPID(blockingTx), 1)

	require.NoError(t, blockingTx.Commit(ctx))
	require.NoError(t, <-rotationResult)
	intermediateSession, err := platformrepo.New(conn).GetPlatformMCPSessionForRefreshForUpdate(ctx, platformrepo.GetPlatformMCPSessionForRefreshForUpdateParams{OrganizationID: organizationID, RefreshTokenHash: intermediateRefreshHash})
	require.NoError(t, err)
	require.True(t, intermediateSession.RevokedAt.Valid, "the rotation must revoke the generation that was current after acquiring the lock")
}

func TestPostgresOAuthStoreTerminalConnectionCannotBeRotatedWithoutAuthorization(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_terminal_generation_rotation")
	require.NoError(t, err)

	organizationID := "org_" + uuid.NewString()
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          organizationID,
		Name:        "Platform MCP terminal rotation test organization",
		Slug:        "org-" + uuid.NewString()[:8],
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	now := time.Now().UTC()
	store := NewPostgresOAuthStore(conn)
	client := platformoauth.Client{ID: "client-" + uuid.NewString(), Name: "Platform MCP terminal rotation test client", RedirectURIs: []string{"https://client.example.test/callback"}}
	require.NoError(t, store.RegisterClient(ctx, client))
	connection := platformoauth.Connection{ID: uuid.NewString(), ClientID: client.ID, Subject: userSubjectURN("user_" + uuid.NewString()), OrganizationID: organizationID, Generation: uuid.NewString(), AuthorizationExpiresAt: now.Add(platformoauth.AuthorizationLifetime)}
	require.NoError(t, store.RegisterConnection(ctx, connection))
	require.NoError(t, store.MarkAuthorizationLost(ctx, organizationID, connection.ID, connection.Generation, now.Add(time.Minute)))

	_, err = store.RotateConnectionGeneration(ctx, organizationID, connection.ID, uuid.NewString(), now.Add(2*time.Minute))
	require.ErrorIs(t, err, platformoauth.ErrRevoked)

	row, err := platformrepo.New(conn).GetPlatformMCPConnectionForUpdate(ctx, platformrepo.GetPlatformMCPConnectionForUpdateParams{ID: uuid.MustParse(connection.ID), OrganizationID: organizationID})
	require.NoError(t, err)
	require.Equal(t, uuid.MustParse(connection.Generation), row.ActiveGeneration)
	require.True(t, row.ReauthorizationRequiredAt.Valid)
	require.Equal(t, string(platformoauth.ReauthorizationReasonAuthorizationLost), row.ReauthorizationReason.String)
}

func TestRegistrationStoreAllowsFreshOrganizationTarget(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_fresh_organization")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)

	eligible, err := store.EligibleCatalogRegistrationTarget(ctx, principal.OrganizationID, project)
	require.NoError(t, err)
	require.True(t, eligible)
}

func TestRegistrationStoreRejectsProjectOutsideOrganization(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_wrong_organization")
	require.NoError(t, err)

	_, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)

	eligible, err := store.EligibleCatalogRegistrationTarget(ctx, "org_"+uuid.NewString(), project)
	require.NoError(t, err)
	require.False(t, eligible)
}

func TestRegistrationStoreAllowsLegacyToolsetBackedServer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_legacy_toolset")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	toolset, err := toolsetsrepo.New(conn).CreateToolset(ctx, toolsetsrepo.CreateToolsetParams{
		OrganizationID: principal.OrganizationID,
		ProjectID:      project.ID,
		Name:           "Legacy hosted server",
		Slug:           "legacy-" + uuid.NewString()[:8],
	})
	require.NoError(t, err)
	_, err = mcpserversrepo.New(conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:         uuid.New(),
		ProjectID:  project.ID,
		Name:       conv.ToPGText("Legacy hosted server"),
		Slug:       conv.ToPGText("legacy-server-" + uuid.NewString()[:8]),
		ToolsetID:  uuid.NullUUID{UUID: toolset.ID, Valid: true},
		Visibility: "private",
	})
	require.NoError(t, err)

	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	eligible, err := store.EligibleCatalogRegistrationTarget(ctx, principal.OrganizationID, project)
	require.NoError(t, err)
	require.True(t, eligible)

	request := registrationRequest(project, "reviewed", "legacy-coexistence-key")
	receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
	require.NoError(t, err)
	completed, err := store.CompleteRegistrationWithRemoteURL(ctx, principal, project, request, receipt, "https://reviewed.example.test/mcp")
	require.NoError(t, err)
	require.Equal(t, receiptStatusSucceeded, completed.Status)
	require.Equal(t, receiptResultRegistered, completed.ResultCode)
}

func TestRegistrationStoreRegistersManyServersInOneProject(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_many")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)

	registrationIDs := make(map[uuid.UUID]struct{})
	for i := range 6 {
		name := fmt.Sprintf("server-%d", i)
		request := registrationRequest(project, name, name+"-key")
		receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
		require.NoError(t, err)
		receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
		require.NoError(t, err)
		receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, principal, project, request, receipt, "https://reviewed.example.test/"+name)
		require.NoError(t, err)
		require.Equal(t, receiptResultRegistered, receipt.ResultCode)
		registrationIDs[receipt.RegistrationID.UUID] = struct{}{}
	}
	require.Len(t, registrationIDs, 6)
}

func TestRegistrationStoreCompleteRegistrationConvergesPrivateComponents(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := CatalogRegistrationRequest{
		ProjectSlug:      project.Slug,
		SourceKind:       "catalog",
		CatalogProvider:  "fixture",
		CatalogReference: "reviewed-reference",
		IdempotencyKey:   "registration-key",
		InputHash:        catalogRegistrationInputHash(project.Slug, "catalog", "fixture", "reviewed-reference"),
	}

	receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
	require.NoError(t, err)

	const remoteURL = "https://reviewed.example.test/mcp"
	completed, err := store.CompleteRegistration(ctx, principal, project, request, receipt, resolvedCatalogConfiguration{
		remoteURL:   remoteURL,
		displayName: "Reviewed MCP",
		headers: []resolvedCatalogHeader{{
			name:     "X-API-Key",
			required: true,
			secret:   true,
		}},
	})
	require.NoError(t, err)
	require.Equal(t, receiptStatusSucceeded, completed.Status)
	require.True(t, completed.RegistrationID.Valid)

	registration, err := platformrepo.New(conn).GetActivePlatformMCPCatalogRegistration(ctx, platformrepo.GetActivePlatformMCPCatalogRegistrationParams{
		OrganizationID:   principal.OrganizationID,
		ProjectID:        project.ID,
		SourceKind:       request.SourceKind,
		CatalogProvider:  request.CatalogProvider,
		CatalogReference: request.CatalogReference,
	})
	require.NoError(t, err)
	require.Equal(t, registrationStatusRegistered, registration.Status)
	require.True(t, registration.RemoteMcpServerID.Valid)
	require.True(t, registration.RemoteMcpServerOwned)
	require.True(t, registration.UserSessionIssuerID.Valid)
	require.True(t, registration.UserSessionIssuerOwned)
	require.True(t, registration.McpServerID.Valid)
	require.True(t, registration.McpServerOwned)
	require.True(t, registration.McpEndpointID.Valid)
	require.True(t, registration.McpEndpointOwned)

	remote, err := remotemcprepo.New(conn).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{ID: registration.RemoteMcpServerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	require.Equal(t, "streamable-http", remote.TransportType)
	require.Equal(t, "Reviewed MCP source", remote.Name.String)
	require.Equal(t, remoteURL, remote.Url)
	headers, err := remotemcprepo.New(conn).ListServerHeaders(ctx, remotemcprepo.ListServerHeadersParams{RemoteMcpServerID: remote.ID, ProjectID: project.ID})
	require.NoError(t, err)
	require.Len(t, headers, 1)
	require.Equal(t, "X-API-Key", headers[0].Name)
	require.True(t, headers[0].IsSecret)
	require.True(t, headers[0].Value.Valid)
	require.Empty(t, headers[0].Value.String)
	require.False(t, headers[0].ValueFromRequestHeader.Valid)
	declaredSecret := []CatalogConfigurationField{{Key: "header:x-api-key", Kind: "header", Name: "X-API-Key", Required: true, Secret: true}}
	pending, err := store.ResolveRegistrationPendingSecretFields(ctx, principal, project, registration.ID, declaredSecret)
	require.NoError(t, err)
	require.Equal(t, declaredSecret, pending)

	issuer, err := usersessionsrepo.New(conn).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{ID: registration.UserSessionIssuerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	require.Equal(t, "interactive", issuer.AuthnChallengeMode)

	server, err := mcpserversrepo.New(conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: registration.McpServerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	require.Equal(t, "private", server.Visibility)
	require.Equal(t, "Reviewed MCP", server.Name.String)
	require.Equal(t, registration.RemoteMcpServerID.UUID, server.RemoteMcpServerID.UUID)
	require.Equal(t, registration.UserSessionIssuerID.UUID, server.UserSessionIssuerID.UUID)

	endpoint, err := mcpendpointsrepo.New(conn).GetMCPEndpointByID(ctx, mcpendpointsrepo.GetMCPEndpointByIDParams{ID: registration.McpEndpointID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	require.True(t, endpoint.McpServerID.Valid)
	require.Equal(t, registration.McpServerID.UUID, endpoint.McpServerID.UUID)
	require.True(t, strings.HasPrefix(endpoint.Slug, "org-"), "endpoint slug must be organization-prefixed")

	storedReceipt, err := platformrepo.New(conn).GetPlatformMCPOperationReceipt(ctx, platformrepo.GetPlatformMCPOperationReceiptParams{
		OrganizationID: principal.OrganizationID,
		UserID:         conv.ToPGText(principal.UserID),
		SubjectUrn:     userSubjectURN(principal.UserID),
		ProjectID:      project.ID,
		Operation:      operationRegisterCatalogMCP,
		IdempotencyKey: request.IdempotencyKey,
	})
	require.NoError(t, err)
	require.Equal(t, receiptStatusSucceeded, storedReceipt.Status)
	require.Equal(t, registration.ID, storedReceipt.RegistrationID.UUID)

	handoffBinding := SetupHandoffBinding{
		ProjectID:        project.ID,
		RegistrationID:   registration.ID,
		ProviderKey:      request.CatalogProvider,
		CatalogReference: request.CatalogReference,
		Intent:           "provider_setup",
	}
	issuedHandoff, err := store.IssueSetupHandoff(ctx, principal, handoffBinding, time.Now().UTC())
	require.NoError(t, err)
	require.NotEmpty(t, issuedHandoff.Value)
	persistedHandoffHash, err := testrepo.New(conn).GetPlatformMCPSetupHandoffHashFixture(ctx, issuedHandoff.ID)
	require.NoError(t, err)
	require.Equal(t, setupHandoffHash(issuedHandoff.Value), persistedHandoffHash)
	require.NotEqual(t, issuedHandoff.Value, persistedHandoffHash)
	adapters := NewProviderAdapters([]ProviderAdapter{deterministicProviderAdapter{providerKey: request.CatalogProvider}})
	_, err = store.BeginProviderSetup(ctx, principal, handoffBinding, issuedHandoff.Value, NewProviderAdapters(nil))
	require.ErrorIs(t, err, ErrProviderAdapterUnavailable, "an unavailable adapter must not consume the handoff")
	_, err = store.BeginProviderSetup(ctx, principal, handoffBinding, issuedHandoff.Value, adapters)
	require.NoError(t, err)
	assertSetupMilestone(t, ctx, conn, principal.OrganizationID, project.ID, request.CatalogProvider+":"+request.CatalogReference, issuedHandoff.ID, "provider_setup_started")
	ready, err := store.ProbeProviderReadiness(ctx, principal, project.ID, registration.ID, adapters)
	require.NoError(t, err)
	require.Equal(t, ReadinessReady, ready.State)
	assertSetupMilestone(t, ctx, conn, principal.OrganizationID, project.ID, request.CatalogProvider+":"+request.CatalogReference, issuedHandoff.ID, "provider_setup_succeeded")
	assertSetupMilestone(t, ctx, conn, principal.OrganizationID, project.ID, request.CatalogProvider+":"+request.CatalogReference, issuedHandoff.ID, "platform_flow_ready")
	_, err = store.BeginProviderSetup(ctx, principal, handoffBinding, issuedHandoff.Value, adapters)
	require.ErrorIs(t, err, ErrSetupHandoffInvalid)
	for _, action := range []audit.Action{audit.ActionPlatformMcpRegistrationHandoffIssue, audit.ActionPlatformMcpRegistrationHandoffRedeem} {
		handoffAudit, err := audittest.LatestAuditLogByAction(ctx, conn, action)
		require.NoError(t, err)
		handoffMetadata, err := audittest.DecodeAuditData(handoffAudit.Metadata)
		require.NoError(t, err)
		require.Equal(t, issuedHandoff.ID.String(), handoffMetadata["handoff_id"])
		require.Equal(t, handoffBinding.Intent, handoffMetadata["intent"])
		require.NotContains(t, string(handoffAudit.Metadata), issuedHandoff.Value)
		require.NotContains(t, string(handoffAudit.Metadata), setupHandoffHash(issuedHandoff.Value))
	}

	preflightHandoff, err := store.IssueSetupHandoff(ctx, principal, handoffBinding, time.Now().UTC())
	require.NoError(t, err)
	preflightErr := errors.New("provider preflight unavailable")
	_, err = store.BeginProviderSetup(ctx, principal, handoffBinding, preflightHandoff.Value, NewProviderAdapters([]ProviderAdapter{deterministicProviderAdapter{providerKey: request.CatalogProvider, preflightErr: preflightErr}}))
	require.ErrorIs(t, err, preflightErr)
	_, err = store.BeginProviderSetup(ctx, principal, handoffBinding, preflightHandoff.Value, adapters)
	require.NoError(t, err, "preflight failure must leave the handoff redeemable")

	failedSetupHandoff, err := store.IssueSetupHandoff(ctx, principal, handoffBinding, time.Now().UTC())
	require.NoError(t, err)
	beginErr := errors.New("provider setup unavailable")
	_, err = store.BeginProviderSetup(ctx, principal, handoffBinding, failedSetupHandoff.Value, NewProviderAdapters([]ProviderAdapter{deterministicProviderAdapter{providerKey: request.CatalogProvider, beginErr: beginErr}}))
	require.ErrorIs(t, err, ErrSetupHandoffReissueRequired)
	require.ErrorIs(t, err, beginErr)
	_, err = store.BeginProviderSetup(ctx, principal, handoffBinding, failedSetupHandoff.Value, adapters)
	require.ErrorIs(t, err, ErrSetupHandoffInvalid, "post-consume setup failures require a new handoff")

	expiredHandoffBinding := handoffBinding
	expiredHandoffBinding.Intent = "expired_provider_setup"
	expiredDashboardHandoff, err := store.IssueSetupHandoff(ctx, principal, expiredHandoffBinding, time.Now().UTC())
	require.NoError(t, err)
	err = testrepo.New(conn).ExpirePlatformMCPSetupHandoffFixture(ctx, expiredDashboardHandoff.ID)
	require.NoError(t, err)
	_, err = platformrepo.New(conn).GetPlatformMCPSetupHandoffForDashboardStart(ctx, platformrepo.GetPlatformMCPSetupHandoffForDashboardStartParams{
		HandoffHash:    setupHandoffHash(expiredDashboardHandoff.Value),
		OrganizationID: principal.OrganizationID,
		UserID:         conv.ToPGText(principal.UserID),
		SubjectUrn:     userSubjectURN(principal.UserID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "dashboard setup rejects an expired handoff")

	invalidatedHandoffBinding := handoffBinding
	invalidatedHandoffBinding.Intent = "invalidated_provider_setup"
	invalidatedDashboardHandoff, err := store.IssueSetupHandoff(ctx, principal, invalidatedHandoffBinding, time.Now().UTC())
	require.NoError(t, err)
	_, err = store.IssueSetupHandoff(ctx, principal, invalidatedHandoffBinding, time.Now().UTC())
	require.NoError(t, err)
	dashboardHandoff, err := store.IssueSetupHandoff(ctx, principal, handoffBinding, time.Now().UTC())
	require.NoError(t, err)
	_, err = platformrepo.New(conn).GetPlatformMCPSetupHandoffForDashboardStart(ctx, platformrepo.GetPlatformMCPSetupHandoffForDashboardStartParams{
		HandoffHash:    setupHandoffHash(invalidatedDashboardHandoff.Value),
		OrganizationID: principal.OrganizationID,
		UserID:         conv.ToPGText(principal.UserID),
		SubjectUrn:     userSubjectURN(principal.UserID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "dashboard setup rejects an invalidated handoff")
	dashboardStart, err := platformrepo.New(conn).GetPlatformMCPSetupHandoffForDashboardStart(ctx, platformrepo.GetPlatformMCPSetupHandoffForDashboardStartParams{
		HandoffHash:    setupHandoffHash(dashboardHandoff.Value),
		OrganizationID: principal.OrganizationID,
		UserID:         conv.ToPGText(principal.UserID),
		SubjectUrn:     userSubjectURN(principal.UserID),
	})
	require.NoError(t, err)
	require.Equal(t, registration.ID, dashboardStart.RegistrationID)
	require.Equal(t, project.ID, dashboardStart.ProjectID)
	require.Equal(t, project.Slug, dashboardStart.ProjectSlug)
	require.Equal(t, handoffBinding.ProviderKey, dashboardStart.ProviderKey)
	require.Equal(t, handoffBinding.CatalogReference, dashboardStart.CatalogReference)

	_, err = platformrepo.New(conn).GetPlatformMCPSetupHandoffForDashboardStart(ctx, platformrepo.GetPlatformMCPSetupHandoffForDashboardStartParams{
		HandoffHash:    setupHandoffHash(dashboardHandoff.Value),
		OrganizationID: principal.OrganizationID,
		SubjectUrn:     userSubjectURN("another-user"),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a dashboard session for another subject cannot start setup")
	_, err = platformrepo.New(conn).GetPlatformMCPSetupHandoffForDashboardStart(ctx, platformrepo.GetPlatformMCPSetupHandoffForDashboardStartParams{
		HandoffHash:    setupHandoffHash(dashboardHandoff.Value),
		OrganizationID: "another-organization",
		SubjectUrn:     userSubjectURN(principal.UserID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a dashboard session for another organization cannot start setup")

	dashboardGate := &testRegistrationGate{enabled: true}
	dashboardAuthorizer := &testAuthorizer{}
	dashboardSetup := NewDashboardSetupService(store, dashboardGate, dashboardAuthorizer, adapters, testOperationBudget())
	providerSetup, err := dashboardSetup.StartDashboardSetup(ctx, principal.UserID, principal.OrganizationID, dashboardHandoff.Value)
	require.NoError(t, err)
	require.Equal(t, "https://provider.test/authorize", providerSetup.AuthorizationURL)
	require.Equal(t, principal.OrganizationID, dashboardGate.organizationID)
	require.Equal(t, project.Slug, dashboardGate.projectSlug)
	require.Equal(t, 1, dashboardGate.calls, "dashboard setup must evaluate the registration gate")
	require.Equal(t, 1, dashboardAuthorizer.calls, "dashboard setup must reauthorize the active organization")
	_, err = dashboardSetup.StartDashboardSetup(ctx, principal.UserID, principal.OrganizationID, dashboardHandoff.Value)
	require.ErrorIs(t, err, ErrSetupHandoffInvalid, "dashboard setup must consume the handoff exactly once")

	gateDisabledHandoff, err := store.IssueSetupHandoff(ctx, principal, handoffBinding, time.Now().UTC())
	require.NoError(t, err)
	dashboardGate.enabled = false
	_, err = dashboardSetup.StartDashboardSetup(ctx, principal.UserID, principal.OrganizationID, gateDisabledHandoff.Value)
	require.ErrorIs(t, err, ErrRegistrationUnavailable)
	dashboardGate.enabled = true
	_, err = dashboardSetup.StartDashboardSetup(ctx, principal.UserID, principal.OrganizationID, gateDisabledHandoff.Value)
	require.NoError(t, err, "a disabled gate must not consume the handoff")
	dashboardAuthorizer.err = ErrForbidden
	authorizationDeniedHandoff, err := store.IssueSetupHandoff(ctx, principal, handoffBinding, time.Now().UTC())
	require.NoError(t, err)
	_, err = dashboardSetup.StartDashboardSetup(ctx, principal.UserID, principal.OrganizationID, authorizationDeniedHandoff.Value)
	require.ErrorIs(t, err, ErrForbidden)
	dashboardAuthorizer.err = nil
	_, err = dashboardSetup.StartDashboardSetup(ctx, principal.UserID, principal.OrganizationID, authorizationDeniedHandoff.Value)
	require.NoError(t, err, "an authorization denial must not consume the handoff")

	rotatedGenerationHandoff, err := store.IssueSetupHandoff(ctx, principal, handoffBinding, time.Now().UTC())
	require.NoError(t, err)
	connectionID := connectionIDFromPrincipal(t, principal)
	oldGeneration := connectionIDFromPrincipalGeneration(t, principal)
	newGeneration := uuid.New()
	_, err = platformrepo.New(conn).RotatePlatformMCPConnectionGeneration(ctx, platformrepo.RotatePlatformMCPConnectionGenerationParams{
		ActiveGeneration:       newGeneration,
		ReauthorizedAt:         timestamp(time.Now().UTC()),
		AuthorizationExpiresAt: timestamp(time.Now().UTC().Add(90 * 24 * time.Hour)),
		ConnectionID:           connectionID,
		OrganizationID:         principal.OrganizationID,
	})
	require.NoError(t, err)
	_, err = platformrepo.New(conn).GetPlatformMCPSetupHandoffForDashboardStart(ctx, platformrepo.GetPlatformMCPSetupHandoffForDashboardStartParams{
		HandoffHash:    setupHandoffHash(rotatedGenerationHandoff.Value),
		OrganizationID: principal.OrganizationID,
		UserID:         conv.ToPGText(principal.UserID),
		SubjectUrn:     userSubjectURN(principal.UserID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "dashboard setup rejects a handoff after connection generation rotation")
	_, err = platformrepo.New(conn).ConsumePlatformMCPSetupHandoff(ctx, platformrepo.ConsumePlatformMCPSetupHandoffParams{
		HandoffHash:          setupHandoffHash(rotatedGenerationHandoff.Value),
		OrganizationID:       principal.OrganizationID,
		ProjectID:            handoffBinding.ProjectID,
		RegistrationID:       handoffBinding.RegistrationID,
		ConnectionID:         uuid.NullUUID{UUID: connectionID, Valid: true},
		ConnectionGeneration: uuid.NullUUID{UUID: oldGeneration, Valid: true},
		ProviderKey:          handoffBinding.ProviderKey,
		Intent:               handoffBinding.Intent,
		SubjectUrn:           userSubjectURN(principal.UserID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a rotated Platform connection cannot redeem an issued handoff")
	principal.Generation = newGeneration.String()

	readiness, err := store.ProbeProviderReadiness(ctx, principal, project.ID, registration.ID, adapters)
	require.NoError(t, err)
	require.Equal(t, ReadinessReady, readiness.State)
	require.Equal(t, "authenticated_initialize_tools_list", readiness.EvidenceCode)

	secondClient, err := platformrepo.New(conn).CreatePlatformMCPOAuthClient(ctx, platformrepo.CreatePlatformMCPOAuthClientParams{
		ClientID:              "client-" + uuid.NewString(),
		ClientSecretHash:      pgtype.Text{},
		ClientName:            "Platform MCP second test client",
		RedirectUris:          []string{"https://client.example.test/callback"},
		ClientSecretExpiresAt: pgtype.Timestamptz{},
	})
	require.NoError(t, err)
	secondConnectionID := uuid.New()
	secondGeneration := uuid.New()
	_, err = platformrepo.New(conn).CreatePlatformMCPConnection(ctx, platformrepo.CreatePlatformMCPConnectionParams{
		ID:                     secondConnectionID,
		OrganizationID:         principal.OrganizationID,
		SubjectUrn:             userSubjectURN(principal.UserID),
		OauthClientID:          secondClient.ID,
		ActiveGeneration:       secondGeneration,
		AuthorizationExpiresAt: timestamp(time.Now().UTC().Add(90 * 24 * time.Hour)),
	})
	require.NoError(t, err)
	secondPrincipal := principal
	secondPrincipal.ConnectionID = secondConnectionID.String()
	secondPrincipal.Generation = secondGeneration.String()
	_, err = store.ProbeProviderReadiness(ctx, secondPrincipal, project.ID, registration.ID, adapters)
	require.NoError(t, err, "a second active connection for the creating user may manage the registration")

	revokedConnectionHandoff, err := store.IssueSetupHandoff(ctx, secondPrincipal, handoffBinding, time.Now().UTC())
	require.NoError(t, err)
	_, err = platformrepo.New(conn).RevokePlatformMCPConnection(ctx, platformrepo.RevokePlatformMCPConnectionParams{
		RevokedAt:      timestamp(time.Now().UTC()),
		ID:             secondConnectionID,
		OrganizationID: principal.OrganizationID,
	})
	require.NoError(t, err)
	_, err = platformrepo.New(conn).GetPlatformMCPSetupHandoffForDashboardStart(ctx, platformrepo.GetPlatformMCPSetupHandoffForDashboardStartParams{
		HandoffHash:    setupHandoffHash(revokedConnectionHandoff.Value),
		OrganizationID: secondPrincipal.OrganizationID,
		SubjectUrn:     userSubjectURN(secondPrincipal.UserID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "dashboard setup rejects a handoff after connection revocation")
	_, err = platformrepo.New(conn).ConsumePlatformMCPSetupHandoff(ctx, platformrepo.ConsumePlatformMCPSetupHandoffParams{
		HandoffHash:          setupHandoffHash(revokedConnectionHandoff.Value),
		OrganizationID:       secondPrincipal.OrganizationID,
		ProjectID:            handoffBinding.ProjectID,
		RegistrationID:       handoffBinding.RegistrationID,
		ConnectionID:         uuid.NullUUID{UUID: secondConnectionID, Valid: true},
		ConnectionGeneration: uuid.NullUUID{UUID: secondGeneration, Valid: true},
		ProviderKey:          handoffBinding.ProviderKey,
		Intent:               handoffBinding.Intent,
		SubjectUrn:           userSubjectURN(secondPrincipal.UserID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a revoked Platform connection cannot redeem an issued handoff")

	foreignClient, err := platformrepo.New(conn).CreatePlatformMCPOAuthClient(ctx, platformrepo.CreatePlatformMCPOAuthClientParams{
		ClientID:              "client-" + uuid.NewString(),
		ClientSecretHash:      pgtype.Text{},
		ClientName:            "Platform MCP foreign test client",
		RedirectUris:          []string{"https://client.example.test/callback"},
		ClientSecretExpiresAt: pgtype.Timestamptz{},
	})
	require.NoError(t, err)
	foreignConnectionID := uuid.New()
	foreignGeneration := uuid.New()
	foreignUserID := "user_" + uuid.NewString()
	_, err = platformrepo.New(conn).CreatePlatformMCPConnection(ctx, platformrepo.CreatePlatformMCPConnectionParams{
		ID:                     foreignConnectionID,
		OrganizationID:         principal.OrganizationID,
		SubjectUrn:             userSubjectURN(foreignUserID),
		OauthClientID:          foreignClient.ID,
		ActiveGeneration:       foreignGeneration,
		AuthorizationExpiresAt: timestamp(time.Now().UTC().Add(90 * 24 * time.Hour)),
	})
	require.NoError(t, err)
	foreignPrincipal := Principal{
		UserID:         foreignUserID,
		OrganizationID: principal.OrganizationID,
		ConnectionID:   foreignConnectionID.String(),
		Generation:     foreignGeneration.String(),
	}
	// Who added the server does not matter: RBAC admits the caller before the
	// store runs, and the store only checks that the connection is the caller's own.
	_, err = store.ProbeProviderReadiness(ctx, foreignPrincipal, project.ID, registration.ID, adapters)
	require.NoError(t, err, "another member manages the registration through their own connection")

	borrowed := foreignPrincipal
	borrowed.UserID = principal.UserID
	_, err = store.ProbeProviderReadiness(ctx, borrowed, project.ID, registration.ID, adapters)
	require.ErrorIs(t, err, ErrReadinessInvalid, "a connection that belongs to another user is never accepted")

	foreignRequest := request
	foreignRequest.IdempotencyKey = "foreign-registration-key"
	foreignReceipt, err := store.BeginReceipt(ctx, foreignPrincipal, project, foreignRequest, time.Now().UTC())
	require.NoError(t, err)
	foreignConverged, err := store.ConvergeRegistration(ctx, foreignPrincipal, project, foreignRequest, foreignReceipt)
	require.NoError(t, err, "another member converges onto the existing registration")
	require.Equal(t, registration.ID, foreignConverged.RegistrationID.UUID, "converging never creates a second registration for the same catalogue server")

	auditRecord, err := audittest.LatestAuditLogByAction(ctx, conn, audit.ActionPlatformMcpRegistrationCreate)
	require.NoError(t, err)
	require.Equal(t, project.ID, auditRecord.ProjectID.UUID)
	require.Equal(t, "platform_mcp_registration", auditRecord.SubjectType)
	metadata, err := audittest.DecodeAuditData(auditRecord.Metadata)
	require.NoError(t, err)
	require.Equal(t, request.CatalogProvider, metadata["catalog_provider"])
	require.Equal(t, request.CatalogReference, metadata["catalog_reference"])
	require.Equal(t, registration.RemoteMcpServerID.UUID.String(), metadata["remote_mcp_server_id"])
	require.Equal(t, registration.UserSessionIssuerID.UUID.String(), metadata["user_session_issuer_id"])
	require.Equal(t, registration.McpServerID.UUID.String(), metadata["mcp_server_id"])
	require.Equal(t, registration.McpEndpointID.UUID.String(), metadata["mcp_endpoint_id"])
	require.NotContains(t, string(auditRecord.Metadata), remoteURL)

	outboxPayload, err := audittestrepo.New(conn).GetLatestOutboxPayloadByOrg(ctx, audittestrepo.GetLatestOutboxPayloadByOrgParams{
		OrganizationID: principal.OrganizationID,
		EventType:      "audit_log.platform_mcp_registration_event_v1",
	})
	require.NoError(t, err)
	require.NotContains(t, string(outboxPayload), remoteURL)

	auditCount, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionPlatformMcpRegistrationCreate)
	require.NoError(t, err)
	replayedRequest := request
	replayedRequest.IdempotencyKey = "registration-key-replay"
	replayedReceipt, err := store.BeginReceipt(ctx, principal, project, replayedRequest, time.Now().UTC())
	require.NoError(t, err)
	replayedReceipt, err = store.ConvergeRegistration(ctx, principal, project, replayedRequest, replayedReceipt)
	require.NoError(t, err)
	_, err = store.CompleteRegistrationWithRemoteURL(ctx, principal, project, replayedRequest, replayedReceipt, remoteURL)
	require.NoError(t, err)
	auditCountAfterReplay, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionPlatformMcpRegistrationCreate)
	require.NoError(t, err)
	require.Equal(t, auditCount, auditCountAfterReplay)

	sameKeyReceipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	require.True(t, sameKeyReceipt.Replayed)
	require.Equal(t, completed.ID, sameKeyReceipt.ID)
	require.Equal(t, receiptStatusSucceeded, sameKeyReceipt.Status)
	sameKeyReceipt, err = store.ConvergeRegistration(ctx, principal, project, request, sameKeyReceipt)
	require.NoError(t, err)
	require.Equal(t, completed.ID, sameKeyReceipt.ID)
	require.Equal(t, receiptStatusSucceeded, sameKeyReceipt.Status)

	plugins, err := pluginsrepo.New(conn).ListPlugins(ctx, pluginsrepo.ListPluginsParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID})
	require.NoError(t, err)
	require.Empty(t, plugins)
}

func assertSetupMilestone(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, projectID uuid.UUID, mcpKey string, attemptID uuid.UUID, milestone string) {
	t.Helper()

	count, err := testrepo.New(conn).CountPlatformMCPSetupMilestoneFixture(ctx, testrepo.CountPlatformMCPSetupMilestoneFixtureParams{
		OrganizationID: organizationID,
		ProjectID:      uuid.NullUUID{UUID: projectID, Valid: true},
		McpKey:         mcpKey,
		AttemptID:      uuid.NullUUID{UUID: attemptID, Valid: true},
		Milestone:      milestone,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}

func testOperationBudget() OperationBudget {
	return OperationBudget{Connection: allowOperationLimiter{}, Organization: allowOperationLimiter{}}
}

func registrationRequest(project ResolvedProject, catalogReference, idempotencyKey string) CatalogRegistrationRequest {
	return CatalogRegistrationRequest{
		ProjectSlug:      project.Slug,
		SourceKind:       "catalog",
		CatalogProvider:  "fixture",
		CatalogReference: catalogReference,
		IdempotencyKey:   idempotencyKey,
		InputHash:        catalogRegistrationInputHash(project.Slug, "catalog", "fixture", catalogReference),
	}
}

func connectionIDFromPrincipal(t *testing.T, principal Principal) uuid.UUID {
	t.Helper()

	connectionID, err := uuid.Parse(principal.ConnectionID)
	require.NoError(t, err)
	return connectionID
}

func connectionIDFromPrincipalGeneration(t *testing.T, principal Principal) uuid.UUID {
	t.Helper()

	generation, err := uuid.Parse(principal.Generation)
	require.NoError(t, err)
	return generation
}

func seedRegistrationLifecycle(t *testing.T, ctx context.Context, conn *pgxpool.Pool) (Principal, ResolvedProject) {
	t.Helper()

	organizationID := "org_" + uuid.NewString()
	organizationSlug := "org-" + uuid.NewString()[:8]
	_, err := organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          organizationID,
		Name:        "Platform MCP test organization",
		Slug:        organizationSlug,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	projectRow, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Platform MCP test project",
		Slug:           "project-" + uuid.NewString()[:8],
		OrganizationID: organizationID,
	})
	require.NoError(t, err)
	seedRegistrationEligibleCohort(t, ctx, conn, projectRow.ID)

	oauthClient, err := platformrepo.New(conn).CreatePlatformMCPOAuthClient(ctx, platformrepo.CreatePlatformMCPOAuthClientParams{
		ClientID:              "client-" + uuid.NewString(),
		ClientSecretHash:      pgtype.Text{},
		ClientName:            "Platform MCP test client",
		RedirectUris:          []string{"https://client.example.test/callback"},
		ClientSecretExpiresAt: pgtype.Timestamptz{},
	})
	require.NoError(t, err)

	connectionID := uuid.New()
	generation := uuid.New()
	userID := "user_" + uuid.NewString()
	now := time.Now().UTC()
	_, err = platformrepo.New(conn).CreatePlatformMCPConnection(ctx, platformrepo.CreatePlatformMCPConnectionParams{
		ID:                     connectionID,
		OrganizationID:         organizationID,
		SubjectUrn:             userSubjectURN(userID),
		OauthClientID:          oauthClient.ID,
		ActiveGeneration:       generation,
		AuthorizationExpiresAt: timestamp(now.Add(90 * 24 * time.Hour)),
	})
	require.NoError(t, err)
	_, err = platformrepo.New(conn).CreatePlatformMCPSession(ctx, platformrepo.CreatePlatformMCPSessionParams{
		ID:                   uuid.New(),
		OrganizationID:       organizationID,
		ConnectionID:         connectionID,
		OauthClientID:        oauthClient.ID,
		ConnectionGeneration: generation,
		Jti:                  "jti-" + uuid.NewString(),
		RefreshTokenHash:     "refresh-" + uuid.NewString(),
		ExpiresAt:            timestamp(now.Add(time.Hour)),
		RefreshExpiresAt:     timestamp(now.Add(30 * 24 * time.Hour)),
	})
	require.NoError(t, err)

	principal := Principal{
		UserID:         userID,
		OrganizationID: organizationID,
		ConnectionID:   connectionID.String(),
		Generation:     generation.String(),
	}
	project := ResolvedProject{ID: projectRow.ID, Name: projectRow.Name, Slug: projectRow.Slug}
	return principal, project
}

func TestPlatformMCPInventoryReturnsDashboardManagedRemoteUpstreamURL(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_inventory_remote_url")
	require.NoError(t, err)
	principal, project := seedRegistrationLifecycle(t, ctx, conn)

	inventory := platformrepo.New(conn)
	rows, err := inventory.ListPlatformMCPInventory(ctx, platformrepo.ListPlatformMCPInventoryParams{
		OrganizationID:          principal.OrganizationID,
		ConnectionID:            uuid.NullUUID{UUID: connectionIDFromPrincipal(t, principal), Valid: true},
		ConnectionGeneration:    uuid.NullUUID{UUID: connectionIDFromPrincipalGeneration(t, principal), Valid: true},
		SkipAuthorizationFilter: true,
		UserID:                  pgtype.Text{},
		ActingSurface:           pgtype.Text{},
		ProjectID:               uuid.NullUUID{UUID: project.ID, Valid: true},
		AfterMcpID:              uuid.NullUUID{},
		QueryText:               "Registration cohort server",
		ReadinessState:          pgtype.Text{},
		LimitValue:              10,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "https://cohort.example.test/mcp", rows[0].UpstreamUrl)

	detail, err := inventory.GetPlatformMCPInventoryItem(ctx, platformrepo.GetPlatformMCPInventoryItemParams{
		OrganizationID:       principal.OrganizationID,
		ConnectionID:         uuid.NullUUID{UUID: connectionIDFromPrincipal(t, principal), Valid: true},
		ConnectionGeneration: uuid.NullUUID{UUID: connectionIDFromPrincipalGeneration(t, principal), Valid: true},
		UserID:               pgtype.Text{},
		ActingSurface:        pgtype.Text{},
		McpServerID:          rows[0].McpServerID,
		ProjectID:            project.ID,
	})
	require.NoError(t, err)
	require.Equal(t, rows[0].UpstreamUrl, detail.UpstreamUrl)
}

func seedRegistrationEligibleCohort(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID) {
	t.Helper()

	issuer, err := usersessionsrepo.New(conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          projectID,
		Slug:               "cohort-issuer-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
	})
	require.NoError(t, err)
	remote, err := remotemcprepo.New(conn).CreateServer(ctx, remotemcprepo.CreateServerParams{
		ID:            uuid.New(),
		ProjectID:     projectID,
		TransportType: "streamable-http",
		Url:           "https://cohort.example.test/mcp",
	})
	require.NoError(t, err)
	server, err := mcpserversrepo.New(conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                  uuid.New(),
		ProjectID:           projectID,
		Name:                conv.ToPGText("Registration cohort server"),
		Slug:                conv.ToPGText("cohort-server-" + uuid.NewString()[:8]),
		UserSessionIssuerID: uuid.NullUUID{UUID: issuer.ID, Valid: true},
		RemoteMcpServerID:   uuid.NullUUID{UUID: remote.ID, Valid: true},
		Visibility:          "private",
	})
	require.NoError(t, err)
	_, err = mcpendpointsrepo.New(conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:   projectID,
		McpServerID: uuid.NullUUID{UUID: server.ID, Valid: true},
		Slug:        "cohort-endpoint-" + uuid.NewString()[:8],
	})
	require.NoError(t, err)
}

// The project assistant holds no OAuth connection. Its writes must still land,
// attributed to the real user and its acting surface, and must still replay
// idempotently — the property that breaks first if a read path joins through
// the connection it does not have.
// The assistant issues a handoff with no connection and the dashboard, which
// authenticates under its own session, redeems it. This is the whole point of
// the connection-less surfaces: neither step can key on a connection.
func TestRiskMutationReceiptReplayConflictAndRollback(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_risk_mutation_receipt")
	require.NoError(t, err)
	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store := NewRiskMutationReceiptStore(conn)
	request := RiskMutationReceiptRequest{Operation: operationCreateRiskPolicy, IdempotencyKey: "risk-create-key", Input: map[string]any{"name": "normalized", "enabled": true}}
	calls := 0

	result := CreateRiskPolicyReceiptResult{Project: RiskMutationReceiptProject{ID: project.ID.String(), Slug: project.Slug}, Policy: RiskPolicyReceiptSummary{ID: "11111111-1111-4111-8111-111111111111", PolicyType: "standard", Enabled: true, Action: "flag"}, Version: "opaque", MatchedExisting: false, ResultCategory: "created"}
	first, err := store.Execute(ctx, principal, project, request, noReceiptCharge, func(_ context.Context, _ pgx.Tx) (RiskMutationReceiptResult, error) {
		calls++
		return result, nil
	})
	require.NoError(t, err)
	require.False(t, first.Replayed)
	expectedPayload, err := json.Marshal(result)
	require.NoError(t, err)
	require.JSONEq(t, string(expectedPayload), string(first.ResultPayload))

	replayed, err := store.Execute(ctx, principal, project, request, noReceiptCharge, func(context.Context, pgx.Tx) (RiskMutationReceiptResult, error) {
		calls++
		return nil, errors.New("replay must not execute callback")
	})
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, first.ID, replayed.ID)
	require.Equal(t, 1, calls)

	changed := request
	changed.Input = map[string]any{"name": "different", "enabled": true}
	_, err = store.Execute(ctx, principal, project, changed, noReceiptCharge, func(context.Context, pgx.Tx) (RiskMutationReceiptResult, error) { return nil, nil })
	require.ErrorIs(t, err, ErrRiskMutationConflict)

	failed := RiskMutationReceiptRequest{Operation: operationCreateRiskExclusion, IdempotencyKey: "rollback-key", Input: map[string]any{"match_type": "source", "match_value": "gitleaks"}}
	_, err = store.Execute(ctx, principal, project, failed, noReceiptCharge, func(ctx context.Context, tx pgx.Tx) (RiskMutationReceiptResult, error) {
		if _, err := projectsrepo.New(tx).UploadProjectLogo(ctx, projectsrepo.UploadProjectLogoParams{LogoAssetID: uuid.NullUUID{UUID: uuid.New(), Valid: true}, ProjectID: project.ID}); err != nil {
			return nil, fmt.Errorf("set rollback sentinel project logo: %w", err)
		}
		// The callback represents domain + audit work in the shared transaction;
		// this injected audit failure must roll back the domain row and receipt.
		return nil, errors.New("injected audit failure")
	})
	require.ErrorContains(t, err, "injected audit failure")
	_, err = platformrepo.New(conn).GetPlatformMCPOperationReceipt(ctx, platformrepo.GetPlatformMCPOperationReceiptParams{OrganizationID: principal.OrganizationID, UserID: conv.ToPGText(principal.UserID), SubjectUrn: userSubjectURN(principal.UserID), ProjectID: project.ID, Operation: failed.Operation, IdempotencyKey: failed.IdempotencyKey})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	rolledBack, err := projectsrepo.New(conn).GetProjectByIDAndOrganizationID(ctx, projectsrepo.GetProjectByIDAndOrganizationIDParams{ID: project.ID, OrganizationID: principal.OrganizationID})
	require.NoError(t, err)
	require.False(t, rolledBack.LogoAssetID.Valid)
}

func TestSetupHandoffRoundTripsWithoutAConnection(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_handoff_no_connection")
	require.NoError(t, err)

	connected, project := seedRegistrationLifecycle(t, ctx, conn)
	assistant := Principal{
		UserID:         connected.UserID,
		OrganizationID: connected.OrganizationID,
		ConnectionID:   "",
		Generation:     "",
		ClientID:       "gram-project-assistant",
		Surface:        SurfaceProjectAssistant,
	}
	require.False(t, assistant.HasConnection())

	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)

	request := registrationRequest(project, "assistant-handoff", "assistant-handoff-key")
	receipt, err := store.BeginReceipt(ctx, assistant, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, assistant, project, request, receipt)
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, assistant, project, request, receipt, "https://reviewed.example.test/assistant-handoff")
	require.NoError(t, err)
	require.True(t, receipt.RegistrationID.Valid)

	binding := SetupHandoffBinding{
		ProjectID:        project.ID,
		RegistrationID:   receipt.RegistrationID.UUID,
		ProviderKey:      request.CatalogProvider,
		CatalogReference: request.CatalogReference,
		Intent:           "dashboard_source_settings",
	}
	issued, err := store.IssueSetupHandoff(ctx, assistant, binding, time.Now().UTC())
	require.NoError(t, err, "a connection-less surface must be able to issue a handoff")

	// The dashboard finds it by user, with no connection on the row to match.
	start, err := platformrepo.New(conn).GetPlatformMCPSetupHandoffForDashboardStart(ctx, platformrepo.GetPlatformMCPSetupHandoffForDashboardStartParams{
		HandoffHash:    setupHandoffHash(issued.Value),
		OrganizationID: assistant.OrganizationID,
		UserID:         conv.ToPGText(assistant.UserID),
		SubjectUrn:     userSubjectURN(assistant.UserID),
	})
	require.NoError(t, err, "the dashboard must find a connection-less handoff")
	require.False(t, start.ConnectionID.Valid)

	dashboard := Principal{
		UserID:         assistant.UserID,
		OrganizationID: assistant.OrganizationID,
		ConnectionID:   "",
		Generation:     "",
		ClientID:       "",
		Surface:        SurfaceDashboard,
	}
	consumed, err := store.ConsumeSetupHandoff(ctx, dashboard, binding, issued.Value)
	require.NoError(t, err, "the dashboard must be able to redeem a connection-less handoff")
	require.Equal(t, issued.ID, consumed.ID)

	_, err = store.ConsumeSetupHandoff(ctx, dashboard, binding, issued.Value)
	require.Error(t, err, "a redeemed handoff must not be redeemable twice")
}

// A connection-less surface records catalogue evidence against its user, and
// repeat searches must not append a row per search.
func TestCatalogExploredEvidenceIsIdempotentWithoutAConnection(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_catalog_evidence_no_connection")
	require.NoError(t, err)

	connected, _ := seedRegistrationLifecycle(t, ctx, conn)
	assistant := Principal{
		UserID:         connected.UserID,
		OrganizationID: connected.OrganizationID,
		ConnectionID:   "",
		Generation:     "",
		ClientID:       "gram-project-assistant",
		Surface:        SurfaceProjectAssistant,
	}

	onboarding := &OnboardingService{db: conn}
	require.NoError(t, onboarding.RecordCatalogExplored(ctx, assistant))
	require.NoError(t, onboarding.RecordCatalogExplored(ctx, assistant), "a repeat search must stay idempotent")
}

func TestAssistantReadinessIsAttributedAndReadWithoutAConnection(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_assistant_readiness")
	require.NoError(t, err)

	connected, project := seedRegistrationLifecycle(t, ctx, conn)
	assistant := Principal{
		UserID:         connected.UserID,
		OrganizationID: connected.OrganizationID,
		ClientID:       AssistantClientID,
		Surface:        SurfaceProjectAssistant,
	}
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)

	request := registrationRequest(project, "assistant-readiness", "assistant-readiness-key")
	receipt, err := store.BeginReceipt(ctx, assistant, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, assistant, project, request, receipt)
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, assistant, project, request, receipt, "https://reviewed.example.test/assistant-readiness")
	require.NoError(t, err)
	require.True(t, receipt.RegistrationID.Valid)

	checkedAt := time.Now().UTC()
	stored, err := store.RecordReadiness(ctx, assistant, ReadinessBinding{
		ProjectID:                        project.ID,
		RegistrationID:                   receipt.RegistrationID.UUID,
		ProviderAuthorizationFingerprint: "assistant-readiness",
	}, ReadinessReady, "fixture", checkedAt, checkedAt.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, stored.ConnectionID)

	readiness, found, err := store.GetProviderReadiness(ctx, assistant, project.ID, receipt.RegistrationID.UUID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, stored.ID, readiness.ID)

	refreshed, err := store.RecordReadiness(ctx, assistant, ReadinessBinding{
		ProjectID:                        project.ID,
		RegistrationID:                   receipt.RegistrationID.UUID,
		ProviderAuthorizationFingerprint: "assistant-readiness",
	}, ReadinessReady, "fixture-refreshed", checkedAt.Add(time.Minute), checkedAt.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, stored.ID, refreshed.ID, "the same assistant readiness binding refreshes in place")

	readiness, found, err = store.GetProviderReadiness(ctx, assistant, project.ID, receipt.RegistrationID.UUID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, refreshed.ID, readiness.ID, "the refreshed row remains readable through the assistant actor binding")

	otherSurface := assistant
	otherSurface.Surface = SurfaceDashboard
	_, err = store.RecordReadiness(ctx, otherSurface, ReadinessBinding{
		ProjectID:                        project.ID,
		RegistrationID:                   receipt.RegistrationID.UUID,
		ProviderAuthorizationFingerprint: "assistant-readiness",
	}, ReadinessReady, "fixture", checkedAt, checkedAt.Add(time.Hour))
	require.ErrorIs(t, err, ErrReadinessInvalid, "only the project assistant may write readiness without a connection")

	_, found, err = store.GetProviderReadiness(ctx, otherSurface, project.ID, receipt.RegistrationID.UUID)
	require.NoError(t, err)
	require.False(t, found, "connectionless readiness must not cross acting surfaces")
}

func TestRegistrationStoreWritesWithoutAConnection(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_no_connection")
	require.NoError(t, err)

	connected, project := seedRegistrationLifecycle(t, ctx, conn)
	assistant := Principal{
		UserID:         connected.UserID,
		OrganizationID: connected.OrganizationID,
		ConnectionID:   "",
		Generation:     "",
		ClientID:       "gram-project-assistant",
		Surface:        SurfaceProjectAssistant,
	}
	require.False(t, assistant.HasConnection())

	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)

	request := registrationRequest(project, "assistant-registered", "assistant-key")
	receipt, err := store.BeginReceipt(ctx, assistant, project, request, time.Now().UTC())
	require.NoError(t, err, "an assistant write must not require an OAuth connection")
	require.False(t, receipt.ConnectionID.Valid, "no connection applies, which is not the same as a zero uuid")

	receipt, err = store.ConvergeRegistration(ctx, assistant, project, request, receipt)
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, assistant, project, request, receipt, "https://reviewed.example.test/assistant")
	require.NoError(t, err)
	require.True(t, receipt.RegistrationID.Valid)

	stored, err := platformrepo.New(conn).GetPlatformMCPOperationReceipt(ctx, platformrepo.GetPlatformMCPOperationReceiptParams{
		OrganizationID: assistant.OrganizationID,
		UserID:         conv.ToPGText(assistant.UserID),
		SubjectUrn:     userSubjectURN(assistant.UserID),
		ProjectID:      project.ID,
		Operation:      operationRegisterCatalogMCP,
		IdempotencyKey: request.IdempotencyKey,
	})
	require.NoError(t, err, "a connection-less receipt must still be readable, or its idempotency key is poisoned")
	require.False(t, stored.ConnectionID.Valid)
	require.Equal(t, assistant.UserID, stored.UserID.String)
	require.Equal(t, string(SurfaceProjectAssistant), stored.ActingSurface.String)

	replay, err := store.BeginReceipt(ctx, assistant, project, request, time.Now().UTC())
	require.NoError(t, err, "replaying the same key must return the original receipt, not a unique violation")
	require.True(t, replay.Replayed)
	require.Equal(t, receipt.ID, replay.ID)
}

func TestFindReceiptIsExistingOnlyAndUserScoped(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_find_receipt")
	require.NoError(t, err)
	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := registrationRequest(project, "reviewed", "find-only-key")
	now := time.Now().UTC()
	_, found, err := store.FindReceipt(ctx, principal, project, request, now)
	require.NoError(t, err)
	require.False(t, found)
	receipt, err := store.BeginReceipt(ctx, principal, project, request, now)
	require.NoError(t, err)
	require.False(t, receipt.Replayed)
	existing, found, err := store.FindReceipt(ctx, principal, project, request, now)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, receipt.ID, existing.ID)
	require.True(t, existing.Replayed)
	other := principal
	other.UserID = "other-user"
	_, found, err = store.FindReceipt(ctx, other, project, request, now)
	require.NoError(t, err)
	require.False(t, found)
	changed := registrationRequest(project, "different", request.IdempotencyKey)
	_, _, err = store.FindReceipt(ctx, principal, project, changed, now)
	require.ErrorIs(t, err, ErrRegistrationConflict)
	_, found, err = store.FindReceipt(ctx, principal, project, request, now.Add(25*time.Hour))
	require.NoError(t, err)
	require.False(t, found)
	// Expiry discovery must leave the row intact; only BeginReceipt can reclaim it.
	existing, found, err = store.FindReceipt(ctx, principal, project, request, now)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, receipt.ID, existing.ID)
}

// TestRegistrationStoreRecordsTypedAuthClientsForConfiguredHeaders proves the
// catalog registration models the credential headers it writes: the server it
// creates offers a typed auth client derived from them, without waiting for
// the offline backfill.
func TestRegistrationStoreRecordsTypedAuthClientsForConfiguredHeaders(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_typed")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := CatalogRegistrationRequest{
		ProjectSlug:      project.Slug,
		SourceKind:       "catalog",
		CatalogProvider:  "fixture",
		CatalogReference: "typed-reference",
		IdempotencyKey:   "registration-typed-key",
		InputHash:        catalogRegistrationInputHash(project.Slug, "catalog", "fixture", "typed-reference"),
	}

	receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
	require.NoError(t, err)

	_, err = store.CompleteRegistration(ctx, principal, project, request, receipt, resolvedCatalogConfiguration{
		remoteURL:   "https://typed.example.test/mcp",
		displayName: "Typed MCP",
		headers: []resolvedCatalogHeader{{
			name:     "Authorization",
			required: true,
			secret:   true,
		}},
	})
	require.NoError(t, err)

	registration, err := platformrepo.New(conn).GetActivePlatformMCPCatalogRegistration(ctx, platformrepo.GetActivePlatformMCPCatalogRegistrationParams{
		OrganizationID:   principal.OrganizationID,
		ProjectID:        project.ID,
		SourceKind:       request.SourceKind,
		CatalogProvider:  request.CatalogProvider,
		CatalogReference: request.CatalogReference,
	})
	require.NoError(t, err)
	require.True(t, registration.McpServerID.Valid)

	offered, err := authclientbackfill.New(conn).ListServerAuthClientsFixture(ctx, registration.McpServerID.UUID)
	require.NoError(t, err)
	require.NotEmpty(t, offered,
		"the configured credential header is offered through a typed auth client")
}

func TestRegistrationSkipsSlugOwnedByLongerOrgPrefix(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_longer_org_prefix")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	orgSlug := projectOrganizationSlug(ctx, conn, principal.OrganizationID)

	for _, suffix := range []string{"-corp", "-platform"} {
		otherOrgID := "org_other_" + uuid.NewString()[:8]
		_, err := organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
			ID:          otherOrgID,
			Name:        "Other Org",
			Slug:        orgSlug + suffix,
			WorkosID:    pgtype.Text{String: otherOrgID, Valid: true},
			Whitelisted: pgtype.Bool{Bool: true, Valid: true},
		})
		require.NoError(t, err)
	}

	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	remoteURL := "https://corp-linear.example.test/mcp"
	request := CatalogRegistrationRequest{
		ProjectSlug:      project.Slug,
		SourceKind:       directRemoteSourceKind,
		CatalogProvider:  directRemoteProviderKey,
		CatalogReference: remoteURL,
		IdempotencyKey:   "registration-longer-prefix-key",
		InputHash:        catalogRegistrationInputHash(project.Slug, directRemoteSourceKind, directRemoteProviderKey, remoteURL),
	}

	receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
	require.NoError(t, err)

	_, err = store.CompleteRegistration(ctx, principal, project, request, receipt, resolvedCatalogConfiguration{
		remoteURL:   remoteURL,
		displayName: "Corp Linear",
	})
	require.NoError(t, err)

	registration, err := platformrepo.New(conn).GetActivePlatformMCPCatalogRegistration(ctx, platformrepo.GetActivePlatformMCPCatalogRegistrationParams{
		OrganizationID:   principal.OrganizationID,
		ProjectID:        project.ID,
		SourceKind:       request.SourceKind,
		CatalogProvider:  request.CatalogProvider,
		CatalogReference: request.CatalogReference,
	})
	require.NoError(t, err)
	require.True(t, registration.McpEndpointID.Valid)

	endpoint, err := mcpendpointsrepo.New(conn).GetMCPEndpointByID(ctx, mcpendpointsrepo.GetMCPEndpointByIDParams{
		ID:        registration.McpEndpointID.UUID,
		ProjectID: project.ID,
	})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(endpoint.Slug, orgSlug+"-"))
	require.False(t, strings.HasPrefix(endpoint.Slug, orgSlug+"-corp-"), "readable slug under another org prefix must be skipped")
	require.False(t, strings.HasPrefix(endpoint.Slug, orgSlug+"-platform-"), "fallback slug under another org prefix must fall back to a single-segment suffix")
}

func TestRegistrationFallbackFitsLongOrganizationSlugWithinLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_long_org_slug")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	longOrgSlug := strings.Repeat("a", 112)
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          principal.OrganizationID,
		Name:        "Long Slug Org",
		Slug:        longOrgSlug,
		WorkosID:    pgtype.Text{String: principal.OrganizationID, Valid: true},
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)

	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := CatalogRegistrationRequest{
		ProjectSlug:      project.Slug,
		SourceKind:       "catalog",
		CatalogProvider:  "fixture",
		CatalogReference: "long-slug-reference",
		IdempotencyKey:   "registration-long-slug-key",
		InputHash:        catalogRegistrationInputHash(project.Slug, "catalog", "fixture", "long-slug-reference"),
	}

	receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
	require.NoError(t, err)

	_, err = store.CompleteRegistration(ctx, principal, project, request, receipt, resolvedCatalogConfiguration{
		remoteURL:   "https://long-slug.example.test/mcp",
		displayName: "Long Slug MCP",
	})
	require.NoError(t, err)

	registration, err := platformrepo.New(conn).GetActivePlatformMCPCatalogRegistration(ctx, platformrepo.GetActivePlatformMCPCatalogRegistrationParams{
		OrganizationID:   principal.OrganizationID,
		ProjectID:        project.ID,
		SourceKind:       request.SourceKind,
		CatalogProvider:  request.CatalogProvider,
		CatalogReference: request.CatalogReference,
	})
	require.NoError(t, err)
	require.True(t, registration.McpEndpointID.Valid)

	endpoint, err := mcpendpointsrepo.New(conn).GetMCPEndpointByID(ctx, mcpendpointsrepo.GetMCPEndpointByIDParams{
		ID:        registration.McpEndpointID.UUID,
		ProjectID: project.ID,
	})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(endpoint.Slug, longOrgSlug+"-"))
	require.Greater(t, utf8.RuneCountInString(endpoint.Slug), len(longOrgSlug)+1)
	require.LessOrEqual(t, utf8.RuneCountInString(endpoint.Slug), maxMCPEndpointSlugLength)
}

func TestClaimFallbackRegistrationEndpointSlugSingleCharFindsZero(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration_single_char_fallback")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	orgSlug := strings.Repeat("a", 126)
	_, err = organizationsrepo.New(conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID:          principal.OrganizationID,
		Name:        "Max Prefix Org",
		Slug:        orgSlug,
		WorkosID:    pgtype.Text{String: principal.OrganizationID, Valid: true},
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)

	remoteID, err := uuid.NewV7()
	require.NoError(t, err)
	remote, err := remotemcprepo.New(conn).CreateServer(ctx, remotemcprepo.CreateServerParams{
		ID:            remoteID,
		ProjectID:     project.ID,
		Name:          optionalText("Occupier Source"),
		Slug:          optionalText("occupier-source"),
		TransportType: "streamable-http",
		Url:           "https://occupier.example.test/mcp",
	})
	require.NoError(t, err)

	serverID, err := uuid.NewV7()
	require.NoError(t, err)
	_, err = mcpserversrepo.New(conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                serverID,
		ProjectID:         project.ID,
		Name:              optionalText("Occupier"),
		Slug:              optionalText("occupier"),
		RemoteMcpServerID: uuid.NullUUID{UUID: remote.ID, Valid: true},
		Visibility:        "private",
	})
	require.NoError(t, err)

	for _, ch := range "123456789abcdefghijklmnopqrstuvwxyz" {
		_, err = mcpendpointsrepo.New(conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
			ProjectID:   project.ID,
			McpServerID: uuid.NullUUID{UUID: serverID, Valid: true},
			Slug:        orgSlug + "-" + string(ch),
		})
		require.NoError(t, err)
	}

	tx := testenv.BeginTx(t, ctx, conn)
	slug, err := claimFallbackRegistrationEndpointSlug(ctx, tx, principal.OrganizationID, orgSlug, "a123456789abcdef")
	require.NoError(t, err)
	require.Equal(t, orgSlug+"-0", slug)
	require.NoError(t, tx.Rollback(ctx))
}

// Consolidating a setup issuer into another clears the record's claim to its
// issuer. The record still owns its server, so renaming it, and replaying a
// rename, keep working.
func TestLifecycleMetadataRenamesAfterIssuerConsolidation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_registration")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := CatalogRegistrationRequest{
		ProjectSlug:      project.Slug,
		SourceKind:       "catalog",
		CatalogProvider:  "fixture",
		CatalogReference: "reviewed-reference",
		IdempotencyKey:   "registration-key",
		InputHash:        catalogRegistrationInputHash(project.Slug, "catalog", "fixture", "reviewed-reference"),
	}
	receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
	require.NoError(t, err)
	_, err = store.CompleteRegistration(ctx, principal, project, request, receipt, resolvedCatalogConfiguration{remoteURL: "https://reviewed.example.test/mcp", displayName: "Reviewed MCP"})
	require.NoError(t, err)

	platform := platformrepo.New(conn)
	registration, err := platform.GetActivePlatformMCPCatalogRegistration(ctx, platformrepo.GetActivePlatformMCPCatalogRegistrationParams{
		OrganizationID: principal.OrganizationID, ProjectID: project.ID,
		SourceKind: request.SourceKind, CatalogProvider: request.CatalogProvider, CatalogReference: request.CatalogReference,
	})
	require.NoError(t, err)
	// What consolidation leaves: the record follows its server to an issuer
	// that setup did not create.
	_, err = platform.UpdatePlatformMCPCatalogRegistrationComponents(ctx, platformrepo.UpdatePlatformMCPCatalogRegistrationComponentsParams{
		Status:                 registration.Status,
		RemoteMcpServerID:      registration.RemoteMcpServerID,
		RemoteMcpServerOwned:   registration.RemoteMcpServerOwned,
		UserSessionIssuerID:    registration.UserSessionIssuerID,
		UserSessionIssuerOwned: false,
		McpServerID:            registration.McpServerID,
		McpServerOwned:         registration.McpServerOwned,
		McpEndpointID:          registration.McpEndpointID,
		McpEndpointOwned:       registration.McpEndpointOwned,
		ID:                     registration.ID,
		OrganizationID:         principal.OrganizationID,
		ProjectID:              project.ID,
	})
	require.NoError(t, err)

	metadata, err := NewLifecycleMetadataService(conn, func(ctx context.Context, tx pgx.Tx, existing mcpserversrepo.McpServer, update LifecycleMetadataUpdate) (mcpserversrepo.McpServer, error) {
		existing.Name = conv.ToPGText(update.Name)
		return existing, nil
	}, "lifecycle-metadata-test-key")
	require.NoError(t, err)
	server, err := mcpserversrepo.New(conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: registration.McpServerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	input := UpdateMCPMetadataInput{
		ProjectSlug:     project.Slug,
		RegistrationID:  registration.ID.String(),
		MCPID:           registration.McpServerID.UUID.String(),
		Name:            "Renamed MCP",
		ExpectedVersion: metadata.version(server),
		IdempotencyKey:  "rename-key",
	}

	renamed, err := metadata.Update(ctx, principal, input)
	require.NoError(t, err)
	require.Equal(t, "Renamed MCP", renamed.Name)

	replayed, err := metadata.Update(ctx, principal, input)
	require.NoError(t, err)
	require.True(t, replayed.Receipt.Replayed)
}
