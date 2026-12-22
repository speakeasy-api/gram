package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestProviderErrorHappened(t *testing.T) {
	t.Parallel()

	for code, want := range map[string]mcpconnectionattempts.Code{
		oautherr.CodeInvalidScope:           mcpconnectionattempts.CodeProviderOAuthInvalidScope,
		oautherr.CodeUnauthorizedClient:     mcpconnectionattempts.CodeProviderOAuthInvalidScope,
		oautherr.CodeInvalidClient:          mcpconnectionattempts.CodeProviderOAuthInvalidClient,
		oautherr.CodeInvalidRequest:         mcpconnectionattempts.CodeSignInProviderError,
		oautherr.CodeTemporarilyUnavailable: mcpconnectionattempts.CodeProviderUnavailable,
		oautherr.CodeServerError:            mcpconnectionattempts.CodeProviderServerError,
		"something_else":                    mcpconnectionattempts.CodeSignInProviderError,
	} {
		require.Equal(t, want, providerErrorHappened(code), code)
	}
}

func TestExchangeRequestConfigurationIsNotProviderFailure(t *testing.T) {
	t.Parallel()
	manager := &ChallengeManager{}
	_, err := manager.exchangeCode(t.Context(), nil, RemoteLoginState{TokenEndpoint: "not-an-absolute-url"}, TokenEndpointClientAuth{Method: TokenEndpointAuthMethodNone}, "", "code")
	require.Error(t, err)
	require.Equal(t, mcpconnectionattempts.CodeCredentialMisconfigured, exchangeHappened(err, false))
}

// A token endpoint egress policy refuses is never dialed, so it is the admin's and says so.
func TestExchangeToBlockedAddressIsNotProviderFailure(t *testing.T) {
	t.Parallel()

	tokenServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a blocked address must not be dialed")
	}))
	t.Cleanup(tokenServer.Close)
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{"127.0.0.0/8", "::1/128"})
	require.NoError(t, err)

	manager := &ChallengeManager{}
	_, err = manager.exchangeCode(t.Context(), policy.Client(), RemoteLoginState{TokenEndpoint: tokenServer.URL}, TokenEndpointClientAuth{Method: TokenEndpointAuthMethodNone}, "", "code")
	require.Error(t, err)
	require.Equal(t, mcpconnectionattempts.CodeAddressNotAllowed, exchangeHappened(err, false))

	page := httptest.NewRecorder()
	oops.BrowserErrHandle(testenv.NewLogger(t), func(http.ResponseWriter, *http.Request) error {
		return exchangeFailureAnswer(t.Context(), testenv.NewLogger(t), err, exchangeHappened(err, false), false, func() string { return "idp.example.com" })
	}).ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/mcp/remote_login_callback", nil))
	text := strings.Join(strings.Fields(page.Body.String()), " ")
	require.Equal(t, http.StatusBadGateway, page.Code, "the status is unchanged")
	require.Contains(t, text, "because its sign-in address is a private or internal one that Speakeasy can't reach. This isn't something you did.")
	require.Contains(t, text, "Ask your IT administrators to fix this server's sign-in address.")
	require.Contains(t, html.UnescapeString(text), "Problem: The Authorization Server uses a private or internal address Speakeasy can't reach.", "Technical details name the problem")
	require.NotContains(t, text, "isn't available right now")
	require.NotContains(t, text, "idp.example.com isn't")

	failure := exchangeFailure(t.Context(), testenv.NewLogger(t), err, false)
	require.Equal(t, oops.CodeGatewayError, failure.Code, "the status is unchanged")
	require.Equal(t, "token exchange failed: the Authorization Server uses a private or internal address Speakeasy can't reach. Ask your administrator to check the Authorization Server's address", failure.Error())
}

// A missing token endpoint reads the same plain words; only Technical details say it doesn't exist.
func TestExchangeToMissingAddressNamesItOnlyInTechnicalDetails(t *testing.T) {
	t.Parallel()

	resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(_ context.Context, _, host string) ([]net.IP, error) {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}})
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{}, guardian.WithResolver(resolver))
	require.NoError(t, err)

	manager := &ChallengeManager{}
	_, err = manager.exchangeCode(t.Context(), policy.Client(), RemoteLoginState{TokenEndpoint: "https://token.example.invalid/token"}, TokenEndpointClientAuth{Method: TokenEndpointAuthMethodNone}, "", "code")
	require.Error(t, err)
	require.Equal(t, mcpconnectionattempts.CodeAddressNotFound, exchangeHappened(err, false))

	page := httptest.NewRecorder()
	oops.BrowserErrHandle(testenv.NewLogger(t), func(http.ResponseWriter, *http.Request) error {
		return exchangeFailureAnswer(t.Context(), testenv.NewLogger(t), err, exchangeHappened(err, false), false, func() string { return "idp.example.com" })
	}).ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/mcp/remote_login_callback", nil))
	text := html.UnescapeString(strings.Join(strings.Fields(page.Body.String()), " "))
	require.Equal(t, http.StatusBadGateway, page.Code)
	require.Contains(t, text, "because its sign-in address doesn't exist. This isn't something you did.")
	require.Contains(t, text, "Problem: The Authorization Server's address doesn't exist.")
	require.NotContains(t, text, "private or internal")
}

// A lookup that fails for now, through the real resolver path, stays the provider's.
func TestExchangeWhoseLookupFailsStaysUnreachable(t *testing.T) {
	t.Parallel()

	resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
		return nil, errors.New("resolver down")
	}})
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{}, guardian.WithResolver(resolver))
	require.NoError(t, err)

	manager := &ChallengeManager{}
	_, err = manager.exchangeCode(t.Context(), policy.Client(), RemoteLoginState{TokenEndpoint: "https://token.example.invalid/token"}, TokenEndpointClientAuth{Method: TokenEndpointAuthMethodNone}, "", "code")
	require.Error(t, err)
	require.Equal(t, mcpconnectionattempts.CodeProviderUnreachable, exchangeHappened(err, false))
	require.Equal(t, "token exchange with the Authorization Server failed: the Authorization Server could not be reached", exchangeFailure(t.Context(), testenv.NewLogger(t), err, false).Error())
}

// A tunneled exchange dials our own gateway, so a refused address there is never the admin's.
func TestExchangeThroughATunnelIsNeverAnAddress(t *testing.T) {
	t.Parallel()

	err := &tokenExchangeUnavailableError{err: fmt.Errorf("post token: %w", guardian.ErrBlockedIP)}
	require.Equal(t, mcpconnectionattempts.CodeProviderUnreachable, exchangeHappened(err, true))
}

// The client credential branch: the endpoint keeps what it could not reach and whose issuer it is.
func TestClientCredentialOutageAtABlockedAddress(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a blocked address must not be dialed")
	}))
	t.Cleanup(server.Close)
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{"127.0.0.0/8", "::1/128"})
	require.NoError(t, err)

	for _, tc := range []struct {
		name     string
		tunneled bool
		want     mcpconnectionattempts.Code
	}{
		{name: "direct", tunneled: false, want: mcpconnectionattempts.CodeAddressNotAllowed},
		{name: "tunneled", tunneled: true, want: mcpconnectionattempts.CodeRemoteSessionUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			endpoint := &TokenEndpoint{endpoint: server.URL, issuer: "https://idp.example.com", issuerID: uuid.New(), doer: policy.Client(), auth: TokenEndpointClientAuth{Method: TokenEndpointAuthMethodNone, ClientID: "client"}, tunneled: tc.tunneled}
			_, err := endpoint.Post(t.Context(), url.Values{"grant_type": {"client_credentials"}})
			require.Error(t, err)
			require.Equal(t, tc.want, ConnectionOutageHappened(err))
		})
	}
}

func TestExchangeHappened(t *testing.T) {
	t.Parallel()

	oauth := func(status int, code string) error {
		return &tokenEndpointError{statusCode: status, tunnelError: "", err: oautherr.RFC6749Error{Code: code}}
	}
	for name, tc := range map[string]struct {
		err      error
		tunneled bool
		want     mcpconnectionattempts.Code
	}{
		"invalid_client":  {oauth(http.StatusUnauthorized, oautherr.CodeInvalidClient), false, mcpconnectionattempts.CodeProviderOAuthInvalidClient},
		"bare 401":        {oauth(http.StatusUnauthorized, ""), false, mcpconnectionattempts.CodeProviderOAuthInvalidClient},
		"invalid_scope":   {oauth(http.StatusBadRequest, oautherr.CodeInvalidScope), false, mcpconnectionattempts.CodeProviderOAuthInvalidScope},
		"invalid_grant":   {oauth(http.StatusBadRequest, oautherr.CodeInvalidGrant), false, mcpconnectionattempts.CodeProviderOAuthInvalidGrant},
		"rate limited":    {oauth(http.StatusTooManyRequests, ""), false, mcpconnectionattempts.CodeProviderRateLimited},
		"invalid_request": {oauth(http.StatusBadRequest, oautherr.CodeInvalidRequest), false, mcpconnectionattempts.CodeSignInProviderError},
		"bare 400":        {oauth(http.StatusBadRequest, ""), false, mcpconnectionattempts.CodeSignInProviderError},
		"503":             {oauth(http.StatusServiceUnavailable, ""), false, mcpconnectionattempts.CodeProviderUnavailable},
		"500":             {oauth(http.StatusInternalServerError, ""), false, mcpconnectionattempts.CodeProviderServerError},
		"unreachable":     {&tokenExchangeUnavailableError{err: errors.New("dial")}, false, mcpconnectionattempts.CodeProviderUnreachable},
		"no such host":    {&tokenExchangeUnavailableError{err: &net.DNSError{Err: "no such host", Name: "idp.example.invalid", IsNotFound: true}}, false, mcpconnectionattempts.CodeAddressNotFound},
		"lookup timeout":  {&tokenExchangeUnavailableError{err: &net.DNSError{Err: "timeout", Name: "idp.example.com", IsTimeout: true, IsTemporary: true}}, false, mcpconnectionattempts.CodeProviderUnreachable},
		"no tunnel route": {&tokenExchangeUnavailableError{err: fmt.Errorf("post: %w", tunnelrouting.ErrNoTunnelRoute)}, true, mcpconnectionattempts.CodeTunnelUnavailable},
		"tunnel answered": {&tokenEndpointError{statusCode: http.StatusBadGateway, tunnelError: "unreachable", err: errors.New("x")}, true, mcpconnectionattempts.CodeTunnelUnavailable},
		"signing":         {&tokenEndpointSigningError{err: errors.New("kms")}, false, mcpconnectionattempts.CodeInternalError},
	} {
		require.Equal(t, tc.want, exchangeHappened(tc.err, tc.tunneled), name)
	}
}

func TestAuthorityHappened(t *testing.T) {
	t.Parallel()

	code, _ := AuthorityHappened(networkingress.ErrAuthorityUnavailable)
	require.Equal(t, mcpconnectionattempts.CodeInternalError, code, "an outage says nothing about the connection")
	code, _ = AuthorityHappened(errors.New("authority rejected"))
	require.Equal(t, mcpconnectionattempts.CodeConnectionChanged, code)
}

func TestTypedAuthorizationHappened(t *testing.T) {
	t.Parallel()
	require.Equal(t, mcpconnectionattempts.CodeNoServerAccess, TypedAuthorizationHappened(fmt.Errorf("binding revoked: %w", ErrTypedAuthorizationDenied)))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, TypedAuthorizationHappened(errors.New("database unavailable")))
}

func TestTypedAuthorizationProvenance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want mcpconnectionattempts.Code
	}{
		{ErrTypedAuthorizationDenied, mcpconnectionattempts.CodeNoServerAccess},
		{ErrTypedAuthorizationChanged, mcpconnectionattempts.CodeConnectionChanged},
		{ErrTypedAuthorizationInvalid, mcpconnectionattempts.CodeInternalError},
		{ErrTypedAuthorizationConfiguration, mcpconnectionattempts.CodeConfigurationRequired},
	} {
		require.ErrorIs(t, tc.err, ErrTypedAuthorizationDenied)
		require.Equal(t, tc.want, TypedAuthorizationHappened(fmt.Errorf("validator: %w", tc.err)))
	}
}

func TestTypedAuthorizationReason(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want oauthui.Reason
	}{
		{"no access", ErrTypedAuthorizationDenied, oauthui.ReasonNoServerAccess},
		{"ambiguous setup", ErrTypedAuthorizationConfiguration, oauthui.ReasonDefault},
		{"invalid stored authorization", ErrTypedAuthorizationInvalid, oauthui.ReasonInternal},
		{"connection changed", ErrTypedAuthorizationChanged, oauthui.ReasonDefault},
		{"not a typed refusal", errors.New("admit remote login subject: blocked"), oauthui.ReasonDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, TypedAuthorizationReason(fmt.Errorf("validator: %w", tc.err)))
		})
	}
}

// The page says signing in again won't help only when the provider refused the sign-in setup itself.
func TestExchangeRefusalPage(t *testing.T) {
	t.Parallel()

	oauth := func(status int, code string) error {
		return &tokenEndpointError{statusCode: status, tunnelError: "", err: oautherr.RFC6749Error{Code: code}}
	}
	for _, tc := range []struct {
		name     string
		err      error
		recorded mcpconnectionattempts.Code
		setup    bool
	}{
		{"invalid_request", oauth(http.StatusBadRequest, oautherr.CodeInvalidRequest), mcpconnectionattempts.CodeSignInProviderError, true},
		{"unsupported_grant_type", oauth(http.StatusBadRequest, oautherr.CodeUnsupportedGrantType), mcpconnectionattempts.CodeSignInProviderError, true},
		{"invalid_scope", oauth(http.StatusBadRequest, oautherr.CodeInvalidScope), mcpconnectionattempts.CodeProviderOAuthInvalidScope, true},
		{"request configuration", &tokenExchangeRequestError{err: errors.New("bad url")}, mcpconnectionattempts.CodeCredentialMisconfigured, true},
		{"invalid_request under 503", oauth(http.StatusServiceUnavailable, oautherr.CodeInvalidRequest), mcpconnectionattempts.CodeSignInProviderError, false},
		{"invalid_request under 429", oauth(http.StatusTooManyRequests, oautherr.CodeInvalidRequest), mcpconnectionattempts.CodeSignInProviderError, false},
		{"invalid_client", oauth(http.StatusUnauthorized, oautherr.CodeInvalidClient), mcpconnectionattempts.CodeProviderOAuthInvalidClient, false},
		{"bare 401", oauth(http.StatusUnauthorized, ""), mcpconnectionattempts.CodeProviderOAuthInvalidClient, false},
		{"invalid_grant", oauth(http.StatusBadRequest, oautherr.CodeInvalidGrant), mcpconnectionattempts.CodeProviderOAuthInvalidGrant, false},
		{"access_denied", oauth(http.StatusBadRequest, oautherr.CodeAccessDenied), mcpconnectionattempts.CodeProviderDenied, false},
		{"bare 400", oauth(http.StatusBadRequest, ""), mcpconnectionattempts.CodeSignInProviderError, false},
		{"invalid_scope under 429", oauth(http.StatusTooManyRequests, oautherr.CodeInvalidScope), mcpconnectionattempts.CodeProviderOAuthInvalidScope, false},
		{"unauthorized_client under 503", oauth(http.StatusServiceUnavailable, oautherr.CodeUnauthorizedClient), mcpconnectionattempts.CodeProviderOAuthInvalidScope, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorded := exchangeHappened(tc.err, false)
			require.Equal(t, tc.recorded, recorded)
			page := httptest.NewRecorder()
			oops.BrowserErrHandle(testenv.NewLogger(t), func(http.ResponseWriter, *http.Request) error {
				return exchangeFailureAnswer(t.Context(), testenv.NewLogger(t), tc.err, recorded, false, func() string { return "idp.example.com" })
			}).ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/mcp/remote_login_callback", nil))
			text := html.UnescapeString(strings.Join(strings.Fields(page.Body.String()), " "))
			require.Equal(t, http.StatusUnauthorized, page.Code, "the status is unchanged")
			require.NotContains(t, text, "isn't allowed")
			if tc.setup {
				require.Contains(t, text, "Your MCP client couldn't connect to this MCP server because the server's sign-in setup needs fixing. This isn't something you did.")
				require.Contains(t, text, "Signing in again won't help. Ask your IT administrators to fix this server's sign-in setup. Share the technical details below with them.")
				return
			}
			require.Contains(t, text, "Try connecting again from your MCP client.")
			require.NotContains(t, text, "won't help")
		})
	}
}

// At the authorize callback there is no status: the provider's code alone decides, as recorded.
func TestAuthorizeRefusalReason(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		code     string
		recorded mcpconnectionattempts.Code
		want     oauthui.Reason
	}{
		{oautherr.CodeInvalidRequest, mcpconnectionattempts.CodeSignInProviderError, oauthui.ReasonSignInSetup},
		{oautherr.CodeUnsupportedResponseType, mcpconnectionattempts.CodeSignInProviderError, oauthui.ReasonSignInSetup},
		{oautherr.CodeInvalidScope, mcpconnectionattempts.CodeProviderOAuthInvalidScope, oauthui.ReasonSignInSetup},
		{oautherr.CodeUnauthorizedClient, mcpconnectionattempts.CodeProviderOAuthInvalidScope, oauthui.ReasonSignInSetup},
		{oautherr.CodeInvalidClient, mcpconnectionattempts.CodeProviderOAuthInvalidClient, oauthui.ReasonDefault},
		{oautherr.CodeAccessDenied, mcpconnectionattempts.CodeSignInProviderError, oauthui.ReasonDefault},
		{"vendor_specific", mcpconnectionattempts.CodeSignInProviderError, oauthui.ReasonDefault},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			recorded := providerErrorHappened(tc.code)
			require.Equal(t, tc.recorded, recorded)
			require.Equal(t, tc.want, refusalReason(recorded, tc.code, 0))
		})
	}
}

// A signing failure whose cause looks like a missing address is still ours, not the provider's.
func TestExchangeSigningFailureIsNotAnAddress(t *testing.T) {
	t.Parallel()

	err := &tokenExchangeRequestError{err: &tokenEndpointSigningError{err: &net.DNSError{Err: "no such host", Name: "db.example.invalid", IsNotFound: true}}}
	require.Equal(t, mcpconnectionattempts.CodeInternalError, exchangeHappened(err, false))
	page := httptest.NewRecorder()
	oops.BrowserErrHandle(testenv.NewLogger(t), func(http.ResponseWriter, *http.Request) error {
		return exchangeFailureAnswer(t.Context(), testenv.NewLogger(t), err, exchangeHappened(err, false), false, func() string { return "idp.example.com" })
	}).ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/mcp/remote_login_callback", nil))
	text := html.UnescapeString(strings.Join(strings.Fields(page.Body.String()), " "))
	require.NotContains(t, text, "sign-in address")
	require.NotContains(t, text, "doesn't exist")
}
