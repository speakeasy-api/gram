package testenv

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// LegacyPackage describes rows left behind by the retired packages feature: a
// package published from one project's deployment and installed on another
// deployment.
type LegacyPackage struct {
	Name                  string
	OrganizationID        string
	PublisherProjectID    uuid.UUID
	PublisherDeploymentID uuid.UUID
	ConsumerDeploymentID  uuid.UUID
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
