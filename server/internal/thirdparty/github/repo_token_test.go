package github

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func scopedTokenResponse(t *testing.T, fullName string) *http.Response {
	t.Helper()
	return jsonResponse(t, http.StatusCreated, map[string]any{
		"token":        "repo-token",
		"expires_at":   time.Now().Add(time.Hour),
		"repositories": []map[string]string{{"full_name": fullName}},
	})
}

func TestRepositoryTokenRequestsScopedPermissions(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	var mints int
	client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "/app/installations/7/access_tokens", req.URL.Path)
		mints++
		var payload struct {
			Repositories []string          `json:"repositories"`
			Permissions  map[string]string `json:"permissions"`
		}
		require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
		require.Equal(t, []string{"guides"}, payload.Repositories)
		require.Equal(t, map[string]string{"issues": "write", "contents": "read"}, payload.Permissions)
		return scopedTokenResponse(t, "Example/guides"), nil
	})
	client.privateKey = privateKey

	permissions := map[string]string{"issues": "write", "contents": "read"}
	for range 2 {
		token, err := client.RepositoryToken(t.Context(), 7, "example/guides", permissions)
		require.NoError(t, err)
		require.Equal(t, "repo-token", token)
	}
	require.Equal(t, 1, mints, "an equal scope reuses the cached token")

	// The installation-wide token is cached separately and never returned for a scoped request.
	token, err := client.InstallationToken(t.Context(), 1)
	require.NoError(t, err)
	require.Equal(t, "test-token", token)
}

// GitHub scopes by name only, so an installation on another owner can mint a
// token for a same-named repository. It must not be accepted or cached.
func TestRepositoryTokenRefusesAnotherOwnersRepository(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	for name, body := range map[string]map[string]any{
		"other owner":     {"token": "repo-token", "expires_at": time.Now().Add(time.Hour), "repositories": []map[string]string{{"full_name": "other/guides"}}},
		"no repositories": {"token": "repo-token", "expires_at": time.Now().Add(time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mints int
			client := uploadTestClient(func(*http.Request) (*http.Response, error) {
				mints++
				return jsonResponse(t, http.StatusCreated, body), nil
			})
			client.privateKey = privateKey
			for range 2 {
				_, err := client.RepositoryToken(t.Context(), 7, "example/guides", map[string]string{"issues": "write"})
				require.ErrorIs(t, err, ErrRepositoryNotAccessible)
			}
			require.Equal(t, 2, mints, "a refused token is not cached")
		})
	}
}

// A request for a same-named repository under another owner must not share an
// in-flight mint, or it would receive a token checked against the first owner.
func TestRepositoryTokenDoesNotShareMintsAcrossOwners(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	var mints atomic.Int32
	client := uploadTestClient(func(*http.Request) (*http.Response, error) {
		if mints.Add(1) == 1 {
			close(entered)
			<-release
		}
		return scopedTokenResponse(t, "example/guides"), nil
	})
	client.privateKey = privateKey
	permissions := map[string]string{"issues": "write"}

	first := make(chan error, 1)
	go func() {
		_, err := client.RepositoryToken(t.Context(), 7, "example/guides", permissions)
		first <- err
	}()
	<-entered
	second := make(chan error, 1)
	go func() {
		_, err := client.RepositoryToken(t.Context(), 7, "other/guides", permissions)
		second <- err
	}()
	select {
	case err := <-second:
		require.ErrorIs(t, err, ErrRepositoryNotAccessible, "the other owner is checked against its own mint")
	case <-time.After(5 * time.Second):
		t.Fatal("the other owner's request waited on the first owner's mint")
	}
	close(release)
	require.NoError(t, <-first)
	require.Equal(t, int32(2), mints.Load())
}

func TestRepositoryTokenRejectsInvalidScope(t *testing.T) {
	t.Parallel()
	client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected request: %s", req.URL)
		return nil, nil
	})
	for name, call := range map[string]func() (string, error){
		"installation": func() (string, error) {
			return client.RepositoryToken(t.Context(), 0, "example/guides", map[string]string{"issues": "write"})
		},
		"no owner": func() (string, error) {
			return client.RepositoryToken(t.Context(), 1, "guides", map[string]string{"issues": "write"})
		},
		"nested": func() (string, error) {
			return client.RepositoryToken(t.Context(), 1, "example/guides/extra", map[string]string{"issues": "write"})
		},
		"traversal": func() (string, error) {
			return client.RepositoryToken(t.Context(), 1, "example/..", map[string]string{"issues": "write"})
		},
		"empty": func() (string, error) { return client.RepositoryToken(t.Context(), 1, "example/guides", nil) },
		"level": func() (string, error) {
			return client.RepositoryToken(t.Context(), 1, "example/guides", map[string]string{"issues": "owner"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := call()
			require.ErrorContains(t, err, "repository token")
		})
	}
}

// GitHub decides which levels each permission accepts, for example admin for
// repository_projects.
func TestRepositoryTokenForwardsAdminLevel(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Contains(t, string(body), `"repository_projects":"admin"`)
		return scopedTokenResponse(t, "example/guides"), nil
	})
	client.privateKey = privateKey
	_, err = client.RepositoryToken(t.Context(), 7, "example/guides", map[string]string{"repository_projects": "admin"})
	require.NoError(t, err)
}

func TestRepositoryTokenReportsInaccessibleRepository(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(t, http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"}), nil
	})
	client.privateKey = privateKey
	_, err = client.RepositoryToken(t.Context(), 7, "example/guides", map[string]string{"issues": "write"})
	require.ErrorIs(t, err, ErrRepositoryNotAccessible)
}

func TestRepositoryTokenReportsRateLimits(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	reset := strconv.FormatInt(time.Now().Add(2*time.Minute).Unix(), 10)
	for name, tc := range map[string]struct {
		status   int
		headers  map[string]string
		message  string
		limited  bool
		minDelay time.Duration
	}{
		"quota exhausted":     {status: http.StatusForbidden, headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, limited: true, minDelay: time.Minute},
		"too many requests":   {status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "30"}, limited: true, minDelay: 30 * time.Second},
		"secondary limit":     {status: http.StatusForbidden, message: "You have exceeded a secondary rate limit", limited: true},
		"missing permission":  {status: http.StatusForbidden, message: "Resource not accessible by integration", limited: false},
		"quota left, refused": {status: http.StatusForbidden, headers: map[string]string{"X-RateLimit-Remaining": "99", "X-RateLimit-Reset": reset}, limited: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := uploadTestClient(func(*http.Request) (*http.Response, error) {
				resp := jsonResponse(t, tc.status, map[string]string{"message": tc.message})
				for k, v := range tc.headers {
					resp.Header.Set(k, v)
				}
				return resp, nil
			})
			client.privateKey = privateKey
			_, err := client.RepositoryToken(t.Context(), 7, "example/guides", map[string]string{"issues": "write"})
			require.Error(t, err)
			require.NotContains(t, err.Error(), "secondary rate limit", "provider text is never reported")
			limit, ok := errors.AsType[*RateLimitError](err)
			require.Equal(t, tc.limited, ok)
			require.Equal(t, tc.limited, errors.Is(err, ErrRateLimited))
			if ok {
				require.GreaterOrEqual(t, limit.RetryAfter, tc.minDelay)
			}
		})
	}
}

func TestRepositoryTokenTreatsUnreadableSuccessAsServerError(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	client := uploadTestClient(func(*http.Request) (*http.Response, error) {
		resp := jsonResponse(t, http.StatusCreated, nil)
		resp.Body = io.NopCloser(strings.NewReader(`{"token":"repo-tok`))
		return resp, nil
	})
	client.privateKey = privateKey
	_, err = client.RepositoryToken(t.Context(), 7, "example/guides", map[string]string{"issues": "write"})
	require.ErrorIs(t, err, ErrServerError)
	require.NotContains(t, err.Error(), "repo-tok", "a partial token is never reported")
}
