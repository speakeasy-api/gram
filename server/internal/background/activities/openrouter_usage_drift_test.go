package activities_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	openrouterrepo "github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

func usageNumeric(t *testing.T, value string) pgtype.Numeric {
	t.Helper()

	var n pgtype.Numeric
	require.NoError(t, n.Scan(value))
	return n
}

func pgUTCDay(day time.Time) pgtype.Date {
	return pgtype.Date{Time: day, InfinityModifier: pgtype.Finite, Valid: true}
}

func addUsageOrganization(t *testing.T, conn *pgxpool.Pool) string {
	t.Helper()

	orgID := "org-" + uuid.NewString()[:8]
	_, err := orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Usage Comparison Organization",
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	return orgID
}

func recordLedgerUsage(t *testing.T, conn *pgxpool.Pool, orgID string, keyType openrouter.KeyType, credential openrouter.UsageCredential, day time.Time, cost string) {
	t.Helper()

	_, err := openrouterrepo.New(conn).RecordOpenRouterUsage(t.Context(), openrouterrepo.RecordOpenRouterUsageParams{
		ID:             "gen-" + uuid.NewString(),
		OrganizationID: orgID,
		KeyType:        string(keyType),
		Credential:     string(credential),
		Api:            string(openrouter.UsageAPICompletion),
		UsageSource:    pgtype.Text{},
		Day:            pgUTCDay(day),
		CostUsd:        usageNumeric(t, cost),
	})
	require.NoError(t, err)
}

func noSharedKeys() *mockOpenRouterSpendClient {
	client := &mockOpenRouterSpendClient{}
	client.On("SharedKeyHash", mock.Anything).Return("", false)
	return client
}

// chatSharedKeyOnly configures a chat shared key with no spend expectation, so
// a test that skips proves it never read spend.
func chatSharedKeyOnly() *mockOpenRouterSpendClient {
	client := &mockOpenRouterSpendClient{}
	client.On("SharedKeyHash", openrouter.KeyTypeChat).Return(strings.Repeat("c", 64), true)
	client.On("SharedKeyHash", openrouter.KeyTypeInternal).Return("", false)
	return client
}

func TestCompareOpenRouterUsageLedger_SkipsWithoutSharedKeys(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "openrouter_usage_drift_no_keys")
	require.NoError(t, err)
	orgID := addUsageOrganization(t, conn)
	day := utcDay(-4)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day.AddDate(0, 0, -1), "1")
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day, "0.5")

	result, err := activities.NewCompareOpenRouterUsageLedger(testenv.NewLogger(t), conn, noSharedKeys()).Do(t.Context(), activities.CompareOpenRouterUsageLedgerArgs{Day: day})
	require.NoError(t, err)
	require.True(t, result.Skipped)
}

func TestCompareOpenRouterUsageLedger_EmptyLedgerComparesAgainstZero(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "openrouter_usage_drift_empty")
	require.NoError(t, err)
	day := utcDay(-4)

	// A shared key served $12 of traffic, but no meter write ever landed.
	chatHash := strings.Repeat("c", 64)
	client := &mockOpenRouterSpendClient{}
	client.On("SharedKeyHash", openrouter.KeyTypeChat).Return(chatHash, true)
	client.On("SharedKeyHash", openrouter.KeyTypeInternal).Return("", false)
	client.On("GetDailySpend", mock.Anything, chatHash, day, day.AddDate(0, 0, 1)).Return(openrouter.DailySpendResult{
		Days:   []openrouter.DailySpendDay{{Day: day, SpendUSD: "12"}},
		Source: openrouter.DailySpendSourceAnalytics,
	}, nil)

	result, err := activities.NewCompareOpenRouterUsageLedger(testenv.NewLogger(t), conn, client).Do(t.Context(), activities.CompareOpenRouterUsageLedgerArgs{Day: day})
	require.NoError(t, err)
	require.False(t, result.Skipped)
	require.Len(t, result.Comparisons, 1)
	require.Zero(t, result.Comparisons[0].MeteredUSD)
	require.InDelta(t, 12, result.Comparisons[0].UpstreamUSD, 1e-9)
	require.Equal(t, 1, result.Comparisons[0].Mismatches)
}

func TestCompareOpenRouterUsageLedger_SkipsTheLedgersFirstPartialDay(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "openrouter_usage_drift_first_day")
	require.NoError(t, err)
	orgID := addUsageOrganization(t, conn)
	day := utcDay(-4)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day, "0.5")

	result, err := activities.NewCompareOpenRouterUsageLedger(testenv.NewLogger(t), conn, chatSharedKeyOnly()).Do(t.Context(), activities.CompareOpenRouterUsageLedgerArgs{Day: day})
	require.NoError(t, err)
	require.True(t, result.Skipped)
}

func TestCompareOpenRouterUsageLedger_ComparesSharedFederatedKeys(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "openrouter_usage_drift_federated")
	require.NoError(t, err)
	first := addUsageOrganization(t, conn)
	second := addUsageOrganization(t, conn)
	day := utcDay(-4)
	recordLedgerUsage(t, conn, first, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day.AddDate(0, 0, -1), "1")
	recordLedgerUsage(t, conn, first, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day, "0.3")
	recordLedgerUsage(t, conn, second, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day, "0.4")
	recordLedgerUsage(t, conn, second, openrouter.KeyTypeInternal, openrouter.UsageCredentialFederated, day, "5")

	chatHash := strings.Repeat("c", 64)
	client := &mockOpenRouterSpendClient{}
	client.On("SharedKeyHash", openrouter.KeyTypeChat).Return(chatHash, true)
	client.On("SharedKeyHash", openrouter.KeyTypeInternal).Return("", false)
	client.On("GetDailySpend", mock.Anything, chatHash, day, day.AddDate(0, 0, 1)).Return(openrouter.DailySpendResult{
		Days:   []openrouter.DailySpendDay{{Day: day, SpendUSD: "0.7"}},
		Source: openrouter.DailySpendSourceAnalytics,
	}, nil)

	result, err := activities.NewCompareOpenRouterUsageLedger(testenv.NewLogger(t), conn, client).Do(t.Context(), activities.CompareOpenRouterUsageLedgerArgs{Day: day})
	require.NoError(t, err)
	require.Len(t, result.Comparisons, 1, "a key type without a shared key hash is not compared")

	chat := result.Comparisons[0]
	require.Equal(t, string(openrouter.UsageCredentialFederated), chat.Credential)
	require.Equal(t, string(openrouter.KeyTypeChat), chat.KeyType)
	require.InDelta(t, 0.7, chat.UpstreamUSD, 1e-9)
	require.InDelta(t, 0.7, chat.MeteredUSD, 1e-9)
	require.Zero(t, chat.Mismatches)
	client.AssertExpectations(t)
}

func TestCompareOpenRouterUsageLedger_FailedSpendReadFailsTheActivity(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "openrouter_usage_drift_failed_read")
	require.NoError(t, err)
	orgID := addUsageOrganization(t, conn)
	day := utcDay(-4)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day.AddDate(0, 0, -1), "1")
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day, "0.5")
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeInternal, openrouter.UsageCredentialFederated, day, "2")

	chatHash, internalHash := strings.Repeat("c", 64), strings.Repeat("d", 64)
	client := &mockOpenRouterSpendClient{}
	client.On("SharedKeyHash", openrouter.KeyTypeChat).Return(chatHash, true)
	client.On("SharedKeyHash", openrouter.KeyTypeInternal).Return(internalHash, true)
	client.On("GetDailySpend", mock.Anything, chatHash, day, day.AddDate(0, 0, 1)).Return(openrouter.DailySpendResult{}, errors.New("analytics unavailable"))
	client.On("GetDailySpend", mock.Anything, internalHash, day, day.AddDate(0, 0, 1)).Return(openrouter.DailySpendResult{
		Days:   []openrouter.DailySpendDay{{Day: day, SpendUSD: "2"}},
		Source: openrouter.DailySpendSourceAnalytics,
	}, nil)

	result, err := activities.NewCompareOpenRouterUsageLedger(testenv.NewLogger(t), conn, client).Do(t.Context(), activities.CompareOpenRouterUsageLedgerArgs{Day: day})
	require.Error(t, err, "Temporal must retry a configured key it could not read")
	require.Len(t, result.Comparisons, 1, "the key that was read is still compared")
	require.Equal(t, string(openrouter.KeyTypeInternal), result.Comparisons[0].KeyType)
	require.Zero(t, result.Comparisons[0].Mismatches)
}

func TestCompareOpenRouterUsageLedger_AcceptsSpendFinerThanBillingPrecision(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "openrouter_usage_drift_precision")
	require.NoError(t, err)
	orgID := addUsageOrganization(t, conn)
	day := utcDay(-4)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day.AddDate(0, 0, -1), "1")
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, day, "12.3456789")

	chatHash := strings.Repeat("c", 64)
	client := &mockOpenRouterSpendClient{}
	client.On("SharedKeyHash", openrouter.KeyTypeChat).Return(chatHash, true)
	client.On("SharedKeyHash", openrouter.KeyTypeInternal).Return("", false)
	client.On("GetDailySpend", mock.Anything, chatHash, day, day.AddDate(0, 0, 1)).Return(openrouter.DailySpendResult{
		Days:   []openrouter.DailySpendDay{{Day: day, SpendUSD: "12.3456789"}},
		Source: openrouter.DailySpendSourceAnalytics,
	}, nil)

	result, err := activities.NewCompareOpenRouterUsageLedger(testenv.NewLogger(t), conn, client).Do(t.Context(), activities.CompareOpenRouterUsageLedgerArgs{Day: day})
	require.NoError(t, err)
	require.Len(t, result.Comparisons, 1)
	require.InDelta(t, 12.3456789, result.Comparisons[0].UpstreamUSD, 1e-9)
	require.Zero(t, result.Comparisons[0].Mismatches)
}
