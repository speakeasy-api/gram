package openrouter

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

// newTestFederation returns a Source whose fake token endpoint issues
// "access-<policy id>", so a test can tell which identity a request used.
func newTestFederation(t *testing.T, policyIDs federation.PolicyIDs) *federation.Source {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-" + r.PostForm.Get("federation_policy_id"),
			"token_type":   "Bearer",
			"expires_in":   900,
		})
	}))
	t.Cleanup(server.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("subject.jwt.test"), 0o600))

	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          policyIDs,
	}, time.Now)
	require.NoError(t, err)

	return source
}

func TestProvisionAPIKey_FederatedIdentityMintsNoKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat", InferenceInternal: "policy-internal"}))(provisioner)

	chat, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.Equal(t, "access-policy-chat", chat)

	internal, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.Equal(t, "access-policy-internal", internal)

	require.Zero(t, upstream.requestCount(), "a federated identity must not create an upstream key")
	for _, keyType := range AllKeyTypes {
		row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(keyType)})
		require.NoError(t, err, "a federated identity stores the organization's policy")
		require.False(t, row.KeyHash.Valid, "a policy-only row names no upstream key")
		require.False(t, row.KeyEncrypted.Valid, "a policy-only row holds no key material")
		require.False(t, row.KeyOrgEncrypted.Valid, "a policy-only row holds no key material")
		require.Equal(t, int64(5), row.MonthlyCredits, "the row starts with the organization's default limit")
		require.Equal(t, []string{}, row.DisableCauses)
	}
}

func TestProvisionAPIKey_UnfederatedKeyTypeStillUsesOrganizationKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	WithFederation(newTestFederation(t, federation.PolicyIDs{InferenceInternal: "policy-internal"}))(provisioner)

	chat, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.Equal(t, "sk-or-disable-1", chat)

	internal, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.Equal(t, "access-policy-internal", internal)
}

func TestProvisionAPIKey_FederatedIdentityRefusesDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)

	// The organization's key row predates federation and carries the lock.
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.NoError(t, provisioner.DisableAPIKey(ctx, orgID, KeyTypeChat))

	WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat"}))(provisioner)

	token, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.ErrorIs(t, err, ErrPlatformKeyDisabled)
	require.Empty(t, token)

	token, ok, err := provisioner.LookupAPIKey(ctx, orgID, KeyTypeChat)
	require.ErrorIs(t, err, ErrPlatformKeyDisabled)
	require.False(t, ok)
	require.Empty(t, token)
}

func TestLookupAPIKey_FederatedIdentityNeedsNoKeyRow(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, _ := newDisableTestProvisioner(t, orgID)
	WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat"}))(provisioner)

	token, ok, err := provisioner.LookupAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "access-policy-chat", token)
	require.Zero(t, upstream.requestCount())
}

func TestGetDailySpend_ManagementReadIdentityReplacesProvisioningKey(t *testing.T) {
	t.Parallel()

	client := newSpendTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer access-policy-management", r.Header.Get("Authorization"))

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"data":[{"date__day":"2026-08-10","total_usage":"2.5"}],"metadata":{"truncated":false}}}`))
	}))
	WithFederation(newTestFederation(t, federation.PolicyIDs{ManagementRead: "policy-management"}))(client)

	result, err := client.GetDailySpend(
		t.Context(),
		testSpendKeyHash,
		time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 8, 11, 0, 0, 0, 0, time.UTC),
	)
	require.NoError(t, err)
	require.Equal(t, []DailySpendDay{{Day: time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC), SpendUSD: "2.5"}}, result.Days)
}

func TestGetCreditsUsed_ManagementReadIdentityReadsUsageByHash(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)

	var mu sync.Mutex
	var paths, bearers []string
	usage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		bearers = append(bearers, r.Header.Get("Authorization"))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"limit":100,"usage_monthly":3.21}}`))
	}))
	t.Cleanup(usage.Close)
	provisioner.inferenceURL = usage.URL
	provisioner.managementURL = usage.URL

	WithFederation(newTestFederation(t, federation.PolicyIDs{ManagementRead: "policy-management"}))(provisioner)

	used, limit, err := provisioner.GetCreditsUsed(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.InDelta(t, 3.21, used, 0.001)
	require.Equal(t, 5, limit, "the limit is the organization's local policy, not the upstream response")

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"/v1/keys/hash-1"}, paths)
	require.Equal(t, []string{"Bearer access-policy-management"}, bearers)
}

func TestGetDailySpend_CredentialFailureSkipsTheFallback(t *testing.T) {
	t.Parallel()

	var spendRequests atomic.Int64
	client := newSpendTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		spendRequests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))

	var exchanges atomic.Int64
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		http.Error(w, `{"error":"temporarily_unavailable"}`, http.StatusServiceUnavailable)
	}))
	t.Cleanup(tokenServer.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("subject.jwt.test"), 0o600))
	source, err := federation.New(tokenServer.Client(), federation.Config{
		InferenceTokenURL:  tokenServer.URL,
		ManagementTokenURL: tokenServer.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{ManagementRead: "policy-management"},
		Logger:             nil,
	}, time.Now)
	require.NoError(t, err)
	WithFederation(source)(client)

	start := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	_, err = client.GetDailySpend(t.Context(), testSpendKeyHash, start, start.AddDate(0, 0, 4))
	require.Error(t, err)
	require.EqualValues(t, 1, exchanges.Load(), "the credential is requested once")
	require.Zero(t, spendRequests.Load(), "no spend request is sent without a credential")
}
