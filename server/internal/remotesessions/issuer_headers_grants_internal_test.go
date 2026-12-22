package remotesessions

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestStaticIssuerHeadersDirectPosts(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "issuer-value", r.Header.Get("X-Access-Key"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/token" {
			id, secret, ok := r.BasicAuth()
			assert.True(t, ok)
			assert.Equal(t, "oauth-client", id)
			assert.Equal(t, "oauth-secret", secret)
			_, _ = w.Write([]byte(`{"access_token":"refreshed","token_type":"Bearer"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"client_id":"new-client","client_secret":"secret","grant_types":["urn:ietf:params:oauth:grant-type:jwt-bearer"]}`))
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, guardian.WithTLSRootCAs(roots))
	require.NoError(t, err)
	headers, err := newIssuerHeaders(server.URL, map[string]string{"X-Access-Key": "issuer-value"})
	require.NoError(t, err)
	callback, err := url.Parse("https://app.example.com")
	require.NoError(t, err)
	registered, err := registerDynamicClient(t.Context(), policy, nil, callback, ProxyRegisterRequest{RegistrationEndpoint: server.URL + "/register"}, nil, headers)
	require.NoError(t, err)
	require.Equal(t, "new-client", registered.ClientID)
	_, state := newPreparationDCRTestService(t, policy).submitPreparationDCRWithTunnel(t.Context(), PreparationInput{}, server.URL+"/register", "client_secret_basic", preparationDCRInteractiveGrants, nil, uuid.NullUUID{}, headers)
	require.Equal(t, "ready", state)
	s := &RefreshService{policy: policy}
	client := repo.GetRemoteSessionClientWithIssuerByIDRow{TokenEndpoint: conv.ToPGText(server.URL + "/token")}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"test-refresh"}}
	auth := TokenEndpointClientAuth{Method: TokenEndpointAuthMethodBasic, ClientID: "oauth-client", ClientSecret: "oauth-secret"}
	_, err = s.postRefreshGrant(t.Context(), client, form, auth, headers)
	require.NoError(t, err)
}
