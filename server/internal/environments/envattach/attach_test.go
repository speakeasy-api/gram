package envattach_test

import (
	"context"
	"log"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/environments/envattach"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
		os.Exit(1)
	}
	infra = res
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func requireOops(t *testing.T, err error, code oops.Code) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, code, oopsErr.Code)
}

func TestAuthorize_EnforcesRBACTargetWriteAndEnvironmentRead(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "envattachtest")
	require.NoError(t, err)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("envattach"), billing.NewStubClient(logger, tracerProvider))
	ctx := authztest.InitAuthContext(t, t.Context(), conn, sessionManager)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID

	engine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	env, err := environmentsrepo.New(conn).CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      projectID,
		Name:           "Production",
		Slug:           "production-" + uuid.NewString()[:8],
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	targetWrite := authz.Project(authz.ProjectIDOf(projectID)).Write()

	// Nil engine fails closed.
	_, err = envattach.Authorize(ctx, logger, nil, conn, projectID, toolconfig.ID(env.ID), targetWrite)
	requireOops(t, err, oops.CodeUnexpected)

	// Missing target write check fails closed.
	_, err = envattach.Authorize(ctx, logger, engine, conn, projectID, toolconfig.ID(env.ID))
	requireOops(t, err, oops.CodeUnexpected)

	// Unenforced legacy API key is refused.
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil
	legacyCtx := contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
	_, err = envattach.Authorize(legacyCtx, logger, engine, conn, projectID, toolconfig.ID(env.ID), targetWrite)
	requireOops(t, err, oops.CodeForbidden)

	// Target write without environment:read is refused (for both existing and missing IDs).
	writerOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectWrite, projectID.String()))
	_, err = envattach.Authorize(writerOnly, logger, engine, conn, projectID, toolconfig.ID(env.ID), targetWrite)
	requireOops(t, err, oops.CodeForbidden)
	_, err = envattach.Authorize(writerOnly, logger, engine, conn, projectID, toolconfig.ID(uuid.New()), targetWrite)
	requireOops(t, err, oops.CodeForbidden)

	// environment:read without target write is refused.
	envReadOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()))
	_, err = envattach.Authorize(envReadOnly, logger, engine, conn, projectID, toolconfig.ID(env.ID), targetWrite)
	requireOops(t, err, oops.CodeForbidden)

	// Target write + project-wide environment:read receives 404 for unknown IDs.
	projectReader := authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, projectID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, projectID.String()),
	)
	_, err = envattach.Authorize(projectReader, logger, engine, conn, projectID, toolconfig.ID(uuid.New()), targetWrite)
	requireOops(t, err, oops.CodeNotFound)

	// Target write + environment:read on the environment succeeds by ID and by slug.
	allowed := authztest.WithExactGrants(
		t,
		ctx,
		authz.NewGrant(authz.ScopeProjectWrite, projectID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()),
	)
	got, err := envattach.Authorize(allowed, logger, engine, conn, projectID, toolconfig.ID(env.ID), targetWrite)
	require.NoError(t, err)
	require.Equal(t, env.ID, got.ID)

	gotBySlug, err := envattach.Authorize(allowed, logger, engine, conn, projectID, toolconfig.Slug(env.Slug), targetWrite)
	require.NoError(t, err)
	require.Equal(t, env.ID, gotBySlug.ID)

	// CanAttach mirrors Authorize without challenges and returns false for legacy keys.
	canLegacy, err := envattach.CanAttach(legacyCtx, engine, env, targetWrite)
	require.NoError(t, err)
	require.False(t, canLegacy)

	canWriterOnly, err := envattach.CanAttach(writerOnly, engine, env, targetWrite)
	require.NoError(t, err)
	require.False(t, canWriterOnly)

	canAllowed, err := envattach.CanAttach(allowed, engine, env, targetWrite)
	require.NoError(t, err)
	require.True(t, canAllowed)

	// AuthorizeUnlink enforces the same rules for unlink operations.
	requireOops(t, envattach.AuthorizeUnlink(legacyCtx, logger, engine, projectID, env, nil, targetWrite), oops.CodeForbidden)
	requireOops(t, envattach.AuthorizeUnlink(envReadOnly, logger, engine, projectID, env, nil, targetWrite), oops.CodeForbidden)
	requireOops(t, envattach.AuthorizeUnlink(writerOnly, logger, engine, projectID, environmentsrepo.Environment{}, pgx.ErrNoRows, targetWrite), oops.CodeForbidden)
	require.NoError(t, envattach.AuthorizeUnlink(allowed, logger, engine, projectID, env, nil, targetWrite))
	require.NoError(t, envattach.AuthorizeUnlink(projectReader, logger, engine, projectID, environmentsrepo.Environment{}, pgx.ErrNoRows, targetWrite))
}
