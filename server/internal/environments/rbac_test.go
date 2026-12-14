package environments_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/environments"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestEnvironments_RBAC_ReadOps_DeniedWithNoGrants(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := ti.service.ListEnvironments(ctx, &gen.ListEnvironmentsPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_ReadOps_AllowedWithBuildReadGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, authCtx.ProjectID.String())})

	_, err := ti.service.ListEnvironments(ctx, &gen.ListEnvironmentsPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestEnvironments_RBAC_ReadOps_AllowedWithBuildWriteGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err := ti.service.ListEnvironments(ctx, &gen.ListEnvironmentsPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestEnvironments_RBAC_ReadOps_DeniedWithWrongResourceID(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, uuid.NewString())})

	_, err := ti.service.ListEnvironments(ctx, &gen.ListEnvironmentsPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_WriteOps_DeniedWithNoGrants(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-test-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_WriteOps_DeniedWithReadOnlyGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, authCtx.ProjectID.String())})

	_, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-test-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_WriteOps_AllowedWithEnvironmentWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, envGrant(authz.ScopeEnvironmentWrite, authCtx.ProjectID.String()))

	_, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-test-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)
}

// project:write alone must NOT authorize creating an environment: the scope
// families are intentionally independent because env values include secrets.
func TestEnvironments_RBAC_Create_DeniedWithProjectWriteOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-test-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_Update_AllowedWithEnvironmentWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	env, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-update-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, envGrant(authz.ScopeEnvironmentWrite, authCtx.ProjectID.String()))

	_, err = ti.service.UpdateEnvironment(ctx, &gen.UpdateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             env.Slug,
		Description:      nil,
		Name:             nil,
		EntriesToUpdate: []*gen.EnvironmentEntryInput{
			{Name: "KEY", Value: new("value"), IsSecret: new(true)},
		},
		EntriesToRemove: []string{},
	})
	require.NoError(t, err)
}

// The customer-facing bug: environment:write alone was rejected because the
// handler gated on project:write. project:write must NOT authorize the update.
func TestEnvironments_RBAC_Update_DeniedWithProjectWriteOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	env, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-update-pw-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err = ti.service.UpdateEnvironment(ctx, &gen.UpdateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             env.Slug,
		Description:      nil,
		Name:             nil,
		EntriesToUpdate: []*gen.EnvironmentEntryInput{
			{Name: "KEY", Value: new("value"), IsSecret: new(true)},
		},
		EntriesToRemove: []string{},
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_Delete_AllowedWithEnvironmentWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	env, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-delete-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, envGrant(authz.ScopeEnvironmentWrite, authCtx.ProjectID.String()))

	err = ti.service.DeleteEnvironment(ctx, &gen.DeleteEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             env.Slug,
	})
	require.NoError(t, err)
}

// A missing slug must not be an existence oracle: unauthorized callers get
// forbidden whether or not the environment exists.
func TestEnvironments_RBAC_Update_MissingSlug_DeniedWithoutEnvironmentWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err := ti.service.UpdateEnvironment(ctx, &gen.UpdateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             types.Slug("does-not-exist"),
		Description:      nil,
		Name:             nil,
		EntriesToUpdate:  []*gen.EnvironmentEntryInput{},
		EntriesToRemove:  []string{},
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_Update_MissingSlug_NotFoundWithEnvironmentWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, envGrant(authz.ScopeEnvironmentWrite, authCtx.ProjectID.String()))

	_, err := ti.service.UpdateEnvironment(ctx, &gen.UpdateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             types.Slug("does-not-exist"),
		Description:      nil,
		Name:             nil,
		EntriesToUpdate:  []*gen.EnvironmentEntryInput{},
		EntriesToRemove:  []string{},
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

// project:write alone must NOT authorize deleting an environment.
func TestEnvironments_RBAC_Delete_DeniedWithProjectWriteOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	env, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-delete-pw-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	err = ti.service.DeleteEnvironment(ctx, &gen.DeleteEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             env.Slug,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// The idempotent no-op on a missing slug must not become an existence oracle:
// unauthorized callers get forbidden, not silent success.
func TestEnvironments_RBAC_Delete_MissingSlug_DeniedWithoutEnvironmentWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	err := ti.service.DeleteEnvironment(ctx, &gen.DeleteEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             types.Slug("does-not-exist"),
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_Delete_MissingSlug_NoopWithEnvironmentWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, envGrant(authz.ScopeEnvironmentWrite, authCtx.ProjectID.String()))

	err := ti.service.DeleteEnvironment(ctx, &gen.DeleteEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             types.Slug("does-not-exist"),
	})
	require.NoError(t, err)
}

// The source/toolset link handlers gate on environment:read, not project:write:
// binding an environment to a source or toolset exposes its secret values to a
// resource the caller can invoke, so the caller must already be able to read
// those secrets. project:write alone must NOT authorize them — otherwise a
// caller without environment:read could exfiltrate secrets by linking.

func TestEnvironments_RBAC_SetSourceLink_AllowedWithEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	// Create the environment with an environment:write grant, then downgrade to
	// environment:read to prove the link handler needs no more than read.
	ctx = authztest.WithExactGrants(t, ctx, envGrant(authz.ScopeEnvironmentWrite, authCtx.ProjectID.String()))
	env, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-set-source-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)

	ctx = authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		envGrant(authz.ScopeEnvironmentRead, authCtx.ProjectID.String()),
	)
	_, err = ti.service.SetSourceEnvironmentLink(ctx, &gen.SetSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-source",
		EnvironmentID:    env.ID,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestEnvironments_RBAC_SetSourceLink_DeniedWithProjectWriteOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err := ti.service.SetSourceEnvironmentLink(ctx, &gen.SetSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-source",
		EnvironmentID:    uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// A grant naming one environment authorizes linking that environment and no
// other: the link check targets the selected environment, not the project.
func TestEnvironments_RBAC_SetSourceLink_SingleEnvironmentGrantCoversOnlyThatEnvironment(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, envGrant(authz.ScopeEnvironmentWrite, authCtx.ProjectID.String()))
	granted, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-link-granted-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)
	other, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-link-other-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)

	ctx = authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, granted.ID),
	)

	_, err = ti.service.SetSourceEnvironmentLink(ctx, &gen.SetSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-source-granted",
		EnvironmentID:    granted.ID,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	_, err = ti.service.SetSourceEnvironmentLink(ctx, &gen.SetSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-source-other",
		EnvironmentID:    other.ID,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_SetSourceLink_MissingEnvironmentNotFoundWithEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		envGrant(authz.ScopeEnvironmentRead, authCtx.ProjectID.String()),
	)

	_, err := ti.service.SetSourceEnvironmentLink(ctx, &gen.SetSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-source",
		EnvironmentID:    uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestEnvironments_RBAC_DeleteSourceLink_AllowedWithEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		envGrant(authz.ScopeEnvironmentRead, authCtx.ProjectID.String()),
	)

	// No existing link: the handler no-ops, but must still pass authz.
	err := ti.service.DeleteSourceEnvironmentLink(ctx, &gen.DeleteSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-source-missing",
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestEnvironments_RBAC_DeleteSourceLink_DeniedWithProjectWriteOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	err := ti.service.DeleteSourceEnvironmentLink(ctx, &gen.DeleteSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-source-missing",
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// Removing a link takes the same grant as creating it: environment:read on the
// linked environment.
func TestEnvironments_RBAC_DeleteSourceLink_SingleEnvironmentGrantCoversOnlyThatEnvironment(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		envGrant(authz.ScopeEnvironmentWrite, authCtx.ProjectID.String()),
	)
	granted, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-unlink-granted-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)
	other, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "rbac-unlink-other-env",
		Description:      nil,
		Entries:          []*gen.EnvironmentEntryInput{},
	})
	require.NoError(t, err)
	for slug, environmentID := range map[string]string{"rbac-unlink-granted": granted.ID, "rbac-unlink-other": other.ID} {
		_, err = ti.service.SetSourceEnvironmentLink(ctx, &gen.SetSourceEnvironmentLinkPayload{
			SourceKind:       gen.SourceKind("http"),
			SourceSlug:       slug,
			EnvironmentID:    environmentID,
			SessionToken:     nil,
			ProjectSlugInput: nil,
		})
		require.NoError(t, err)
	}

	ctx = authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, granted.ID),
	)

	err = ti.service.DeleteSourceEnvironmentLink(ctx, &gen.DeleteSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-unlink-granted",
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	err = ti.service.DeleteSourceEnvironmentLink(ctx, &gen.DeleteSourceEnvironmentLinkPayload{
		SourceKind:       gen.SourceKind("http"),
		SourceSlug:       "rbac-unlink-other",
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_SetToolsetLink_DeniedWithProjectWriteOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err := ti.service.SetToolsetEnvironmentLink(ctx, &gen.SetToolsetEnvironmentLinkPayload{
		ToolsetID:        uuid.NewString(),
		EnvironmentID:    uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestEnvironments_RBAC_DeleteToolsetLink_AllowedWithEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	toolsetID := uuid.NewString()
	ctx = authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeMCPWrite, toolsetID),
		envGrant(authz.ScopeEnvironmentRead, authCtx.ProjectID.String()),
	)

	// No existing link: the handler no-ops, but must still pass authz.
	err := ti.service.DeleteToolsetEnvironmentLink(ctx, &gen.DeleteToolsetEnvironmentLinkPayload{
		ToolsetID:        toolsetID,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestEnvironments_RBAC_DeleteToolsetLink_DeniedWithProjectWriteOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	err := ti.service.DeleteToolsetEnvironmentLink(ctx, &gen.DeleteToolsetEnvironmentLinkPayload{
		ToolsetID:        uuid.NewString(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// Clone shares the slug-miss authz gate with update/delete.
func TestEnvironments_RBAC_Clone_MissingSlug_DeniedWithoutEnvironmentWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())})

	_, err := ti.service.CloneEnvironment(ctx, &gen.CloneEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Slug:             types.Slug("does-not-exist"),
		NewName:          "rbac-clone-missing-target",
		CopyValues:       nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}
