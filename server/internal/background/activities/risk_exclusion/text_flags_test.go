package risk_exclusion_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities/risk_exclusion"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// Postgres findings no longer store the matched text, so an active exact or
// regex exclusion keeps the Postgres flags it already set, and only disabling
// it clears them.
func TestReconcile_ActiveTextExclusionKeepsPostgresFlags(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn := cloneDB(t)
	tenant := seedTenant(t, conn)
	chConn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	reconcile := newReconcile(t, conn, chrepo.New(chConn))
	pgRepo := riskrepo.New(conn)

	policy, err := pgRepo.CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{
		ID:             uuid.Must(uuid.NewV7()),
		ProjectID:      tenant.projectID,
		OrganizationID: tenant.orgID,
		Name:           "policy",
		PolicyType:     "standard",
		Sources:        []string{"gitleaks"},
		CustomRuleIds:  []string{},
		Enabled:        true,
		Action:         "flag",
		AudienceType:   "everyone",
		AutoName:       true,
	})
	require.NoError(t, err)
	chatID, err := chatrepo.New(conn).UpsertChat(ctx, chatrepo.UpsertChatParams{
		ID:             uuid.Must(uuid.NewV7()),
		ProjectID:      tenant.projectID,
		OrganizationID: tenant.orgID,
	})
	require.NoError(t, err)
	messageID, err := testrepo.New(conn).InsertChatMessage(ctx, testrepo.InsertChatMessageParams{
		ChatID:    chatID,
		ProjectID: uuid.NullUUID{UUID: tenant.projectID, Valid: true},
		Role:      "user",
		Content:   "hello",
	})
	require.NoError(t, err)
	findingID, err := testrepo.New(conn).SeedRiskResultFixture(ctx, testrepo.SeedRiskResultFixtureParams{
		ProjectID:      tenant.projectID,
		OrganizationID: tenant.orgID,
		RiskPolicyID:   policy.ID,
		ChatMessageID:  uuid.NullUUID{UUID: messageID, Valid: true},
		Source:         "gitleaks",
		RuleID:         conv.ToPGText("secret.github_pat"),
		StartPos:       pgtype.Int4{},
		EndPos:         pgtype.Int4{},
	})
	require.NoError(t, err)

	excludedBy := func() uuid.NullUUID {
		rows, err := pgRepo.GetRiskResultsByIDs(ctx, riskrepo.GetRiskResultsByIDsParams{ProjectID: tenant.projectID, Ids: []uuid.UUID{findingID}})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return rows[0].ExcludedExclusionID
	}
	update := func(id uuid.UUID, matchType, value string, source pgtype.Text, enabled bool) {
		_, err := pgRepo.UpdateRiskExclusion(ctx, riskrepo.UpdateRiskExclusionParams{
			ID: id, ProjectID: tenant.projectID, RiskPolicyID: uuid.NullUUID{},
			MatchType: matchType, MatchValue: value,
			RuleIDFilter: pgtype.Text{}, SourceFilter: source, Enabled: enabled,
		})
		require.NoError(t, err)
	}
	run := func(id uuid.UUID) {
		require.NoError(t, runReconcile(t, reconcile, risk_exclusion.ReconcileArgs{ProjectID: tenant.projectID, ExclusionID: id, WindowDays: 0}))
	}

	exclusion, err := pgRepo.CreateRiskExclusion(ctx, riskrepo.CreateRiskExclusionParams{
		ProjectID: tenant.projectID, OrganizationID: tenant.orgID, RiskPolicyID: uuid.NullUUID{},
		MatchType: "rule_id", MatchValue: "secret.github_pat",
		RuleIDFilter: pgtype.Text{}, SourceFilter: pgtype.Text{}, Enabled: true,
	})
	require.NoError(t, err)
	run(exclusion.ID)
	require.Equal(t, exclusion.ID, excludedBy().UUID)

	update(exclusion.ID, "exact", "ghp_example", pgtype.Text{}, true)
	run(exclusion.ID)
	require.Equal(t, exclusion.ID, excludedBy().UUID, "an active exact exclusion keeps its flag")

	update(exclusion.ID, "exact", "ghp_example", pgtype.Text{}, false)
	run(exclusion.ID)
	require.False(t, excludedBy().Valid, "disabling clears the flag")

	other, err := pgRepo.CreateRiskExclusion(ctx, riskrepo.CreateRiskExclusionParams{
		ProjectID: tenant.projectID, OrganizationID: tenant.orgID, RiskPolicyID: uuid.NullUUID{},
		MatchType: "rule_id", MatchValue: "secret.github_pat",
		RuleIDFilter: pgtype.Text{}, SourceFilter: pgtype.Text{}, Enabled: true,
	})
	require.NoError(t, err)
	run(other.ID)
	require.Equal(t, other.ID, excludedBy().UUID)

	update(other.ID, "exact", "ghp_example", conv.ToPGText("prompt_injection"), true)
	run(other.ID)
	require.False(t, excludedBy().Valid, "narrowing the scope clears flags outside it")
}
