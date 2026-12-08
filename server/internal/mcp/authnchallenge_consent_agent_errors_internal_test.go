package mcp

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
)

func TestConsentHumanDenialAndDependencyFailureRemainDistinct(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgres://localhost/unused")
	require.NoError(t, err)
	pool.Close()
	service := &Service{
		aiCatalog: aivendorstest.NewStore(),
		db:        pool, logger: testenv.NewLogger(t)}
	endpoint := &ResolvedMcpEndpoint{OrganizationID: "organization", ProjectID: uuid.New(), UserSessionIssuerID: uuid.New(), ToolsetID: uuid.NullUUID{UUID: uuid.New(), Valid: true}}
	target, ok := agentAuthorizationTarget(endpoint)
	require.True(t, ok)
	subject := urn.NewUserSubject("human")
	state := AuthnChallengeState{Subject: &subject, AuthorizerUserID: subject.ID, AuthorizerImpersonated: new(bool), AgentAuthorizationTarget: target}
	_, err = service.loadConsentHuman(t.Context(), state, *target)
	require.Error(t, err)
	require.NotErrorIs(t, err, errConsentAgentDenied)
	require.Equal(t, oops.CodeUnavailable, consentAgentAuthorizationError(err, "consent authorizer is not eligible").Code)
	// The attachment route must preserve that classification, rather than
	// showing the unavailable-identity UI reserved for positive denials.
	err = service.serveConsentAgentConnections(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), endpoint, state)
	var failure *oops.ShareableError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, oops.CodeUnavailable, failure.Code)
	state.AuthorizerImpersonated = nil
	_, err = service.loadConsentHuman(t.Context(), state, *target)
	require.ErrorIs(t, err, errConsentAgentDenied)
	// Classification survives wrapping through authorizeConsentAgent callers.
	require.Equal(t, oops.CodeForbidden, consentAgentAuthorizationError(fmt.Errorf("authorize: %w", err), "selected agent is not eligible").Code)
}

func TestConsumedConsentAgentFailureRequiresRestartWithoutRestoringChallenge(t *testing.T) {
	t.Parallel()
	service := browserTestService(t)
	pool, err := pgxpool.New(t.Context(), "postgres://localhost/unused")
	require.NoError(t, err)
	pool.Close()
	service.db = pool
	endpoint := &ResolvedMcpEndpoint{OrganizationID: "organization", ProjectID: uuid.New(), UserSessionIssuerID: uuid.New(), ToolsetID: uuid.NullUUID{UUID: uuid.New(), Valid: true}}
	target, ok := agentAuthorizationTarget(endpoint)
	require.True(t, ok)
	subject := urn.NewUserSubject("human")
	state := AuthnChallengeState{ID: uuid.NewString(), Subject: &subject, AuthorizerUserID: subject.ID, AuthorizerImpersonated: new(bool), AgentAuthorizationTarget: target}
	require.NoError(t, service.authnChallengeCache.Store(t.Context(), state))
	state, err = service.authnChallengeCache.GetAndDelete(t.Context(), state.CacheKey())
	require.NoError(t, err)
	// Exercise the final authorization/error seam after the same atomic consume
	// used by approval; no cache restoration occurs when its database fails.
	_, err = service.authorizeConsentAgent(t.Context(), state, endpoint, uuid.NewString())
	require.Error(t, err)
	failure := consumedConsentAgentAuthorizationError(err)
	require.Equal(t, http.StatusServiceUnavailable, failure.HTTPStatus(t.Context()))
	require.EqualError(t, failure, "Agent authorization could not be completed. Restart authorization from your client.")
	_, err = service.authnChallengeCache.Get(t.Context(), state.CacheKey())
	require.ErrorContains(t, err, "no cache entry for key")
	denied := consumedConsentAgentAuthorizationError(fmt.Errorf("authorize: %w", errConsentAgentDenied))
	require.Equal(t, http.StatusForbidden, denied.HTTPStatus(t.Context()))
	require.EqualError(t, denied, "selected agent is not eligible")
}

// A refused agent or code reconnect says the connection isn't allowed without blaming the client; a dependency failure stays an outage.
func TestAccessRefusalPage(t *testing.T) {
	t.Parallel()
	denied := fmt.Errorf("authorize: %w", errConsentAgentDenied)
	unavailable := errors.New("load selected agent: connection refused")
	gone := oops.E(oops.CodeForbidden, nil, "The requested server is no longer available. Request a new connection link.")
	for _, tc := range []struct {
		name   string
		err    error
		status int
		want   string
	}{
		{"agent denied before approval", accessRefusal(denied, consentAgentAuthorizationError(denied, "selected agent is not eligible")), http.StatusForbidden, "because this connection isn't allowed. "},
		{"agent denied at final approval", accessRefusal(denied, consumedConsentAgentAuthorizationError(denied)), http.StatusForbidden, "because this connection isn't allowed. "},
		{"code reconnect server gone", accessRefusal(gone, gone), http.StatusForbidden, "because this connection isn't allowed. "},
		{"agent dependency failure", accessRefusal(unavailable, consumedConsentAgentAuthorizationError(unavailable)), http.StatusServiceUnavailable, "Try connecting again shortly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			page := httptest.NewRecorder()
			oops.BrowserErrHandle(testenv.NewLogger(t), func(http.ResponseWriter, *http.Request) error { return tc.err }).ServeHTTP(page, httptest.NewRequest(http.MethodPost, "/connect", nil))
			text := html.UnescapeString(strings.Join(strings.Fields(page.Body.String()), " "))
			require.Equal(t, tc.status, page.Code)
			require.Contains(t, text, tc.want)
			require.NotContains(t, text, "Try connecting again from")
			require.NotContains(t, text, "Your MCP client isn't allowed")
		})
	}
}
