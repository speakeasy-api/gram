package remotesessions

import (
	"bytes"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestRegistrationWithStaticHeadersKeepsTheProvidersMessage(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "stored", r.Header.Get("X-Test"))
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":"invalid_client_metadata","error_description":"service token expired"}`)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{}, guardian.WithTLSRootCAs(roots))
	require.NoError(t, err)
	headers, err := newIssuerHeaders(server.URL, map[string]string{"X-Test": "stored"})
	require.NoError(t, err)
	origin, err := url.Parse(preparationDCRTestOrigin)
	require.NoError(t, err)
	_, err = registerDynamicClient(t.Context(), policy, nil, origin, ProxyRegisterRequest{RegistrationEndpoint: server.URL}, &captureRegistrationFailures{}, headers)
	var rejected *DynamicClientRegistrationError
	require.ErrorAs(t, err, &rejected)
	require.Contains(t, rejected.ProviderMessage, "service token expired")

	s := newPreparationDCRTestService(t, policy)
	var logs bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))
	_, state := s.submitPreparationDCRWithTunnel(t.Context(), PreparationInput{Scopes: []string{"read"}}, server.URL, "client_secret_basic", preparationDCRInteractiveGrants, nil, uuid.NullUUID{}, headers)
	require.Equal(t, PreparationStateProviderRejection, state)
	require.Contains(t, logs.String(), "registration rejected")
	require.Contains(t, logs.String(), "service token expired")
}
