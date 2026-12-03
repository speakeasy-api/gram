package variations_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/variations"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestVariations_RBAC_ReadOps_DeniedWithNoGrants(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := ti.service.ListGlobal(ctx, &gen.ListGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestVariations_RBAC_ReadOps_AllowedWithBuildReadGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, authCtx.ProjectID.String())})

	_, err := ti.service.ListGlobal(ctx, &gen.ListGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestVariations_RBAC_ReadOps_AllowedWithBuildWriteGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err := ti.service.ListGlobal(ctx, &gen.ListGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestVariations_RBAC_ReadOps_DeniedWithWrongResourceID(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, uuid.NewString())})

	_, err := ti.service.ListGlobal(ctx, &gen.ListGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestVariations_RBAC_WriteOps_DeniedWithNoGrants(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := ti.service.UpsertGlobal(ctx, &gen.UpsertGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		SrcToolUrn:       "tools:http:my-source:my-tool",
		SrcToolName:      "my-tool",
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestVariations_RBAC_WriteOps_DeniedWithReadOnlyGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, authCtx.ProjectID.String())})

	_, err := ti.service.UpsertGlobal(ctx, &gen.UpsertGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		SrcToolUrn:       "tools:http:my-source:my-tool",
		SrcToolName:      "my-tool",
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func projectScopedMCPGrant(scope authz.Scope, projectID uuid.UUID) authz.Grant {
	return authz.NewGrantWithSelector(scope, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   authz.WildcardResource,
		authz.SelectorKeyProjectID:    projectID.String(),
	})
}

func TestVariations_RBAC_WriteOps_DeniedWithProjectWriteOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	require.NotNil(t, authCtx.ProjectID)

	seeded, err := ti.service.UpsertGlobal(ctx, &gen.UpsertGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		SrcToolUrn:       "tools:http:my-source:seeded-tool",
		SrcToolName:      "seeded-tool",
	})
	require.NoError(t, err)

	projectWriteCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()))

	_, err = ti.service.UpsertGlobal(projectWriteCtx, &gen.UpsertGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		SrcToolUrn:       "tools:http:my-source:my-tool",
		SrcToolName:      "my-tool",
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	_, err = ti.service.DeleteGlobal(projectWriteCtx, &gen.DeleteGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		VariationID:      seeded.Variation.ID,
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	_, err = ti.service.CreateGlobal(projectWriteCtx, &gen.CreateGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestVariations_RBAC_WriteOps_DeniedWithMCPReadOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	require.NotNil(t, authCtx.ProjectID)

	seeded, err := ti.service.UpsertGlobal(ctx, &gen.UpsertGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		SrcToolUrn:       "tools:http:my-source:seeded-tool",
		SrcToolName:      "seeded-tool",
	})
	require.NoError(t, err)

	mcpReadCtx := authztest.WithExactGrants(t, ctx, projectScopedMCPGrant(authz.ScopeMCPRead, *authCtx.ProjectID))

	_, err = ti.service.UpsertGlobal(mcpReadCtx, &gen.UpsertGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		SrcToolUrn:       "tools:http:my-source:my-tool",
		SrcToolName:      "my-tool",
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	_, err = ti.service.DeleteGlobal(mcpReadCtx, &gen.DeleteGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		VariationID:      seeded.Variation.ID,
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestVariations_RBAC_WriteOps_AllowedWithMCPWriteGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	require.NotNil(t, authCtx.ProjectID)

	mcpWriteCtx := authztest.WithExactGrants(t, ctx, projectScopedMCPGrant(authz.ScopeMCPWrite, *authCtx.ProjectID))

	_, err := ti.service.CreateGlobal(mcpWriteCtx, &gen.CreateGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	upserted, err := ti.service.UpsertGlobal(mcpWriteCtx, &gen.UpsertGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		SrcToolUrn:       "tools:http:my-source:my-tool",
		SrcToolName:      "my-tool",
	})
	require.NoError(t, err)

	_, err = ti.service.DeleteGlobal(mcpWriteCtx, &gen.DeleteGlobalPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		VariationID:      upserted.Variation.ID,
	})
	require.NoError(t, err)
}
