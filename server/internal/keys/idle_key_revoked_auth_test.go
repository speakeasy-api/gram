package keys_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// createRawKey creates an ordinary key whose raw value the test can present,
// backdated so it is idle and never used.
func createRawKey(t *testing.T, ctx context.Context, ti *testInstance, name string) (string, uuid.UUID) {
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
		KeyPrefix:       rawKey[:16],
		KeyHash:         keyHash,
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)
	idleKeyFixtures{t: t, ti: ti}.setActivity(ctx, key.ID, 60*day, nil)
	return rawKey, key.ID
}

func requireUnauthorized(t *testing.T, err error) *oops.ShareableError {
	t.Helper()
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
	return oopsErr
}

func TestKeyBasedAuth_ExplainsAKeyRevokedForBeingIdle(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	rawKey, _ := createRawKey(t, ctx, ti, "idle-key")

	report, err := newIdleKeyRevocation(t, ti, revokeByDefault()).Run(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, report.Revoked)

	_, err = ti.keyAuth.KeyBasedAuth(ctx, rawKey, []string{"consumer"})
	oopsErr := requireUnauthorized(t, err)
	require.Contains(t, oopsErr.Error(), "this API key was revoked automatically on ")
	require.Contains(t, oopsErr.Error(), "in the agent's credentials setup for an agent key", "an agent key's holder is pointed at the flow that can replace it")
	require.Contains(t, oopsErr.Error(), "because it was not used for 30 days")
	require.Contains(t, oopsErr.Error(), "on the API Keys page of your organization settings")
}

func TestKeyBasedAuth_SaysAnOtherwiseRevokedKeyWasRevoked(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	rawKey, id := createRawKey(t, ctx, ti, "manually-revoked")

	_, err := keysrepo.New(ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: id, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)

	_, err = ti.keyAuth.KeyBasedAuth(ctx, rawKey, []string{"consumer"})
	require.Equal(t, "unauthorized: api key has been revoked; create a new key in the dashboard", requireUnauthorized(t, err).Error())
	require.NotErrorIs(t, err, auth.ErrIdleAPIKeyRevoked, "only the idle job's revocations carry the idle reason")

	_, err = ti.keyAuth.KeyBasedAuth(ctx, "gram_local_"+uuid.NewString(), []string{"consumer"})
	require.Equal(t, "unauthorized: api key not found", requireUnauthorized(t, err).Error())
}
