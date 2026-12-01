package openrouter

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

type ledgerRow struct {
	Credential string
	API        string
	Day        time.Time
	CostUSD    float64
}

func numericFloat(t *testing.T, n pgtype.Numeric) float64 {
	t.Helper()

	f, err := n.Float64Value()
	require.NoError(t, err)
	return f.Float64
}

func readLedger(t *testing.T, o *OpenRouter, generationID string) ledgerRow {
	t.Helper()

	entry, err := o.repo.GetOpenRouterUsageLedgerEntry(t.Context(), generationID)
	require.NoError(t, err)
	return ledgerRow{Credential: entry.Credential, API: entry.Api, Day: entry.Day.Time, CostUSD: numericFloat(t, entry.CostUsd)}
}

func readDaily(t *testing.T, o *OpenRouter, orgID string, keyType KeyType, day time.Time) (float64, int64) {
	t.Helper()

	daily, err := o.repo.GetOpenRouterUsageDaily(t.Context(), repo.GetOpenRouterUsageDailyParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
		Day:            pgtype.Date{Time: day, InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	return numericFloat(t, daily.CostUsd), daily.GenerationCount
}

func usageRecord(orgID, generationID string, keyType KeyType, cost float64, at time.Time) UsageRecord {
	return UsageRecord{
		GenerationID: generationID,
		OrgID:        orgID,
		KeyType:      keyType,
		API:          UsageAPICompletion,
		UsageSource:  "playground",
		CostUSD:      cost,
		CompletedAt:  at,
	}
}

func TestRecordUsage_AddsToDailyTotal(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	at := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-a", KeyTypeChat, 0.0125, at)))
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-b", KeyTypeChat, 0.0000004, at)))
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-c", KeyTypeInternal, 1, at)))

	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	cost, count := readDaily(t, provisioner, orgID, KeyTypeChat, day)
	require.InDelta(t, 0.0125004, cost, 1e-12)
	require.Equal(t, int64(2), count)

	cost, count = readDaily(t, provisioner, orgID, KeyTypeInternal, day)
	require.InDelta(t, 1, cost, 1e-12)
	require.Equal(t, int64(1), count)

	row := readLedger(t, provisioner, "gen-a")
	require.Equal(t, string(UsageCredentialOrganizationKey), row.Credential)
	require.Equal(t, string(UsageAPICompletion), row.API)
}

func TestRecordUsage_DuplicateGenerationIsCountedOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-dup", KeyTypeChat, 0.5, at)))
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-dup", KeyTypeChat, 0.5, at)))

	cost, count := readDaily(t, provisioner, orgID, KeyTypeChat, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	require.InDelta(t, 0.5, cost, 1e-12)
	require.Equal(t, int64(1), count)
}

func TestRecordUsage_UsesUTCDay(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	// 2026-12-01 01:30 in UTC+3 is 2026-11-30 22:30 UTC.
	at := time.Date(2026, 12, 1, 1, 30, 0, 0, time.FixedZone("UTC+3", 3*60*60))

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-tz", KeyTypeChat, 0.1, at)))

	row := readLedger(t, provisioner, "gen-tz")
	require.Equal(t, time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), row.Day.UTC())
}

func TestRecordUsage_FederatedKeyTypeIsRecordedAsFederated(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat"}))(provisioner)
	at := time.Now()

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-fed", KeyTypeChat, 0.1, at)))
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-own", KeyTypeInternal, 0.1, at)))

	require.Equal(t, string(UsageCredentialFederated), readLedger(t, provisioner, "gen-fed").Credential)
	require.Equal(t, string(UsageCredentialOrganizationKey), readLedger(t, provisioner, "gen-own").Credential)
}

func TestRecordUsage_WithoutGenerationIDIsStillRecorded(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "", KeyTypeChat, 0.2, at)))
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "", KeyTypeChat, 0.2, at)))

	cost, count := readDaily(t, provisioner, orgID, KeyTypeChat, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	require.InDelta(t, 0.4, cost, 1e-12)
	require.Equal(t, int64(2), count)
}

func TestRecordUsage_RejectsInvalidRecords(t *testing.T) {
	t.Parallel()

	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	at := time.Now()

	for name, record := range map[string]UsageRecord{
		"missing organization": usageRecord("", "gen-1", KeyTypeChat, 0.1, at),
		"negative cost":        usageRecord(orgID, "gen-2", KeyTypeChat, -0.1, at),
		"unknown key type":     usageRecord(orgID, "gen-3", KeyType("other"), 0.1, at),
		"missing time":         usageRecord(orgID, "gen-4", KeyTypeChat, 0.1, time.Time{}),
	} {
		require.Error(t, provisioner.RecordUsage(context.Background(), record), name)
	}

	unknownAPI := usageRecord(orgID, "gen-5", KeyTypeChat, 0.1, at)
	unknownAPI.API = "speech"
	require.Error(t, provisioner.RecordUsage(context.Background(), unknownAPI))
}

func TestRecordUsage_MalformedUsageSourceStillRecordsTheCharge(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

	record := usageRecord(orgID, "gen-bad-source", KeyTypeChat, 0.3, at)
	record.UsageSource = "play\xffground\x00"
	require.NoError(t, provisioner.RecordUsage(ctx, record))

	entry, err := provisioner.repo.GetOpenRouterUsageLedgerEntry(ctx, "gen-bad-source")
	require.NoError(t, err)
	require.Equal(t, "playground", entry.UsageSource.String)
	cost, _ := readDaily(t, provisioner, orgID, KeyTypeChat, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	require.InDelta(t, 0.3, cost, 1e-12)
}
