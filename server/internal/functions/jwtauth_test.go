package functions_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"goa.design/goa/v3/security"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	deprepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/functions/runnerkeys"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

var runnerTokenScheme = &security.JWTScheme{
	Name:           constants.FunctionTokenSecurityScheme,
	Scopes:         nil,
	RequiredScopes: nil,
}

// runnerIdentity is the function a runner token speaks for.
type runnerIdentity struct {
	projectID    uuid.UUID
	deploymentID uuid.UUID
	functionID   uuid.UUID
}

// deployRunner creates a functions deployment and returns the identity of its
// function together with a token signed the way that function's runner signs
// one: HS256 over the function's own runner key.
func deployRunner(t *testing.T, ctx context.Context, ti *testInstance) (runnerIdentity, string) {
	t.Helper()

	dep := createFunctionsDeployment(t, ctx, ti)
	require.NotEmpty(t, dep.Deployment.FunctionsAssets, "expected functions assets in deployment")

	ident := runnerIdentity{
		projectID:    uuid.MustParse(dep.Deployment.ProjectID),
		deploymentID: uuid.MustParse(dep.Deployment.ID),
		functionID:   uuid.MustParse(dep.Deployment.FunctionsAssets[0].ID),
	}

	rows, err := deprepo.New(ti.conn).GetFunctionCredentialsBatch(ctx, deprepo.GetFunctionCredentialsBatchParams{
		ProjectID:    ident.projectID,
		DeploymentID: ident.deploymentID,
		FunctionIds:  []uuid.UUID{ident.functionID},
	})
	require.NoError(t, err)
	require.Len(t, rows, 1, "expected one runner key for the function")

	keys := runnerkeys.WithoutOrganizationEncryption(testenv.NewLogger(t), ti.conn, testenv.NewEncryptionClient(t))
	key, err := keys.Open(ctx, runnerkeys.Stored{
		OrganizationID: rows[0].OrganizationID,
		Platform:       rows[0].EncryptionKey,
		Org:            rows[0].EncryptionKeyOrgEncrypted,
	})
	require.NoError(t, err)

	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": fmt.Sprintf("%s:%s:%s", ident.projectID, ident.deploymentID, ident.functionID),
		"exp": time.Now().Add(10 * time.Minute).Unix(),
	}).SignedString(key)
	require.NoError(t, err)

	return ident, token
}

func requireUnauthorized(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
}

func TestService_JWTAuth_AdmitsRunnerToken(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestFunctionsService(t)
	ident, token := deployRunner(t, ctx, ti)

	admitted, err := ti.service.JWTAuth(ctx, token, runnerTokenScheme)
	require.NoError(t, err)

	authCtx := functions.PullRunnerAuthContext(admitted)
	require.NotNil(t, authCtx)
	require.Equal(t, ident.projectID, authCtx.ProjectID)
	require.Equal(t, ident.deploymentID, authCtx.DeploymentID)
	require.Equal(t, ident.functionID, authCtx.FunctionID)
}

func TestService_JWTAuth_RefusesRunnerTokenOfDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestFunctionsService(t)
	_, token := deployRunner(t, ctx, ti)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	disabled, err := adminrepo.New(ti.conn).AdminDisableOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), disabled, "expected the organization to be disabled")

	_, err = ti.service.JWTAuth(ctx, token, runnerTokenScheme)
	requireUnauthorized(t, err)
}

func TestService_JWTAuth_AdmitsRunnerTokenOnceOrganizationIsEnabledAgain(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestFunctionsService(t)
	_, token := deployRunner(t, ctx, ti)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	_, err := adminrepo.New(ti.conn).AdminDisableOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)

	_, err = ti.service.JWTAuth(ctx, token, runnerTokenScheme)
	requireUnauthorized(t, err)

	enabled, err := adminrepo.New(ti.conn).AdminEnableOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), enabled, "expected the organization to be enabled")

	_, err = ti.service.JWTAuth(ctx, token, runnerTokenScheme)
	require.NoError(t, err)
}

func TestService_JWTAuth_RefusesRunnerTokenOfDeletedProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestFunctionsService(t)
	ident, token := deployRunner(t, ctx, ti)

	_, err := ti.service.JWTAuth(ctx, token, runnerTokenScheme)
	require.NoError(t, err)

	deletedID, err := projectsrepo.New(ti.conn).DeleteProject(ctx, ident.projectID)
	require.NoError(t, err)
	require.Equal(t, ident.projectID, deletedID, "expected the project to be deleted")

	_, err = ti.service.JWTAuth(ctx, token, runnerTokenScheme)
	requireUnauthorized(t, err)
}

// Another organization's disable must not reach this organization's runners.
func TestService_JWTAuth_AdmitsRunnerTokenWhenAnotherOrganizationIsDisabled(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestFunctionsService(t)
	_, token := deployRunner(t, ctx, ti)

	otherOrganizationID := "org-" + uuid.NewString()
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:             otherOrganizationID,
		Name:           "Other organization",
		Slug:           otherOrganizationID,
		WorkosID:       pgtype.Text{String: "", Valid: false},
		Whitelisted:    pgtype.Bool{Bool: true, Valid: true},
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	disabled, err := adminrepo.New(ti.conn).AdminDisableOrganization(ctx, otherOrganizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), disabled, "expected the other organization to be disabled")

	_, err = ti.service.JWTAuth(ctx, token, runnerTokenScheme)
	require.NoError(t, err)
}
