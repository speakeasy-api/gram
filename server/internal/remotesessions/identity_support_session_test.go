package remotesessions_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	authrepo "github.com/speakeasy-api/gram/server/internal/auth/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

// countingRegistrationServer returns an upstream registration endpoint that
// counts the requests it receives.
func countingRegistrationServer(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"client_id":"registered-client","client_secret":"registered-secret"}`))
	}))
	t.Cleanup(server.Close)
	return server.URL, &requests
}

func TestCommitServerIdentityConfiguration_RefusesImpersonatedSessions(t *testing.T) {
	t.Parallel()

	sessions := map[string]func(t *testing.T, ctx context.Context) context.Context{
		"support session": func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			return supportSessionContext(t, ctx, "")
		},
		"legacy impersonated session": func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			return contextvalues.WithValidatedGramSession(ctx, authCtx, true)
		},
	}
	for name, impersonate := range sessions {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			targetID, _ := createServerIdentityTarget(t, ctx, ti, "impersonated-identity-target")
			registrationURL, requests := countingRegistrationServer(t)
			providerID := createServerIdentityProvider(t, ctx, ti, "impersonated-identity-provider", registrationURL, false, []string{"client_secret_post"})
			payload := autoServerIdentityPayload(targetID, providerID)
			payload.ClientConfiguration.TokenEndpointAuthMethod = new("client_secret_post")

			before := remoteSessionTablesSnapshot(t, ctx, ti)
			_, err := ti.service.CommitServerIdentityConfiguration(impersonate(t, ctx), payload)
			requireOopsCode(t, err, oops.CodeForbidden)
			require.ErrorContains(t, err, "while impersonating")

			require.Equal(t, before, remoteSessionTablesSnapshot(t, ctx, ti))
			require.Zero(t, requests.Load(), "a refused configuration registers nothing upstream")
			target, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{
				ID:        targetID,
				ProjectID: projectIDFromContext(t, ctx),
			})
			require.NoError(t, err)
			require.False(t, target.RemoteSessionIssuerID.Valid, "a refused configuration binds nothing")
		})
	}
}

func TestProxyRegisterMountedHandler_RefusesImpersonatedSessions(t *testing.T) {
	t.Parallel()

	for name, supportSession := range map[string]bool{
		"support session":             true,
		"legacy impersonated session": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			require.NotNil(t, authCtx.SessionID)

			session, err := ti.sessionManager.GetSession(ctx, *authCtx.SessionID)
			require.NoError(t, err)
			existing := session
			if supportSession {
				session.SupportOrganizationID = authCtx.ActiveOrganizationID
				session.SupportExpiresAt = time.Now().Add(time.Hour)
			} else {
				session.ImpersonatorEmail = "staff@example.com"
			}
			require.NoError(t, ti.sessionManager.UpdateSession(ctx, existing, session))
			if supportSession {
				require.NoError(t, authrepo.New(ti.conn).SetUserAdminFixture(ctx, authrepo.SetUserAdminFixtureParams{
					Admin:  true,
					UserID: authCtx.UserID,
				}))
			}

			registrationURL, requests := countingRegistrationServer(t)
			recorder := serveProxyRegister(t, ctx, ti, remotesessions.ProxyRegisterRequest{
				RegistrationEndpoint:    registrationURL,
				Scope:                   nil,
				TokenEndpointAuthMethod: nil,
				TunneledMcpServerID:     nil,
			})
			require.Equal(t, http.StatusForbidden, recorder.Code, "body=%s", recorder.Body.String())
			require.Contains(t, recorder.Body.String(), "while impersonating")
			require.NotContains(t, recorder.Body.String(), "registered-secret")
			require.Zero(t, requests.Load(), "a refused registration makes no upstream call")
		})
	}
}
