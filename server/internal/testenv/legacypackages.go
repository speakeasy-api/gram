package testenv

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// InstallLegacyPackageTool creates a publisher project in organizationID whose
// completed deployment holds one HTTP tool, publishes that deployment as a
// legacy package and installs it on consumerDeploymentID. It returns the
// package tool's URN, which tool resolution must ignore.
func InstallLegacyPackageTool(t *testing.T, ctx context.Context, db testrepo.DBTX, organizationID string, consumerDeploymentID uuid.UUID) urn.Tool {
	t.Helper()

	q := testrepo.New(db)
	suffix := uuid.NewString()[:8]
	publisherProjectID, err := q.CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
		ID:             uuid.New(),
		Name:           "Legacy package publisher",
		Slug:           "legacy-publisher-" + suffix,
		OrganizationID: organizationID,
	})
	require.NoError(t, err)

	publisherDeploymentID := uuid.New()
	err = q.InsertCompletedDeploymentFixture(ctx, testrepo.InsertCompletedDeploymentFixtureParams{
		ID:             publisherDeploymentID,
		UserID:         "legacy-publisher",
		ProjectID:      publisherProjectID,
		OrganizationID: organizationID,
		IdempotencyKey: uuid.NewString(),
	})
	require.NoError(t, err)

	toolURN := urn.NewTool(urn.ToolKindHTTP, "legacy-vendor", "get_rates_"+suffix)
	err = q.InsertHTTPToolDefinitionFixture(ctx, testrepo.InsertHTTPToolDefinitionFixtureParams{
		ToolUrn:      toolURN,
		ProjectID:    publisherProjectID,
		DeploymentID: publisherDeploymentID,
		Name:         toolURN.Name,
	})
	require.NoError(t, err)

	InstallLegacyPackage(t, ctx, db, LegacyPackage{
		Name:                  "legacy-package-" + suffix,
		OrganizationID:        organizationID,
		PublisherProjectID:    publisherProjectID,
		PublisherDeploymentID: publisherDeploymentID,
		ConsumerDeploymentID:  consumerDeploymentID,
		Deleted:               false,
	})

	return toolURN
}

// LegacyPackage describes rows left behind by the retired packages feature: a
// package published from one project's deployment and installed on another
// deployment.
type LegacyPackage struct {
	Name                  string
	OrganizationID        string
	PublisherProjectID    uuid.UUID
	PublisherDeploymentID uuid.UUID
	ConsumerDeploymentID  uuid.UUID
	// Deleted soft-deletes the package row, as deleting a package did.
	Deleted bool
}

// InstallLegacyPackage writes a legacy package install so tests can check that
// tool resolution ignores it.
func InstallLegacyPackage(t *testing.T, ctx context.Context, db testrepo.DBTX, pkg LegacyPackage) {
	t.Helper()

	err := testrepo.New(db).InstallLegacyPackageFixture(ctx, testrepo.InstallLegacyPackageFixtureParams{
		Name:                  pkg.Name,
		OrganizationID:        pkg.OrganizationID,
		PublisherProjectID:    pkg.PublisherProjectID,
		PublisherDeploymentID: pkg.PublisherDeploymentID,
		ConsumerDeploymentID:  pkg.ConsumerDeploymentID,
		Deleted:               pkg.Deleted,
	})
	require.NoError(t, err)
}

// CountLegacyPackageInstalls returns how many package installs a deployment
// has recorded.
func CountLegacyPackageInstalls(t *testing.T, ctx context.Context, db testrepo.DBTX, deploymentID uuid.UUID) int64 {
	t.Helper()

	count, err := testrepo.New(db).CountLegacyPackageInstallsFixture(ctx, deploymentID)
	require.NoError(t, err)

	return count
}
