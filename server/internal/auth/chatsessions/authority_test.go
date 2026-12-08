package chatsessions_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/stretchr/testify/require"
)

func TestManagerAuthorize_DisabledOrganization(t *testing.T) {
	t.Parallel()
	assertLiveAuthorityRevoked(t, func(db *pgxpool.Pool, _ uuid.UUID) {
		_, err := adminrepo.New(db).AdminDisableOrganization(t.Context(), "org-123")
		require.NoError(t, err)
	})
}

func TestManagerAuthorize_RevokedBackingKey(t *testing.T) {
	t.Parallel()
	assertLiveAuthorityRevoked(t, func(db *pgxpool.Pool, key uuid.UUID) {
		_, err := keysrepo.New(db).DeleteAPIKey(t.Context(), keysrepo.DeleteAPIKeyParams{ID: key, OrganizationID: "org-123"})
		require.NoError(t, err)
	})
}

func TestManagerAuthorize_ExpiredBackingKey(t *testing.T) {
	t.Parallel()
	assertLiveAuthorityRevoked(t, func(db *pgxpool.Pool, _ uuid.UUID) {
		require.NoError(t, testrepo.New(db).SetAPIKeyExpiresAtFixture(t.Context(), testrepo.SetAPIKeyExpiresAtFixtureParams{KeyHash: "test-hash", ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true}}))
	})
}

func TestManagerAuthorize_DeletedProject(t *testing.T) {
	t.Parallel()
	assertLiveAuthorityRevoked(t, func(db *pgxpool.Pool, _ uuid.UUID) {
		_, err := projectsrepo.New(db).DeleteProject(t.Context(), uuid.MustParse(testProjectID))
		require.NoError(t, err)
	})
}

func assertLiveAuthorityRevoked(t *testing.T, revoke func(*pgxpool.Pool, uuid.UUID)) {
	t.Helper()
	mgr, _, db := newTestManager(t)
	advance := authorityClock(t, mgr)
	key := authorityKey(t, db)
	claims := testClaims()
	claims.APIKeyID = key.String()
	token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), token)
	require.NoError(t, err)
	revoke(db, key)
	// Admission remains cached strictly before the ten-second boundary.
	advance(10*time.Second - time.Nanosecond)
	_, err = mgr.Authorize(t.Context(), token)
	require.NoError(t, err)
	advance(time.Nanosecond)
	_, err = mgr.Authorize(t.Context(), token)
	requireUnauthorized(t, err)
	// These denials come from live state, not expiry or JTI revocation.
	validated, invalid, err := mgr.ValidateToken(t.Context(), token)
	require.NoError(t, err)
	require.False(t, invalid)
	require.True(t, validated.ExpiresAt.After(time.Now()))
}

func TestManagerAuthorize_RejectsForeignOrganization(t *testing.T) {
	t.Parallel()
	assertForeignClaimsRejected(t, true, false)
}

func TestManagerAuthorize_RejectsForeignProject(t *testing.T) {
	t.Parallel()
	assertForeignClaimsRejected(t, false, true)
}

func TestManagerAuthorize_RejectsForeignOrganizationAndProject(t *testing.T) {
	t.Parallel()
	assertForeignClaimsRejected(t, true, true)
}

func assertForeignClaimsRejected(t *testing.T, foreignOrg, foreignProject bool) {
	t.Helper()
	mgr, _, db := newTestManager(t)
	_, err := orgrepo.New(db).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{ID: "other-org", Name: "Other organization", Slug: "other-org"})
	require.NoError(t, err)
	other, err := projectsrepo.New(db).CreateProject(t.Context(), projectsrepo.CreateProjectParams{Name: "Other project", Slug: "other-project", OrganizationID: "other-org"})
	require.NoError(t, err)
	claims := testClaims()
	claims.APIKeyID = authorityKey(t, db).String()
	valid, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), valid)
	require.NoError(t, err)
	if foreignOrg {
		claims.OrgID = "other-org"
	}
	if foreignProject {
		claims.ProjectID = other.ID.String()
	}
	// Even correctly signed inconsistent claims cannot re-home a backing key.
	token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), token)
	requireUnauthorized(t, err)
}

func TestManagerAuthorize_AuthorityStoreFailure(t *testing.T) {
	t.Parallel()
	mgr, _, db := newTestManager(t)
	token, _, err := mgr.GenerateToken(t.Context(), testClaims(), "https://example.invalid", 3600)
	require.NoError(t, err)
	db.Close()
	_, err = mgr.Authorize(t.Context(), token)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnavailable, shareable.Code)
}

func TestManagerAuthorize_RejectsBackingKeyProjectMismatch(t *testing.T) {
	t.Parallel()
	mgr, _, db := newTestManager(t)
	other, err := projectsrepo.New(db).CreateProject(t.Context(), projectsrepo.CreateProjectParams{Name: "Sibling project", Slug: "sibling-project", OrganizationID: "org-123"})
	require.NoError(t, err)
	claims := testClaims()
	claims.APIKeyID = authorityKey(t, db).String()
	valid, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), valid)
	require.NoError(t, err)
	claims.ProjectID = other.ID.String()
	token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), token)
	requireUnauthorized(t, err)
}

func TestManagerAuthorize_RejectsBackingKeyWithoutChatScope(t *testing.T) {
	t.Parallel()
	mgr, _, db := newTestManager(t)
	key, err := keysrepo.New(db).CreateAPIKey(t.Context(), keysrepo.CreateAPIKeyParams{OrganizationID: "org-123", ProjectID: uuid.NullUUID{UUID: uuid.MustParse(testProjectID), Valid: true}, CreatedByUserID: "user-123", Name: "Consumer key", KeyPrefix: "consumer", KeyHash: "consumer-hash", Scopes: []string{"consumer"}})
	require.NoError(t, err)
	claims := testClaims()
	claims.APIKeyID = authorityKey(t, db).String()
	valid, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), valid)
	require.NoError(t, err)
	claims.APIKeyID = key.ID.String()
	token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), token)
	requireUnauthorized(t, err)
}

func TestManagerAuthorize_WarmAuthorityStillChecksToken(t *testing.T) {
	t.Parallel()
	mgr, _, db := newTestManager(t)
	claims := testClaims()
	claims.APIKeyID = authorityKey(t, db).String()
	token, jti, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), token)
	require.NoError(t, err)
	require.NoError(t, mgr.RevokeToken(t.Context(), jti))
	_, err = mgr.Authorize(t.Context(), token)
	requireUnauthorized(t, err)
	expired, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", -60)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), expired)
	requireUnauthorized(t, err)
	// Revoking one JTI must not poison another token sharing its authority tuple.
	fresh, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), fresh)
	require.NoError(t, err)
}

func TestManagerAuthorize_WarmAuthorityUsesCurrentTokenIdentity(t *testing.T) {
	t.Parallel()
	mgr, _, db := newTestManager(t)
	claims := testClaims()
	claims.APIKeyID = authorityKey(t, db).String()
	for _, user := range []string{"first-user", "second-user"} {
		claims.UserID = user
		claims.ExternalUserID = &user
		token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
		require.NoError(t, err)
		ctx, err := mgr.Authorize(t.Context(), token)
		require.NoError(t, err)
		auth, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		require.Equal(t, user, auth.UserID)
		require.Equal(t, user, auth.ExternalUserID)
		actor, ok := contextvalues.AuthenticatedActor(ctx)
		require.True(t, ok)
		require.Equal(t, "user:"+user, actor.String())
	}
}

func TestManagerAuthorize_WarmAuthoritySurvivesStoreOutage(t *testing.T) {
	t.Parallel()
	mgr, _, db := newTestManager(t)
	claims := testClaims()
	claims.APIKeyID = authorityKey(t, db).String()
	token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	_, err = mgr.Authorize(t.Context(), token)
	require.NoError(t, err)
	db.Close()
	// An unexpired positive snapshot avoids authority-store I/O on cache hits.
	_, err = mgr.Authorize(t.Context(), token)
	require.NoError(t, err)
}

// authorityClock controls only mutable-authority freshness, never JWT expiry.
func authorityClock(t *testing.T, mgr *chatsessions.Manager) func(time.Duration) {
	t.Helper()
	var nanos atomic.Int64
	nanos.Store(time.Now().UnixNano())
	chatsessions.TestingSetAuthorityClock(mgr, func() time.Time { return time.Unix(0, nanos.Load()) })
	return func(elapsed time.Duration) { nanos.Add(int64(elapsed)) }
}

func TestManagerAuthorize_ReenableOrganizationAfterCachedDenial(t *testing.T) {
	t.Parallel()
	for _, revokeKey := range []bool{false, true} {
		name := "retained key"
		if revokeKey {
			name = "revoked key"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mgr, _, db := newTestManager(t)
			advance := authorityClock(t, mgr)
			key := authorityKey(t, db)
			claims := testClaims()
			claims.APIKeyID = key.String()
			token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
			require.NoError(t, err)
			_, err = adminrepo.New(db).AdminDisableOrganization(t.Context(), claims.OrgID)
			require.NoError(t, err)
			_, err = mgr.Authorize(t.Context(), token)
			requireUnauthorized(t, err)
			if revokeKey {
				_, err = keysrepo.New(db).DeleteAPIKey(t.Context(), keysrepo.DeleteAPIKeyParams{ID: key, OrganizationID: claims.OrgID})
				require.NoError(t, err)
			}
			_, err = adminrepo.New(db).AdminEnableOrganization(t.Context(), claims.OrgID)
			require.NoError(t, err)
			advance(10*time.Second - time.Nanosecond)
			_, err = mgr.Authorize(t.Context(), token)
			requireUnauthorized(t, err)
			advance(time.Nanosecond)
			_, err = mgr.Authorize(t.Context(), token)
			if revokeKey {
				requireUnauthorized(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestManagerAuthorize_WhitelistChange(t *testing.T) {
	t.Parallel()
	for _, keyBacked := range []bool{true, false} {
		name := "no_key"
		if keyBacked {
			name = "key_backed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mgr, _, db := newTestManager(t)
			advance := authorityClock(t, mgr)
			claims := testClaims()
			claims.APIKeyID = ""
			if keyBacked {
				claims.APIKeyID = authorityKey(t, db).String()
			}
			token, _, err := mgr.GenerateToken(t.Context(), claims, "https://example.invalid", 3600)
			require.NoError(t, err)
			_, err = mgr.Authorize(t.Context(), token)
			require.NoError(t, err)
			_, err = adminrepo.New(db).SetOrganizationWhitelist(t.Context(), adminrepo.SetOrganizationWhitelistParams{ID: "org-123", Whitelisted: false, ExpectedWhitelisted: true})
			require.NoError(t, err)
			advance(10*time.Second - time.Nanosecond)
			_, err = mgr.Authorize(t.Context(), token)
			require.NoError(t, err)
			advance(time.Nanosecond)
			_, err = mgr.Authorize(t.Context(), token)
			if keyBacked {
				requireUnauthorized(t, err)
			} else {
				require.NoError(t, err)
			}
			_, err = adminrepo.New(db).SetOrganizationWhitelist(t.Context(), adminrepo.SetOrganizationWhitelistParams{ID: "org-123", Whitelisted: true, ExpectedWhitelisted: false})
			require.NoError(t, err)
			advance(10 * time.Second)
			_, err = mgr.Authorize(t.Context(), token)
			require.NoError(t, err)
		})
	}
}
