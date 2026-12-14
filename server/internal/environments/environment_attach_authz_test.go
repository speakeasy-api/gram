package environments_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/environments"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

func asLegacyProducerKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil
	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

func requireForbiddenErr(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestSetSourceEnvironmentLink_RequiresProjectWriteEnvironmentReadAndEnforcedRBAC(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	adminCtx := authztest.WithAdminGrants(ctx)
	env, err := repo.New(ti.conn).CreateEnvironment(adminCtx, repo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           "source-link-env",
		Slug:           "source-link-env-" + uuid.NewString()[:8],
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	sourceSlug := "source-" + uuid.NewString()[:8]
	payload := &gen.SetSourceEnvironmentLinkPayload{
		SourceKind:    gen.SourceKind("http"),
		SourceSlug:    sourceSlug,
		EnvironmentID: env.ID.String(),
	}

	// environment:read without project:write must be refused.
	envReadOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()))
	_, err = ti.service.SetSourceEnvironmentLink(envReadOnly, payload)
	requireForbiddenErr(t, err)

	// project:write without environment:read must be refused.
	projectWriteOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()))
	_, err = ti.service.SetSourceEnvironmentLink(projectWriteOnly, payload)
	requireForbiddenErr(t, err)

	// Legacy producer key must be refused.
	_, err = ti.service.SetSourceEnvironmentLink(asLegacyProducerKey(t, ctx), payload)
	requireForbiddenErr(t, err)

	_, err = repo.New(ti.conn).GetEnvironmentForSource(adminCtx, repo.GetEnvironmentForSourceParams{
		SourceKind: "http",
		SourceSlug: sourceSlug,
		ProjectID:  *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// Both project:write and environment:read succeed.
	both := authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()),
	)
	link, err := ti.service.SetSourceEnvironmentLink(both, payload)
	require.NoError(t, err)
	require.Equal(t, env.ID.String(), link.EnvironmentID)

	// Deleting the link without project:write must also be refused.
	delPayload := &gen.DeleteSourceEnvironmentLinkPayload{
		SourceKind: gen.SourceKind("http"),
		SourceSlug: sourceSlug,
	}
	err = ti.service.DeleteSourceEnvironmentLink(envReadOnly, delPayload)
	requireForbiddenErr(t, err)

	// Deleting with a legacy producer key must be refused.
	err = ti.service.DeleteSourceEnvironmentLink(asLegacyProducerKey(t, ctx), delPayload)
	requireForbiddenErr(t, err)

	// Link persists after refused deletes.
	stillLinked, err := repo.New(ti.conn).GetEnvironmentForSource(adminCtx, repo.GetEnvironmentForSourceParams{
		SourceKind: "http",
		SourceSlug: sourceSlug,
		ProjectID:  *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.Equal(t, env.ID, stillLinked.ID)

	// Deleting with both project:write and environment:read succeeds.
	require.NoError(t, ti.service.DeleteSourceEnvironmentLink(both, delPayload))
}

func TestSetToolsetEnvironmentLink_RequiresMCPWriteEnvironmentReadAndEnforcedRBAC(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	adminCtx := authztest.WithAdminGrants(ctx)
	env, err := repo.New(ti.conn).CreateEnvironment(adminCtx, repo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           "toolset-link-env",
		Slug:           "toolset-link-env-" + uuid.NewString()[:8],
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	toolset, err := toolsets_repo.New(ti.conn).CreateToolset(adminCtx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Link Target",
		Slug:                   "link-target-" + uuid.NewString()[:8],
		Description:            pgtype.Text{String: "", Valid: false},
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	otherToolset, err := toolsets_repo.New(ti.conn).CreateToolset(adminCtx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Other Toolset",
		Slug:                   "other-toolset-" + uuid.NewString()[:8],
		Description:            pgtype.Text{String: "", Valid: false},
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	payload := &gen.SetToolsetEnvironmentLinkPayload{
		ToolsetID:     toolset.ID.String(),
		EnvironmentID: env.ID.String(),
	}

	// environment:read without mcp:write on the toolset must be refused.
	envReadOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()))
	_, err = ti.service.SetToolsetEnvironmentLink(envReadOnly, payload)
	requireForbiddenErr(t, err)

	// mcp:write on a different toolset plus environment:read must be refused.
	wrongToolsetWrite := authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeMCPWrite, otherToolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()),
	)
	_, err = ti.service.SetToolsetEnvironmentLink(wrongToolsetWrite, payload)
	requireForbiddenErr(t, err)

	// mcp:write on the toolset without environment:read must be refused.
	mcpWriteOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))
	_, err = ti.service.SetToolsetEnvironmentLink(mcpWriteOnly, payload)
	requireForbiddenErr(t, err)

	// Legacy producer key must be refused.
	_, err = ti.service.SetToolsetEnvironmentLink(asLegacyProducerKey(t, ctx), payload)
	requireForbiddenErr(t, err)

	_, err = repo.New(ti.conn).GetEnvironmentForToolset(adminCtx, repo.GetEnvironmentForToolsetParams{
		ToolsetID: toolset.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// Both mcp:write on the toolset and environment:read on the environment succeed.
	both := authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()),
	)
	link, err := ti.service.SetToolsetEnvironmentLink(both, payload)
	require.NoError(t, err)
	require.Equal(t, env.ID.String(), link.EnvironmentID)

	// Deleting the link without mcp:write on the toolset must be refused.
	delPayload := &gen.DeleteToolsetEnvironmentLinkPayload{ToolsetID: toolset.ID.String()}
	err = ti.service.DeleteToolsetEnvironmentLink(envReadOnly, delPayload)
	requireForbiddenErr(t, err)

	// Deleting with a legacy producer key must be refused.
	err = ti.service.DeleteToolsetEnvironmentLink(asLegacyProducerKey(t, ctx), delPayload)
	requireForbiddenErr(t, err)

	// Link persists after refused deletes.
	stillLinked, err := repo.New(ti.conn).GetEnvironmentForToolset(adminCtx, repo.GetEnvironmentForToolsetParams{
		ToolsetID: toolset.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.Equal(t, env.ID, stillLinked.ID)

	// Deleting with both mcp:write and environment:read succeeds.
	require.NoError(t, ti.service.DeleteToolsetEnvironmentLink(both, delPayload))
}

func TestDeleteEnvironmentLink_BindsDeleteToAuthorizedEnvironment(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	envRepo := repo.New(ti.conn)
	envA, err := envRepo.CreateEnvironment(ctx, repo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           "unlink-bind-a",
		Slug:           "unlink-bind-a-" + uuid.NewString()[:8],
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	envB, err := envRepo.CreateEnvironment(ctx, repo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           "unlink-bind-b",
		Slug:           "unlink-bind-b-" + uuid.NewString()[:8],
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	// Source link conditional delete leaves a replaced environment intact.
	sourceSlug := "unlink-bind-src-" + uuid.NewString()[:8]
	_, err = envRepo.SetSourceEnvironment(ctx, repo.SetSourceEnvironmentParams{
		SourceKind:    "http",
		SourceSlug:    sourceSlug,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: envB.ID,
	})
	require.NoError(t, err)

	deleted, err := envRepo.DeleteSourceEnvironment(ctx, repo.DeleteSourceEnvironmentParams{
		SourceKind:    "http",
		SourceSlug:    sourceSlug,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: envA.ID,
	})
	require.NoError(t, err)
	require.Zero(t, deleted)

	linkedSource, err := envRepo.GetEnvironmentForSource(ctx, repo.GetEnvironmentForSourceParams{
		SourceKind: "http",
		SourceSlug: sourceSlug,
		ProjectID:  *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.Equal(t, envB.ID, linkedSource.ID)

	// Toolset link conditional delete leaves a replaced environment intact.
	toolset, err := toolsets_repo.New(ti.conn).CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Unlink Bind Toolset",
		Slug:                   "unlink-bind-ts-" + uuid.NewString()[:8],
		Description:            pgtype.Text{String: "", Valid: false},
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	_, err = envRepo.SetToolsetEnvironment(ctx, repo.SetToolsetEnvironmentParams{
		ToolsetID:     toolset.ID,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: envB.ID,
	})
	require.NoError(t, err)

	deleted, err = envRepo.DeleteToolsetEnvironment(ctx, repo.DeleteToolsetEnvironmentParams{
		ToolsetID:     toolset.ID,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: envA.ID,
	})
	require.NoError(t, err)
	require.Zero(t, deleted)

	linkedToolset, err := envRepo.GetEnvironmentForToolset(ctx, repo.GetEnvironmentForToolsetParams{
		ToolsetID: toolset.ID,
		ProjectID: *authCtx.ProjectID,
	})
	require.NoError(t, err)
	require.Equal(t, envB.ID, linkedToolset.ID)
}
