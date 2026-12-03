package openrouter

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

// newPolicyRowProvisioner returns a provisioner federated for chat inference
// whose organization already has a policy-only chat row.
func newPolicyRowProvisioner(t *testing.T) (*OpenRouter, *disableTestUpstream, *repo.Queries, string) {
	t.Helper()

	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat"}))(provisioner)

	_, err := provisioner.ProvisionAPIKey(t.Context(), orgID, KeyTypeChat)
	require.NoError(t, err)
	return provisioner, upstream, queries, orgID
}

func readPolicyRow(t *testing.T, queries *repo.Queries, orgID string) repo.OpenrouterApiKey {
	t.Helper()

	row, err := queries.GetOpenRouterAPIKey(t.Context(), repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	return row
}

func TestPolicyRow_ConcurrentFirstRequestsCreateOneRow(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat"}))(provisioner)

	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}

	require.False(t, readPolicyRow(t, queries, orgID).KeyHash.Valid)
	require.Zero(t, upstream.requestCount())
}

func TestPolicyRow_DisableCauseRefusesInferenceWithoutUpstream(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	provisioner, upstream, queries, orgID := newPolicyRowProvisioner(t)

	change, err := provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseTrialDemotion)
	require.NoError(t, err)
	require.True(t, change.CauseChanged)
	require.True(t, change.KeyAccessChanged)
	require.NoError(t, provisioner.ReconcileAPIKeyDisabled(ctx, orgID, KeyTypeChat))

	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.ErrorIs(t, err, ErrPlatformKeyDisabled)
	require.Equal(t, []string{string(DisableCauseTrialDemotion)}, readPolicyRow(t, queries, orgID).DisableCauses)

	limit, change, err := provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseTrialDemotion, nil)
	require.NoError(t, err)
	require.True(t, change.KeyAccessChanged)
	require.Equal(t, 5, limit)

	token, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.Equal(t, "access-policy-chat", token)
	require.Zero(t, upstream.requestCount(), "a policy-only row has no upstream key to update")
}

func TestPolicyRow_RefreshLimitIsLocal(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	provisioner, upstream, queries, orgID := newPolicyRowProvisioner(t)

	limit := 250
	refreshed, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, KeyTypeChat, &limit)
	require.NoError(t, err)
	require.Equal(t, 250, refreshed)
	require.Equal(t, int64(250), readPolicyRow(t, queries, orgID).MonthlyCredits)
	require.Zero(t, upstream.requestCount())
}

func TestPolicyRow_CreditsUsedComeFromTheLedger(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	provisioner, upstream, _, orgID := newPolicyRowProvisioner(t)

	now := time.Now().UTC()
	lastMonth := time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-1", KeyTypeChat, 1.25, now)))
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-2", KeyTypeChat, 0.5, now)))
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-3", KeyTypeChat, 9, lastMonth)))
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-4", KeyTypeInternal, 7, now)))

	used, limit, err := provisioner.GetCreditsUsed(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.InDelta(t, 1.75, used, 1e-9, "only this month's chat usage counts")
	require.Equal(t, 5, limit)
	require.Zero(t, upstream.requestCount())
}

func TestPolicyRow_WithoutFederationIsRefused(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	provisioner, upstream, queries, orgID := newPolicyRowProvisioner(t)
	WithFederation(federation.Disabled())(provisioner)

	token, ok, err := provisioner.LookupAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.False(t, ok, "a policy-only row holds no key to look up")
	require.Empty(t, token)

	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.ErrorIs(t, err, ErrFederationRequired)
	require.Zero(t, upstream.requestCount(), "no key is minted for a policy-only row")
	require.False(t, readPolicyRow(t, queries, orgID).KeyHash.Valid)
}

func TestGetCreditsUsed_ReadsTheLedgerForOrganizationKeys(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, _ := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	requestsAfterMint := upstream.requestCount()

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-1", KeyTypeChat, 2.5, time.Now())))

	used, limit, err := provisioner.GetCreditsUsed(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.InDelta(t, 2.5, used, 1e-9)
	require.Equal(t, 5, limit)
	require.Equal(t, requestsAfterMint, upstream.requestCount(), "usage is not read from OpenRouter")
}
