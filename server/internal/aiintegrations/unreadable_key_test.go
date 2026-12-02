package aiintegrations

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/ai_integrations"
	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/anthropicinference"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// plantPlatformKey stores plaintext in a config row the way a key saved
// before AI integration keys moved to organization keys sits there: a
// platform-key copy only.
func plantPlatformKey(t *testing.T, conn *pgxpool.Pool, id uuid.UUID, plaintext string) {
	t.Helper()

	ciphertext, err := testenv.NewEncryptionClient(t).Encrypt([]byte(plaintext))
	require.NoError(t, err)
	err = testrepo.New(conn).SetAIIntegrationPlatformKeyFixture(t.Context(), testrepo.SetAIIntegrationPlatformKeyFixtureParams{
		ApiKeyEncrypted: conv.ToPGText(ciphertext),
		ID:              id,
	})
	require.NoError(t, err)
}

func TestUnreadableAPIKeyReadsAsUnsetAndCanBeReplaced(t *testing.T) {
	t.Parallel()

	ctx, conn, store, orgID := newStoreTestDB(t)

	old := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderCursor, "cursor-key", true, true, nil, nil)
	plantPlatformKey(t, conn, old.Config.ID, "old-cursor-key")
	oldPlatform, oldOrg := storedKeyCopies(t, conn, old.Config.ID)
	require.True(t, oldPlatform.Valid)
	require.False(t, oldOrg.Valid)

	_, err := store.decryptAPIKey(ctx, nil, orgID, aiproviderkeys.Stored(oldPlatform, oldOrg))
	require.True(t, aiproviderkeys.IsUnreadable(err), "a key held only under the platform key is never read: %v", err)

	loaded, row, err := store.loadForOrgAndProviderRow(ctx, orgID, ProviderCursor)
	require.NoError(t, err, "an admin can still load the config")
	require.NotNil(t, row)
	require.Empty(t, loaded.APIKey, "the unreadable key shows as unset")

	replaced := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderCursor, "new-cursor-key", true, true, nil, nil)
	loaded, _, err = store.loadForOrgAndProviderRow(ctx, orgID, ProviderCursor)
	require.NoError(t, err)
	require.Equal(t, "new-cursor-key", loaded.APIKey)

	newPlatform, newOrg := storedKeyCopies(t, conn, replaced.Config.ID)
	require.False(t, newPlatform.Valid, "the new key has no platform copy")
	require.True(t, newOrg.Valid)

	keptPlatform, _ := storedKeyCopies(t, conn, old.Config.ID)
	require.Equal(t, oldPlatform, keptPlatform, "the old platform copy is kept as it was")
}

// storedKeyCopies reads a config row's two key columns, deleted or not.
func storedKeyCopies(t *testing.T, conn *pgxpool.Pool, id uuid.UUID) (platform, org pgtype.Text) {
	t.Helper()

	row, err := testrepo.New(conn).GetAIIntegrationKeyCopiesFixture(t.Context(), id)
	require.NoError(t, err)
	return row.ApiKeyEncrypted, row.ApiKeyOrgEncrypted
}

func TestUnreadableInferenceSecretReadsAsUnsetAndCanBeReplaced(t *testing.T) {
	t.Parallel()

	ctx, conn, service, orgID := newInferenceTestService(t)

	firstSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-inference-secret-first"))
	enabled := true
	saved, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: &firstSecret, Enabled: &enabled})
	require.NoError(t, err)
	require.True(t, saved.HasSigningSecret)
	savedRow, err := service.store.repo.GetAnthropicInferenceConfig(ctx, orgID)
	require.NoError(t, err)
	oldSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-inference-secret-old"))
	plantPlatformKey(t, conn, savedRow.ID, `{"current":"`+oldSecret+`"}`)
	oldRow, err := service.store.repo.GetAnthropicInferenceConfig(ctx, orgID)
	require.NoError(t, err)
	require.False(t, oldRow.ApiKeyOrgEncrypted.Valid)

	resolver := NewAnthropicInferenceResolver(conn, service.store.keys)
	_, err = resolver.Resolve(ctx, *saved.ID)
	require.Error(t, err, "webhooks never verify against an unreadable secret")
	require.NotErrorIs(t, err, anthropicinference.ErrIntegrationUnavailable, "an enabled hook denies instead of reporting not found")

	viewed, err := service.GetAnthropicInferenceConfig(ctx, &gen.GetAnthropicInferenceConfigPayload{})
	require.NoError(t, err, "an admin can still view the config")
	require.False(t, viewed.HasSigningSecret, "the unreadable secret shows as unset")

	_, err = service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{Enabled: &enabled})
	require.Error(t, err, "enabling still needs a secret")

	newSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-inference-secret-new"))
	replaced, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: &newSecret, Enabled: &enabled})
	require.NoError(t, err)
	require.True(t, replaced.HasSigningSecret)

	binding, err := resolver.Resolve(ctx, *replaced.ID)
	require.NoError(t, err)
	require.Equal(t, []string{newSecret}, binding.SigningSecrets, "the old secret is not carried over")

	row, err := service.store.repo.GetAnthropicInferenceConfig(ctx, orgID)
	require.NoError(t, err)
	require.Equal(t, oldRow.ApiKeyEncrypted, row.ApiKeyEncrypted, "the old platform copy is kept as it was")
	require.True(t, row.ApiKeyOrgEncrypted.Valid)
}

func TestUnreadableInferenceSecretOfASwitchedOffHookStaysUnavailable(t *testing.T) {
	t.Parallel()

	ctx, conn, service, orgID := newInferenceTestService(t)

	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-inference-secret-off"))
	enabled := false
	saved, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: &secret, Enabled: &enabled})
	require.NoError(t, err)
	row, err := service.store.repo.GetAnthropicInferenceConfig(ctx, orgID)
	require.NoError(t, err)
	plantPlatformKey(t, conn, row.ID, `{"current":"`+secret+`"}`)

	resolver := NewAnthropicInferenceResolver(conn, service.store.keys)
	_, err = resolver.Resolve(ctx, *saved.ID)
	require.ErrorIs(t, err, anthropicinference.ErrIntegrationUnavailable, "a switched-off hook stays not found")
}

// A config whose key is held only under the platform key counts as having no
// key: it is not polled, so it never fails on every tick, and it is polled
// again once an admin enters a new key.
func TestUsagePollSkipsAConfigWhoseKeyIsOnlyUnderThePlatformKey(t *testing.T) {
	t.Parallel()

	ctx, conn, store, orgID := newStoreTestDB(t)

	created := upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderCursor, "cursor-key", true, true, nil, nil)
	plantPlatformKey(t, conn, created.Config.ID, "old-cursor-key")

	candidates, err := store.ListUsagePollCandidates(ctx, time.Now().Add(time.Minute), 10)
	require.NoError(t, err)
	require.Empty(t, candidates)
	enabled, err := store.ListEnabledConfigsByProvider(ctx, ProviderCursor)
	require.NoError(t, err)
	require.Empty(t, enabled)
	for name, load := range map[string]func() error{
		"by sync":     func() error { _, _, err := store.GetUsagePollConfigBySyncID(ctx, created.Config.SyncID); return err },
		"by provider": func() error { _, _, err := store.GetProviderUsagePollConfig(ctx, created.Config.ID); return err },
		"by schedule": func() error { _, err := store.GetUsagePollConfig(ctx, created.Config.ID, ScheduleCursor); return err },
	} {
		err := load()
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable, name)
		require.Equal(t, oops.CodeNotFound, shareable.Code, name)
	}

	upsertConfigWithTx(t, ctx, conn, store, orgID, ProviderCursor, "new-cursor-key", true, true, nil, nil)
	candidates, err = store.ListUsagePollCandidates(ctx, time.Now().Add(time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
}
