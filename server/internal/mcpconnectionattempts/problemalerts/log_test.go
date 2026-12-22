package problemalerts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// liveServer creates a live MCP server with the slug and display name in the project, signing in through a new global provider.
func (f *fixture) liveServer(org string, project uuid.UUID, slug, name string) (uuid.UUID, string) {
	f.t.Helper()
	toolset, err := toolsetsrepo.New(f.db).CreateToolset(f.t.Context(), toolsetsrepo.CreateToolsetParams{OrganizationID: org, ProjectID: project, Name: slug, Slug: slug, Description: pgtype.Text{}, DefaultEnvironmentSlug: pgtype.Text{}})
	require.NoError(f.t, err)
	server, err := mcpserversrepo.New(f.db).CreateMCPServer(f.t.Context(), mcpserversrepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: project, Name: pgtype.Text{String: name, Valid: true}, Slug: pgtype.Text{String: slug, Valid: true},
		EnvironmentID: uuid.NullUUID{}, UserSessionIssuerID: uuid.NullUUID{}, RemoteMcpServerID: uuid.NullUUID{}, TunneledMcpServerID: uuid.NullUUID{},
		ToolsetID: uuid.NullUUID{UUID: toolset.ID, Valid: true}, UnproxiedMcpServerID: uuid.NullUUID{}, ToolVariationsGroupID: uuid.NullUUID{},
		Visibility: "disabled", NetworkAccessMode: pgtype.Text{},
	})
	require.NoError(f.t, err)
	providerSlug := "provider-" + uuid.NewString()[:8]
	q := adminrepo.New(f.db)
	provider, err := q.AdminInsertSignInProviderFixture(f.t.Context(), adminrepo.AdminInsertSignInProviderFixtureParams{Slug: providerSlug, Issuer: "https://login.example.com", ProjectID: uuid.NullUUID{}})
	require.NoError(f.t, err)
	client, err := remotesessionsrepo.New(f.db).CreateRemoteSessionClient(f.t.Context(), remotesessionsrepo.CreateRemoteSessionClientParams{
		OrganizationID: conv.ToPGText(org), RemoteSessionIssuerID: provider, ClientID: "client-" + uuid.NewString()[:8], ClientIDIssuedAt: conv.ToPGTimestamptz(time.Now()),
	})
	require.NoError(f.t, err)
	require.NoError(f.t, testrepo.New(f.db).InsertMCPServerRemoteSessionClientFixture(f.t.Context(), testrepo.InsertMCPServerRemoteSessionClientFixtureParams{
		ProjectID: project, OrganizationID: org, McpServerID: server.ID, RemoteSessionClientID: client.ID,
	}))
	return server.ID, providerSlug
}

// signInProblem is a sign-in problem on the server, one episode per app family, the server last answering at answered.
func signInProblem(server uuid.UUID, since, last, answered time.Time, families ...string) problems.Problem {
	p := problems.Problem{
		ID: "problem-" + uuid.NewString()[:8], Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: server.String()},
		Part: mcpconnectionattempts.PartServiceSignIn, WhoFixes: mcpconnectionattempts.WhoProvider, People: len(families), Since: since, LastFailedAt: last,
	}
	for _, family := range families {
		p.Episodes = append(p.Episodes, mcpconnectionattempts.FailingPerson{
			Episode: mcpconnectionattempts.Episode{
				ServerKind: "mcp", ServerID: server.String(),
				Apps: []mcpconnectionattempts.EpisodeApp{{Key: family, Family: family, Version: ""}}, AppsTotal: 1,
			},
			ServerLastAnsweredAt: answered,
		})
	}
	return p
}

func (f *fixture) logProject(ctx context.Context, p problemalerts.Project) {
	f.t.Helper()
	logger := slog.New(slog.NewJSONHandler(f.out, &slog.HandlerOptions{Level: slog.LevelInfo}))
	problemalerts.NewReader(logger, f.ch, f.db, mcpconnectionattemptstest.LogsOn).LogProject(ctx, p, f.at)
}

// A line on one live server names it, its provider, its apps and its last success by name, never by person.
func TestLog_NamesTheServerProviderAppsAndLastSuccess(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	server, provider := f.liveServer(org, project, "linear-"+uuid.NewString()[:8], "Linear")
	since, last, answered := f.at.Add(-3*time.Hour), f.at.Add(-time.Hour), f.at.Add(-30*time.Minute)
	two := signInProblem(server, since, last, answered, mcpconnectionattempts.FamilyClaudeCode, mcpconnectionattempts.FamilyCursor)
	two.WhoFixes = mcpconnectionattempts.WhoPerson
	for i := range two.Episodes {
		two.Episodes[i].Reason = mcpconnectionattempts.CodeProviderRejected.String()
	}
	three := signInProblem(server, since, last, time.Time{}, mcpconnectionattempts.FamilyClaudeCode, mcpconnectionattempts.FamilyCursor, mcpconnectionattempts.FamilyCodexCLI)
	three.SinceStart = mcpconnectionattempts.StartEarliestSeen
	spread := signInProblem(server, since, last, answered, mcpconnectionattempts.FamilyClaudeCode)
	spread.Episodes = append(spread.Episodes, signInProblem(uuid.New(), since, last, answered, mcpconnectionattempts.FamilyClaudeCode).Episodes...)
	unnamed := signInProblem(server, since, last, answered, mcpconnectionattempts.FamilyClaudeCode, mcpconnectionattempts.FamilyOther)
	gateway := signInProblem(server, since, last, answered, mcpconnectionattempts.FamilyClaudeCode)
	appVersion := signInProblem(server, since, last, answered, mcpconnectionattempts.FamilyCursor, mcpconnectionattempts.FamilyCursor)
	appVersion.Rule, appVersion.Scope = problems.RuleSameAppVersion, problems.Scope{Kind: problems.ScopeAppVersion, Key: mcpconnectionattempts.FamilyCursor + "@2.0.1"}
	appVersion.Part, appVersion.SharedApp = mcpconnectionattempts.PartAppSignIn, problems.App{Family: mcpconnectionattempts.FamilyCursor, Version: "2.0.1"}
	twoApps := signInProblem(server, since, last, answered, mcpconnectionattempts.FamilyClaudeCode, mcpconnectionattempts.FamilyCursor)
	twoApps.Rule, twoApps.Scope, twoApps.Part, twoApps.SharedApp = appVersion.Rule, appVersion.Scope, appVersion.Part, appVersion.SharedApp
	gateway.Episodes[0].ServerKind, gateway.Episodes[0].ServerID, gateway.Episodes[0].MemberID = "meta", uuid.NewString(), server.String()

	f.logProject(t.Context(), problemalerts.Project{
		OrganizationID: org, OrganizationSlug: "acme", ProjectID: project, ProjectSlug: "default", AccountType: "enterprise",
		Problems: []problems.Problem{two, three, spread, gateway, unnamed, appVersion, twoApps}, Grouped: problems.Grouped{Problems: nil},
	})
	got := f.reported(org)
	require.Len(t, got, 7)
	byKey := map[any]map[string]any{}
	for _, line := range got {
		byKey[key(line)] = line
	}

	line := byKey[two.ID]
	slug, ok := line[string(attr.McpServerSlugKey)].(string)
	require.True(t, ok)
	require.NotEqual(t, server.String(), slug, "the server's own slug")
	require.Equal(t, "acme / default / "+slug, line[string(attr.ConnectionProblemWhereKey)])
	require.Equal(t, provider, line[string(attr.ConnectionProblemSignInProviderKey)])
	require.Equal(t, []any{"Claude Code", "Cursor"}, line[string(attr.ConnectionProblemAppsKey)])
	lastSuccess := answered.UTC().Format(attr.ConnectionProblemTimeLayout)
	require.Equal(t, lastSuccess, line[string(attr.ConnectionProblemLastSuccessAtKey)])
	require.Equal(t, "provider now: "+provider+" · Claude Code, Cursor · last success "+lastSuccess, line[string(attr.ConnectionProblemDetailsKey)])
	summary, ok := line[string(attr.ConnectionProblemSummaryKey)].(string)
	require.True(t, ok)
	require.Contains(t, summary, slug, "named by slug")
	require.NotContains(t, summary, "Linear", "never by its display name")
	require.Equal(t, "2 people can't connect to `"+slug+"` · project `default` · on Claude Code, Cursor", line[string(attr.ConnectionProblemTitleKey)], "no organization: the post's title has it")
	require.Equal(t, "Cause: connecting to the service fails. The server or the service rejected the person's saved access.", line[string(attr.ConnectionProblemTextKey)], "everyone shares one reason on one server")
	require.Equal(t, "Fix: each person (reconnect; if it keeps happening, ask your admin) · sign-in provider `"+provider+"`", line[string(attr.ConnectionProblemContextKey)], "the catalog's whole next step")
	clock := `(?:[A-Z][a-z]{2} \d{1,2} (?:\d{4} )?)?\d{2}:\d{2}`
	require.Regexp(t, `^Since [A-Z][a-z]{2} \d{1,2} (?:\d{4} )?\d{2}:\d{2} UTC \(3h\) · last failure `+clock+` · server last answered anyone `+clock+`$`, line[string(attr.ConnectionProblemTimesKey)], "answered after the last failure")

	line = byKey[three.ID]
	require.Equal(t, "3 people can't connect to `"+slug+"` · project `default`", line[string(attr.ConnectionProblemTitleKey)], "three apps say nothing about which is at fault")
	require.Equal(t, "Cause: connecting to the service fails.", line[string(attr.ConnectionProblemTextKey)], "no reason was recorded, so no cause")
	require.NotContains(t, line, string(attr.ConnectionProblemAppsKey), "three apps say nothing about which is at fault")
	require.NotContains(t, line, string(attr.ConnectionProblemLastSuccessAtKey), "never answered")
	require.Equal(t, "provider now: "+provider, line[string(attr.ConnectionProblemDetailsKey)])
	require.Equal(t, "Fix: the service provider, via their admin · sign-in provider `"+provider+"`", line[string(attr.ConnectionProblemContextKey)])
	require.Regexp(t, `^Since .+ UTC or earlier \(3h\+\) · last failure `+clock+`$`, line[string(attr.ConnectionProblemTimesKey)], "never answered: no state")
	require.Equal(t, since.UTC().Format(attr.ConnectionProblemTimeLayout)+" or earlier", line[string(attr.ConnectionProblemFirstFailureAtKey)], "its start was not read")

	line = byKey[spread.ID]
	require.Equal(t, "acme / default", line[string(attr.ConnectionProblemWhereKey)], "on more than one server")
	require.Equal(t, "1 person can't connect to `"+slug+"` · project `default` · all on Claude Code", line[string(attr.ConnectionProblemTitleKey)], "the headline's scope, and still the project")
	require.Regexp(t, `last failure `+clock+`$`, line[string(attr.ConnectionProblemTimesKey)], "on more than one server: no state")
	require.NotContains(t, line, string(attr.McpServerSlugKey))
	require.NotContains(t, line, string(attr.ConnectionProblemLastSuccessAtKey))

	require.NotContains(t, byKey[unnamed.ID], string(attr.ConnectionProblemAppsKey), "an app with no display name")

	line = byKey[appVersion.ID]
	require.Equal(t, "2 people on Cursor 2.0.1 can't sign in · project `default` · on `"+slug+"`", line[string(attr.ConnectionProblemTitleKey)], "the headline names the app, not the server")

	line = byKey[twoApps.ID]
	require.Equal(t, "2 people on Cursor 2.0.1 can't sign in · project `default` · on `"+slug+"` · on Claude Code, Cursor", line[string(attr.ConnectionProblemTitleKey)], "an app the headline does not name")
	require.Equal(t, []any{"Claude Code", "Cursor"}, line[string(attr.ConnectionProblemAppsKey)])

	line = byKey[gateway.ID]
	require.Equal(t, "acme / default / "+slug, line[string(attr.ConnectionProblemWhereKey)])
	require.NotContains(t, line, string(attr.ConnectionProblemLastSuccessAtKey), "a gateway's answer may be another member's")
}

// When nothing can be read the line is still written, with ids for slugs, so the monitor still groups it.
func TestLog_WritesTheLineWhenNamesCannotBeRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	server, _ := f.liveServer(org, project, "notion-"+uuid.NewString()[:8], "Notion")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	problem := signInProblem(server, f.at.Add(-2*time.Hour), f.at.Add(-time.Hour), time.Time{}, "")
	f.logProject(ctx, problemalerts.Project{
		OrganizationID: org, OrganizationSlug: "", ProjectID: project, ProjectSlug: "", AccountType: "enterprise",
		Problems: []problems.Problem{problem}, Grouped: problems.Grouped{Problems: nil},
	})
	got := f.reported(org)
	require.Len(t, got, 1)
	line := got[0]
	require.Equal(t, org, line[string(attr.OrganizationSlugKey)])
	require.Equal(t, project.String(), line[string(attr.ProjectSlugKey)])
	require.Equal(t, server.String(), line[string(attr.McpServerSlugKey)])
	require.Equal(t, org+" / "+project.String()+" / "+server.String(), line[string(attr.ConnectionProblemWhereKey)])
	require.NotEmpty(t, line[string(attr.ConnectionProblemSummaryKey)], "worded generically")
	require.Equal(t, "1 person can't connect to an MCP server · project `"+project.String()+"` · on `"+server.String()+"`", line[string(attr.ConnectionProblemTitleKey)], "a known server is never dropped")
	require.Equal(t, "Cause: connecting to the service fails.", line[string(attr.ConnectionProblemTextKey)])
	require.NotEmpty(t, line[string(attr.ConnectionProblemTimesKey)])
	require.Equal(t, "Fix: the service provider, via their admin", line[string(attr.ConnectionProblemContextKey)], "always written")
	for _, absent := range []string{string(attr.ConnectionProblemSignInProviderKey), string(attr.ConnectionProblemAppsKey), string(attr.ConnectionProblemDetailsKey)} {
		require.NotContains(t, line, absent)
	}
}

// A display name is free text a customer sets: no attribute of the line carries it.
func TestLog_NeverWritesTheServerDisplayName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	display := "*Pay* <!channel> `now`\n| [link](https://example.com) _x_"
	server, _ := f.liveServer(org, project, "billing-"+uuid.NewString()[:8], display)
	problem := signInProblem(server, f.at.Add(-2*time.Hour), f.at.Add(-time.Hour), f.at.Add(-30*time.Minute), mcpconnectionattempts.FamilyClaudeCode, mcpconnectionattempts.FamilyCursor)

	f.logProject(t.Context(), problemalerts.Project{
		OrganizationID: org, OrganizationSlug: "acme", ProjectID: project, ProjectSlug: "default", AccountType: "enterprise",
		Problems: []problems.Problem{problem}, Grouped: problems.Grouped{Problems: nil},
	})
	got := f.reported(org)
	require.Len(t, got, 1)
	slug, ok := got[0][string(attr.McpServerSlugKey)].(string)
	require.True(t, ok)
	require.Contains(t, got[0][string(attr.ConnectionProblemSummaryKey)], slug)
	raw, err := json.Marshal(got[0])
	require.NoError(t, err)
	for _, part := range []string{"Pay", "<!channel>", "`now`", "example.com", "_x_"} {
		require.NotContains(t, string(raw), part)
	}
	require.Contains(t, got[0][string(attr.ConnectionProblemTitleKey)], slug)
	for _, k := range []attribute.Key{attr.ConnectionProblemSummaryKey, attr.ConnectionProblemWhereKey, attr.ConnectionProblemDetailsKey, attr.ConnectionProblemTitleKey, attr.ConnectionProblemTextKey, attr.ConnectionProblemTimesKey, attr.ConnectionProblemContextKey} {
		value, ok := got[0][string(k)].(string)
		require.True(t, ok, k)
		require.NotContains(t, value, "\n", k)
	}
}

// The alert prints these lines raw: a sign-in host an organization sets cannot mention a channel or add a link.
func TestLog_EscapesSlackMarkupInPrintedLines(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	one, _ := f.liveServer(org, project, "first-"+uuid.NewString()[:8], "First")
	other, _ := f.liveServer(org, project, "second-"+uuid.NewString()[:8], "Second")
	problem := signInProblem(one, f.at.Add(-2*time.Hour), f.at.Add(-time.Hour), time.Time{}, mcpconnectionattempts.FamilyClaudeCode)
	problem.Episodes = append(problem.Episodes, signInProblem(other, f.at.Add(-2*time.Hour), f.at.Add(-time.Hour), time.Time{}, mcpconnectionattempts.FamilyCursor).Episodes...)
	problem.Rule, problem.Scope = problems.RuleSameService, problems.Scope{Kind: problems.ScopeService, Key: "https://<!channel>&<https://example.com|x>"}

	f.logProject(t.Context(), problemalerts.Project{
		OrganizationID: org, OrganizationSlug: "acme", ProjectID: project, ProjectSlug: "default", AccountType: "enterprise",
		Problems: []problems.Problem{problem}, Grouped: problems.Grouped{Problems: nil},
	})
	got := f.reported(org)
	require.Len(t, got, 1)
	title, ok := got[0][string(attr.ConnectionProblemTitleKey)].(string)
	require.True(t, ok)
	require.Contains(t, title, "&lt;!channel&gt;", "escaped, still readable")
	for _, k := range []attribute.Key{attr.ConnectionProblemTitleKey, attr.ConnectionProblemTextKey, attr.ConnectionProblemTimesKey, attr.ConnectionProblemContextKey} {
		if value, ok := got[0][string(k)].(string); ok {
			require.NotContains(t, value, "<", k)
			require.NotContains(t, value, ">", k)
		}
	}
}

// countingDB counts the queries run through it.
type countingDB struct {
	*pgxpool.Pool
	queries atomic.Int32
}

func (c *countingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries.Add(1)
	return c.Pool.Query(ctx, sql, args...) //nolint:glint,wrapcheck // notestingrawsql: passes generated SQLc queries through to count them.
}

// Providers of every server come from one query, however many servers fail, even when one was deleted.
func TestSignInProviders_ReadsEveryServerInOneQuery(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	var problemsOn []problems.Problem
	var want []string
	for i := range 5 {
		server, provider := f.liveServer(org, project, fmt.Sprintf("server-%d-%s", i, uuid.NewString()[:8]), "Server")
		problemsOn = append(problemsOn, signInProblem(server, f.at.Add(-2*time.Hour), f.at.Add(-time.Hour), time.Time{}, mcpconnectionattempts.FamilyClaudeCode))
		want = append(want, provider)
	}
	problemsOn = append(problemsOn, signInProblem(uuid.New(), f.at.Add(-2*time.Hour), f.at.Add(-time.Hour), time.Time{}, mcpconnectionattempts.FamilyClaudeCode))

	db := &countingDB{Pool: f.db}
	got, err := problemalerts.SignInProviders(t.Context(), db, problemalerts.Project{
		OrganizationID: org, OrganizationSlug: "", ProjectID: project, ProjectSlug: "", AccountType: "enterprise",
		Problems: problemsOn, Grouped: problems.Grouped{Problems: nil},
	})
	require.NoError(t, err)
	require.Equal(t, int32(2), db.queries.Load(), "servers, then the global providers")
	for i, provider := range want {
		require.Equal(t, provider, got[i].Slug)
	}
	require.Empty(t, got[len(want)].Slug, "a server that is gone")
}
