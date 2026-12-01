package federation_test

import (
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

func TestSource_MissingSubjectTokenFileFailsTheExchange(t *testing.T) {
	t.Parallel()

	source, err := federation.New(http.DefaultClient, federation.Config{
		InferenceTokenURL:  "",
		ManagementTokenURL: "",
		SubjectTokenFile:   filepath.Join(t.TempDir(), "absent"),
		PolicyIDs:          federation.PolicyIDs{Inference: "policy-inference"},
	}, time.Now)
	require.NoError(t, err)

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

	_, err := federation.New(http.DefaultClient, federation.Config{
		InferenceTokenURL:  "not a url",
		ManagementTokenURL: "",
		SubjectTokenFile:   "",
		PolicyIDs:          federation.PolicyIDs{},
	}, time.Now)
	require.Error(t, err)
}

func TestTokenURLFor(t *testing.T) {
	t.Parallel()

	require.Equal(t, federation.TokenURL, federation.TokenURLFor("https://openrouter.ai/api"))
	require.Equal(t, "https://eu.openrouter.ai/api/v1/oauth/token", federation.TokenURLFor("https://eu.openrouter.ai/api/"))
}
