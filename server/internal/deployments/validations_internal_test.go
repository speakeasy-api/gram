package deployments

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/openapi"
)

func TestValidateUpserts_RejectsTooManyOpenAPIDocuments(t *testing.T) {
	t.Parallel()

	docs := make([]upsertOpenAPIv3, openapi.MaxDocumentsPerDeployment+1)
	for i := range docs {
		docs[i] = upsertOpenAPIv3{
			assetID: uuid.New(),
			name:    fmt.Sprintf("doc-%d", i),
			slug:    fmt.Sprintf("doc-%d", i),
		}
	}

	err := validateUpserts(docs, nil)
	require.ErrorIs(t, err, openapi.ErrDocumentLimitExceeded)
	require.ErrorContains(t, err, fmt.Sprintf("%d", openapi.MaxDocumentsPerDeployment))
}

func TestValidateUpserts_AllowsMaxOpenAPIDocuments(t *testing.T) {
	t.Parallel()

	docs := make([]upsertOpenAPIv3, openapi.MaxDocumentsPerDeployment)
	for i := range docs {
		docs[i] = upsertOpenAPIv3{
			assetID: uuid.New(),
			name:    fmt.Sprintf("doc-%d", i),
			slug:    fmt.Sprintf("doc-%d", i),
		}
	}

	require.NoError(t, validateUpserts(docs, nil))
}
