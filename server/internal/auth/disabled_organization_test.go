package auth_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func setOrganizationServingState(t *testing.T, ctx context.Context, instance *testInstance, orgID string, whitelisted, disabled bool) {
	t.Helper()
	require.NoError(t, testrepo.New(instance.conn).SetOrganizationServingStateFixture(ctx, testrepo.SetOrganizationServingStateFixtureParams{
		ID: orgID, Whitelisted: whitelisted, Disabled: disabled,
	}))
}

func apiKeyLastAccessedAt(t *testing.T, ctx context.Context, instance *testInstance, key string) pgtype.Timestamptz {
	t.Helper()
	keyHash, err := auth.GetAPIKeyHash(key)
	require.NoError(t, err)
	row, err := keysrepo.New(instance.conn).GetAPIKeyByKeyHash(ctx, keyHash)
	require.NoError(t, err)
	return row.LastAccessedAt
}

// A key in a disabled organization is refused, whitelisted or not, and the
// refused request leaves last_accessed_at untouched: a refusal must never read
// as use of the key.
func TestAuthorizeAPIKeyInDisabledOrganizationIsRefusedWithoutRecordingUse(t *testing.T) {
	t.Parallel()

	for _, whitelisted := range []bool{true, false} {
		ctx, instance, _ := newProjectAccessTest(t)
		orgID := defaultMockUserInfo().Organizations[0].ID
		key := createTestAPIKey(t, ctx, instance, nil)
		setOrganizationServingState(t, ctx, instance, orgID, whitelisted, true)

		_, err := instance.authorizer.Authorize(t.Context(), key, apiKeyScheme)
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable)
		require.Equal(t, oops.CodeUnauthorized, shareable.Code)
		require.False(t, apiKeyLastAccessedAt(t, ctx, instance, key).Valid, "a refused request must not record use (whitelisted=%t)", whitelisted)

		// Enabled (and whitelisted) again, the key works and its use is recorded.
		setOrganizationServingState(t, ctx, instance, orgID, true, false)
		_, err = instance.authorizer.Authorize(t.Context(), key, apiKeyScheme)
		require.NoError(t, err)
		require.True(t, apiKeyLastAccessedAt(t, ctx, instance, key).Valid, "an admitted request records use")
	}
}

// A key refused for missing scopes is not recorded as used either.
func TestAuthorizeAPIKeyWithInsufficientScopesDoesNotRecordUse(t *testing.T) {
	t.Parallel()

	ctx, instance, _ := newProjectAccessTest(t)
	key := createTestAPIKey(t, ctx, instance, nil)
	scheme := *apiKeyScheme
	scheme.RequiredScopes = []string{"agent"}

	_, err := instance.authorizer.Authorize(t.Context(), key, &scheme)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
	require.False(t, apiKeyLastAccessedAt(t, ctx, instance, key).Valid)
}

// A legacy key the route's post-authentication check refuses (as the
// agent-only Platform MCP check does) is not recorded as used: use is recorded
// only once the whole request is admitted.
func TestAuthorizeAPIKeyRefusedAfterAuthenticationDoesNotRecordUse(t *testing.T) {
	t.Parallel()

	ctx, instance, _ := newProjectAccessTest(t)
	key := createTestAPIKey(t, ctx, instance, nil)
	refuse := func(context.Context) error { return oops.C(oops.CodeUnauthorized) }

	_, err := instance.authorizer.AuthorizeWithPostAuthenticationCheck(t.Context(), key, apiKeyScheme, refuse)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnauthorized, shareable.Code)
	require.False(t, apiKeyLastAccessedAt(t, ctx, instance, key).Valid, "a refused request must not record use")

	_, err = instance.authorizer.AuthorizeWithPostAuthenticationCheck(t.Context(), key, apiKeyScheme, func(context.Context) error { return nil })
	require.NoError(t, err)
	require.True(t, apiKeyLastAccessedAt(t, ctx, instance, key).Valid, "an admitted request records use")
}
