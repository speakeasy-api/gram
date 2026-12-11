package riskfindingattribution

import (
	"bytes"
	"context"
	"log"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	directoryrepo "github.com/speakeasy-api/gram/server/internal/directory/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{
		Postgres:   true,
		Redis:      false,
		ClickHouse: true,
		Temporal:   false,
		Presidio:   false,
	})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
	}

	infra = res

	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
	}

	os.Exit(code)
}

// tenant is a seeded organization and project in a per-test Postgres clone,
// with a chat whose user has an email and a live assistant link, plus a
// ClickHouse connection. Every test seeds its own organization id, so tests
// sharing the ClickHouse container never see each other's rows.
type tenant struct {
	pool        *pgxpool.Pool
	ch          clickhouse.Conn
	orgID       string
	projectID   uuid.UUID
	policyID    string
	chatID      uuid.UUID
	assistantID uuid.UUID
	userID      string
	userEmail   string
}

func seedTenant(t *testing.T) *tenant {
	t.Helper()
	ctx := t.Context()

	pool, err := infra.CloneTestDatabase(t, "riskfindingattribution")
	require.NoError(t, err)
	ch, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)

	orgID := "org_" + uuid.NewString()
	now := time.Now().UTC()
	require.NoError(t, testrepo.New(pool).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID:                 orgID,
		Name:               "attribution test org",
		Slug:               "attribution-" + uuid.NewString()[:8],
		GramAccountType:    "free",
		Whitelisted:        true,
		FreeTrialStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		FreeTrialEndsAt:    pgtype.Timestamptz{Time: now.AddDate(0, 0, 14), Valid: true},
	}))

	project, err := projectsrepo.New(pool).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "attribution",
		Slug:           "attribution",
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	userID := "user_" + uuid.NewString()
	userEmail := "person-" + uuid.NewString()[:8] + "@example.com"
	_, err = usersrepo.New(pool).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID:          userID,
		Email:       userEmail,
		DisplayName: "Test Person",
		PhotoUrl:    pgtype.Text{},
		Admin:       false,
	})
	require.NoError(t, err)

	_, err = directoryrepo.New(pool).UpsertDirectoryUser(ctx, directoryrepo.UpsertDirectoryUserParams{
		OrganizationID:        orgID,
		UserID:                conv.ToPGText(userID),
		WorkosDirectoryUserID: "directory_user_" + uuid.NewString(),
		Email:                 conv.ToPGText(userEmail),
		Attributes:            []byte(`{"department_name":"Platform"}`),
		WorkosCreatedAt:       pgtype.Timestamptz{Time: now, Valid: true},
		WorkosUpdatedAt:       pgtype.Timestamptz{Time: now, Valid: true},
		WorkosLastEventID:     conv.ToPGText("event_" + uuid.NewString()),
	})
	require.NoError(t, err)

	queries := riskrepo.New(pool)
	chatID, err := queries.CreateChatForTest(ctx, riskrepo.CreateChatForTestParams{
		ProjectID:      project.ID,
		OrganizationID: orgID,
		UserID:         conv.ToPGText(userID),
		ExternalUserID: conv.ToPGText("external-" + userID),
	})
	require.NoError(t, err)

	assistantID, err := queries.CreateAssistantForTest(ctx, riskrepo.CreateAssistantForTestParams{
		ProjectID:      project.ID,
		OrganizationID: orgID,
		Name:           "attribution assistant",
	})
	require.NoError(t, err)
	_, err = queries.CreateAssistantThreadForTest(ctx, riskrepo.CreateAssistantThreadForTestParams{
		AssistantID:   assistantID,
		ProjectID:     project.ID,
		CorrelationID: uuid.NewString(),
		ChatID:        chatID,
	})
	require.NoError(t, err)

	return &tenant{
		pool:        pool,
		ch:          ch,
		orgID:       orgID,
		projectID:   project.ID,
		policyID:    uuid.NewString(),
		chatID:      chatID,
		assistantID: assistantID,
		userID:      userID,
		userEmail:   userEmail,
	}
}

// newMessage seeds a message in the tenant's chat with no user of its own,
// so attribution falls back to the chat's user, stamped with createdAt and a
// raw source the writer canonicalizes.
func (tn *tenant) newMessage(t *testing.T, createdAt time.Time) uuid.UUID {
	t.Helper()
	msgID, err := testrepo.New(tn.pool).SeedCapturedAgentChatMessageFixture(t.Context(), testrepo.SeedCapturedAgentChatMessageFixtureParams{
		ChatID:    tn.chatID,
		ProjectID: uuid.NullUUID{UUID: tn.projectID, Valid: true},
		Role:      "user",
		Content:   "hello",
		Source:    conv.ToPGText("ClaudeCode"),
		CreatedAt: pgtype.Timestamptz{Time: createdAt, Valid: true},
	})
	require.NoError(t, err)
	return msgID
}

// findingRow is a scanner copy of a finding in the tenant's project, anchored
// to messageID, with no attribution: what the writer inserts when its
// attribution read misses. Times are whole seconds because the insert path
// binds created_at at second precision.
func (tn *tenant) findingRow(id uuid.UUID, messageID string, createdAt time.Time) chrepo.RiskFindingRow {
	return chrepo.RiskFindingRow{
		ID:               id,
		CreatedAt:        createdAt,
		OrganizationID:   tn.orgID,
		ProjectID:        tn.projectID.String(),
		ChatMessageID:    messageID,
		RiskPolicyID:     tn.policyID,
		RuleID:           "pii.email_address",
		Source:           "presidio",
		Category:         "pii",
		Tags:             []string{"pii"},
		MessageCreatedAt: createdAt,
		EventKind:        chrepo.EventKindFinding,
	}
}

func (tn *tenant) insert(t *testing.T, rows ...chrepo.RiskFindingRow) {
	t.Helper()
	// One insert per copy, so each copy gets a later inserted_at, as
	// redeliveries and state changes do.
	for _, row := range rows {
		require.NoError(t, chrepo.New(tn.ch).InsertRiskFindings(t.Context(), []chrepo.RiskFindingRow{row}))
	}
}

// copyAttribution is the attribution stamped on one stored copy.
type copyAttribution struct {
	ChatID           string
	UserID           string
	ExternalUserID   string
	AssistantID      string
	ChatSource       string
	Team             string
	UserEmail        string
	MessageCreatedAt time.Time
	EventKind        string
}

// copies returns every stored copy of a finding, oldest first.
func (tn *tenant) copies(t *testing.T, id uuid.UUID) []copyAttribution {
	t.Helper()
	rows, err := tn.ch.Query(t.Context(), `SELECT chat_id, user_id, external_user_id, assistant_id, toString(chat_source), toString(team), user_email, message_created_at, toString(event_kind)
FROM risk_findings WHERE organization_id = ? AND id = ? ORDER BY inserted_at`, tn.orgID, id)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	var out []copyAttribution
	for rows.Next() {
		var c copyAttribution
		require.NoError(t, rows.Scan(&c.ChatID, &c.UserID, &c.ExternalUserID, &c.AssistantID, &c.ChatSource, &c.Team, &c.UserEmail, &c.MessageCreatedAt, &c.EventKind))
		c.MessageCreatedAt = c.MessageCreatedAt.UTC()
		out = append(out, c)
	}
	require.NoError(t, rows.Err())
	return out
}

// findingState is one finding's merged risk_finding_states row.
type findingState struct {
	ID             uuid.UUID
	Live           uint8
	ChatSource     string
	Team           string
	UserEmail      string
	ExternalUserID string
	RuleID         string
}

// states merges the tenant's risk_finding_states rows per finding, the way
// analytics reads them.
func (tn *tenant) states(t *testing.T) map[uuid.UUID]findingState {
	t.Helper()
	rows, err := tn.ch.Query(t.Context(), `SELECT id, argMaxMerge(live), argMaxIfMerge(chat_source), argMaxIfMerge(team), argMaxIfMerge(user_email), argMaxIfMerge(external_user_id), argMaxIfMerge(rule_id)
FROM risk_finding_states WHERE organization_id = ? GROUP BY organization_id, project_id, id`, tn.orgID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	out := map[uuid.UUID]findingState{}
	for rows.Next() {
		var s findingState
		require.NoError(t, rows.Scan(&s.ID, &s.Live, &s.ChatSource, &s.Team, &s.UserEmail, &s.ExternalUserID, &s.RuleID))
		_, dup := out[s.ID]
		require.False(t, dup, "finding %s folds to more than one state", s.ID)
		out[s.ID] = s
	}
	require.NoError(t, rows.Err())
	return out
}

// deleteStates drops a finding's risk_finding_states rows.
func (tn *tenant) deleteStates(t *testing.T, id uuid.UUID) {
	t.Helper()
	ctx := clickhouse.Context(t.Context(), clickhouse.WithSettings(clickhouse.Settings{"mutations_sync": 2}))
	require.NoError(t, tn.ch.Exec(ctx, "ALTER TABLE risk_finding_states DELETE WHERE organization_id = ? AND id = ?", tn.orgID, id))
}

// rowCount counts the tenant's stored copies across every finding.
func (tn *tenant) rowCount(t *testing.T) uint64 {
	t.Helper()
	rows, err := tn.ch.Query(t.Context(), "SELECT count() FROM risk_findings WHERE organization_id = ?", tn.orgID)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var n uint64
	require.True(t, rows.Next())
	require.NoError(t, rows.Scan(&n))
	require.NoError(t, rows.Err())
	return n
}

// export runs Export over the tenant and returns its report and parsed CSV.
func (tn *tenant) export(t *testing.T, batchSize int) (ExportReport, []Record) {
	t.Helper()
	var buf bytes.Buffer
	w, err := NewWriter(&buf)
	require.NoError(t, err)
	report, err := Export(t.Context(), tn.ch, tn.pool, ExportParams{
		OrganizationID: tn.orgID,
		ProjectID:      "",
		Since:          nil,
		Until:          nil,
		BatchSize:      batchSize,
	}, w)
	require.NoError(t, err)
	records, err := ReadAll(&buf)
	require.NoError(t, err)
	return report, records
}

func recordByID(t *testing.T, records []Record, id uuid.UUID) Record {
	t.Helper()
	for _, r := range records {
		if r.ID == id {
			return r
		}
	}
	require.Failf(t, "record not found", "no csv record for finding %s", id)
	return Record{}
}
