package mcp

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
)

// hopBrowser models host-only cookies: a request carries only the cookies set
// on responses from its own host.
type hopBrowser map[string][]*http.Cookie

func (b hopBrowser) request(target string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for _, c := range b[req.URL.Host] {
		req.AddCookie(c)
	}
	return req
}

func (b hopBrowser) keep(host string, w *httptest.ResponseRecorder) {
	b[host] = append(b[host], w.Result().Cookies()...)
}

// get serves target with the bind handler and returns the redirect location.
func (b hopBrowser) get(t *testing.T, s *Service, target string) (string, error) {
	t.Helper()
	req := b.request(target)
	w := httptest.NewRecorder()
	if err := s.HandleRemoteLoginBind(w, req); err != nil {
		require.Empty(t, w.Header().Get("Location"))
		require.Empty(t, w.Result().Cookies())
		return "", err
	}
	require.Equal(t, http.StatusFound, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"))
	b.keep(req.URL.Host, w)
	return w.Header().Get("Location"), nil
}

type hopFixture struct {
	s       *Service
	parent  AuthnChallengeState
	owner   hopBrowser
	remotes []remotesessions.RemoteLoginState
}

// newHopFixture is a federated consent challenge whose callback cookie lives
// on the server URL host (gram.example), held by the owner browser.
func newHopFixture(t *testing.T) *hopFixture {
	t.Helper()
	s := browserTestService(t)
	parent := browserTestState()
	parent.Browser.OriginHash = sha256Hex("owner-browser")
	parent.Browser.CallbackHash = parent.Browser.OriginHash
	require.NoError(t, s.authnChallengeCache.Store(t.Context(), parent))
	owner := hopBrowser{"gram.example": {federatedBrowserCookie(parent.Browser.CookieID, "owner-browser", 600)}}
	return &hopFixture{s: s, parent: parent, owner: owner, remotes: nil}
}

// start mints a remote login the way ChallengeManager.BuildAuthorizationUrl
// does: the remote state copies the parent's browser binding.
func (f *hopFixture) start(t *testing.T, callbackOrigin string) (string, bool, remotesessions.RemoteLoginState) {
	t.Helper()
	origin, err := url.Parse(callbackOrigin)
	require.NoError(t, err)
	var remote remotesessions.RemoteLoginState
	target, hop, err := f.s.startRemoteLogin(t.Context(), f.parent, origin, "", remotesessions.ParentChallenge{ID: f.parent.ID, Subject: f.parent.Subject, UserSessionIssuerID: f.parent.UserSessionIssuerID}, func(p remotesessions.ParentChallenge) (string, error) {
		remote = remotesessions.RemoteLoginState{ID: uuid.NewString(), ParentChallengeID: p.ID, Subject: p.Subject, UserSessionIssuerID: p.UserSessionIssuerID, BrowserCookieID: p.BrowserCookieID, BrowserHash: p.BrowserHash}
		require.NoError(t, f.s.remoteLoginCache.Store(t.Context(), remote))
		return "https://idp.example/authorize?state=" + remote.ID, nil
	})
	require.NoError(t, err)
	return target, hop, remote
}

func remoteCallback(remote remotesessions.RemoteLoginState, host string) string {
	return "https://" + host + "/mcp/remote_login_callback?state=" + remote.ID + "&code=code"
}

func TestRemoteLoginHop_FederatedLoginOnOtherCallbackHost(t *testing.T) {
	t.Parallel()
	f := newHopFixture(t)

	bind, hop, remote := f.start(t, "https://ai.example")
	require.True(t, hop)
	require.NotEmpty(t, remote.BrowserHash)
	bindURL, err := url.Parse(bind)
	require.NoError(t, err)
	require.Equal(t, "ai.example", bindURL.Host)
	require.Equal(t, remoteLoginBindPath, bindURL.Path)
	require.NotContains(t, bind, remote.ID, "the upstream state must not leak before the browser is proven")

	confirm, err := f.owner.get(t, f.s, bind)
	require.NoError(t, err)
	confirmURL, err := url.Parse(confirm)
	require.NoError(t, err)
	require.Equal(t, "gram.example", confirmURL.Host)
	require.Equal(t, remoteLoginBindPath, confirmURL.Path)
	require.NotEqual(t, bindURL.Query().Get("state"), confirmURL.Query().Get("state"), "each stop rotates the one-time id")
	require.Len(t, f.owner["ai.example"], 1, "the bind stop sets a cookie on the callback host")

	upstream, err := f.owner.get(t, f.s, confirm)
	require.NoError(t, err)
	require.Equal(t, "https://idp.example/authorize?state="+remote.ID, upstream)

	require.NoError(t, f.s.validateRemoteLoginBrowser(f.owner.request(remoteCallback(remote, "ai.example"))))
	_, err = f.s.remoteLoginCache.Get(t.Context(), "remoteLogin:"+remote.ID)
	require.NoError(t, err, "validation must not consume the remote state")
}

func TestRemoteLoginHop_CallbackWithoutBindIsRejected(t *testing.T) {
	t.Parallel()
	f := newHopFixture(t)
	_, hop, remote := f.start(t, "https://ai.example")
	require.True(t, hop)

	// The browser skipped the bind stop, so it holds no cookie on the callback host.
	err := f.s.HandleRemoteLoginCallback(httptest.NewRecorder(), f.owner.request(remoteCallback(remote, "ai.example")))
	require.ErrorContains(t, err, "invalid remote login browser binding")

	// Even the server-host callback cookie cannot stand in for the bind cookie.
	transferred := f.owner.request(remoteCallback(remote, "ai.example"))
	transferred.AddCookie(f.owner["gram.example"][0])
	require.Error(t, f.s.validateRemoteLoginBrowser(transferred))
	_, err = f.s.remoteLoginCache.Get(t.Context(), "remoteLogin:"+remote.ID)
	require.NoError(t, err)
}

func TestRemoteLoginHop_CopiedBindLinkNeverReachesUpstream(t *testing.T) {
	t.Parallel()
	f := newHopFixture(t)
	bind, hop, remote := f.start(t, "https://ai.example")
	require.True(t, hop)

	attacker := hopBrowser{}
	confirm, err := attacker.get(t, f.s, bind)
	require.NoError(t, err)
	_, err = attacker.get(t, f.s, confirm)
	require.ErrorContains(t, err, "invalid remote login browser")
	require.Error(t, f.s.validateRemoteLoginBrowser(attacker.request(remoteCallback(remote, "ai.example"))))

	// Binding still consumes its own stop, even if the confirmation is rejected.
	_, err = f.owner.get(t, f.s, bind)
	require.ErrorContains(t, err, "expired")
}

func TestRemoteLoginHop_RejectedConsentConfirmationRemainsUsable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ port, browserPort string }{{":443", ""}, {":0443", ""}, {":08443", ":8443"}} {
		t.Run(tc.port, func(t *testing.T) {
			t.Parallel()
			const consentOrigin = "https://consent.example"
			const authorizationURL = "https://idp.example/authorize"
			s := browserTestService(t)
			parent := browserTestState()
			cookie, err := bindConsentBrowser(&parent, consentOrigin, parent.CreatedAt)
			require.NoError(t, err)
			require.NoError(t, s.authnChallengeCache.Store(t.Context(), parent))
			owner := hopBrowser{"consent.example": {cookie}}

			callbackOrigin, err := url.Parse("https://callback.example")
			require.NoError(t, err)
			consentURL := consentOrigin + tc.port + "/mcp/example/connect?state=" + parent.ID
			bind, hopped, err := s.startRemoteLogin(t.Context(), parent, callbackOrigin, consentURL, remotesessions.ParentChallenge{ID: parent.ID}, func(remotesessions.ParentChallenge) (string, error) {
				return authorizationURL, nil
			})
			require.NoError(t, err)
			require.True(t, hopped)
			confirmURL, err := owner.get(t, s, bind)
			require.NoError(t, err)
			confirm := owner.request(confirmURL)
			confirm.Host = "consent.example" + tc.browserPort
			confirm.AddCookie(cookie)
			confirmID := confirm.URL.Query().Get(remoteLoginConfirmParam)
			require.NotEmpty(t, confirmID)

			otherParent := parent
			otherParent.ID = uuid.NewString()
			refused := httptest.NewRecorder()
			require.ErrorContains(t, s.continueRemoteLoginHop(refused, confirm, confirmID, &otherParent), "invalid remote login handoff")
			require.Empty(t, refused.Header().Get("Location"))
			wrongRoute := owner.request(consentOrigin + remoteLoginBindPath + "?state=" + confirmID)
			require.ErrorContains(t, s.HandleRemoteLoginBind(refused, wrongRoute), "invalid remote login handoff")
			require.Empty(t, refused.Header().Get("Location"))
			noProof := httptest.NewRequest(http.MethodGet, confirmURL, nil)
			require.ErrorContains(t, s.continueRemoteLoginHop(refused, noProof, confirmID, &parent), "invalid remote login browser")
			require.Empty(t, refused.Header().Get("Location"))

			wrongPort := confirm.Clone(t.Context())
			wrongPort.Host = "consent.example:9443"
			require.ErrorContains(t, s.continueRemoteLoginHop(refused, wrongPort, confirmID, &parent), "invalid remote login handoff")
			confirmed := httptest.NewRecorder()
			require.NoError(t, s.continueRemoteLoginHop(confirmed, confirm, confirmID, &parent))
			require.Equal(t, authorizationURL, confirmed.Header().Get("Location"))
			require.ErrorContains(t, s.continueRemoteLoginHop(httptest.NewRecorder(), confirm, confirmID, &parent), "expired")
		})
	}
}

func TestRemoteLoginHop_StopsAreSingleUse(t *testing.T) {
	t.Parallel()
	f := newHopFixture(t)
	bind, _, remote := f.start(t, "https://ai.example")

	confirm, err := f.owner.get(t, f.s, bind)
	require.NoError(t, err)
	_, err = f.owner.get(t, f.s, bind)
	require.ErrorContains(t, err, "expired", "a consumed bind id is rejected")
	require.Error(t, f.s.validateRemoteLoginBrowser(f.owner.request(remoteCallback(remote, "ai.example"))), "the callback needs the confirm stop too")

	_, err = f.owner.get(t, f.s, confirm)
	require.NoError(t, err)
	_, err = f.owner.get(t, f.s, confirm)
	require.ErrorContains(t, err, "expired", "a consumed confirm id is rejected")

	// The confirmation marker is not addressable as a stop.
	_, err = f.owner.get(t, f.s, "https://gram.example"+remoteLoginBindPath+"?state="+remoteLoginHopConfirmedID(remote.BrowserCookieID))
	require.ErrorContains(t, err, "expired")
	require.NoError(t, f.s.validateRemoteLoginBrowser(f.owner.request(remoteCallback(remote, "ai.example"))))
}

func TestRemoteLoginHop_SameHostClientIsUnchanged(t *testing.T) {
	t.Parallel()
	f := newHopFixture(t)

	target, hop, remote := f.start(t, "https://gram.example")
	require.False(t, hop)
	require.Equal(t, "https://idp.example/authorize?state="+remote.ID, target)
	require.Empty(t, remote.BrowserCookieID)
	require.Empty(t, remote.BrowserHash)
	require.NoError(t, f.s.validateRemoteLoginBrowser(f.owner.request(remoteCallback(remote, "gram.example"))))
}

func TestRemoteLoginHop_UnboundThirdPartyParentCannotFinish(t *testing.T) {
	t.Parallel()
	f := newHopFixture(t)
	f.parent.Browser = nil
	require.NoError(t, f.s.authnChallengeCache.Store(t.Context(), f.parent))

	target, hop, remote := f.start(t, "https://ai.example")
	require.False(t, hop)
	require.Equal(t, "https://idp.example/authorize?state="+remote.ID, target)
	require.Empty(t, remote.BrowserHash)
	require.ErrorContains(t, f.s.validateRemoteLoginBrowser(hopBrowser{}.request(remoteCallback(remote, "ai.example"))), "invalid remote login browser binding")
}

// newPinnedHopFixture pins the outbound origin to app.example while the server
// URL is gram.example. The IdP callback, and so the parent challenge's callback
// cookie, lives on the pinned host.
func newPinnedHopFixture(t *testing.T) *hopFixture {
	t.Helper()
	f := newHopFixture(t)
	outbound, err := url.Parse("https://app.example")
	require.NoError(t, err)
	f.s.SetCallbackOrigins(remotesessions.CallbackOrigins{Outbound: outbound, Registration: nil})
	f.owner = hopBrowser{"app.example": {federatedBrowserCookie(f.parent.Browser.CookieID, "owner-browser", 600)}}
	return f
}

func TestRemoteLoginHop_PinnedOutboundClientNeedsNoHop(t *testing.T) {
	t.Parallel()
	f := newPinnedHopFixture(t)

	target, hop, remote := f.start(t, "https://app.example")
	require.False(t, hop, "a client on the IdP callback host shares its cookie")
	require.Equal(t, "https://idp.example/authorize?state="+remote.ID, target)
	require.Empty(t, remote.BrowserHash)
	require.NoError(t, f.s.validateRemoteLoginBrowser(f.owner.request(remoteCallback(remote, "app.example"))))
}

func TestRemoteLoginHop_ServerURLClientHopsToPinnedCallbackHost(t *testing.T) {
	t.Parallel()
	f := newPinnedHopFixture(t)

	bind, hop, remote := f.start(t, "https://gram.example")
	require.True(t, hop, "the server URL host no longer holds the callback cookie")
	bindURL, err := url.Parse(bind)
	require.NoError(t, err)
	require.Equal(t, "gram.example", bindURL.Host)

	confirm, err := f.owner.get(t, f.s, bind)
	require.NoError(t, err)
	confirmURL, err := url.Parse(confirm)
	require.NoError(t, err)
	require.Equal(t, "app.example", confirmURL.Host, "the confirm stop runs where the callback cookie lives")

	upstream, err := f.owner.get(t, f.s, confirm)
	require.NoError(t, err)
	require.Equal(t, "https://idp.example/authorize?state="+remote.ID, upstream)
	require.NoError(t, f.s.validateRemoteLoginBrowser(f.owner.request(remoteCallback(remote, "gram.example"))))
}

// The hop follows the callback origin the challenge was minted with, not this
// replica's outbound origin: a trusted client's recorded callback host holds
// the cookie even though the outbound origin is app.example.
func TestRemoteLoginHop_FollowsRecordedCallbackOrigin(t *testing.T) {
	t.Parallel()
	f := newPinnedHopFixture(t)
	f.parent.Browser.CallbackOrigin = "https://reg.example"
	require.NoError(t, f.s.authnChallengeCache.Store(t.Context(), f.parent))
	f.owner = hopBrowser{"reg.example": {federatedBrowserCookie(f.parent.Browser.CookieID, "owner-browser", 600)}}

	target, hop, remote := f.start(t, "https://reg.example")
	require.False(t, hop, "a client on the recorded callback host shares its cookie")
	require.Equal(t, "https://idp.example/authorize?state="+remote.ID, target)
	require.NoError(t, f.s.validateRemoteLoginBrowser(f.owner.request(remoteCallback(remote, "reg.example"))))

	bind, hop, remote := f.start(t, "https://app.example")
	require.True(t, hop, "the outbound origin does not hold this challenge's cookie")
	confirm, err := f.owner.get(t, f.s, bind)
	require.NoError(t, err)
	confirmURL, err := url.Parse(confirm)
	require.NoError(t, err)
	require.Equal(t, "reg.example", confirmURL.Host)
	upstream, err := f.owner.get(t, f.s, confirm)
	require.NoError(t, err)
	require.Equal(t, "https://idp.example/authorize?state="+remote.ID, upstream)
	require.NoError(t, f.s.validateRemoteLoginBrowser(f.owner.request(remoteCallback(remote, "app.example"))))
}

func TestRemoteLoginHop_RefusedOnCustomDomain(t *testing.T) {
	t.Parallel()
	f := newHopFixture(t)
	bind, _, _ := f.start(t, "https://ai.example")

	req := f.owner.request(bind)
	req = req.WithContext(requestorigin.WithContext(req.Context(), requestorigin.Origin{Surface: requestorigin.SurfaceCustomDomain, BaseURL: "https://ai.example"}))
	require.ErrorContains(t, f.s.HandleRemoteLoginBind(httptest.NewRecorder(), req), "not found")
	_, err := f.owner.get(t, f.s, bind)
	require.NoError(t, err, "a refused request must not consume the hop")
}
