package activities_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	backgroundrepo "github.com/speakeasy-api/gram/server/internal/background/activities/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	openrouterrepo "github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

type mockOpenRouterSpendClient struct {
	mock.Mock
}

func (m *mockOpenRouterSpendClient) GetDailySpend(
	ctx context.Context,
	keyHash string,
	startDay time.Time,
	endDay time.Time,
) (openrouter.DailySpendResult, error) {
	args := m.Called(ctx, keyHash, startDay, endDay)
	result, _ := args.Get(0).(openrouter.DailySpendResult)
	return result, args.Error(1)
}

func (m *mockOpenRouterSpendClient) SharedKeyHash(keyType openrouter.KeyType) (string, bool) {
	args := m.Called(keyType)
	return args.String(0), args.Bool(1)
}

func setupOpenRouterDailySpendTest(t *testing.T, dbName string) (*pgxpool.Pool, string) {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, dbName)
	require.NoError(t, err)

	orgID := "org-" + uuid.NewString()[:8]
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Spend Test Organization",
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	return conn, orgID
}

// createOpenRouterSpendTarget adds the organization's row for keyType, which
// makes it a daily spend target.
func createOpenRouterSpendTarget(t *testing.T, conn *pgxpool.Pool, orgID string, keyType openrouter.KeyType) {
	t.Helper()

	_, err := openrouterrepo.New(conn).CreateOpenRouterPolicyRow(t.Context(), openrouterrepo.CreateOpenRouterPolicyRowParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
		MonthlyCredits: 0,
	})
	require.NoError(t, err)
}

// startLedger records usage for orgID on the day before firstCompleteDay, so
// the usage ledger is complete from firstCompleteDay on.
func startLedger(t *testing.T, conn *pgxpool.Pool, orgID string, firstCompleteDay time.Time) {
	t.Helper()
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, firstCompleteDay.AddDate(0, 0, -1), "0.01")
}

func listSpend(t *testing.T, conn *pgxpool.Pool, orgID string, keyType openrouter.KeyType) []backgroundrepo.ListOpenRouterDailySpendRow {
	t.Helper()

	rows, err := backgroundrepo.New(conn).ListOpenRouterDailySpend(t.Context(), backgroundrepo.ListOpenRouterDailySpendParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
	})
	require.NoError(t, err)
	return rows
}

func utcDay(offset int) time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, offset)
}

func numericString(t *testing.T, value pgtype.Numeric) string {
	t.Helper()
	encoded, err := value.Value()
	require.NoError(t, err)
	text, ok := encoded.(string)
	require.True(t, ok)
	return text
}

func TestCollectOpenRouterDailySpend_StoresBothKeyTypesZerosAndRestatements(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_restatements")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeInternal)
	require.NoError(t, openrouterrepo.New(conn).DisableOpenRouterAPIKey(ctx, openrouterrepo.DisableOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(openrouter.KeyTypeInternal),
	}))

	startDay := utcDay(0)
	endDay := utcDay(1)
	startLedger(t, conn, orgID, startDay)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay, "1.250001")

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	args := activities.CollectOpenRouterDailySpendArgs{StartDay: startDay, EndDay: endDay}
	require.NoError(t, act.Do(ctx, args))

	chatRows := listSpend(t, conn, orgID, openrouter.KeyTypeChat)
	require.Len(t, chatRows, 1)
	require.Equal(t, "1.250001", numericString(t, chatRows[0].SpendUsd))

	internalRows := listSpend(t, conn, orgID, openrouter.KeyTypeInternal)
	require.Len(t, internalRows, 1, "a day without metered usage must be persisted as zero, disabled rows included")
	require.Equal(t, "0", numericString(t, internalRows[0].SpendUsd))

	firstUpdatedAt := chatRows[0].UpdatedAt.Time
	require.NoError(t, act.Do(ctx, args))
	chatRows = listSpend(t, conn, orgID, openrouter.KeyTypeChat)
	require.Equal(t, firstUpdatedAt, chatRows[0].UpdatedAt.Time, "an identical replay must not touch updated_at")

	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay, "1.250001")
	require.NoError(t, act.Do(ctx, args))
	chatRows = listSpend(t, conn, orgID, openrouter.KeyTypeChat)
	require.Equal(t, "2.500002", numericString(t, chatRows[0].SpendUsd))
	require.True(t, chatRows[0].UpdatedAt.Time.After(firstUpdatedAt), "a restatement must advance updated_at")
}

func TestCollectOpenRouterDailySpend_InternalFailureBlocksInvoiceReadiness(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_internal_failure")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeInternal)
	startDay := utcDay(0)
	endDay := utcDay(1)
	startLedger(t, conn, orgID, startDay)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeInternal, openrouter.UsageCredentialFederated, startDay, "100000000")

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	result, err := act.DoWithResult(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: startDay, EndDay: endDay})
	require.NoError(t, err)
	require.Empty(t, result.ReadyOrganizationIDs)
	require.Len(t, listSpend(t, conn, orgID, openrouter.KeyTypeChat), 1, "the healthy key type is still collected")
	require.Empty(t, listSpend(t, conn, orgID, openrouter.KeyTypeInternal))
}

func TestCollectOpenRouterDailySpend_NormalizesDefaultKeyType(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_default_key_type")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyType(""))
	startDay := utcDay(0)
	endDay := utcDay(1)
	startLedger(t, conn, orgID, startDay)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay, "1.25")

	result, err := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn).
		DoWithResult(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: startDay, EndDay: endDay})
	require.NoError(t, err)
	require.Equal(t, []string{orgID}, result.ReadyOrganizationIDs)
	rows := listSpend(t, conn, orgID, openrouter.KeyTypeChat)
	require.Len(t, rows, 1)
	require.Equal(t, "1.250000", numericString(t, rows[0].SpendUsd))
}

func TestCollectOpenRouterDailySpend_RejectsUnrepresentableSpend(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_integer_precision")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)
	startDay := utcDay(0)
	endDay := utcDay(1)
	startLedger(t, conn, orgID, startDay)
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay, "100000000")

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	result, err := act.DoWithResult(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: startDay, EndDay: endDay})
	require.NoError(t, err)
	require.Empty(t, result.ReadyOrganizationIDs, "spend beyond NUMERIC(14,6) must not be stored")
	require.Empty(t, listSpend(t, conn, orgID, openrouter.KeyTypeChat))
}

func TestCollectOpenRouterDailySpend_ClampsToKeyCreationDay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_creation_clamp")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)
	requestedStart := utcDay(-1)
	createdDay := utcDay(0)
	endDay := utcDay(1)
	startLedger(t, conn, orgID, requestedStart)

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	require.NoError(t, act.Do(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: requestedStart, EndDay: endDay}))

	rows := listSpend(t, conn, orgID, openrouter.KeyTypeChat)
	require.Len(t, rows, 1)
	require.Equal(t, createdDay, rows[0].Day.Time)
}

func TestCollectOpenRouterDailySpend_RecoversStaleInvoiceDayBeyond96Hours(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_stale_recovery")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)
	queries := backgroundrepo.New(conn)

	invoiceDay := utcDay(-7)
	startLedger(t, conn, orgID, invoiceDay)
	require.NoError(t, queries.SetOpenRouterAPIKeyCreatedAtFixture(ctx, backgroundrepo.SetOpenRouterAPIKeyCreatedAtFixtureParams{
		CreatedAt:      pgtype.Timestamptz{Time: invoiceDay, InfinityModifier: pgtype.Finite, Valid: true},
		OrganizationID: orgID,
		KeyType:        "chat",
	}))
	require.NoError(t, queries.CreateStripeInvoiceFixture(ctx, backgroundrepo.CreateStripeInvoiceFixtureParams{
		StripeInvoiceID:      "in_stale",
		OrganizationID:       pgtype.Text{String: orgID, Valid: true},
		StripeCustomerID:     "cus_stale",
		StripeSubscriptionID: "sub_stale",
		ServicePeriodStart:   pgtype.Timestamptz{Time: invoiceDay, InfinityModifier: pgtype.Finite, Valid: true},
		ServicePeriodEnd:     pgtype.Timestamptz{Time: invoiceDay.AddDate(0, 0, 1), InfinityModifier: pgtype.Finite, Valid: true},
		InvoiceState:         "open",
		FinalizedAt:          pgtype.Timestamptz{Time: invoiceDay.AddDate(0, 0, 1), InfinityModifier: pgtype.Finite, Valid: true},
	}))
	var stale pgtype.Numeric
	require.NoError(t, stale.Scan("1"))
	require.NoError(t, queries.UpsertOpenRouterDailySpend(ctx, backgroundrepo.UpsertOpenRouterDailySpendParams{
		TargetOrganizationID: orgID,
		TargetKeyType:        string(openrouter.KeyTypeChat),
		TargetDay:            pgtype.Date{Time: invoiceDay, Valid: true},
		TargetSpendUsd:       stale,
	}))
	recordLedgerUsage(t, conn, orgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, invoiceDay, "2.5")

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	result, err := act.DoWithResult(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: utcDay(-4), EndDay: utcDay(0)})
	require.NoError(t, err)
	require.Equal(t, []string{orgID}, result.ReadyOrganizationIDs)
	rows := listSpend(t, conn, orgID, openrouter.KeyTypeChat)
	require.Equal(t, "2.500000", numericString(t, rows[0].SpendUsd))
}

func TestCollectOpenRouterDailySpend_ReturnsHealthyOrganizationWhenPeerFails(t *testing.T) {
	t.Parallel()
	conn, failedOrgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_org_isolation")
	createOpenRouterSpendTarget(t, conn, failedOrgID, openrouter.KeyTypeChat)
	healthyOrgID := "org-" + uuid.NewString()[:8]
	_, err := orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID: healthyOrgID, Name: "Healthy", Slug: healthyOrgID, WorkosID: pgtype.Text{}, Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	createOpenRouterSpendTarget(t, conn, healthyOrgID, openrouter.KeyTypeChat)
	startDay := utcDay(0)
	endDay := utcDay(1)
	startLedger(t, conn, healthyOrgID, startDay)
	recordLedgerUsage(t, conn, failedOrgID, openrouter.KeyTypeChat, openrouter.UsageCredentialFederated, startDay, "100000000")

	result, err := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn).
		DoWithResult(t.Context(), activities.CollectOpenRouterDailySpendArgs{StartDay: startDay, EndDay: endDay})
	require.NoError(t, err)
	require.Equal(t, []string{healthyOrgID}, result.ReadyOrganizationIDs)
}

func TestCollectOpenRouterDailySpend_NewKeyHasNoHistoricalGap(t *testing.T) {
	t.Parallel()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_new_key")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)
	startLedger(t, conn, orgID, utcDay(-3))
	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)

	result, err := act.DoWithResult(t.Context(), activities.CollectOpenRouterDailySpendArgs{
		StartDay: utcDay(-3),
		EndDay:   utcDay(0),
	})
	require.NoError(t, err)
	require.Contains(t, result.ReadyOrganizationIDs, orgID, "a row created today has no earlier days to collect")
	require.Empty(t, listSpend(t, conn, orgID, openrouter.KeyTypeChat))
}

func TestCollectOpenRouterDailySpend_NothingToCollectStillChecksInvoiceGaps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, orgID := setupOpenRouterDailySpendTest(t, "openrouter_daily_spend_skip_checks_gaps")
	createOpenRouterSpendTarget(t, conn, orgID, openrouter.KeyTypeChat)
	queries := backgroundrepo.New(conn)

	// The key predates the ledger, which only became complete today, so the
	// clamp leaves nothing to collect. An invoice day before the ledger has
	// no spend, and that gap must keep the organization from being ready.
	invoiceDay := utcDay(-7)
	startLedger(t, conn, orgID, utcDay(0))
	require.NoError(t, queries.SetOpenRouterAPIKeyCreatedAtFixture(ctx, backgroundrepo.SetOpenRouterAPIKeyCreatedAtFixtureParams{
		CreatedAt:      pgtype.Timestamptz{Time: invoiceDay.AddDate(0, 0, -3), InfinityModifier: pgtype.Finite, Valid: true},
		OrganizationID: orgID,
		KeyType:        "chat",
	}))
	require.NoError(t, queries.CreateStripeInvoiceFixture(ctx, backgroundrepo.CreateStripeInvoiceFixtureParams{
		StripeInvoiceID:      "in_gap",
		OrganizationID:       pgtype.Text{String: orgID, Valid: true},
		StripeCustomerID:     "cus_gap",
		StripeSubscriptionID: "sub_gap",
		ServicePeriodStart:   pgtype.Timestamptz{Time: invoiceDay, InfinityModifier: pgtype.Finite, Valid: true},
		ServicePeriodEnd:     pgtype.Timestamptz{Time: invoiceDay.AddDate(0, 0, 1), InfinityModifier: pgtype.Finite, Valid: true},
		InvoiceState:         "open",
		FinalizedAt:          pgtype.Timestamptz{Time: invoiceDay.AddDate(0, 0, 1), InfinityModifier: pgtype.Finite, Valid: true},
	}))

	act := activities.NewCollectOpenRouterDailySpend(testenv.NewLogger(t), conn)
	result, err := act.DoWithResult(ctx, activities.CollectOpenRouterDailySpendArgs{StartDay: utcDay(-4), EndDay: utcDay(0)})
	require.NoError(t, err)
	require.NotContains(t, result.ReadyOrganizationIDs, orgID, "an unfilled invoice day keeps the organization out of settlement")
}
