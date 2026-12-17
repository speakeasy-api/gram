package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultLoginTimeout  = 240 * time.Second
	defaultLoginCooldown = 6 * time.Hour

	pkceMethodS256 = "S256"

	// redeemTimeout bounds the one-shot PKCE code redemption HTTP request.
	redeemTimeout = 15 * time.Second

	// maxRedeemResponseBytes bounds the JSON response from cliAuth.redeem.
	maxRedeemResponseBytes = 64 << 10 // 64 KiB
)

// loginFlow runs the browser-based device sign-in: it serves a one-shot
// localhost callback, opens the Speakeasy dashboard with a PKCE S256
// challenge, exchanges the returned one-time code with its verifier via
// cliAuth.redeem, and caches the minted hooks key.
type loginFlow struct {
	cfg            Config
	timeout        time.Duration
	cooldown       time.Duration
	newWaitContext func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

type redeemRequest struct {
	Code         string `json:"code"`
	CodeVerifier string `json:"code_verifier"`
}

type redeemResponse struct {
	AccessToken    string `json:"access_token"`
	UserEmail      string `json:"user_email"`
	ProjectSlug    string `json:"project_slug"`
	OrganizationID string `json:"organization_id"`
}

func newLoginFlow(cfg Config) *loginFlow {
	return &loginFlow{
		cfg:      cfg,
		timeout:  envDuration("HOOKS_LOGIN_TIMEOUT_SECONDS", defaultLoginTimeout),
		cooldown: envDuration("HOOKS_LOGIN_COOLDOWN_SECONDS", defaultLoginCooldown),
	}
}

// tryInteractive runs a best-effort sign-in for the SessionStart preflight:
// guards and cooldown suppress it silently, and any failure is non-fatal.
func (l *loginFlow) tryInteractive(ctx context.Context) {
	// A token-command box authenticates as itself; a personal key minted by
	// sign-in would never be used, so don't prompt for one.
	if !l.cfg.BrowserLogin || l.cfg.ConfigError != "" || insecureServerURL(l.cfg.ServerURL) || tokenCommandConfigured() {
		return
	}
	if ok, _ := loginViable(); !ok {
		return
	}
	if !l.cooldownElapsed(loginForced()) {
		return
	}
	_ = l.run(ctx, loginForced())
}

// Run performs an explicit sign-in (the login subcommand). force re-mints even
// when a credential is already cached and bypasses the cooldown.
func (l *loginFlow) Run(ctx context.Context, force bool) error {
	// With the deployment identity unreadable, a sign-in would mint a key
	// against the default server instead of this plugin's workspace — and a
	// cache minted that way must not read as already signed in.
	if l.cfg.ConfigError != "" {
		return fmt.Errorf("cannot read plugin config at %q (%s); reinstall the Speakeasy hooks plugin", l.cfg.ConfigPath, l.cfg.ConfigError)
	}
	if tokenCommandConfigured() {
		return errors.New("this machine authenticates through the device agent's hooks token; sign-in is not used")
	}
	if l.cfg.WorkloadAuth {
		return errors.New("this plugin authenticates as the agent's workload through the sandbox's egress proxy; sign-in is not used")
	}
	// Only an env key or a cached sign-in counts as signed in. The baked key,
	// even an agent's key that outranks the cache, is not this person's.
	if _, cached := readCachedAuth(l.cfg); !force && (cached || Env("HOOKS_API_KEY") != "") {
		return nil
	}
	// A key minted for a plaintext non-loopback server would be refused by
	// every send; don't open a browser to it in the first place.
	if insecureServerURL(l.cfg.ServerURL) {
		return fmt.Errorf("refusing insecure Speakeasy server URL %q; use https:// (or an http://localhost dev server)", l.cfg.ServerURL)
	}
	if !l.cfg.BrowserLogin {
		return errors.New("browser sign-in is disabled for this organization; set SPEAKEASY_AI_HOOKS_API_KEY to a hooks-scoped key")
	}
	if ok, reason := loginViable(); !ok {
		return fmt.Errorf("browser sign-in is unavailable: %s", reason)
	}
	if force {
		forgetAuth()
	}
	return l.run(ctx, true)
}

// run serves the localhost callback, opens the browser with a PKCE challenge,
// waits for the dashboard to deliver a one-time code, and redeems it with the
// process-local PKCE verifier.
func (l *loginFlow) run(ctx context.Context, force bool) error {
	l.markAttempt()

	verifier, challenge, err := newPKCE()
	if err != nil {
		return fmt.Errorf("generate PKCE pair: %w", err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("open callback listener: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port

	state, err := randomToken()
	if err != nil {
		_ = listener.Close()
		return fmt.Errorf("generate state token: %w", err)
	}

	const (
		loginStateWaiting  int32 = 0
		loginStateAccepted int32 = 1
		loginStateTimedOut int32 = 2
	)

	var loginState atomic.Int32
	acceptedCh := make(chan struct{})
	doneCh := make(chan error, 1)
	sendOutcome := func(err error) {
		select {
		case doneCh <- err:
		default:
		}
	}
	waitCtxFactory := l.newWaitContext
	if waitCtxFactory == nil {
		waitCtxFactory = context.WithTimeout
	}
	waitCtx, cancel := waitCtxFactory(ctx, l.timeout)
	defer cancel()
	waitDeadline, hasWaitDeadline := waitCtx.Deadline()

	mux := http.NewServeMux()
	mux.HandleFunc("/gram-probe", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/callback", func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "invalid state", http.StatusBadRequest)
			return
		}
		if req.Method == http.MethodPost {
			req.Body = http.MaxBytesReader(w, req.Body, 16<<10)
		}
		if err := req.ParseForm(); err != nil {
			http.Error(w, "invalid callback", http.StatusBadRequest)
			return
		}
		code := strings.TrimSpace(req.Form.Get("code"))
		if code == "" {
			http.Error(w, "missing code", http.StatusBadRequest)
			return
		}
		if waitCtx.Err() != nil || (hasWaitDeadline && !time.Now().Before(waitDeadline)) {
			loginState.CompareAndSwap(loginStateWaiting, loginStateTimedOut)
			if loginState.Load() == loginStateAccepted {
				http.Error(w, "sign-in already completed", http.StatusConflict)
				return
			}
			http.Error(w, "sign-in timed out", http.StatusRequestTimeout)
			return
		}
		if !loginState.CompareAndSwap(loginStateWaiting, loginStateAccepted) {
			if loginState.Load() == loginStateTimedOut {
				http.Error(w, "sign-in timed out", http.StatusRequestTimeout)
				return
			}
			http.Error(w, "sign-in already completed", http.StatusConflict)
			return
		}
		close(acceptedCh)

		redeemCtx, redeemCancel := context.WithTimeout(ctx, redeemTimeout)
		defer redeemCancel()
		redeemed, err := l.redeemCode(redeemCtx, code, verifier)
		if err != nil {
			http.Error(w, "Speakeasy hooks sign-in failed. Return to your terminal and try again.", http.StatusBadGateway)
			sendOutcome(fmt.Errorf("redeem login code: %w", err))
			return
		}
		c := creds{
			ServerURL: l.cfg.ServerURL,
			APIKey:    redeemed.AccessToken,
			Project:   firstNonEmpty(redeemed.ProjectSlug, l.cfg.ProjectSlug),
			Email:     redeemed.UserEmail,
			Org:       firstNonEmpty(redeemed.OrganizationID, l.cfg.OrgID),
			Source:    credCache,
		}
		if err := writeAuth(c); err != nil {
			http.Error(w, "Speakeasy hooks could not save credentials. Return to your terminal and try again.", http.StatusInternalServerError)
			sendOutcome(fmt.Errorf("cache credentials: %w", err))
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Speakeasy</title><body style=\"font-family:sans-serif\">Speakeasy hooks are connected. You can close this tab.<script>window.close()</script></body>"))
		sendOutcome(nil)
	})

	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	authURL := l.dashboardURL(port, state, challenge)
	cleanupRedirect := openLoginURL(authURL)
	defer cleanupRedirect()
	fmt.Fprintf(os.Stderr, "Speakeasy hooks: complete sign-in in your browser.\nIf it did not open, visit:\n  %s\n", authURL)

	finishAccepted := func() error {
		if err := <-doneCh; err != nil {
			return err
		}
		l.clearAttempt()
		fmt.Fprintln(os.Stderr, "Speakeasy hooks: connected.")
		return nil
	}

	select {
	case <-acceptedCh:
		return finishAccepted()
	case <-waitCtx.Done():
		if loginState.CompareAndSwap(loginStateWaiting, loginStateTimedOut) || loginState.Load() == loginStateTimedOut {
			return errors.New("timed out waiting for browser sign-in")
		}
		return finishAccepted()
	}
}

// redeemCode exchanges the one-time authorization code and process-local PKCE
// verifier for a minted hooks API key via POST /rpc/cliAuth.redeem.
func (l *loginFlow) redeemCode(ctx context.Context, code, codeVerifier string) (redeemResponse, error) {
	body, err := json.Marshal(redeemRequest{
		Code:         code,
		CodeVerifier: codeVerifier,
	})
	if err != nil {
		return redeemResponse{}, fmt.Errorf("encode redeem request: %w", err)
	}

	endpoint := strings.TrimRight(l.cfg.ServerURL, "/") + "/rpc/cliAuth.redeem"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return redeemResponse{}, fmt.Errorf("build redeem request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client := &http.Client{
		Timeout:   redeemTimeout,
		Transport: ingestTransport(),
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		return redeemResponse{}, fmt.Errorf("send redeem request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRedeemResponseBytes))
	if err != nil {
		return redeemResponse{}, fmt.Errorf("read redeem response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return redeemResponse{}, fmt.Errorf("server refused login code (status %d)", resp.StatusCode)
	}

	var result redeemResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		return redeemResponse{}, fmt.Errorf("decode redeem response: %w", err)
	}
	result.AccessToken = strings.TrimSpace(result.AccessToken)
	if result.AccessToken == "" {
		return redeemResponse{}, errors.New("server returned an empty access token")
	}
	return result, nil
}

// dashboardURL builds the Speakeasy sign-in URL pointed at the localhost
// callback with a PKCE S256 challenge.
func (l *loginFlow) dashboardURL(port int, state, codeChallenge string) string {
	callback := fmt.Sprintf("http://127.0.0.1:%d/callback?state=%s", port, url.QueryEscape(state))
	q := url.Values{}
	q.Set("from_cli", "true")
	q.Set("cli_callback_url", callback)
	q.Set("key_scope", "hooks")
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", pkceMethodS256)
	if l.cfg.ProjectSlug != "" {
		q.Set("project", l.cfg.ProjectSlug)
	}
	if l.cfg.OrgID != "" {
		q.Set("organization_id", l.cfg.OrgID)
	}
	base := l.cfg.SiteURL
	if base == "" {
		base = l.cfg.ServerURL
	}
	return strings.TrimRight(base, "/") + "/?" + q.Encode()
}

// newPKCE returns a fresh PKCE verifier from 32 random bytes and its S256
// challenge (RFC 7636).
func newPKCE() (verifier, challenge string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("read random bytes: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// cooldownElapsed reports whether enough time has passed since the last sign-in
// attempt to try again. force always returns true.
func (l *loginFlow) cooldownElapsed(force bool) bool {
	if force {
		return true
	}
	info, err := os.Stat(l.attemptMarker())
	if err != nil {
		return true
	}
	return time.Since(info.ModTime()) >= l.cooldown
}

func (l *loginFlow) attemptMarker() string { return authFilePath() + ".login-attempt" }

func (l *loginFlow) markAttempt() {
	path := l.attemptMarker()
	// On a fresh machine the auth directory does not exist until a sign-in
	// succeeds; the cooldown marker must not depend on that, or a dismissed
	// browser prompt reopens on every session.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	_ = f.Close()
	_ = os.Chtimes(path, time.Now(), time.Now())
}

func (l *loginFlow) clearAttempt() { _ = os.Remove(l.attemptMarker()) }

// loginViable reports whether an interactive browser sign-in can run here.
func loginViable() (bool, string) {
	if disableLocalAuth() {
		return false, "local sign-in disabled"
	}
	if os.Getenv("CI") != "" || os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false, "non-interactive environment"
	}
	// Only X11/Wayland platforms signal a display through the environment;
	// macOS and Windows desktop sessions always have one.
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return false, "no display available"
	}
	return true, ""
}

func disableLocalAuth() bool {
	return Env("HOOKS_DISABLE_LOCAL_AUTH") == "1"
}

func loginForced() bool {
	return Env("HOOKS_LOGIN_FORCE") == "1"
}

// openLoginURL opens the sign-in URL through a 0600 redirect file so the
// callback state token never appears in process arguments — argv is readable
// by every local account via ps, and a raced callback carrying the state could
// cache a key this machine's dashboard never minted. The returned cleanup
// removes the redirect file. When the file cannot be written the URL is opened
// directly: same exposure as the stderr fallback the user may paste anyway.
func openLoginURL(authURL string) func() {
	f, err := os.CreateTemp("", "speakeasy-hooks-login-*.html")
	if err != nil {
		openBrowser(authURL)
		return func() {}
	}
	page := `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=` +
		html.EscapeString(authURL) + `"><title>Speakeasy</title><body style="font-family:sans-serif">Redirecting to <a href="` +
		html.EscapeString(authURL) + `">Speakeasy sign-in</a>&hellip;</body>`
	if _, err := f.WriteString(page); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		openBrowser(authURL)
		return func() {}
	}
	_ = f.Close()
	openBrowser(f.Name())
	return func() { _ = os.Remove(f.Name()) }
}

// openBrowser launches the platform browser opener, ignoring failures (the URL
// is also printed to stderr as a fallback). It is a var so tests can drive the
// callback without a real browser.
var openBrowser = func(target string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	_ = cmd.Start()
}

func randomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func envDuration(name string, fallback time.Duration) time.Duration {
	if v := Env(name); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			return time.Duration(secs) * time.Second
		}
	}
	return fallback
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
