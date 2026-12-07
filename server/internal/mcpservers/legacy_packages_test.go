package mcpservers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// The annotation query used to read tools from packages a project published
// and installed on its own latest deployment. It now reads only that
// deployment's tools.
func TestListEffectiveMCPServerToolAnnotations_IgnoresLegacyPackageInstall(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)

	live := urn.NewTool(urn.ToolKindHTTP, "petstore", "list_pets")
	packaged := urn.NewTool(urn.ToolKindHTTP, "vendor", "get_rates")

	publisher := seedSummaryDeployment(t, ctx, ti, orgID, projectID)
	seedSummaryHTTPTool(t, ctx, ti, projectID, publisher, packaged, "get_rates")
	latest := seedSummaryDeployment(t, ctx, ti, orgID, projectID)
	seedSummaryHTTPTool(t, ctx, ti, projectID, latest, live, "list_pets")
	testenv.InstallLegacyPackage(t, ctx, ti.conn, testenv.LegacyPackage{
		Name:                  "annotations-" + uuid.NewString()[:8],
		OrganizationID:        orgID,
		PublisherProjectID:    projectID,
		PublisherDeploymentID: publisher,
		ConsumerDeploymentID:  latest,
		Deleted:               false,
	})

	toolset := seedSummaryToolset(t, ctx, ti, orgID, projectID, []urn.Tool{live, packaged})
	server := seedSummaryServer(t, ctx, ti, projectID, toolset.ID)

	rows, err := mcpserversrepo.New(ti.conn).ListEffectiveMCPServerToolAnnotations(ctx, mcpserversrepo.ListEffectiveMCPServerToolAnnotationsParams{
		McpServerID: server.ID,
		ProjectID:   projectID,
	})
	require.NoError(t, err)
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.ToolName)
	}
	require.Equal(t, []string{"list_pets"}, names)
}
