package platformmcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestProjectToolsIgnoreALegacyPackageInstall(t *testing.T) {
	t.Parallel()
	ctx, fixture := seedToolExposureFixture(t, t.Context(), "platform_mcp_legacy_package_tools")

	before, err := fixture.service.ListProjectTools(ctx, fixture.principal, fixture.project, ListProjectToolsInput{
		ProjectID: fixture.project.ID.String(),
	})
	require.NoError(t, err)
	require.NotEmpty(t, before.DeploymentID)

	packageTool := testenv.InstallLegacyPackageTool(t, ctx, fixture.conn, fixture.principal.OrganizationID, uuid.MustParse(before.DeploymentID))

	// ListPlatformMCPProjectTools: the package tool is not offered.
	listed, err := fixture.service.ListProjectTools(ctx, fixture.principal, fixture.project, ListProjectToolsInput{
		ProjectID: fixture.project.ID.String(),
	})
	require.NoError(t, err)
	urns := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		urns = append(urns, tool.URN)
	}
	require.Equal(t, fixture.tools, urns, "only the project's own tools are listed")

	// ListPlatformMCPProjectToolURNs: the package tool is refused by name.
	current, err := fixture.service.Exposure(ctx, fixture.principal, fixture.project.ID, fixture.toolsetID)
	require.NoError(t, err)
	_, err = fixture.add(t, ctx, current.ExposureVersion, packageTool.String())
	var refusal *MCPToolExposureError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, "invalid_request", refusal.Code)
	require.Equal(t, []string{packageTool.String()}, refusal.UnknownTools)
}
