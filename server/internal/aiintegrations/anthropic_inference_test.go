package aiintegrations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	gen "github.com/speakeasy-api/gram/server/gen/ai_integrations"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/aiintegrations/repo"
	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/anthropicinference"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/stretchr/testify/require"
)

func TestInferenceSetupLifecycle(t *testing.T) {
	t.Parallel()
	ctx, conn, service, orgID := newInferenceTestService(t)
	empty, err := service.GetAnthropicInferenceConfig(ctx, &gen.GetAnthropicInferenceConfigPayload{})
	require.NoError(t, err)
	require.Nil(t, empty.ID)
	pending, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{})
	require.NoError(t, err)
	require.NotNil(t, pending.ID)
	require.False(t, pending.Enabled)
	require.False(t, pending.HasSigningSecret)
	resolver := NewAnthropicInferenceResolver(conn, service.store.keys)
	binding, err := resolver.Resolve(ctx, *pending.ID)
	require.NoError(t, err)
	require.Equal(t, orgID, binding.OrganizationID)
	require.Empty(t, binding.SigningSecrets)
	repeated, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{})
	require.NoError(t, err)
	require.Equal(t, pending.ID, repeated.ID)
	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-inference-secret-one"))
	enabled := true
	saved, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: &secret, Enabled: &enabled})
	require.NoError(t, err)
	require.Equal(t, pending.ID, saved.ID)
	require.True(t, saved.Enabled)
	require.True(t, saved.HasSigningSecret)
	row, err := service.store.repo.GetAnthropicInferenceConfig(ctx, orgID)
	require.NoError(t, err)
	require.NotContains(t, row.ApiKeyEncrypted.String, secret)
	require.NotContains(t, *saved.WebhookPath, secret)
	binding, err = resolver.Resolve(ctx, *saved.ID)
	require.NoError(t, err)
	require.Equal(t, []string{secret}, binding.SigningSecrets)
	schedules, err := service.store.repo.ListSyncSchedules(ctx, row.ID)
	require.NoError(t, err)
	require.Empty(t, schedules, "push hooks must not create polling schedules")
	events, err := auditrepo.New(conn).ListAuditLogs(ctx, auditrepo.ListAuditLogsParams{OrganizationID: orgID, Action: pgtype.Text{String: "ai_integration:upsert", Valid: true}})
	require.NoError(t, err)
	require.Len(t, events, 3)
	for _, event := range events {
		require.NotContains(t, string(event.BeforeSnapshot), secret)
		require.NotContains(t, string(event.AfterSnapshot), secret)
	}
	require.NoError(t, service.DeleteAnthropicInferenceConfig(ctx, &gen.DeleteAnthropicInferenceConfigPayload{}))
	_, err = resolver.Resolve(ctx, *saved.ID)
	require.Error(t, err)
	fresh, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{})
	require.NoError(t, err)
	require.NotEqual(t, saved.ID, fresh.ID)
}

func TestInferenceRotationExpiresPreviousSecret(t *testing.T) {
	t.Parallel()
	ctx, conn, service, orgID := newInferenceTestService(t)
	first := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-inference-secret-one"))
	second := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-inference-secret-two"))
	enabled := true
	saved, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: &first, Enabled: &enabled})
	require.NoError(t, err)
	rotated, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: &second})
	require.NoError(t, err)
	require.Equal(t, saved.ID, rotated.ID)
	resolver := NewAnthropicInferenceResolver(conn, service.store.keys)
	binding, err := resolver.Resolve(ctx, *saved.ID)
	require.NoError(t, err)
	require.Equal(t, []string{second, first}, binding.SigningSecrets)
	row, err := service.store.repo.GetAnthropicInferenceConfig(ctx, orgID)
	require.NoError(t, err)
	secrets, err := decryptInferenceSecrets(ctx, service.store.keys, nil, row)
	require.NoError(t, err)
	secrets.PreviousExpiresAt = time.Now().Add(-time.Minute)
	plaintext, err := json.Marshal(secrets)
	require.NoError(t, err)
	require.NoError(t, service.store.keys.Store(ctx, nil, orgID, aiproviderkeys.AIIntegrationConfigs, plaintext, func(ctx context.Context, copies orgencryption.Copies, generation int64) (bool, error) {
		_, err := service.store.repo.UpdateAnthropicInferenceConfig(ctx, repo.UpdateAnthropicInferenceConfigParams{OrgCopy: copies.Org, Enabled: true, ID: row.ID, OrganizationID: orgID, ProjectID: row.ProjectID, DecidedGeneration: generation})
		if err != nil {
			return false, fmt.Errorf("update inference config: %w", err)
		}
		return true, nil
	}))
	binding, err = resolver.Resolve(ctx, *saved.ID)
	require.NoError(t, err)
	require.Equal(t, []string{second}, binding.SigningSecrets)
}

func TestInferenceConfigRequiresOrganizationAdmin(t *testing.T) {
	t.Parallel()
	ctx, _, service, orgID := newInferenceTestService(t)
	reader := authz.GrantsToContext(ctx, []authz.Grant{authz.NewGrant(authz.ScopeOrgRead, orgID)})
	_, err := service.GetAnthropicInferenceConfig(reader, &gen.GetAnthropicInferenceConfigPayload{})
	require.Error(t, err)
	_, err = service.UpsertAnthropicInferenceConfig(reader, &gen.UpsertAnthropicInferenceConfigPayload{})
	require.Error(t, err)
	require.Error(t, service.DeleteAnthropicInferenceConfig(reader, &gen.DeleteAnthropicInferenceConfigPayload{}))
	foreign := authz.GrantsToContext(ctx, []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, "org_other")})
	_, err = service.UpsertAnthropicInferenceConfig(foreign, &gen.UpsertAnthropicInferenceConfigPayload{})
	require.Error(t, err)
}

func TestInferenceConfigRejectsInvalidAndMissingSecrets(t *testing.T) {
	t.Parallel()
	ctx, _, service, _ := newInferenceTestService(t)
	enabled := true
	_, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{Enabled: &enabled})
	require.Error(t, err)
	_, err = service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: conv.PtrEmpty("EXAMPLE-invalid-secret")})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "EXAMPLE-invalid-secret")
	config, err := service.GetAnthropicInferenceConfig(ctx, &gen.GetAnthropicInferenceConfigPayload{})
	require.NoError(t, err)
	require.Nil(t, config.ID)
}

func TestInferenceResolverRejectsDeletedProject(t *testing.T) {
	t.Parallel()
	ctx, conn, service, _ := newInferenceTestService(t)
	saved, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{})
	require.NoError(t, err)
	resolver := NewAnthropicInferenceResolver(conn, service.store.keys)
	binding, err := resolver.Resolve(ctx, *saved.ID)
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, binding.ProjectID)
	_, err = projectsrepo.New(conn).DeleteProject(ctx, binding.ProjectID)
	require.NoError(t, err)
	_, err = resolver.Resolve(ctx, *saved.ID)
	require.Error(t, err)
}

func TestInferenceResolverReportsDisabledOrganization(t *testing.T) {
	t.Parallel()
	ctx, conn, service, orgID := newInferenceTestService(t)
	saved, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{})
	require.NoError(t, err)
	resolver := NewAnthropicInferenceResolver(conn, service.store.keys)

	_, err = adminrepo.New(conn).AdminDisableOrganization(ctx, orgID)
	require.NoError(t, err)
	binding, err := resolver.Resolve(ctx, *saved.ID)
	require.NoError(t, err, "the binding still resolves so the webhook can verify the signature before denying")
	require.True(t, binding.OrganizationDisabled)

	_, err = adminrepo.New(conn).AdminEnableOrganization(ctx, orgID)
	require.NoError(t, err)
	binding, err = resolver.Resolve(ctx, *saved.ID)
	require.NoError(t, err)
	require.False(t, binding.OrganizationDisabled)
	require.Equal(t, orgID, binding.OrganizationID)
}

// Switching the integration off yields not found, except while the
// organization is disabled, when signed requests must still reach the deny.
func TestInferenceResolverDisabledOrganizationOverridesSwitchedOffIntegration(t *testing.T) {
	t.Parallel()
	ctx, conn, service, orgID := newInferenceTestService(t)
	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-inference-secret-off"))
	enabled := false
	saved, err := service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: &secret, Enabled: &enabled})
	require.NoError(t, err)
	resolver := NewAnthropicInferenceResolver(conn, service.store.keys)

	_, err = resolver.Resolve(ctx, *saved.ID)
	require.ErrorIs(t, err, anthropicinference.ErrIntegrationUnavailable)

	_, err = adminrepo.New(conn).AdminDisableOrganization(ctx, orgID)
	require.NoError(t, err)
	binding, err := resolver.Resolve(ctx, *saved.ID)
	require.NoError(t, err)
	require.True(t, binding.OrganizationDisabled)
	require.Equal(t, []string{secret}, binding.SigningSecrets)
}

func TestInferenceRapidRotationsPreserveOriginalExpiry(t *testing.T) {
	t.Parallel()
	ctx, conn, service, orgID := newInferenceTestService(t)
	var saved *gen.AnthropicInferenceConfig
	keys := []string{}
	for _, label := range []string{"one", "two", "three"} {
		key := "whsec_" + base64.StdEncoding.EncodeToString([]byte("EXAMPLE-signing-secret-"+label))
		keys = append(keys, key)
		var err error
		saved, err = service.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{SigningSecret: &key, Enabled: conv.PtrEmpty(true)})
		require.NoError(t, err)
	}
	resolver := NewAnthropicInferenceResolver(conn, service.store.keys)
	binding, err := resolver.Resolve(ctx, *saved.ID)
	require.NoError(t, err)
	require.ElementsMatch(t, keys, binding.SigningSecrets)
	row, err := service.store.repo.GetAnthropicInferenceConfig(ctx, orgID)
	require.NoError(t, err)
	secrets, err := decryptInferenceSecrets(ctx, service.store.keys, nil, row)
	require.NoError(t, err)
	require.Len(t, secrets.Overlap, 1)
	originalExpiry := secrets.Overlap[0].ExpiresAt
	secrets.rotate("EXAMPLE-four", originalExpiry.Add(-time.Minute))
	require.Equal(t, originalExpiry, secrets.Overlap[0].ExpiresAt)
	secrets.rotate("EXAMPLE-five", originalExpiry)
	for _, key := range secrets.Overlap {
		require.NotEqual(t, keys[0], key.Secret)
	}
}
