package activities

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/sourcegraph/conc/pool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/openapi"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestProcessDeployment_DoOpenAPIv3RejectsTooManyDocuments(t *testing.T) {
	t.Parallel()

	assets := make([]*types.OpenAPIv3DeploymentAsset, openapi.MaxDocumentsPerDeployment+1)
	for i := range assets {
		assets[i] = &types.OpenAPIv3DeploymentAsset{
			ID:      uuid.NewString(),
			AssetID: uuid.NewString(),
			Name:    fmt.Sprintf("doc-%d", i),
			Slug:    types.Slug(fmt.Sprintf("doc-%d", i)),
		}
	}

	p := &ProcessDeployment{
		logger: testenv.NewLogger(t),
	}
	workers := pool.New().WithErrors()

	err := p.doOpenAPIv3(
		t.Context(),
		workers,
		uuid.New(),
		uuid.New(),
		"test-org",
		"test-project",
		&types.Deployment{Openapiv3Assets: assets},
	)
	require.ErrorIs(t, err, openapi.ErrDocumentLimitExceeded)
	require.ErrorIs(t, err, oops.ErrPermanent)
	require.ErrorContains(t, err, fmt.Sprintf("%d", openapi.MaxDocumentsPerDeployment))
}
