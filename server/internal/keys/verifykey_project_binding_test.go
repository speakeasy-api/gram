package keys_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/keys"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
)

// authenticateTestKey stores an API key with the given project binding and
// returns the context that key authentication builds for it.
func authenticateTestKey(t *testing.T, ctx context.Context, ti *testInstance, projectID uuid.NullUUID) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	rawKey := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(rawKey)
	require.NoError(t, err)
	_, err = keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       projectID,
		CreatedByUserID: authCtx.UserID,
		Name:            "binding-" + uuid.NewString()[:8],
		KeyPrefix:       rawKey[:16],
		KeyHash:         keyHash,
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)

	keyCtx, err := ti.keyAuth.KeyBasedAuth(t.Context(), rawKey, []string{"consumer"})
	require.NoError(t, err)
	return keyCtx
}

func TestKeysService_VerifyKey_ProjectBoundKeySeesOwnProjectOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	authCtx := testAuthContext(t, ctx)
	projectA := *authCtx.ProjectID
	projectB, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Second project",
		Slug:           "second-project",
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)

	t.Run("project-bound key", func(t *testing.T) {
		t.Parallel()
		keyCtx := authenticateTestKey(t, ctx, ti, uuid.NullUUID{UUID: projectA, Valid: true})

		result, err := ti.service.VerifyKey(keyCtx, &gen.VerifyKeyPayload{ApikeyToken: &tok})
		require.NoError(t, err)
		require.Len(t, result.Projects, 1)
		require.Equal(t, projectA.String(), result.Projects[0].ID)
		require.Equal(t, authCtx.ActiveOrganizationID, result.Organization.ID)
	})

	t.Run("organization-wide key", func(t *testing.T) {
		t.Parallel()
		keyCtx := authenticateTestKey(t, ctx, ti, uuid.NullUUID{UUID: uuid.Nil, Valid: false})

		result, err := ti.service.VerifyKey(keyCtx, &gen.VerifyKeyPayload{ApikeyToken: &tok})
		require.NoError(t, err)
		ids := make([]string, 0, len(result.Projects))
		for _, p := range result.Projects {
			ids = append(ids, p.ID)
		}
		require.ElementsMatch(t, []string{projectA.String(), projectB.ID.String()}, ids)
	})
}

func TestKeyBasedAuth_RecordsCredentialProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	projectA := *testAuthContext(t, ctx).ProjectID

	bound := authenticateTestKey(t, ctx, ti, uuid.NullUUID{UUID: projectA, Valid: true})
	got, ok := contextvalues.CredentialProject(bound)
	require.True(t, ok)
	require.Equal(t, projectA, got)

	unbound := authenticateTestKey(t, ctx, ti, uuid.NullUUID{UUID: uuid.Nil, Valid: false})
	_, ok = contextvalues.CredentialProject(unbound)
	require.False(t, ok)
}
