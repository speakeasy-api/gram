package github

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCreatePrivateRepository(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		status   int
		body     string
		wantID   int64
		conflict bool
		taken    bool
	}{
		{"created", http.StatusCreated, `{"id":9007199254740993,"full_name":"Org/Repo","private":true,"visibility":"private"}`, 9007199254740993, false, false},
		{"existing", http.StatusUnprocessableEntity, `{"message":"Validation Failed","errors":[{"resource":"Repository","code":"custom","field":"name","message":"name already exists on this account"}]}`, 0, true, true},
		{"existing structured", http.StatusUnprocessableEntity, `{"errors":[{"resource":"Repository","code":"already_exists","field":"name"}]}`, 0, true, true},
		{"unrelated validation error", http.StatusUnprocessableEntity, `{"errors":[{"resource":"Repository","code":"invalid","field":"name"}]}`, 0, false, false},
		{"wrong status", http.StatusOK, `{"id":42,"full_name":"org/repo","private":true,"visibility":"private"}`, 0, false, false},
		{"wrong name", http.StatusCreated, `{"id":42,"full_name":"org/other","private":true,"visibility":"private"}`, 0, true, false},
		{"public", http.StatusCreated, `{"id":42,"full_name":"org/repo","private":false}`, 0, true, false},
		{"internal", http.StatusCreated, `{"id":42,"full_name":"org/repo","private":true,"visibility":"internal"}`, 0, true, false},
		{"missing ID", http.StatusCreated, `{"full_name":"org/repo","private":true,"visibility":"private"}`, 0, true, false},
		{"redirect", http.StatusTemporaryRedirect, `null`, 0, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, apiBase+"/orgs/org/repos", req.URL.String())
				require.Equal(t, "token test-token", req.Header.Get("Authorization"))
				var body struct {
					Name     string `json:"name"`
					Private  bool   `json:"private"`
					AutoInit bool   `json:"auto_init"`
				}
				require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
				require.Equal(t, "repo", body.Name)
				require.True(t, body.Private)
				require.True(t, body.AutoInit)
				resp := jsonResponse(t, tt.status, json.RawMessage(tt.body))
				if tt.status == http.StatusTemporaryRedirect {
					resp.Header.Set("Location", "/orgs/other/repos")
				}
				return resp, nil
			})
			id, err := client.CreatePrivateRepository(t.Context(), 1, "org", "repo")
			if tt.conflict {
				require.ErrorIs(t, err, ErrRepositoryConflict)
			} else if tt.wantID == 0 {
				require.Error(t, err)
				require.NotErrorIs(t, err, ErrRepositoryConflict)
			} else {
				require.NoError(t, err)
			}
			if tt.taken {
				require.ErrorIs(t, err, ErrRepositoryNameTaken)
			} else if err != nil {
				require.NotErrorIs(t, err, ErrRepositoryNameTaken)
			}
			require.Equal(t, tt.wantID, id)
			require.Equal(t, 1, calls)
		})
	}
}

func TestForRepository(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	for _, tt := range []struct {
		name         string
		mintStatus   int
		verifyStatus int
		body         string
		wantOK       bool
		conflict     bool
	}{
		{"scoped", http.StatusCreated, http.StatusOK, `{"id":42,"full_name":"Org/Repo","private":true,"visibility":"private"}`, true, false},
		{"wrong ID", http.StatusCreated, http.StatusOK, `{"id":43,"full_name":"org/repo","private":true,"visibility":"private"}`, false, true},
		{"wrong name", http.StatusCreated, http.StatusOK, `{"id":42,"full_name":"org/renamed","private":true,"visibility":"private"}`, false, true},
		{"missing visibility", http.StatusCreated, http.StatusOK, `{"id":42,"full_name":"org/repo","private":true}`, false, true},
		{"public", http.StatusCreated, http.StatusOK, `{"id":42,"full_name":"org/repo","private":false}`, false, true},
		{"mint denied", http.StatusForbidden, 0, `null`, false, false},
		{"mint redirect", http.StatusTemporaryRedirect, 0, `null`, false, false},
		{"mint outage", http.StatusServiceUnavailable, 0, `null`, false, false},
		{"verify denied", http.StatusCreated, http.StatusNotFound, `null`, false, false},
		{"verify forbidden", http.StatusCreated, http.StatusForbidden, `null`, false, false},
		{"verify outage", http.StatusCreated, http.StatusServiceUnavailable, `null`, false, false},
		{"verify redirect", http.StatusCreated, http.StatusMovedPermanently, `null`, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var requests []string
			client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
				requests = append(requests, req.Method+" "+req.URL.Path)
				switch req.URL.Path {
				case "/app/installations/1/access_tokens":
					require.Contains(t, req.Header.Get("Authorization"), "Bearer ")
					require.Equal(t, "application/json", req.Header.Get("Content-Type"))
					var payload map[string][]int64
					require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
					require.Equal(t, map[string][]int64{"repository_ids": {42}}, payload)
					resp := jsonResponse(t, tt.mintStatus, map[string]any{"token": "scoped-token", "expires_at": time.Now().Add(time.Hour)})
					if tt.mintStatus == http.StatusTemporaryRedirect {
						resp.Header.Set("Location", "/app/installations/2/access_tokens")
					}
					return resp, nil
				case "/repos/org/repo":
					require.Equal(t, "token scoped-token", req.Header.Get("Authorization"))
					resp := jsonResponse(t, tt.verifyStatus, json.RawMessage(tt.body))
					if tt.verifyStatus == http.StatusMovedPermanently {
						resp.Header.Set("Location", "/repositories/42")
					}
					return resp, nil
				case "/repos/org/repo/contents/item":
					require.Equal(t, "token scoped-token", req.Header.Get("Authorization"))
					resp := jsonResponse(t, http.StatusTemporaryRedirect, nil)
					resp.Header.Set("Location", "/repos/org/replacement/contents/item")
					return resp, nil
				default:
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
					return nil, nil
				}
			})
			client.appID = 1
			client.privateKey = key

			scoped, err := client.ForRepository(t.Context(), 1, 42, "org", "repo")
			wantRequests := []string{"POST /app/installations/1/access_tokens"}
			if tt.mintStatus == http.StatusCreated {
				wantRequests = append(wantRequests, "GET /repos/org/repo")
			}
			if tt.wantOK {
				require.NoError(t, err)
				token, err := scoped.InstallationToken(t.Context(), 1)
				require.NoError(t, err)
				require.Equal(t, "scoped-token", token)
				_, err = scoped.InstallationToken(t.Context(), 2)
				require.Error(t, err)
				_, err = scoped.GetFileContent(t.Context(), 1, "org", "repo-other", "", "item")
				require.ErrorContains(t, err, "scoped to a different repository")
				for _, endpoint := range []string{
					apiBase + "/repos/org/repo/../repo-other/contents/item",
					apiBase + "/repos/org/repo/%2e%2e/repo-other/contents/item",
					"http://api.github.com/repos/org/repo/contents/item",
					"https://example.com/repos/org/repo/contents/item",
					"https://user@api.github.com/repos/org/repo/contents/item",
				} {
					resp, err := scoped.doAPI(t.Context(), 1, http.MethodGet, endpoint, nil)
					if resp != nil {
						require.NoError(t, resp.Body.Close())
					}
					require.ErrorContains(t, err, "scoped to a different repository", endpoint)
				}
				_, err = scoped.GetFileContent(t.Context(), 1, "org", "repo", "", "item")
				require.ErrorIs(t, err, ErrRepositoryConflict)
				wantRequests = append(wantRequests, "GET /repos/org/repo/contents/item")
				// A repeat can reuse only the scoped credential, never the
				// result of checking the destination's current identity.
				_, err = client.ForRepository(t.Context(), 1, 42, "org", "repo")
				require.NoError(t, err)
				wantRequests = append(wantRequests, "GET /repos/org/repo")
			} else {
				require.Error(t, err)
				if tt.conflict {
					require.ErrorIs(t, err, ErrRepositoryConflict)
				} else {
					require.NotErrorIs(t, err, ErrRepositoryConflict)
				}
				if tt.verifyStatus == http.StatusNotFound {
					require.ErrorIs(t, err, ErrRepoNotFound)
				} else {
					require.NotErrorIs(t, err, ErrRepoNotFound)
				}
				// Only a 5xx answer from GitHub is GitHub's own failure.
				githubFailed := tt.mintStatus >= http.StatusInternalServerError || tt.verifyStatus >= http.StatusInternalServerError
				require.Equal(t, githubFailed, errors.Is(err, ErrServerError))
				require.Nil(t, scoped)
			}
			token, err := client.InstallationToken(t.Context(), 1)
			require.NoError(t, err)
			require.Equal(t, "test-token", token)
			require.Equal(t, wantRequests, requests)
		})
	}
}

func TestScopedRepositoryRefreshesExpiredToken(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	var mints int
	client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/app/installations/1/access_tokens":
			mints++
			var payload map[string][]int64
			require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
			require.Equal(t, map[string][]int64{"repository_ids": {42}}, payload)
			return jsonResponse(t, http.StatusCreated, map[string]any{
				"token": fmt.Sprintf("scoped-%d", mints), "expires_at": time.Now().Add(time.Hour),
			}), nil
		case "/repos/org/repo":
			require.Equal(t, "token scoped-1", req.Header.Get("Authorization"))
			return jsonResponse(t, http.StatusOK, map[string]any{
				"id": 42, "full_name": "org/repo", "private": true, "visibility": "private",
			}), nil
		case "/repos/org/repo/contents/item":
			require.Equal(t, "token scoped-2", req.Header.Get("Authorization"))
			return jsonResponse(t, http.StatusOK, nil), nil
		default:
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
			return nil, nil
		}
	})
	client.privateKey = privateKey

	scoped, err := client.ForRepository(t.Context(), 1, 42, "org", "repo")
	require.NoError(t, err)
	require.Equal(t, 1, mints)

	// Simulate time passing without sleeping or altering the installation-wide token.
	key := installationTokenKey{installationID: 1, repositoryID: 42, scope: "", fullName: ""}
	client.tokens[key] = cachedToken{token: "scoped-1", expiresAt: time.Now().Add(-time.Minute)}
	_, err = scoped.InstallationToken(t.Context(), 2)
	require.Error(t, err)
	require.Equal(t, 1, mints)

	resp, err := scoped.doAPI(t.Context(), 1, http.MethodGet, apiBase+"/repos/org/repo/contents/item", nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	token, err := scoped.InstallationToken(t.Context(), 1)
	require.NoError(t, err)
	require.Equal(t, "scoped-2", token)
	require.Equal(t, 2, mints)

	token, err = client.InstallationToken(t.Context(), 1)
	require.NoError(t, err)
	require.Equal(t, "test-token", token)
}

func TestInstallationTokenResponseDiagnostics(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	const requestID = "B0FA:1AC09:2DB1A79:9A0640F:6929B1AE"
	for _, tt := range []struct {
		name   string
		status int
		id     string
		body   string
		want   string
	}{
		{"known message", http.StatusUnprocessableEntity, requestID, `{"message":"Validation Failed","errors":["secret"]}`, "request installation token: status 422 (GitHub request ID " + requestID + "): Validation Failed: github repository not accessible to installation"},
		{"untrusted diagnostics", http.StatusForbidden, "secret", `{"message":"secret","token":"secret"}`, "request installation token: status 403"},
		{"oversized response", http.StatusNotFound, requestID, `{"padding":"` + strings.Repeat("x", 4096) + `","message":"Not Found"}`, "request installation token: status 404 (GitHub request ID " + requestID + "): github repository not accessible to installation"},
		{"malformed token expiry", http.StatusCreated, requestID, `{"token":"secret","expires_at":"secret"}`, "decode installation token: invalid response"},
		{"expired token", http.StatusCreated, requestID, `{"token":"secret","expires_at":"2000-01-01T00:00:00Z"}`, "request installation token: missing or insufficient token lifetime"},
		{"short lived token", http.StatusCreated, requestID, fmt.Sprintf(`{"token":"secret","expires_at":%q}`, time.Now().Add(4*time.Minute).Format(time.RFC3339)), "request installation token: missing or insufficient token lifetime"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "/app/installations/1/access_tokens", req.URL.Path)
				header := make(http.Header)
				header.Set("X-GitHub-Request-Id", tt.id)
				return &http.Response{StatusCode: tt.status, Header: header, Body: io.NopCloser(strings.NewReader(tt.body))}, nil
			})
			client.privateKey = privateKey
			_, err := client.requestInstallationToken(t.Context(), installationTokenKey{installationID: 1, repositoryID: 42, scope: "", fullName: ""})
			require.EqualError(t, err, tt.want)
		})
	}
}

func TestRepositoryScopedTokenReportsInaccessibleRepository(t *testing.T) {
	t.Parallel()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	for _, tt := range []struct {
		name         string
		status       int
		repositoryID int64
		want         bool
	}{
		{"repository outside installation", http.StatusUnprocessableEntity, 42, true},
		{"repository not found", http.StatusNotFound, 42, true},
		{"installation-wide not found", http.StatusNotFound, 0, false},
		{"bad credentials", http.StatusUnauthorized, 42, false},
		{"forbidden", http.StatusForbidden, 42, false},
		{"outage", http.StatusInternalServerError, 42, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "/app/installations/1/access_tokens", req.URL.Path)
				return &http.Response{StatusCode: tt.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"message":"secret"}`))}, nil
			})
			client.privateKey = privateKey
			_, err := client.requestInstallationToken(t.Context(), installationTokenKey{installationID: 1, repositoryID: tt.repositoryID, scope: "", fullName: ""})
			require.Error(t, err)
			require.NotContains(t, err.Error(), "secret")
			require.Equal(t, tt.want, errors.Is(err, ErrRepositoryNotAccessible))
			require.Equal(t, tt.status >= http.StatusInternalServerError, errors.Is(err, ErrServerError))
		})
	}

	// ForRepository surfaces the sentinel through the scoped token request.
	client := uploadTestClient(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "/app/installations/1/access_tokens", req.URL.Path)
		return &http.Response{StatusCode: http.StatusUnprocessableEntity, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	client.privateKey = privateKey
	_, err = client.ForRepository(t.Context(), 1, 42, "org", "repo")
	require.ErrorIs(t, err, ErrRepositoryNotAccessible)
}
