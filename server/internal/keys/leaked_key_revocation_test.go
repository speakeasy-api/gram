package keys_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func newLeakedKeyRevocation(t *testing.T, ti *testInstance) keys.LeakedAPIKeyRevocation {
	t.Helper()
	return keys.LeakedAPIKeyRevocation{DB: ti.conn, Audit: audit.NewLogger(), Logger: testenv.NewLogger(t)}
}

// createKeyWithPlaintext stores a key with the given plaintext and one policy
// grant, and returns its id and hash.
func createKeyWithPlaintext(t *testing.T, ctx context.Context, ti *testInstance, name, plaintext string) (uuid.UUID, string) {
	t.Helper()
	authCtx := testAuthContext(t, ctx)
	keyHash, err := auth.GetAPIKeyHash(plaintext)
	require.NoError(t, err)
	key, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		CreatedByUserID: authCtx.UserID,
		Name:            name,
		KeyPrefix:       plaintext[:len(auth.APIKeyPrefix("local"))+5],
		KeyHash:         keyHash,
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)
	upsertGrant(t, ctx, ti, urn.NewAPIKeyPrincipal(key.ID), authz.ScopeProjectRead, authCtx.ProjectID.String())
	return key.ID, keyHash
}

func TestLeakedAPIKeyRevocation_RevokesLegacyAndChecksummedKeys(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	authCtx := testAuthContext(t, ctx)

	legacyID, legacyHash := createKeyWithPlaintext(t, ctx, ti, "leaked-legacy", auth.APIKeyPrefix("local")+strings.Repeat("0123456789abcdef", 4))
	minted, _, _, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("local"))
	require.NoError(t, err)
	newID, newHash := createKeyWithPlaintext(t, ctx, ti, "leaked-checksummed", minted)
	keptID, _ := createKeyWithPlaintext(t, ctx, ti, "not-leaked", auth.APIKeyPrefix("local")+strings.Repeat("fedcba9876543210", 4))

	revokesBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)

	revoked, err := newLeakedKeyRevocation(t, ti).Revoke(ctx, []string{legacyHash, newHash, legacyHash})
	require.NoError(t, err)
	require.ElementsMatch(t, []keys.RevokedLeakedAPIKey{
		{ID: legacyID, OrganizationID: authCtx.ActiveOrganizationID, KeyHash: legacyHash},
		{ID: newID, OrganizationID: authCtx.ActiveOrganizationID, KeyHash: newHash},
	}, revoked, "a hash listed twice is revoked once")

	for _, hash := range []string{legacyHash, newHash} {
		_, err := keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, hash)
		require.ErrorIs(t, err, pgx.ErrNoRows, "a revoked key no longer authenticates")
	}
	kept, err := keysrepo.New(ti.conn).GetAPIKeyByID(ctx, keysrepo.GetAPIKeyByIDParams{ID: keptID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	require.False(t, kept.Deleted)

	revokesAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	require.Equal(t, revokesBefore+2, revokesAfter)
	entry, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionKeyRevoke, legacyID.String())
	require.NoError(t, err)
	require.Equal(t, "system", entry.ActorType)
	require.Equal(t, keys.LeakedAPIKeyRevokerComponent, entry.ActorID)
	require.Equal(t, "Revoked automatically because the key was found in public", entry.ActorDisplay)

	grants, err := accessrepo.New(ti.conn).GetPrincipalGrants(ctx, accessrepo.GetPrincipalGrantsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrns:  []string{urn.NewAPIKeyPrincipal(legacyID).String(), urn.NewAPIKeyPrincipal(newID).String()},
	})
	require.NoError(t, err)
	require.Empty(t, grants, "a revoked key's policy grants go with it")
}

func TestLeakedAPIKeyRevocation_UnknownAndAlreadyRevokedAreNoOps(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	revocation := newLeakedKeyRevocation(t, ti)

	_, keyHash := createKeyWithPlaintext(t, ctx, ti, "leaked-twice", auth.APIKeyPrefix("local")+strings.Repeat("abcdef0123456789", 4))
	unknownHash, err := auth.GetAPIKeyHash(auth.APIKeyPrefix("local") + strings.Repeat("9", 64))
	require.NoError(t, err)

	revoked, err := revocation.Revoke(ctx, []string{unknownHash})
	require.NoError(t, err)
	require.Empty(t, revoked, "an unknown token is ignored")

	revoked, err = revocation.Revoke(ctx, []string{keyHash})
	require.NoError(t, err)
	require.Len(t, revoked, 1)

	revokesBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	revoked, err = revocation.Revoke(ctx, []string{keyHash})
	require.NoError(t, err)
	require.Empty(t, revoked, "an already revoked key is left alone")
	revokesAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyRevoke)
	require.NoError(t, err)
	require.Equal(t, revokesBefore, revokesAfter, "no second audit entry")

	revoked, err = revocation.Revoke(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, revoked)
}
