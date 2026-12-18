package activities_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	backgroundrepo "github.com/speakeasy-api/gram/server/internal/background/activities/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	openrouterrepo "github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

func createPolicyRow(t *testing.T, conn *pgxpool.Pool, orgID string, keyType openrouter.KeyType, limit int64) {
	t.Helper()

	_, err := openrouterrepo.New(conn).CreateOpenRouterPolicyRow(t.Context(), openrouterrepo.CreateOpenRouterPolicyRowParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
		MonthlyCredits: limit,
	})
	require.NoError(t, err)
}

// backdateKeyRows makes the organization's key rows older than day, so the
// collector reads spend from day on.
func backdateKeyRows(t *testing.T, conn *pgxpool.Pool, orgID string, day time.Time) {
	t.Helper()

	err := testrepo.New(conn).SetOpenRouterAPIKeyCreatedAtFixture(t.Context(), testrepo.SetOpenRouterAPIKeyCreatedAtFixtureParams{
		CreatedAt:      pgtype.Timestamptz{Time: day, InfinityModifier: pgtype.Finite, Valid: true},
		OrganizationID: orgID,
	})
	require.NoError(t, err)
}

func storedSpend(t *testing.T, conn *pgxpool.Pool, orgID string, keyType openrouter.KeyType) map[string]string {
	t.Helper()

	rows, err := backgroundrepo.New(conn).ListOpenRouterDailySpend(t.Context(), backgroundrepo.ListOpenRouterDailySpendParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
	})
	require.NoError(t, err)
	spend := make(map[string]string, len(rows))
	for _, row := range rows {
		spend[row.Day.Time.Format("2006-01-02")] = numericString(t, row.SpendUsd)
	}
	return spend
}

func TestCollectOpenRouterDailySpend_SpendComesFromTheLedger(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_policy_row")
	createPolicyRow(t, conn, orgID, openrouter.KeyTypeChat, 5)
	startDay, endDay := utcDay(-2), utcDay(0)
	backdateKeyRows(t, conn, orgID, startDay)
	startLedger(t, conn, orgID, startDay)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay, "0.1234567")
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay, "0.0000003")

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	result, err := act.DoWithResult(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: startDay, EndDay: endDay})
	require.NoError(t, err)

	require.Equal(t, map[string]string{
		startDay.Format("2006-01-02"):                  "0.123457",
		startDay.AddDate(0, 0, 1).Format("2006-01-02"): "0",
	}, storedSpend(t, conn, orgID, openrouter.KeyTypeChat))
	require.Contains(t, result.ReadyOrganizationIDs, orgID, "a policy-only organization's spend is ready for invoicing")
}

func TestCollectOpenRouterDailySpend_DaysBeforeTheLedgersFirstCompleteDayKeepCollectedSpend(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_ledger_cutover")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)
	startDay, endDay := utcDay(-3), utcDay(0)
	backdateKeyRows(t, conn, orgID, startDay)
	queries := backgroundrepo.New(conn)
	for offset, spend := range []string{"2", "3"} {
		var amount pgtype.Numeric
		require.NoError(t, amount.Scan(spend))
		require.NoError(t, queries.UpsertOpenRouterDailySpend(ctx, backgroundrepo.UpsertOpenRouterDailySpendParams{
			TargetOrganizationID: orgID,
			TargetKeyType:        string(openrouter.KeyTypeChat),
			TargetDay:            pgtype.Date{Time: startDay.AddDate(0, 0, offset), InfinityModifier: pgtype.Finite, Valid: true},
			TargetSpendUsd:       amount,
		}))
	}

	// The ledger began mid-way through startDay+1, so it is complete from
	// startDay+2. The spend already collected for earlier days stands.
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay.AddDate(0, 0, 1), "0.5")
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialOrganizationKey, startDay.AddDate(0, 0, 2), "0.25")
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay.AddDate(0, 0, 2), "1")

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	require.NoError(t, act.Do(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: startDay, EndDay: endDay}))

	require.Equal(t, map[string]string{
		startDay.Format("2006-01-02"):                  "2.000000",
		startDay.AddDate(0, 0, 1).Format("2006-01-02"): "3.000000",
		startDay.AddDate(0, 0, 2).Format("2006-01-02"): "1.250000",
	}, storedSpend(t, conn, orgID, openrouter.KeyTypeChat), "ledger days sum every credential")
}

func TestCollectOpenRouterDailySpend_RowCreatedWithTheLedgerCollectsItsFirstDay(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_fresh_first_day")
	createPolicyRow(t, conn, orgID, openrouter.KeyTypeChat, 5)
	startDay, endDay := utcDay(-2), utcDay(0)
	// The row and the ledger start on the same day: everything the row ever
	// spent was metered, so its first day is complete.
	backdateKeyRows(t, conn, orgID, startDay)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay, "0.4")

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	result, err := act.DoWithResult(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: startDay, EndDay: endDay})
	require.NoError(t, err)

	require.Equal(t, map[string]string{
		startDay.Format("2006-01-02"):                  "0.400000",
		startDay.AddDate(0, 0, 1).Format("2006-01-02"): "0",
	}, storedSpend(t, conn, orgID, openrouter.KeyTypeChat))
	require.Contains(t, result.ReadyOrganizationIDs, orgID)
}

// ledgerUsageProvisioner reads usage only from the ledger. Every other
// Provisioner method is nil and panics, which proves the poll did not reach
// OpenRouter for these rows.
type ledgerUsageProvisioner struct {
	openrouter.Provisioner

	used   map[string]float64
	limits map[string]int
}

func (p *ledgerUsageProvisioner) GetCreditsUsed(_ context.Context, orgID string, keyType openrouter.KeyType) (float64, int, error) {
	return p.used[orgID+"/"+string(keyType)], p.limits[orgID+"/"+string(keyType)], nil
}

func TestCollectOpenRouterCreditsMetrics_PolicyOnlyRowsReportLedgerUsage(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_credits_policy_row")
	createPolicyRow(t, conn, orgID, openrouter.KeyTypeChat, 5)

	provisioner := &ledgerUsageProvisioner{
		Provisioner: nil,
		used:        map[string]float64{orgID + "/chat": 4.5},
		limits:      map[string]int{orgID + "/chat": 5},
	}
	act := activities.NewCollectOpenRouterCreditsMetrics(testenv.NewLogger(t), conn, provisioner)
	metrics, err := act.Do(ctx, activities.CollectOpenRouterCreditsMetricsArgs{AccountTypes: []string{"free"}})
	require.NoError(t, err)

	var found *activities.OpenRouterCreditsMetric
	for i := range metrics {
		if metrics[i].OrganizationID == orgID {
			found = &metrics[i]
		}
	}
	require.NotNil(t, found, "a policy-only row is monitored")
	require.False(t, found.ObservedAt.IsZero(), "collection must preserve its observation timestamp")
	require.Equal(t, "chat", found.KeyType)
	require.InDelta(t, 4.5, found.CreditsUsed, 1e-9)
	require.Equal(t, int64(5), found.CreditLimit)
}

func TestCollectOpenRouterCreditsMetrics_OrganizationKeysReportLedgerUsage(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_credits_ledger_source")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)

	provisioner := &ledgerUsageProvisioner{
		Provisioner: nil,
		used:        map[string]float64{orgID + "/chat": 1.5},
		limits:      map[string]int{orgID + "/chat": 0},
	}
	act := activities.NewCollectOpenRouterCreditsMetrics(testenv.NewLogger(t), conn, provisioner)
	metrics, err := act.Do(ctx, activities.CollectOpenRouterCreditsMetricsArgs{AccountTypes: []string{"free"}})
	require.NoError(t, err)

	var used float64
	for _, metric := range metrics {
		if metric.OrganizationID == orgID {
			used = metric.CreditsUsed
		}
	}
	require.InDelta(t, 1.5, used, 1e-9)
}
