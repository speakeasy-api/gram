package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/codemode"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	mcpendpoints_repo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func setOrgServingState(t *testing.T, ctx context.Context, ti *testInstance, orgID string, whitelisted, disabled bool) {
	t.Helper()

	require.NoError(t, testrepo.New(ti.conn).SetOrganizationServingStateFixture(ctx, testrepo.SetOrganizationServingStateFixtureParams{
		ID:          orgID,
		Whitelisted: whitelisted,
		Disabled:    disabled,
	}))
}

func requireNoUserSessions(t *testing.T, ctx context.Context, ti *testInstance, projectID uuid.UUID, orgID string) {
	t.Helper()

	rows, err := usersessions_repo.New(ti.conn).ListUserSessionsByProjectID(ctx, usersessions_repo.ListUserSessionsByProjectIDParams{
		ProjectID:      projectID,
		OrganizationID: orgID,
		LimitValue:     10,
	})
	require.NoError(t, err)
	require.Empty(t, rows)
}

func requireNoUserSessionConsents(t *testing.T, ctx context.Context, ti *testInstance, projectID uuid.UUID, orgID string) {
	t.Helper()

	rows, err := usersessions_repo.New(ti.conn).ListUserSessionConsentsByProjectID(ctx, usersessions_repo.ListUserSessionConsentsByProjectIDParams{
		ProjectID:      projectID,
		OrganizationID: orgID,
		LimitValue:     10,
	})
	require.NoError(t, err)
	require.Empty(t, rows)
}

// TestHandleIDPCallback_RefusesUnservedOrganization verifies that an in-flight
// IdP callback for a disabled or non-whitelisted organization returns 404
// without invoking the IdP code exchange or writing any session or consent row.
func TestHandleIDPCallback_RefusesUnservedOrganization(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		meta        bool
		whitelisted bool
		disabled    bool
	}{
		{name: "server_disabled", meta: false, whitelisted: true, disabled: true},
		{name: "server_not_whitelisted", meta: false, whitelisted: false, disabled: false},
		{name: "meta_disabled", meta: true, whitelisted: true, disabled: true},
		{name: "meta_not_whitelisted", meta: true, whitelisted: false, disabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mock := memberMock()
			ctx, ti := newTestMCPServiceWithIdentityResolver(t, mock)
			authCtx := requireProjectAuthContext(t, ctx)

			var challengeID string
			if tc.meta {
				issuerID := createUserSessionIssuer(t, ctx, ti.conn, *authCtx.ProjectID)
				slug := "meta-cb-" + uuid.NewString()[:8]
				gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, slug, issuerID)
				challengeID = uuid.NewString()
				require.NoError(t, ti.authnChallengeCache.Store(ctx, mcp.AuthnChallengeState{
					ID:                  challengeID,
					UserSessionIssuerID: issuerID,
					Endpoint: mcp.EndpointRef{
						McpSlug:         slug,
						RouteBase:       mcproute.MCP,
						MetaMcpServerID: uuid.NullUUID{UUID: gateway.ID, Valid: true},
					},
					ClientID:            "test-client",
					RedirectURI:         "http://localhost:3000/callback",
					State:               "client-state",
					CodeChallenge:       "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
					CodeChallengeMethod: "S256",
					CSRFToken:           "csrf-token",
					CreatedAt:           time.Now(),
				}))
			} else {
				challengeID = seedIDPCallbackChallenge(t, ctx, ti)
			}

			setOrgServingState(t, ctx, ti, authCtx.ActiveOrganizationID, tc.whitelisted, tc.disabled)

			q := url.Values{"state": {challengeID}, "code": {"idp-auth-code"}}
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mcp/idp_callback?"+q.Encode(), nil)
			w := httptest.NewRecorder()
			oops.BrowserErrHandle(ti.logger, ti.service.HandleIDPCallback).ServeHTTP(w, req)

			require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			require.Empty(t, mock.calls, "IdP code exchange must not run for an unserved organization")
			requireNoUserSessions(t, ctx, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID)
			requireNoUserSessionConsents(t, ctx, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID)
		})
	}
}

// TestSharedConsent_RefusesUnservedOrganization verifies that shared
// authorization server consent GET/POST, outbound session actions, and tool
// inventory requests return 404 when the organization is disabled or not
// whitelisted, writing no consent row or authorization code.
func TestSharedConsent_RefusesUnservedOrganization(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		meta        bool
		whitelisted bool
		disabled    bool
	}{
		{name: "server_disabled", meta: false, whitelisted: true, disabled: true},
		{name: "server_not_whitelisted", meta: false, whitelisted: false, disabled: false},
		{name: "meta_disabled", meta: true, whitelisted: true, disabled: true},
		{name: "meta_not_whitelisted", meta: true, whitelisted: false, disabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestMCPService(t)
			authCtx := requireProjectAuthContext(t, ctx)
			f := seedSharedIssuer(t, ctx, ti)

			resource := ti.serverURL.String() + "/mcp/" + f.slugA
			if tc.meta {
				metaSlug := "shared-meta-" + uuid.NewString()[:8]
				createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, metaSlug, f.issuer.ID)
				resource = ti.serverURL.String() + "/mcp/" + metaSlug
			}

			var stateID string
			if tc.meta {
				// Meta endpoints are private; seed an in-flight shared challenge
				// as if the IdP callback completed before the organization changed.
				metaSlug := strings.TrimPrefix(resource, ti.serverURL.String()+"/mcp/")
				endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, metaSlug, mcproute.MCP)
				require.NoError(t, err)
				ref, err := endpoint.EndpointRef(ctx, ti.conn, ti.serverURL.String())
				require.NoError(t, err)
				ref.SharedAuthorizationServer = true
				stateID = uuid.NewString()
				subject := urn.NewUserSubject(authCtx.UserID)
				require.NoError(t, ti.authnChallengeCache.Store(ctx, mcp.AuthnChallengeState{
					ID:                  stateID,
					UserSessionIssuerID: f.issuer.ID,
					Endpoint:            ref,
					ClientID:            f.client.ClientID,
					RedirectURI:         f.client.RedirectUris[0],
					State:               "client-state",
					CodeChallenge:       pkceChallenge("verifier-meta-consent"),
					CodeChallengeMethod: "S256",
					CSRFToken:           "csrf-token",
					Subject:             &subject,
					CreatedAt:           time.Now(),
				}))
			} else {
				authorized := sharedAuthorize(t, ctx, ti, f, pkceChallenge("verifier-consent"), resource)
				require.Equal(t, http.StatusFound, authorized.Code, authorized.Body.String())
				consentURL, err := url.Parse(authorized.Header().Get("Location"))
				require.NoError(t, err)
				stateID = consentURL.Query().Get("state")
				require.NotEmpty(t, stateID)
			}

			stored, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
			require.NoError(t, err)

			setOrgServingState(t, ctx, ti, authCtx.ActiveOrganizationID, tc.whitelisted, tc.disabled)

			getResp := httptest.NewRecorder()
			oops.BrowserErrHandle(ti.logger, ti.service.HandleSharedConsent).ServeHTTP(
				getResp,
				sharedRequest(ctx, http.MethodGet, "/oauth/usi/"+f.issuer.ID.String()+"/connect?state="+stateID, f.issuer.ID.String(), nil),
			)
			require.Equal(t, http.StatusNotFound, getResp.Code, getResp.Body.String())

			postForm := url.Values{"state": {stateID}, "csrf_token": {stored.CSRFToken}, "action": {"approve"}}
			postResp := httptest.NewRecorder()
			oops.BrowserErrHandle(ti.logger, ti.service.HandleSharedConsent).ServeHTTP(
				postResp,
				sharedRequest(ctx, http.MethodPost, "/oauth/usi/"+f.issuer.ID.String()+"/connect", f.issuer.ID.String(), strings.NewReader(postForm.Encode())),
			)
			require.Equal(t, http.StatusNotFound, postResp.Code, postResp.Body.String())
			require.Empty(t, postResp.Header().Get("Location"))

			actionForm := url.Values{"state": {stateID}, "csrf_token": {stored.CSRFToken}, "action": {"connect"}}
			actionErr := ti.service.HandleSharedConsentAction(
				httptest.NewRecorder(),
				sharedRequest(ctx, http.MethodPost, "/oauth/usi/"+f.issuer.ID.String()+"/connect/remote-session", f.issuer.ID.String(), strings.NewReader(actionForm.Encode())),
			)
			requireNotFoundOops(t, actionErr)

			mcpReq := sharedRequest(ctx, http.MethodPost, "/oauth/usi/"+f.issuer.ID.String()+"/connect/mcp", f.issuer.ID.String(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			mcpReq.Header.Set("Gram-Consent-State", stateID)
			requireNotFoundOops(t, ti.service.HandleSharedConsentMCP(httptest.NewRecorder(), mcpReq))

			requireNoUserSessionConsents(t, ctx, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID)
			requireNoUserSessions(t, ctx, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID)
		})
	}
}

// TestSharedToken_AuthorizationCodeRefusesUnservedOrganization verifies that
// redeeming an in-flight shared authorization code fails with invalid_grant
// and writes no user_sessions row when the organization is disabled.
func TestSharedToken_AuthorizationCodeRefusesUnservedOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	f := seedSharedIssuer(t, ctx, ti)

	verifier := "verifier-shared-token-disabled-org"
	resource := ti.serverURL.String() + "/mcp/" + f.slugA
	code, _ := sharedAuthorizationCode(t, ctx, ti, f, verifier, resource)

	setOrgServingState(t, ctx, ti, authCtx.ActiveOrganizationID, true, true)

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {f.client.RedirectUris[0]},
		"client_id":     {f.client.ClientID},
		"code_verifier": {verifier},
		"resource":      {resource},
	}
	w := sharedToken(t, ctx, ti, f.issuer.ID.String(), form)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	resp := decodeSharedTokenResponse(t, w)
	require.Equal(t, oautherr.CodeInvalidGrant, resp.Error)
	require.Empty(t, resp.AccessToken)
	requireNoUserSessions(t, ctx, ti, *authCtx.ProjectID, authCtx.ActiveOrganizationID)
}

// TestSharedAuthorizationServer_RefusesUnservedOrganizationOnMetadataRegisterAuthorize
// verifies that shared authorization server metadata, dynamic client
// registration, and authorize return 404 when the organization is disabled,
// persisting no new client row.
func TestSharedAuthorizationServer_RefusesUnservedOrganizationOnMetadataRegisterAuthorize(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	f := seedSharedIssuer(t, ctx, ti)

	clientsBefore, err := usersessions_repo.New(ti.conn).ListUserSessionClientsByProjectID(ctx, usersessions_repo.ListUserSessionClientsByProjectIDParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		LimitValue:     20,
	})
	require.NoError(t, err)

	setOrgServingState(t, ctx, ti, authCtx.ActiveOrganizationID, true, true)

	metaErr := ti.service.HandleSharedAuthorizationServerMetadata(
		httptest.NewRecorder(),
		sharedRequest(ctx, http.MethodGet, "/.well-known/oauth-authorization-server/oauth/usi/"+f.issuer.ID.String(), f.issuer.ID.String(), nil),
	)
	requireNotFoundOops(t, metaErr)

	registerReq := sharedRequest(
		ctx,
		http.MethodPost,
		"/oauth/usi/"+f.issuer.ID.String()+"/register",
		f.issuer.ID.String(),
		strings.NewReader(`{"client_name":"disabled org client","redirect_uris":["`+sharedTestRedirectURI+`"],"token_endpoint_auth_method":"none"}`),
	)
	registerReq.Header.Set("Content-Type", "application/json")
	requireNotFoundOops(t, ti.service.HandleSharedRegister(httptest.NewRecorder(), registerReq))

	clientsAfter, err := usersessions_repo.New(ti.conn).ListUserSessionClientsByProjectID(ctx, usersessions_repo.ListUserSessionClientsByProjectIDParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		LimitValue:     20,
	})
	require.NoError(t, err)
	require.Len(t, clientsAfter, len(clientsBefore))

	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {f.client.ClientID},
		"redirect_uri":          {f.client.RedirectUris[0]},
		"state":                 {"client-state"},
		"code_challenge":        {pkceChallenge("verifier-authorize")},
		"code_challenge_method": {"S256"},
		"resource":              {ti.serverURL.String() + "/mcp/" + f.slugA},
	}
	authErr := ti.service.HandleSharedAuthorize(
		httptest.NewRecorder(),
		sharedRequest(ctx, http.MethodGet, "/oauth/usi/"+f.issuer.ID.String()+"/authorize?"+q.Encode(), f.issuer.ID.String(), nil),
	)
	requireNotFoundOops(t, authErr)
}

// TestRemoteSessionRecheck_SkipsUnservedOrganization verifies that the
// background keepalive re-check skips grants whose organization is disabled or
// not whitelisted without probing upstream members.
func TestRemoteSessionRecheck_SkipsUnservedOrganization(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		meta        bool
		whitelisted bool
		disabled    bool
	}{
		{name: "server_disabled", meta: false, whitelisted: true, disabled: true},
		{name: "server_not_whitelisted", meta: false, whitelisted: false, disabled: false},
		{name: "meta_disabled", meta: true, whitelisted: true, disabled: true},
		{name: "meta_not_whitelisted", meta: true, whitelisted: false, disabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			prefix := "recheck-unserved-" + tc.name + "-" + uuid.NewString()[:6]
			var ctx context.Context
			var fx validationFixture
			if tc.meta {
				ctx, fx = seedMetaValidationFixture(t, prefix)
				members, err := metamcprepo.New(fx.ti.conn).ListMetaMCPMembers(ctx, metamcprepo.ListMetaMCPMembersParams{
					MetaMcpServerID: fx.endpoint.MetaMcpServerID.UUID,
					ProjectID:       fx.endpoint.ProjectID,
				})
				require.NoError(t, err)
				require.Len(t, members, 1)
				seedLegacyRecheckAssociation(t, ctx, fx, members[0].McpServerID, fx.clientID)
				_, err = mcpendpoints_repo.New(fx.ti.conn).CreateMCPEndpoint(ctx, mcpendpoints_repo.CreateMCPEndpointParams{
					ProjectID:       fx.endpoint.ProjectID,
					CustomDomainID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
					McpServerID:     uuid.NullUUID{UUID: uuid.Nil, Valid: false},
					MetaMcpServerID: fx.endpoint.MetaMcpServerID,
					Slug:            fx.endpoint.Slug,
				})
				require.NoError(t, err)
			} else {
				ctx, fx = seedStandaloneLegacyRecheckFixture(t, prefix)
			}
			makeKeepaliveShaped(t, ctx, fx, prefix)

			_, orgID := consentTestTenant(t, ctx)
			setOrgServingState(t, ctx, fx.ti, orgID, tc.whitelisted, tc.disabled)

			fx.member.set(memberRejects)
			checked, err := fx.ti.service.SweepRemoteSessionRechecks(ctx)
			require.NoError(t, err)
			require.Zero(t, checked)
			require.Empty(t, fx.member.drain(), "upstream member must not be probed for an unserved organization")
			require.False(t, storedSession(t, ctx, fx).LastValidatedAt.Valid)
			require.NoError(t, fx.ti.service.Shutdown(ctx))
		})
	}
}

// TestMetaCodeBridge_RevokesWhenOrganizationDisabled verifies that an in-flight
// Code Mode execution on a stored Meta MCP server is revoked once its
// organization is disabled.
func TestMetaCodeBridge_RevokesWhenOrganizationDisabled(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	issuer := createUserSessionIssuer(t, ctx, ti.conn, *auth.ProjectID)
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, "code-disabled-"+uuid.NewString()[:8], issuer)
	upstream := newRecordingUpstream(t, "ping")
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Remote", "remote", 0, upstream.url)

	backend := mcp.NewTestMetaCodeBackend(t, ctx, ti.service.Service, gateway.ID)
	res, err := backend.Call(ctx, "remote--ping", json.RawMessage(`{}`))
	require.NoError(t, err)
	require.NotEmpty(t, res)

	setOrgServingState(t, ctx, ti, auth.ActiveOrganizationID, true, true)

	_, err = backend.Call(ctx, "remote--ping", json.RawMessage(`{}`))
	require.ErrorIs(t, err, codemode.ErrExecutionRevoked)
}

// TestConnectionRecovery_RefusesDisabledOrganization verifies that opening a
// connection recovery link returns 409 unavailable without redirecting upstream
// once the organization is disabled.
func TestConnectionRecovery_RefusesDisabledOrganization(t *testing.T) {
	t.Parallel()

	f := newConnectionRecoveryFixture(t)
	path, err := f.ti.service.IssueConnectionRecovery(f.ctx, f.link)
	require.NoError(t, err)

	setOrgServingState(t, f.ctx, f.ti, f.link.OrganizationID, true, true)

	resp := f.open(t, path, f.userID)
	require.Equal(t, http.StatusConflict, resp.Code, resp.Body.String())
	require.Empty(t, resp.Header().Get("Location"))
}
