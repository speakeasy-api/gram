package activities_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	emailrepo "github.com/speakeasy-api/gram/server/internal/email/repo"
	killswitchrepo "github.com/speakeasy-api/gram/server/internal/killswitches/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	openrouterrepo "github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usagerepo "github.com/speakeasy-api/gram/server/internal/usage/repo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func setupOpenRouterCreditsAlertsTest(t *testing.T, dbName string) (*activities.MaybeSendOpenRouterCreditsAlerts, *pgxpool.Pool, *captureLoopsClient, cache.Cache) {
	t.Helper()
	return setupOpenRouterCreditsAlertsTestWithCache(t, dbName, nil)
}

func setupOpenRouterCreditsAlertsTestWithCache(
	t *testing.T,
	dbName string,
	wrap func(cache.Cache) cache.Cache,
) (*activities.MaybeSendOpenRouterCreditsAlerts, *pgxpool.Pool, *captureLoopsClient, cache.Cache) {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, dbName)
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	var cacheAdapter cache.Cache = cache.NewRedisCacheAdapter(redisClient)
	if wrap != nil {
		cacheAdapter = wrap(cacheAdapter)
	}
	captured := &captureLoopsClient{sent: nil, failNext: 0}
	act := activities.NewMaybeSendOpenRouterCreditsAlerts(
		testenv.NewLogger(t),
		conn,
		cacheAdapter,
		email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
			"openrouter_chat_credits_threshold":     "chat-credits-test-id",
			"openrouter_internal_credits_threshold": "internal-credits-test-id",
		}), true),
		testenv.NewMeterProvider(t),
	)

	return act, conn, captured, cacheAdapter
}

type captureAlertExpireCache struct {
	cache.Cache
	mu      sync.Mutex
	expires map[string]time.Duration
}

type rotateAlertGenerationAfterReservationCache struct {
	cache.Cache
	orgID      string
	generation spendCapAlertGenerationFixture
	once       sync.Once
}

func (c *rotateAlertGenerationAfterReservationCache) Add(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	won, err := c.Cache.Add(ctx, key, ttl)
	if err != nil {
		return false, fmt.Errorf("reserve alert before generation rotation: %w", err)
	}
	if won {
		c.once.Do(func() {
			err = c.Set(
				ctx,
				activities.OpenRouterCreditsAlertGenerationKeyForTest(c.orgID, openrouter.KeyTypeChat),
				c.generation,
				24*time.Hour,
			)
		})
		if err != nil {
			return false, fmt.Errorf("rotate alert generation after reservation: %w", err)
		}
	}
	return won, nil
}

func (c *captureAlertExpireCache) Expire(ctx context.Context, key string, ttl time.Duration) error {
	c.mu.Lock()
	c.expires[key] = ttl
	c.mu.Unlock()
	if err := c.Cache.Expire(ctx, key, ttl); err != nil {
		return fmt.Errorf("expire captured alert key: %w", err)
	}
	return nil
}

func (c *captureAlertExpireCache) ttl(key string) (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ttl, ok := c.expires[key]
	return ttl, ok
}

// createAlertOrg provisions an org with billing metadata. A non-empty
// alertEmail is stored as the billing alert contact.
func createAlertOrg(t *testing.T, ctx context.Context, conn *pgxpool.Pool, alertEmail string) (orgID, orgName string) {
	t.Helper()
	return createAlertOrgWithAccountType(t, ctx, conn, alertEmail, billing.TierEnterprise)
}

func createAlertOrgWithAccountType(t *testing.T, ctx context.Context, conn *pgxpool.Pool, alertEmail string, accountType billing.Tier) (orgID, orgName string) {
	t.Helper()

	orgID = "org-" + uuid.NewString()[:8]
	orgName = "Test Org " + orgID
	_, err := orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgName,
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	require.NoError(t, orgrepo.New(conn).SetAccountType(ctx, orgrepo.SetAccountTypeParams{
		GramAccountType: string(accountType),
		ID:              orgID,
	}))

	_, err = usagerepo.New(conn).UpsertBillingMetadata(ctx, usagerepo.UpsertBillingMetadataParams{
		OrganizationID:         orgID,
		TumMonthlyTokenLimit:   pgtype.Int8{},
		AlertEmail:             pgtype.Text{String: alertEmail, Valid: alertEmail != ""},
		BillingCycleAnchorDay:  1,
		TunneledMcpServerLimit: pgtype.Int4{},
	})
	require.NoError(t, err)

	return orgID, orgName
}

func seedAlertAdminRecipient(t *testing.T, conn *pgxpool.Pool, organizationID, userID, adminEmail string) {
	t.Helper()

	_, err := usersrepo.New(conn).UpsertUser(t.Context(), usersrepo.UpsertUserParams{
		ID:          userID,
		Email:       adminEmail,
		DisplayName: userID,
		PhotoUrl:    pgtype.Text{},
		Admin:       false,
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(conn).CreateOrganizationUserRelationshipFixture(t.Context(), testrepo.CreateOrganizationUserRelationshipFixtureParams{
		OrganizationID: organizationID,
		UserID:         conv.ToPGText(userID),
	}))
	selectors, err := authz.NewSelector(authz.ScopeOrgAdmin, organizationID).MarshalJSON()
	require.NoError(t, err)
	_, err = accessrepo.New(conn).UpsertPrincipalGrant(t.Context(), accessrepo.UpsertPrincipalGrantParams{
		OrganizationID: organizationID,
		PrincipalUrn:   urn.NewPrincipal(urn.PrincipalTypeUser, userID),
		Scope:          string(authz.ScopeOrgAdmin),
		Selectors:      selectors,
	})
	require.NoError(t, err)
}

func chatCreditsMetric(orgID string, used float64, limit int64) activities.OpenRouterCreditsMetric {
	return activities.OpenRouterCreditsMetric{
		ObservedAt:       time.Now().UTC(),
		EmailSuppressed:  false,
		OrganizationID:   orgID,
		OrganizationSlug: orgID,
		AccountType:      "enterprise",
		KeyType:          string(openrouter.KeyTypeChat),
		CreditsUsed:      used,
		CreditLimit:      limit,
	}
}

// deleteAlertReservation simulates the dedup reservation's TTL expiring by
// removing the key directly. The key format mirrors the activity's; orgIDs are
// unique per test so this cannot clobber a sibling test's reservations.
func deleteAlertReservation(t *testing.T, ctx context.Context, cacheAdapter cache.Cache, orgID string, keyType openrouter.KeyType, threshold int) {
	t.Helper()
	key := fmt.Sprintf("openrouter-credits-alert:%s:%s:%d", orgID, keyType, threshold)
	require.NoError(t, cacheAdapter.Delete(ctx, key))
}

func setAlertGeneration(t *testing.T, ctx context.Context, cacheAdapter cache.Cache, orgID string, generation string, monthlyCredits int64) {
	t.Helper()
	setAlertGenerationForKey(t, ctx, cacheAdapter, orgID, openrouter.KeyTypeChat, generation, monthlyCredits)
}

func setAlertGenerationForKey(t *testing.T, ctx context.Context, cacheAdapter cache.Cache, orgID string, keyType openrouter.KeyType, generation string, monthlyCredits int64) {
	t.Helper()
	key := activities.OpenRouterCreditsAlertGenerationKeyForTest(orgID, keyType)
	require.NoError(t, cacheAdapter.Set(ctx, key, spendCapAlertGenerationFixture{
		OperationID:    generation,
		MonthlyCredits: monthlyCredits,
	}, 24*time.Hour))
}

func createAlertInferenceKey(t *testing.T, ctx context.Context, db *pgxpool.Pool, orgID string, keyType openrouter.KeyType, monthlyCredits int64) {
	t.Helper()
	_, err := openrouterrepo.New(db).CreateOpenRouterPolicyRow(ctx, openrouterrepo.CreateOpenRouterPolicyRowParams{
		OrganizationID: orgID,
		KeyType:        string(keyType),
		MonthlyCredits: monthlyCredits,
	})
	require.NoError(t, err)
}

func internalCreditsMetric(orgID string, used float64, limit int64) activities.OpenRouterCreditsMetric {
	m := chatCreditsMetric(orgID, used, limit)
	m.KeyType = string(openrouter.KeyTypeInternal)
	return m
}

func paygCreditsMetric(orgID string, used float64, limit int64) activities.OpenRouterCreditsMetric {
	m := chatCreditsMetric(orgID, used, limit)
	m.AccountType = string(billing.TierPayg)
	return m
}

// Template IDs distinguish which email family a captured send used.
var (
	chatCreditsTemplateID     = "chat-credits-test-id"
	internalCreditsTemplateID = "internal-credits-test-id"
)

func TestMaybeSendOpenRouterCreditsAlerts_SendsHighestCrossedThreshold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_threshold")
	orgID, orgName := createAlertOrg(t, ctx, conn, "billing@example.com")

	// 92/100 crosses 50, 75, and 90 at once; only the highest fires.
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 92, 100)}))

	sent := captured.Sent()
	require.Len(t, sent, 1)
	require.Equal(t, "billing@example.com", sent[0].Email)
	require.Equal(t, "90", sent[0].DataVariables["threshold_percent"])
	require.Equal(t, "false", sent[0].DataVariables["exhausted"])
	require.Equal(t, orgName, sent[0].DataVariables["organization_name"])

	// Re-running the same tick must not re-alert the same threshold.
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 92, 100)}))
	require.Len(t, captured.Sent(), 1, "threshold alerts fire once per month")
}

func TestMaybeSendOpenRouterCreditsAlerts_ExtendsGenerationWithReservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	var capturedCache *captureAlertExpireCache
	act, conn, _, cacheAdapter := setupOpenRouterCreditsAlertsTestWithCache(t, "openrouter_credits_alert_generation_ttl", func(base cache.Cache) cache.Cache {
		capturedCache = &captureAlertExpireCache{Cache: base, expires: map[string]time.Duration{}}
		return capturedCache
	})
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.com", billing.TierPayg)
	setAlertGeneration(t, ctx, cacheAdapter, orgID, "operation_placeholder", 100)

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 60, 100)}))

	reservationKey := fmt.Sprintf("openrouter-credits-alert:%s:chat:50:operation_placeholder", orgID)
	reservationTTL, ok := capturedCache.ttl(reservationKey)
	require.True(t, ok)
	generationTTL, ok := capturedCache.ttl(spendCapGenerationKey(orgID))
	require.True(t, ok)
	require.Equal(t, reservationTTL, generationTTL)
}

func TestMaybeSendOpenRouterCreditsAlerts_SkipsGenerationChangedAfterReservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	var rotatingCache *rotateAlertGenerationAfterReservationCache
	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTestWithCache(t, "openrouter_credits_alert_generation_race", func(base cache.Cache) cache.Cache {
		rotatingCache = &rotateAlertGenerationAfterReservationCache{
			Cache: base,
			generation: spendCapAlertGenerationFixture{
				OperationID:    "operation_new_placeholder",
				MonthlyCredits: 100,
			},
		}
		return rotatingCache
	})
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.com", billing.TierPayg)
	rotatingCache.orgID = orgID
	setAlertGeneration(t, ctx, cacheAdapter, orgID, "operation_old_placeholder", 100)

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 60, 100)}))
	var generation spendCapAlertGenerationFixture
	require.NoError(t, cacheAdapter.Get(
		ctx,
		activities.OpenRouterCreditsAlertGenerationKeyForTest(orgID, openrouter.KeyTypeChat),
		&generation,
	))
	require.Equal(t, "operation_new_placeholder", generation.OperationID, "the test must prove the simulated rotation succeeded")
	require.Empty(t, captured.Sent(), "a poll reserved under the old generation must not send after cap rotation")
}

func TestMaybeSendOpenRouterCreditsAlerts_ExhaustedFlagsExhaustion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_exhausted")
	orgID, _ := createAlertOrg(t, ctx, conn, "billing@example.com")

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 100, 100)}))

	sent := captured.Sent()
	require.Len(t, sent, 1)
	require.Equal(t, "100", sent[0].DataVariables["threshold_percent"])
	require.Equal(t, "true", sent[0].DataVariables["exhausted"])
}

func TestMaybeSendOpenRouterCreditsAlerts_InternalKeyUsesInternalTemplate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_internal")
	orgID, _ := createAlertOrg(t, ctx, conn, "billing@example.com")

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{internalCreditsMetric(orgID, 100, 100)}))

	sent := captured.Sent()
	require.Len(t, sent, 1, "the internal key alerts with its own email family")
	require.Equal(t, internalCreditsTemplateID, sent[0].TransactionalID)
	require.Equal(t, "100", sent[0].DataVariables["threshold_percent"])
	require.Equal(t, "true", sent[0].DataVariables["exhausted"])
}

func TestMaybeSendOpenRouterCreditsAlerts_KeyTypesAlertIndependently(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_both_keys")
	orgID, _ := createAlertOrg(t, ctx, conn, "billing@example.com")

	// Both keys cross a threshold in the same tick: one email per key, each
	// from its own template, deduped independently.
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{
		chatCreditsMetric(orgID, 92, 100),
		internalCreditsMetric(orgID, 60, 100),
	}))

	sent := captured.Sent()
	require.Len(t, sent, 2, "each key type alerts separately")
	byTemplate := map[string]string{}
	for _, s := range sent {
		byTemplate[s.TransactionalID] = s.DataVariables["threshold_percent"]
	}
	require.Equal(t, map[string]string{
		chatCreditsTemplateID:     "90",
		internalCreditsTemplateID: "50",
	}, byTemplate)

	// Re-running changes nothing; the internal key climbing to a new threshold
	// alerts again without re-alerting the chat key.
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{
		chatCreditsMetric(orgID, 92, 100),
		internalCreditsMetric(orgID, 60, 100),
	}))
	require.Len(t, captured.Sent(), 2)

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{
		chatCreditsMetric(orgID, 92, 100),
		internalCreditsMetric(orgID, 80, 100),
	}))
	sent = captured.Sent()
	require.Len(t, sent, 3, "the internal key's next threshold fires independently")
	require.Equal(t, internalCreditsTemplateID, sent[2].TransactionalID)
	require.Equal(t, "75", sent[2].DataVariables["threshold_percent"])
}

func TestMaybeSendOpenRouterCreditsAlerts_CapChangeRearmsAdjustedLadder(t *testing.T) {
	t.Parallel()

	for _, keyType := range openrouter.AllKeyTypes {
		t.Run(string(keyType), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_cap_rearm_"+string(keyType))
			orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.test", billing.TierPayg)
			metric := func(used float64, limit int64) activities.OpenRouterCreditsMetric {
				value := paygCreditsMetric(orgID, used, limit)
				value.KeyType = string(keyType)
				return value
			}

			require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric(95, 100)}))
			setAlertGenerationForKey(t, ctx, cacheAdapter, orgID, keyType, "operation_raised_cap_placeholder", 200)

			// The raised 200-credit cap drops current usage below the first threshold.
			// Each threshold then fires once as usage crosses the adjusted ladder.
			for _, used := range []float64{99, 100, 150, 180, 200, 200} {
				require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric(used, 200)}))
			}

			sent := captured.Sent()
			require.Len(t, sent, 5)
			thresholds := make([]string, 0, len(sent))
			for _, message := range sent {
				thresholds = append(thresholds, message.DataVariables["threshold_percent"])
			}
			require.Equal(t, []string{"90", "50", "75", "90", "100"}, thresholds)
			require.NotEqual(t, sent[0].IdempotencyKey, sent[3].IdempotencyKey,
				"the provider must accept the re-armed 90%% alert within its idempotency window")
		})
	}
}

type observedCreditsProvisioner struct {
	openrouter.Provisioner
}

func (observedCreditsProvisioner) GetCreditsUsed(context.Context, string, openrouter.KeyType) (float64, int, error) {
	return 95, 100, nil
}

func TestCreditsAlertObservedBeforeManualClearCommits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	act, db, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "credits_alert_inflight_clear")
	orgID, _ := createAlertOrgWithAccountType(t, ctx, db, "billing@example.test", billing.TierPayg)
	createAlertInferenceKey(t, ctx, db, orgID, openrouter.KeyTypeChat, 100)
	require.NoError(t, adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: true}))
	tx := testenv.BeginTx(t, ctx, db)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	require.NoError(t, adminrepo.New(tx).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: false}))
	// Collect after the trigger stamped the cutoff, before the audit/commit.
	collector := activities.NewCollectOpenRouterCreditsMetrics(testenv.NewLogger(t), db, observedCreditsProvisioner{Provisioner: nil})
	metrics, err := collector.Do(ctx, activities.CollectOpenRouterCreditsMetricsArgs{AccountTypes: []string{string(billing.TierPayg)}})
	require.NoError(t, err)
	require.Len(t, metrics, 1)
	require.NoError(t, tx.Commit(ctx))
	// Temporal may hand the observation to the alert activity after commit.
	require.NoError(t, act.Do(ctx, metrics))
	require.Empty(t, captured.Sent())
	deleteAlertReservation(t, ctx, cacheAdapter, orgID, openrouter.KeyTypeChat, 90)
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))
	require.Empty(t, captured.Sent(), "a later poll cannot revive the suppressed occurrence")
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 100, 100)}))
	require.Len(t, captured.Sent(), 1, "a fresh threshold remains eligible")
}

func TestCreditsAlertStaleCapCannotRetireFreshGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	act, db, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "credits_alert_stale_cap_clear")
	orgID, _ := createAlertOrgWithAccountType(t, ctx, db, "billing@example.test", billing.TierPayg)
	stale := paygCreditsMetric(orgID, 95, 100)
	for _, suppressed := range []bool{true, false} {
		require.NoError(t, adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: suppressed}))
	}
	setAlertGeneration(t, ctx, cacheAdapter, orgID, "operation_new_cap_placeholder", 200)
	createAlertInferenceKey(t, ctx, db, orgID, openrouter.KeyTypeChat, 200)
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{stale}))
	require.Empty(t, captured.Sent())
	require.NoError(t, cacheAdapter.DeleteByPrefix(ctx, "openrouter-credits-alert:"+orgID+":"))
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 180, 200)}))
	require.Len(t, captured.Sent(), 1)
}

func TestMaybeSendOpenRouterCreditsAlerts_SkipsMetricCollectedBeforeCapChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_stale_metric")
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.test", billing.TierPayg)
	setAlertGeneration(t, ctx, cacheAdapter, orgID, "operation_raised_cap_placeholder", 200)
	createAlertInferenceKey(t, ctx, conn, orgID, openrouter.KeyTypeChat, 200)

	// This snapshot crossed 90% under the old cap, but arrived after the new
	// generation was installed. It must not send or reserve the new ladder.
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))
	require.Empty(t, captured.Sent())

	// A fresh snapshot under the new cap can still claim the same threshold.
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 180, 200)}))
	sent := captured.Sent()
	require.Len(t, sent, 1)
	require.Equal(t, "90", sent[0].DataVariables["threshold_percent"])
}

func TestMaybeSendOpenRouterCreditsAlerts_RebasesGenerationAfterUpstreamReconciliation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_reconciled_cap")
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.test", billing.TierPayg)
	setAlertGeneration(t, ctx, cacheAdapter, orgID, "operation_original_placeholder", 100)
	createAlertInferenceKey(t, ctx, conn, orgID, openrouter.KeyTypeChat, 200)

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 180, 200)}))
	require.Len(t, captured.Sent(), 1)

	var generation spendCapAlertGenerationFixture
	require.NoError(t, cacheAdapter.Get(ctx, activities.OpenRouterCreditsAlertGenerationKeyForTest(orgID, openrouter.KeyTypeChat), &generation))
	require.Equal(t, "operation_original_placeholder", generation.OperationID)
	require.EqualValues(t, 200, generation.MonthlyCredits)
}

func TestMaybeSendOpenRouterCreditsAlerts_RecoversGenerationFromAuditAfterCacheLoss(t *testing.T) {
	t.Parallel()

	for _, keyType := range openrouter.AllKeyTypes {
		t.Run(string(keyType), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_generation_recovery_"+string(keyType))
			orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.test", billing.TierPayg)
			operationID := "operation_durable_placeholder"
			require.NoError(t, audit.NewLogger().LogOpenRouterAPIKeySetSpendCap(ctx, conn, audit.LogOpenRouterAPIKeySetSpendCapEvent{
				OrganizationID:      orgID,
				Actor:               urn.NewPrincipal(urn.PrincipalTypeUser, "user_placeholder"),
				ActorDisplayName:    nil,
				ActorSlug:           nil,
				OpenRouterAPIKeyURN: urn.NewOpenRouterAPIKey(orgID, string(keyType)),
				KeyType:             string(keyType),
				OperationIdentifier: operationID,
				OpenRouterAPIKeySnapshotBefore: &audit.OpenRouterAPIKeySpendCapSnapshot{
					MonthlyCredits: 100,
				},
				OpenRouterAPIKeySnapshotAfter: &audit.OpenRouterAPIKeySpendCapSnapshot{
					MonthlyCredits: 200,
				},
			}))

			metric := paygCreditsMetric(orgID, 180, 200)
			metric.KeyType = string(keyType)
			require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))
			first := captured.Sent()
			require.Len(t, first, 1)

			// Simulate loss of all Redis state for this delivery. The durable audit
			// row must restore the same provider idempotency key for either key type.
			require.NoError(t, cacheAdapter.Delete(ctx, activities.OpenRouterCreditsAlertGenerationKeyForTest(orgID, keyType)))
			require.NoError(t, cacheAdapter.Delete(ctx, fmt.Sprintf("openrouter-credits-alert:%s:%s:90:%s", orgID, keyType, operationID)))
			require.NoError(t, cacheAdapter.Delete(ctx, "openrouter-credits-alert-recipient:"+first[0].IdempotencyKey))
			require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))

			sent := captured.Sent()
			require.Len(t, sent, 2)
			require.Equal(t, sent[0].IdempotencyKey, sent[1].IdempotencyKey)
		})
	}
}

func TestMaybeSendOpenRouterCreditsAlerts_ReconcileLimitFlapDoesNotRearm(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_limit_flap")
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.test", billing.TierPayg)
	setAlertGeneration(t, ctx, cacheAdapter, orgID, "operation_stable_cap_placeholder", 100)

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 200)}))
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))

	require.Len(t, captured.Sent(), 1, "the same generation must survive an upstream/local limit flap")
}

func TestMaybeSendOpenRouterCreditsAlerts_SkipsWithoutAlertEmail(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_no_email")
	orgID, _ := createAlertOrg(t, ctx, conn, "")

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	require.Empty(t, captured.Sent(), "no billing alert contact means no email")
}

func TestMaybeSendOpenRouterCreditsAlerts_PAYGWithoutExplicitEmailSendsAllEffectiveAdmins(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_payg_admins")
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "", billing.TierPayg)
	seedAlertAdminRecipient(t, conn, orgID, "admin-beta", "beta@example.test")
	seedAlertAdminRecipient(t, conn, orgID, "admin-alpha", "alpha@example.test")

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))

	sent := captured.Sent()
	require.Len(t, sent, 2)
	require.Equal(t, "alpha@example.test", sent[0].Email)
	require.Equal(t, "beta@example.test", sent[1].Email)
	require.NotEqual(t, sent[0].IdempotencyKey, sent[1].IdempotencyKey)
}

func TestMaybeSendOpenRouterCreditsAlerts_PAYGExplicitEmailOverridesAdmins(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_payg_explicit")
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.test", billing.TierPayg)
	seedAlertAdminRecipient(t, conn, orgID, "admin-unused", "admin@example.test")

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))

	sent := captured.Sent()
	require.Len(t, sent, 1)
	require.Equal(t, "billing@example.test", sent[0].Email)
}

func TestMaybeSendOpenRouterCreditsAlerts_PartialPAYGAudienceRetriesOnlyFailedRecipients(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_payg_partial_retry")
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "", billing.TierPayg)
	seedAlertAdminRecipient(t, conn, orgID, "admin-alpha", "alpha@example.test")
	seedAlertAdminRecipient(t, conn, orgID, "admin-beta", "beta@example.test")
	captured.FailNext(1)

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))
	firstAttempt := captured.Sent()
	require.Len(t, firstAttempt, 1)
	require.Equal(t, "beta@example.test", firstAttempt[0].Email)

	// The org reservation remains at its short retry TTL because one recipient
	// failed; an immediate workflow tick does not hammer Loops.
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))
	require.Len(t, captured.Sent(), 1)

	deleteAlertReservation(t, ctx, cacheAdapter, orgID, openrouter.KeyTypeChat, 90)
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))
	retry := captured.Sent()
	require.Len(t, retry, 2)
	require.Equal(t, "alpha@example.test", retry[1].Email)
}

func TestMaybeSendOpenRouterCreditsAlerts_SkipsBelowLowestThreshold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_below")
	orgID, _ := createAlertOrg(t, ctx, conn, "billing@example.com")

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 40, 100)}))
	require.Empty(t, captured.Sent(), "usage below 50%% crosses no threshold")
}

func TestMaybeSendOpenRouterCreditsAlerts_RetriesAfterSendFailureWithBackoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_retry")
	orgID, _ := createAlertOrg(t, ctx, conn, "billing@example.com")

	// The first send fails. The short reservation is kept as a backoff, so an
	// immediate re-run must NOT hammer the provider again.
	captured.FailNext(1)
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	require.Empty(t, captured.Sent(), "failed send records nothing")

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	require.Empty(t, captured.Sent(), "the retry waits for the backoff reservation to expire")

	// Once the reservation lapses (simulated), the next tick retries the send.
	deleteAlertReservation(t, ctx, cacheAdapter, orgID, openrouter.KeyTypeChat, 90)
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	sent := captured.Sent()
	require.Len(t, sent, 1, "the alert is retried after the backoff expires")
	require.Equal(t, "90", sent[0].DataVariables["threshold_percent"])
}

func TestMaybeSendOpenRouterCreditsAlerts_IneligibleOrgRecheckedAfterReservationExpiry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "openrouter_credits_alert_late_email")
	orgID, _ := createAlertOrg(t, ctx, conn, "")

	// No alert email configured: the tick reserves, finds no recipient, and
	// keeps the reservation as a negative marker.
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	require.Empty(t, captured.Sent())

	// The admin configures an alert email. The held reservation defers the
	// re-check until it expires; after that the alert goes out.
	_, err := usagerepo.New(conn).UpsertBillingMetadata(ctx, usagerepo.UpsertBillingMetadataParams{
		OrganizationID:         orgID,
		TumMonthlyTokenLimit:   pgtype.Int8{},
		AlertEmail:             pgtype.Text{String: "billing@example.com", Valid: true},
		BillingCycleAnchorDay:  1,
		TunneledMcpServerLimit: pgtype.Int4{},
	})
	require.NoError(t, err)

	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	require.Empty(t, captured.Sent(), "held reservation defers the re-check")

	deleteAlertReservation(t, ctx, cacheAdapter, orgID, openrouter.KeyTypeChat, 90)
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	require.Len(t, captured.Sent(), 1, "alert sent once the reservation lapses")
}

func TestMaybeSendOpenRouterCreditsAlerts_SuppressionRetiresUnresolvedAudience(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "credits_suppressed_resolution_failure")
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	act := activities.NewMaybeSendOpenRouterCreditsAlerts(logger, conn, cacheAdapter,
		email.NewService(logger, captured, email.NewTemplateIDs(map[string]string{
			"openrouter_chat_credits_threshold": "chat-credits-test-id",
		}), true), testenv.NewMeterProvider(t))
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "", billing.TierPayg)
	seedAlertAdminRecipient(t, conn, orgID, "admin-suppressed", "admin@example.test")
	metrics := []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}
	require.NoError(t, testrepo.New(conn).ForceSoftDeleteOrganizationUserRelationshipsFixture(ctx, orgID))
	seedInvalidActivityNotificationPrincipal(t, conn, orgID)
	_, resolutionErr := authz.ResolveOrganizationAdminEmails(ctx, conn, orgID)
	require.Error(t, resolutionErr)
	// The first occurrence is persisted even though no audience can be resolved.
	// Unsuppressed resolution failures surface for retry; suppression below wins
	// over the same broken audience and becomes a successful terminal outcome.
	require.ErrorContains(t, act.Do(ctx, metrics), "resolve billing notification recipients")
	require.Empty(t, captured.Sent())
	err := adminrepo.New(conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: true})
	require.NoError(t, err)
	deleteAlertReservation(t, ctx, cacheAdapter, orgID, openrouter.KeyTypeChat, 90)
	require.NoError(t, act.Do(ctx, metrics), "suppression retires before the broken audience lookup")
	var retired bool
	require.NoError(t, cacheAdapter.Get(ctx, fmt.Sprintf("openrouter-credits-alert:%s:chat:90", orgID), &retired))
	require.True(t, retired)
	require.Contains(t, logs.String(), `"msg":"email suppressed"`)
	require.Contains(t, logs.String(), `"`+string(attr.OrganizationIDKey)+`":"`+orgID+`"`)
	require.Contains(t, logs.String(), `"`+string(attr.EmailTemplateKey)+`":"openrouter_chat_credits_threshold"`)
	require.Contains(t, logs.String(), `"`+string(attr.EmailSuppressionReasonKey)+`":"manual"`)
	require.NoError(t, testrepo.New(conn).ForceSoftDeleteOrganizationUserRelationshipsFixture(ctx, orgID))
	seedAlertAdminRecipient(t, conn, orgID, "admin-restored", "restored@example.test")
	err = adminrepo.New(conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: false})
	require.NoError(t, err)
	// Even if the short reservation is lost/expired, the original occurrence
	// timestamp remains and cannot be replaced with this poll's wall clock.
	deleteAlertReservation(t, ctx, cacheAdapter, orgID, openrouter.KeyTypeChat, 90)
	require.NoError(t, act.Do(ctx, metrics))
	require.Empty(t, captured.Sent(), "restoring audience resolution cannot replay the suppressed threshold")
}

func TestMaybeSendOpenRouterCreditsAlerts_SuppressedOccurrenceSurvivesRedisLoss_Chat(t *testing.T) {
	t.Parallel()
	assertOpenRouterCreditsSuppressedOccurrenceSurvivesRedisLoss(t, openrouter.KeyTypeChat)
}

func TestMaybeSendOpenRouterCreditsAlerts_SuppressedOccurrenceSurvivesRedisLoss_Internal(t *testing.T) {
	t.Parallel()
	assertOpenRouterCreditsSuppressedOccurrenceSurvivesRedisLoss(t, openrouter.KeyTypeInternal)
}

func assertOpenRouterCreditsSuppressedOccurrenceSurvivesRedisLoss(t *testing.T, keyType openrouter.KeyType) {
	t.Helper()
	ctx := t.Context()
	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "credits_suppressed_cache_loss_"+string(keyType))
	orgID, _ := createAlertOrgWithAccountType(t, ctx, conn, "billing@example.test", billing.TierPayg)
	operationID := "operation_suppressed_placeholder"
	require.NoError(t, audit.NewLogger().LogOpenRouterAPIKeySetSpendCap(ctx, conn, audit.LogOpenRouterAPIKeySetSpendCapEvent{
		OrganizationID:   orgID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, "user_placeholder"),
		ActorDisplayName: nil, ActorSlug: nil,
		OpenRouterAPIKeyURN: urn.NewOpenRouterAPIKey(orgID, string(keyType)),
		KeyType:             string(keyType), OperationIdentifier: operationID,
		OpenRouterAPIKeySnapshotBefore: &audit.OpenRouterAPIKeySpendCapSnapshot{MonthlyCredits: 100},
		OpenRouterAPIKeySnapshotAfter:  &audit.OpenRouterAPIKeySpendCapSnapshot{MonthlyCredits: 200},
	}))
	err := adminrepo.New(conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: true})
	require.NoError(t, err)
	metric := paygCreditsMetric(orgID, 180, 200)
	metric.KeyType = string(keyType)
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))
	require.Empty(t, captured.Sent())
	err = adminrepo.New(conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: false})
	require.NoError(t, err)
	// Drop all Redis state scoped to this organization, including the legacy
	// timestamp namespace. First-observed time and generation must survive in SQL.
	require.NoError(t, cacheAdapter.DeleteByPrefix(ctx, "openrouter-credits-alert:"+orgID+":"))
	require.NoError(t, cacheAdapter.DeleteByPrefix(ctx, "openrouter-credits-alert-generation:"+orgID+":"))
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))
	require.Empty(t, captured.Sent(), "Redis loss cannot revive this month's suppressed threshold")
}

func TestCreditsAlertsDeletedTargetDoesNotStrandHealthyPendingWork(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "credits_target_isolation")
	orgID, _ := createAlertOrg(t, ctx, conn, "healthy@example.com")
	deletedID, _ := createAlertOrg(t, ctx, conn, "deleted@example.com")
	deletedMetric := chatCreditsMetric(deletedID, 95, 100)
	require.NoError(t, killswitchrepo.New(conn).DeleteKillswitchOrganizationFixture(ctx, deletedID))
	err := act.Do(ctx, []activities.OpenRouterCreditsMetric{
		deletedMetric,
		chatCreditsMetric(orgID, 95, 100),
	})
	require.NoError(t, err)
	var marker bool
	require.ErrorIs(t, cacheAdapter.Get(ctx, fmt.Sprintf("openrouter-credits-alert:%s:chat:90", deletedID), &marker), redisCache.ErrCacheMiss)
	require.Len(t, captured.Sent(), 1)
	require.Equal(t, "healthy@example.com", captured.Sent()[0].Email)
}

func TestCreditsAlertsRejectLegacyAndPriorMonthPayloads(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	act, conn, captured, _ := setupOpenRouterCreditsAlertsTest(t, "credits_old_payload")
	orgID, _ := createAlertOrg(t, ctx, conn, "billing@example.com")
	metric := chatCreditsMetric(orgID, 95, 100)
	metric.ObservedAt = time.Time{}
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))
	metric.ObservedAt = time.Now().UTC().AddDate(0, -1, 0)
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))
	require.Empty(t, captured.Sent())
	metric.ObservedAt = time.Now().UTC()
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))
	require.Len(t, captured.Sent(), 1, "rejected observations must not reserve a fresh month")
}

type suppressCreditDelivery struct{}

func (suppressCreditDelivery) Check(context.Context, string, email.Template, time.Time) error {
	return email.ErrSuppressed
}

func TestPaygCreditsDeliveryReusesSingleBillingConnection(t *testing.T) {
	t.Parallel()

	for _, suppressed := range []bool{false, true} {
		t.Run(fmt.Sprint(suppressed), func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, db, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, fmt.Sprintf("credits_single_connection_%t", suppressed))
			orgID, _ := createAlertOrgWithAccountType(t, ctx, db, "billing@example.com", billing.TierPayg)
			config := db.Config()
			config.MaxConns = 1
			single, err := pgxpool.NewWithConfig(ctx, config)
			require.NoError(t, err)
			defer single.Close()
			var eligibility email.Eligibility = email.NewDatabaseEligibility(single)
			if suppressed {
				eligibility = suppressCreditDelivery{}
			}
			act := activities.NewMaybeSendOpenRouterCreditsAlerts(testenv.NewLogger(t), single, cacheAdapter,
				email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{"openrouter_chat_credits_threshold": "chat-credits-test-id"}), true, email.WithEligibility(eligibility)), testenv.NewMeterProvider(t))
			require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 95, 100)}))
			if suppressed {
				require.Empty(t, captured.Sent())
			} else {
				require.Len(t, captured.Sent(), 1)
			}
		})
	}
}

func TestCreditsAlertKeepsCollectionTimestampAcrossSuppressionInterval(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	act, conn, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "credits_observation_cutoff")
	orgID, _ := createAlertOrg(t, ctx, conn, "billing@example.com")
	observed, err := emailrepo.New(conn).GetEmailObservationTimeFixture(ctx)
	require.NoError(t, err)
	metric := chatCreditsMetric(orgID, 95, 100)
	metric.ObservedAt = observed.Time
	require.NoError(t, adminrepo.New(conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: true}))
	require.NoError(t, adminrepo.New(conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: false}))
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))
	require.Empty(t, captured.Sent(), "an observation from before the cutoff must not acquire a fresh creation time")
	require.NoError(t, cacheAdapter.DeleteByPrefix(ctx, "openrouter-credits-alert:"+orgID+":"))
	metric.ObservedAt = time.Now().UTC()
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{metric}))
	require.Empty(t, captured.Sent(), "durable retirement survives Redis loss")
}

func TestCreditsAlertsBatchLookupFailureReleasesAllPendingReservations(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	act, db, captured, cacheAdapter := setupOpenRouterCreditsAlertsTest(t, "credits_batch_release")
	first, _ := createAlertOrg(t, ctx, db, "first@example.com")
	second, _ := createAlertOrg(t, ctx, db, "second@example.com")
	metrics := []activities.OpenRouterCreditsMetric{chatCreditsMetric(first, 95, 100), chatCreditsMetric(second, 95, 100)}
	restore := activities.FailCreditsRecipientLookupForTest(act)
	require.ErrorContains(t, act.Do(ctx, metrics), "recipient lookup unavailable")
	for _, id := range []string{first, second} {
		var marker bool
		require.ErrorIs(t, cacheAdapter.Get(ctx, fmt.Sprintf("openrouter-credits-alert:%s:chat:90", id), &marker), redisCache.ErrCacheMiss)
	}
	restore()
	require.NoError(t, act.Do(ctx, metrics))
	require.Len(t, captured.Sent(), 2, "healthy targets retry immediately without stranded reservations")
}

type failAlertRetirementCache struct {
	cache.Cache
	failKey string
}

func (c *failAlertRetirementCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	if key == c.failKey {
		return errors.New("retirement cache unavailable")
	}
	if err := c.Cache.Set(ctx, key, value, ttl); err != nil {
		return fmt.Errorf("set alert retirement cache: %w", err)
	}
	return nil
}

func TestCreditsAlertsRetirementFailureReleasesOnlyFailedTarget(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	var failing *failAlertRetirementCache
	act, db, captured, cacheAdapter := setupOpenRouterCreditsAlertsTestWithCache(t, "credits_retirement_release", func(base cache.Cache) cache.Cache {
		failing = &failAlertRetirementCache{Cache: base}
		return failing
	})
	suppressed, _ := createAlertOrg(t, ctx, db, "suppressed@example.com")
	healthy, _ := createAlertOrg(t, ctx, db, "healthy@example.com")
	require.NoError(t, adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: suppressed, Suppressed: true}))
	failing.failKey = fmt.Sprintf("openrouter-credits-alert:%s:chat:90", suppressed)
	require.ErrorContains(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(suppressed, 95, 100), chatCreditsMetric(healthy, 95, 100)}), "retirement cache unavailable")
	var marker bool
	require.ErrorIs(t, cacheAdapter.Get(ctx, failing.failKey, &marker), redisCache.ErrCacheMiss)
	require.Len(t, captured.Sent(), 1)
	require.Equal(t, "healthy@example.com", captured.Sent()[0].Email)
	// Add uses an opaque Redis sentinel, not a serialized bool. An existing
	// claim must reject another reservation without decoding its value.
	won, err := cacheAdapter.Add(ctx, fmt.Sprintf("openrouter-credits-alert:%s:chat:90", healthy), time.Hour)
	require.NoError(t, err)
	require.False(t, won, "healthy target keeps its completed reservation")
}

type unavailableAlertCache struct {
	cache.Cache
	offline bool
}

func (c *unavailableAlertCache) Get(ctx context.Context, key string, value any) error {
	if c.offline {
		return errors.New("alert cache unavailable")
	}
	if err := c.Cache.Get(ctx, key, value); err != nil {
		return fmt.Errorf("read alert cache: %w", err)
	}
	return nil
}

func (c *unavailableAlertCache) Add(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if c.offline {
		return false, errors.New("alert reservation unavailable")
	}
	won, err := c.Cache.Add(ctx, key, ttl)
	if err != nil {
		return false, fmt.Errorf("reserve alert: %w", err)
	}
	return won, nil
}

func TestCreditsAlertSuppressedDuringRedisOutage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var failing *unavailableAlertCache
	act, db, captured, _ := setupOpenRouterCreditsAlertsTestWithCache(t, "credits_offline_suppression", func(base cache.Cache) cache.Cache {
		failing = &unavailableAlertCache{Cache: base, offline: true}
		return failing
	})
	orgID, _ := createAlertOrgWithAccountType(t, ctx, db, "billing@example.test", billing.TierPayg)
	createAlertInferenceKey(t, ctx, db, orgID, openrouter.KeyTypeChat, 200)
	require.NoError(t, audit.NewLogger().LogOpenRouterAPIKeySetSpendCap(ctx, db, audit.LogOpenRouterAPIKeySetSpendCapEvent{
		OrganizationID:   orgID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, "user_placeholder"),
		ActorDisplayName: nil, ActorSlug: nil,
		OpenRouterAPIKeyURN: urn.NewOpenRouterAPIKey(orgID, string(openrouter.KeyTypeChat)),
		KeyType:             string(openrouter.KeyTypeChat), OperationIdentifier: "operation_outage_placeholder",
		OpenRouterAPIKeySnapshotBefore: &audit.OpenRouterAPIKeySpendCapSnapshot{MonthlyCredits: 100},
		OpenRouterAPIKeySnapshotAfter:  &audit.OpenRouterAPIKeySpendCapSnapshot{MonthlyCredits: 200},
	}))
	require.NoError(t, adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: true}))
	metric := paygCreditsMetric(orgID, 180, 200)
	metric.EmailSuppressed = true
	// A delayed observation from the old cap must not consume the new 75% threshold.
	stale := paygCreditsMetric(orgID, 75, 100)
	stale.EmailSuppressed = true
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{stale, metric}))
	require.Empty(t, captured.Sent())
	failing.offline = false
	require.NoError(t, adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: false}))
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 180, 200)}))
	require.Empty(t, captured.Sent(), "the outage must not erase the suppressed threshold")
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{paygCreditsMetric(orgID, 150, 200)}))
	require.Len(t, captured.Sent(), 1)
	require.Equal(t, "75", captured.Sent()[0].DataVariables["threshold_percent"])
}

func TestCreditsAlertSuppressedBehindGraceReservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	act, db, captured, adapter := setupOpenRouterCreditsAlertsTest(t, "credits_suppression_grace")
	orgID, _ := createAlertOrg(t, ctx, db, "billing@example.test")
	key := fmt.Sprintf("openrouter-credits-alert:%s:chat:90", orgID)
	require.NoError(t, adapter.Set(ctx, key, true, time.Hour))
	require.NoError(t, adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: true}))
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	var marker bool
	require.NoError(t, adapter.Get(ctx, key, &marker))
	require.True(t, marker)
	require.NoError(t, adapter.Delete(ctx, key))
	require.NoError(t, adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: false}))
	require.NoError(t, act.Do(ctx, []activities.OpenRouterCreditsMetric{chatCreditsMetric(orgID, 95, 100)}))
	require.Empty(t, captured.Sent())
}
