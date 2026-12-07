package mcp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/workload"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
	"github.com/speakeasy-api/gram/server/internal/usersessions/replay"
	workloadidentity_repo "github.com/speakeasy-api/gram/server/internal/workloadidentity/repo"
)

const workloadGrantTestIssuer = "https://idp.example.test"

// failingWorkloadKeys answers every key lookup with err.
type failingWorkloadKeys struct{ err error }

type failingFeatureProvider struct{ err error }

func (p failingFeatureProvider) IsFlagEnabled(context.Context, feature.Flag, string, map[string]string) (bool, error) {
	return false, p.err
}

func (p failingFeatureProvider) IsFlagEnabledLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (bool, error) {
	return false, p.err
}

func (p failingFeatureProvider) FlagPayload(context.Context, feature.Flag, string, map[string]string) ([]byte, error) {
	return nil, p.err
}

func (k failingWorkloadKeys) VerificationKeyForAlgorithm(context.Context, jwks.Source, string, jose.SignatureAlgorithm) (*jose.JSONWebKey, error) {
	return nil, k.err
}

// unusedReplayGuard holds long enough for any assertion and is never reached
// by a test that fails before the replay stage.
type unusedReplayGuard struct{}

func (unusedReplayGuard) MaxHold() time.Duration { return 24 * time.Hour }
func (unusedReplayGuard) Reserve(context.Context, replay.Key, time.Time) (bool, error) {
	return false, errors.New("replay reservation is not expected")
}

// admitWithFailingKeys runs the grant's stages against a trusted issuer whose
// key lookup fails with keyErr.
func admitWithFailingKeys(t *testing.T, keyErr error) error {
	t.Helper()

	verifier, err := workload.NewVerifier(failingWorkloadKeys{err: keyErr}, unusedReplayGuard{})
	require.NoError(t, err)
	lookup := &countingLookup{issuer: workloadidentity_repo.WorkloadIssuer{
		ID:      uuid.New(),
		Name:    "test issuer",
		Issuer:  workloadGrantTestIssuer,
		JwksUri: workloadGrantTestIssuer + "/jwks",
	}, found: true}
	grant := &workloadGrant{
		issuers:    newWorkloadTestAdmission(t, lookup.fn(), allowAllWorkloadLookups),
		identities: newStaticWorkloadIdentityLookup(),
		verifier:   verifier,
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader(jose.HeaderKey("kid"), "rotated-key"))
	require.NoError(t, err)
	audience := "https://gram.example.test/mcp/workload"
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer:   workloadGrantTestIssuer,
		Subject:  "repo:acme/app:ref:refs/heads/main",
		Audience: jwt.Audience{audience},
		Expiry:   jwt.NewNumericDate(now.Add(time.Minute)),
		IssuedAt: jwt.NewNumericDate(now),
		ID:       uuid.NewString(),
	}).Serialize()
	require.NoError(t, err)

	_, err = admitWorkloadAssertion(t.Context(), grant, workloadTestTenant(), []string{audience}, raw)
	return err
}

// A key set that could not be consulted for budget decides nothing about the
// assertion's kid, so the grant answers retryably rather than invalid_grant.
func TestAdmitWorkloadAssertion_KeyRateLimitIsRetryable(t *testing.T) {
	t.Parallel()

	for _, limit := range []error{jwks.ErrFetchRateLimited, jwks.ErrRefreshRateLimited} {
		err := admitWithFailingKeys(t, fmt.Errorf("resolve key: %w", limit))

		refusal, ok := errors.AsType[*workloadGrantError](err)
		require.True(t, ok, "%v", err)
		require.Equal(t, workloadGrantUnavailable, refusal.outcome, "%v", limit)
		require.Equal(t, "issuer_keys_rate_limited", refusal.reason)
	}
}

// A kid the issuer does not publish is a verdict on the assertion.
func TestAdmitWorkloadAssertion_UnknownKeyIsRefused(t *testing.T) {
	t.Parallel()

	err := admitWithFailingKeys(t, fmt.Errorf("resolve key: %w", jwks.ErrKeyNotFound))

	refusal, ok := errors.AsType[*workloadGrantError](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, workloadGrantRefused, refusal.outcome)
	require.Equal(t, string(workload.ReasonKeyUnknown), refusal.reason)
}

// A key resolver fault is ours: an internal server_error, not invalid_grant
// and not the retryable 503 a dependency outage gets.
func TestAdmitWorkloadAssertion_KeyResolverFaultIsInternal(t *testing.T) {
	t.Parallel()

	err := admitWithFailingKeys(t, fmt.Errorf("resolve key: %w", jwks.ErrKeyResolverFault))
	require.ErrorIs(t, err, jwks.ErrKeyResolverFault)
	_, refused := errors.AsType[*workloadGrantError](err)
	require.False(t, refused, "%v", err)

	logger := testenv.NewLogger(t)
	w := httptest.NewRecorder()
	oops.OAuthErrHandle(logger, func(w http.ResponseWriter, r *http.Request) error {
		return (&Service{logger: logger}).writeWorkloadGrantRefusal(r.Context(), w, logger, presentedWorkload{}, err)
	}).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/token", nil))
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	require.JSONEq(t, `{"error":"server_error","error_description":"the request could not be completed"}`, w.Body.String())
	require.Empty(t, w.Header().Get("Retry-After"))
}

func TestWorkloadAssertionPolicyRejectsChangedVerificationSource(t *testing.T) {
	t.Parallel()
	issuer := workloadidentity_repo.WorkloadIssuer{ID: uuid.New(), JwksUri: "https://issuer.example/keys", AllowAssertionReuse: pgtype.Bool{Bool: true, Valid: true}}
	verified := presentedWorkload{issuerID: issuer.ID, jwksURI: issuer.JwksUri, allowAssertionReuse: true}
	require.True(t, workloadAssertionPolicyMatches(issuer, verified))
	issuer.JwksUri = "https://issuer.example/replacement-keys"
	require.False(t, workloadAssertionPolicyMatches(issuer, verified), "an update committed before the issuance snapshot must invalidate earlier verification")
}

func TestRecheckWorkloadGrantStoredGatewayRequiresCurrentRollout(t *testing.T) {
	t.Parallel()
	organizationID := "test-org"
	flags := new(feature.InMemory)
	service := &Service{features: flags, logger: testenv.NewLogger(t)}
	endpoint := &ResolvedMcpEndpoint{
		OrganizationID:      organizationID,
		ProjectID:           uuid.New(),
		UserSessionIssuerID: uuid.New(),
		MetaMcpServerID:     uuid.NullUUID{UUID: uuid.New(), Valid: true},
	}
	grant := workloadGrantIssuance{endpoint: endpoint}

	require.ErrorIs(t, service.recheckWorkloadGrantAuthorization(t.Context(), grant), errGatewayMachineAccessDisabled)
	lookupErr := errors.New("flag lookup failed")
	service.features = failingFeatureProvider{err: lookupErr}
	err := service.recheckWorkloadGrantAuthorization(t.Context(), grant)
	require.ErrorIs(t, err, lookupErr)
	refusal, ok := errors.AsType[*workloadGrantError](err)
	require.True(t, ok)
	require.Equal(t, workloadGrantUnavailable, refusal.outcome)
	service.features = flags
	flags.SetFlag(feature.FlagStoredGatewayMachineAccess, organizationID, true)
	require.NoError(t, service.recheckWorkloadGrantAuthorization(t.Context(), grant))
}

func TestRecheckWorkloadGrantInferenceUsesFreshPoliciesWithoutChallengeLogging(t *testing.T) {
	t.Parallel()
	project := uuid.New()
	engine := authz.NewEngine(testenv.NewLogger(t), nil, func(context.Context, string) (bool, error) {
		t.Error("transactional recheck must not publish challenge logs through the pool")
		return true, nil
	}, nil)
	service := &Service{aiCatalog: aivendorstest.NewStore(), authz: engine}
	grant := workloadGrantIssuance{session: sessionIssuance{ProjectID: project, Audience: InferenceResource}}
	ctx := contextvalues.WithAuthenticatedActor(t.Context(), &contextvalues.AuthContext{UserID: "owner", ActiveOrganizationID: "test-org"}, urn.NewPrincipal(urn.PrincipalTypeUser, "owner"))
	ctx = contextvalues.SetActingSurface(ctx, contextvalues.ActingSurfacePlatformMCP)
	allow := []authz.Grant{authz.NewGrant(authz.ScopeInferenceExecute, project.String())}
	for _, revoked := range []string{"none", "ceiling", "agent", "owner"} {
		t.Run(revoked, func(t *testing.T) {
			t.Parallel()
			admission := authz.WorkloadSessionAdmission{AgentPrincipal: urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString()).String(), OwnerUserID: "owner", Ceiling: allow, Agent: allow, Owner: allow}
			switch revoked {
			case "ceiling":
				admission.Ceiling = nil
			case "agent":
				admission.Agent = nil
			case "owner":
				admission.Owner = nil
			}
			admitter := authz.NewEngine(testenv.NewLogger(t), nil, nil, nil, authz.EngineOpts{
				AdmitWorkloadSessionInTx: func(context.Context, pgx.Tx) (authz.WorkloadSessionAdmission, error) { return admission, nil },
			})
			fresh, err := admitter.AdmitWorkloadSessionInTx(ctx, nil)
			require.NoError(t, err)
			err = service.recheckWorkloadGrantAuthorization(fresh, grant)
			if revoked == "none" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, errCredentialRejected)
			}
		})
	}
}
