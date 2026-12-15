package problemalerts_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
	healthrepo "github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type fixture struct {
	t   *testing.T
	ch  driver.Conn
	db  *pgxpool.Pool
	at  time.Time
	out *syncBuffer
}

// syncBuffer collects the sweeper's log lines across its goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	return n, err //nolint:wrapcheck // a buffer write
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ch, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	at := time.Now().UTC()
	return &fixture{t: t, ch: ch, db: db, at: at, out: &syncBuffer{}}
}

// project creates a live project in a new organization of the tier, with logs on when logs is set.
func (f *fixture) project(tier string, logs bool) (string, uuid.UUID) {
	f.t.Helper()
	return f.projectIn("org-"+uuid.NewString(), tier, logs)
}

func (f *fixture) projectIn(org, tier string, logs bool) (string, uuid.UUID) {
	f.t.Helper()
	q := testrepo.New(f.db)
	trial := pgtype.Timestamptz{Time: f.at, InfinityModifier: pgtype.Finite, Valid: true}
	require.NoError(f.t, q.CreateOrganizationMetadataFixture(f.t.Context(), testrepo.CreateOrganizationMetadataFixtureParams{
		ID: org, Name: org, Slug: org, GramAccountType: tier, WorkosID: pgtype.Text{}, Whitelisted: false,
		FreeTrialStartedAt: trial, FreeTrialEndsAt: trial, DisabledAt: pgtype.Timestamptz{}, CreatedAt: pgtype.Timestamptz{},
	}))
	project, err := q.CreateProjectFixture(f.t.Context(), testrepo.CreateProjectFixtureParams{ID: uuid.New(), Name: "p", Slug: "p-" + uuid.NewString()[:8], OrganizationID: org})
	require.NoError(f.t, err)
	if logs {
		// Logs were turned on before every failure written.
		require.NoError(f.t, healthrepo.New(f.db).TurnLogsOnFixture(f.t.Context(), healthrepo.TurnLogsOnFixtureParams{OrganizationID: org, CreatedAt: pgtype.Timestamptz{Time: f.at.Add(-48 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true}}))
	}
	return org, project
}

// fail writes a rejected saved key, which an administrator fixes with no grace, for a new person on the server, opened at.
func (f *fixture) fail(org string, project, server uuid.UUID, at time.Time) urn.SessionSubject {
	f.t.Helper()
	p := urn.NewUserSubject("user-" + uuid.NewString())
	f.failAs(p, org, project, server, at)
	return p
}

// failAs writes the same failure for p.
func (f *fixture) failAs(p urn.SessionSubject, org string, project, server uuid.UUID, at time.Time) {
	f.t.Helper()
	scope := mcpconnectionattempts.ServerScope(org, project, server, mcpconnectionattempts.AppDCR)
	row, err := mcpconnectionattempts.RowAt(mcpconnectionattempts.AttemptAt(uuid.New(), at, scope), mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeStaticKeyRejected, true, at, mcpconnectionattempts.Subject(&p))
	require.NoError(f.t, err)
	require.NoError(f.t, mcpconnectionattempts.AppendRows(f.t.Context(), f.ch, []mcpconnectionattempts.Row{row}))
}

// served records the server answering p's app at at.
func (f *fixture) served(org string, project, server uuid.UUID, p urn.SessionSubject, at time.Time) {
	f.t.Helper()
	require.NoError(f.t, f.ch.Exec(f.t.Context(), `INSERT INTO mcp_connection_last_served (
		organization_id, project_id, server_kind, server_id, member_id, subject_urn,
		app_key, client_family, remote_session_client_id, last_served_at, last_answered_at)
		VALUES (?, ?, 'mcp', ?, '', ?, ?, '', '', ?, ?)`,
		org, project, server.String(), p.String(), mcpconnectionattempts.AppDCR.String(), at, at))
}

func (f *fixture) run(at time.Time, logsEnabled func(context.Context, string) (bool, error)) problemalerts.Result {
	f.t.Helper()
	logger := slog.New(slog.NewJSONHandler(f.out, &slog.HandlerOptions{Level: slog.LevelInfo}))
	res, err := problemalerts.NewReader(logger, f.ch, f.db, logsEnabled).Run(f.t.Context(), at, nil)
	require.NoError(f.t, err)
	return res
}

// reported are the new problem lines logged for the organization so far.
func (f *fixture) reported(org string) []map[string]any {
	f.t.Helper()
	f.out.mu.Lock()
	defer f.out.mu.Unlock()
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(f.out.buf.Bytes()))
	for scanner.Scan() {
		var line map[string]any
		require.NoError(f.t, json.Unmarshal(scanner.Bytes(), &line))
		if line["msg"] == problemalerts.Message && line[string(attr.OrganizationIDKey)] == org {
			out = append(out, line)
		}
	}
	return out
}

// summaries are the run summaries logged so far.
func (f *fixture) summaries() []map[string]any {
	f.t.Helper()
	f.out.mu.Lock()
	defer f.out.mu.Unlock()
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(f.out.buf.Bytes()))
	for scanner.Scan() {
		var line map[string]any
		require.NoError(f.t, json.Unmarshal(scanner.Bytes(), &line))
		if line["msg"] == problemalerts.SummaryMessage {
			out = append(out, line)
		}
	}
	return out
}

func key(line map[string]any) any { return line[string(attr.ConnectionProblemKeyKey)] }

// A listed problem is logged on every run with the same key, its tier and no person.
func TestRun_LogsAListedProblemOnEveryRunWithTheSameKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	server := uuid.New()
	f.fail(org, project, server, f.at.Add(-3*time.Hour))
	f.fail(org, project, server, f.at.Add(-time.Hour))

	res := f.run(f.at, mcpconnectionattemptstest.LogsOn)
	got := f.reported(org)
	require.Len(t, got, 1)
	line := got[0]
	require.Equal(t, "INFO", line["level"])
	require.Equal(t, project.String(), line[string(attr.ProjectIDKey)])
	require.Equal(t, server.String(), line[string(attr.McpServerIDKey)])
	require.Equal(t, "enterprise", line[string(attr.OrganizationAccountTypeKey)])
	require.Equal(t, "same_server", line[string(attr.ConnectionProblemRuleKey)])
	require.Equal(t, "server", line[string(attr.ConnectionProblemScopeKey)])
	require.Equal(t, mcpconnectionattempts.CodeStaticKeyRejected.String(), line[string(attr.ConnectionReasonKey)])
	require.Equal(t, string(mcpconnectionattempts.WhoAdmin), line[string(attr.ConnectionWhoFixesKey)])
	require.InDelta(t, 2, line[string(attr.ConnectionProblemPeopleKey)], 0)
	require.NotEmpty(t, key(line))
	require.Equal(t, org, line[string(attr.OrganizationSlugKey)])
	projectSlug, ok := line[string(attr.ProjectSlugKey)].(string)
	require.True(t, ok)
	require.True(t, strings.HasPrefix(projectSlug, "p-"), "the project's slug, not its id")
	require.Equal(t, server.String(), line[string(attr.McpServerSlugKey)], "a server that is not live has no slug: its id stands in")
	require.Equal(t, org+" / "+projectSlug+" / "+server.String(), line[string(attr.ConnectionProblemWhereKey)])
	require.NotEmpty(t, line[string(attr.ConnectionProblemSummaryKey)])
	require.Equal(t, f.at.Add(-3*time.Hour).UTC().Format(attr.ConnectionProblemTimeLayout)+" or earlier", line[string(attr.ConnectionProblemFirstFailureAtKey)], "nothing read shows the server working before")
	require.Equal(t, f.at.Add(-time.Hour).UTC().Format(attr.ConnectionProblemTimeLayout), line[string(attr.ConnectionProblemLastFailureAtKey)])
	for _, absent := range []attribute.Key{attr.ConnectionProblemLastSuccessAtKey, attr.ConnectionProblemSignInProviderKey, attr.ConnectionProblemAppsKey, attr.ConnectionProblemDetailsKey} {
		require.NotContains(t, line, string(absent), "nothing known, so left off")
	}
	require.GreaterOrEqual(t, res.Reported, 1)
	raw, err := json.Marshal(line)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "user", "no person is named")

	f.run(f.at.Add(time.Hour), mcpconnectionattemptstest.LogsOn)
	got = f.reported(org)
	require.Len(t, got, 2, "still listed, so logged again")
	require.Equal(t, key(got[0]), key(got[1]))
	require.Len(t, f.summaries(), 2, "every run writes its summary")
}

// Two problems in one project have different keys; a one-person problem's key names no one.
func TestRun_KeysTellProblemsApart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	a, b, alone := uuid.New(), uuid.New(), uuid.New()
	for _, server := range []uuid.UUID{a, b} {
		f.fail(org, project, server, f.at.Add(-2*time.Hour))
		f.fail(org, project, server, f.at.Add(-time.Hour))
	}
	person := f.fail(org, project, alone, f.at.Add(-30*time.Hour))
	f.failAs(person, org, project, alone, f.at.Add(-time.Hour))

	f.run(f.at, mcpconnectionattemptstest.LogsOn)
	byRule := map[string][]any{}
	for _, line := range f.reported(org) {
		rule, ok := line[string(attr.ConnectionProblemRuleKey)].(string)
		require.True(t, ok)
		byRule[rule] = append(byRule[rule], key(line))
	}
	require.Len(t, byRule["same_server"], 2)
	require.NotEqual(t, byRule["same_server"][0], byRule["same_server"][1])
	require.Equal(t, []any{problemalerts.OnePersonKey}, byRule["one_person"])
}

// A problem whose people work again is no longer logged.
func TestRun_StopsLoggingAClearedProblem(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.project("enterprise", true)
	server := uuid.New()
	a := f.fail(org, project, server, f.at.Add(-3*time.Hour))
	f.fail(org, project, server, f.at.Add(-2*time.Hour))

	f.run(f.at, mcpconnectionattemptstest.LogsOn)
	require.Len(t, f.reported(org), 1)

	f.served(org, project, server, a, f.at.Add(time.Minute))
	f.run(f.at.Add(time.Hour), mcpconnectionattemptstest.LogsOn)
	require.Len(t, f.reported(org), 1, "one person left failing is no group")
}

// The demo organization's made-up failures never reach staff alerting.
func TestRun_LeavesOutTheDemoOrganization(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	org, project := f.projectIn(mcpconnectionattempts.ExcludedOrganizations()[0], "enterprise", true)
	server := uuid.New()
	f.fail(org, project, server, f.at.Add(-2*time.Hour))
	f.fail(org, project, server, f.at.Add(-time.Hour))

	f.run(f.at, mcpconnectionattemptstest.LogsOn)
	require.Empty(t, f.reported(org))
}

// One project's failed read does not stop the others; an organization with logs off is not read.
func TestRun_AFailedProjectDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	brokenOrg, brokenProject := f.project("enterprise", true)
	okOrg, okProject := f.project("free", true)
	offOrg, offProject := f.project("enterprise", false)
	for _, p := range []struct {
		org     string
		project uuid.UUID
	}{{brokenOrg, brokenProject}, {okOrg, okProject}, {offOrg, offProject}} {
		server := uuid.New()
		f.fail(p.org, p.project, server, f.at.Add(-2*time.Hour))
		f.fail(p.org, p.project, server, f.at.Add(-time.Hour))
	}

	res := f.run(f.at, func(_ context.Context, org string) (bool, error) {
		if org == brokenOrg {
			return false, errors.New("feature store unavailable")
		}
		return true, nil
	})
	require.Positive(t, res.Failed)
	require.Positive(t, res.LogsOff)
	require.Empty(t, f.reported(brokenOrg))
	got := f.reported(okOrg)
	require.Len(t, got, 1)
	require.Equal(t, "free", got[0][string(attr.OrganizationAccountTypeKey)])
	require.Empty(t, f.reported(offOrg), "logs off: its connections are not shown, so not logged")
}
