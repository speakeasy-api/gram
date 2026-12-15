package headerdisplaynames_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/headerdisplaynames"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpmetadatarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

type seededMetadata struct {
	id        uuid.UUID
	projectID uuid.UUID
	toolsetID uuid.UUID
}

func seedMetadata(t *testing.T, ctx context.Context, pool *pgxpool.Pool, deprecated string) seededMetadata {
	t.Helper()

	orgID := "org_" + uuid.NewString()
	_, err := orgrepo.New(pool).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:       orgID,
		Name:     "Test Org",
		Slug:     orgID,
		WorkosID: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)

	// Project names and slugs are capped at 40 characters.
	slug := "p-" + uuid.NewString()[:8]
	project, err := projectsrepo.New(pool).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: slug, Slug: slug, OrganizationID: orgID})
	require.NoError(t, err)

	toolset, err := toolsetsrepo.New(pool).CreateToolset(ctx, toolsetsrepo.CreateToolsetParams{
		OrganizationID:         orgID,
		ProjectID:              project.ID,
		Name:                   slug,
		Slug:                   slug,
		Description:            pgtype.Text{String: "", Valid: false},
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	server, err := mcpserversrepo.New(pool).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    toolset.ID,
		ProjectID:             project.ID,
		Name:                  pgtype.Text{String: "", Valid: false},
		Slug:                  pgtype.Text{String: "", Valid: false},
		EnvironmentID:         uuid.NullUUID{},
		UserSessionIssuerID:   uuid.NullUUID{},
		RemoteMcpServerID:     uuid.NullUUID{},
		TunneledMcpServerID:   uuid.NullUUID{},
		ToolsetID:             uuid.NullUUID{UUID: toolset.ID, Valid: true},
		UnproxiedMcpServerID:  uuid.NullUUID{},
		ToolVariationsGroupID: uuid.NullUUID{},
		Visibility:            "private",
		NetworkAccessMode:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	metadata, err := mcpmetadatarepo.New(pool).UpsertMetadataByMcpServerID(ctx, mcpmetadatarepo.UpsertMetadataByMcpServerIDParams{
		McpServerID:               server.ID,
		ProjectID:                 project.ID,
		ExternalDocumentationUrl:  pgtype.Text{String: "", Valid: false},
		ExternalDocumentationText: pgtype.Text{String: "", Valid: false},
		LogoID:                    uuid.NullUUID{},
		Instructions:              pgtype.Text{String: "", Valid: false},
		DefaultEnvironmentID:      uuid.NullUUID{},
		InstallationOverrideUrl:   pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	rows, err := testrepo.New(pool).SetMcpMetadataHeaderDisplayNamesFixture(ctx, testrepo.SetMcpMetadataHeaderDisplayNamesFixtureParams{
		HeaderDisplayNames: []byte(deprecated),
		ID:                 metadata.ID,
		ProjectID:          project.ID,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)

	return seededMetadata{id: metadata.ID, projectID: project.ID, toolsetID: toolset.ID}
}

func deprecatedLabels(t *testing.T, ctx context.Context, pool *pgxpool.Pool, metadata seededMetadata) string {
	t.Helper()

	labels, err := mcpmetadatarepo.New(pool).GetHeaderDisplayNames(ctx, mcpmetadatarepo.GetHeaderDisplayNamesParams{ProjectID: metadata.projectID, BackendID: metadata.toolsetID})
	require.NoError(t, err)
	return string(labels)
}

func TestRunClearsLabelsThatFailTheDisplayNameRules(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)

	metadata := seedMetadata(t, ctx, pool, `{
		"API_KEY": "Api Key",
		"BAD_LABEL": "bad\nlabel",
		"RESERVED": "Method",
		"SESSION": "Session Id",
		"BAD NAME": "Bad-Name",
		"NOT_A_STRING": 42,
		"ALREADY_EMPTY": ""
	}`)
	clean := seedMetadata(t, ctx, pool, `{"TOKEN":"X-Token"}`)

	report, err := headerdisplaynames.Run(ctx, pool, headerdisplaynames.Options{Apply: false})
	require.NoError(t, err)
	require.Equal(t, headerdisplaynames.Report{Rows: 2, Kept: 2, Cleared: 5, Updated: 0}, report)
	require.JSONEq(t, `{"TOKEN":"X-Token"}`, deprecatedLabels(t, ctx, pool, clean))
	require.Contains(t, deprecatedLabels(t, ctx, pool, metadata), "Bad-Name", "a dry run writes nothing")

	report, err = headerdisplaynames.Run(ctx, pool, headerdisplaynames.Options{Apply: true})
	require.NoError(t, err)
	require.Equal(t, headerdisplaynames.Report{Rows: 2, Kept: 2, Cleared: 5, Updated: 1}, report)

	// Every variable stays, so readers still list it as user-provided; only
	// the labels that fail the rules are emptied.
	require.JSONEq(t, `{
		"API_KEY": "Api Key",
		"BAD_LABEL": "",
		"RESERVED": "",
		"SESSION": "",
		"BAD NAME": "",
		"NOT_A_STRING": "",
		"ALREADY_EMPTY": ""
	}`, deprecatedLabels(t, ctx, pool, metadata))
	require.JSONEq(t, `{"TOKEN":"X-Token"}`, deprecatedLabels(t, ctx, pool, clean))

	report, err = headerdisplaynames.Run(ctx, pool, headerdisplaynames.Options{Apply: true})
	require.NoError(t, err)
	require.Equal(t, headerdisplaynames.Report{Rows: 2, Kept: 2, Cleared: 0, Updated: 0}, report, "a second run changes nothing")
}

func TestRunReplacesColumnsThatAreNotObjects(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)

	null := seedMetadata(t, ctx, pool, `null`)
	array := seedMetadata(t, ctx, pool, `["Api Key"]`)

	report, err := headerdisplaynames.Run(ctx, pool, headerdisplaynames.Options{Apply: true})
	require.NoError(t, err)
	require.Equal(t, headerdisplaynames.Report{Rows: 2, Kept: 0, Cleared: 2, Updated: 2}, report)

	require.JSONEq(t, `{}`, deprecatedLabels(t, ctx, pool, null))
	require.JSONEq(t, `{}`, deprecatedLabels(t, ctx, pool, array))
}
