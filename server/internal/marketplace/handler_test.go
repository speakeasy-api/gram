package marketplace

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// spyResolver records whether Resolve was called and returns ErrNotFound.
// Used to assert that malformed tokens are rejected before the DB lookup.
type spyResolver struct {
	called bool
}

func (r *spyResolver) Resolve(_ context.Context, _ string) (Upstream, error) {
	r.called = true
	return Upstream{}, ErrNotFound
}

type fixedResolver struct{}

func (*fixedResolver) Resolve(_ context.Context, token string) (Upstream, error) {
	return Upstream{
		Token:       token,
		Owner:       "speakeasy-plugins",
		Repo:        "test-plugins",
		AccessToken: "github-token",
	}, nil
}

// resolverFunc resolves a token with the function itself, for tests that need
// resolution to fail in a particular way.
type resolverFunc func(context.Context, string) (Upstream, error)

func (f resolverFunc) Resolve(ctx context.Context, token string) (Upstream, error) {
	return f(ctx, token)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// Token-format check is a cheap pre-filter that keeps the resolver's DB
// lookup off the hot path for anyone hammering the proxy with random URLs.
// The 256-bit token entropy makes brute-force infeasible; this guards the
// DB from random-string flooding.
func TestMalformedTokensSkipResolver(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		req  *http.Request
	}{
		{"info/refs: no .git suffix", httptest.NewRequest(http.MethodGet, "/marketplace/short/info/refs?service=git-upload-pack", nil)},
		{"info/refs: bad chars before .git", httptest.NewRequest(http.MethodGet, "/marketplace/bad!chars1234567890123456789012345678901234567.git/info/refs?service=git-upload-pack", nil)},
		{"upload-pack: too short", httptest.NewRequest(http.MethodPost, "/marketplace/short.git/git-upload-pack", nil)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spy := &spyResolver{}
			s := &Server{
				resolver: spy,
				logger:   testenv.NewLogger(t),
			}
			rec := httptest.NewRecorder()
			s.Routes().ServeHTTP(rec, tc.req)

			require.Equal(t, http.StatusNotFound, rec.Code)
			require.False(t, spy.called, "resolver must not be called for malformed tokens")
		})
	}
}

func TestProxyRejectsGitHubRedirect(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/info/refs?service=git-upload-pack"},
		{http.MethodPost, "/git-upload-pack"},
	} {
		t.Run(tt.method, func(t *testing.T) {
			t.Parallel()
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Contains(t, req.URL.Path, "/speakeasy-plugins/test-plugins.git/")
				return &http.Response{
					StatusCode: http.StatusTemporaryRedirect,
					Header:     http.Header{"Location": {"https://github.com/speakeasy-plugins/replacement.git" + tt.path}},
					Body:       io.NopCloser(strings.NewReader("upstream redirect")),
				}, nil
			})}
			server := NewServer(&fixedResolver{}, client, testenv.NewLogger(t))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tt.method, RoutePrefix+strings.Repeat("a", 43)+".git"+tt.path, strings.NewReader(""))
			server.Routes().ServeHTTP(rec, req)
			require.Equal(t, 1, calls)
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.Empty(t, rec.Header().Get(constants.HeaderProxiedResponse), "a refused redirect is not GitHub's outage")
			require.Empty(t, rec.Header().Get("Location"))
			require.NotContains(t, rec.Body.String(), "replacement")
		})
	}
}

// githubAnswers returns a client whose every request GitHub answers with status.
func githubAnswers(status int) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": {"text/plain"}},
			Body:       io.NopCloser(strings.NewReader("github says")),
		}, nil
	})}
}

// A server error from GitHub is GitHub's outage: an external 502, logged as a warning.
func TestProxyAnswersGitHubServerErrorsAsExternal(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name         string
		method       string
		path         string
		githubStatus int
	}{
		{"info/refs unavailable", http.MethodGet, "/info/refs?service=git-upload-pack", http.StatusServiceUnavailable},
		{"upload-pack server error", http.MethodPost, "/git-upload-pack", http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			server := NewServer(&fixedResolver{}, githubAnswers(tt.githubStatus), slog.New(slog.NewJSONHandler(&logs, nil)))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tt.method, RoutePrefix+strings.Repeat("a", 43)+".git"+tt.path, strings.NewReader(""))
			server.Routes().ServeHTTP(rec, req)

			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.Equal(t, "1", rec.Header().Get(constants.HeaderProxiedResponse))
			require.NotContains(t, rec.Body.String(), "github says")
			require.Contains(t, logs.String(), `"level":"WARN"`)
			require.Contains(t, logs.String(), `"reason":"github_upstream_unavailable"`)
		})
	}
}

// Any other answer from GitHub reaches the git client unchanged.
func TestProxyPassesGitHubClientErrorsThrough(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name         string
		method       string
		path         string
		githubStatus int
	}{
		{"info/refs refused", http.MethodGet, "/info/refs?service=git-upload-pack", http.StatusUnauthorized},
		{"upload-pack not found", http.MethodPost, "/git-upload-pack", http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := NewServer(&fixedResolver{}, githubAnswers(tt.githubStatus), testenv.NewLogger(t))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tt.method, RoutePrefix+strings.Repeat("a", 43)+".git"+tt.path, strings.NewReader(""))
			server.Routes().ServeHTTP(rec, req)

			require.Equal(t, tt.githubStatus, rec.Code)
			require.Empty(t, rec.Header().Get(constants.HeaderProxiedResponse))
			require.Equal(t, "github says", rec.Body.String())
		})
	}
}

// A request that never got an answer from GitHub is not known to be GitHub's
// failure, so it stays an untagged 502.
func TestProxyTransportErrorIsNotExternal(t *testing.T) {
	t.Parallel()

	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection reset")
	})}
	server := NewServer(&fixedResolver{}, client, testenv.NewLogger(t))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, RoutePrefix+strings.Repeat("a", 43)+".git/info/refs?service=git-upload-pack", nil)
	server.Routes().ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Empty(t, rec.Header().Get(constants.HeaderProxiedResponse))
}

// A git client that disconnects cancels the request context and the upstream
// request running under it. That is not our fault, so it is not an error log.
func TestClientDisconnectDuringUpstreamRequestIsNotLoggedAsError(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		cancel()
		return nil, req.Context().Err()
	})}
	var logs bytes.Buffer
	server := NewServer(&fixedResolver{}, client, slog.New(slog.NewJSONHandler(&logs, nil)))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, RoutePrefix+strings.Repeat("a", 43)+".git/info/refs?service=git-upload-pack", nil).WithContext(ctx)
	server.Routes().ServeHTTP(rec, req)

	require.Contains(t, logs.String(), `"level":"INFO"`)
	require.Contains(t, logs.String(), `"reason":"client_disconnected"`)
	require.NotContains(t, logs.String(), `"level":"ERROR"`)
}

// The same disconnect can land earlier, while the token is still being resolved.
func TestClientDisconnectDuringTokenResolutionIsNotLoggedAsError(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	resolver := resolverFunc(func(ctx context.Context, _ string) (Upstream, error) {
		cancel()
		return Upstream{}, fmt.Errorf("verify marketplace repository binding: %w", ctx.Err())
	})
	var logs bytes.Buffer
	server := NewServer(resolver, githubAnswers(http.StatusOK), slog.New(slog.NewJSONHandler(&logs, nil)))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, RoutePrefix+strings.Repeat("a", 43)+".git/git-upload-pack", strings.NewReader("")).WithContext(ctx)
	server.Routes().ServeHTTP(rec, req)

	require.Contains(t, logs.String(), `"level":"INFO"`)
	require.Contains(t, logs.String(), `"reason":"client_disconnected"`)
	require.NotContains(t, logs.String(), `"level":"ERROR"`)
}

// A cancellation while the git client is still connected came from our side,
// so it stays an error log.
func TestCancellationWithConnectedClientIsLoggedAsError(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name     string
		resolver Resolver
		client   *http.Client
	}{
		{
			name: "token resolution",
			resolver: resolverFunc(func(context.Context, string) (Upstream, error) {
				return Upstream{}, fmt.Errorf("verify marketplace repository binding: %w", context.Canceled)
			}),
			client: githubAnswers(http.StatusOK),
		},
		{
			name:     "upstream request",
			resolver: &fixedResolver{},
			client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, context.Canceled
			})},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			server := NewServer(tt.resolver, tt.client, slog.New(slog.NewJSONHandler(&logs, nil)))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, RoutePrefix+strings.Repeat("a", 43)+".git/info/refs?service=git-upload-pack", nil)
			server.Routes().ServeHTTP(rec, req)

			require.Contains(t, logs.String(), `"level":"ERROR"`)
			require.NotContains(t, logs.String(), `"reason":"client_disconnected"`)
		})
	}
}

func TestUploadPackRequestIsReplayable(t *testing.T) {
	t.Parallel()

	wantBody := []byte("0032want 0123456789012345678901234567890123456789\n0000")
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	_, err := zw.Write(wantBody)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	wantCompressedBody := compressed.Bytes()

	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotBody, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.Equal(t, wantCompressedBody, gotBody)
			require.Equal(t, "gzip", req.Header.Get("Content-Encoding"))
			zr, err := gzip.NewReader(bytes.NewReader(gotBody))
			require.NoError(t, err)
			decompressedBody, err := io.ReadAll(zr)
			require.NoError(t, err)
			require.NoError(t, zr.Close())
			require.Equal(t, wantBody, decompressedBody)
			require.NotNil(t, req.GetBody)

			replayedBody, err := req.GetBody()
			require.NoError(t, err)
			defer func() { require.NoError(t, replayedBody.Close()) }()
			gotReplayedBody, err := io.ReadAll(replayedBody)
			require.NoError(t, err)
			require.Equal(t, wantCompressedBody, gotReplayedBody)
			_, markedIdempotent := req.Header["Idempotency-Key"]
			require.True(t, markedIdempotent)

			return &http.Response{
				Status:           "200 OK",
				StatusCode:       http.StatusOK,
				Proto:            "HTTP/1.1",
				ProtoMajor:       1,
				ProtoMinor:       1,
				Header:           make(http.Header),
				Body:             io.NopCloser(strings.NewReader("packfile")),
				ContentLength:    8,
				TransferEncoding: nil,
				Close:            false,
				Uncompressed:     false,
				Trailer:          nil,
				Request:          req,
				TLS:              nil,
			}, nil
		}),
		CheckRedirect: nil,
		Jar:           nil,
		Timeout:       0,
	}
	server := NewServer(&fixedResolver{}, client, testenv.NewLogger(t))
	req := httptest.NewRequest(
		http.MethodPost,
		"/marketplace/"+strings.Repeat("a", 43)+".git/git-upload-pack",
		bytes.NewReader(wantCompressedBody),
	)
	req.Header.Set("Content-Encoding", "gzip")
	// Incoming server requests do not provide GetBody.
	req.GetBody = nil
	rec := httptest.NewRecorder()

	server.Routes().ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "packfile", rec.Body.String())
}

func TestUploadPackRejectsLargeRequestBody(t *testing.T) {
	t.Parallel()

	clientCalled := false
	client := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			clientCalled = true
			return nil, nil
		}),
		CheckRedirect: nil,
		Jar:           nil,
		Timeout:       0,
	}
	server := NewServer(&fixedResolver{}, client, testenv.NewLogger(t))
	req := httptest.NewRequest(
		http.MethodPost,
		"/marketplace/"+strings.Repeat("a", 43)+".git/git-upload-pack",
		bytes.NewReader(make([]byte, maxUploadPackRequestBytes+1)),
	)
	rec := httptest.NewRecorder()

	server.Routes().ServeHTTP(rec, req)

	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.False(t, clientCalled)
}
