package litellm

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

// projectCheckAuthorizer records which project check ran: "read" for
// project:read, "hooks" when the project resolves without it so that
// org:hooks_ingest decides.
type projectCheckAuthorizer struct {
	authCtx *contextvalues.AuthContext
	checks  *[]string
}

func (a projectCheckAuthorizer) Authorize(ctx context.Context, _ string, scheme *security.APIKeyScheme) (context.Context, error) {
	if scheme.Name == constants.ProjectSlugSecuritySchema {
		*a.checks = append(*a.checks, "read")
	}
	return authenticatedContext(ctx, a.authCtx), nil
}

func (a projectCheckAuthorizer) AuthorizeWithHandlerProjectAccess(ctx context.Context, _ string, _ *security.APIKeyScheme) (context.Context, error) {
	*a.checks = append(*a.checks, "hooks")
	return authenticatedContext(ctx, a.authCtx), nil
}

func TestProjectCheck_IngestionChecksHooksIngestAndInstanceMethodsProjectRead(t *testing.T) {
	t.Parallel()
	projectScheme := &security.APIKeyScheme{Name: constants.ProjectSlugSecuritySchema, Scopes: []string{}, RequiredScopes: []string{}}

	for method, want := range map[string]string{
		"ingest":            "hooks",
		"traces":            "hooks",
		"createInstance":    "read",
		"listInstances":     "read",
		"rotateInstanceKey": "read",
		"revokeInstance":    "read",
	} {
		var checks []string
		service := unitService(t, nil, testAuthContext())
		service.auth = projectCheckAuthorizer{authCtx: testAuthContext(), checks: &checks}

		_, err := service.APIKeyAuth(context.WithValue(t.Context(), goa.MethodKey, method), "project", projectScheme)
		require.NoError(t, err, method)
		require.Equal(t, []string{want}, checks, method)
	}
}

func TestProjectCheck_OTLPRequestsCheckHooksIngest(t *testing.T) {
	t.Parallel()
	var checks []string
	service := unitService(t, nil, testAuthContext())
	service.auth = projectCheckAuthorizer{authCtx: testAuthContext(), checks: &checks}

	header := http.Header{}
	header.Set(constants.APIKeyHeader, "key")
	header.Set(constants.ProjectHeader, "project")
	_, err := service.authenticateOTLPRequest(t.Context(), header)
	require.NoError(t, err)
	require.Equal(t, []string{"hooks"}, checks)
}
