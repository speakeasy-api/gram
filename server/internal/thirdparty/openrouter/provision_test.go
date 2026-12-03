package openrouter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

// TestProvisionAPIKey_ConcurrentFirstProvision pins the provisioning race fix:
// N concurrent completions racing on an org's very first key of a given type
// must mint exactly one upstream OpenRouter key and all resolve to it. Without
// per-(org, key type) serialization, the losers fail on the composite primary
// key after already creating an upstream key, orphaning it.
func TestProvisionAPIKey_ConcurrentFirstProvision(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "orprovisionrace")
	require.NoError(t, err)

	orgID := "org-" + uuid.NewString()[:8]
	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Provision Race Org",
		Slug:        orgID,
		WorkosID:    pgtype.Text{String: "", Valid: false},
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	var mu sync.Mutex
	upstreamCreates := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/keys" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		upstreamCreates++
		n := upstreamCreates
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{
			"data": map[string]any{"limit": 5.0, "hash": fmt.Sprintf("hash-%d", n)},
			"key":  fmt.Sprintf("sk-or-race-%d", n),
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(upstream.Close)

	guardianPolicy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)

	enc := testenv.NewEncryptionClient(t)
	provisioner := New(testenv.NewLogger(t), testenv.NewTracerProvider(t), guardianPolicy, conn, "test", partition.US, "provisioning-key", nil, nil, enc, staff.Organization{})
	provisioner.inferenceURL = upstream.URL
	provisioner.managementURL = upstream.URL

	const workers = 8
	keys := make([]string, workers)
	var eg errgroup.Group
	for i := range workers {
		eg.Go(func() error {
			key, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
			if err != nil {
				return err
			}
			keys[i] = key
			return nil
		})
	}
	require.NoError(t, eg.Wait())

	require.Equal(t, 1, upstreamCreates, "exactly one upstream key must be created")
	for _, key := range keys {
		require.Equal(t, "sk-or-race-1", key, "every caller must resolve to the single provisioned key")
	}

	row, err := repo.New(conn).GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.True(t, row.KeyEncrypted.Valid)
	decrypted, err := enc.Decrypt(row.KeyEncrypted.String)
	require.NoError(t, err)
	require.Equal(t, "sk-or-race-1", decrypted)
	require.Equal(t, "hash-1", row.KeyHash.String)
}

// TestProvisionAPIKey_WaitsForBillingLock pins the mint/billing race fix: a
// first-time mint that starts while a billing writer holds the org's billing
// lock must wait for it, then size the key from the committed billing state.
func TestProvisionAPIKey_WaitsForBillingLock(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "orprovisionbilling")
	require.NoError(t, err)

	orgID := "org-" + uuid.NewString()[:8]
	orgQueries := orgRepo.New(conn)
	_, err = orgQueries.UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Provision Billing Org",
		Slug:        orgID,
		WorkosID:    pgtype.Text{String: "", Valid: false},
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)
	require.NoError(t, orgQueries.SetAccountType(ctx, orgRepo.SetAccountTypeParams{GramAccountType: string(billing.TierBase), ID: orgID}))

	baseLimit, ok := DefaultCreditLimit(staff.Organization{}, orgID, billing.TierBase, false)
	require.True(t, ok)
	proLimit, ok := DefaultCreditLimit(staff.Organization{}, orgID, billing.TierPro, false)
	require.True(t, ok)
	require.NotEqual(t, baseLimit, proLimit)

	limits := make(chan float64, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body createKeyRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Limit == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		limits <- *body.Limit
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"limit": *body.Limit, "hash": "hash-billing"},
			"key":  "sk-or-billing",
		})
	}))
	t.Cleanup(upstream.Close)

	guardianPolicy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	provisioner := New(testenv.NewLogger(t), testenv.NewTracerProvider(t), guardianPolicy, conn, "test", partition.US, "provisioning-key", nil, nil, testenv.NewEncryptionClient(t), staff.Organization{})
	provisioner.inferenceURL = upstream.URL
	provisioner.managementURL = upstream.URL

	billingConn, err := conn.Acquire(ctx)
	require.NoError(t, err)
	defer billingConn.Release()
	billingLock := repo.AcquireOpenRouterKeyBillingLockParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)}
	require.NoError(t, repo.New(billingConn).AcquireOpenRouterKeyBillingLock(ctx, billingLock))

	minted := make(chan error, 1)
	go func() {
		_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		minted <- err
	}()

	billingLockKey := "openrouter-" + string(KeyTypeChat) + "-billing:" + orgID
	require.Eventually(t, func() bool {
		waiting, err := testrepo.New(conn).CountAdvisoryLockWaitersFixture(ctx, billingLockKey)
		return err == nil && waiting > 0
	}, 10*time.Second, 20*time.Millisecond, "mint must wait on the billing lock")

	require.NoError(t, orgRepo.New(billingConn).SetAccountType(ctx, orgRepo.SetAccountTypeParams{GramAccountType: string(billing.TierPro), ID: orgID}))
	unlocked, err := repo.New(billingConn).ReleaseOpenRouterKeyBillingLock(ctx, repo.ReleaseOpenRouterKeyBillingLockParams(billingLock))
	require.NoError(t, err)
	require.True(t, unlocked)

	require.NoError(t, <-minted)
	require.InDelta(t, float64(proLimit), <-limits, 0)

	row, err := repo.New(conn).GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.Equal(t, int64(proLimit), row.MonthlyCredits)
}

// TestProvisionAPIKey_MissingCiphertextErrors pins the failure mode for a key
// row that holds no encrypted material: resolution must hard-error without
// minting a replacement upstream key, which would orphan the upstream key the
// row already names.
func TestProvisionAPIKey_MissingCiphertextErrors(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "ornociphertext")
	require.NoError(t, err)

	orgID := "org-" + uuid.NewString()[:8]
	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Missing Ciphertext Org",
		Slug:        orgID,
		WorkosID:    pgtype.Text{String: "", Valid: false},
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	_, err = repo.New(conn).CreateOpenRouterAPIKey(ctx, repo.CreateOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeChat),
		KeyEncrypted:   conv.ToPGTextEmpty(""),
		KeyHash:        "hash-empty",
		MonthlyCredits: 5,
	})
	require.NoError(t, err)

	var upstreamCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)

	guardianPolicy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)

	provisioner := New(testenv.NewLogger(t), testenv.NewTracerProvider(t), guardianPolicy, conn, "test", partition.US, "provisioning-key", nil, nil, testenv.NewEncryptionClient(t), staff.Organization{})
	provisioner.inferenceURL = upstream.URL
	provisioner.managementURL = upstream.URL

	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.Error(t, err)
	require.ErrorContains(t, err, "error reading open router key data")
	require.Zero(t, upstreamCalls, "a row without a ciphertext must never mint a replacement upstream key")
}
