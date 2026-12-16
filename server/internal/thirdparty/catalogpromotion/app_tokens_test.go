package catalogpromotion

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

type staticTokens string

func (s staticTokens) Token(context.Context) (string, error) { return string(s), nil }

type fakeMinter struct {
	installationID int64
	repository     string
	permissions    map[string]string
	err            error
}

func (f *fakeMinter) RepositoryToken(_ context.Context, installationID int64, repository string, permissions map[string]string) (string, error) {
	f.installationID, f.repository, f.permissions = installationID, repository, permissions
	if f.err != nil {
		return "", f.err
	}
	return "installation-token", nil
}

func TestGitHubAppTokensRequestOnlyGuideRepositoryAccess(t *testing.T) {
	t.Parallel()
	minter := &fakeMinter{installationID: 0, repository: "", permissions: nil, err: nil}
	token, err := GitHubAppTokens(minter, 42, "").Token(t.Context())
	require.NoError(t, err)
	require.Equal(t, "installation-token", token)
	require.Equal(t, int64(42), minter.installationID)
	require.Equal(t, "speakeasy-api/mcp-setup-docs", minter.repository, "the owner is sent so the minter can verify it")
	require.Equal(t, map[string]string{"issues": "write", "contents": "read", "pull_requests": "read", "metadata": "read"}, minter.permissions)
}

func TestGitHubAppTokensClassifyFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err   error
		kind  ErrorKind
		code  string
		delay time.Duration
	}{
		"rejected key":          {err: errors.New("request installation token: status 401: Bad credentials"), kind: ErrorConfiguration, code: "github_app_token"},
		"missing repository":    {err: fmt.Errorf("status 422: %w", ghclient.ErrRepositoryNotAccessible), kind: ErrorConfiguration, code: "github_app_token"},
		"other owner":           {err: fmt.Errorf("token granted for a different repository: %w", ghclient.ErrRepositoryNotAccessible), kind: ErrorConfiguration, code: "github_app_token"},
		"github outage":         {err: fmt.Errorf("status 502: %w", ghclient.ErrServerError), kind: ErrorTransient, code: "token_unavailable"},
		"truncated response":    {err: fmt.Errorf("decode installation token: invalid response: %w", ghclient.ErrServerError), kind: ErrorTransient, code: "token_unavailable"},
		"network unavailable":   {err: fmt.Errorf("request installation token: %w", &net.OpError{Op: "dial", Net: "tcp", Source: nil, Addr: nil, Err: errors.New("refused")}), kind: ErrorTransient, code: "token_unavailable"},
		"rate limited":          {err: fmt.Errorf("status 429: %w", &ghclient.RateLimitError{RetryAfter: 3 * time.Minute}), kind: ErrorTransient, code: "rate_limited", delay: 3 * time.Minute},
		"rate limited, no hint": {err: fmt.Errorf("status 403: %w", &ghclient.RateLimitError{RetryAfter: 0}), kind: ErrorTransient, code: "rate_limited", delay: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := GitHubAppTokens(&fakeMinter{installationID: 0, repository: "", permissions: nil, err: tc.err}, 1, "example/guides").Token(t.Context())
			kind, delay := Classify(err)
			require.Equal(t, tc.kind, kind)
			require.Equal(t, tc.delay, delay)
			failure, ok := errors.AsType[*DeliveryError](err)
			require.True(t, ok)
			require.Equal(t, tc.code, failure.Code)
		})
	}
}

func TestGitHubAppTokensRejectInvalidRepository(t *testing.T) {
	t.Parallel()
	minter := &fakeMinter{installationID: 0, repository: "", permissions: nil, err: nil}
	_, err := GitHubAppTokens(minter, 1, "no-owner").Token(t.Context())
	kind, _ := Classify(err)
	require.Equal(t, ErrorConfiguration, kind)
	require.Empty(t, minter.repository, "no token is requested for an invalid repository")
}

// A token failure stops delivery before any guide repository request.
func TestEnsureGuideStopsWhenTokenUnavailable(t *testing.T) {
	t.Parallel()
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	c, ok := New(policy, Config{GitHubTokens: GitHubAppTokens(&fakeMinter{installationID: 0, repository: "", permissions: nil, err: errors.New("Bad credentials")}, 1, "example/guides"), GitHubRepository: "example/guides"}).(*client)
	require.True(t, ok)
	c.githubBaseURL = "http://127.0.0.1:1"
	c.httpClient.Transport = roundTripper(func(*http.Request) (*http.Response, error) {
		t.Fatal("no guide repository request without a token")
		return nil, nil
	})
	_, err = c.EnsureGuide(t.Context(), testGuide())
	kind, _ := Classify(err)
	require.Equal(t, ErrorConfiguration, kind)
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
