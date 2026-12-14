package admin

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/conv"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	healthrepo "github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// problemsFixture is an admin service reading connection problems from a test ClickHouse.
type problemsFixture struct {
	t   *testing.T
	svc *Service
	at  time.Time
}

func newProblemsFixture(t *testing.T) *problemsFixture {
	t.Helper()
	_, svc, _ := newTestAdminService(t)
	ch, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	svc.SetConnectionProblems(problemalerts.NewReader(svc.logger, ch, svc.db, mcpconnectionattemptstest.LogsOn), nil)
	return &problemsFixture{t: t, svc: svc, at: time.Now().UTC()}
}

// project seeds an organization of the tier with logs on, a project and a live MCP server, each named after name.
func (f *problemsFixture) project(name, tier string) (string, uuid.UUID, uuid.UUID) {
	f.t.Helper()
	org := "org_" + name + "_" + uuid.NewString()[:8]
	seedOrg(f.t, f.t.Context(), f.svc.db, orgFixture{id: org, name: name + " Inc", slug: org, accountType: tier})
	project := seedProject(f.t, f.t.Context(), f.svc.db, org, name+"-project")
	toolset := seedToolset(f.t, f.t.Context(), f.svc.db, org, project, name+"-tools", false)
	server := seedMCPServer(f.t, f.t.Context(), f.svc.db, project, toolset, name+"-server")
	require.NoError(f.t, healthrepo.New(f.svc.db).TurnLogsOnFixture(f.t.Context(), healthrepo.TurnLogsOnFixtureParams{OrganizationID: org, CreatedAt: pgtype.Timestamptz{Time: f.at.Add(-48 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}}))
	return org, project, server
}

// fail writes a rejected saved key for a new person on the server, at.
func (f *problemsFixture) fail(org string, project, server uuid.UUID, at time.Time) {
	f.t.Helper()
	p := urn.NewUserSubject("user-" + uuid.NewString())
	scope := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
	row, err := mcpconnectionattempts.RowAt(mcpconnectionattempts.AttemptAt(uuid.New(), at, scope), mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, true, at, mcpconnectionattempts.Subject(&p))
	require.NoError(f.t, err)
	ch, err := infra.NewClickhouseClient(f.t)
	require.NoError(f.t, err)
	require.NoError(f.t, mcpconnectionattempts.AppendRows(f.t.Context(), ch, []mcpconnectionattempts.Row{row}))
}

// shownText is every value the list returns, for checks of what it must not name.
func shownText(list *gen.AdminEnterpriseConnectionProblems) string {
	out := fmt.Sprintf("%+v", *list)
	for _, p := range list.Problems {
		out += fmt.Sprintf("%+v %+v", *p, p.Server)
	}
	return out
}

func TestListEnterpriseConnectionProblems_ListsEnterpriseOnlyWithNamesAndNoPeople(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	org, project, server := f.project("enterprise", "enterprise")
	freeOrg, freeProject, freeServer := f.project("free", "free")
	for _, p := range []struct {
		org             string
		project, server uuid.UUID
	}{{org, project, server}, {freeOrg, freeProject, freeServer}} {
		f.fail(p.org, p.project, p.server, f.at.Add(-2*time.Hour))
		f.fail(p.org, p.project, p.server, f.at.Add(-time.Hour))
	}

	got, err := f.svc.ListEnterpriseConnectionProblems(asStaff(f.t.Context()), &gen.ListEnterpriseConnectionProblemsPayload{AdminSessionToken: nil})
	require.NoError(t, err)
	require.False(t, got.CutShort)
	require.Equal(t, int64(1), got.ProjectsRead, "only the enterprise project is read")
	require.Len(t, got.Problems, 1)
	p := got.Problems[0]
	require.Equal(t, org, p.OrganizationID)
	require.Equal(t, "enterprise Inc", p.OrganizationName)
	require.Equal(t, project.String(), p.ProjectID)
	require.Equal(t, "enterprise-project", p.ProjectName)
	require.NotNil(t, p.Server)
	require.Equal(t, server.String(), p.Server.ID)
	require.Equal(t, "enterprise-server", p.Server.Name)
	require.Equal(t, "2 people can't connect to enterprise-server", p.Headline)
	require.True(t, p.SinceAtLeast, "nothing read shows the server working before the failures")
	require.Equal(t, "admin", p.WhoFixes)
	require.Equal(t, int64(2), p.PeopleCount)
	require.NotEqual(t, problemalerts.OnePersonKey, p.Key)

	shown := shownText(got)
	require.NotContains(t, shown, "user-", "no person is named")
	require.NotContains(t, shown, freeOrg)
}

func TestListEnterpriseConnectionProblems_NamesNoOneInAOnePersonProblem(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	org, project, server := f.project("solo", "enterprise")
	p := urn.NewUserSubject("user-" + uuid.NewString())
	ch, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	for _, at := range []time.Time{f.at.Add(-30 * time.Hour), f.at.Add(-time.Hour)} {
		scope := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
		row, err := mcpconnectionattempts.RowAt(mcpconnectionattempts.AttemptAt(uuid.New(), at, scope), mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, true, at, mcpconnectionattempts.Subject(&p))
		require.NoError(t, err)
		require.NoError(t, mcpconnectionattempts.AppendRows(f.t.Context(), ch, []mcpconnectionattempts.Row{row}))
	}

	got, err := f.svc.ListEnterpriseConnectionProblems(asStaff(f.t.Context()), &gen.ListEnterpriseConnectionProblemsPayload{AdminSessionToken: nil})
	require.NoError(t, err)
	require.Len(t, got.Problems, 1)
	require.Equal(t, problemalerts.OnePersonKey, got.Problems[0].Key)
	require.Equal(t, "One person can't connect to solo-server", got.Problems[0].Headline)
	require.NotContains(t, shownText(got), p.String())
}

// Projects not read within the budget are counted, and the list says it was cut short rather than failing.
func TestListEnterpriseConnectionProblems_ReturnsWhatItReadWhenOutOfTime(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	org, project, server := f.project("late", "enterprise")
	f.fail(org, project, server, f.at.Add(-2*time.Hour))
	f.fail(org, project, server, f.at.Add(-time.Hour))
	f.svc.connectionProblems.budget = 0

	got, err := f.svc.ListEnterpriseConnectionProblems(asStaff(f.t.Context()), &gen.ListEnterpriseConnectionProblemsPayload{AdminSessionToken: nil})
	require.NoError(t, err)
	require.True(t, got.CutShort)
	require.Equal(t, int64(1), got.ProjectsNotRead)
	require.Zero(t, got.ProjectsRead)
	require.Empty(t, got.Problems)
}

func TestListEnterpriseConnectionProblems_EmptyWhenNothingFails(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	f.project("quiet", "enterprise")

	got, err := f.svc.ListEnterpriseConnectionProblems(asStaff(f.t.Context()), &gen.ListEnterpriseConnectionProblemsPayload{AdminSessionToken: nil})
	require.NoError(t, err)
	require.Empty(t, got.Problems)
	require.False(t, got.CutShort)
}

func TestListEnterpriseConnectionProblems_RequiresStaff(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)

	_, err := f.svc.ListEnterpriseConnectionProblems(f.t.Context(), &gen.ListEnterpriseConnectionProblemsPayload{AdminSessionToken: nil})
	requireOopsCode(t, err, oops.CodeUnauthorized)

	_, err = (&Service{}).ListEnterpriseConnectionProblems(asStaff(f.t.Context()), &gen.ListEnterpriseConnectionProblemsPayload{AdminSessionToken: nil})
	requireOopsCode(t, err, oops.CodeUnavailable)
}

func TestListEnterpriseConnectionProblemsRoute_RefusesNonStaff(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	staffSession := makeAdminFeatureSession(t, f.t.Context(), f.svc, "operator@example.com")
	mux := goahttp.NewMuxer()
	Attach(mux, f.svc)
	handler := SessionMiddleware(mux)

	nonStaff := newTestSessionService(t, newTestOIDCClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sub":"sub-admin","email":"person@external.test","email_verified":true,"hd":"external.test"}`))
	}))
	nonStaffSession := makeAdminFeatureSession(t, f.t.Context(), nonStaff, "person@external.test")
	nonStaffMux := goahttp.NewMuxer()
	Attach(nonStaffMux, nonStaff)
	nonStaffHandler := SessionMiddleware(nonStaffMux)

	const path = "/admin/connectionProblems.listEnterprise"
	for name, tc := range map[string]struct {
		handler http.Handler
		cookie  string
		value   string
	}{
		"no cookie":        {handler: handler, cookie: "", value: ""},
		"customer session": {handler: handler, cookie: constants.SessionCookie, value: staffSession},
		"unknown session":  {handler: handler, cookie: constants.AdminSessionCookie, value: "invalid"},
		"non-staff":        {handler: nonStaffHandler, cookie: constants.AdminSessionCookie, value: nonStaffSession},
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer customer-key")
		if tc.cookie != "" {
			req.AddCookie(&http.Cookie{Name: tc.cookie, Value: tc.value})
		}
		rec := httptest.NewRecorder()
		tc.handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code, name)
	}

	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: staffSession})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

// problemOn is a problem of the part on the servers, one episode on each.
func problemOn(part mcpconnectionattempts.Part, servers ...uuid.UUID) problems.Problem {
	p := problems.Problem{ID: "problem-" + uuid.NewString()[:8], Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: servers[0].String()}, Part: part, WhoFixes: mcpconnectionattempts.WhoProvider, People: 2}
	for _, server := range servers {
		p.Episodes = append(p.Episodes, mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{ServerKind: "mcp", ServerID: server.String()}})
	}
	return p
}

func TestEnterpriseProblems_LinksOnlyAGlobalSignInProviderEveryServerShares(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	org, project, globalServer := f.project("signin", "enterprise")
	toolset := seedToolset(t, t.Context(), f.svc.db, org, project, "signin-tools-2", false)
	tenantServer := seedMCPServer(t, t.Context(), f.svc.db, project, toolset, "signin-server-2")

	queries := repo.New(f.svc.db)
	global, err := queries.AdminInsertSignInProviderFixture(t.Context(), repo.AdminInsertSignInProviderFixtureParams{Slug: "example-" + uuid.NewString()[:8], Issuer: "https://login.example.com", ProjectID: uuid.NullUUID{}})
	require.NoError(t, err)
	tenant, err := queries.AdminInsertSignInProviderFixture(t.Context(), repo.AdminInsertSignInProviderFixtureParams{Slug: "tenant", Issuer: "https://tenant.example.com", ProjectID: uuid.NullUUID{UUID: project, Valid: true}})
	require.NoError(t, err)
	for server, issuer := range map[uuid.UUID]uuid.UUID{globalServer: global, tenantServer: tenant} {
		require.NoError(t, queries.AdminSetServerSignInProviderFixture(t.Context(), repo.AdminSetServerSignInProviderFixtureParams{RemoteSessionIssuerID: uuid.NullUUID{UUID: issuer, Valid: true}, ID: server}))
	}

	listed, err := enterpriseProblems(t.Context(), f.svc.logger, f.svc.db, problemalerts.Project{OrganizationID: org, ProjectID: project, AccountType: "enterprise", Grouped: problems.Grouped{Problems: nil}, Problems: []problems.Problem{
		problemOn(mcpconnectionattempts.PartServiceSignIn, globalServer),
		problemOn(mcpconnectionattempts.PartServiceSignIn, tenantServer),
		problemOn(mcpconnectionattempts.PartServiceSignIn, globalServer, tenantServer),
		problemOn(mcpconnectionattempts.PartServer, globalServer),
	}}, false)
	require.NoError(t, err)
	require.Len(t, listed, 4)
	require.NotNil(t, listed[0].problem.SignInProvider)
	require.Equal(t, global.String(), listed[0].problem.SignInProvider.ID)
	require.Nil(t, listed[1].problem.SignInProvider, "a tenant's own issuer has no staff page")
	require.Nil(t, listed[2].problem.SignInProvider, "the servers do not share one global provider")
	require.Nil(t, listed[3].problem.SignInProvider, "not a sign-in problem")
}

func TestEnterpriseProblems_KeepsProblemsWhenNamesCannotBeRead(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	org, project, server := f.project("naming", "enterprise")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	listed, err := enterpriseProblems(ctx, f.svc.logger, f.svc.db, problemalerts.Project{OrganizationID: org, ProjectID: project, AccountType: "enterprise", Grouped: problems.Grouped{Problems: nil}, Problems: []problems.Problem{
		problemOn(mcpconnectionattempts.PartServiceSignIn, server),
	}}, false)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.NotEmpty(t, listed[0].problem.Headline)
	require.NotContains(t, listed[0].problem.Headline, "naming-server")
	require.Nil(t, listed[0].problem.Server, "no link to a server that was not named")
	require.Nil(t, listed[0].problem.SignInProvider)
}

// associate gives the server a live client association on the sign-in provider.
func associate(t *testing.T, db *pgxpool.Pool, org string, project, server, provider uuid.UUID) {
	t.Helper()
	client, err := remotesessionsrepo.New(db).CreateRemoteSessionClient(t.Context(), remotesessionsrepo.CreateRemoteSessionClientParams{
		OrganizationID:        conv.ToPGText(org),
		RemoteSessionIssuerID: provider,
		ClientID:              "client-" + uuid.NewString()[:8],
		ClientIDIssuedAt:      conv.ToPGTimestamptz(time.Now()),
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(db).InsertMCPServerRemoteSessionClientFixture(t.Context(), testrepo.InsertMCPServerRemoteSessionClientFixtureParams{
		ProjectID: project, OrganizationID: org, McpServerID: server, RemoteSessionClientID: client.ID,
	}))
}

// globalProvider is a new global sign-in provider.
func globalProvider(t *testing.T, db *pgxpool.Pool, name string) uuid.UUID {
	t.Helper()
	id, err := repo.New(db).AdminInsertSignInProviderFixture(t.Context(), repo.AdminInsertSignInProviderFixtureParams{Slug: name + "-" + uuid.NewString()[:8], Issuer: "https://" + name + ".example.com", ProjectID: uuid.NullUUID{}})
	require.NoError(t, err)
	return id
}

func TestEnterpriseProblems_TakesTheSignInProviderFromAssociationsWhenTheOrganizationDoes(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	org, project, server := f.project("associated", "enterprise")
	column, associated := globalProvider(t, f.svc.db, "column"), globalProvider(t, f.svc.db, "associated")
	require.NoError(t, repo.New(f.svc.db).AdminSetServerSignInProviderFixture(t.Context(), repo.AdminSetServerSignInProviderFixtureParams{RemoteSessionIssuerID: uuid.NullUUID{UUID: column, Valid: true}, ID: server}))
	associate(t, f.svc.db, org, project, server, associated)

	for fromAssociations, want := range map[bool]uuid.UUID{true: associated, false: column} {
		listed, err := enterpriseProblems(t.Context(), f.svc.logger, f.svc.db, problemalerts.Project{OrganizationID: org, ProjectID: project, AccountType: "enterprise", Grouped: problems.Grouped{Problems: nil}, Problems: []problems.Problem{
			problemOn(mcpconnectionattempts.PartServiceSignIn, server),
		}}, fromAssociations)
		require.NoError(t, err)
		require.NotNil(t, listed[0].problem.SignInProvider)
		require.Equal(t, want.String(), listed[0].problem.SignInProvider.ID, "from associations: %v", fromAssociations)
	}
}

func TestEnterpriseProblems_NoSignInProviderWhenFailuresCannotBeAttributed(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	org, project, unassociated := f.project("unattributed", "enterprise")
	toolset := seedToolset(t, t.Context(), f.svc.db, org, project, "unattributed-tools-2", false)
	several := seedMCPServer(t, t.Context(), f.svc.db, project, toolset, "unattributed-server-2")
	column := globalProvider(t, f.svc.db, "column")
	for _, server := range []uuid.UUID{unassociated, several} {
		require.NoError(t, repo.New(f.svc.db).AdminSetServerSignInProviderFixture(t.Context(), repo.AdminSetServerSignInProviderFixtureParams{RemoteSessionIssuerID: uuid.NullUUID{UUID: column, Valid: true}, ID: server}))
	}
	associate(t, f.svc.db, org, project, several, globalProvider(t, f.svc.db, "first"))
	associate(t, f.svc.db, org, project, several, globalProvider(t, f.svc.db, "second"))
	noServer := problemOn(mcpconnectionattempts.PartServiceSignIn, unassociated)
	noServer.Episodes = append(noServer.Episodes, mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{ServerKind: "mcp", ServerID: ""}})

	listed, err := enterpriseProblems(t.Context(), f.svc.logger, f.svc.db, problemalerts.Project{OrganizationID: org, ProjectID: project, AccountType: "enterprise", Grouped: problems.Grouped{Problems: nil}, Problems: []problems.Problem{
		problemOn(mcpconnectionattempts.PartServiceSignIn, unassociated),
		problemOn(mcpconnectionattempts.PartServiceSignIn, several),
	}}, true)
	require.NoError(t, err)
	require.Nil(t, listed[0].problem.SignInProvider, "serving takes no provider from a server with no association")
	require.Nil(t, listed[1].problem.SignInProvider, "the associations name several providers")

	listed, err = enterpriseProblems(t.Context(), f.svc.logger, f.svc.db, problemalerts.Project{OrganizationID: org, ProjectID: project, AccountType: "enterprise", Grouped: problems.Grouped{Problems: nil}, Problems: []problems.Problem{noServer}}, false)
	require.NoError(t, err)
	require.Nil(t, listed[0].problem.SignInProvider, "a failure on no known server")
	require.False(t, listed[0].problem.OpensInOverview)
}
