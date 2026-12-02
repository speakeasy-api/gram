package federation_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
)

// exchange is one token exchange request the fake endpoint received.
type exchange struct {
	grantType        string
	subjectTokenType string
	subjectToken     string
	policyID         string
	contentType      string
}

// tokenEndpoint is a fake OpenRouter token exchange endpoint. It issues
// "token-1", "token-2", ... and records each request.
type tokenEndpoint struct {
	mu        sync.Mutex
	exchanges []exchange
	expiresIn int64
	issued    atomic.Int64
}

func (e *tokenEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	e.mu.Lock()
	e.exchanges = append(e.exchanges, exchange{
		grantType:        r.PostForm.Get(oauthwire.ParamGrantType),
		subjectTokenType: r.PostForm.Get(oauthwire.ParamSubjectTokenType),
		subjectToken:     r.PostForm.Get(oauthwire.ParamSubjectToken),
		policyID:         r.PostForm.Get("federation_policy_id"),
		contentType:      r.Header.Get("Content-Type"),
	})
	e.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":      "token-" + string(rune('0'+e.issued.Add(1))),
		"issued_token_type": oauthwire.TokenTypeAccessToken,
		"token_type":        "Bearer",
		"expires_in":        e.expiresIn,
		"scope":             "inference",
	})
}

func (e *tokenEndpoint) recorded() []exchange {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]exchange(nil), e.exchanges...)
}

// clock is a manually advanced time source.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

func writeSubjectToken(t *testing.T, path, token string) {
	t.Helper()

	require.NoError(t, os.WriteFile(path, []byte(token), 0o600))
}

func TestSource_TokenExchangesSubjectTokenForPolicy(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{expiresIn: 900}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one\n")

	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
	}, time.Now)
	require.NoError(t, err)

	token, err := source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)
	require.Equal(t, "token-1", token)

	require.Equal(t, []exchange{{
		grantType:        oauthwire.GrantTypeTokenExchange,
		subjectTokenType: oauthwire.TokenTypeJWT,
		subjectToken:     "subject.jwt.one",
		policyID:         "policy-inference",
		contentType:      "application/x-www-form-urlencoded",
	}}, endpoint.recorded())
}

func TestSource_TokenIsCachedUntilRefreshMargin(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{expiresIn: 900}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one")

	now := &clock{now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
	}, now.Now)
	require.NoError(t, err)

	first, err := source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)

	// One second short of the refresh margin: 900s lifetime minus one minute.
	now.Advance(839 * time.Second)
	cached, err := source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)
	require.Equal(t, first, cached)
	require.Len(t, endpoint.recorded(), 1)

	// The kubelet rotates the projected token in place; the next exchange
	// must present the rotated one.
	writeSubjectToken(t, tokenFile, "subject.jwt.two")
	now.Advance(time.Second)
	refreshed, err := source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)
	require.NotEqual(t, first, refreshed)

	recorded := endpoint.recorded()
	require.Len(t, recorded, 2)
	require.Equal(t, "subject.jwt.two", recorded[1].subjectToken)
}

func TestSource_ShortLivedTokenRefreshesHalfwayThroughItsLife(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{expiresIn: 60}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one")

	now := &clock{now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
	}, now.Now)
	require.NoError(t, err)

	_, err = source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)

	now.Advance(29 * time.Second)
	_, err = source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)
	require.Len(t, endpoint.recorded(), 1)

	now.Advance(time.Second)
	_, err = source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)
	require.Len(t, endpoint.recorded(), 2)
}

func TestSource_IdentitiesExchangeAgainstTheirOwnPolicy(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{expiresIn: 900}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one")

	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference", InferenceInternal: "policy-internal", ManagementRead: "  "},
	}, time.Now)
	require.NoError(t, err)

	require.True(t, source.Configured(federation.IdentityInference))
	require.True(t, source.Configured(federation.IdentityInferenceInternal))
	require.False(t, source.Configured(federation.IdentityManagementRead))

	inference, err := source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)
	internal, err := source.Token(t.Context(), federation.IdentityInferenceInternal)
	require.NoError(t, err)
	require.NotEqual(t, inference, internal)

	recorded := endpoint.recorded()
	require.Len(t, recorded, 2)
	require.Equal(t, "policy-inference", recorded[0].policyID)
	require.Equal(t, "policy-internal", recorded[1].policyID)

	_, err = source.Token(t.Context(), federation.IdentityManagementRead)
	require.ErrorIs(t, err, federation.ErrNotConfigured)
}

func TestSource_ConcurrentCallersShareOneExchange(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{expiresIn: 900}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one")

	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
	}, time.Now)
	require.NoError(t, err)

	const callers = 16
	tokens := make([]string, callers)
	errs := make([]error, callers)

	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			tokens[i], errs[i] = source.Token(t.Context(), federation.IdentityInference)
		})
	}
	wg.Wait()

	for i := range callers {
		require.NoError(t, errs[i])
		require.Equal(t, "token-1", tokens[i])
	}
	require.Len(t, endpoint.recorded(), 1)
}

func TestSource_RejectedExchangeReportsOAuthError(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"The subject token was not accepted."}`))
	}))
	t.Cleanup(server.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one")

	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
	}, time.Now)
	require.NoError(t, err)

	_, err = source.Token(t.Context(), federation.IdentityInference)

	var tokenErr oautherr.RFC6749Error
	require.ErrorAs(t, err, &tokenErr)
	require.Equal(t, "invalid_grant", tokenErr.Code)
	require.NotContains(t, err.Error(), "subject.jwt.one")
}

func TestSource_MalformedResponsesAreRejected(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
	}{
		{name: "missing access token", body: `{"token_type":"Bearer","expires_in":900}`},
		{name: "unsupported token type", body: `{"access_token":"t","token_type":"DPoP","expires_in":900}`},
		{name: "missing lifetime", body: `{"access_token":"t","token_type":"Bearer"}`},
		{name: "not JSON", body: `<html>`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)

			tokenFile := filepath.Join(t.TempDir(), "token")
			writeSubjectToken(t, tokenFile, "subject.jwt.one")

			source, err := federation.New(server.Client(), federation.Config{
				InferenceTokenURL:  server.URL,
				ManagementTokenURL: server.URL,
				SubjectTokenFile:   tokenFile,
				PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
			}, time.Now)
			require.NoError(t, err)

			_, err = source.Token(t.Context(), federation.IdentityInference)
			require.Error(t, err)
		})
	}
}

func TestNew_MissingOrBlankSubjectTokenFileIsAnError(t *testing.T) {
	t.Parallel()

	_, err := federation.New(http.DefaultClient, federation.Config{
		InferenceTokenURL:  "",
		ManagementTokenURL: "",
		SubjectTokenFile:   filepath.Join(t.TempDir(), "absent"),
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
		Logger:             nil,
	}, time.Now)
	require.ErrorIs(t, err, os.ErrNotExist)

	blank := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, blank, "  \n")
	_, err = federation.New(http.DefaultClient, federation.Config{
		InferenceTokenURL:  "",
		ManagementTokenURL: "",
		SubjectTokenFile:   blank,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
		Logger:             nil,
	}, time.Now)
	require.Error(t, err)
}

func TestSource_TokenFileRemovedAfterStartupFailsTheExchange(t *testing.T) {
	t.Parallel()

	endpoint := &tokenEndpoint{expiresIn: 900}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one")

	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
		Logger:             nil,
	}, time.Now)
	require.NoError(t, err)
	require.NoError(t, os.Remove(tokenFile))

	_, err = source.Token(t.Context(), federation.IdentityInference)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestNew_PolicyWithoutSubjectTokenFileIsAnError(t *testing.T) {
	t.Parallel()

	_, err := federation.New(http.DefaultClient, federation.Config{
		InferenceTokenURL:  "",
		ManagementTokenURL: "",
		SubjectTokenFile:   "",
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
	}, time.Now)
	require.Error(t, err)
}

func TestDisabled_ConfiguresNoIdentity(t *testing.T) {
	t.Parallel()

	source := federation.Disabled()
	require.False(t, source.Configured(federation.IdentityInference))

	_, err := source.Token(t.Context(), federation.IdentityInference)
	require.ErrorIs(t, err, federation.ErrNotConfigured)
}

func TestSource_IdentitiesExchangeOnTheirOwnHost(t *testing.T) {
	t.Parallel()

	inferenceEndpoint := &tokenEndpoint{expiresIn: 900}
	inferenceServer := httptest.NewServer(inferenceEndpoint)
	t.Cleanup(inferenceServer.Close)
	managementEndpoint := &tokenEndpoint{expiresIn: 900}
	managementServer := httptest.NewServer(managementEndpoint)
	t.Cleanup(managementServer.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one")

	source, err := federation.New(http.DefaultClient, federation.Config{
		InferenceTokenURL:  inferenceServer.URL,
		ManagementTokenURL: managementServer.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference", InferenceInternal: "policy-internal", ManagementRead: "policy-management"},
	}, time.Now)
	require.NoError(t, err)

	for _, identity := range []federation.Identity{federation.IdentityInference, federation.IdentityInferenceInternal, federation.IdentityManagementRead} {
		_, err := source.Token(t.Context(), identity)
		require.NoError(t, err)
	}

	inference := inferenceEndpoint.recorded()
	require.Len(t, inference, 2)
	require.Equal(t, "policy-inference", inference[0].policyID)
	require.Equal(t, "policy-internal", inference[1].policyID)

	management := managementEndpoint.recorded()
	require.Len(t, management, 1)
	require.Equal(t, "policy-management", management[0].policyID)
}

func TestNew_InvalidTokenURLIsAnError(t *testing.T) {
	t.Parallel()

	for _, tokenURL := range []string{"not a url", "/api/v1/oauth/token", "ftp://openrouter.ai/api/v1/oauth/token", "https:///api/v1/oauth/token"} {
		_, err := federation.New(http.DefaultClient, federation.Config{
			InferenceTokenURL:  tokenURL,
			ManagementTokenURL: "",
			SubjectTokenFile:   "",
			PolicyIDs:          federation.PolicyIDs{},
			Logger:             nil,
		}, time.Now)
		require.Error(t, err, tokenURL)
	}
}

func TestTokenURLFor(t *testing.T) {
	t.Parallel()

	require.Equal(t, federation.TokenURL, federation.TokenURLFor("https://openrouter.ai/api"))
	require.Equal(t, "https://eu.openrouter.ai/api/v1/oauth/token", federation.TokenURLFor("https://eu.openrouter.ai/api/"))
}

// gatedEndpoint is a token endpoint whose responses wait on release and
// whose status code can be switched to fail.
type gatedEndpoint struct {
	tokenEndpoint
	started chan struct{}
	release chan struct{}
	failing atomic.Bool
	calls   atomic.Int64
}

func (e *gatedEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.calls.Add(1)
	select {
	case e.started <- struct{}{}:
	default:
	}
	<-e.release
	if e.failing.Load() {
		http.Error(w, `{"error":"temporarily_unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	e.tokenEndpoint.ServeHTTP(w, r)
}

func newGatedSource(t *testing.T, now func() time.Time) (*federation.Source, *gatedEndpoint) {
	t.Helper()

	endpoint := &gatedEndpoint{tokenEndpoint: tokenEndpoint{expiresIn: 900}, started: make(chan struct{}, 1), release: make(chan struct{})}
	server := httptest.NewServer(endpoint)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	writeSubjectToken(t, tokenFile, "subject.jwt.one")

	source, err := federation.New(server.Client(), federation.Config{
		InferenceTokenURL:  server.URL,
		ManagementTokenURL: server.URL,
		SubjectTokenFile:   tokenFile,
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
		Logger:             nil,
	}, now)
	require.NoError(t, err)
	return source, endpoint
}

func TestSource_WaiterHonorsItsDeadline(t *testing.T) {
	t.Parallel()

	source, endpoint := newGatedSource(t, time.Now)
	defer close(endpoint.release)

	go func() { _, _ = source.Token(context.Background(), federation.IdentityInference) }()
	<-endpoint.started

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := source.Token(ctx, federation.IdentityInference)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.EqualValues(t, 1, endpoint.calls.Load(), "the waiter joined the exchange in flight")
}

func TestSource_FailedExchangeIsSharedAndBackedOff(t *testing.T) {
	t.Parallel()

	clk := &clock{mu: sync.Mutex{}, now: time.Now()}
	source, endpoint := newGatedSource(t, clk.Now)
	endpoint.failing.Store(true)
	close(endpoint.release)

	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		wg.Go(func() { _, errs[i] = source.Token(t.Context(), federation.IdentityInference) })
	}
	wg.Wait()
	for _, err := range errs {
		require.Error(t, err)
	}
	afterBurst := endpoint.calls.Load()
	require.LessOrEqual(t, afterBurst, int64(len(errs)))

	_, err := source.Token(t.Context(), federation.IdentityInference)
	require.Error(t, err)
	require.Equal(t, afterBurst, endpoint.calls.Load(), "a recent failure is reused instead of exchanging again")

	clk.Advance(6 * time.Second)
	endpoint.failing.Store(false)
	token, err := source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)
	require.NotEmpty(t, token)
}

func TestSource_ServesValidCachedTokenWhenRefreshFails(t *testing.T) {
	t.Parallel()

	clk := &clock{mu: sync.Mutex{}, now: time.Now()}
	source, endpoint := newGatedSource(t, clk.Now)
	close(endpoint.release)

	first, err := source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)

	// Past the refresh margin but before expiry.
	clk.Advance(14*time.Minute + 30*time.Second)
	endpoint.failing.Store(true)
	token, err := source.Token(t.Context(), federation.IdentityInference)
	require.NoError(t, err)
	require.Equal(t, first, token)

	// Past expiry, the failure surfaces.
	clk.Advance(time.Minute)
	_, err = source.Token(t.Context(), federation.IdentityInference)
	require.Error(t, err)
}
