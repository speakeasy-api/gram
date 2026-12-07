package admin

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/secretbackfills/riskresultsplaintext"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestRiskResultsPlaintextPreviewThenApply(t *testing.T) {
	t.Parallel()

	ctx, svc, db := newTestAdminService(t)
	ctx = withSecretBackfillOperator(ctx)
	findingID := seedPlaintextRiskResult(t, ctx, db)

	preview, err := svc.GetRiskResultsPlaintextCleanup(ctx, &gen.GetRiskResultsPlaintextCleanupPayload{})
	require.NoError(t, err)
	require.Equal(t, &gen.AdminRiskResultsPlaintextCleanup{Plaintext: 1, ShadowMcpLocations: 1, AccountEmails: 0}, preview)

	stored, err := riskresultsplaintext.New(db).GetRiskResultPlaintextFixture(ctx, findingID)
	require.NoError(t, err)
	require.True(t, stored.Match.Valid, "a preview writes nothing")

	run, err := svc.RunRiskResultsPlaintextCleanup(ctx, &gen.RunRiskResultsPlaintextCleanupPayload{AfterID: nil})
	require.NoError(t, err)
	require.Equal(t, &gen.AdminRiskResultsPlaintextCleanupRun{Scanned: 1, Scrubbed: 1, NextAfterID: nil}, run, "a small table finishes in one call")

	stored, err = riskresultsplaintext.New(db).GetRiskResultPlaintextFixture(ctx, findingID)
	require.NoError(t, err)
	require.False(t, stored.Match.Valid)
	require.Nil(t, stored.Spans)
	require.Equal(t, "Blocked an unapproved MCP server (server: docs)", stored.Description.String)

	preview, err = svc.GetRiskResultsPlaintextCleanup(ctx, &gen.GetRiskResultsPlaintextCleanupPayload{})
	require.NoError(t, err)
	require.Equal(t, &gen.AdminRiskResultsPlaintextCleanup{Plaintext: 0, ShadowMcpLocations: 0, AccountEmails: 0}, preview)

	run, err = svc.RunRiskResultsPlaintextCleanup(ctx, &gen.RunRiskResultsPlaintextCleanupPayload{AfterID: new(findingID.String())})
	require.NoError(t, err)
	require.Equal(t, &gen.AdminRiskResultsPlaintextCleanupRun{Scanned: 0, Scrubbed: 0, NextAfterID: nil}, run, "continuing past the last finding changes nothing")
}

func TestRiskResultsPlaintextNeedsAStaffOperator(t *testing.T) {
	t.Parallel()

	ctx, svc, _ := newTestAdminService(t)

	_, err := svc.RunRiskResultsPlaintextCleanup(ctx, &gen.RunRiskResultsPlaintextCleanupPayload{AfterID: nil})
	requireSecretBackfillCode(t, err, oops.CodeUnauthorized)
}

func TestRiskResultsPlaintextRefusesAnOverlappingRun(t *testing.T) {
	t.Parallel()

	ctx, svc, db := newTestAdminService(t)
	ctx = withSecretBackfillOperator(ctx)
	findingID := seedPlaintextRiskResult(t, ctx, db)

	// Another call holds the session lock on its own connection.
	other, err := db.Acquire(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, other.Hijack().Close(context.WithoutCancel(ctx))) })
	locked, err := repo.New(other).AdminTryLockSecretBackfillSession(ctx, secretBackfillRiskResultsPlaintext)
	require.NoError(t, err)
	require.True(t, locked)

	_, err = svc.RunRiskResultsPlaintextCleanup(ctx, &gen.RunRiskResultsPlaintextCleanupPayload{AfterID: nil})
	requireSecretBackfillCode(t, err, oops.CodeConflict)
	stored, err := riskresultsplaintext.New(db).GetRiskResultPlaintextFixture(ctx, findingID)
	require.NoError(t, err)
	require.True(t, stored.Match.Valid, "a refused run writes nothing")
}

func TestRiskResultsPlaintextReleasesItsLock(t *testing.T) {
	t.Parallel()

	ctx, svc, db := newTestAdminService(t)
	ctx = withSecretBackfillOperator(ctx)
	seedPlaintextRiskResult(t, ctx, db)

	_, err := svc.RunRiskResultsPlaintextCleanup(ctx, &gen.RunRiskResultsPlaintextCleanupPayload{AfterID: nil})
	require.NoError(t, err)

	other, err := db.Acquire(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, other.Hijack().Close(context.WithoutCancel(ctx))) })
	locked, err := repo.New(other).AdminTryLockSecretBackfillSession(ctx, secretBackfillRiskResultsPlaintext)
	require.NoError(t, err)
	require.True(t, locked, "a finished call releases its lock")
}

// seedPlaintextRiskResult stores a shadow MCP finding the way older code wrote
// it: the server URL in match, spans, and the description.
func seedPlaintextRiskResult(t *testing.T, ctx context.Context, db *pgxpool.Pool) uuid.UUID {
	t.Helper()

	orgID := "org_" + uuid.NewString()
	seedOrg(t, ctx, db, orgFixture{id: orgID, name: "risk-results-plaintext", slug: "risk-results-plaintext-" + uuid.NewString()[:8], accountType: "enterprise"})
	projectID := seedSecretBackfillProject(t, ctx, db, orgID)
	policy, err := riskrepo.New(db).CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{
		ID:             uuid.Must(uuid.NewV7()),
		ProjectID:      projectID,
		OrganizationID: orgID,
		Name:           "cleanup policy",
		PolicyType:     "standard",
		Sources:        []string{"shadow_mcp"},
		CustomRuleIds:  []string{},
		Enabled:        true,
		Action:         "flag",
		AudienceType:   "everyone",
		AutoName:       true,
	})
	require.NoError(t, err)
	chatID, err := chatrepo.New(db).UpsertChat(ctx, chatrepo.UpsertChatParams{
		ID:             uuid.Must(uuid.NewV7()),
		ProjectID:      projectID,
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	messageID, err := testrepo.New(db).InsertChatMessage(ctx, testrepo.InsertChatMessageParams{
		ChatID:    chatID,
		ProjectID: uuid.NullUUID{UUID: projectID, Valid: true},
		Role:      "user",
		Content:   "hello",
	})
	require.NoError(t, err)

	id := uuid.Must(uuid.NewV7())
	require.NoError(t, riskresultsplaintext.New(db).InsertRiskResultPlaintextFixture(ctx, riskresultsplaintext.InsertRiskResultPlaintextFixtureParams{
		ID:             id,
		ProjectID:      projectID,
		OrganizationID: orgID,
		RiskPolicyID:   policy.ID,
		ChatMessageID:  uuid.NullUUID{UUID: messageID, Valid: true},
		Source:         "shadow_mcp",
		RuleID:         conv.ToPGText("shadow_mcp.block"),
		Description:    conv.ToPGText("Blocked an unapproved MCP server (URL: https://mcp.example.com/mcp) (server: docs)"),
		Match:          conv.ToPGText("https://mcp.example.com/mcp"),
		Spans:          []byte(`[{"start":0,"end":27}]`),
	}))

	return id
}
