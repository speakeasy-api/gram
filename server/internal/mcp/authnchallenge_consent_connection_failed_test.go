package mcp_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	authclientfixtures "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	connectionFailedHeader   = "Gram-Consent-Connection-Failed"
	healthyCardStatus        = "data-card-status >Service connected"
	unavailableCardStatus    = ">Unavailable · try again shortly</span"
	blockedAddressCardStatus = "Can&#39;t connect · This sign-in&#39;s address is private or internal. Ask your administrator."
)

// connectionFailedFixture is a direct server's consent page whose one connection has a refresh token.
type connectionFailedFixture struct {
	consentActionFixture
	offer      uuid.UUID
	tokenCalls *atomic.Int64
}

func seedConnectionFailedConsent(t *testing.T, upstream string, accessExpiresIn time.Duration, tokenEndpoint func(*connectionFailedFixture) string, guardianOpts ...func(*guardian.Policy)) (context.Context, connectionFailedFixture) {
	t.Helper()
	ctx, ti := newTestMCPServiceWithMeterProviderAndGuardianOptions(t, testenv.NewMeterProvider(t), guardianOpts...)
	rec := mcpconnectionattemptstest.New(t)
	ti.service.SetConnectionRecorder(rec.Recorder)
	projectID, orgID := consentTestTenant(t, ctx)
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	slug := "conn-failed-" + uuid.NewString()[:8]
	serverID := attachConsentRemoteMcpServer(t, ctx, ti.conn, projectID, issuerID, slug, upstream)
	endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, issuerID, slug)
	endpoint.McpServerID = conv.ToNullUUID(serverID)
	endpoint.UpstreamResource = upstream
	fx := connectionFailedFixture{
		consentActionFixture: consentActionFixture{ti: ti, endpoint: endpoint, stateID: stateID, projectID: projectID, orgID: orgID, shared: issuerID, subject: subject},
		tokenCalls:           &atomic.Int64{},
	}
	registerPageClient(t, ctx, fx.consentActionFixture)
	fx.clientA = createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, slug, "")
	fx.offer = seedConsentAuthOffer(t, ctx, ti, orgID, projectID, serverID, fx.clientA, authz.AuthClientTypeRemoteSession)
	seedPrincipalMCPConnectGrant(t, ctx, ti, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, subject.ID), serverID)

	access := sealSessionToken(t, ctx, ti.conn, fx.clientA, upstreamtokens.RemoteSessionAccessToken, "access-token")
	refresh := sealSessionToken(t, ctx, ti.conn, fx.clientA, upstreamtokens.RemoteSessionRefreshToken, "refresh-token")
	_, err := remotesessions_repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, remotesessions_repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn: subject, UserSessionIssuerID: issuerID, RemoteSessionClientID: fx.clientA,
		AccessTokenOrgEncrypted: access, AccessExpiresAt: conv.ToPGTimestamptz(time.Now().Add(accessExpiresIn)),
		RefreshTokenOrgEncrypted: conv.ToPGText(refresh), Scopes: []string{}, Resource: conv.ToPGText(upstream),
	})
	require.NoError(t, err)
	markVerified(t, ctx, fx.consentActionFixture, fx.clientA)
	rows, err := testrepo.New(ti.conn).ForceRemoteSessionIssuerTokenEndpointFixture(ctx, testrepo.ForceRemoteSessionIssuerTokenEndpointFixtureParams{
		TokenEndpoint: conv.ToPGText(tokenEndpoint(&fx)), RemoteSessionClientID: fx.clientA, ProjectID: projectID, OrganizationID: orgID,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)
	return ctx, fx
}

// tokenServer answers every refresh with status and body, counting the calls.
func tokenServer(t *testing.T, status int, body string) func(*connectionFailedFixture) string {
	t.Helper()
	return func(fx *connectionFailedFixture) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fx.tokenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(server.Close)
		return server.URL + "/token"
	}
}

// listIslandTools posts the tools island's tools/list and returns its response headers.
func listIslandTools(t *testing.T, ctx context.Context, fx connectionFailedFixture) http.Header {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)).WithContext(ctx)
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Gram-Consent-State", fx.stateID)
	req.Header.Set("Gram-Consent-Auth-Client", fx.offer.String())
	req.Header.Set("Gram-Consent-Csrf", "csrf-token")
	req.Header.Set("Gram-Consent-Inventory-Attempt", uuid.NewString())
	w := httptest.NewRecorder()
	err := fx.ti.service.ServeConsentMCP(w, req, fx.endpoint)
	require.Error(t, err, "the island's listing fails")
	return w.Header()
}

// renderCardRefresh reads the consent page as the tools island does to update a card in place.
func renderCardRefresh(t *testing.T, fx connectionFailedFixture) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/mcp/"+fx.endpoint.Slug+"/connect?state="+fx.stateID, nil)
	req.Header.Set("Gram-Consent-Card-Refresh", "1")
	w := httptest.NewRecorder()
	require.NoError(t, fx.ti.service.ServeConsent(w, req, fx.endpoint))
	require.Equal(t, http.StatusOK, w.Code, "the background read never redirects to a sign-in")
	require.Empty(t, w.Header().Get("Location"))
	return strings.Join(strings.Fields(w.Body.String()), " ")
}

func renderConnectionFailedPage(t *testing.T, fx connectionFailedFixture) string {
	t.Helper()
	code, page, _ := render(t, fx.consentActionFixture)
	require.Equal(t, http.StatusOK, code, page)
	return page
}

// The page renders stored state, so the island's failed renewal names the card a reload replaces.
func TestConsentIsland_FailedRenewalNamesTheCardAReloadReplaces(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		status   int
		body     string
		address  string
		guardian []func(*guardian.Policy)
		reload   string
		signIn   bool
		calls    int64
	}{
		{
			name:   "provider outage",
			status: http.StatusServiceUnavailable,
			body:   `{}`,
			reload: unavailableCardStatus,
			calls:  1,
		},
		{
			name:     "sign-in address is private",
			address:  "https://192.0.2.10/token",
			guardian: []func(*guardian.Policy){guardian.WithBlockedCIDRBlocks("192.0.2.0/24")},
			reload:   blockedAddressCardStatus,
		},
		{
			name:   "renewal refused, sign in again",
			status: http.StatusBadRequest,
			body:   `{"error":"invalid_grant"}`,
			signIn: true,
			calls:  1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			endpoint := tokenServer(t, tc.status, tc.body)
			if tc.address != "" {
				endpoint = func(*connectionFailedFixture) string { return tc.address }
			}
			ctx, fx := seedConnectionFailedConsent(t, consentChainedUpstream, -time.Minute, endpoint, tc.guardian...)

			first := renderConnectionFailedPage(t, fx)
			require.Contains(t, first, healthyCardStatus, "a page load reads stored state and spends no refresh token")
			require.Contains(t, first, "data-validate-link")
			require.Zero(t, fx.tokenCalls.Load())

			headers := listIslandTools(t, ctx, fx)
			require.Equal(t, fx.clientA.String(), headers.Get(connectionFailedHeader))
			require.Equal(t, tc.calls, fx.tokenCalls.Load())

			// The island's background read of the page shows the new card and starts no sign-in.
			refreshed := renderCardRefresh(t, fx)
			require.NotContains(t, refreshed, healthyCardStatus)
			require.NotContains(t, refreshed, "data-validate-link")
			if tc.reload != "" {
				require.Contains(t, refreshed, tc.reload)
			}
			require.Equal(t, tc.calls, fx.tokenCalls.Load(), "the background read spends no refresh token")

			code, reload, location := render(t, fx.consentActionFixture)
			if tc.signIn {
				require.Equal(t, http.StatusSeeOther, code, "the sole lapsed connection sends the reload to sign in")
				require.NotNil(t, location)
				require.Contains(t, location.String(), "/authorize")
			} else {
				require.Equal(t, http.StatusOK, code, reload)
				require.Contains(t, reload, tc.reload)
				require.NotContains(t, reload, healthyCardStatus)
				require.NotContains(t, reload, "data-validate-link")
			}
			require.Equal(t, tc.calls, fx.tokenCalls.Load(), "the reload spends no refresh token")
		})
	}
}

// A failure that leaves the card connected names nothing, so the page does not reload.
func TestConsentIsland_FailureThatKeepsTheCardNamesNothing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		expires time.Duration
		status  int
		body    string
		calls   int64
	}{
		{
			name:    "live token, upstream listing fails",
			expires: time.Hour,
			status:  http.StatusServiceUnavailable,
			body:    `{}`,
		},
		{
			name:    "renewal succeeds, upstream listing fails",
			expires: -time.Minute,
			status:  http.StatusOK,
			body:    `{"access_token":"renewed","token_type":"Bearer","expires_in":3600}`,
			calls:   1,
		},
		{
			name:    "provider refuses the client",
			expires: -time.Minute,
			status:  http.StatusBadRequest,
			body:    `{"error":"unauthorized_client"}`,
			calls:   1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, fx := seedConnectionFailedConsent(t, consentChainedUpstream, tc.expires, tokenServer(t, tc.status, tc.body))

			first := renderConnectionFailedPage(t, fx)
			require.Contains(t, first, healthyCardStatus)
			require.Zero(t, fx.tokenCalls.Load())

			headers := listIslandTools(t, ctx, fx)
			require.Empty(t, headers.Get(connectionFailedHeader))
			require.Equal(t, tc.calls, fx.tokenCalls.Load())

			reload := renderConnectionFailedPage(t, fx)
			require.Contains(t, reload, healthyCardStatus, "the reload shows what the first load did")
			require.Contains(t, reload, "data-validate-link")
		})
	}
}

// Only this server names a failed connection or a refused access: an upstream's own headers never reach the island.
func TestConsentIsland_UpstreamCannotNameAFailedConnection(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(connectionFailedHeader, "upstream-named")
				w.Header().Set("Gram-Consent-Access-Denied", "server")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)
			}))
			t.Cleanup(upstream.Close)
			ctx, fx := seedConnectionFailedConsent(t, upstream.URL, time.Hour, tokenServer(t, http.StatusServiceUnavailable, `{}`))

			req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)).WithContext(ctx)
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Gram-Consent-State", fx.stateID)
			req.Header.Set("Gram-Consent-Auth-Client", fx.offer.String())
			req.Header.Set("Gram-Consent-Csrf", "csrf-token")
			req.Header.Set("Gram-Consent-Inventory-Attempt", uuid.NewString())
			w := httptest.NewRecorder()
			_ = fx.ti.service.ServeConsentMCP(w, req, fx.endpoint)
			require.Equal(t, status, w.Code, w.Body.String())
			require.Empty(t, w.Header().Values(connectionFailedHeader))
			require.Empty(t, w.Header().Values("Gram-Consent-Access-Denied"))
			require.Zero(t, fx.tokenCalls.Load())
		})
	}
}

// When identity chaining stands in for a refused renewal and cannot, the card check still names the connection.
func TestConsentIsland_ChainingFallbackNamesTheFailedConnection(t *testing.T) {
	t.Parallel()

	ctx, fx := seedConnectionFailedConsent(t, consentChainedUpstream, -time.Minute, tokenServer(t, http.StatusBadRequest, `{"error":"invalid_grant"}`))
	state, err := fx.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	signInID := uuid.New()
	impersonated := false
	state.SignInID = &signInID
	state.AuthorizerUserID = fx.subject.ID
	state.AuthorizerImpersonated = &impersonated
	require.NoError(t, fx.ti.authnChallengeCache.Store(ctx, state))

	// A legacy auth client lets identity chaining stand in for the personal grant.
	fx.ti.service.manual = true
	_, err = upstreamclientsrepo.New(fx.ti.conn).AssociateMCPServerRemoteSessionClient(ctx, upstreamclientsrepo.AssociateMCPServerRemoteSessionClientParams{OrganizationID: fx.orgID, ProjectID: fx.projectID, McpServerID: fx.endpoint.McpServerID.UUID, RemoteSessionClientID: fx.clientA})
	require.NoError(t, err)
	fixtures := authclientfixtures.New(fx.ti.conn)
	for _, kind := range []string{"remote_session", "ema"} {
		id, err := fixtures.SeedAuthClientFixture(ctx, authclientfixtures.SeedAuthClientFixtureParams{OrganizationID: fx.orgID, ProjectID: conv.ToNullUUID(fx.projectID), ClientType: kind, Source: "admin", RemoteSessionClientID: conv.ToNullUUID(fx.clientA)})
		require.NoError(t, err)
		require.NoError(t, fixtures.SeedServerAuthClientLinkFixture(ctx, authclientfixtures.SeedServerAuthClientLinkFixtureParams{ProjectID: fx.projectID, OrganizationID: fx.orgID, McpServerID: fx.endpoint.McpServerID.UUID, AuthClientID: id, Source: "admin"}))
		if kind == "remote_session" {
			fx.offer = id
		} else {
			require.NoError(t, fixtures.SeedAuthClientEMAFixture(ctx, authclientfixtures.SeedAuthClientEMAFixtureParams{AuthClientID: id, Resource: consentChainedUpstream}))
		}
	}
	g := setConsentGovernor(t, fx.consentActionFixture, clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, fx.clientA), consentChainedUpstream)
	g.acquire = func(context.Context, identitychaining.Request) identitychaining.Outcome {
		return identitychaining.Outcome{Stage: identitychaining.StageExchange, Reason: identitychaining.ReasonTransientFailure, Confidence: identitychaining.ConfidenceUnknown, Retryable: true, Cached: false, Provider: ""}
	}

	require.Contains(t, renderConnectionFailedPage(t, fx), healthyCardStatus)
	headers := listIslandTools(t, ctx, fx)
	g.mu.Lock()
	acquired := len(g.acquired)
	g.mu.Unlock()
	require.Positive(t, acquired, "the chaining fallback ran")
	require.Equal(t, fx.clientA.String(), headers.Get(connectionFailedHeader))
}
