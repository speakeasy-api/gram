package openrouter

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

// TestProvisionAPIKey_WaitsForBillingLock pins the first-use/billing race: a
// first request that starts while a billing writer holds the org's billing
// lock must wait for it, then size the new row's limit from the committed
// billing state.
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

	guardianPolicy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	provisioner := New(testenv.NewLogger(t), testenv.NewTracerProvider(t), guardianPolicy, conn, "test", partition.US, nil, nil, staff.Organization{},
		WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat", InferenceInternal: "", ManagementRead: ""})))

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
	}, 10*time.Second, 20*time.Millisecond, "first use must wait on the billing lock")

	require.NoError(t, orgRepo.New(billingConn).SetAccountType(ctx, orgRepo.SetAccountTypeParams{GramAccountType: string(billing.TierPro), ID: orgID}))
	unlocked, err := repo.New(billingConn).ReleaseOpenRouterKeyBillingLock(ctx, repo.ReleaseOpenRouterKeyBillingLockParams(billingLock))
	require.NoError(t, err)
	require.True(t, unlocked)

	require.NoError(t, <-minted)

	row, err := repo.New(conn).GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.Equal(t, int64(proLimit), row.MonthlyCredits)
}
