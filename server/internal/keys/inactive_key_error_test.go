package keys_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func createTestAPIKey(t *testing.T, ctx context.Context, ti *testInstance, name string, keyPrefix string, scopes []string) (string, keysrepo.ApiKey) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	rawKey := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(rawKey)
	require.NoError(t, err)
	key, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		CreatedByUserID: authCtx.UserID,
		Name:            name,
		KeyPrefix:       keyPrefix,
		KeyHash:         keyHash,
		Scopes:          scopes,
	})
	require.NoError(t, err)

	return rawKey, key
}

func requireUnauthorizedMessage(t *testing.T, err error, message string) {
	t.Helper()

	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
	require.Equal(t, message, oopsErr.Error())
}

func TestKeyBasedAuth_RevokedKeySaysRevoked(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	rawKey, key := createTestAPIKey(t, ctx, ti, "revoked-key", "gram_local_revok", []string{"consumer"})

	_, err := ti.keyAuth.KeyBasedAuth(ctx, rawKey, []string{"consumer"})
	require.NoError(t, err, "a live key authenticates before it is revoked")

	_, err = keysrepo.New(ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{
		ID:             key.ID,
		OrganizationID: key.OrganizationID,
	})
	require.NoError(t, err)

	_, err = ti.keyAuth.KeyBasedAuth(ctx, rawKey, []string{"consumer"})
	requireUnauthorizedMessage(t, err, "unauthorized: api key has been revoked; create a new key in the dashboard")
}

func TestKeyBasedAuth_ExpiredKeySaysExpired(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	// A rotated plugin hooks key is the shape that gets an expiry, so expire
	// one the way a rotation does, with a deadline already in the past.
	rawKey, key := createTestAPIKey(t, ctx, ti, "plugins-hooks-20260101-000000-abcdef", "gram_local_abcde", []string{"hooks"})
	now := time.Now()
	expired, err := keysrepo.New(ti.conn).ExpirePluginHooksAPIKeysByProject(ctx, keysrepo.ExpirePluginHooksAPIKeysByProjectParams{
		ExpiresAt:               pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true},
		OrganizationID:          key.OrganizationID,
		ProjectID:               key.ProjectID,
		ReplacementKeyHash:      "replacement",
		RetireKeysCreatedBefore: pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true},
	})
	require.NoError(t, err)
	require.Len(t, expired, 1)

	_, err = ti.keyAuth.KeyBasedAuth(ctx, rawKey, []string{"hooks"})
	requireUnauthorizedMessage(t, err, "unauthorized: api key has expired; create a new key in the dashboard")
}

func TestKeyBasedAuth_UnknownKeySaysNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)

	_, err := ti.keyAuth.KeyBasedAuth(ctx, "gram_local_"+uuid.NewString(), []string{"consumer"})
	requireUnauthorizedMessage(t, err, "unauthorized: api key not found")
}
