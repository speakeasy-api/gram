package remotesessions_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	authrepo "github.com/speakeasy-api/gram/server/internal/auth/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	orgencryptionrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

func TestProxyRegisterMountedHandlerResolvesProjectForTunneledRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestServiceWithConfig(t, testServiceConfig{tunnelRouting: true})
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.SessionID)
	require.NotNil(t, authCtx.ProjectSlug)

	require.NoError(t, authrepo.New(ti.conn).SetUserAdminFixture(ctx, authrepo.SetUserAdminFixtureParams{
		Admin:  true,
		UserID: authCtx.UserID,
	}))
	session, err := ti.sessionManager.GetSession(ctx, *authCtx.SessionID)
	require.NoError(t, err)
	existingSession := session
	session.SupportOrganizationID = authCtx.ActiveOrganizationID
	session.SupportExpiresAt = time.Now().Add(time.Hour)
	require.NoError(t, ti.sessionManager.UpdateSession(ctx, existingSession, session))

	tunnelID := seedTunneledMcpServer(t, ctx, ti)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/register" {
			http.Error(w, "unexpected registration path", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"client_id":"registered-through-tunnel"}`))
	}))
	t.Cleanup(gateway.Close)
	require.NoError(t, ti.tunnelRoutes.Publish(ctx, tunnelID.String(), gateway.URL, time.Minute))

	tunnelIDString := tunnelID.String()
	recorder := serveProxyRegister(t, ctx, ti, remotesessions.ProxyRegisterRequest{
		RegistrationEndpoint:    "https://idp.internal/oauth/register",
		Scope:                   nil,
		TokenEndpointAuthMethod: nil,
		TunneledMcpServerID:     &tunnelIDString,
	})

	require.Equal(t, http.StatusOK, recorder.Code, "body=%s", recorder.Body.String())
	var response remotesessions.ProxyRegisterResponse
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&response))
	require.Equal(t, "registered-through-tunnel", response.ClientID)
}

func TestProxyRegisterMountedHandlerRequiresPlatformAdminForTunnel(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	tunnelID := seedTunneledMcpServer(t, ctx, ti)
	tunnelIDString := tunnelID.String()

	upstreamCalled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		upstreamCalled = true
	}))
	t.Cleanup(upstream.Close)

	recorder := serveProxyRegister(t, ctx, ti, remotesessions.ProxyRegisterRequest{
		RegistrationEndpoint:    upstream.URL,
		Scope:                   nil,
		TokenEndpointAuthMethod: nil,
		TunneledMcpServerID:     &tunnelIDString,
	})
	require.Equal(t, http.StatusForbidden, recorder.Code, "body=%s", recorder.Body.String())
	require.False(t, upstreamCalled)
}

// newTestServiceWithUnusableSecretStorage returns a service whose
// organization's client secrets are past platform_key in a process without
// organization encryption, so no client secret can be stored.
func newTestServiceWithUnusableSecretStorage(t *testing.T) (context.Context, *testInstance) {
	t.Helper()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, err := orgencryptionrepo.New(ti.conn).CreateEncryptionTransition(ctx, orgencryptionrepo.CreateEncryptionTransitionParams{
		OrganizationID:          authCtx.ActiveOrganizationID,
		UseCase:                 string(orgencryption.UseCaseOAuthClientSecrets),
		State:                   string(orgencryption.TransitionStateDualWrite),
		PlatformCopiesClearedAt: pgtype.Timestamptz{},
	})
	require.NoError(t, err)

	return ctx, ti
}

func TestProxyRegisterMountedHandlerChecksSecretStorageBeforeRegistering(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestServiceWithUnusableSecretStorage(t)

	upstreamCalled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		upstreamCalled = true
	}))
	t.Cleanup(upstream.Close)

	recorder := serveProxyRegister(t, ctx, ti, remotesessions.ProxyRegisterRequest{
		RegistrationEndpoint:    upstream.URL,
		Scope:                   nil,
		TokenEndpointAuthMethod: nil,
		TunneledMcpServerID:     nil,
	})
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code, "body=%s", recorder.Body.String())
	require.False(t, upstreamCalled, "nothing is registered when the returned secret could not be stored")
}

func TestProxyRegisterMountedHandlerRegistersAPublicClientWithoutSecretStorage(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestServiceWithUnusableSecretStorage(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"client_id":"public-client","token_endpoint_auth_method":"none"}`))
	}))
	t.Cleanup(upstream.Close)

	recorder := serveProxyRegister(t, ctx, ti, remotesessions.ProxyRegisterRequest{
		RegistrationEndpoint:    upstream.URL,
		Scope:                   nil,
		TokenEndpointAuthMethod: new(oauthwire.AuthMethodNone),
		TunneledMcpServerID:     nil,
	})
	require.Equal(t, http.StatusOK, recorder.Code, "body=%s", recorder.Body.String())
	var response remotesessions.ProxyRegisterResponse
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&response))
	require.Equal(t, "public-client", response.ClientID)
}

func TestProxyRegisterMountedHandlerRejectsAnInvalidEndpointBeforeCheckingSecretStorage(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestServiceWithUnusableSecretStorage(t)

	recorder := serveProxyRegister(t, ctx, ti, remotesessions.ProxyRegisterRequest{
		RegistrationEndpoint:    "http://idp.example.com/register",
		Scope:                   nil,
		TokenEndpointAuthMethod: nil,
		TunneledMcpServerID:     nil,
	})
	require.Equal(t, http.StatusBadRequest, recorder.Code, "body=%s", recorder.Body.String())
}

func serveProxyRegister(t *testing.T, ctx context.Context, ti *testInstance, payload remotesessions.ProxyRegisterRequest) *httptest.ResponseRecorder {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.SessionID)
	require.NotNil(t, authCtx.ProjectSlug)
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/oauth/proxy-register", bytes.NewReader(body))
	req.Header.Set(constants.SessionHeader, *authCtx.SessionID)
	req.Header.Set(constants.ProjectHeader, *authCtx.ProjectSlug)

	mux := goahttp.NewMuxer()
	remotesessions.Attach(mux, ti.service)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)
	return recorder
}
