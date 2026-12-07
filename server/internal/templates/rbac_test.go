package templates_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/templates"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestTemplates_RBAC_ReadOps_DeniedWithNoGrants(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := ti.service.ListTemplates(ctx, &gen.ListTemplatesPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestTemplates_RBAC_ReadOps_AllowedWithBuildReadGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, authCtx.ProjectID.String())})

	_, err := ti.service.ListTemplates(ctx, &gen.ListTemplatesPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestTemplates_RBAC_ReadOps_AllowedWithBuildWriteGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err := ti.service.ListTemplates(ctx, &gen.ListTemplatesPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestTemplates_RBAC_ReadOps_DeniedWithWrongResourceID(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, uuid.NewString())})

	_, err := ti.service.ListTemplates(ctx, &gen.ListTemplatesPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestTemplates_RBAC_WriteOps_DeniedWithNoGrants(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := ti.service.CreateTemplate(ctx, &gen.CreateTemplatePayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		Name:             "test-template",
		Prompt:           "hello",
		Description:      nil,
		Arguments:        nil,
		Engine:           "",
		Kind:             "",
		ToolsHint:        nil,
		ToolUrnsHint:     nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestTemplates_RBAC_WriteOps_DeniedWithReadOnlyGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, authCtx.ProjectID.String())})

	_, err := ti.service.CreateTemplate(ctx, &gen.CreateTemplatePayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		Name:             "test-template",
		Prompt:           "hello",
		Description:      nil,
		Arguments:        nil,
		Engine:           "",
		Kind:             "",
		ToolsHint:        nil,
		ToolUrnsHint:     nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestTemplates_RBAC_WriteOps_AllowedWithBuildWriteGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	name := "nonexistent-template"
	err := ti.service.DeleteTemplate(ctx, &gen.DeleteTemplatePayload{
		ID:               nil,
		Name:             &name,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestTemplates_RBAC_UpdateTemplateName_RequiresMCPWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	require.NotNil(t, authCtx.ProjectID)

	created, err := ti.service.CreateTemplate(ctx, &gen.CreateTemplatePayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		Name:             "rename-rbac-template",
		Prompt:           "hello",
		Description:      nil,
		Arguments:        nil,
		Engine:           "",
		Kind:             "prompt",
		ToolsHint:        []string{},
		ToolUrnsHint:     nil,
	})
	require.NoError(t, err)

	projectWriteOnlyCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()))
	_, err = ti.service.UpdateTemplate(projectWriteOnlyCtx, &gen.UpdateTemplatePayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               created.Template.ID,
		Name:             new("renamed-template"),
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestTemplates_RBAC_UpdateTemplateDescription_PreservesAliasAndArguments(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	require.NotNil(t, authCtx.ProjectID)

	args := `{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`
	created, err := ti.service.CreateTemplate(ctx, &gen.CreateTemplatePayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		Name:             "aliased-desc-template",
		Prompt:           "Hello {{name}}",
		Description:      new("Original description"),
		Arguments:        &args,
		Engine:           "mustache",
		Kind:             "prompt",
		ToolsHint:        []string{},
		ToolUrnsHint:     nil,
	})
	require.NoError(t, err)

	// Rename with admin grants to establish a global variation alias.
	aliased, err := ti.service.UpdateTemplate(ctx, &gen.UpdateTemplatePayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               created.Template.ID,
		Name:             new("aliased-display-name"),
		Prompt:           new("Hello {{name}}"),
		Description:      new("Original description"),
		Arguments:        &args,
		Engine:           new("mustache"),
		Kind:             new("prompt"),
	})
	require.NoError(t, err)
	require.Equal(t, "aliased-display-name", aliased.Template.Name)

	// A project:write-only caller saving a description-only update without Name
	// succeeds and preserves both the alias and the argument schema.
	projectWriteOnlyCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()))
	updated, err := ti.service.UpdateTemplate(projectWriteOnlyCtx, &gen.UpdateTemplatePayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		ID:               aliased.Template.ID,
		Prompt:           new("Hello {{name}}"),
		Description:      new("Updated description"),
		Arguments:        &args,
		Engine:           new("mustache"),
		Kind:             new("prompt"),
	})
	require.NoError(t, err)
	require.Equal(t, "Updated description", updated.Template.Description)
	require.Equal(t, "aliased-display-name", updated.Template.Name)
	require.JSONEq(t, args, updated.Template.Schema)
}
