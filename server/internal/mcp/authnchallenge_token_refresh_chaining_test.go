package mcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const chainedRefreshResourceIssuer = "https://as.chained-refresh.example.test"

// chainedRefreshFixture is an EMA-only endpoint as identity chaining sees it:
// an organization-level inbound session issuer trusting an IdP, a ready binding
// naming the endpoint's upstream, the binding's resource client attached with
// no interactive session, and a human holding a refreshable MCP grant.
type chainedRefreshFixture struct {
	ti             *testInstance
	org            string
	human          string
	idpIssuer      uuid.UUID
	idpClient      uuid.UUID
	configHash     string
	slug           string
	clientID       string
	refreshToken   string
	resourceKey    string
	userIssuer     uuid.UUID
	serverID       uuid.UUID
	resourceClient uuid.UUID
}

func newChainedRefreshFixture(t *testing.T) (context.Context, chainedRefreshFixture) {
	t.Helper()
	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	org, project := authCtx.ActiveOrganizationID, *authCtx.ProjectID
	fixtures := testrepo.New(ti.conn)
	rs := remotesessions_repo.New(ti.conn)
	us := usersessions_repo.New(ti.conn)

	human := "user-" + uuid.NewString()
	require.NoError(t, fixtures.InsertUserFixture(ctx, testrepo.InsertUserFixtureParams{ID: human, Email: human + "@example.test", DisplayName: "Chained refresh user"}))
	require.NoError(t, fixtures.CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: org, UserID: pgtype.Text{String: human, Valid: true}}))

	idpIssuer, idpClient := uuid.New(), uuid.New()
	require.NoError(t, fixtures.SeedDelegationLoaderIssuerFixture(ctx, testrepo.SeedDelegationLoaderIssuerFixtureParams{ID: idpIssuer, OrganizationID: pgtype.Text{String: org, Valid: true}, Slug: "idp-" + uuid.NewString()[:8], Issuer: "https://idp.chained-refresh.example.test", AuthorizationEndpoint: pgtype.Text{}, TokenEndpoint: pgtype.Text{}, JwksUri: pgtype.Text{}}))
	require.NoError(t, fixtures.SeedDelegationLoaderClientFixture(ctx, testrepo.SeedDelegationLoaderClientFixtureParams{ID: idpClient, OrganizationID: org, RemoteSessionIssuerID: idpIssuer, ClientID: "idp-client", Scope: []string{"openid", "email"}}))
	userIssuer, err := us.CreateOrganizationUserSessionIssuer(ctx, usersessions_repo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID: conv.ToPGText(org), Slug: "chained-refresh-" + uuid.NewString()[:8], AuthnChallengeMode: "chain",
		SessionDuration:              pgtype.Interval{Microseconds: time.Hour.Microseconds(), Valid: true},
		TrustedRemoteSessionIssuerID: uuid.NullUUID{UUID: idpIssuer, Valid: true}, TrustedRemoteSessionClientID: uuid.NullUUID{UUID: idpClient, Valid: true},
	})
	require.NoError(t, err)

	// The binding's resource client, registered for the JWT bearer grant.
	resourceIssuer, err := rs.CreateRemoteSessionIssuer(ctx, remotesessions_repo.CreateRemoteSessionIssuerParams{
		OrganizationID: conv.ToPGText(org), Slug: "chained-as-" + uuid.NewString()[:8], Issuer: chainedRefreshResourceIssuer,
		TokenEndpoint:                       conv.ToPGText(chainedRefreshResourceIssuer + "/token"),
		GrantTypesSupported:                 []string{oauthwire.GrantTypeJWTBearer},
		AuthorizationGrantProfilesSupported: []string{oauthwire.GrantProfileIDJAG},
		TokenEndpointAuthMethodsSupported:   []string{oauthwire.AuthMethodClientSecretPost},
		MetadataFetchedAt:                   conv.ToPGTimestamptz(time.Now()),
		ScopesSupported:                     []string{}, ResponseTypesSupported: []string{}, CodeChallengeMethodsSupported: []string{},
		IntrospectionEndpointAuthMethodsSupported: []string{}, IDTokenSigningAlgValuesSupported: []string{}, ClaimsSupported: []string{},
	})
	require.NoError(t, err)
	resourceClient, err := rs.CreateRemoteSessionClientFixture(ctx, remotesessions_repo.CreateRemoteSessionClientFixtureParams{
		OrganizationID: conv.ToPGText(org), RemoteSessionIssuerID: resourceIssuer.ID, ClientID: "chained-resource-client",
		TokenEndpointAuthMethod: conv.ToPGText(oauthwire.AuthMethodClientSecretPost), Scope: []string{},
	})
	require.NoError(t, err)
	_, err = clientsecretstest.New(t, ti.conn, ti.enc).Set(ctx, ti.conn, resourceClient.ID, clientsecrets.OwnerOf(conv.ToPGText(org), uuid.NullUUID{UUID: uuid.Nil, Valid: false}), []byte("resource-secret"), pgtype.Timestamptz{})
	require.NoError(t, err)
	_, err = rs.SetEMAClientGrants(ctx, remotesessions_repo.SetEMAClientGrantsParams{GrantTypes: []string{oauthwire.GrantTypeJWTBearer}, ID: resourceClient.ID, ProjectID: uuid.NullUUID{}, OrganizationID: conv.ToPGText(org)})
	require.NoError(t, err)

	const upstream = "https://api.chained-refresh.example.test/mcp"
	key := remotesessions_repo.GetEMABindingParams{ProjectID: project, OrganizationID: org, UserSessionIssuerID: userIssuer.ID, RemoteSessionIssuerID: resourceIssuer.ID, Resource: upstream}
	require.NoError(t, rs.EnsureEMABinding(ctx, remotesessions_repo.EnsureEMABindingParams(key)))
	binding, err := rs.GetEMABinding(ctx, key)
	require.NoError(t, err)
	_, err = rs.SetEMABinding(ctx, remotesessions_repo.SetEMABindingParams{
		State: conv.ToPGText(remotesessions.PreparationStateReady), RemoteSessionClientID: uuid.NullUUID{UUID: resourceClient.ID, Valid: true},
		Generation: binding.Generation + 1, GrantSource: conv.ToPGText(remotesessions.PreparationGrantSourceAdministratorDeclared),
		RequestedScopes: []string{"read"}, ClaimID: uuid.NullUUID{}, ClaimedAt: pgtype.Timestamptz{},
		ID: binding.ID, ProjectID: project, OrganizationID: org, ExpectedGeneration: binding.Generation,
	})
	require.NoError(t, err)

	slug := "chained-refresh-" + uuid.NewString()[:8]
	serverID := attachConsentRemoteMcpServer(t, ctx, ti.conn, project, userIssuer.ID, slug, upstream)
	associateServerRegistration(t, ctx, ti.conn, org, project, serverID, resourceClient.ID)
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID: project, CustomDomainID: uuid.NullUUID{}, McpServerID: conv.ToNullUUID(serverID), MetaMcpServerID: uuid.NullUUID{}, Slug: slug,
	})
	require.NoError(t, err)
	resourceKey := cacheEMAEndpointResource(t, ctx, ti, org, project, upstream, protectedresource.EndpointResource{Resource: upstream, AuthorizationServers: []string{chainedRefreshResourceIssuer}, Discovered: true})

	client, err := us.CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
		UserSessionIssuerID: userIssuer.ID, ClientID: "chained-refresh-client-" + uuid.NewString()[:8], ClientName: "chained refresh client",
		RedirectUris: []string{"http://localhost:3000/callback"}, TokenEndpointAuthMethod: "none",
	})
	require.NoError(t, err)
	refreshToken := "refresh-" + uuid.NewString()
	refreshHash := sha256.Sum256([]byte(refreshToken))
	jti := uuid.NewString()
	_, err = us.CreateUserSession(ctx, usersessions_repo.CreateUserSessionParams{
		UserSessionIssuerID: userIssuer.ID, UserSessionClientID: uuid.NullUUID{UUID: client.ID, Valid: true},
		SubjectUrn: urn.NewUserSubject(human), Jti: jti,
		RefreshTokenHash: conv.ToPGText(base64.RawURLEncoding.EncodeToString(refreshHash[:])),
		RefreshExpiresAt: conv.ToPGTimestamptz(time.Now().Add(time.Hour)), ExpiresAt: conv.ToPGTimestamptz(time.Now().Add(-time.Minute)),
		SignInID: uuid.NullUUID{},
	})
	require.NoError(t, err)

	offer := seedTypedSessionClient(t, ctx, ti, org, project, serverID, resourceClient.ID, authz.AuthClientTypeEMA, urn.NewUserSubject(human))
	seedTypedSessionChoice(t, ctx, ti, org, userIssuer.ID, jti, serverID, offer)

	trusted, err := rs.GetTrustedRemoteSessionClientForOrganization(ctx, remotesessions_repo.GetTrustedRemoteSessionClientForOrganizationParams{OrganizationID: org, IssuerID: idpIssuer, ClientID: idpClient})
	require.NoError(t, err)
	return ctx, chainedRefreshFixture{
		ti: ti, org: org, human: human, idpIssuer: idpIssuer, idpClient: idpClient,
		configHash: remotesessions.FederatedDelegationConfigurationHash(org, trusted.RemoteSessionIssuer, trusted.RemoteSessionClient),
		slug:       slug, clientID: client.ClientID, refreshToken: refreshToken, resourceKey: resourceKey,
		userIssuer: userIssuer.ID, serverID: serverID, resourceClient: resourceClient.ID,
	}
}

// cacheEMAEndpointResource stores discovery's answer for endpoint as
// ChallengeManager.ResolveEMAResource caches it, and returns the cache key.
func cacheEMAEndpointResource(t *testing.T, ctx context.Context, ti *testInstance, org string, project uuid.UUID, endpoint string, resource protectedresource.EndpointResource) string {
	t.Helper()
	digest := sha256.Sum256([]byte(org + "\n" + project.String() + "\n" + endpoint))
	key := "emaEndpointResource:v1:" + hex.EncodeToString(digest[:])
	entry := struct {
		Resource protectedresource.EndpointResource `json:"resource"`
		Invalid  bool                               `json:"invalid"`
		Failed   bool                               `json:"failed"`
	}{Resource: resource, Invalid: false, Failed: false}
	require.NoError(t, ti.cacheAdapter.Set(ctx, key, entry, time.Hour))
	return key
}

// installNonProbingChainer serves the fixture with a production chainer whose
// live discovery fails the test, reading cached discovery through cached.
func (f chainedRefreshFixture) installNonProbingChainer(t *testing.T, cached func(*remotesessions.ChallengeManager) func(context.Context, string, uuid.UUID, string) (protectedresource.EndpointResource, bool, error)) {
	t.Helper()
	logger := testenv.NewLogger(t)
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	challenges := remotesessions.NewChallengeManager(logger, testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), f.ti.conn, f.ti.enc, policy, nil, f.ti.cacheAdapter, f.ti.serverURL, remotesessions.WithClientSecrets(clientsecretstest.New(t, f.ti.conn, f.ti.enc)), remotesessions.WithUpstreamTokens(upstreamtokenstest.New(t, f.ti.conn, f.ti.enc)))
	chainer := identitychaining.New(logger, f.ti.conn, challenges.UpstreamTokens(), challenges, remotesessions.NewDelegationService(f.ti.conn, challenges), nil, f.ti.cacheAdapter)
	chainer.SetResourceResolver(func(context.Context, string, uuid.UUID, string) (protectedresource.EndpointResource, error) {
		t.Error("the token endpoint must never probe the upstream")
		return protectedresource.EndpointResource{}, errors.New("unexpected probe")
	})
	chainer.SetCachedResourceResolver(cached(challenges))
	f.ti.service.SetIdentityChainer(chainer)
}

// retainDelegation records the human's retained delegation in status, its
// assertion already expired; a durable one also holds a refresh grant.
func (f chainedRefreshFixture) retainDelegation(t *testing.T, ctx context.Context, status string) {
	t.Helper()
	refresh := pgtype.Text{}
	if status == "durable_credential_present" {
		refresh = conv.ToPGText("encrypted-refresh")
	}
	_, err := remotesessions_repo.New(f.ti.conn).UpsertTrustedDelegationCredentialFixture(ctx, remotesessions_repo.UpsertTrustedDelegationCredentialFixtureParams{
		OrganizationID: f.org, ClientID: f.idpClient, IssuerID: f.idpIssuer, SubjectUrn: urn.NewUserSubject(f.human).String(), ExpectedGeneration: 0,
		CredentialConfigHash:          conv.ToPGText(f.configHash),
		ObservationStatus:             conv.ToPGText(status),
		IdentityAssertionOrgEncrypted: conv.ToPGText("encrypted-assertion"),
		IdentityAssertionExpiresAt:    conv.ToPGTimestamptz(time.Now().Add(-time.Minute)),
		RefreshTokenOrgEncrypted:      refresh,
	})
	require.NoError(t, err)
}

func (f chainedRefreshFixture) refresh(t *testing.T, ctx context.Context) refreshResult {
	t.Helper()
	res := performRefreshRequest(ctx, f.ti, f.slug, f.clientID, f.refreshToken)
	require.NoError(t, res.err)
	return res
}

func requireRefreshReconnect(t *testing.T, res refreshResult) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, res.code, res.body)
	require.Contains(t, res.body, `"error":"invalid_grant"`)
	require.Contains(t, res.body, reconnectDescription)
}

// The default test service runs the production chainer and resource
// resolvers, so these refreshes are judged by a real Governor over real
// bindings, delegations and the shared discovery cache.
func TestHandleToken_ChainedRefreshServedByRetainedDelegation(t *testing.T) {
	t.Parallel()
	ctx, f := newChainedRefreshFixture(t)
	f.retainDelegation(t, ctx, "durable_credential_present")
	res := f.refresh(t, ctx)
	require.Equal(t, http.StatusOK, res.code, res.body)
}

func TestHandleToken_ChainedRefreshNeedsReconnectWhenDelegationNeedsReauthentication(t *testing.T) {
	t.Parallel()
	ctx, f := newChainedRefreshFixture(t)
	f.retainDelegation(t, ctx, "reauthentication_required")
	requireRefreshReconnect(t, f.refresh(t, ctx))
}

func TestHandleToken_ChainedRefreshNeedsReconnectWhenNoProviderCanServe(t *testing.T) {
	t.Parallel()
	ctx, f := newChainedRefreshFixture(t)
	f.retainDelegation(t, ctx, "durable_credential_present")
	fixtures := testrepo.New(f.ti.conn)
	keys, err := fixtures.SeedJsonWebKeySetFixture(ctx, testrepo.SeedJsonWebKeySetFixtureParams{OrganizationID: f.org, Name: "speakeasy-issuer-" + uuid.NewString()[:8]})
	require.NoError(t, err)
	internal, err := fixtures.SeedInternalSessionIssuerFixture(ctx, testrepo.SeedInternalSessionIssuerFixtureParams{OrganizationID: f.org, Issuer: "https://speakeasy.example.test/oauth/idp/org/" + f.org, JsonWebKeySetID: keys})
	require.NoError(t, err)
	vendor, err := remotesessions.NormalizeVendorIssuer(chainedRefreshResourceIssuer)
	require.NoError(t, err)
	// Only the Speakeasy provider, which the test deployment cannot sign with,
	// so the runtime answers every call with a reconnect challenge.
	require.NoError(t, remotesessions_repo.New(f.ti.conn).InsertEMAProvider(ctx, remotesessions_repo.InsertEMAProviderParams{
		OrganizationID: f.org, VendorIssuer: vendor,
		RemoteSessionIssuerID:   uuid.NullUUID{},
		InternalSessionIssuerID: uuid.NullUUID{UUID: internal, Valid: true},
		Position:                0,
	}))
	requireRefreshReconnect(t, f.refresh(t, ctx))
}

func TestHandleToken_ChainedRefreshNeedsReconnectAfterTrustedRegistrationRotated(t *testing.T) {
	t.Parallel()
	ctx, f := newChainedRefreshFixture(t)
	f.retainDelegation(t, ctx, "durable_credential_present")
	owner := clientsecrets.OwnerOf(conv.ToPGText(f.org), uuid.NullUUID{UUID: uuid.Nil, Valid: false})
	_, err := clientsecretstest.New(t, f.ti.conn, f.ti.enc).Set(ctx, f.ti.conn, f.idpClient, owner, []byte("rotated-secret"), pgtype.Timestamptz{})
	require.NoError(t, err)
	requireRefreshReconnect(t, f.refresh(t, ctx))
}

func TestHandleToken_ChainedRefreshProceedsThroughTransientDiscoveryFailure(t *testing.T) {
	t.Parallel()
	ctx, f := newChainedRefreshFixture(t)
	// A delegation that would otherwise demand a reconnect.
	f.retainDelegation(t, ctx, "reauthentication_required")
	f.installNonProbingChainer(t, func(*remotesessions.ChallengeManager) func(context.Context, string, uuid.UUID, string) (protectedresource.EndpointResource, bool, error) {
		return func(context.Context, string, uuid.UUID, string) (protectedresource.EndpointResource, bool, error) {
			return protectedresource.EndpointResource{}, true, errors.New("endpoint resource discovery temporarily unavailable")
		}
	})
	res := f.refresh(t, ctx)
	require.Equal(t, http.StatusOK, res.code, "a transient fault never costs the client its session: %s", res.body)
}

func TestHandleToken_ChainedRefreshWithColdDiscoveryCacheProceeds(t *testing.T) {
	t.Parallel()
	ctx, f := newChainedRefreshFixture(t)
	f.retainDelegation(t, ctx, "reauthentication_required")
	f.installNonProbingChainer(t, func(challenges *remotesessions.ChallengeManager) func(context.Context, string, uuid.UUID, string) (protectedresource.EndpointResource, bool, error) {
		return challenges.CachedEMAResource
	})
	requireRefreshReconnect(t, f.refresh(t, ctx))

	require.NoError(t, f.ti.cacheAdapter.Delete(ctx, f.resourceKey))
	res := f.refresh(t, ctx)
	require.Equal(t, http.StatusOK, res.code, "without cached discovery the refresh cannot name the runtime's binding, so it proceeds: %s", res.body)
}

// callEndpoint initializes the fixture's endpoint as the human with a live
// session, so the real chainer, delegation service and gate answer it.
func (f chainedRefreshFixture) callEndpoint(t *testing.T, ctx context.Context) (*httptest.ResponseRecorder, error) {
	t.Helper()
	subject := urn.NewUserSubject(f.human)
	seedUserMCPConnectGrant(t, ctx, f.ti.conn, f.org, f.human, f.serverID.String())
	token, jti, err := sessiontokens.NewSigner("test-jwt-secret").Mint(sessiontokens.MintParams{
		Subject:  subject,
		Audience: urn.NewUserSessionIssuer(f.userIssuer).String(),
		Issuer:   f.ti.serverURL.String() + "/mcp/" + f.slug,
		Lifetime: time.Hour,
	})
	require.NoError(t, err)
	persistTestUserSession(t, f.ti, f.userIssuer, subject, jti)
	project := *requireProjectAuthContext(t, ctx).ProjectID
	client := seedTypedSessionClient(t, ctx, f.ti, f.org, project, f.serverID, f.resourceClient, authz.AuthClientTypeEMA, subject)
	seedTypedSessionChoice(t, ctx, f.ti, f.org, f.userIssuer, jti, f.serverID, client)
	return servePublicHTTP(t, context.Background(), f.ti, f.slug, makeInitializeBody(), token, nil)
}

// A failing company sign-in reaches the person as plain text with no reason
// code, through the real chainer, for each state of the retained delegation.
func TestServePublic_ChainedDelegationFailureMessages(t *testing.T) {
	t.Parallel()
	const (
		retryMessage = "Company sign-in for this server is temporarily unavailable. Try again in a moment."
		adminMessage = "Company sign-in for this server isn't working. Contact your administrator."
	)
	setState := func(t *testing.T, ctx context.Context, f chainedRefreshFixture, state remotesessions_repo.SetTrustedDelegationStateFixtureParams) {
		t.Helper()
		state.OrganizationID, state.ClientID = f.org, f.idpClient
		affected, err := remotesessions_repo.New(f.ti.conn).SetTrustedDelegationStateFixture(ctx, state)
		require.NoError(t, err)
		require.EqualValues(t, 1, affected)
	}
	for _, tc := range []struct {
		name    string
		arrange func(*testing.T, context.Context, chainedRefreshFixture)
		code    oops.Code
		message string
	}{
		{
			name: "paused after the provider refused",
			arrange: func(t *testing.T, ctx context.Context, f chainedRefreshFixture) {
				t.Helper()
				setState(t, ctx, f, remotesessions_repo.SetTrustedDelegationStateFixtureParams{
					ObservationStatus: conv.ToPGText("configuration_failure"),
					RetryAfter:        conv.ToPGTimestamptz(time.Now().Add(5 * time.Minute)),
				})
			},
			code: oops.CodeForbidden, message: adminMessage,
		},
		{
			name: "erased after an invalid identity",
			arrange: func(t *testing.T, ctx context.Context, f chainedRefreshFixture) {
				t.Helper()
				setState(t, ctx, f, remotesessions_repo.SetTrustedDelegationStateFixtureParams{ObservationStatus: conv.ToPGText("configuration_failure")})
			},
			code: oops.CodeUnauthorized, message: reconnectDescription,
		},
		{
			name: "renewal in flight",
			arrange: func(t *testing.T, ctx context.Context, f chainedRefreshFixture) {
				t.Helper()
				setState(t, ctx, f, remotesessions_repo.SetTrustedDelegationStateFixtureParams{RefreshClaimID: uuid.NullUUID{UUID: uuid.New(), Valid: true}})
			},
			code: oops.CodeUnavailable, message: retryMessage,
		},
		{
			name: "claim with nothing running",
			arrange: func(t *testing.T, ctx context.Context, f chainedRefreshFixture) {
				t.Helper()
				// Resolve clears an expired assertion first, which would touch the row.
				_, err := remotesessions_repo.New(f.ti.conn).ClearExpiredTrustedDelegationAssertion(ctx, remotesessions_repo.ClearExpiredTrustedDelegationAssertionParams{OrganizationID: f.org, ClientID: f.idpClient, IssuerID: f.idpIssuer, SubjectUrn: urn.NewUserSubject(f.human).String()})
				require.NoError(t, err)
				setState(t, ctx, f, remotesessions_repo.SetTrustedDelegationStateFixtureParams{
					RefreshClaimID: uuid.NullUUID{UUID: uuid.New(), Valid: true},
					UpdatedAt:      conv.ToPGTimestamptz(time.Now().Add(-time.Hour)),
				})
			},
			code: oops.CodeUnauthorized, message: reconnectDescription,
		},
		{
			name: "registration changed",
			arrange: func(t *testing.T, ctx context.Context, f chainedRefreshFixture) {
				t.Helper()
				_, err := clientsecretstest.New(t, f.ti.conn, f.ti.enc).Set(ctx, f.ti.conn, f.idpClient, clientsecrets.OwnerOf(conv.ToPGText(f.org), uuid.NullUUID{UUID: uuid.Nil, Valid: false}), []byte("rotated-secret"), pgtype.Timestamptz{})
				require.NoError(t, err)
			},
			code: oops.CodeUnauthorized, message: reconnectDescription,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, f := newChainedRefreshFixture(t)
			f.retainDelegation(t, ctx, "durable_credential_present")
			tc.arrange(t, ctx, f)
			w, err := f.callEndpoint(t, ctx)
			require.Equal(t, tc.message, requireOopsCode(t, err, tc.code))
			if tc.code == oops.CodeUnauthorized {
				require.Contains(t, w.Header().Get("WWW-Authenticate"), `error="invalid_token"`, "the client is sent to sign in")
			} else {
				require.Empty(t, w.Header().Get("WWW-Authenticate"))
			}
		})
	}
}
