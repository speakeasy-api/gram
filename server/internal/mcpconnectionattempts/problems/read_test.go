package problems

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func logsOff(context.Context, string) (bool, error) { return false, nil }

type readFixture struct {
	t   *testing.T
	ch  driver.Conn
	db  *pgxpool.Pool
	now time.Time
}

func newReadFixture(t *testing.T) *readFixture {
	t.Helper()
	ch, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	return &readFixture{t: t, ch: ch, db: db, now: time.Now().UTC()}
}

// fail writes a rejected saved key for a new person on scope, ago before now.
func (f *readFixture) fail(scope mcpconnectionattempts.Scope, ago time.Duration, opts ...mcpconnectionattempts.Option) urn.SessionSubject {
	f.t.Helper()
	p := urn.NewUserSubject("user-" + uuid.NewString())
	f.failAs(p, scope, ago, mcpconnectionattempts.CodeStaticKeyRejected, opts...)
	return p
}

// failAs writes a request that failed with code for p on scope, ago before now.
func (f *readFixture) failAs(p urn.SessionSubject, scope mcpconnectionattempts.Scope, ago time.Duration, code mcpconnectionattempts.Code, opts ...mcpconnectionattempts.Option) {
	f.t.Helper()
	at := f.now.Add(-ago)
	row, err := mcpconnectionattempts.RowAt(mcpconnectionattempts.AttemptAt(uuid.New(), at, scope), mcpconnectionattempts.StepMCPRequest, code, true, at, append(opts, mcpconnectionattempts.Subject(&p))...)
	require.NoError(f.t, err)
	require.NoError(f.t, mcpconnectionattempts.AppendRows(f.t.Context(), f.ch, []mcpconnectionattempts.Row{row}))
}

func (f *readFixture) read(org string, project uuid.UUID, recordedSince time.Time) []Problem {
	f.t.Helper()
	scope := ReadScope{OrganizationID: org, ProjectID: project, WholeOrganization: project == uuid.Nil}
	got, err := problemsOf(Read(f.t.Context(), f.ch, f.db, mcpconnectionattemptstest.LogsOn, scope, recordedSince, f.now))
	require.NoError(f.t, err)
	return got
}

func TestRead_LogsOffReturnsTheError(t *testing.T) {
	t.Parallel()
	_, err := problemsOf(Read(t.Context(), nil, nil, logsOff, ReadScope{OrganizationID: "org-" + uuid.NewString(), WholeOrganization: true}, time.Time{}, time.Now()))
	require.ErrorIs(t, err, mcpconnectionattempts.ErrLogsOff)
}

func TestRead_RejectsAnEmptyScope(t *testing.T) {
	t.Parallel()
	_, err := problemsOf(Read(t.Context(), nil, nil, mcpconnectionattemptstest.LogsOn, ReadScope{WholeOrganization: true}, time.Time{}, time.Now()))
	require.Error(t, err)
	_, err = problemsOf(Read(t.Context(), nil, nil, mcpconnectionattemptstest.LogsOn, ReadScope{OrganizationID: "org-" + uuid.NewString()}, time.Time{}, time.Now()))
	require.Error(t, err, "no project is an error, not the whole organization")
}

// Another organization failing on the same server id is not counted.
func TestRead_GroupsOneOrganizationsFailures(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	orgA, orgB, project, server := "org-"+uuid.NewString(), "org-"+uuid.NewString(), uuid.New(), uuid.New()
	f.fail(mcpconnectionattempts.ServerScope(orgA, project, server, mcpconnectionattempts.AppDCR), time.Hour)
	f.fail(mcpconnectionattempts.ServerScope(orgB, project, server, mcpconnectionattempts.AppDCR), time.Hour)
	require.Empty(t, f.read(orgA, uuid.Nil, time.Time{}), "one person in each organization makes no problem")

	f.fail(mcpconnectionattempts.ServerScope(orgA, project, server, mcpconnectionattempts.AppDCR), time.Hour)
	got := f.read(orgA, uuid.Nil, time.Time{})
	require.Len(t, got, 1)
	require.Equal(t, RuleSameServer, got[0].Rule)
	require.Equal(t, 2, got[0].People)
	require.Equal(t, orgA, got[0].OrganizationID)
}

// A project's read groups only its own episodes; an organization gateway's belong to none.
func TestRead_GroupsOneProjectsFailures(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, projectA, projectB, server := "org-"+uuid.NewString(), uuid.New(), uuid.New(), uuid.New()
	f.fail(mcpconnectionattempts.ServerScope(org, projectA, server, mcpconnectionattempts.AppDCR), time.Hour)
	f.fail(mcpconnectionattempts.ServerScope(org, projectB, server, mcpconnectionattempts.AppDCR), time.Hour)
	require.Len(t, f.read(org, uuid.Nil, time.Time{}), 1, "the organization sees two people")
	require.Empty(t, f.read(org, projectA, time.Time{}), "one person in each project makes no problem")

	f.fail(mcpconnectionattempts.ServerScope(org, projectA, server, mcpconnectionattempts.AppDCR), time.Hour)
	gateway := uuid.New()
	for range 2 {
		f.fail(mcpconnectionattempts.OrganizationGatewayScope(org, gateway, mcpconnectionattempts.AppDCR), time.Hour)
	}
	got := f.read(org, projectA, time.Time{})
	require.Len(t, got, 1)
	require.Equal(t, 2, got[0].People)
	for _, e := range got[0].Episodes {
		require.Equal(t, projectA, e.ProjectID)
	}
}

// A provider's read keeps only the failures on its servers before they are grouped.
func TestRead_KeepsOneProvidersFailures(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, project, a, b := "org-"+uuid.NewString(), uuid.New(), uuid.New(), uuid.New()
	for range 2 {
		f.fail(mcpconnectionattempts.ServerScope(org, project, a, mcpconnectionattempts.AppDCR), time.Hour)
		f.fail(mcpconnectionattempts.ServerScope(org, project, b, mcpconnectionattempts.AppDCR), time.Hour)
	}
	scope := ReadScope{OrganizationID: org, ProjectID: project, WholeOrganization: false, IssuerID: uuid.New(), IssuerServerIDs: []string{a.String()}}
	got, err := problemsOf(Read(t.Context(), f.ch, f.db, mcpconnectionattemptstest.LogsOn, scope, time.Time{}, f.now))
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, a.String(), got[0].Scope.Key)
}

// servedOn writes a request of family on server that p's app had served ago before now.
func (f *readFixture) servedOn(org string, project, server uuid.UUID, p urn.SessionSubject, family string, ago time.Duration) {
	f.t.Helper()
	at := f.now.Add(-ago)
	require.NoError(f.t, f.ch.Exec(f.t.Context(), `INSERT INTO mcp_connection_last_served (
		organization_id, project_id, server_kind, server_id, member_id, subject_urn,
		app_key, client_family, remote_session_client_id, last_served_at, last_answered_at)
		VALUES (?, ?, 'mcp', ?, '', ?, ?, ?, '', ?, ?)`,
		org, project, server.String(), p.String(), mcpconnectionattempts.AppDCR.String(), family, at, at))
}

func TestRead_GroupsAnAppVersionFromServedRows(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, project, server := "org-"+uuid.NewString(), uuid.New(), uuid.New()
	scope := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
	for range minPeople {
		p, at := urn.NewUserSubject("user-"+uuid.NewString()), f.now.Add(-time.Hour)
		row, err := mcpconnectionattempts.RowAt(mcpconnectionattempts.AttemptAt(uuid.New(), at, scope), mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidBearerToken, true, at, mcpconnectionattempts.Subject(&p))
		require.NoError(t, err)
		row.ClientFamily, row.ClientVersion = mcpconnectionattempts.FamilyCursor, "2.0.1"
		require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), f.ch, []mcpconnectionattempts.Row{row}))
	}
	require.Equal(t, RuleSameServer, f.read(org, uuid.Nil, time.Time{})[0].Rule, "nothing else worked on the server")

	f.servedOn(org, project, server, urn.NewUserSubject("user-"+uuid.NewString()), mcpconnectionattempts.FamilyClaudeCode, 10*time.Minute)
	got := f.read(org, uuid.Nil, time.Time{})
	require.Len(t, got, 1)
	require.Equal(t, RuleSameAppVersion, got[0].Rule)
	require.Equal(t, Scope{Kind: ScopeAppVersion, Key: mcpconnectionattempts.FamilyCursor + "@2.0.1"}, got[0].Scope)
	require.Equal(t, 2, got[0].People)
	require.True(t, got[0].OtherAppsWorked)
}

// tokenAs writes p's app's token step on scope with what, ago before now.
func (f *readFixture) tokenAs(p urn.SessionSubject, scope mcpconnectionattempts.Scope, ago time.Duration, what mcpconnectionattempts.Happened) {
	f.t.Helper()
	at := f.now.Add(-ago)
	row, err := mcpconnectionattempts.RowAt(mcpconnectionattempts.AttemptAt(uuid.New(), at, scope), mcpconnectionattempts.StepInboundToken, what, true, at, mcpconnectionattempts.Subject(&p))
	require.NoError(f.t, err)
	require.NoError(f.t, mcpconnectionattempts.AppendRows(f.t.Context(), f.ch, []mcpconnectionattempts.Row{row}))
}

// Sign-ins reaching their time limit open no problem, alone or for many people, and do not hide or lengthen a real failure.
func TestRead_ASignInReachingItsTimeLimitOpensNoProblem(t *testing.T) {
	t.Parallel()
	expired, revoked := mcpconnectionattempts.CodeRefreshTokenExpired, mcpconnectionattempts.CodeRefreshTokenRevoked
	type token struct {
		ago  time.Duration
		what mcpconnectionattempts.Code
	}
	for _, tc := range []struct {
		name     string
		people   int
		tokens   []token
		wantRule Rule
		since    time.Duration
	}{
		{"many people at the time limit", minPeople + 1, []token{{2 * time.Hour, expired}}, "", 0},
		{"one person at the time limit for a day", 1, []token{{26 * time.Hour, expired}, {30 * time.Minute, expired}}, "", 0},
		{"many people with a real failure, then the time limit", minPeople, []token{{2 * time.Hour, revoked}, {30 * time.Minute, expired}}, RuleSameServer, 2 * time.Hour},
		{"one person with a real failure for a day, then the time limit", 1, []token{{26 * time.Hour, revoked}, {2 * time.Hour, revoked}, {30 * time.Minute, expired}}, RuleOnePerson, 26 * time.Hour},
		{"one person at the time limit a day ago, then a real failure", 1, []token{{26 * time.Hour, expired}, {30 * time.Minute, revoked}}, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReadFixture(t)
			org := "org-" + uuid.NewString()
			scope := mcpconnectionattempts.ServerScope(org, uuid.New(), uuid.New(), mcpconnectionattempts.AppDCR)
			for range tc.people {
				p := urn.NewUserSubject("user-" + uuid.NewString())
				for _, tok := range tc.tokens {
					f.tokenAs(p, scope, tok.ago, tok.what)
				}
			}

			got := f.read(org, uuid.Nil, time.Time{})
			if tc.wantRule == "" {
				require.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			require.Equal(t, tc.wantRule, got[0].Rule)
			require.Equal(t, tc.people, got[0].People)
			require.Equal(t, f.now.Add(-tc.since), got[0].Since.UTC())
			for _, e := range got[0].Episodes {
				require.Equal(t, revoked.String(), e.Reason)
				require.Equal(t, revoked.String(), e.OpeningReason)
			}
		})
	}
}

// A person whose unnamed app signed in again under another registration is not listed as unable to sign in.
func TestRead_DropsAnUnnamedAppThatSignedInAgainUnderAnotherRegistration(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, project, server := "org-"+uuid.NewString(), uuid.New(), uuid.New()
	expired := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
	p := urn.NewUserSubject("user-" + uuid.NewString())
	f.tokenAs(p, expired, 96*time.Hour, mcpconnectionattempts.ResultRefreshed)
	f.tokenAs(p, expired, 26*time.Hour, mcpconnectionattempts.CodeRefreshTokenRevoked)
	f.tokenAs(p, expired, 30*time.Minute, mcpconnectionattempts.CodeRefreshTokenRevoked)
	f.servedOn(org, project, server, urn.NewUserSubject("user-"+uuid.NewString()), mcpconnectionattempts.FamilyCodexCLI, 20*time.Minute)

	got := f.read(org, uuid.Nil, time.Time{})
	require.Len(t, got, 1)
	require.Equal(t, RuleOnePerson, got[0].Rule)
	require.Equal(t, mcpconnectionattempts.PartAppSignIn, got[0].Part)
	require.True(t, got[0].OtherAppsWorked, "another person's named app worked there")

	f.tokenAs(p, mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppOtherMetadataURL), 10*time.Minute, mcpconnectionattempts.ResultCodeIssued)
	require.Empty(t, f.read(org, uuid.Nil, time.Time{}))
}

func TestRead_StartsWhereRecordingStarted(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, project, server := "org-"+uuid.NewString(), uuid.New(), uuid.New()
	for range minPeople {
		f.fail(mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR), 3*time.Hour)
	}
	require.Len(t, f.read(org, uuid.Nil, time.Time{}), 1)
	require.Empty(t, f.read(org, uuid.Nil, f.now.Add(-time.Hour)), "failures from before recording started are not read")
}

func TestRead_CountsAnEarlierRunFromWhenRecordingStarted(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, project, server := "org-"+uuid.NewString(), uuid.New(), uuid.New()
	scope := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
	p := f.fail(scope, 30*time.Hour)
	f.failAs(p, scope, 30*time.Minute, mcpconnectionattempts.CodeStaticKeyRejected)

	got := f.read(org, uuid.Nil, time.Time{})
	require.Len(t, got, 1)
	require.Equal(t, RuleOnePerson, got[0].Rule)

	recorded := f.now.Add(-2 * time.Hour)
	require.Empty(t, f.read(org, uuid.Nil, recorded), "the run counts from when recording started, two hours ago")
}

// A failure last seen before recording started is not counted, even when it became known as failed later.
func TestRead_DropsAFailureLastSeenBeforeRecordingStarted(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, project, server := "org-"+uuid.NewString(), uuid.New(), uuid.New()
	for range minPeople {
		p := urn.NewUserSubject("user-" + uuid.NewString())
		started := f.now.Add(-100 * time.Minute)
		row, err := mcpconnectionattempts.RowAt(mcpconnectionattempts.AttemptAt(uuid.New(), started, mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)),
			mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, false, started.Add(time.Minute), mcpconnectionattempts.Subject(&p))
		require.NoError(t, err)
		require.NoError(t, mcpconnectionattempts.AppendRows(t.Context(), f.ch, []mcpconnectionattempts.Row{row}))
	}
	require.Len(t, f.read(org, uuid.Nil, time.Time{}), 1)
	require.Empty(t, f.read(org, uuid.Nil, f.now.Add(-time.Hour)), "known as failed 40 minutes ago, last seen failing 99 minutes ago")
}

// Old outages retried just after recording started count from then, so their grace has not passed.
func TestRead_AppliesGraceFromWhenRecordingStarted(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, project, server := "org-"+uuid.NewString(), uuid.New(), uuid.New()
	scope := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
	for range minPeople {
		p := urn.NewUserSubject("user-" + uuid.NewString())
		f.failAs(p, scope, 3*time.Hour, mcpconnectionattempts.CodeProviderServerError)
		f.failAs(p, scope, 9*time.Minute, mcpconnectionattempts.CodeProviderServerError)
	}
	require.Len(t, f.read(org, uuid.Nil, time.Time{}), 1)
	require.Empty(t, f.read(org, uuid.Nil, f.now.Add(-10*time.Minute)), "recording started 10 minutes ago, inside the 30 minute grace")
}

type orgFixture struct {
	organizationID string
	project        uuid.UUID
}

func seedOrg(t *testing.T, db *pgxpool.Pool) orgFixture {
	t.Helper()
	q := testrepo.New(db)
	org := "org-" + uuid.NewString()
	require.NoError(t, q.SeedDelegationLoaderOrganizationFixture(t.Context(), testrepo.SeedDelegationLoaderOrganizationFixtureParams{OrganizationID: org, Name: org, Slug: org}))
	project, err := q.CreateProjectFixture(t.Context(), testrepo.CreateProjectFixtureParams{ID: uuid.New(), Name: "p", Slug: "p-" + uuid.NewString()[:8], OrganizationID: org})
	require.NoError(t, err)
	return orgFixture{organizationID: org, project: project}
}

// seedServer creates an MCP server proxying url.
func seedServer(t *testing.T, db *pgxpool.Pool, o orgFixture, url string) uuid.UUID {
	t.Helper()
	q := testrepo.New(db)
	remote, server := uuid.New(), uuid.New()
	require.NoError(t, q.CreateRemoteMCPBackendFixture(t.Context(), testrepo.CreateRemoteMCPBackendFixtureParams{ID: remote, ProjectID: o.project, Url: url}))
	require.NoError(t, q.CreateRemoteBackedMCPServerFixture(t.Context(), testrepo.CreateRemoteBackedMCPServerFixtureParams{
		ID: server, ProjectID: o.project, Slug: conv.ToPGText("srv-" + server.String()[:8]), RemoteMcpServerID: uuid.NullUUID{UUID: remote, Valid: true}, Visibility: "private",
	}))
	return server
}

// attachIssuer creates an issuer owned by owner and stamps it on the server.
func attachIssuer(t *testing.T, db *pgxpool.Pool, o orgFixture, server uuid.UUID, owner, issuer string) {
	t.Helper()
	q := testrepo.New(db)
	id := uuid.New()
	require.NoError(t, q.SeedDelegationLoaderIssuerFixture(t.Context(), testrepo.SeedDelegationLoaderIssuerFixtureParams{
		ID: id, OrganizationID: conv.ToPGText(owner), Slug: "issuer-" + id.String()[:8], Issuer: issuer,
		AuthorizationEndpoint: pgtype.Text{}, TokenEndpoint: pgtype.Text{}, JwksUri: pgtype.Text{},
	}))
	n, err := q.SetMCPServerRemoteSessionIssuerFixture(t.Context(), testrepo.SetMCPServerRemoteSessionIssuerFixtureParams{RemoteSessionIssuerID: uuid.NullUUID{UUID: id, Valid: true}, ID: server, ProjectID: o.project})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

func TestRead_GroupsAServiceAcrossADirectServerAndAGatewayMember(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	o := seedOrg(t, f.db)
	direct := seedServer(t, f.db, o, "https://mcp.example.com/a")
	memberServer := seedServer(t, f.db, o, "https://MCP.example.com:8443/b")

	down := mcpconnectionattempts.CodeProviderServerError
	f.failAs(urn.NewUserSubject("user-"+uuid.NewString()), mcpconnectionattempts.ServerScope(o.organizationID, o.project, direct, mcpconnectionattempts.AppDCR), time.Hour, down)
	f.failAs(urn.NewUserSubject("user-"+uuid.NewString()), mcpconnectionattempts.GatewayScope(o.organizationID, o.project, uuid.New(), mcpconnectionattempts.AppDCR), time.Hour, down, mcpconnectionattempts.Member(memberServer))

	got := f.read(o.organizationID, uuid.Nil, time.Time{})
	require.Len(t, got, 1)
	require.Equal(t, RuleSameService, got[0].Rule)
	require.Equal(t, Scope{Kind: ScopeService, Key: "mcp.example.com"}, got[0].Scope)
	require.Equal(t, 2, got[0].People)
}

func TestListServerUpstreams(t *testing.T) {
	t.Parallel()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	mine, theirs := seedOrg(t, db), seedOrg(t, db)

	withIssuer := seedServer(t, db, mine, "https://mcp.example.com/mcp")
	attachIssuer(t, db, mine, withIssuer, mine.organizationID, "https://auth.example.com")
	noIssuer := seedServer(t, db, mine, "https://plain.example.com/mcp")
	foreignIssuer := seedServer(t, db, mine, "https://foreign.example.com/mcp")
	attachIssuer(t, db, mine, foreignIssuer, theirs.organizationID, "https://auth.other.example.com")
	deleted := seedServer(t, db, mine, "https://deleted.example.com/mcp")
	n, err := repo.New(db).SoftDeleteMCPServerFixture(t.Context(), repo.SoftDeleteMCPServerFixtureParams{ID: deleted, ProjectID: mine.project})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	other := seedServer(t, db, theirs, "https://other.example.com/mcp")
	tunnel, err := repo.New(db).CreateTunneledMCPServerFixture(t.Context(), repo.CreateTunneledMCPServerFixtureParams{ProjectID: mine.project, Name: "tunnel-" + uuid.NewString()[:8]})
	require.NoError(t, err)
	attachIssuer(t, db, mine, tunnel, mine.organizationID, "https://tunnel-auth.example.com")
	bareTunnel, err := repo.New(db).CreateTunneledMCPServerFixture(t.Context(), repo.CreateTunneledMCPServerFixtureParams{ProjectID: mine.project, Name: "tunnel-" + uuid.NewString()[:8]})
	require.NoError(t, err)

	rows, err := repo.New(db).ListServerUpstreams(t.Context(), repo.ListServerUpstreamsParams{
		OrganizationID: mine.organizationID,
		ProjectID:      uuid.NullUUID{},
		ServerIds:      []uuid.UUID{withIssuer, noIssuer, foreignIssuer, deleted, other, tunnel, bareTunnel},
	})
	require.NoError(t, err)
	got := map[uuid.UUID]Upstream{}
	for _, r := range rows {
		got[r.ID] = Upstream{URL: r.Url.String, Issuer: r.Issuer.String}
	}
	require.Equal(t, map[uuid.UUID]Upstream{
		withIssuer:    {URL: "https://mcp.example.com/mcp", Issuer: "https://auth.example.com"},
		noIssuer:      {URL: "https://plain.example.com/mcp", Issuer: ""},
		foreignIssuer: {URL: "https://foreign.example.com/mcp", Issuer: ""},
		tunnel:        {URL: "", Issuer: "https://tunnel-auth.example.com"},
	}, got, "no deleted server, no other organization's server or issuer, no tunnel without an issuer")
}

// A project's lookup never names another project's server, even in the same organization.
func TestListServerUpstreams_KeepsOneProject(t *testing.T) {
	t.Parallel()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	mine := seedOrg(t, db)
	project, err := testrepo.New(db).CreateProjectFixture(t.Context(), testrepo.CreateProjectFixtureParams{ID: uuid.New(), Name: "q", Slug: "q-" + uuid.NewString()[:8], OrganizationID: mine.organizationID})
	require.NoError(t, err)
	here := seedServer(t, db, mine, "https://here.example.com/mcp")
	there := seedServer(t, db, orgFixture{organizationID: mine.organizationID, project: project}, "https://there.example.com/mcp")

	rows, err := repo.New(db).ListServerUpstreams(t.Context(), repo.ListServerUpstreamsParams{
		OrganizationID: mine.organizationID,
		ProjectID:      uuid.NullUUID{UUID: mine.project, Valid: true},
		ServerIds:      []uuid.UUID{here, there},
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, here, rows[0].ID)
}

func problemsOf(g Grouped, err error) ([]Problem, error) { return g.Problems, err }

// seedGateway creates a gateway in the project.
func seedGateway(t *testing.T, db *pgxpool.Pool, o orgFixture) uuid.UUID {
	t.Helper()
	id, err := testrepo.New(db).CreateMCPGatewayFixture(t.Context(), testrepo.CreateMCPGatewayFixtureParams{ID: uuid.New(), OrganizationID: o.organizationID, ProjectID: o.project, Name: "gw-" + uuid.NewString()[:8]})
	require.NoError(t, err)
	return id
}

func removeGateway(t *testing.T, db *pgxpool.Pool, o orgFixture, id uuid.UUID) {
	t.Helper()
	n, err := repo.New(db).SoftDeleteGatewayFixture(t.Context(), repo.SoftDeleteGatewayFixtureParams{ID: id, ProjectID: o.project})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

// Nobody can fix a removed gateway: its failures leave every problem, which is then grouped without them.
func TestRead_LeavesOutRemovedGateways(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	o := seedOrg(t, f.db)
	direct := seedServer(t, f.db, o, "https://mcp.example.com/a")
	memberServer := seedServer(t, f.db, o, "https://mcp.example.com/b")
	spanning, alone, live := seedGateway(t, f.db, o), seedGateway(t, f.db, o), seedGateway(t, f.db, o)

	down := mcpconnectionattempts.CodeProviderServerError
	for range 2 {
		f.failAs(urn.NewUserSubject("user-"+uuid.NewString()), mcpconnectionattempts.ServerScope(o.organizationID, o.project, direct, mcpconnectionattempts.AppDCR), time.Hour, down)
		f.fail(mcpconnectionattempts.GatewayScope(o.organizationID, o.project, alone, mcpconnectionattempts.AppDCR), time.Hour)
		f.fail(mcpconnectionattempts.GatewayScope(o.organizationID, o.project, live, mcpconnectionattempts.AppDCR), time.Hour)
	}
	f.failAs(urn.NewUserSubject("user-"+uuid.NewString()), mcpconnectionattempts.GatewayScope(o.organizationID, o.project, spanning, mcpconnectionattempts.AppDCR), time.Hour, down, mcpconnectionattempts.Member(memberServer))

	keys := func(ps []Problem) map[Scope]int {
		out := map[Scope]int{}
		for _, p := range ps {
			out[p.Scope] = p.People
		}
		return out
	}
	before := f.read(o.organizationID, o.project, time.Time{})
	require.Equal(t, map[Scope]int{
		{Kind: ScopeService, Key: "mcp.example.com"}:       3,
		{Kind: ScopeServer, Key: "meta:" + alone.String()}: 2,
		{Kind: ScopeServer, Key: "meta:" + live.String()}:  2,
	}, keys(before))

	removeGateway(t, f.db, o, spanning)
	removeGateway(t, f.db, o, alone)
	after := f.read(o.organizationID, o.project, time.Time{})
	require.Equal(t, map[Scope]int{
		{Kind: ScopeServer, Key: direct.String()}:         2,
		{Kind: ScopeServer, Key: "meta:" + live.String()}: 2,
	}, keys(after), "the service loses its removed gateway and is one server again; the problem only on a removed gateway is gone")
	for _, p := range after {
		for _, e := range p.Episodes {
			require.NotEqual(t, spanning.String(), e.GatewayID())
			require.NotEqual(t, alone.String(), e.GatewayID())
		}
	}
}

func TestListRemovedGatewayIDs(t *testing.T) {
	t.Parallel()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	mine, theirs := seedOrg(t, db), seedOrg(t, db)
	sibling, err := testrepo.New(db).CreateProjectFixture(t.Context(), testrepo.CreateProjectFixtureParams{ID: uuid.New(), Name: "q", Slug: "q-" + uuid.NewString()[:8], OrganizationID: mine.organizationID})
	require.NoError(t, err)
	next := orgFixture{organizationID: mine.organizationID, project: sibling}

	removed, live, theirsRemoved, siblingRemoved := seedGateway(t, db, mine), seedGateway(t, db, mine), seedGateway(t, db, theirs), seedGateway(t, db, next)
	removeGateway(t, db, mine, removed)
	removeGateway(t, db, theirs, theirsRemoved)
	removeGateway(t, db, next, siblingRemoved)
	ids := []uuid.UUID{removed, live, theirsRemoved, siblingRemoved, uuid.New()}

	read := func(project uuid.UUID) []uuid.UUID {
		t.Helper()
		got, err := repo.New(db).ListRemovedGatewayIDs(t.Context(), repo.ListRemovedGatewayIDsParams{OrganizationID: mine.organizationID, ProjectID: uuid.NullUUID{UUID: project, Valid: project != uuid.Nil}, Ids: ids})
		require.NoError(t, err)
		slices.SortFunc(got, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
		return got
	}
	require.Equal(t, []uuid.UUID{removed}, read(mine.project), "no live gateway, unknown id, other project's or other organization's gateway")
	require.Equal(t, []uuid.UUID{siblingRemoved}, read(sibling))
	whole := []uuid.UUID{removed, siblingRemoved}
	slices.SortFunc(whole, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	require.Equal(t, whole, read(uuid.Nil), "a whole-organization read sees every project")
}

// A gateway removed and created again under the same name is a new gateway: its failures are listed, the old one's are not.
func TestRead_ARecreatedGatewayIsListed(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	o := seedOrg(t, f.db)
	old, err := testrepo.New(f.db).CreateMCPGatewayFixture(t.Context(), testrepo.CreateMCPGatewayFixtureParams{ID: uuid.New(), OrganizationID: o.organizationID, ProjectID: o.project, Name: "same-name"})
	require.NoError(t, err)
	for range 2 {
		f.fail(mcpconnectionattempts.GatewayScope(o.organizationID, o.project, old, mcpconnectionattempts.AppDCR), time.Hour)
	}
	removeGateway(t, f.db, o, old)
	again, err := testrepo.New(f.db).CreateMCPGatewayFixture(t.Context(), testrepo.CreateMCPGatewayFixtureParams{ID: uuid.New(), OrganizationID: o.organizationID, ProjectID: o.project, Name: "same-name"})
	require.NoError(t, err)
	require.Empty(t, f.read(o.organizationID, o.project, time.Time{}))
	for range 2 {
		f.fail(mcpconnectionattempts.GatewayScope(o.organizationID, o.project, again, mcpconnectionattempts.AppDCR), time.Hour)
	}
	got := f.read(o.organizationID, o.project, time.Time{})
	require.Len(t, got, 1)
	require.Equal(t, Scope{Kind: ScopeServer, Key: "meta:" + again.String()}, got[0].Scope)
	whole := f.read(o.organizationID, uuid.Nil, time.Time{})
	require.Len(t, whole, 1, "a whole-organization read leaves the removed one out too")
	require.Equal(t, got[0].Scope, whole[0].Scope)
}

// Since is a start only when the part was seen working in what was read; otherwise it is the earliest failure seen since logs were turned on.
func TestRead_SaysWhetherSinceIsWhenTheFailingStarted(t *testing.T) {
	t.Parallel()
	revoked, issued := mcpconnectionattempts.CodeRefreshTokenRevoked, mcpconnectionattempts.ResultCodeIssued
	day := 24 * time.Hour
	for _, tc := range []struct {
		name string
		// worked is when each person's app last signed in, zero for never; served marks it a served request instead.
		worked    time.Duration
		served    bool
		failures  []time.Duration
		recorded  time.Duration
		wantSince time.Duration
		want      mcpconnectionattempts.Start
	}{
		{"the run started inside what was read", 3 * time.Hour, false, []time.Duration{2 * time.Hour, time.Hour}, 0, 2 * time.Hour, mcpconnectionattempts.StartFirstFailure},
		{"a single failure after it worked", 3 * time.Hour, false, []time.Duration{time.Hour}, 0, time.Hour, mcpconnectionattempts.StartFirstFailure},
		{"never seen working", 0, false, []time.Duration{2 * time.Hour, time.Hour}, 0, 2 * time.Hour, mcpconnectionattempts.StartEarliestSeen},
		{"a single failure, never seen working", 0, false, []time.Duration{time.Hour}, 0, time.Hour, mcpconnectionattempts.StartEarliestSeen},
		{"last worked inside the lookback", 6 * day, true, []time.Duration{2 * time.Hour, time.Hour}, 0, 2 * time.Hour, mcpconnectionattempts.StartFirstFailure},
		{"last worked before the lookback", 8 * day, true, []time.Duration{2 * time.Hour, time.Hour}, 0, 2 * time.Hour, mcpconnectionattempts.StartEarliestSeen},
		{"failing before logs were turned on and after", 5 * time.Hour, false, []time.Duration{4 * time.Hour, time.Hour}, 3 * time.Hour, time.Hour, mcpconnectionattempts.StartEarliestSeen},
		{"worked before logs were turned on, failing after", 5 * time.Hour, false, []time.Duration{2 * time.Hour, time.Hour}, 3 * time.Hour, 2 * time.Hour, mcpconnectionattempts.StartEarliestSeen},
		{"worked after logs were turned on", 2 * time.Hour, false, []time.Duration{90 * time.Minute, time.Hour}, 4 * time.Hour, 90 * time.Minute, mcpconnectionattempts.StartFirstFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReadFixture(t)
			org, project, server := "org-"+uuid.NewString(), uuid.New(), uuid.New()
			scope := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
			for range minPeople {
				p := urn.NewUserSubject("user-" + uuid.NewString())
				switch {
				case tc.worked == 0:
				case tc.served:
					f.servedOn(org, project, server, p, "", tc.worked)
				default:
					f.tokenAs(p, scope, tc.worked, issued)
				}
				for _, ago := range tc.failures {
					f.tokenAs(p, scope, ago, revoked)
				}
			}
			var recorded time.Time
			if tc.recorded > 0 {
				recorded = f.now.Add(-tc.recorded)
			}
			got := f.read(org, uuid.Nil, recorded)
			require.Len(t, got, 1)
			require.Equal(t, f.now.Add(-tc.wantSince), got[0].Since.UTC())
			require.Equal(t, tc.want, got[0].SinceStart)
			for _, e := range got[0].Episodes {
				require.Equal(t, tc.want, e.Start)
			}
		})
	}
}

// A problem's since is a start only when every person's is.
func TestRead_OnePersonWithAnUnknownStartMakesTheProblemsUnknown(t *testing.T) {
	t.Parallel()
	f := newReadFixture(t)
	org, project, server := "org-"+uuid.NewString(), uuid.New(), uuid.New()
	scope := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
	known, unknown := urn.NewUserSubject("user-"+uuid.NewString()), urn.NewUserSubject("user-"+uuid.NewString())
	f.tokenAs(known, scope, 4*time.Hour, mcpconnectionattempts.ResultCodeIssued)
	f.tokenAs(known, scope, 3*time.Hour, mcpconnectionattempts.CodeRefreshTokenRevoked)
	f.tokenAs(unknown, scope, time.Hour, mcpconnectionattempts.CodeRefreshTokenRevoked)

	got := f.read(org, uuid.Nil, time.Time{})
	require.Len(t, got, 1)
	require.Equal(t, f.now.Add(-3*time.Hour), got[0].Since.UTC(), "since is the known person's start")
	require.Equal(t, mcpconnectionattempts.StartEarliestSeen, got[0].SinceStart, "the other person may have been failing earlier")
}
