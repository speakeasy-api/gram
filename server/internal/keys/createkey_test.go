package keys_test

import (
	"crypto/rand"
	"math/big"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	gen "github.com/speakeasy-api/gram/server/gen/keys"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/must"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func randstr(length int) string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, length)
	for i := range b {
		n := must.Value(rand.Int(rand.Reader, big.NewInt(int64(len(charset)))))
		b[i] = charset[int(n.Int64())]
	}
	return "-" + string(b)
}

func TestKeysService_CreateKey(t *testing.T) {
	t.Parallel()

	t.Run("successful key creation with default scope", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)

		name := "test-api-key" + randstr(6)

		key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         name,
			Scopes:       []string{},
		})
		require.NoError(t, err)

		require.NotEmpty(t, key.ID)
		require.Equal(t, name, key.Name)
		require.NotEmpty(t, key.OrganizationID)
		require.NotEmpty(t, key.CreatedByUserID)
		require.NotNil(t, key.Key)
		require.NotEmpty(t, *key.Key)
		require.Greater(t, len(*key.Key), 64) // Should be prefix + token
		require.Contains(t, *key.Key, "gram_local_")
		require.NotEmpty(t, key.KeyPrefix)
		require.Equal(t, []string{"consumer"}, key.Scopes)
		require.NotEmpty(t, key.CreatedAt)
		require.NotEmpty(t, key.UpdatedAt)

		// Verify the key follows expected format
		require.Contains(t, key.KeyPrefix, "gram_local_")
		require.Greater(t, len(key.KeyPrefix), len("gram_local_"))

		afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeCount+1, afterCount)
	})

	t.Run("successful key creation with custom scope", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)

		name := "test-api-key" + randstr(6)

		key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         name,
			Scopes:       []string{"producer"},
		})
		require.NoError(t, err)

		require.NotEmpty(t, key.ID)
		require.Equal(t, name, key.Name)
		require.NotEmpty(t, key.OrganizationID)
		require.NotEmpty(t, key.CreatedByUserID)
		require.NotNil(t, key.Key)
		require.NotEmpty(t, *key.Key)
		require.Greater(t, len(*key.Key), 64) // Should be prefix + token
		require.Contains(t, *key.Key, "gram_local_")
		require.NotEmpty(t, key.KeyPrefix)
		require.Equal(t, []string{"producer"}, key.Scopes)
		require.NotEmpty(t, key.CreatedAt)
		require.NotEmpty(t, key.UpdatedAt)

		// Verify the key follows expected format
		require.Contains(t, key.KeyPrefix, "gram_local_")
		require.Greater(t, len(key.KeyPrefix), len("gram_local_"))

		afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeCount+1, afterCount)
	})

	t.Run("successful key creation with multiple scopes", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)

		name := "test-api-key" + randstr(6)

		key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         name,
			Scopes:       []string{"producer", "consumer"},
		})
		require.NoError(t, err)

		require.NotEmpty(t, key.ID)
		require.Equal(t, name, key.Name)
		require.NotEmpty(t, key.OrganizationID)
		require.NotEmpty(t, key.CreatedByUserID)
		require.NotNil(t, key.Key)
		require.NotEmpty(t, *key.Key)
		require.Greater(t, len(*key.Key), 64) // Should be prefix + token
		require.Contains(t, *key.Key, "gram_local_")
		require.NotEmpty(t, key.KeyPrefix)
		require.Equal(t, []string{"consumer", "producer"}, key.Scopes) // will be sorted
		require.NotEmpty(t, key.CreatedAt)
		require.NotEmpty(t, key.UpdatedAt)

		// Verify the key follows expected format
		require.Contains(t, key.KeyPrefix, "gram_local_")
		require.Greater(t, len(key.KeyPrefix), len("gram_local_"))

		afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeCount+1, afterCount)
	})

	t.Run("successful key creation with invalid scope", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)

		key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "test-api-key" + randstr(6),
			Scopes:       []string{"nonexistent_scope"},
		})
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
		require.Nil(t, key)

		afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeCount, afterCount)

	})

	t.Run("successful key creation with invalid scopes", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)

		key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "test-api-key" + randstr(6),
			Scopes:       []string{"nonexistent_scope", "consumer"}, // one valid, one invalid
		})
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
		require.Nil(t, key)

		afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeCount, afterCount)

	})

	t.Run("key creation without project context", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)

		// Ensure there's no project ID in the auth context
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		require.NotNil(t, authCtx)

		// Explicitly set projectID to nil
		originalProjectID := authCtx.ProjectID
		authCtx.ProjectID = nil
		ctxWithoutProject := contextvalues.SetAuthContext(ctx, authCtx)

		key, err := ti.service.CreateKey(ctxWithoutProject, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "org-scoped-key",
			Scopes:       []string{"consumer"},
		})
		require.NoError(t, err)

		require.NotEmpty(t, key.ID)
		require.Equal(t, "org-scoped-key", key.Name)
		require.Nil(t, key.ProjectID)

		afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeCount+1, afterCount)

		// Restore original project ID
		authCtx.ProjectID = originalProjectID
	})

	t.Run("unauthorized without auth context", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)

		// Create a context without auth
		ctxWithoutAuth := t.Context()

		_, err = ti.service.CreateKey(ctxWithoutAuth, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "unauthorized-key",
			Scopes:       []string{"consumer"},
		})
		require.Error(t, err)

		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)

		afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeCount, afterCount)
	})

	t.Run("multiple keys have unique tokens", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)

		key1, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "key-1",
			Scopes:       []string{"consumer"},
		})
		require.NoError(t, err)

		key2, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "key-2",
			Scopes:       []string{"consumer"},
		})
		require.NoError(t, err)

		require.NotEqual(t, key1.ID, key2.ID)
		require.NotEqual(t, *key1.Key, *key2.Key)
		require.NotEqual(t, key1.KeyPrefix, key2.KeyPrefix)

		afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeCount+2, afterCount)
	})
}

// Server-minted key namespaces (plugin distribution's plugins-, LiteLLM
// instance minting's litellm-) act as provenance discriminators during
// ingestion, so user key creation must reject every reserved prefix.
func TestKeysService_CreateKey_RejectsReservedPrefixes(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)

	for _, name := range []string{"plugins-hooks-sneaky", "litellm-sneaky"} {
		key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         name + randstr(6),
			Scopes:       []string{"hooks"},
		})
		require.Error(t, err)
		require.Nil(t, key)
		require.Contains(t, err.Error(), "reserved")
	}
}

func TestKeysService_CreateKey_AuditLogMetadata(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	name := "audit-create-key-metadata" + randstr(6)
	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
	require.NoError(t, err)

	key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{
		SessionToken: nil,
		Name:         name,
		Scopes:       []string{"producer", "consumer"},
	})
	require.NoError(t, err)
	require.NotNil(t, key)

	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionKeyCreate)
	require.NoError(t, err)
	require.Equal(t, string(audit.ActionKeyCreate), record.Action)
	require.Equal(t, "api_key", record.SubjectType)
	require.Equal(t, key.Name, record.SubjectDisplay)
	require.Empty(t, record.SubjectSlug)
	require.Nil(t, record.BeforeSnapshot)
	require.Nil(t, record.AfterSnapshot)

	metadata, err := audittest.DecodeAuditData(record.Metadata)
	require.NoError(t, err)
	require.Equal(t, []any{"consumer", "producer"}, metadata["scopes"])

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
	require.NoError(t, err)
	require.Equal(t, beforeCount+1, afterCount)
}

func TestKeysService_CreateKey_RefusesSupportAndImpersonatedSessions(t *testing.T) {
	t.Parallel()

	t.Run("support session refused for consumer scope", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		supportAuth := *authCtx
		supportAuth.IsAdmin = true
		supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
		supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)

		beforeAudit, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		beforeKeys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)

		key, err := ti.service.CreateKey(supportCtx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "support-consumer-key" + randstr(6),
			Scopes:       []string{"consumer"},
		})
		require.Nil(t, key)
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeForbidden, oopsErr.Code)

		afterKeys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)
		require.Len(t, afterKeys, len(beforeKeys))

		afterAudit, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeAudit, afterAudit)
	})

	t.Run("support session refused for hooks scope", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		supportAuth := *authCtx
		supportAuth.IsAdmin = true
		supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
		supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)

		beforeAudit, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		beforeKeys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)

		key, err := ti.service.CreateKey(supportCtx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "support-hooks-key" + randstr(6),
			Scopes:       []string{"hooks"},
		})
		require.Nil(t, key)
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeForbidden, oopsErr.Code)

		afterKeys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)
		require.Len(t, afterKeys, len(beforeKeys))

		afterAudit, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
		require.NoError(t, err)
		require.Equal(t, beforeAudit, afterAudit)
	})

	t.Run("impersonated user session refused", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		sessionID := uuid.NewString()
		require.NoError(t, ti.sessionManager.StoreSession(ctx, sessions.Session{
			SessionID:            sessionID,
			UserID:               mockidp.MockUserID,
			ActiveOrganizationID: authCtx.ActiveOrganizationID,
			ImpersonatorEmail:    "support-admin@example.com",
		}))
		impersonatedCtx, err := ti.sessionManager.Authenticate(ctx, sessionID)
		require.NoError(t, err)
		impersonatedCtx = withDefaultOrgAdminGrant(t, impersonatedCtx, ti.conn)

		beforeKeys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)

		for _, scopes := range [][]string{{"consumer"}, {"hooks"}} {
			key, createErr := ti.service.CreateKey(impersonatedCtx, &gen.CreateKeyPayload{
				SessionToken: nil,
				Name:         "impersonated-key" + randstr(6),
				Scopes:       scopes,
			})
			require.Nil(t, key)
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, createErr, &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code)
		}

		afterKeys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)
		require.Len(t, afterKeys, len(beforeKeys))
	})

	t.Run("admin with support session on another organization succeeds on own organization", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestKeysService(t)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		ownOrgAuth := *authCtx
		ownOrgAuth.IsAdmin = true
		ownOrgAuth.SupportOrganizationID = "other-organization"
		ownOrgCtx := contextvalues.WithValidatedSupportSession(ctx, &ownOrgAuth)

		key, err := ti.service.CreateKey(ownOrgCtx, &gen.CreateKeyPayload{
			SessionToken: nil,
			Name:         "own-org-key" + randstr(6),
			Scopes:       []string{"consumer"},
		})
		require.NoError(t, err)
		require.NotNil(t, key)
		require.NotEmpty(t, key.ID)
	})
}
