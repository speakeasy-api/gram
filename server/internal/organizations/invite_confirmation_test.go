package organizations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	thirdpartyworkos "github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

const inviteCallbackURL = "/rpc/organizations.inviteCallback"

var inviteConfirmationNoncePattern = regexp.MustCompile(`name="nonce" value="([^"]+)"`)

// countingInviteIdentityProvider records how often the invite flow signs the
// invitee in with Magic Auth.
type countingInviteIdentityProvider struct {
	authentications *atomic.Int32
}

func (p countingInviteIdentityProvider) AuthenticateWithMagicAuth(ctx context.Context, email string) (*identity.IDPUserInfo, error) {
	p.authentications.Add(1)
	return stubUserProvisioner{}.AuthenticateWithMagicAuth(ctx, email)
}

func (countingInviteIdentityProvider) UpsertUserFromIDP(_ context.Context, idpUser *identity.IDPUserInfo) (string, error) {
	return idpUser.Sub, nil
}

func TestInviteCallback_GetRendersConfirmationWithoutAccepting(t *testing.T) {
	t.Parallel()

	authentications := &atomic.Int32{}
	ctx, ti := newTestOrganizationsServiceWithInviteIdentityProvider(t, countingInviteIdentityProvider{authentications: authentications})
	authCtx := requireAuthContext(t, ctx)
	rawToken, invite := seedInviteCallbackInvite(t, ctx, ti, "confirm-get", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)
	org, err := orgrepo.New(ti.conn).GetOrganizationMetadata(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)

	recorder := getInviteConfirmation(t, ti, rawToken)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Header().Get("Content-Type"), "text/html")
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	require.Equal(t, "strict-origin", recorder.Header().Get("Referrer-Policy"), "the token-bearing URL is never a referrer")
	csp := recorder.Header().Get("Content-Security-Policy")
	require.Contains(t, csp, "frame-ancestors 'none'")
	require.NotContains(t, csp, "form-action", "the redirect after acceptance leaves this origin")
	body := recorder.Body.String()
	require.Contains(t, body, org.Name)
	require.Contains(t, body, "invitee@example.test")
	require.Contains(t, body, `method="post"`)
	require.NotEmpty(t, inviteConfirmationNonce(t, recorder))
	binding := inviteConfirmationCookie(recorder)
	require.NotNil(t, binding, "the confirmation page binds its nonce to this browser")
	require.Equal(t, "/", binding.Path)
	require.True(t, binding.Secure)
	require.True(t, binding.HttpOnly)
	require.Empty(t, binding.Domain, "the binding cookie is host-only")
	require.Nil(t, responseCookie(recorder, constants.SessionCookie), "showing the invitation signs nobody in")
	require.Zero(t, authentications.Load(), "showing the invitation does not authenticate the invitee")

	storedInvite, err := orgrepo.New(ti.conn).GetInvitationByID(ctx, invite.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", storedInvite.State)
}

func TestInviteCallback_PostWithoutNonceIsRefused(t *testing.T) {
	t.Parallel()

	authentications := &atomic.Int32{}
	ctx, ti := newTestOrganizationsServiceWithInviteIdentityProvider(t, countingInviteIdentityProvider{authentications: authentications})
	authCtx := requireAuthContext(t, ctx)
	rawToken, invite := seedInviteCallbackInvite(t, ctx, ti, "confirm-no-nonce", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)

	recorder := postInviteConfirmation(t, ti, rawToken, "")

	requireInviteConfirmationRefused(t, ctx, ti, recorder, invite.ID)
	require.Zero(t, authentications.Load())
}

func TestInviteCallback_PostWithoutBindingCookieIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)
	rawToken, invite := seedInviteCallbackInvite(t, ctx, ti, "confirm-no-cookie", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)

	page := getInviteConfirmation(t, ti, rawToken)
	require.Equal(t, http.StatusOK, page.Code)

	// The nonce is on the page, but the request comes from a browser that
	// did not load it.
	recorder := postInviteConfirmation(t, ti, rawToken, inviteConfirmationNonce(t, page))

	requireInviteConfirmationRefused(t, ctx, ti, recorder, invite.ID)
}

func TestInviteCallback_PostWithAnotherBrowsersCookieIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)
	rawToken, invite := seedInviteCallbackInvite(t, ctx, ti, "confirm-other-cookie", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)

	first := getInviteConfirmation(t, ti, rawToken)
	second := getInviteConfirmation(t, ti, rawToken)

	recorder := postInviteConfirmation(t, ti, rawToken, inviteConfirmationNonce(t, first), inviteConfirmationCookie(second))

	requireInviteConfirmationRefused(t, ctx, ti, recorder, invite.ID)
}

func TestInviteCallback_CrossSitePostIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)
	rawToken, invite := seedInviteCallbackInvite(t, ctx, ti, "confirm-cross-site", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)

	page := getInviteConfirmation(t, ti, rawToken)
	form := url.Values{"invite_token": {rawToken}, "nonce": {inviteConfirmationNonce(t, page)}}
	req := httptest.NewRequest(http.MethodPost, inviteCallbackURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")

	recorder := serveInviteRequest(ti, req, []*http.Cookie{inviteConfirmationCookie(page)})

	requireInviteConfirmationRefused(t, ctx, ti, recorder, invite.ID)
}

func TestInviteCallback_NonceIsBoundToItsInvitation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)
	firstToken, _ := seedInviteCallbackInvite(t, ctx, ti, "confirm-first", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	secondToken, secondInvite := seedInviteCallbackInviteForEmail(t, ctx, ti, "confirm-second", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember, "second-invitee@example.test")
	seedInviteeUser(t, ctx, ti)

	page := getInviteConfirmation(t, ti, firstToken)

	recorder := postInviteConfirmation(t, ti, secondToken, inviteConfirmationNonce(t, page), inviteConfirmationCookie(page))

	requireInviteConfirmationRefused(t, ctx, ti, recorder, secondInvite.ID)
}

func TestInviteCallback_ConfirmedPostAcceptsAndSignsIn(t *testing.T) {
	t.Parallel()

	authentications := &atomic.Int32{}
	ctx, ti := newTestOrganizationsServiceWithInviteIdentityProvider(t, countingInviteIdentityProvider{authentications: authentications})
	authCtx := requireAuthContext(t, ctx)
	rawToken, invite := seedInviteCallbackInvite(t, ctx, ti, "confirm-accept", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)
	ti.orgs.On("CreateOrganizationMembership", mock.Anything, "user_01INVITEE", authCtx.ActiveOrganizationID, authz.SystemRoleMember).Return(&thirdpartyworkos.Member{ID: "membership_01CONFIRM", RoleSlugs: []string{authz.SystemRoleMember}}, nil).Once()

	page := getInviteConfirmation(t, ti, rawToken)
	nonce := inviteConfirmationNonce(t, page)
	binding := inviteConfirmationCookie(page)

	recorder := postInviteConfirmation(t, ti, rawToken, nonce, binding)

	require.Equal(t, http.StatusSeeOther, recorder.Code)
	require.Equal(t, "http://localhost:5173", recorder.Header().Get("Location"))
	sessionCookie := responseCookie(recorder, constants.SessionCookie)
	require.NotNil(t, sessionCookie)
	require.NotEmpty(t, sessionCookie.Value)
	require.EqualValues(t, 1, authentications.Load())
	storedInvite, err := orgrepo.New(ti.conn).GetInvitationByID(ctx, invite.ID)
	require.NoError(t, err)
	require.Equal(t, "accepted", storedInvite.State)

	// A replay of the same confirmation does nothing.
	replay := postInviteConfirmation(t, ti, rawToken, nonce, binding)
	require.Equal(t, http.StatusBadRequest, replay.Code)
	require.Nil(t, responseCookie(replay, constants.SessionCookie))

	// A link scanner fetching the link afterwards gets no page and no session.
	scan := getInviteConfirmation(t, ti, rawToken)
	require.Contains(t, scan.Header().Get("Location"), "signin_error=")
	require.Nil(t, responseCookie(scan, constants.SessionCookie))
	require.Nil(t, inviteConfirmationCookie(scan))
	require.EqualValues(t, 1, authentications.Load())
}

func TestInviteCallback_SignedInAsAnotherUserMustSignOutFirst(t *testing.T) {
	t.Parallel()

	authentications := &atomic.Int32{}
	ctx, ti := newTestOrganizationsServiceWithInviteIdentityProvider(t, countingInviteIdentityProvider{authentications: authentications})
	authCtx := requireAuthContext(t, ctx)
	require.NotNil(t, authCtx.Email)
	rawToken, invite := seedInviteCallbackInvite(t, ctx, ti, "confirm-other-user", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)

	signedInSessionID := uuid.NewString()
	require.NoError(t, ti.sessionManager.StoreSession(ctx, sessions.Session{
		SessionID:             signedInSessionID,
		UserID:                authCtx.UserID,
		ActiveOrganizationID:  authCtx.ActiveOrganizationID,
		WorkOSSessionID:       "",
		ImpersonatorEmail:     "",
		SupportOrganizationID: "",
	}))
	signedIn := &http.Cookie{Name: constants.SessionCookie, Value: signedInSessionID}

	page := getInviteConfirmation(t, ti, rawToken, signedIn)
	require.Equal(t, http.StatusOK, page.Code)
	body := page.Body.String()
	require.Contains(t, body, *authCtx.Email)
	require.Contains(t, body, "invitee@example.test")
	require.NotContains(t, body, `method="post"`, "no acceptance is offered while another user is signed in")
	require.Nil(t, inviteConfirmationCookie(page))

	// A confirmation started signed out and submitted signed in as another
	// user is refused too.
	signedOutPage := getInviteConfirmation(t, ti, rawToken)
	recorder := postInviteConfirmation(t, ti, rawToken, inviteConfirmationNonce(t, signedOutPage), inviteConfirmationCookie(signedOutPage), signedIn)

	require.Equal(t, http.StatusConflict, recorder.Code)
	require.Contains(t, recorder.Body.String(), *authCtx.Email)
	require.Nil(t, responseCookie(recorder, constants.SessionCookie))
	require.Zero(t, authentications.Load())
	storedInvite, err := orgrepo.New(ti.conn).GetInvitationByID(ctx, invite.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", storedInvite.State)
}

func TestInviteCallback_OpenConfirmationsDoNotReplaceEachOther(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)
	rawToken, invite := seedInviteCallbackInvite(t, ctx, ti, "confirm-two-tabs", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)
	ti.orgs.On("CreateOrganizationMembership", mock.Anything, "user_01INVITEE", authCtx.ActiveOrganizationID, authz.SystemRoleMember).Return(&thirdpartyworkos.Member{ID: "membership_01TABS", RoleSlugs: []string{authz.SystemRoleMember}}, nil).Once()

	// Two tabs in one browser, both loaded before either response's cookie
	// was stored. The browser then holds both cookies.
	first := getInviteConfirmation(t, ti, rawToken)
	second := getInviteConfirmation(t, ti, rawToken)
	firstBinding := inviteConfirmationCookie(first)
	secondBinding := inviteConfirmationCookie(second)
	require.NotNil(t, firstBinding)
	require.NotNil(t, secondBinding)
	require.NotEqual(t, firstBinding.Name, secondBinding.Name, "each confirmation has its own cookie")

	recorder := postInviteConfirmation(t, ti, rawToken, inviteConfirmationNonce(t, first), secondBinding, firstBinding)

	require.Equal(t, http.StatusSeeOther, recorder.Code)
	require.NotNil(t, responseCookie(recorder, constants.SessionCookie))
	cleared := responseCookie(recorder, firstBinding.Name)
	require.NotNil(t, cleared)
	require.Negative(t, cleared.MaxAge, "only the submitted confirmation's cookie is cleared")
	require.Nil(t, responseCookie(recorder, secondBinding.Name))
	storedInvite, err := orgrepo.New(ti.conn).GetInvitationByID(ctx, invite.ID)
	require.NoError(t, err)
	require.Equal(t, "accepted", storedInvite.State)
}

func TestInviteCallback_RevokedSessionDoesNotBlockConfirmation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)
	rawToken, _ := seedInviteCallbackInvite(t, ctx, ti, "confirm-revoked-session", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)
	seedInviteeUser(t, ctx, ti)

	// The epoch lives in Redis shared by parallel tests, so the signed-out
	// user is unique to this test.
	revokedUserID := "user_" + uuid.NewString()
	seedInviteeUserIdentity(t, ctx, ti, revokedUserID, "signed-out@example.test")
	revokedSessionID := uuid.NewString()
	require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sessions.Session{
		SessionID:             revokedSessionID,
		UserID:                revokedUserID,
		ActiveOrganizationID:  authCtx.ActiveOrganizationID,
		WorkOSSessionID:       "",
		ImpersonatorEmail:     "",
		SupportOrganizationID: "",
	}, time.Now().Add(-time.Minute)))
	require.NoError(t, ti.sessionManager.RaiseUserEpoch(ctx, revokedUserID, time.Now()))

	page := getInviteConfirmation(t, ti, rawToken, &http.Cookie{Name: constants.SessionCookie, Value: revokedSessionID})

	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), `method="post"`, "a session ended by signing out everywhere does not block joining")
}

func TestInviteCallback_ConflictPageLinksToTheRequestHostsDashboard(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx := requireAuthContext(t, ctx)
	require.NotNil(t, authCtx.Email)
	rawToken, _ := seedInviteCallbackInvite(t, ctx, ti, "confirm-platform-host", authCtx.ActiveOrganizationID, authCtx.UserID, authz.SystemRoleMember)

	signedInSessionID := uuid.NewString()
	require.NoError(t, ti.sessionManager.StoreSession(ctx, sessions.Session{
		SessionID:             signedInSessionID,
		UserID:                authCtx.UserID,
		ActiveOrganizationID:  authCtx.ActiveOrganizationID,
		WorkOSSessionID:       "",
		ImpersonatorEmail:     "",
		SupportOrganizationID: "",
	}))

	req := httptest.NewRequest(http.MethodGet, testPlatformHost+inviteCallbackURL+"?invite_token="+url.QueryEscape(rawToken), nil)
	page := serveInviteRequest(ti, req, []*http.Cookie{{Name: constants.SessionCookie, Value: signedInSessionID}})

	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), *authCtx.Email)
	require.Contains(t, page.Body.String(), `href="`+testPlatformHost+`"`)
	require.NotContains(t, page.Body.String(), "localhost:5173")
}

func requireInviteConfirmationRefused(t *testing.T, ctx context.Context, ti *testInstance, recorder *httptest.ResponseRecorder, inviteID uuid.UUID) {
	t.Helper()

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), "Open the invitation link from your email again")
	require.NotContains(t, recorder.Body.String(), `method="post"`)
	require.Nil(t, responseCookie(recorder, constants.SessionCookie))
	storedInvite, err := orgrepo.New(ti.conn).GetInvitationByID(ctx, inviteID)
	require.NoError(t, err)
	require.Equal(t, "pending", storedInvite.State)
}

func getInviteConfirmation(t *testing.T, ti *testInstance, rawToken string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, inviteCallbackURL+"?invite_token="+url.QueryEscape(rawToken), nil)
	return serveInviteRequest(ti, req, cookies)
}

func postInviteConfirmation(t *testing.T, ti *testInstance, rawToken, nonce string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	form := url.Values{"invite_token": {rawToken}}
	if nonce != "" {
		form.Set("nonce", nonce)
	}
	req := httptest.NewRequest(http.MethodPost, inviteCallbackURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return serveInviteRequest(ti, req, cookies)
}

func serveInviteRequest(ti *testInstance, req *http.Request, cookies []*http.Cookie) *httptest.ResponseRecorder {
	for _, cookie := range cookies {
		if cookie != nil {
			req.AddCookie(cookie)
		}
	}
	mux := goahttp.NewMuxer()
	organizations.Attach(mux, ti.service)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)
	return recorder
}

func inviteConfirmationNonce(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()

	match := inviteConfirmationNoncePattern.FindStringSubmatch(recorder.Body.String())
	require.Len(t, match, 2, "confirmation page carries a nonce")
	return match[1]
}

// inviteConfirmationCookie returns the binding cookie a confirmation page
// set, or nil.
func inviteConfirmationCookie(recorder *httptest.ResponseRecorder) *http.Cookie {
	for _, cookie := range recorder.Result().Cookies() {
		if strings.HasPrefix(cookie.Name, organizations.InviteConfirmationCookiePrefix) && cookie.MaxAge > 0 {
			return cookie
		}
	}
	return nil
}

func responseCookie(recorder *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}
