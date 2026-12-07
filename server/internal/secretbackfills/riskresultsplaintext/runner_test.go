package riskresultsplaintext_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/secretbackfills/riskresultsplaintext"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

type tenant struct {
	pool      *pgxpool.Pool
	orgID     string
	projectID uuid.UUID
	policyID  uuid.UUID
	messageID uuid.UUID
}

func seedTenant(t *testing.T) *tenant {
	t.Helper()
	ctx := t.Context()
	pool := newTestDB(t)

	orgID := "org_" + uuid.NewString()
	now := time.Now().UTC()
	require.NoError(t, testrepo.New(pool).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID:                 orgID,
		Name:               "cleanup test org",
		Slug:               "cleanup-" + uuid.NewString()[:8],
		GramAccountType:    "free",
		Whitelisted:        true,
		FreeTrialStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		FreeTrialEndsAt:    pgtype.Timestamptz{Time: now.AddDate(0, 0, 14), Valid: true},
	}))
	project, err := projectsrepo.New(pool).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "cleanup",
		Slug:           "cleanup",
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	policy, err := riskrepo.New(pool).CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{
		ID:             uuid.Must(uuid.NewV7()),
		ProjectID:      project.ID,
		OrganizationID: orgID,
		Name:           "cleanup policy",
		PolicyType:     "standard",
		Sources:        []string{"presidio"},
		CustomRuleIds:  []string{},
		Enabled:        true,
		Action:         "flag",
		AudienceType:   "everyone",
		AutoName:       true,
	})
	require.NoError(t, err)
	chatID, err := chatrepo.New(pool).UpsertChat(ctx, chatrepo.UpsertChatParams{
		ID:             uuid.Must(uuid.NewV7()),
		ProjectID:      project.ID,
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	messageID, err := testrepo.New(pool).InsertChatMessage(ctx, testrepo.InsertChatMessageParams{
		ChatID:    chatID,
		ProjectID: uuid.NullUUID{UUID: project.ID, Valid: true},
		Role:      "user",
		Content:   "hello",
	})
	require.NoError(t, err)

	return &tenant{pool: pool, orgID: orgID, projectID: project.ID, policyID: policy.ID, messageID: messageID}
}

func (tn *tenant) finding(t *testing.T, source string, description, match pgtype.Text, spans []byte) uuid.UUID {
	t.Helper()
	return tn.findingWithRule(t, source, source+".rule", description, match, spans)
}

func (tn *tenant) findingWithRule(t *testing.T, source, ruleID string, description, match pgtype.Text, spans []byte) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	require.NoError(t, riskresultsplaintext.New(tn.pool).InsertRiskResultPlaintextFixture(t.Context(), riskresultsplaintext.InsertRiskResultPlaintextFixtureParams{
		ID:             id,
		ProjectID:      tn.projectID,
		OrganizationID: tn.orgID,
		RiskPolicyID:   tn.policyID,
		ChatMessageID:  uuid.NullUUID{UUID: tn.messageID, Valid: true},
		Source:         source,
		RuleID:         conv.ToPGText(ruleID),
		Description:    description,
		Match:          match,
		Spans:          spans,
	}))
	return id
}

func (tn *tenant) get(t *testing.T, id uuid.UUID) riskresultsplaintext.GetRiskResultPlaintextFixtureRow {
	t.Helper()
	row, err := riskresultsplaintext.New(tn.pool).GetRiskResultPlaintextFixture(t.Context(), id)
	require.NoError(t, err)
	return row
}

func TestRunClearsMatchedTextAndShadowMCPLocations(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	tn := seedTenant(t)
	secret := tn.finding(t, "gitleaks", conv.ToPGText("Generic API key"), conv.ToPGText("sk-test-123"), []byte(`[{"match":"sk-test-123"}]`))
	spansOnly := tn.finding(t, "presidio", conv.ToPGText("an email"), pgtype.Text{}, []byte(`[{"match":"a@example.test"}]`))
	shadow := tn.finding(t, "shadow_mcp", conv.ToPGText(`MCP server "s" is not Speakeasy-hosted (URL: https://s.example.test/x) (server: Docs)`), conv.ToPGText("https://s.example.test/x"), nil)
	clean := tn.finding(t, "presidio", conv.ToPGText("nothing to clear"), pgtype.Text{}, nil)
	nested := tn.finding(t, "shadow_mcp", conv.ToPGText(`MCP server is blocked by policy (URL: https://s.example.test/rpc) (server: https://s.example.test/rpc?token=x (server: staging))`), conv.ToPGText("https://s.example.test/rpc"), nil)
	urlLabel := tn.finding(t, "shadow_mcp", conv.ToPGText(`MCP server is blocked by policy (server: https://s.example.test/rpc(v1))`), pgtype.Text{}, nil)
	account := tn.findingWithRule(t, "account_identity", "identity.personal_account", conv.ToPGText(`Session authenticated with the personal AI account "a@example.test".`), conv.ToPGText("a@example.test"), nil)

	counts, err := riskresultsplaintext.Count(ctx, tn.pool, time.Minute)
	require.NoError(t, err)
	require.Equal(t, riskresultsplaintext.Counts{Plaintext: 5, ShadowMCPLocations: 3, AccountEmails: 1}, counts)
	require.Equal(t, "sk-test-123", tn.get(t, secret).Match.String, "counting writes nothing")

	// A past deadline stops after one page, and the walk continues from there.
	progress, err := riskresultsplaintext.Scrub(ctx, tn.pool, uuid.Nil, 2, time.Now())
	require.NoError(t, err)
	require.Equal(t, int64(2), progress.Scanned)
	require.NotEqual(t, uuid.Nil, progress.Next)
	scrubbed := progress.Scrubbed
	progress, err = riskresultsplaintext.Scrub(ctx, tn.pool, progress.Next, 2, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, int64(5), progress.Scanned)
	require.Equal(t, uuid.Nil, progress.Next, "the walk reached the end")
	require.Equal(t, int64(6), scrubbed+progress.Scrubbed)

	counts, err = riskresultsplaintext.Count(ctx, tn.pool, time.Minute)
	require.NoError(t, err)
	require.Equal(t, riskresultsplaintext.Counts{Plaintext: 0, ShadowMCPLocations: 0, AccountEmails: 0}, counts)

	require.Equal(t, "Session authenticated with a personal AI account.", tn.get(t, account).Description.String)
	require.Equal(t, "MCP server is blocked by policy", tn.get(t, urlLabel).Description.String)
	require.Equal(t, "MCP server is blocked by policy", tn.get(t, nested).Description.String)
	for _, id := range []uuid.UUID{secret, spansOnly, shadow, account} {
		row := tn.get(t, id)
		require.False(t, row.Match.Valid)
		require.Nil(t, row.Spans)
	}
	require.Equal(t, "Generic API key", tn.get(t, secret).Description.String)
	require.Equal(t, `MCP server "s" is not Speakeasy-hosted (server: Docs)`, tn.get(t, shadow).Description.String)
	require.Equal(t, "nothing to clear", tn.get(t, clean).Description.String)

	progress, err = riskresultsplaintext.Scrub(ctx, tn.pool, uuid.Nil, 2, time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Zero(t, progress.Scrubbed, "a second run has nothing left to do")
}
