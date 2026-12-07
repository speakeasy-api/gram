package environments_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/environments"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	toolsetsRepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// tenant is one project with a toolset and an environment that belong to it.
type tenant struct {
	// projectID is the project the toolset and the environment belong to.
	projectID uuid.UUID

	// toolsetID is a toolset in the project. It has no environment link.
	toolsetID uuid.UUID

	// toolsetSlug is the slug of that toolset.
	toolsetSlug string

	// environment is an environment in the project with one readable entry.
	environment *types.Environment
}

// callerTenant gives the test caller's own project a toolset and an
// environment.
func callerTenant(t *testing.T, ctx context.Context, ti *testInstance) tenant {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok, "auth context not found")
	require.NotNil(t, authCtx.ProjectID)

	return seedTenant(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
}

// tenantInNewProject creates a project in the named organization and gives it
// a toolset and an environment. The returned context is the test caller acting
// in that project.
func tenantInNewProject(t *testing.T, ctx context.Context, ti *testInstance, organizationID string) (context.Context, tenant) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok, "auth context not found")

	slug := "test-" + uuid.NewString()[:8]
	project, err := projectsRepo.New(ti.conn).CreateProject(ctx, projectsRepo.CreateProjectParams{
		Name:           slug,
		Slug:           slug,
		OrganizationID: organizationID,
	})
	require.NoError(t, err, "create project")

	other := *authCtx
	other.ProjectID = &project.ID
	other.ActiveOrganizationID = organizationID

	otherCtx := contextvalues.SetAuthContext(ctx, &other)

	return otherCtx, seedTenant(t, otherCtx, ti, organizationID, project.ID)
}

// tenantInNewOrganization creates an organization with one project and gives
// that project a toolset and an environment. The returned context is the test
// caller acting in that project.
func tenantInNewOrganization(t *testing.T, ctx context.Context, ti *testInstance) (context.Context, tenant) {
	t.Helper()

	organizationID := "org-" + uuid.NewString()[:8]
	_, err := orgRepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:             organizationID,
		Name:           organizationID,
		Slug:           organizationID,
		WorkosID:       pgtype.Text{String: organizationID, Valid: true},
		Whitelisted:    pgtype.Bool{Bool: true, Valid: true},
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err, "create organization")

	return tenantInNewProject(t, ctx, ti, organizationID)
}

// seedTenant creates a toolset and an environment in the project that ctx
// acts in.
func seedTenant(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, projectID uuid.UUID) tenant {
	t.Helper()

	slug := "toolset-" + uuid.NewString()[:8]
	toolset, err := toolsetsRepo.New(ti.conn).CreateToolset(ctx, toolsetsRepo.CreateToolsetParams{
		OrganizationID:         organizationID,
		ProjectID:              projectID,
		Name:                   slug,
		Slug:                   slug,
		Description:            pgtype.Text{String: "", Valid: false},
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err, "create toolset")

	environment, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "env-" + uuid.NewString()[:8],
		Description:      nil,
		Entries: []*gen.EnvironmentEntryInput{
			{Name: "API_URL", Value: new("https://" + slug + ".example"), IsSecret: new(false)},
		},
	})
	require.NoError(t, err, "create environment")

	return tenant{projectID: projectID, toolsetID: toolset.ID, toolsetSlug: toolset.Slug, environment: environment}
}

// linkToolset links the toolset to the environment as the given caller and
// requires that the server accepts it.
func linkToolset(t *testing.T, ctx context.Context, ti *testInstance, toolsetID uuid.UUID, environmentID string) *gen.ToolsetEnvironmentLink {
	t.Helper()

	link, err := ti.service.SetToolsetEnvironmentLink(ctx, &gen.SetToolsetEnvironmentLinkPayload{
		ToolsetID:        toolsetID.String(),
		EnvironmentID:    environmentID,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "set toolset environment link")
	require.Equal(t, toolsetID.String(), link.ToolsetID)
	require.Equal(t, environmentID, link.EnvironmentID)

	return link
}

// requireLinkRefused links the toolset to the environment as the given caller
// and requires a not found error.
func requireLinkRefused(t *testing.T, ctx context.Context, ti *testInstance, toolsetID uuid.UUID, environmentID string) {
	t.Helper()

	_, err := ti.service.SetToolsetEnvironmentLink(ctx, &gen.SetToolsetEnvironmentLinkPayload{
		ToolsetID:        toolsetID.String(),
		EnvironmentID:    environmentID,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireNotFound(t, err)
}

// requireToolsetEnvironment requires that the caller, acting in the owner's
// project, reads the wanted environment as the link of the owner's toolset,
// through the management read and through the loader that tool calls use.
func requireToolsetEnvironment(t *testing.T, ctx context.Context, ti *testInstance, owner tenant, want *types.Environment) {
	t.Helper()

	linked, err := ti.service.GetToolsetEnvironment(ctx, &gen.GetToolsetEnvironmentPayload{
		ToolsetID:        owner.toolsetID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get toolset environment")
	require.Equal(t, want.ID, linked.ID)
	require.Len(t, linked.Entries, len(want.Entries))

	values, err := ti.entries.LoadToolsetEnv(ctx, owner.projectID, owner.toolsetID)
	require.NoError(t, err, "load toolset environment")
	require.Len(t, values, len(want.Entries))
	for _, entry := range want.Entries {
		require.Equal(t, entry.Value, values[entry.Name])
	}
}

// requireNoToolsetEnvironment requires that the caller, acting in the given
// project, reads no link for the toolset, through the management read and
// through the loader that tool calls use.
func requireNoToolsetEnvironment(t *testing.T, ctx context.Context, ti *testInstance, caller tenant, toolsetID uuid.UUID) {
	t.Helper()

	_, err := ti.service.GetToolsetEnvironment(ctx, &gen.GetToolsetEnvironmentPayload{
		ToolsetID:        toolsetID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	requireNotFound(t, err)

	values, err := ti.entries.LoadToolsetEnv(ctx, caller.projectID, toolsetID)
	require.NoError(t, err, "load toolset environment")
	require.Empty(t, values)
}

func requireNotFound(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestSetToolsetEnvironmentLink_LinksToolsetInTheCallersProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	owner := callerTenant(t, ctx, ti)

	linkToolset(t, ctx, ti, owner.toolsetID, owner.environment.ID)

	requireToolsetEnvironment(t, ctx, ti, owner, owner.environment)
}

func TestSetToolsetEnvironmentLink_ReplacesTheCallersOwnLink(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	owner := callerTenant(t, ctx, ti)

	first := linkToolset(t, ctx, ti, owner.toolsetID, owner.environment.ID)

	replacement, err := ti.service.CreateEnvironment(ctx, &gen.CreateEnvironmentPayload{
		SessionToken:     nil,
		ProjectSlugInput: nil,
		OrganizationID:   "",
		Name:             "replacement-env",
		Description:      nil,
		Entries: []*gen.EnvironmentEntryInput{
			{Name: "API_URL", Value: new("https://replacement.example"), IsSecret: new(false)},
		},
	})
	require.NoError(t, err)

	second := linkToolset(t, ctx, ti, owner.toolsetID, replacement.ID)
	require.Equal(t, first.ID, second.ID, "a toolset keeps one link row")

	requireToolsetEnvironment(t, ctx, ti, owner, replacement)
}

func TestSetToolsetEnvironmentLink_RefusesLinkedToolsetOfAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	attacker := callerTenant(t, ctx, ti)
	victimCtx, victim := tenantInNewOrganization(t, ctx, ti)

	linkToolset(t, victimCtx, ti, victim.toolsetID, victim.environment.ID)

	requireLinkRefused(t, ctx, ti, victim.toolsetID, attacker.environment.ID)

	requireToolsetEnvironment(t, victimCtx, ti, victim, victim.environment)
	requireNoToolsetEnvironment(t, ctx, ti, attacker, victim.toolsetID)
}

func TestSetToolsetEnvironmentLink_RefusesLinkedToolsetOfAnotherProjectInTheSameOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	attacker := callerTenant(t, ctx, ti)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok, "auth context not found")
	victimCtx, victim := tenantInNewProject(t, ctx, ti, authCtx.ActiveOrganizationID)

	linkToolset(t, victimCtx, ti, victim.toolsetID, victim.environment.ID)

	requireLinkRefused(t, ctx, ti, victim.toolsetID, attacker.environment.ID)

	requireToolsetEnvironment(t, victimCtx, ti, victim, victim.environment)
	requireNoToolsetEnvironment(t, ctx, ti, attacker, victim.toolsetID)
}

// With no link yet, a caller in another project must not take the toolset's
// one link row: the owner could then never link, read or remove it.
func TestSetToolsetEnvironmentLink_RefusesUnlinkedToolsetOfAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	attacker := callerTenant(t, ctx, ti)
	victimCtx, victim := tenantInNewOrganization(t, ctx, ti)

	requireLinkRefused(t, ctx, ti, victim.toolsetID, attacker.environment.ID)

	linkToolset(t, victimCtx, ti, victim.toolsetID, victim.environment.ID)

	requireToolsetEnvironment(t, victimCtx, ti, victim, victim.environment)
	requireNoToolsetEnvironment(t, ctx, ti, attacker, victim.toolsetID)
}

func TestSetToolsetEnvironmentLink_RefusesUnknownToolset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	owner := callerTenant(t, ctx, ti)

	requireLinkRefused(t, ctx, ti, uuid.New(), owner.environment.ID)
}

func TestSetToolsetEnvironmentLink_RefusesDeletedToolset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	owner := callerTenant(t, ctx, ti)

	_, err := toolsetsRepo.New(ti.conn).DeleteToolset(ctx, toolsetsRepo.DeleteToolsetParams{
		Slug:      owner.toolsetSlug,
		ProjectID: owner.projectID,
	})
	require.NoError(t, err, "delete toolset")

	requireLinkRefused(t, ctx, ti, owner.toolsetID, owner.environment.ID)
}

// The query is the last line of defense: it must refuse another project's
// toolset by itself, for any caller that reaches it without the handler's
// toolset check.
func TestSetToolsetEnvironmentQuery_WritesNothingForAnotherProjectsToolset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	attacker := callerTenant(t, ctx, ti)
	victimCtx, victim := tenantInNewOrganization(t, ctx, ti)

	linkToolset(t, victimCtx, ti, victim.toolsetID, victim.environment.ID)

	_, err := repo.New(ti.conn).SetToolsetEnvironment(ctx, repo.SetToolsetEnvironmentParams{
		ToolsetID:     victim.toolsetID,
		ProjectID:     attacker.projectID,
		EnvironmentID: uuid.MustParse(attacker.environment.ID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	requireToolsetEnvironment(t, victimCtx, ti, victim, victim.environment)
}

// A link row that another project repointed at its own environment before the
// toolset check existed must not resolve for the toolset's owner, and the
// owner's next write must put it right.
func TestToolsetEnvironmentLink_OwnerRepairsALinkRepointedByAnotherProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	attacker := callerTenant(t, ctx, ti)
	victimCtx, victim := tenantInNewOrganization(t, ctx, ti)

	err := repo.New(ti.conn).WriteToolsetEnvironmentLinkFixture(ctx, repo.WriteToolsetEnvironmentLinkFixtureParams{
		ToolsetID:     victim.toolsetID,
		ProjectID:     victim.projectID,
		EnvironmentID: uuid.MustParse(attacker.environment.ID),
	})
	require.NoError(t, err, "write repointed link")

	requireNoToolsetEnvironment(t, victimCtx, ti, victim, victim.toolsetID)

	linkToolset(t, victimCtx, ti, victim.toolsetID, victim.environment.ID)

	requireToolsetEnvironment(t, victimCtx, ti, victim, victim.environment)
}

// A link row that another project took for itself before the toolset check
// existed carries that project's id. The owner's next write must take the row
// back, and the other project must not read the owner's environment through it.
func TestToolsetEnvironmentLink_OwnerRepairsALinkHeldByAnotherProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	attacker := callerTenant(t, ctx, ti)
	victimCtx, victim := tenantInNewOrganization(t, ctx, ti)

	err := repo.New(ti.conn).WriteToolsetEnvironmentLinkFixture(ctx, repo.WriteToolsetEnvironmentLinkFixtureParams{
		ToolsetID:     victim.toolsetID,
		ProjectID:     attacker.projectID,
		EnvironmentID: uuid.MustParse(victim.environment.ID),
	})
	require.NoError(t, err, "write held link")

	requireNoToolsetEnvironment(t, ctx, ti, attacker, victim.toolsetID)

	linkToolset(t, victimCtx, ti, victim.toolsetID, victim.environment.ID)

	requireToolsetEnvironment(t, victimCtx, ti, victim, victim.environment)
	requireNoToolsetEnvironment(t, ctx, ti, attacker, victim.toolsetID)
}

// A link row that another project wrote for a toolset it does not own, before
// the toolset check existed, can carry that project's id and point at that
// project's own environment. The row must not resolve for that project, so the
// management read must not report a link for a toolset it does not own.
func TestToolsetEnvironmentLink_IgnoresALinkWrittenForAnotherProjectsToolset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	attacker := callerTenant(t, ctx, ti)
	_, victim := tenantInNewOrganization(t, ctx, ti)

	err := repo.New(ti.conn).WriteToolsetEnvironmentLinkFixture(ctx, repo.WriteToolsetEnvironmentLinkFixtureParams{
		ToolsetID:     victim.toolsetID,
		ProjectID:     attacker.projectID,
		EnvironmentID: uuid.MustParse(attacker.environment.ID),
	})
	require.NoError(t, err, "write link for another project's toolset")

	requireNoToolsetEnvironment(t, ctx, ti, attacker, victim.toolsetID)
}

func TestDeleteToolsetEnvironmentLink_LeavesAnotherProjectsLink(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	victimCtx, victim := tenantInNewOrganization(t, ctx, ti)

	linkToolset(t, victimCtx, ti, victim.toolsetID, victim.environment.ID)

	err := ti.service.DeleteToolsetEnvironmentLink(ctx, &gen.DeleteToolsetEnvironmentLinkPayload{
		ToolsetID:        victim.toolsetID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "removing a link the caller's project does not have is a no-op")

	requireToolsetEnvironment(t, victimCtx, ti, victim, victim.environment)
}

func TestDeleteToolsetEnvironmentLink_RemovesTheCallersOwnLink(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	owner := callerTenant(t, ctx, ti)

	linkToolset(t, ctx, ti, owner.toolsetID, owner.environment.ID)

	err := ti.service.DeleteToolsetEnvironmentLink(ctx, &gen.DeleteToolsetEnvironmentLinkPayload{
		ToolsetID:        owner.toolsetID.String(),
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	requireNoToolsetEnvironment(t, ctx, ti, owner, owner.toolsetID)
}

func TestGetToolsetEnvironment_NotFoundForAnotherProjectsToolset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	attacker := callerTenant(t, ctx, ti)
	victimCtx, victim := tenantInNewOrganization(t, ctx, ti)

	linkToolset(t, victimCtx, ti, victim.toolsetID, victim.environment.ID)

	requireNoToolsetEnvironment(t, ctx, ti, attacker, victim.toolsetID)
}
