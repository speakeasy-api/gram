package remotesessions

import (
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

func TestFederatedIssuerHeadersAndColdKeySet(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	require.NotNil(t, DelegationTestDatabase)
	db, err := DelegationTestDatabase(t, "federated_headers")
	require.NoError(t, err)
	key := newIssuerSigningKey(t, sharedKeyID)
	var fetches atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "stored", r.Header.Get("X-Access-Key"))
		if r.URL.Path == "/token" {
			_, secret, ok := r.BasicAuth()
			assert.True(t, ok)
			assert.Equal(t, "oauth-secret", secret)
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
			return
		}
		assert.Equal(t, "/jwks", r.URL.Path)
		fetches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", sharedKeySetMaxAge)
		_, _ = w.Write(key.document)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, guardian.WithTLSRootCAs(roots))
	require.NoError(t, err)
	p := federatedFixture(t)
	p.issuer.Issuer = server.URL
	p.metadata.TokenEndpoint = server.URL + "/token"
	fixtures := testrepo.New(db)
	require.NoError(t, fixtures.SeedDelegationLoaderOrganizationFixture(ctx, testrepo.SeedDelegationLoaderOrganizationFixtureParams{
		OrganizationID: p.organizationID, Name: "Federation", Slug: "federation",
	}))
	require.NoError(t, fixtures.SeedDelegationLoaderIssuerFixture(ctx, testrepo.SeedDelegationLoaderIssuerFixtureParams{
		ID: p.issuer.ID, OrganizationID: conv.ToPGText(p.organizationID), Slug: "issuer", Issuer: server.URL,
		AuthorizationEndpoint: conv.ToPGText(server.URL + "/authorize"),
		TokenEndpoint:         conv.ToPGText(p.metadata.TokenEndpoint),
		JwksUri:               conv.ToPGText(server.URL + "/jwks"),
	}))
	enc := testenv.NewEncryptionClient(t)
	secrets := clientsecretstest.New(t, db, enc)
	sealed, err := secrets.SealIssuerHeader(ctx, db, p.organizationID, []byte("stored"))
	require.NoError(t, err)
	require.NoError(t, repo.New(db).InsertIssuerHeader(ctx, repo.InsertIssuerHeaderParams{
		RemoteSessionIssuerID: p.issuer.ID, IssuerUrl: server.URL, Name: "X-Access-Key", ValueOrgEncrypted: sealed,
	}))
	p.client.ClientSecretEncrypted.String, err = enc.Encrypt([]byte("oauth-secret"))
	require.NoError(t, err)
	manager := &ChallengeManager{db: db, enc: enc, policy: policy, secrets: secrets}
	for _, grant := range []string{"authorization_code", "refresh_token"} {
		doer, auth, err := manager.federatedTokenClient(ctx, p)
		require.NoError(t, err)
		req, err := NewTokenEndpointRequest(ctx, p.metadata.TokenEndpoint, url.Values{"grant_type": {grant}}, auth)
		require.NoError(t, err)
		resp, err := doer.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	}
	tokenTransport, _, err := manager.federatedTokenClient(ctx, p)
	require.NoError(t, err)
	transport := manager.federatedKeyTransport(p, tokenTransport)
	keys, _ := newIssuerKeyResolver(t, ratelimit.PerMinute(10))
	source := issuerKeySet{issuerID: p.issuer.ID, jwksURI: server.URL + "/jwks", transport: transport}
	raw := key.sign(t, sharedKeyID)
	endpoint := &IdentityProviderEndpoint{TokenEndpoint: &TokenEndpoint{doer: tokenTransport}, keys: keys, keySet: source}
	var claims jwt.Claims
	for range 2 {
		_, err = endpoint.VerifyAssertion(ctx, raw, &claims)
		require.NoError(t, err)
	}
	require.Equal(t, int64(1), fetches.Load())
}

func TestRefreshIssuerHeadersRefusesOffOriginKeySet(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
	}))
	defer other.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "stored", r.Header.Get("X-Access-Key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issuer":"https://%[1]s","authorization_endpoint":"https://%[1]s/authorize","token_endpoint":"https://%[1]s/token","response_types_supported":["code"],"jwks_uri":"%[2]s/jwks"}`, r.Host, other.URL)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	roots.AddCert(other.Certificate())
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, guardian.WithTLSRootCAs(roots))
	require.NoError(t, err)
	headers, err := newIssuerHeaders(server.URL, map[string]string{"X-Access-Key": "stored"})
	require.NoError(t, err)
	logger := testenv.NewLogger(t)
	resolver := jwks.NewResolver(policy, testenv.NewMeterProvider(t), logger)
	_, _, err = refreshIssuerMetadata(t.Context(), logger, policy, resolver, nil, repo.RemoteSessionIssuer{Issuer: server.URL}, headers)
	require.ErrorAs(t, err, new(*wellknown.UntrustedIssuerDocumentError))
	require.Zero(t, requests.Load(), "the document is refused before its key set is fetched")
}
