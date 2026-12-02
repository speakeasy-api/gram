package openrouter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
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

// disableTestUpstream stands in for OpenRouter's management API. No upstream
// key mirrors an organization's row, so every request it receives is a bug:
// it records each one and fails it.
type disableTestUpstream struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []string
}

// recorded returns every request the upstream received, as "METHOD path".
func (u *disableTestUpstream) recorded() []string {
	u.mu.Lock()
	defer u.mu.Unlock()

	return append([]string(nil), u.requests...)
}

func (u *disableTestUpstream) requestCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()

	return len(u.requests)
}

// newDisableTestProvisioner returns a provisioner federated for both key
// types, so inference resolves to "access-policy-chat" and
// "access-policy-internal" tokens, whose management and inference hosts point
// at a recording upstream.
func newDisableTestProvisioner(t *testing.T, orgID string) (*OpenRouter, *disableTestUpstream, *repo.Queries) {
	t.Helper()

	ctx := t.Context()

	conn, err := infra.CloneTestDatabase(t, "ordisablekey")
	require.NoError(t, err)

	_, err = orgRepo.New(conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Disable Key Org",
		Slug:        orgID,
		WorkosID:    pgtype.Text{String: "", Valid: false},
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	upstream := &disableTestUpstream{server: nil, mu: sync.Mutex{}, requests: nil}
	upstream.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.mu.Lock()
		upstream.requests = append(upstream.requests, r.Method+" "+r.URL.Path)
		upstream.mu.Unlock()
		http.Error(w, "unexpected upstream request", http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.server.Close)

	guardianPolicy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)

	provisioner := New(testenv.NewLogger(t), testenv.NewTracerProvider(t), guardianPolicy, conn, "test", partition.US, nil, nil, staff.Organization{},
		WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat", InferenceInternal: "policy-internal", ManagementRead: ""})))
	provisioner.inferenceURL = upstream.server.URL
	provisioner.managementURL = upstream.server.URL

	return provisioner, upstream, repo.New(conn)
}

// holdBillingLock takes the per-key billing lock in a transaction the test
// owns, so callers that need it queue behind the test. Releasing the returned
// function commits that transaction.
func holdBillingLock(t *testing.T, provisioner *OpenRouter, orgID string, keyType KeyType) (uint32, func()) {
	t.Helper()

	ctx := t.Context()
	holder := testenv.BeginTx(t, ctx, provisioner.db)
	require.NoError(t, repo.New(holder).AcquireOpenRouterBillingLock(ctx, repo.AcquireOpenRouterBillingLockParams{
		OrganizationID: orgID, KeyType: string(keyType),
	}))
	return testenv.BackendPID(holder), sync.OnceFunc(func() { require.NoError(t, holder.Commit(ctx)) })
}

func TestEffectiveDisabledCompatibility(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		legacy        bool
		disableCauses []string
		want          bool
	}{
		{name: "unclassified enabled", legacy: false, disableCauses: nil, want: false},
		{name: "unclassified disabled", legacy: true, disableCauses: nil, want: true},
		{name: "classified empty ignores stale legacy disabled", legacy: true, disableCauses: []string{}, want: false},
		{name: "classified cause ignores stale legacy enabled", legacy: false, disableCauses: []string{"trial_demotion"}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, EffectiveDisabled(tt.legacy, tt.disableCauses))
		})
	}
}

func TestProvisionAPIKeyInitializesClassifiedEnabledRow(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, queries := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)

	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.NotNil(t, row.DisableCauses)
	require.Empty(t, row.DisableCauses)
}

func TestProvisionAPIKeyUsesClassifiedEffectiveState(t *testing.T) {
	t.Parallel()

	t.Run("empty causes override stale legacy disabled", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		orgID := "org-" + uuid.NewString()[:8]
		provisioner, _, _ := newDisableTestProvisioner(t, orgID)

		wantKey, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		require.NoError(t, err)
		err = testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{OrganizationID: orgID, KeyType: string(KeyTypeChat), Disabled: true, DisableCauses: []string{}})
		require.NoError(t, err)

		gotKey, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		require.NoError(t, err)
		require.Equal(t, wantKey, gotKey)
	})

	t.Run("causes override stale legacy enabled", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		orgID := "org-" + uuid.NewString()[:8]
		provisioner, _, _ := newDisableTestProvisioner(t, orgID)

		_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		require.NoError(t, err)
		err = testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{OrganizationID: orgID, KeyType: string(KeyTypeChat), Disabled: false, DisableCauses: []string{"trial_demotion"}})
		require.NoError(t, err)

		_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		require.ErrorIs(t, err, ErrPlatformKeyDisabled)
	})
}

func TestAddAPIKeyDisableCauseSerializesConcurrentSameCause(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)

	holderPID, release := holdBillingLock(t, provisioner, orgID, KeyTypeChat)
	t.Cleanup(release)
	results := make(chan DisableCauseChange, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			result, addErr := provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, DisableCauseAdminLock)
			results <- result
			errs <- addErr
		}()
	}
	testenv.WaitForBackendsBlockedBy(t, ctx, provisioner.db, holderPID, 2)
	release()

	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	first, second := <-results, <-results
	require.NotEqual(t, first.CauseChanged, second.CauseChanged)
	require.NotEqual(t, first.KeyAccessChanged, second.KeyAccessChanged)
	require.Empty(t, upstream.recorded())
	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.Equal(t, []string{string(DisableCauseAdminLock)}, row.DisableCauses)
}

func TestAddAPIKeyDisableCauseCanonicalizesConcurrentDifferentCauses(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)

	type addition struct {
		change DisableCauseChange
		err    error
	}
	holderPID, release := holdBillingLock(t, provisioner, orgID, KeyTypeChat)
	t.Cleanup(release)
	results := make(chan addition, 2)
	for _, cause := range []DisableCause{DisableCauseTrialDemotion, DisableCauseAdminLock} {
		go func() {
			change, addErr := provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeChat, cause)
			results <- addition{change: change, err: addErr}
		}()
	}
	testenv.WaitForBackendsBlockedBy(t, ctx, provisioner.db, holderPID, 2)
	release()

	first, second := <-results, <-results
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	require.True(t, first.change.CauseChanged)
	require.True(t, second.change.CauseChanged)
	require.NotEqual(t, first.change.KeyAccessChanged, second.change.KeyAccessChanged)
	require.Empty(t, upstream.recorded())
	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(KeyTypeChat)})
	require.NoError(t, err)
	require.Equal(t, []string{string(DisableCauseAdminLock), string(DisableCauseTrialDemotion)}, row.DisableCauses)
}

func TestDisableAPIKey_RecordsAdminLockLocally(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)

	before, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
	})
	require.NoError(t, err)

	require.NoError(t, provisioner.DisableAPIKey(ctx, orgID, KeyTypeInternal))

	// Recording the cause is the lockdown: nothing upstream mirrors the row.
	require.Empty(t, upstream.recorded())

	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.True(t, row.Disabled)
	require.Equal(t, []string{string(DisableCauseAdminLock)}, row.DisableCauses)
	require.Equal(t, before.MonthlyCredits, row.MonthlyCredits)
}

func TestProvisionAPIKey_RefusesDisabledKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.NoError(t, provisioner.DisableAPIKey(ctx, orgID, KeyTypeInternal))

	key, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.ErrorIs(t, err, ErrPlatformKeyDisabled)
	require.Empty(t, key, "a refused resolution must not leak the key it refused")

	// Removing the classified admin lock makes resolution work again.
	limit := 42
	_, _, err = provisioner.RemoveAPIKeyDisableCause(ctx, orgID, KeyTypeInternal, DisableCauseAdminLock, &limit)
	require.NoError(t, err)

	key, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.Equal(t, "access-policy-internal", key)
}

// A retried demotion must not fail on a key it already turned off, so
// disabling twice has to stay safe.
func TestDisableAPIKey_IsIdempotent(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)

	require.NoError(t, provisioner.DisableAPIKey(ctx, orgID, KeyTypeInternal))
	require.NoError(t, provisioner.DisableAPIKey(ctx, orgID, KeyTypeInternal))

	require.Empty(t, upstream.recorded())

	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.True(t, row.Disabled)
	require.Equal(t, []string{string(DisableCauseAdminLock)}, row.DisableCauses)
}

func TestDisableOpenRouterAPIKeyLegacyQueryPreservesClassification(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal), Disabled: true, DisableCauses: []string{string(DisableCauseTrialDemotion)},
	}))

	require.NoError(t, queries.DisableOpenRouterAPIKey(ctx, repo.DisableOpenRouterAPIKeyParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal),
	}))
	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.Equal(t, []string{string(DisableCauseAdminLock), string(DisableCauseTrialDemotion)}, row.DisableCauses)

	require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal), Disabled: true, DisableCauses: nil,
	}))
	require.NoError(t, queries.DisableOpenRouterAPIKey(ctx, repo.DisableOpenRouterAPIKeyParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal),
	}))
	row, err = queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.Nil(t, row.DisableCauses)
	require.True(t, row.Disabled)
}

func TestDisableAPIKey_PreservesClassifiedCausesAndRejectsUnclassifiedRows(t *testing.T) {
	t.Parallel()

	t.Run("preserves existing causes", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		orgID := "org-" + uuid.NewString()[:8]
		provisioner, _, queries := newDisableTestProvisioner(t, orgID)
		_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
		require.NoError(t, err)
		_, err = provisioner.AddAPIKeyDisableCause(ctx, orgID, KeyTypeInternal, DisableCauseTrialDemotion)
		require.NoError(t, err)

		require.NoError(t, provisioner.DisableAPIKey(ctx, orgID, KeyTypeInternal))
		row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
			OrganizationID: orgID, KeyType: string(KeyTypeInternal),
		})
		require.NoError(t, err)
		require.Equal(t, []string{string(DisableCauseAdminLock), string(DisableCauseTrialDemotion)}, row.DisableCauses)
	})

	t.Run("unclassified remains fail closed", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		orgID := "org-" + uuid.NewString()[:8]
		provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
		_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
		require.NoError(t, err)
		require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
			OrganizationID: orgID, KeyType: string(KeyTypeInternal), Disabled: true, DisableCauses: nil,
		}))

		err = provisioner.DisableAPIKey(ctx, orgID, KeyTypeInternal)
		require.ErrorIs(t, err, ErrAPIKeyDisableCausesUnclassified)
		require.Empty(t, upstream.recorded())
		row, getErr := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
			OrganizationID: orgID, KeyType: string(KeyTypeInternal),
		})
		require.NoError(t, getErr)
		require.Nil(t, row.DisableCauses)
		require.True(t, row.Disabled)
	})
}

// A missing key is already effectively disabled, so disabling it is a no-op
// and must not issue an upstream mutation.
func TestDisableAPIKey_NoKeyIsNoop(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, _ := newDisableTestProvisioner(t, orgID)

	require.NoError(t, provisioner.DisableAPIKey(ctx, orgID, KeyTypeChat))
	require.Empty(t, upstream.recorded())
}

// Refreshing a classified key updates its limit without discarding the causes
// that still determine whether it is disabled.
func TestRefreshAPIKeyLimit_PreservesClassifiedDisableCauses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		disabled      bool
		disableCauses []string
	}{
		{name: "admin and trial", disabled: true, disableCauses: []string{"admin_lock", "trial_demotion"}},
		{name: "stale false admin and billing", disabled: false, disableCauses: []string{"admin_lock", "billing_inactive"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			orgID := "org-" + uuid.NewString()[:8]
			provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
			_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
			require.NoError(t, err)
			require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
				OrganizationID: orgID,
				KeyType:        string(KeyTypeInternal),
				Disabled:       tt.disabled,
				DisableCauses:  tt.disableCauses,
			}))

			limit := 42
			refreshed, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, KeyTypeInternal, &limit)
			require.NoError(t, err)
			require.Equal(t, 42, refreshed)

			require.Empty(t, upstream.recorded())

			row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
				OrganizationID: orgID,
				KeyType:        string(KeyTypeInternal),
			})
			require.NoError(t, err)
			require.Equal(t, tt.disabled, row.Disabled)
			require.Equal(t, tt.disableCauses, row.DisableCauses)
			require.Equal(t, int64(42), row.MonthlyCredits)
		})
	}
}

func TestReinstateAPIKeyLimit_DoesNotEnableAfterLegacyClassificationWins(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal), Disabled: true, DisableCauses: nil,
	}))

	classifier := testenv.BeginTx(t, ctx, provisioner.db)
	require.NoError(t, repo.New(classifier).AcquireOpenRouterBillingLock(ctx, repo.AcquireOpenRouterBillingLockParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal),
	}))

	refreshDone := make(chan error, 1)
	go func() {
		_, refreshErr := provisioner.ReinstateAPIKeyLimit(ctx, orgID, KeyTypeInternal, nil)
		refreshDone <- refreshErr
	}()

	testenv.WaitForBackendsBlockedBy(t, ctx, provisioner.db, testenv.BackendPID(classifier), 1)
	require.NoError(t, testrepo.New(classifier).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal), Disabled: true, DisableCauses: []string{string(DisableCauseAdminLock)},
	}))
	require.NoError(t, classifier.Commit(ctx))

	require.NoError(t, <-refreshDone)

	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.True(t, row.Disabled, "a classified cause must keep the stale legacy read from enabling the row")
	require.Equal(t, []string{string(DisableCauseAdminLock)}, row.DisableCauses)
	require.EqualValues(t, 5, row.MonthlyCredits)
	require.Empty(t, upstream.recorded())
}

func TestReinstateAPIKeyLimitWithDB_ReentersTransactionBillingLock(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal), Disabled: true, DisableCauses: nil,
	}))

	tx := testenv.BeginTx(t, ctx, provisioner.db)
	require.NoError(t, repo.New(tx).AcquireOpenRouterBillingLock(ctx, repo.AcquireOpenRouterBillingLockParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal),
	}))

	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err = provisioner.ReinstateAPIKeyLimitWithDB(callCtx, tx, orgID, KeyTypeInternal, nil)
	require.ErrorIs(t, err, ErrAPIKeyDisableCausesUnclassified)
	require.NoError(t, tx.Commit(ctx))
}

func TestRefreshAPIKeyLimit_LegacyUnclassifiedDisabledKeyFailsClosed(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal), Disabled: true, DisableCauses: nil,
	}))

	limit := 42
	refreshed, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, KeyTypeInternal, &limit)
	require.ErrorIs(t, err, ErrAPIKeyDisableCausesUnclassified)
	require.Zero(t, refreshed)
	require.Empty(t, upstream.recorded())

	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID, KeyType: string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.True(t, row.Disabled)
	require.Nil(t, row.DisableCauses)
	require.Equal(t, int64(5), row.MonthlyCredits)
}

func TestRefreshAPIKeyLimit_NilPreservesEachPaygInferenceCap(t *testing.T) {
	t.Parallel()

	for _, keyType := range []KeyType{KeyTypeChat, KeyTypeInternal} {
		t.Run(string(keyType), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			orgID := "org-" + uuid.NewString()[:8]
			provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
			require.NoError(t, provisioner.orgRepo.SetAccountType(ctx, orgRepo.SetAccountTypeParams{
				ID:              orgID,
				GramAccountType: string(billing.TierPayg),
			}))

			_, err := provisioner.ProvisionAPIKey(ctx, orgID, keyType)
			require.NoError(t, err)
			raisedCap := 321
			_, err = provisioner.RefreshAPIKeyLimit(ctx, orgID, keyType, &raisedCap)
			require.NoError(t, err)

			refreshed, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, keyType, nil)
			require.NoError(t, err)
			require.Equal(t, raisedCap, refreshed)

			require.Empty(t, upstream.recorded())

			row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
				OrganizationID: orgID,
				KeyType:        string(keyType),
			})
			require.NoError(t, err)
			require.Equal(t, int64(raisedCap), row.MonthlyCredits)
		})
	}
}

func TestRefreshAPIKeyLimit_NilPreservesDisabledKeyAfterTierTransition(t *testing.T) {
	t.Parallel()

	for _, keyType := range AllKeyTypes {
		t.Run(string(keyType), func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			orgID := "org-" + uuid.NewString()[:8]
			provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
			require.NoError(t, provisioner.orgRepo.SetAccountType(ctx, orgRepo.SetAccountTypeParams{
				ID:              orgID,
				GramAccountType: string(billing.TierPayg),
			}))

			_, err := provisioner.ProvisionAPIKey(ctx, orgID, keyType)
			require.NoError(t, err)
			raisedCap := 321
			_, err = provisioner.RefreshAPIKeyLimit(ctx, orgID, keyType, &raisedCap)
			require.NoError(t, err)
			require.NoError(t, provisioner.DisableAPIKey(ctx, orgID, keyType))
			require.NoError(t, provisioner.orgRepo.SetAccountType(ctx, orgRepo.SetAccountTypeParams{
				ID:              orgID,
				GramAccountType: string(billing.TierBase),
			}))
			patchesBeforeRefresh := upstream.recorded()

			refreshed, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, keyType, nil)
			require.NoError(t, err)
			require.Equal(t, raisedCap, refreshed)
			require.Equal(t, patchesBeforeRefresh, upstream.recorded(),
				"a generic refresh must not reinstate a disabled platform key")

			row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
				OrganizationID: orgID,
				KeyType:        string(keyType),
			})
			require.NoError(t, err)
			require.True(t, row.Disabled)
			require.Equal(t, int64(raisedCap), row.MonthlyCredits)
		})
	}
}

func TestRefreshAPIKeyLimit_NilRepairsLegacyEnabledZeroKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.NoError(t, queries.UpdateOpenRouterKeyMonthlyCredits(ctx, repo.UpdateOpenRouterKeyMonthlyCreditsParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
		MonthlyCredits: 0,
	}))

	expected, ok := ResolveDefaultCreditLimit(ctx, provisioner.logger, provisioner.db, staff.Organization{}, orgID, billing.TierBase)
	require.True(t, ok)
	refreshed, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, KeyTypeInternal, nil)
	require.NoError(t, err)
	require.Equal(t, expected, refreshed)
	require.Empty(t, upstream.recorded())

	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.EqualValues(t, expected, row.MonthlyCredits)
}

func TestRefreshAPIKeyLimit_NilPreservesPaygZeroSpendCap(t *testing.T) {
	t.Parallel()

	for _, keyType := range AllKeyTypes {
		t.Run(string(keyType), func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			orgID := "org-" + uuid.NewString()[:8]
			provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)
			require.NoError(t, provisioner.orgRepo.SetAccountType(ctx, orgRepo.SetAccountTypeParams{
				ID:              orgID,
				GramAccountType: string(billing.TierPayg),
			}))

			_, err := provisioner.ProvisionAPIKey(ctx, orgID, keyType)
			require.NoError(t, err)
			require.NoError(t, queries.UpdateOpenRouterKeyMonthlyCredits(ctx, repo.UpdateOpenRouterKeyMonthlyCreditsParams{
				OrganizationID: orgID,
				KeyType:        string(keyType),
				MonthlyCredits: 0,
			}))

			refreshed, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, keyType, nil)
			require.NoError(t, err)
			require.Zero(t, refreshed)
			require.Empty(t, upstream.recorded(), "generic reconciliation must preserve a PAYG zero spend cap")

			row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
				OrganizationID: orgID,
				KeyType:        string(keyType),
			})
			require.NoError(t, err)
			require.Zero(t, row.MonthlyCredits)
			require.False(t, row.Disabled)
		})
	}
}

func TestReinstateAPIKeyLimit_LegacyUnclassifiedDisabledKeyFailsClosed(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.NoError(t, queries.UpdateOpenRouterKeyMonthlyCredits(ctx, repo.UpdateOpenRouterKeyMonthlyCreditsParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeChat),
		MonthlyCredits: 0,
	}))
	require.NoError(t, testrepo.New(provisioner.db).SetOpenRouterAPIKeyClassificationFixture(ctx, testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		OrganizationID: orgID, KeyType: string(KeyTypeChat), Disabled: true, DisableCauses: nil,
	}))

	refreshed, err := provisioner.ReinstateAPIKeyLimit(ctx, orgID, KeyTypeChat, nil)
	require.ErrorIs(t, err, ErrAPIKeyDisableCausesUnclassified)
	require.Zero(t, refreshed)
	require.Empty(t, upstream.recorded())

	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID, KeyType: string(KeyTypeChat),
	})
	require.NoError(t, err)
	require.True(t, row.Disabled)
	require.Nil(t, row.DisableCauses)
	require.Zero(t, row.MonthlyCredits)
}

func TestRefreshAPIKeyLimit_ExplicitLimitRepairsLegacyEnabledZeroKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	require.NoError(t, queries.UpdateOpenRouterKeyMonthlyCredits(ctx, repo.UpdateOpenRouterKeyMonthlyCreditsParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
		MonthlyCredits: 0,
	}))

	limit := 100
	refreshed, err := provisioner.RefreshAPIKeyLimit(ctx, orgID, KeyTypeInternal, &limit)
	require.NoError(t, err)
	require.Equal(t, limit, refreshed)
	require.Empty(t, upstream.recorded())

	row, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.EqualValues(t, limit, row.MonthlyCredits)
}

func TestRefreshAPIKeyLimit_RejectsExplicitZeroLimit(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, upstream, queries := newDisableTestProvisioner(t, orgID)

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.NoError(t, err)
	before, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
	})
	require.NoError(t, err)

	zero := 0
	_, err = provisioner.RefreshAPIKeyLimit(ctx, orgID, KeyTypeInternal, &zero)
	require.ErrorContains(t, err, "monthly credits must be positive")
	require.Empty(t, upstream.recorded())

	after, err := queries.GetOpenRouterAPIKey(ctx, repo.GetOpenRouterAPIKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeInternal),
	})
	require.NoError(t, err)
	require.Equal(t, before.MonthlyCredits, after.MonthlyCredits)
}
