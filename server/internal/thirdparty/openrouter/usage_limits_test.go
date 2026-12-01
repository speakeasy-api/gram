package openrouter

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

// testClock is a manually advanced clock for limit enforcement.
type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time          { return c.now }
func (c *testClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// newLimitedProvisioner returns a provisioner federated for chat and internal
// inference whose limit enforcement reads clock, set before the organization's
// first request primes the usage cache. The organization's chat limit is the
// free tier's 5 USD.
func newLimitedProvisioner(t *testing.T, clock *testClock) (*OpenRouter, *repo.Queries, string) {
	t.Helper()

	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, queries := newDisableTestProvisioner(t, orgID)
	WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat", InferenceInternal: "policy-internal"}))(provisioner)
	provisioner.now = clock.Now
	return provisioner, queries, orgID
}

// midMonth is far from a UTC month boundary, so TTL expiry never crosses one.
func midMonth() *testClock {
	return &testClock{now: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
}

func TestFederatedInference_RefusedOnceMonthlyLimitIsReached(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	clock := midMonth()
	provisioner, _, orgID := newLimitedProvisioner(t, clock)

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-1", KeyTypeChat, 4.99, clock.Now())))
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-2", KeyTypeChat, 0.01, clock.Now())))
	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err, "usage is cached for a short window")

	clock.Advance(meteredUsageCacheTTL)
	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.ErrorIs(t, err, ErrInsufficientCredits)
	require.True(t, IsInsufficientCredits(err))
	require.True(t, IsPermanentError(err), "a local refusal is classified like OpenRouter's 402")

	_, ok, err := provisioner.LookupAPIKey(ctx, orgID, KeyTypeChat)
	require.ErrorIs(t, err, ErrInsufficientCredits)
	require.False(t, ok)
}

func TestFederatedInference_RaisedLimitAppliesImmediately(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	clock := midMonth()
	provisioner, _, orgID := newLimitedProvisioner(t, clock)
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-1", KeyTypeChat, 6, clock.Now())))

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.ErrorIs(t, err, ErrInsufficientCredits)

	limit := 50
	_, err = provisioner.RefreshAPIKeyLimit(ctx, orgID, KeyTypeChat, &limit)
	require.NoError(t, err)

	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err, "the limit is read fresh; only usage is cached")
}

func TestFederatedInference_MonthRolloverResetsUsage(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	clock := &testClock{now: time.Date(2026, 11, 30, 23, 59, 55, 0, time.UTC)}
	provisioner, _, orgID := newLimitedProvisioner(t, clock)
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-1", KeyTypeChat, 100, clock.Now())))

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.ErrorIs(t, err, ErrInsufficientCredits, "November's usage is over the limit")

	// Ten seconds later it is December. November's cache entry has not
	// expired, but entries are keyed by month, so December's usage is read.
	clock.Advance(10 * time.Second)
	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
}

func TestFederatedInference_OverlappingMissesShareOneRead(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	clock := midMonth()
	provisioner, _, orgID := newLimitedProvisioner(t, clock)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	clock.Advance(meteredUsageCacheTTL)

	var reads atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	provisioner.usageCache.onRead = func() {
		if reads.Add(1) == 1 {
			close(entered)
			<-release
		}
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
			assert.NoError(t, err)
		})
	}
	<-entered
	// While the first read is held open, the other callers reach the shared
	// refresh and none of them starts a read of its own.
	require.Never(t, func() bool { return reads.Load() > 1 }, 100*time.Millisecond, 5*time.Millisecond)
	close(release)
	wg.Wait()

	require.EqualValues(t, 1, reads.Load(), "overlapping misses share one ledger read")
}

func TestFederatedInference_WaiterHonorsItsDeadline(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	clock := midMonth()
	provisioner, _, orgID := newLimitedProvisioner(t, clock)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	clock.Advance(meteredUsageCacheTTL)

	entered := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	provisioner.usageCache.onRead = func() {
		close(entered)
		<-release
	}

	waitCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := provisioner.ProvisionAPIKey(waitCtx, orgID, KeyTypeChat)
		done <- err
	}()

	// Cancel only once the shared read is in progress, so the caller is
	// cancelled while it waits on the refresh.
	<-entered
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the caller kept waiting for the shared refresh after its context was cancelled")
	}
}

func TestFederatedInference_LimitIsPerKeyType(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	clock := midMonth()
	provisioner, _, orgID := newLimitedProvisioner(t, clock)

	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-1", KeyTypeInternal, 10, clock.Now())))

	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeInternal)
	require.ErrorIs(t, err, ErrInsufficientCredits)
	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err, "internal usage does not exhaust the chat limit")
}

func TestFederatedInference_ZeroLimitIsUnlimited(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	provisioner, _, queries, orgID := newPolicyRowProvisioner(t)
	_, err := queries.UpdateOpenRouterKey(ctx, repo.UpdateOpenRouterKeyParams{
		OrganizationID: orgID,
		KeyType:        string(KeyTypeChat),
		MonthlyCredits: 0,
		KeyHash:        pgtype.Text{},
	})
	require.NoError(t, err)
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-1", KeyTypeChat, 1000, time.Now())))
	later := time.Now().Add(meteredUsageCacheTTL)
	provisioner.now = func() time.Time { return later }

	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
}

func TestOrganizationKeyInference_IsNotLimitedLocally(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	provisioner, _, _ := newDisableTestProvisioner(t, orgID)
	_, err := provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err)
	require.NoError(t, provisioner.RecordUsage(ctx, usageRecord(orgID, "gen-1", KeyTypeChat, 1000, time.Now())))

	_, err = provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
	require.NoError(t, err, "OpenRouter enforces an organization key's own limit")
}
