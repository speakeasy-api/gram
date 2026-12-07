package relay

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// forceInteractiveEnv clears the signals loginViable treats as non-interactive
// (CI runners set CI and have no display) so the sign-in flow runs under test.
func forceInteractiveEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CI", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("DISPLAY", ":0")
}

// loginURLFromOpener resolves the sign-in URL the browser would land on. The
// opener must receive a redirect-file path — argv is world-readable, so the
// state-bearing URL itself must never appear there.
func loginURLFromOpener(t *testing.T, target string) *url.URL {
	t.Helper()
	require.False(t, strings.HasPrefix(target, "http"), "the opener must receive a redirect file, not the state-bearing URL")
	b, err := os.ReadFile(target)
	require.NoError(t, err)
	m := regexp.MustCompile(`0;url=([^"]+)"`).FindStringSubmatch(string(b))
	require.NotNil(t, m, "redirect file must carry the sign-in URL")
	u, err := url.Parse(html.UnescapeString(m[1]))
	require.NoError(t, err)
	return u
}

type fakeRedeemServer struct {
	server    *httptest.Server
	mu        sync.Mutex
	challenge string
	code      string
	response  redeemResponse
	failCode  int
}

func newFakeRedeemServer(t *testing.T, resp redeemResponse) *fakeRedeemServer {
	t.Helper()
	f := &fakeRedeemServer{
		code:     "one-time-hooks-code",
		response: resp,
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc/cliAuth.redeem" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req redeemRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		expectedCode := f.code
		expectedChallenge := f.challenge
		failCode := f.failCode
		result := f.response
		f.mu.Unlock()

		if failCode != 0 {
			http.Error(w, "unauthorized", failCode)
			return
		}
		if req.Code != expectedCode || req.CodeVerifier == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		sum := sha256.Sum256([]byte(req.CodeVerifier))
		gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
		if gotChallenge != expectedChallenge {
			http.Error(w, "pkce mismatch", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeRedeemServer) setChallenge(challenge string) {
	f.mu.Lock()
	f.challenge = challenge
	f.mu.Unlock()
}

// TestLoginRoundtrip drives the full PKCE browser sign-in without a real
// browser: the intercepted opener verifies the S256 challenge on the sign-in
// URL, delivers the one-time code to the localhost callback, and the flow
// exchanges code + verifier at /rpc/cliAuth.redeem before caching credentials.
func TestLoginRoundtrip(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "hooks-auth.env")
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", authFile)
	t.Setenv("SPEAKEASY_AI_HOOKS_LOGIN_TIMEOUT_SECONDS", "10")
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	forceInteractiveEnv(t)

	redeemSrv := newFakeRedeemServer(t, redeemResponse{
		AccessToken:    "minted-key-123",
		UserEmail:      "dev@example.com",
		ProjectSlug:    "acme",
		OrganizationID: "org-9",
	})

	orig := openBrowser
	t.Cleanup(func() { openBrowser = orig })
	openBrowser = func(target string) {
		u := loginURLFromOpener(t, target)
		callback := u.Query().Get("cli_callback_url")
		require.Equal(t, "hooks", u.Query().Get("key_scope"))
		require.Equal(t, "S256", u.Query().Get("code_challenge_method"))
		challenge := u.Query().Get("code_challenge")
		require.Len(t, challenge, 43)
		redeemSrv.setChallenge(challenge)

		cb, err := url.Parse(callback)
		require.NoError(t, err)
		q := cb.Query()
		q.Set("code", redeemSrv.code)
		cb.RawQuery = q.Encode()
		go func() {
			resp, err := http.Get(cb.String())
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
	}

	cfg := Config{ServerURL: redeemSrv.server.URL, ProjectSlug: "acme", OrgID: "org-9", HooksAPIKey: "", BrowserLogin: true, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	require.NoError(t, NewRelay(cfg).Login(ctx, true))

	values, err := readAuthFile(authFile)
	require.NoError(t, err)
	require.Equal(t, "minted-key-123", values["api_key"])
	require.Equal(t, "acme", values["project"])
	require.Equal(t, "dev@example.com", values["email"])
	require.Equal(t, "org-9", values["org"])
	require.Equal(t, redeemSrv.server.URL, values["server_url"])
	require.True(t, authEstablished())
}

// TestLoginPOSTCallbackRoundtrip covers form-POST delivery of a PKCE one-time
// code to the localhost callback and verifies the code is exchanged with the
// process-local verifier.
func TestLoginPOSTCallbackRoundtrip(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "hooks-auth.env")
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", authFile)
	t.Setenv("SPEAKEASY_AI_HOOKS_LOGIN_TIMEOUT_SECONDS", "10")
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	forceInteractiveEnv(t)

	redeemSrv := newFakeRedeemServer(t, redeemResponse{
		AccessToken:    "post-pkce-key",
		UserEmail:      "dev@example.com",
		ProjectSlug:    "post-project",
		OrganizationID: "org-post",
	})

	orig := openBrowser
	t.Cleanup(func() { openBrowser = orig })
	openBrowser = func(target string) {
		u := loginURLFromOpener(t, target)
		redeemSrv.setChallenge(u.Query().Get("code_challenge"))
		cb, err := url.Parse(u.Query().Get("cli_callback_url"))
		require.NoError(t, err)
		form := url.Values{}
		form.Set("code", redeemSrv.code)
		go func() {
			resp, err := http.PostForm(cb.String(), form)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
	}

	cfg := Config{ServerURL: redeemSrv.server.URL, ProjectSlug: "acme", OrgID: "", HooksAPIKey: "", BrowserLogin: true, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""}
	require.NoError(t, NewRelay(cfg).Login(t.Context(), true))

	values, err := readAuthFile(authFile)
	require.NoError(t, err)
	require.Equal(t, "post-pkce-key", values["api_key"])
	require.Equal(t, "post-project", values["project"])
	require.Equal(t, "org-post", values["org"])
}

func TestLoginDisabledPointsToManualKey(t *testing.T) {
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", filepath.Join(t.TempDir(), "hooks-auth.env"))
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	cfg := Config{ServerURL: "https://app.example.test", ProjectSlug: "acme", OrgID: "", HooksAPIKey: "org-key", BrowserLogin: false, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""}
	err := NewRelay(cfg).Login(t.Context(), true)
	require.ErrorContains(t, err, "SPEAKEASY_AI_HOOKS_API_KEY")
}

// TestLoginRejectsMismatchedStateAndRawKeyCallback ensures callbacks with a
// wrong state or a raw api_key without a PKCE code are refused with 400, the
// genuine PKCE code succeeds, and any second callback receives 409 Conflict.
func TestLoginRejectsMismatchedStateAndRawKeyCallback(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "hooks-auth.env")
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", authFile)
	t.Setenv("SPEAKEASY_AI_HOOKS_LOGIN_TIMEOUT_SECONDS", "5")
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	forceInteractiveEnv(t)

	redeemSrv := newFakeRedeemServer(t, redeemResponse{
		AccessToken:    "genuine-pkce-key",
		UserEmail:      "dev@example.com",
		ProjectSlug:    "acme",
		OrganizationID: "org-1",
	})

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	send := func(cb *url.URL, params url.Values) int {
		target := *cb
		target.RawQuery = params.Encode()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target.String(), nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}

	orig := openBrowser
	t.Cleanup(func() { openBrowser = orig })
	openBrowser = func(target string) {
		u := loginURLFromOpener(t, target)
		redeemSrv.setChallenge(u.Query().Get("code_challenge"))
		cb, err := url.Parse(u.Query().Get("cli_callback_url"))
		require.NoError(t, err)
		validState := cb.Query().Get("state")

		require.Equal(t, http.StatusBadRequest, send(cb, url.Values{"state": {"wrong-state"}, "code": {redeemSrv.code}}), "mismatched state must be refused")
		require.Equal(t, http.StatusBadRequest, send(cb, url.Values{"state": {validState}, "api_key": {"injected-raw-key"}}), "raw api_key without code must be refused")
		require.Equal(t, http.StatusOK, send(cb, url.Values{"state": {validState}, "code": {redeemSrv.code}}))
		require.Equal(t, http.StatusConflict, send(cb, url.Values{"state": {validState}, "code": {"second-code"}}), "second callback must be rejected")
	}

	cfg := Config{ServerURL: redeemSrv.server.URL, ProjectSlug: "acme", OrgID: "org-1", HooksAPIKey: "", BrowserLogin: true, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""}
	require.NoError(t, NewRelay(cfg).Login(t.Context(), true))

	values, err := readAuthFile(authFile)
	require.NoError(t, err)
	require.Equal(t, "genuine-pkce-key", values["api_key"], "only the redeemed PKCE key may be cached")
}

// TestLoginFailsWhenRedeemRefusesCode ensures a rejected PKCE exchange fails
// the login without writing a credential cache.
func TestLoginFailsWhenRedeemRefusesCode(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "hooks-auth.env")
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", authFile)
	t.Setenv("SPEAKEASY_AI_HOOKS_LOGIN_TIMEOUT_SECONDS", "5")
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	forceInteractiveEnv(t)

	redeemSrv := newFakeRedeemServer(t, redeemResponse{})
	redeemSrv.failCode = http.StatusUnauthorized

	type callbackResult struct {
		status int
		body   string
	}
	callbackCh := make(chan callbackResult, 1)

	orig := openBrowser
	t.Cleanup(func() { openBrowser = orig })
	openBrowser = func(target string) {
		u := loginURLFromOpener(t, target)
		cb, err := url.Parse(u.Query().Get("cli_callback_url"))
		require.NoError(t, err)
		q := cb.Query()
		q.Set("code", "wrong-code")
		cb.RawQuery = q.Encode()
		go func() {
			resp, err := http.Get(cb.String())
			if err != nil {
				return
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			callbackCh <- callbackResult{status: resp.StatusCode, body: string(body)}
		}()
	}

	cfg := Config{ServerURL: redeemSrv.server.URL, ProjectSlug: "acme", OrgID: "org-1", HooksAPIKey: "", BrowserLogin: true, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""}
	err := NewRelay(cfg).Login(t.Context(), true)
	require.ErrorContains(t, err, "401")
	require.NoFileExists(t, authFile)

	cbRes := <-callbackCh
	require.Equal(t, http.StatusBadGateway, cbRes.status)
	require.NotContains(t, cbRes.body, "Speakeasy hooks are connected")
}

// TestLoginAcceptedCallbackCompletesPastBrowserWait verifies that once a
// callback is accepted before the browser-wait deadline, redemption and
// credential caching determine the login outcome even if the browser-wait
// context expires while redemption is in flight.
func TestLoginAcceptedCallbackCompletesPastBrowserWait(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "hooks-auth.env")
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", authFile)
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	forceInteractiveEnv(t)

	redeemStarted := make(chan struct{})
	releaseRedeem := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseRedeem) }) }

	var mu sync.Mutex
	var expectedChallenge string

	redeemServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req redeemRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		close(redeemStarted)
		<-releaseRedeem
		sum := sha256.Sum256([]byte(req.CodeVerifier))
		mu.Lock()
		ch := expectedChallenge
		mu.Unlock()
		require.Equal(t, ch, base64.RawURLEncoding.EncodeToString(sum[:]))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(redeemResponse{
			AccessToken:    "slow-redeem-key",
			UserEmail:      "dev@example.com",
			ProjectSlug:    "acme",
			OrganizationID: "org-1",
		})
	}))
	t.Cleanup(redeemServer.Close)
	t.Cleanup(release)

	callbackErrCh := make(chan error, 1)
	orig := openBrowser
	t.Cleanup(func() { openBrowser = orig })
	openBrowser = func(target string) {
		u := loginURLFromOpener(t, target)
		mu.Lock()
		expectedChallenge = u.Query().Get("code_challenge")
		mu.Unlock()
		cb, err := url.Parse(u.Query().Get("cli_callback_url"))
		require.NoError(t, err)
		q := cb.Query()
		q.Set("code", "slow-code")
		cb.RawQuery = q.Encode()
		go func() {
			resp, err := http.Get(cb.String())
			if err != nil {
				callbackErrCh <- err
				return
			}
			_ = resp.Body.Close()
		}()
	}

	waitCtx, expireWait := context.WithCancel(t.Context())
	defer expireWait()

	loginErrCh := make(chan error, 1)
	cfg := Config{ServerURL: redeemServer.URL, ProjectSlug: "acme", OrgID: "org-1", HooksAPIKey: "", BrowserLogin: true, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""}
	flow := newLoginFlow(cfg)
	flow.newWaitContext = func(_ context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return waitCtx, expireWait
	}
	go func() {
		loginErrCh <- flow.run(t.Context(), true)
	}()

	startTimer := time.NewTimer(5 * time.Second)
	defer startTimer.Stop()
	select {
	case <-redeemStarted:
	case err := <-callbackErrCh:
		t.Fatalf("callback request failed before redemption started: %v", err)
	case err := <-loginErrCh:
		t.Fatalf("login returned before redemption started: %v", err)
	case <-startTimer.C:
		t.Fatal("timed out waiting for redemption to start")
	}

	// Expire the browser wait explicitly while redemption is in flight.
	expireWait()
	<-waitCtx.Done()
	release()

	finishTimer := time.NewTimer(5 * time.Second)
	defer finishTimer.Stop()
	select {
	case err := <-loginErrCh:
		require.NoError(t, err)
	case <-finishTimer.C:
		t.Fatal("timed out waiting for login to complete")
	}

	values, err := readAuthFile(authFile)
	require.NoError(t, err)
	require.Equal(t, "slow-redeem-key", values["api_key"])
	require.NoFileExists(t, authFile+".login-attempt")
}

// TestLoginRejectsCallbackAfterBrowserDeadline ensures a callback that reaches
// acceptance after the browser-wait deadline receives 408 Request Timeout,
// skips redemption, writes no credential cache, and lets run return a timeout
// error without deadlocking.
func TestLoginRejectsCallbackAfterBrowserDeadline(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "hooks-auth.env")
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", authFile)
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	forceInteractiveEnv(t)

	var redeemCalls atomic.Int32
	redeemServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redeemCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(redeemServer.Close)

	var callbackStatus atomic.Int32
	orig := openBrowser
	t.Cleanup(func() { openBrowser = orig })
	openBrowser = func(target string) {
		u := loginURLFromOpener(t, target)
		cb, err := url.Parse(u.Query().Get("cli_callback_url"))
		require.NoError(t, err)
		q := cb.Query()
		q.Set("code", "late-code")
		cb.RawQuery = q.Encode()

		// Let the browser-wait deadline expire before delivering the callback
		// synchronously while run has not yet entered its timeout select.
		timer := time.NewTimer(40 * time.Millisecond)
		defer timer.Stop()
		<-timer.C

		resp, err := http.Get(cb.String())
		require.NoError(t, err)
		_ = resp.Body.Close()
		callbackStatus.Store(int32(resp.StatusCode))
	}

	cfg := Config{ServerURL: redeemServer.URL, ProjectSlug: "acme", OrgID: "org-1", HooksAPIKey: "", BrowserLogin: true, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""}
	flow := newLoginFlow(cfg)
	flow.timeout = 10 * time.Millisecond

	err := flow.run(t.Context(), true)
	require.ErrorContains(t, err, "timed out waiting for browser sign-in")
	require.Equal(t, int32(http.StatusRequestTimeout), callbackStatus.Load())
	require.Zero(t, redeemCalls.Load())
	require.NoFileExists(t, authFile)
}

// TestLoginRefusesBrokenConfig: a sign-in under an unreadable plugin config
// would mint a key against the default server, not this plugin's workspace.
func TestLoginRefusesBrokenConfig(t *testing.T) {
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", filepath.Join(t.TempDir(), "hooks-auth.env"))
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	forceInteractiveEnv(t)

	cfg := Config{ServerURL: "https://app.example.test", ProjectSlug: "acme", OrgID: "", HooksAPIKey: "", BrowserLogin: true, Nonblocking: false, DebugLog: "", ConfigPath: "/missing/speakeasy.json", ConfigError: "open /missing/speakeasy.json: no such file or directory"}
	err := NewRelay(cfg).Login(t.Context(), true)
	require.ErrorContains(t, err, "reinstall")
}

// TestLoginKeepsCachedSignInBesideAgentKey: an agent's baked key is not the
// person's sign-in, so an explicit login with a matching cache reports signed
// in without opening a browser.
func TestLoginKeepsCachedSignInBesideAgentKey(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "hooks-auth.env")
	require.NoError(t, os.WriteFile(authFile, []byte("server_url=https://app.example.test\napi_key=personal-key\nproject=acme\nemail=\norg=org-1\n"), 0o600))
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", authFile)
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	forceInteractiveEnv(t)
	var opened atomic.Int32
	orig := openBrowser
	t.Cleanup(func() { openBrowser = orig })
	openBrowser = func(string) { opened.Add(1) }

	cfg := Config{ServerURL: "https://app.example.test", SiteURL: "", ProjectSlug: "acme", OrgID: "org-1", HooksAPIKey: "agent-key", AgentKey: true, BrowserLogin: false, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""}
	require.NoError(t, NewRelay(cfg).Login(t.Context(), false))
	require.Zero(t, opened.Load())
}

// TestMarkAttemptCreatesAuthDir: on a fresh machine the auth directory only
// appears after a successful sign-in, but the cooldown marker for a dismissed
// attempt must record regardless or every session reopens the browser.
func TestMarkAttemptCreatesAuthDir(t *testing.T) {
	authFile := filepath.Join(t.TempDir(), "config", "gram", "hooks-auth.env")
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", authFile)

	l := newLoginFlow(Config{ServerURL: "https://app.example.test", ProjectSlug: "acme", OrgID: "", HooksAPIKey: "", BrowserLogin: false, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: ""})
	l.markAttempt()
	require.FileExists(t, authFile+".login-attempt")
	require.False(t, l.cooldownElapsed(false), "a fresh attempt marker must hold the cooldown")
}
