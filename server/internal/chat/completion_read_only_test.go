package chat

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// The service has no billing, database or model client, so any step past the
// guard would panic. A clean CodeForbidden proves the refusal comes first.
func TestHandleCompletionRefusesDemoOrganization(t *testing.T) {
	t.Parallel()
	projectID := uuid.New()
	s := (&Service{}).WithWorkloadInference(workloadInferenceAuthorizerFunc(func(ctx context.Context, _ string) (context.Context, bool, error) {
		authCtx := &contextvalues.AuthContext{ActiveOrganizationID: constants.DemoOrganizationID, ProjectID: &projectID}
		return contextvalues.WithAuthenticatedActor(ctx, authCtx, urn.NewWorkloadPrincipal(uuid.New(), "test-subject")), true, nil
	}))
	r := httptest.NewRequest("POST", "/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer test-token")

	err := s.HandleCompletion(httptest.NewRecorder(), r)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}
