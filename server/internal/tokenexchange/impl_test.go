package tokenexchange_test

import (
	"context"
	"log"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/token_exchange"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/tokenexchange"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true})
	if err != nil {
		log.Fatalf("Failed to launch test infrastructure: %v", err)
	}
	infra = res
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Printf("Failed to cleanup test infrastructure: %v", err)
	}
	os.Exit(code)
}

var installKeyScheme = &security.APIKeyScheme{
	Name:           "apikey",
	Scopes:         []string{"agent"},
	RequiredScopes: []string{"agent"},
}

type exchangeTest struct {
	conn    *pgxpool.Pool
	svc     *tokenexchange.Service
	authCtx *contextvalues.AuthContext
}

func newExchangeTest(t *testing.T) (context.Context, exchangeTest) {
	t.Helper()
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billing.NewStubClient(logger, tracerProvider))
	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.Email)

	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient(), authz.EngineOpts{AdmitPrincipalCredential: runtimepolicy.AdmitPrincipalCredential, AdmitWorkloadSession: runtimepolicy.AdmitWorkloadSession})
	svc := tokenexchange.NewService(logger, tracerProvider, conn, sessionManager, authzEngine, "local")
	return ctx, exchangeTest{conn: conn, svc: svc, authCtx: authCtx}
}

func countOrgKeys(t *testing.T, ctx context.Context, et exchangeTest) int {
	t.Helper()
	keys, err := keysrepo.New(et.conn).ListAPIKeysByOrganization(ctx, et.authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	return len(keys)
}

func TestExchange_InstallKeyMintsMemberKey(t *testing.T) {
	t.Parallel()
	ctx, et := newExchangeTest(t)
	authCtx := et.authCtx

	key, keyHash, keyPrefix, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("local"))
	require.NoError(t, err)
	_, err = keysrepo.New(et.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CreatedByUserID: authCtx.UserID,
		Name:            "install-key",
		KeyPrefix:       keyPrefix,
		KeyHash:         keyHash,
		Scopes:          []string{"agent"},
	})
	require.NoError(t, err)

	admitted, err := et.svc.APIKeyAuth(context.WithValue(t.Context(), goa.MethodKey, "exchange"), key, installKeyScheme)
	require.NoError(t, err)
	res, err := et.svc.Exchange(admitted, &gen.ExchangePayload{ApikeyToken: nil, Email: *authCtx.Email})
	require.NoError(t, err)
	require.NotEmpty(t, res.AccessToken)
	require.Equal(t, *authCtx.Email, res.UserEmail)
}

func TestExchange_CallerWithoutSignInPermissionMintsNothing(t *testing.T) {
	t.Parallel()
	ctx, et := newExchangeTest(t)
	authCtx := et.authCtx

	agent, err := agentsrepo.New(et.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: authCtx.ActiveOrganizationID, OwnerUserID: authCtx.UserID, Name: "No sign-in agent",
	})
	require.NoError(t, err)
	actor := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String())
	delegated := []authz.Grant{authz.NewGrant(authz.ScopeOrgDeviceAgentSync, authCtx.ActiveOrganizationID)}
	for _, principal := range []urn.Principal{actor, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)} {
		_, err = accessrepo.New(et.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
			OrganizationID: authCtx.ActiveOrganizationID,
			PrincipalUrn:   principal,
			Scope:          string(authz.ScopeOrgDeviceAgentSync),
			Selectors:      []byte(`{"resource_kind":"org","resource_id":"` + authCtx.ActiveOrganizationID + `"}`),
		})
		require.NoError(t, err)
	}
	policy, err := runtimepolicy.NewDelegatedPolicy(runtimepolicy.CurrentDelegatedPolicyVersion, delegated)
	require.NoError(t, err)
	rawPolicy, err := runtimepolicy.EncodeDelegatedPolicy(runtimepolicy.CurrentDelegatedPolicyVersion, policy)
	require.NoError(t, err)
	key, keyHash, keyPrefix, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("local"))
	require.NoError(t, err)
	_, err = keysrepo.New(et.conn).CreateAgentAPIKey(ctx, keysrepo.CreateAgentAPIKeyParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		CreatedByUserID:        authCtx.UserID,
		Name:                   "no-sign-in-key",
		KeyPrefix:              keyPrefix,
		KeyHash:                keyHash,
		SubjectUrn:             conv.ToPGText(actor.String()),
		DelegatedGrants:        rawPolicy,
		DelegatedGrantsVersion: pgtype.Int4{Int32: int32(runtimepolicy.CurrentDelegatedPolicyVersion), Valid: true},
		ExpiresAt:              pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	// No enforced key can hold the install transport scope yet, so admit the
	// agent key on the member scope to reach the permission check itself.
	memberScope := &security.APIKeyScheme{Name: "apikey", Scopes: []string{"agent_user"}, RequiredScopes: []string{"agent_user"}}
	enforced, err := et.svc.APIKeyAuth(context.WithValue(t.Context(), goa.MethodKey, "exchange"), key, memberScope)
	require.NoError(t, err)

	before := countOrgKeys(t, ctx, et)
	_, err = et.svc.Exchange(enforced, &gen.ExchangePayload{ApikeyToken: nil, Email: *authCtx.Email})
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
	require.Equal(t, before, countOrgKeys(t, ctx, et))
}
