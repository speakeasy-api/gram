package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/stretchr/testify/require"
)

type managedRestartIdentity struct {
	IdentityResolver
	params identity.AuthorizationURLParams
}

func (i *managedRestartIdentity) BuildAuthorizationURL(_ context.Context, params identity.AuthorizationURLParams) (*url.URL, error) {
	i.params = params
	return &url.URL{Scheme: "https", Host: "idp.example", Path: "/authorize", RawQuery: url.Values{"state": {params.State}}.Encode()}, nil
}

type managedRestartRevoker struct {
	sessionID string
}

func (m *managedRestartRevoker) RevokeSession(_ context.Context, sessionID string) error {
	m.sessionID = sessionID
	return nil
}

func TestThirdPartyManagedRestartRenewsBrowserWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		method        string
		consentOrigin string
		restartOrigin string
		authHost      bool
	}{
		{name: "account switch", method: http.MethodPost, consentOrigin: "https://custom.example", restartOrigin: "https://custom.example", authHost: false},
		{name: "revoked on consent host", method: http.MethodGet, consentOrigin: "https://gram.example", restartOrigin: "https://gram.example", authHost: false},
		{name: "revoked on callback host", method: http.MethodGet, consentOrigin: "https://custom.example", restartOrigin: "https://gram.example", authHost: false},
		{name: "revoked with dedicated authentication host", method: http.MethodGet, consentOrigin: "https://auth.example", restartOrigin: "https://gram.example", authHost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := browserTestService(t)
			idp := &managedRestartIdentity{IdentityResolver: nil, params: identity.AuthorizationURLParams{}}
			revoker := &managedRestartRevoker{sessionID: ""}
			s.identityResolver, s.idpSessions = idp, revoker
			endpoint := &ResolvedMcpEndpoint{RouteBase: mcproute.MCP, Slug: "test"}
			state := browserTestState()
			state.Endpoint.BaseURL = tc.consentOrigin
			state.Subject = nil
			if tc.authHost {
				s.authenticationHostBaseURL = tc.consentOrigin
				endpoint.useAuthenticationHost = true
				state.Endpoint.BaseURL = s.serverURL.String()
			}
			state.CreatedAt = time.Now().Add(-5 * time.Minute).UTC()
			state.FreshLoginForced = tc.method == http.MethodGet
			previous, err := bindConsentBrowser(&state, tc.consentOrigin, state.CreatedAt)
			require.NoError(t, err)

			request := func(method, target, base string, cookie *http.Cookie) *http.Request {
				r := httptest.NewRequest(method, target, nil)
				if cookie != nil {
					r.AddCookie(cookie)
				}
				ctx := t.Context()
				if tc.authHost && base == tc.consentOrigin {
					ctx = context.WithValue(ctx, authenticationHostContextKey{}, base)
					base = s.serverURL.String()
				}
				return r.WithContext(requestorigin.WithContext(ctx, requestorigin.Origin{Surface: requestorigin.SurfacePlatform, BaseURL: base}))
			}
			restart := signInRestart{WorkOSSessionID: "old-session", Stage: mcpmetrics.OAuthFlowStageIDPCallback, MustEnd: false, LoginHint: "", WorkOSOrganizationID: ""}
			if tc.method == http.MethodPost {
				restart.Stage, restart.MustEnd = mcpmetrics.OAuthFlowStageConsent, true
				restart.LoginHint, restart.WorkOSOrganizationID = "tester@example.test", "org-test"
			}
			owner := previous
			if tc.restartOrigin != tc.consentOrigin {
				owner = nil
			}
			response := httptest.NewRecorder()
			require.NoError(t, s.restartSignIn(response, request(tc.method, tc.restartOrigin, tc.restartOrigin, owner), s.logger, endpoint, state, restart))
			require.Equal(t, "old-session", revoker.sessionID)
			if owner == nil {
				require.Empty(t, response.Result().Cookies(), "the callback origin cannot renew a consent cookie")
				require.Empty(t, idp.params.State, "sign-in must wait for the consent proof")
				location, err := url.Parse(response.Header().Get("Location"))
				require.NoError(t, err)
				require.Equal(t, tc.consentOrigin, location.Scheme+"://"+location.Host)
				pendingKey := "authnChallenge:" + location.Query().Get("state")
				pending, err := s.authnChallengeCache.Get(t.Context(), pendingKey)
				require.NoError(t, err)
				require.Equal(t, state.Browser.BoundAt, pending.Browser.BoundAt)
				response = httptest.NewRecorder()
				consent := request(http.MethodGet, location.String(), tc.consentOrigin, previous)
				require.NoError(t, s.completeManagedRestart(response, consent, s.logger, endpoint, pending))
				_, err = s.authnChallengeCache.Get(t.Context(), pendingKey)
				require.Error(t, err)
			}

			status := http.StatusFound
			if restart.MustEnd {
				status = http.StatusSeeOther
			}
			require.Equal(t, status, response.Code)
			require.Equal(t, "login", idp.params.Prompt)
			require.Equal(t, restart.LoginHint, idp.params.LoginHint)
			require.Equal(t, restart.WorkOSOrganizationID, idp.params.OrganizationID)
			require.NotEqual(t, state.ID, idp.params.State)
			restarted, err := s.authnChallengeCache.Get(t.Context(), "authnChallenge:"+idp.params.State)
			require.NoError(t, err)
			require.False(t, managedRestartAtConsent(restarted))
			require.Equal(t, state.CreatedAt, restarted.CreatedAt)
			require.Equal(t, state.FreshLoginForced, restarted.FreshLoginForced)
			fresh := response.Result().Cookies()
			require.Len(t, fresh, 1)
			require.Empty(t, fresh[0].Domain)
			require.Equal(t, int(state.TTL().Seconds()), fresh[0].MaxAge)
			finishedAt := state.Browser.BoundAt.Add(state.TTL() + time.Second)
			original := request(http.MethodGet, tc.consentOrigin, tc.consentOrigin, previous)
			require.False(t, consentBrowserMatches(original, state, finishedAt))
			latest := request(http.MethodGet, tc.consentOrigin, tc.consentOrigin, fresh[0])
			require.True(t, consentBrowserMatches(latest, restarted, finishedAt))
			require.False(t, accountSwitchTooLate(restarted, finishedAt))
			cutoff := restarted.Browser.BoundAt.Add(restarted.TTL() - switchAccountMinRemaining)
			require.True(t, accountSwitchTooLate(restarted, cutoff.Add(time.Second)))
		})
	}
}
