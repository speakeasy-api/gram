package openrouter

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

func TestRemoveOpenRouterAPIKeyDisableCauseQueryNoopDoesNotTouchUpdatedAt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	before, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)

	after, err := queries.RemoveOpenRouterAPIKeyDisableCause(ctx, repo.RemoveOpenRouterAPIKeyDisableCauseParams{
		OrganizationID: orgID, KeyType: string(KeyTypeChat), DisableCause: string(DisableCauseAdminLock), MonthlyCredits: 999, UpdateMonthlyCredits: true,
	})
	require.NoError(t, err)
	require.Equal(t, before.DisableCauses, after.DisableCauses)
	require.Equal(t, before.MonthlyCredits, after.MonthlyCredits)
	require.Equal(t, before.UpdatedAt, after.UpdatedAt)
}

func TestRemoveAPIKeyDisableCauseMatrix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		seed       []DisableCause
		remove     DisableCause
		limit      *int
		wantChange DisableCauseChange
		wantCauses []string
		wantLimit  int64
	}{
		{name: "absent cause is a no-op", seed: []DisableCause{DisableCauseAdminLock}, remove: DisableCauseTrialDemotion, wantCauses: []string{"admin_lock"}},
		{name: "non-last removal is local only and ignores limit", seed: []DisableCause{DisableCauseBillingInactive, DisableCauseTrialDemotion, DisableCauseAdminLock}, remove: DisableCauseTrialDemotion, limit: new(42), wantChange: DisableCauseChange{CauseChanged: true}, wantCauses: []string{"admin_lock", "billing_inactive"}},
		{name: "last removal enables without changing a healthy limit", seed: []DisableCause{DisableCauseAdminLock}, remove: DisableCauseAdminLock, wantChange: DisableCauseChange{CauseChanged: true, KeyAccessChanged: true}, wantCauses: []string{}},
		{name: "last removal applies an explicit recovered limit", seed: []DisableCause{DisableCauseBillingInactive}, remove: DisableCauseBillingInactive, limit: new(42), wantChange: DisableCauseChange{CauseChanged: true, KeyAccessChanged: true}, wantCauses: []string{}, wantLimit: 42},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			orgID := "org-" + uuid.NewString()[:8]
			provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
			_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
			require.NoError(t, err)
			for _, cause := range tt.seed {
				_, err = provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, cause)
				require.NoError(t, err)
			}
			before, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
			require.NoError(t, err)
			wantLimit := tt.wantLimit
			if wantLimit == 0 {
				wantLimit = before.MonthlyCredits
			}

			gotLimit, change, err := provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, tt.remove, tt.limit)
			require.NoError(t, err)
			require.Equal(t, tt.wantChange, change)
			require.Equal(t, int(wantLimit), gotLimit)
			row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
			require.NoError(t, err)
			require.Equal(t, tt.wantCauses, row.DisableCauses)
			require.Equal(t, wantLimit, row.MonthlyCredits)
			require.Equal(t, len(tt.wantCauses) > 0, row.Disabled)

			if tt.wantChange.KeyAccessChanged {
				retryLimit, retryChange, retryErr := provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, tt.remove, tt.limit)
				require.NoError(t, retryErr)
				require.Equal(t, int(wantLimit), retryLimit)
				require.Equal(t, DisableCauseChange{}, retryChange)
			}
			require.Empty(t, upstream.recorded())
		})
	}
}

func TestRemoveAPIKeyDisableCauseRecoversLegacyZeroLimit(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	_, err = provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseTrialDemotion)
	require.NoError(t, err)
	_, err = queries.UpdateOpenRouterKey(ctx, repo.UpdateOpenRouterKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat), MonthlyCredits: 0})
	require.NoError(t, err)

	gotLimit, change, err := provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseTrialDemotion, nil)
	require.NoError(t, err)
	require.Positive(t, gotLimit)
	require.Equal(t, DisableCauseChange{CauseChanged: true, KeyAccessChanged: true}, change)
	require.Empty(t, upstream.recorded())
	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.EqualValues(t, gotLimit, row.MonthlyCredits)
	require.Empty(t, row.DisableCauses)
	require.False(t, row.Disabled)
}

func TestAddDisableCauseAfterRolledBackFinalRemoval(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	_, err = provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseAdminLock)
	require.NoError(t, err)

	conn, err := provisioner.db.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	tx, err := conn.Begin(ctx) //nolint:glint // notestingrawsql: this transaction only uses SQLc methods and must roll back a removal
	require.NoError(t, err)
	lockParams := repo.AcquireOpenRouterKeyBillingLockParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)}
	require.NoError(t, repo.New(tx).AcquireOpenRouterKeyBillingLock(ctx, lockParams))
	_, change, err := provisioner.RemoveAPIKeyDisableCauseWithDB(ctx, tx, orgID, KeyTypeChat, DisableCauseAdminLock, nil)
	require.NoError(t, err)
	require.Equal(t, DisableCauseChange{CauseChanged: true, KeyAccessChanged: true}, change)
	require.NoError(t, tx.Rollback(ctx))
	unlocked, err := repo.New(conn).ReleaseOpenRouterKeyBillingLock(ctx, repo.ReleaseOpenRouterKeyBillingLockParams(lockParams))
	require.NoError(t, err)
	require.True(t, unlocked)

	change, err = provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseTrialDemotion)
	require.NoError(t, err)
	require.Equal(t, DisableCauseChange{CauseChanged: true, KeyAccessChanged: false}, change)
	require.Empty(t, upstream.recorded())
	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.Equal(t, []string{"admin_lock", "trial_demotion"}, row.DisableCauses)
	require.True(t, row.Disabled)
}

func TestDevelopmentReconcileAPIKeyDisabledIsSafe(t *testing.T) {
	t.Parallel()

	require.NoError(t, NewDevelopment("local-key").ReconcileAPIKeyDisabled(t.Context(), "org-local", KeyTypeChat))
}

func TestReconcileAPIKeyConversionPolicyLeavesTheRowAsCommitted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		disableCauses []string
		wantDisabled  bool
	}{
		{name: "enabled", disableCauses: []string{}, wantDisabled: false},
		{name: "admin lock", disableCauses: []string{"admin_lock"}, wantDisabled: true},
		{name: "billing inactive", disableCauses: []string{"billing_inactive"}, wantDisabled: true},
		{name: "combined", disableCauses: []string{"admin_lock", "billing_inactive"}, wantDisabled: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			orgID := "org-" + uuid.NewString()[:8]
			provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
			_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
			require.NoError(t, err)
			require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
				OrganizationID: orgID, KeyType: string(KeyTypeChat), Disabled: false, DisableCauses: tt.disableCauses,
			}))
			key, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
			require.NoError(t, err)

			require.NoError(t, provisioner.ReconcileAPIKeyConversionPolicy(ctx, orgID, KeyTypeChat))
			require.NoError(t, provisioner.ReconcileAPIKeyConversionPolicy(ctx, orgID, KeyTypeChat), "a retry is safe")

			require.Empty(t, upstream.recorded(), "no upstream key mirrors the row")
			after, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
			require.NoError(t, err)
			require.Equal(t, tt.disableCauses, after.DisableCauses, "reconciliation must preserve every disable cause")
			require.Equal(t, key.MonthlyCredits, after.MonthlyCredits)
			require.Equal(t, tt.wantDisabled, EffectiveDisabled(after.Disabled, after.DisableCauses))
		})
	}
}

func TestDisableCauseWithDBUsesCallerLockedConnection(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	conn, err := provisioner.db.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	lockParams := repo.AcquireOpenRouterKeyBillingLockParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)}
	require.NoError(t, repo.New(conn).AcquireOpenRouterKeyBillingLock(ctx, lockParams))
	defer func() {
		unlocked, releaseErr := repo.New(conn).ReleaseOpenRouterKeyBillingLock(ctx, repo.ReleaseOpenRouterKeyBillingLockParams(lockParams))
		require.NoError(t, releaseErr)
		require.True(t, unlocked)
	}()

	change, err := provisioner.AddAPIKeyDisableCauseWithDB(ctx, conn, orgID, KeyTypeChat, DisableCauseAdminLock)
	require.NoError(t, err)
	require.Equal(t, DisableCauseChange{CauseChanged: true, KeyAccessChanged: true}, change)
	change, err = provisioner.AddAPIKeyDisableCauseWithDB(ctx, conn, orgID, KeyTypeChat, DisableCauseTrialDemotion)
	require.NoError(t, err)
	require.Equal(t, DisableCauseChange{CauseChanged: true, KeyAccessChanged: false}, change)
	_, change, err = provisioner.RemoveAPIKeyDisableCauseWithDB(ctx, conn, orgID, KeyTypeChat, DisableCauseTrialDemotion, nil)
	require.NoError(t, err)
	require.Equal(t, DisableCauseChange{CauseChanged: true, KeyAccessChanged: false}, change)
	_, change, err = provisioner.RemoveAPIKeyDisableCauseWithDB(ctx, conn, orgID, KeyTypeChat, DisableCauseAdminLock, nil)
	require.NoError(t, err)
	require.Equal(t, DisableCauseChange{CauseChanged: true, KeyAccessChanged: true}, change)
	require.NoError(t, provisioner.ReconcileAPIKeyDisabledWithDB(ctx, conn, orgID, KeyTypeChat))
	require.Empty(t, upstream.recorded())
	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.Empty(t, row.DisableCauses)
	require.False(t, row.Disabled)
}

func TestRemoveAPIKeyDisableCauseUsesCanonicalDistinctCauses(t *testing.T) {
	t.Parallel()

	t.Run("duplicate sole cause is the last cause", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		orgID := "org-" + uuid.NewString()[:8]
		provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
		_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		require.NoError(t, err)
		require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{OrganizationID: orgID, KeyType: string(KeyTypeChat), Disabled: true, DisableCauses: []string{"admin_lock", "admin_lock"}}))

		_, change, err := provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseAdminLock, nil)
		require.NoError(t, err)
		require.Equal(t, DisableCauseChange{CauseChanged: true, KeyAccessChanged: true}, change)
		require.Empty(t, upstream.recorded())
		row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
		require.NoError(t, err)
		require.Empty(t, row.DisableCauses)
		require.False(t, row.Disabled)
	})

	t.Run("non-last removal preserves a drifted disabled mirror", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		orgID := "org-" + uuid.NewString()[:8]
		provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
		_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		require.NoError(t, err)
		require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{OrganizationID: orgID, KeyType: string(KeyTypeChat), Disabled: false, DisableCauses: []string{"trial_demotion", "admin_lock"}}))
		before, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
		require.NoError(t, err)

		_, change, err := provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseTrialDemotion, new(42))
		require.NoError(t, err)
		require.Equal(t, DisableCauseChange{CauseChanged: true}, change)
		require.Empty(t, upstream.recorded())
		row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
		require.NoError(t, err)
		require.Equal(t, []string{"admin_lock"}, row.DisableCauses)
		require.False(t, row.Disabled)
		require.Equal(t, before.MonthlyCredits, row.MonthlyCredits)
	})
}

func TestReconcileAPIKeyDisabledWithDBNullFailsClosed(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, _ := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		OrganizationID: orgID, KeyType: string(KeyTypeChat), Disabled: true, DisableCauses: nil,
	}))

	err = provisioner.ReconcileAPIKeyDisabledWithDB(ctx, provisioner.db, orgID, KeyTypeChat)
	require.ErrorContains(t, err, "disable causes are unclassified")
	require.Empty(t, upstream.recorded())
}

func TestRemoveAPIKeyDisableCauseMissingAndUnclassifiedFailClosed(t *testing.T) {
	t.Parallel()

	t.Run("missing key is a no-op", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		orgID := "org-" + uuid.NewString()[:8]
		provisioner, upstream, _ := newDisableTestProvisioner(t, orgID)
		limit, change, err := provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseAdminLock, nil)
		require.NoError(t, err)
		require.Zero(t, limit)
		require.Equal(t, DisableCauseChange{}, change)
		require.Empty(t, upstream.recorded())
	})

	t.Run("NULL classification fails closed", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		orgID := "org-" + uuid.NewString()[:8]
		provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
		_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		require.NoError(t, err)
		require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{OrganizationID: orgID, KeyType: string(KeyTypeChat), Disabled: true, DisableCauses: nil}))

		_, _, err = provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseAdminLock, nil)
		require.ErrorContains(t, err, "unclassified")
		require.Empty(t, upstream.recorded())
		row, getErr := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
		require.NoError(t, getErr)
		require.Nil(t, row.DisableCauses)
		require.True(t, row.Disabled)
	})
}

func TestConcurrentAddAndRemoveDoesNotLoseCause(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	_, err = provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseAdminLock)
	require.NoError(t, err)

	holderPID, release := holdBillingLock(t, provisioner, orgID, KeyTypeChat)
	t.Cleanup(release)
	removed := make(chan error, 1)
	added := make(chan error, 1)
	go func() {
		_, _, removeErr := provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseAdminLock, nil)
		removed <- removeErr
	}()
	go func() {
		_, addErr := provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseTrialDemotion)
		added <- addErr
	}()
	testenv.WaitForBackendsBlockedBy(t, ctx, provisioner.db, holderPID, 2)
	release()

	require.NoError(t, <-removed)
	require.NoError(t, <-added)
	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.Equal(t, []string{"trial_demotion"}, row.DisableCauses, "whichever runs first, the added cause survives")
	require.True(t, row.Disabled)
	require.Empty(t, upstream.recorded())
}

func TestRefreshAPIKeyLimitPreservesDisableCauses(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	_, err = provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseTrialDemotion)
	require.NoError(t, err)
	limit := 77

	got, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, KeyTypeChat, &limit)
	require.NoError(t, err)
	require.Equal(t, limit, got)
	require.Empty(t, upstream.recorded())
	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.Equal(t, []string{"trial_demotion"}, row.DisableCauses)
	require.True(t, row.Disabled)
	require.EqualValues(t, 77, row.MonthlyCredits)
}
