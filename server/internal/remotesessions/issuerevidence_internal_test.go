package remotesessions

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssuerPartialRefreshRejectsIncompleteEvidence(t *testing.T) {
	t.Parallel()
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-authorization-server" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"issuer": upstream.URL, "authorization_endpoint": upstream.URL + "/authorize", "token_endpoint": upstream.URL + "/new-token"}))
	}))
	t.Cleanup(upstream.Close)
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	for _, storedIssuer := range []string{upstream.URL, "https://other.example.com"} {
		t.Run(storedIssuer, func(t *testing.T) {
			t.Parallel()
			issuer := repo.RemoteSessionIssuer{Issuer: upstream.URL, Metadata: []byte(`{"issuer":"` + storedIssuer + `","token_endpoint":"https://old.example.com/token","claims_supported":["email"],"authorization_grant_profiles_supported":["urn:ietf:params:oauth:grant-profile:id-jag"]}`)}
			params, warnings, err := refreshIssuerMetadata(t.Context(), testenv.NewLogger(t), policy, nil, nil, issuer, issuerHeaders{})
			require.Error(t, err)
			message, transient := discoveryFailureMessage(err)
			require.True(t, transient)
			require.Contains(t, message, "Unexpected HTTP 503")
			require.Zero(t, params, "incomplete evidence cannot replace the stored snapshot")
			require.Empty(t, warnings)
		})
	}
}

func TestIssuerLegacyNullArraysRemainStrictOnNetwork(t *testing.T) {
	t.Parallel()
	requested, err := url.Parse("https://idp.example.com")
	require.NoError(t, err)
	raw := []byte(`{"issuer":"https://idp.example.com","authorization_endpoint":"https://idp.example.com/authorize","token_endpoint":"https://idp.example.com/token","authorization_grant_profiles_supported":null,"claims_supported":null}`)
	_, err = wellknown.DecodeIssuerDocument(raw, requested)
	require.Error(t, err)
	row := repo.RemoteSessionIssuer{Issuer: requested.String(), Metadata: raw}
	_, err = decodeStoredIssuerDocument(row)
	require.NoError(t, err)
	require.False(t, issuerProfilesNeedReprojection(row))
	row.AuthorizationGrantProfilesSupported = []string{"stale"}
	require.True(t, issuerProfilesNeedReprojection(row))
}
