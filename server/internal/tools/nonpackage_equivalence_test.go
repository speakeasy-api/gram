package tools_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/tools"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	deploymentsrepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsrepo "github.com/speakeasy-api/gram/server/internal/tools/repo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// These tests pin how the tool resolution queries treat a project's own
// tools: only the latest completed deployment counts, newer failed and older
// deployments are ignored, and deleted definitions never resolve. They use
// only fixtures that exist with and without package support, so the same file
// runs unchanged before and after the legacy packages removal.

// nonPackageProject holds one seeded project. Three deployments are inserted
// in order: an older completed one, the latest completed one, and a newer
// failed one.
type nonPackageProject struct {
	projectID      uuid.UUID
	organizationID string
	olderID        uuid.UUID
	liveID         uuid.UUID
	failedID       uuid.UUID

	liveGet     urn.Tool
	livePost    urn.Tool
	shared      urn.Tool
	deletedLive urn.Tool
	olderOnly   urn.Tool
	failedOnly  urn.Tool
	function    urn.Tool

	liveHTTPIDs map[string]uuid.UUID
	functionID  uuid.UUID
}

// liveHTTP lists the HTTP tools that must resolve for the project.
func (p nonPackageProject) liveHTTP() []string {
	return []string{p.liveGet.String(), p.livePost.String(), p.shared.String()}
}

// allURNs lists every URN seeded for the project, including those that must
// not resolve.
func (p nonPackageProject) allURNs() []string {
	return []string{
		p.liveGet.String(),
		p.livePost.String(),
		p.shared.String(),
		p.deletedLive.String(),
		p.olderOnly.String(),
		p.failedOnly.String(),
		p.function.String(),
	}
}

func nonPackageInsertDeployment(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, organizationID string, status string) uuid.UUID {
	t.Helper()

	if status == "completed" {
		id := uuid.New()
		require.NoError(t, testrepo.New(conn).InsertCompletedDeploymentFixture(ctx, testrepo.InsertCompletedDeploymentFixtureParams{
			ID:             id,
			UserID:         "non-package-equivalence",
			ProjectID:      projectID,
			OrganizationID: organizationID,
			IdempotencyKey: uuid.NewString(),
		}))
		return id
	}

	// A deployment that never completed moves from pending to its final
	// status without a completed row.
	repo := deploymentsrepo.New(conn)
	key := uuid.NewString()
	_, err := repo.CreateDeployment(ctx, deploymentsrepo.CreateDeploymentParams{
		IdempotencyKey: key,
		UserID:         "non-package-equivalence",
		OrganizationID: organizationID,
		ProjectID:      projectID,
		GithubRepo:     pgtype.Text{},
		GithubPr:       pgtype.Text{},
		GithubSha:      pgtype.Text{},
		ExternalID:     pgtype.Text{},
		ExternalUrl:    pgtype.Text{},
	})
	require.NoError(t, err)
	created, err := repo.GetDeploymentByIdempotencyKey(ctx, deploymentsrepo.GetDeploymentByIdempotencyKeyParams{
		IdempotencyKey: key,
		ProjectID:      projectID,
	})
	require.NoError(t, err)
	for _, next := range []string{"pending", status} {
		require.NoError(t, repo.CreateDeploymentStatus(ctx, deploymentsrepo.CreateDeploymentStatusParams{
			DeploymentID: created.Deployment.ID,
			Status:       next,
		}))
	}

	return created.Deployment.ID
}

func nonPackageInsertHTTPTool(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID, deploymentID uuid.UUID, tool urn.Tool, method string, readOnly bool) uuid.UUID {
	t.Helper()

	require.NoError(t, toolsrepo.New(conn).CreateHTTPToolDefinition(ctx, toolsrepo.CreateHTTPToolDefinitionParams{
		ProjectID:       projectID,
		DeploymentID:    deploymentID,
		ToolUrn:         tool,
		Name:            tool.Name,
		UntruncatedName: pgtype.Text{},
		Summary:         "Summary of " + tool.Name,
		Description:     "Description of " + tool.Name,
		Tags:            []string{},
		HttpMethod:      method,
		Path:            "/" + tool.Name,
		SchemaVersion:   "3.0.0",
		Schema:          []byte(`{}`),
		ServerEnvVar:    "NON_PACKAGE_SERVER_URL",
		Security:        []byte(`[]`),
		HeaderSettings:  []byte(`{}`),
		QuerySettings:   []byte(`{}`),
		PathSettings:    []byte(`{}`),
		ReadOnlyHint:    pgtype.Bool{Bool: readOnly, Valid: true},
		DestructiveHint: pgtype.Bool{Bool: false, Valid: true},
		IdempotentHint:  pgtype.Bool{Bool: readOnly, Valid: true},
		OpenWorldHint:   pgtype.Bool{Bool: true, Valid: true},
	}))

	rows, err := testrepo.New(conn).ListDeploymentHTTPTools(ctx, deploymentID)
	require.NoError(t, err)
	for _, row := range rows {
		if row.ToolUrn.String() == tool.String() {
			return row.ID
		}
	}
	require.FailNow(t, "inserted HTTP tool definition not found", tool.String())

	return uuid.Nil
}

// seedNonPackageProject seeds three deployments for a project. The tools
// named liveGet, livePost, and shared are the only HTTP tools that may
// resolve. deletedLive is soft deleted in the latest completed deployment,
// olderOnly exists only in an older completed deployment, failedOnly exists
// only in a newer failed deployment, and function is a function tool in the
// latest completed deployment.
func seedNonPackageProject(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, organizationID string, source string) nonPackageProject {
	t.Helper()

	p := nonPackageProject{
		projectID:      projectID,
		organizationID: organizationID,
		olderID:        uuid.Nil,
		liveID:         uuid.Nil,
		failedID:       uuid.Nil,
		liveGet:        urn.NewTool(urn.ToolKindHTTP, source, "live_get"),
		livePost:       urn.NewTool(urn.ToolKindHTTP, source, "live_post"),
		shared:         urn.NewTool(urn.ToolKindHTTP, source, "shared"),
		deletedLive:    urn.NewTool(urn.ToolKindHTTP, source, "deleted_live"),
		olderOnly:      urn.NewTool(urn.ToolKindHTTP, source, "older_only"),
		failedOnly:     urn.NewTool(urn.ToolKindHTTP, source, "failed_only"),
		function:       urn.NewTool(urn.ToolKindFunction, source, "fn_live"),
		liveHTTPIDs:    map[string]uuid.UUID{},
		functionID:     uuid.Nil,
	}

	p.olderID = nonPackageInsertDeployment(t, ctx, conn, projectID, organizationID, "completed")
	nonPackageInsertHTTPTool(t, ctx, conn, projectID, p.olderID, p.olderOnly, "GET", true)
	nonPackageInsertHTTPTool(t, ctx, conn, projectID, p.olderID, p.shared, "GET", true)

	p.liveID = nonPackageInsertDeployment(t, ctx, conn, projectID, organizationID, "completed")
	p.liveHTTPIDs[p.liveGet.String()] = nonPackageInsertHTTPTool(t, ctx, conn, projectID, p.liveID, p.liveGet, "GET", true)
	p.liveHTTPIDs[p.livePost.String()] = nonPackageInsertHTTPTool(t, ctx, conn, projectID, p.liveID, p.livePost, "POST", false)
	p.liveHTTPIDs[p.shared.String()] = nonPackageInsertHTTPTool(t, ctx, conn, projectID, p.liveID, p.shared, "GET", true)
	nonPackageInsertHTTPTool(t, ctx, conn, projectID, p.liveID, p.deletedLive, "DELETE", false)
	require.NoError(t, testrepo.New(conn).SoftDeleteHTTPToolDefinitionFixture(ctx, testrepo.SoftDeleteHTTPToolDefinitionFixtureParams{
		ProjectID:    projectID,
		DeploymentID: p.liveID,
		ToolUrn:      p.deletedLive,
	}))

	fixtures := testrepo.New(conn)
	assetID, functionID := uuid.New(), uuid.New()
	require.NoError(t, fixtures.InsertDeploymentAssetFixture(ctx, testrepo.InsertDeploymentAssetFixtureParams{
		ID:             assetID,
		ProjectID:      uuid.NullUUID{UUID: projectID, Valid: true},
		OrganizationID: conv.ToPGText(organizationID),
		Name:           "functions.zip",
		Url:            "memory://" + source + "/functions.zip",
		Kind:           "functions",
		ContentType:    "application/zip",
		Sha256:         conv.ToPGText(uuid.NewString()),
	}))
	require.NoError(t, fixtures.InsertDeploymentFunctionFixture(ctx, testrepo.InsertDeploymentFunctionFixtureParams{
		ID:           functionID,
		DeploymentID: p.liveID,
		AssetID:      assetID,
		Name:         "Functions",
		Slug:         "functions-" + source,
		Runtime:      "nodejs:22",
	}))
	require.NoError(t, fixtures.InsertFunctionToolDefinitionFixture(ctx, testrepo.InsertFunctionToolDefinitionFixtureParams{
		ToolUrn:      p.function,
		ProjectID:    projectID,
		DeploymentID: p.liveID,
		FunctionID:   functionID,
		Runtime:      "nodejs:22",
		Name:         p.function.Name,
		Description:  "A function tool.",
	}))
	functionTools, err := fixtures.ListDeploymentFunctionsTools(ctx, p.liveID)
	require.NoError(t, err)
	require.Len(t, functionTools, 1)
	p.functionID = functionTools[0].ID

	p.failedID = nonPackageInsertDeployment(t, ctx, conn, projectID, organizationID, "failed")
	nonPackageInsertHTTPTool(t, ctx, conn, projectID, p.failedID, p.failedOnly, "GET", true)
	nonPackageInsertHTTPTool(t, ctx, conn, projectID, p.failedID, p.shared, "GET", true)

	return p
}

// newNonPackageProjects seeds the auth context's project and a second project
// in the same organization.
func newNonPackageProjects(t *testing.T) (context.Context, *testInstance, nonPackageProject, nonPackageProject) {
	t.Helper()

	ctx, ti := newTestToolsService(t, assetstest.NewTestBlobStore(t))
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	first := seedNonPackageProject(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "eq-first")

	secondID, err := testrepo.New(ti.conn).CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
		ID:             uuid.New(),
		Name:           "Second project",
		Slug:           "second-" + uuid.NewString()[:8],
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	second := seedNonPackageProject(t, ctx, ti.conn, secondID, authCtx.ActiveOrganizationID, "eq-second")

	return ctx, ti, first, second
}

// pokedID normalizes the untyped id PokeToolDefinitionByUrn returns.
func pokedID(t *testing.T, value any) uuid.UUID {
	t.Helper()

	switch v := value.(type) {
	case nil:
		return uuid.Nil
	case [16]byte:
		return uuid.UUID(v)
	case uuid.UUID:
		return v
	case string:
		return uuid.MustParse(v)
	default:
		require.FailNowf(t, "unexpected id type", "%T", value)
		return uuid.Nil
	}
}

func TestNonPackageEquivalence_ListHttpToolsUsesLatestCompletedDeployment(t *testing.T) {
	t.Parallel()

	ctx, ti, first, second := newNonPackageProjects(t)
	repo := toolsrepo.New(ti.conn)

	for _, p := range []nonPackageProject{first, second} {
		rows, err := repo.ListHttpTools(ctx, toolsrepo.ListHttpToolsParams{
			Limit:        100,
			Cursor:       uuid.NullUUID{},
			UrnPrefix:    pgtype.Text{},
			ProjectID:    p.projectID,
			DeploymentID: uuid.NullUUID{},
		})
		require.NoError(t, err)

		urns := make([]string, 0, len(rows))
		for _, row := range rows {
			require.Equal(t, p.liveID, row.DeploymentID, "only the latest completed deployment is listed")
			require.Equal(t, p.liveHTTPIDs[row.ToolUrn.String()], row.ID)
			urns = append(urns, row.ToolUrn.String())
		}
		require.ElementsMatch(t, p.liveHTTP(), urns, "older, failed, and deleted definitions are excluded")

		// An explicit deployment id lists that deployment's own tools.
		failed, err := repo.ListHttpTools(ctx, toolsrepo.ListHttpToolsParams{
			Limit:        100,
			Cursor:       uuid.NullUUID{},
			UrnPrefix:    pgtype.Text{},
			ProjectID:    p.projectID,
			DeploymentID: uuid.NullUUID{UUID: p.failedID, Valid: true},
		})
		require.NoError(t, err)
		failedURNs := make([]string, 0, len(failed))
		for _, row := range failed {
			require.Equal(t, p.failedID, row.DeploymentID)
			failedURNs = append(failedURNs, row.ToolUrn.String())
		}
		require.ElementsMatch(t, []string{p.failedOnly.String(), p.shared.String()}, failedURNs)
	}
}

func TestNonPackageEquivalence_ListHttpToolsPaginatesAndFiltersByPrefix(t *testing.T) {
	t.Parallel()

	ctx, ti, first, _ := newNonPackageProjects(t)
	repo := toolsrepo.New(ti.conn)

	seen := []string{}
	cursor := uuid.NullUUID{}
	for range 10 {
		page, err := repo.ListHttpTools(ctx, toolsrepo.ListHttpToolsParams{
			Limit:        1,
			Cursor:       cursor,
			UrnPrefix:    pgtype.Text{},
			ProjectID:    first.projectID,
			DeploymentID: uuid.NullUUID{},
		})
		require.NoError(t, err)
		if len(page) == 0 {
			break
		}
		require.Len(t, page, 1)
		seen = append(seen, page[0].ToolUrn.String())
		cursor = uuid.NullUUID{UUID: page[0].ID, Valid: true}
	}
	require.Len(t, seen, len(first.liveHTTP()), "each live tool is paged exactly once")
	require.ElementsMatch(t, first.liveHTTP(), seen)

	prefixed, err := repo.ListHttpTools(ctx, toolsrepo.ListHttpToolsParams{
		Limit:        100,
		Cursor:       uuid.NullUUID{},
		UrnPrefix:    conv.ToPGText("tools:http:eq-first:live_"),
		ProjectID:    first.projectID,
		DeploymentID: uuid.NullUUID{},
	})
	require.NoError(t, err)
	prefixedURNs := make([]string, 0, len(prefixed))
	for _, row := range prefixed {
		prefixedURNs = append(prefixedURNs, row.ToolUrn.String())
	}
	require.ElementsMatch(t, []string{first.liveGet.String(), first.livePost.String()}, prefixedURNs)
}

func TestNonPackageEquivalence_ListToolsServiceListsHTTPAndFunctionTools(t *testing.T) {
	t.Parallel()

	ctx, ti, first, _ := newNonPackageProjects(t)

	result, err := ti.service.ListTools(ctx, &gen.ListToolsPayload{
		Cursor:           nil,
		DeploymentID:     nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Limit:            new(int32(1000)),
		UrnPrefix:        nil,
	})
	require.NoError(t, err)

	httpURNs := []string{}
	functionURNs := []string{}
	for _, tool := range result.Tools {
		if tool.HTTPToolDefinition != nil {
			require.Equal(t, first.liveID.String(), tool.HTTPToolDefinition.DeploymentID)
			httpURNs = append(httpURNs, tool.HTTPToolDefinition.ToolUrn)
		}
		if tool.FunctionToolDefinition != nil {
			require.Equal(t, first.liveID.String(), tool.FunctionToolDefinition.DeploymentID)
			functionURNs = append(functionURNs, tool.FunctionToolDefinition.ToolUrn)
		}
	}
	require.ElementsMatch(t, first.liveHTTP(), httpURNs)
	require.ElementsMatch(t, []string{first.function.String()}, functionURNs)
}

func TestNonPackageEquivalence_FindHttpToolsByUrnResolvesLiveDefinitionsOnly(t *testing.T) {
	t.Parallel()

	ctx, ti, first, second := newNonPackageProjects(t)
	repo := toolsrepo.New(ti.conn)

	for _, p := range []nonPackageProject{first, second} {
		other := second
		if p.projectID == second.projectID {
			other = first
		}
		urns := append(p.allURNs(), other.liveGet.String(), "tools:http:eq-unknown:missing")

		defs, err := repo.FindHttpToolsByUrn(ctx, toolsrepo.FindHttpToolsByUrnParams{
			Urns:      urns,
			ProjectID: p.projectID,
		})
		require.NoError(t, err)
		defURNs := make([]string, 0, len(defs))
		for _, def := range defs {
			require.Equal(t, p.liveID, def.OwningDeploymentID)
			require.Equal(t, p.liveID, def.HttpToolDefinition.DeploymentID)
			require.Equal(t, p.projectID, def.HttpToolDefinition.ProjectID)
			defURNs = append(defURNs, def.HttpToolDefinition.ToolUrn.String())
		}
		require.ElementsMatch(t, p.liveHTTP(), defURNs)

		entries, err := repo.FindHttpToolEntriesByUrn(ctx, toolsrepo.FindHttpToolEntriesByUrnParams{
			Urns:      urns,
			ProjectID: p.projectID,
		})
		require.NoError(t, err)
		entryURNs := make([]string, 0, len(entries))
		for _, entry := range entries {
			require.Equal(t, p.liveID, entry.DeploymentID)
			require.Equal(t, p.liveHTTPIDs[entry.ToolUrn.String()], entry.ID)
			entryURNs = append(entryURNs, entry.ToolUrn.String())
		}
		require.ElementsMatch(t, p.liveHTTP(), entryURNs)
	}
}

func TestNonPackageEquivalence_FindHttpToolEntriesForProjectsResolvesEachProject(t *testing.T) {
	t.Parallel()

	ctx, ti, first, second := newNonPackageProjects(t)

	// A project with only a failed deployment contributes nothing.
	failedOnlyProjectID, err := testrepo.New(ti.conn).CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
		ID:             uuid.New(),
		Name:           "Failed only",
		Slug:           "failed-only-" + uuid.NewString()[:8],
		OrganizationID: first.organizationID,
	})
	require.NoError(t, err)
	failedDeployment := nonPackageInsertDeployment(t, ctx, ti.conn, failedOnlyProjectID, first.organizationID, "failed")
	nonPackageInsertHTTPTool(t, ctx, ti.conn, failedOnlyProjectID, failedDeployment, urn.NewTool(urn.ToolKindHTTP, "eq-failed", "never"), "GET", true)

	rows, err := toolsrepo.New(ti.conn).FindHttpToolEntriesForProjects(ctx, []uuid.UUID{first.projectID, second.projectID, failedOnlyProjectID})
	require.NoError(t, err)

	byProject := map[uuid.UUID][]string{}
	for _, row := range rows {
		byProject[row.ProjectID] = append(byProject[row.ProjectID], row.ToolUrn.String())
	}
	require.ElementsMatch(t, first.liveHTTP(), byProject[first.projectID])
	require.ElementsMatch(t, second.liveHTTP(), byProject[second.projectID])
	require.Empty(t, byProject[failedOnlyProjectID])
	require.Len(t, byProject, 2)

	for _, row := range rows {
		p := first
		if row.ProjectID == second.projectID {
			p = second
		}
		require.Equal(t, p.liveHTTPIDs[row.ToolUrn.String()], row.ID)
	}
}

func TestNonPackageEquivalence_PokeToolDefinitionByUrn(t *testing.T) {
	t.Parallel()

	ctx, ti, first, second := newNonPackageProjects(t)
	repo := toolsrepo.New(ti.conn)

	poke := func(projectID uuid.UUID, tool urn.Tool) uuid.UUID {
		value, err := repo.PokeToolDefinitionByUrn(ctx, toolsrepo.PokeToolDefinitionByUrnParams{
			Urn:       tool,
			ProjectID: projectID,
		})
		require.NoError(t, err)
		return pokedID(t, value)
	}

	require.Equal(t, first.liveHTTPIDs[first.liveGet.String()], poke(first.projectID, first.liveGet))
	require.Equal(t, first.liveHTTPIDs[first.livePost.String()], poke(first.projectID, first.livePost))
	require.Equal(t, first.functionID, poke(first.projectID, first.function))
	require.NotEqual(t, uuid.Nil, poke(first.projectID, first.olderOnly), "poke is not limited to the latest deployment")
	require.Equal(t, uuid.Nil, poke(first.projectID, first.deletedLive), "deleted definitions are not found")
	require.Equal(t, uuid.Nil, poke(first.projectID, urn.NewTool(urn.ToolKindHTTP, "eq-first", "missing")))
	require.Equal(t, uuid.Nil, poke(first.projectID, second.liveGet), "another project's tool is not found")
	require.Equal(t, uuid.Nil, poke(first.projectID, second.function), "another project's function is not found")
}

func TestNonPackageEquivalence_ToolsetViewsResolveLiveTools(t *testing.T) {
	t.Parallel()

	ctx, ti, first, second := newNonPackageProjects(t)
	logger := testenv.NewLogger(t)
	toolsets := toolsetsrepo.New(ti.conn)

	toolsetFor := func(p nonPackageProject) toolsetsrepo.Toolset {
		toolset, err := toolsets.CreateToolset(ctx, toolsetsrepo.CreateToolsetParams{
			OrganizationID:         p.organizationID,
			ProjectID:              p.projectID,
			Name:                   "Equivalence",
			Slug:                   "equivalence-" + uuid.NewString()[:8],
			Description:            pgtype.Text{},
			DefaultEnvironmentSlug: pgtype.Text{},
		})
		require.NoError(t, err)

		urns := make([]urn.Tool, 0, len(p.allURNs()))
		for _, value := range p.allURNs() {
			parsed, err := urn.ParseTool(value)
			require.NoError(t, err)
			urns = append(urns, parsed)
		}
		_, err = toolsets.CreateToolsetVersion(ctx, toolsetsrepo.CreateToolsetVersionParams{
			ToolsetID:     toolset.ID,
			Version:       1,
			ToolUrns:      urns,
			ResourceUrns:  []urn.Resource{},
			PredecessorID: uuid.NullUUID{},
		})
		require.NoError(t, err)
		return toolset
	}

	entryURNs := func(entries []*types.ToolEntry) ([]string, []string) {
		httpURNs, functionURNs := []string{}, []string{}
		for _, entry := range entries {
			switch entry.Type {
			case types.ToolType(urn.ToolKindHTTP):
				httpURNs = append(httpURNs, entry.ToolUrn)
			case types.ToolType(urn.ToolKindFunction):
				functionURNs = append(functionURNs, entry.ToolUrn)
			default:
			}
		}
		return httpURNs, functionURNs
	}

	firstToolset := toolsetFor(first)
	secondToolset := toolsetFor(second)

	// DescribeToolset reads FindHttpToolsByUrn.
	described, err := mv.DescribeToolset(ctx, logger, ti.conn, mv.ProjectID(first.projectID), mv.ToolsetSlug(firstToolset.Slug), nil, nil)
	require.NoError(t, err)
	describedHTTP, describedFunctions := []string{}, []string{}
	for _, tool := range described.Tools {
		if tool.HTTPToolDefinition != nil {
			require.Equal(t, first.liveID.String(), tool.HTTPToolDefinition.DeploymentID)
			describedHTTP = append(describedHTTP, tool.HTTPToolDefinition.ToolUrn)
		}
		if tool.FunctionToolDefinition != nil {
			describedFunctions = append(describedFunctions, tool.FunctionToolDefinition.ToolUrn)
		}
	}
	require.ElementsMatch(t, first.liveHTTP(), describedHTTP)
	require.ElementsMatch(t, []string{first.function.String()}, describedFunctions)

	// DescribeToolsetEntries reads FindHttpToolEntriesByUrn.
	entries, err := mv.DescribeToolsetEntries(ctx, logger, ti.conn, mv.ProjectID(first.projectID), []toolsetsrepo.Toolset{firstToolset})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	entryHTTP, entryFunctions := entryURNs(entries[0].Tools)
	require.ElementsMatch(t, first.liveHTTP(), entryHTTP)
	require.ElementsMatch(t, []string{first.function.String()}, entryFunctions)

	// GetToolsetsSummary reads FindHttpToolEntriesForProjects across both
	// projects in one call.
	listed, err := toolsets.ListToolsetsWithVersionsByOrganization(ctx, first.organizationID)
	require.NoError(t, err)
	selected := []toolsetsrepo.ListToolsetsWithVersionsByOrganizationRow{}
	for _, row := range listed {
		if row.ID == firstToolset.ID || row.ID == secondToolset.ID {
			selected = append(selected, row)
		}
	}
	require.Len(t, selected, 2)

	summaries, err := mv.GetToolsetsSummary(ctx, logger, ti.conn, selected)
	require.NoError(t, err)
	require.Len(t, summaries, 2)
	for _, summary := range summaries {
		p := first
		if summary.ID == secondToolset.ID.String() {
			p = second
		}
		summaryHTTP, summaryFunctions := entryURNs(summary.Tools)
		require.ElementsMatch(t, p.liveHTTP(), summaryHTTP, "summary for %s", summary.Slug)
		require.ElementsMatch(t, []string{p.function.String()}, summaryFunctions, "summary for %s", summary.Slug)
	}
}
