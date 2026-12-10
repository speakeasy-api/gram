package deviceintegrations

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/devicecredentials"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/providers"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/repo"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// newEnrolledSyncTestEnv is newSyncTestEnv for an organization whose device
// integration credentials are in dual_write, over real organization
// encryption.
func newEnrolledSyncTestEnv(t *testing.T) (context.Context, *pgxpool.Pool, *Store, *Syncer, string, *orgencryptiontest.Fixture) {
	t.Helper()

	ctx, conn, _, orgID := newStoreTestDB(t)
	fixture := orgencryptiontest.New(t, conn)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), conn, audit.NewLogger(), fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})
	_, err := transitions.Enroll(ctx, orgID, devicecredentials.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)

	creds := devicecredentials.New(testenv.NewLogger(t), orgencryption.NewCipher(testenv.NewLogger(t), testenv.NewEncryptionClient(t), fixture.Service, transitions))
	store := NewStore(testenv.NewLogger(t), conn, creds)
	syncer := NewSyncer(testenv.NewLogger(t), testenv.NewMeterProvider(t), conn, creds, guardian.NewDefaultPolicy(testenv.NewTracerProvider(t)), nil, nil, nil)

	return ctx, conn, store, syncer, orgID, fixture
}

func TestUpsertInDualWriteStoresBothCopies(t *testing.T) {
	t.Parallel()

	ctx, conn, store, _, orgID, _ := newEnrolledSyncTestEnv(t)

	result := mustUpsert(t, ctx, conn, store, orgID, validCreds(), validSettings(), true)

	row, err := store.repo.GetConfigByOrgAndProvider(ctx, repo.GetConfigByOrgAndProviderParams{OrganizationID: orgID, Provider: testProviderID})
	require.NoError(t, err)
	require.Equal(t, result.Config.ID, row.ID)
	require.True(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid)

	_, creds, err := store.LoadConfigWithCredentials(ctx, orgID, testProviderID)
	require.NoError(t, err)
	require.Equal(t, "secret-token", creds["api_key"])
}

func TestPartialUpsertWaitsForAnUnavailableOrganizationKey(t *testing.T) {
	t.Parallel()

	ctx, conn, store, _, orgID, fixture := newEnrolledSyncTestEnv(t)
	mustUpsert(t, ctx, conn, store, orgID, validCreds(), validSettings(), true)
	require.NoError(t, fixture.Provisioner.Suspend(ctx, orgID, "customer disabled the key", orgencryption.SystemActor()))

	_, err := upsertTx(t, ctx, conn, store, orgID, providers.Credentials{"api_key": "rotated-token"}, validSettings(), true)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeFailedPrecondition, shareable.Code, "a suspended key is reported, not mistaken for missing credentials")
}

func TestRunSyncRetriesWithoutPausingWhenTheOrganizationKeyIsUnavailable(t *testing.T) {
	t.Parallel()

	ctx, conn, store, syncer, orgID, fixture := newEnrolledSyncTestEnv(t)
	created := mustUpsert(t, ctx, conn, store, orgID, validCreds(), providers.Settings{
		"instance_url": "https://example.test",
		"devices":      "dev-1",
	}, true)
	syncID := findSyncID(t, ctx, store, orgID, testProviderID)
	require.NoError(t, fixture.Provisioner.Suspend(ctx, orgID, "customer disabled the key", orgencryption.SystemActor()))

	for range authPauseThreshold + 1 {
		require.NoError(t, syncer.RunSync(ctx, syncID))
	}

	state := scheduleStateFor(t, ctx, store, created.Config.ID, "testmdm_inventory")
	require.True(t, state.LastPollFailedAt.Valid)
	require.Contains(t, state.LastPollError.String, "encryption key is unavailable")
	require.False(t, state.AutoPausedAt.Valid, "a key outage never pauses the integration")
}

// upsertWithProvision runs one upsert with provision in its own transaction.
func upsertWithProvision(t *testing.T, ctx context.Context, conn *pgxpool.Pool, store *Store, orgID string, creds providers.Credentials, settings providers.Settings, enabled bool, provision ProvisionFunc) (UpsertResult, error) {
	t.Helper()

	desc, ok := providers.Lookup(testProviderID)
	require.True(t, ok)

	var result UpsertResult
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var err error
		result, err = store.upsertWithTx(ctx, tx, desc, orgID, creds, settings, enabled, provision)
		return err
	})
	if err != nil {
		return result, fmt.Errorf("upsert device integration: %w", err)
	}

	return result, nil
}

func TestEnabledOnlySaveWorksWhileTheOrganizationKeyIsUnavailable(t *testing.T) {
	t.Parallel()

	ctx, conn, store, _, orgID, fixture := newEnrolledSyncTestEnv(t)
	mustUpsert(t, ctx, conn, store, orgID, validCreds(), validSettings(), true)
	require.NoError(t, fixture.Provisioner.Suspend(ctx, orgID, "customer disabled the key", orgencryption.SystemActor()))

	provision := func(context.Context, providers.Credentials, providers.Settings) (providers.Settings, error) {
		t.Fatal("an enabled-only save must not provision")
		return nil, nil
	}
	result, err := upsertWithProvision(t, ctx, conn, store, orgID, nil, nil, false, provision)
	require.NoError(t, err, "disabling an integration must not need its credentials")
	require.False(t, result.Config.Enabled)
}

func TestCredentialSaveChecksTheKeyBeforeProvisioning(t *testing.T) {
	t.Parallel()

	ctx, conn, store, _, orgID, fixture := newEnrolledSyncTestEnv(t)
	require.NoError(t, fixture.Provisioner.Suspend(ctx, orgID, "customer disabled the key", orgencryption.SystemActor()))

	provisioned := 0
	provision := func(_ context.Context, _ providers.Credentials, settings providers.Settings) (providers.Settings, error) {
		provisioned++
		return settings, nil
	}
	_, err := upsertWithProvision(t, ctx, conn, store, orgID, validCreds(), validSettings(), true, provision)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeFailedPrecondition, shareable.Code)
	require.Zero(t, provisioned, "no vendor object is created for credentials that cannot be stored")
}

func TestRunSyncCountsUndecodableCredentialsAsARejection(t *testing.T) {
	t.Parallel()

	ctx, conn, store, syncer, orgID, _ := newEnrolledSyncTestEnv(t)
	created := mustUpsert(t, ctx, conn, store, orgID, validCreds(), providers.Settings{
		"instance_url": "https://example.test",
		"devices":      "dev-1",
	}, true)
	_, err := store.creds.Set(ctx, conn, created.Config.ID, orgID, []byte("not a credential document"))
	require.NoError(t, err)
	syncID := findSyncID(t, ctx, store, orgID, testProviderID)

	require.NoError(t, syncer.RunSync(ctx, syncID))

	state := scheduleStateFor(t, ctx, store, created.Config.ID, "testmdm_inventory")
	require.Contains(t, state.LastPollError.String, "can no longer be decrypted")
}
