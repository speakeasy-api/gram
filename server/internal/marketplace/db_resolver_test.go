package marketplace_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/marketplace"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens/marketplacetokenstest"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
	}
	infra = res
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
	}
	os.Exit(code)
}

// newConnection creates an organization, a project and its GitHub connection
// without a marketplace token, and returns the database, organization and
// project.
func newConnection(t *testing.T) (*pgxpool.Pool, string, uuid.UUID) {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := "org_" + uuid.NewString()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Marketplace Resolver Org",
		Slug:        "marketplace-resolver-" + uuid.NewString(),
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	project, err := projectsrepo.New(conn).CreateProject(t.Context(), projectsrepo.CreateProjectParams{
		Name:           "Marketplace Resolver Project",
		Slug:           "marketplace-resolver-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	_, err = pluginsrepo.New(conn).UpsertGitHubConnection(t.Context(), pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID:                project.ID,
		OrganizationID:           conv.ToPGText(orgID),
		InstallationID:           1,
		RepoOwner:                "resolver-owner",
		RepoName:                 "resolver-" + uuid.NewString(),
		PublishedMcpFingerprints: nil,
		PublishedHooksVersion:    pgtype.Text{String: "", Valid: false},
		PublishedHooksConfig:     nil,
	})
	require.NoError(t, err)

	return conn, orgID, project.ID
}

func TestDBResolverResolvesAHashedToken(t *testing.T) {
	t.Parallel()

	conn, _, projectID := newConnection(t)
	token, err := marketplacetokens.Mint()
	require.NoError(t, err)
	marketplacetokenstest.Plant(t, conn, projectID, token)

	upstream, err := marketplace.NewLocalDBResolver(testenv.NewLogger(t), conn).Resolve(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, "resolver-owner", upstream.Owner)
}

func TestDBResolverResolvesAPlaintextTokenTheBackfillHasNotMoved(t *testing.T) {
	t.Parallel()

	conn, _, projectID := newConnection(t)
	token, err := marketplacetokens.Mint()
	require.NoError(t, err)
	marketplacetokenstest.PlantLegacy(t, conn, projectID, token)

	upstream, err := marketplace.NewLocalDBResolver(testenv.NewLogger(t), conn).Resolve(t.Context(), token)
	require.NoError(t, err, "install URLs handed out before tokens were hashed keep working")
	require.Equal(t, "resolver-owner", upstream.Owner)
}

func TestDBResolverRefusesATokenWhileItsOrganizationIsDisabled(t *testing.T) {
	t.Parallel()

	conn, orgID, projectID := newConnection(t)
	token, err := marketplacetokens.Mint()
	require.NoError(t, err)
	marketplacetokenstest.Plant(t, conn, projectID, token)
	resolver := marketplace.NewLocalDBResolver(testenv.NewLogger(t), conn)

	_, err = adminrepo.New(conn).AdminDisableOrganization(t.Context(), orgID)
	require.NoError(t, err)
	_, err = resolver.Resolve(t.Context(), token)
	require.ErrorIs(t, err, marketplace.ErrNotFound)

	_, err = adminrepo.New(conn).AdminEnableOrganization(t.Context(), orgID)
	require.NoError(t, err)
	upstream, err := resolver.Resolve(t.Context(), token)
	require.NoError(t, err, "re-enabling the organization restores the same install URL")
	require.Equal(t, "resolver-owner", upstream.Owner)
}

func TestDBResolverRejectsAnUnknownToken(t *testing.T) {
	t.Parallel()

	conn, _, projectID := newConnection(t)
	token, err := marketplacetokens.Mint()
	require.NoError(t, err)
	marketplacetokenstest.Plant(t, conn, projectID, token)
	other, err := marketplacetokens.Mint()
	require.NoError(t, err)

	_, err = marketplace.NewLocalDBResolver(testenv.NewLogger(t), conn).Resolve(t.Context(), other)
	require.ErrorIs(t, err, marketplace.ErrNotFound)

	// A token's hash is not itself a token: a URL built from a leaked hash
	// does not resolve.
	_, err = marketplace.NewLocalDBResolver(testenv.NewLogger(t), conn).Resolve(t.Context(), marketplacetokens.Hash(token))
	require.ErrorIs(t, err, marketplace.ErrNotFound)
}

type githubTransport func(*http.Request) (*http.Response, error)

func (f githubTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestMarketplaceProxyRequiresVerifiedRepositoryBinding(t *testing.T) {
	t.Parallel()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	privateKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	for _, tt := range []struct {
		name               string
		installBinding     int64
		githubRepositoryID int64
		githubStatus       int
		wantStatus         int
		wantRequests       []string
		wantRefusal        string
		mintStatus         int
	}{
		{"missing binding", 0, 0, 0, http.StatusNotFound, nil, "missing_repository_binding", http.StatusCreated},
		{"mismatched installation", 2, 0, 0, http.StatusNotFound, nil, "mismatched_repository_binding", http.StatusCreated},
		{"repository outside installation", 1, 0, 0, http.StatusNotFound, []string{"mint"}, "repository_not_accessible", http.StatusUnprocessableEntity},
		{"deleted repository", 1, 0, 0, http.StatusNotFound, []string{"mint"}, "repository_not_accessible", http.StatusNotFound},
		{"token unavailable", 1, 0, 0, http.StatusBadGateway, []string{"mint"}, "", http.StatusInternalServerError},
		{"token refused", 1, 0, 0, http.StatusInternalServerError, []string{"mint"}, "", http.StatusUnauthorized},
		{"replacement repository", 1, 99, http.StatusOK, http.StatusNotFound, []string{"mint", "verify"}, "unverified_repository_identity", http.StatusCreated},
		{"verification unavailable", 1, 0, http.StatusServiceUnavailable, http.StatusBadGateway, []string{"mint", "verify"}, "", http.StatusCreated},
		{"verification refused", 1, 0, http.StatusForbidden, http.StatusInternalServerError, []string{"mint", "verify"}, "", http.StatusCreated},
		{"verified binding", 1, 42, http.StatusOK, http.StatusOK, []string{"mint", "verify", "download"}, "", http.StatusCreated},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			db, _, projectID := newConnection(t)
			queries := pluginsrepo.New(db)
			conn, err := queries.GetGitHubConnection(t.Context(), projectID)
			require.NoError(t, err)
			token, err := marketplacetokens.Mint()
			require.NoError(t, err)
			marketplacetokenstest.Plant(t, db, projectID, token)
			if tt.installBinding != 0 {
				require.NoError(t, queries.InsertPluginRepositoryBinding(t.Context(), pluginsrepo.InsertPluginRepositoryBindingParams{
					ProjectID: projectID, RepositoryID: 42, InstallationID: tt.installBinding,
					RepoOwner: conn.RepoOwner, RepoName: conn.RepoName,
				}))
			}

			var requests []string
			httpClient := &http.Client{Transport: githubTransport(func(req *http.Request) (*http.Response, error) {
				var status int
				var body string
				switch req.URL.Host + req.URL.Path {
				case "api.github.com/app/installations/1/access_tokens":
					requests = append(requests, "mint")
					payload, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.JSONEq(t, `{"repository_ids":[42]}`, string(payload))
					status = tt.mintStatus
					body = fmt.Sprintf(`{"token":"scoped-token","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
				case "api.github.com/repos/" + conn.RepoOwner + "/" + conn.RepoName:
					requests = append(requests, "verify")
					require.Equal(t, "token scoped-token", req.Header.Get("Authorization"))
					status = tt.githubStatus
					payload, err := json.Marshal(map[string]any{"id": tt.githubRepositoryID, "full_name": conn.RepoOwner + "/" + conn.RepoName, "private": true, "visibility": "private"})
					require.NoError(t, err)
					body = string(payload)
				case "github.com/" + conn.RepoOwner + "/" + conn.RepoName + ".git/info/refs",
					"github.com/" + conn.RepoOwner + "/" + conn.RepoName + ".git/git-upload-pack":
					requests = append(requests, "download")
					user, password, ok := req.BasicAuth()
					require.True(t, ok)
					require.Equal(t, "x-access-token", user)
					require.Equal(t, "scoped-token", password)
					status = http.StatusOK
					body = "git refs"
				default:
					t.Fatalf("unexpected outbound request: %s %s", req.Method, req.URL)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			github, err := ghclient.NewClient(1, privateKey, httpClient, testenv.NewTracerProvider(t))
			require.NoError(t, err)
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			now := time.Now()
			resolver := marketplace.NewDBResolver(logger, db, github)
			marketplace.SetResolverClock(resolver, func() time.Time { return now })
			server := marketplace.NewServer(resolver, httpClient, logger)
			rec := httptest.NewRecorder()
			server.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
				marketplace.RoutePrefix+token+".git/info/refs?service=git-upload-pack", nil))
			require.Equal(t, tt.wantStatus, rec.Code)
			require.Equal(t, tt.wantRequests, requests)
			// Only GitHub's own failures are answered as external, so ours still alert.
			switch tt.wantStatus {
			case http.StatusBadGateway:
				require.Equal(t, "1", rec.Header().Get(constants.HeaderProxiedResponse))
				require.Contains(t, logs.String(), `"level":"WARN","msg":"resolve token"`)
				require.Contains(t, logs.String(), `"reason":"github_upstream_unavailable"`)
				require.NotContains(t, logs.String(), `"level":"ERROR"`)
			case http.StatusInternalServerError:
				require.Empty(t, rec.Header().Get(constants.HeaderProxiedResponse))
				require.Contains(t, logs.String(), `"level":"ERROR","msg":"resolve token"`)
				require.NotContains(t, logs.String(), "github_upstream_unavailable")
			default:
				require.Empty(t, rec.Header().Get(constants.HeaderProxiedResponse))
				require.NotContains(t, logs.String(), "github_upstream_unavailable")
			}
			require.NotContains(t, logs.String(), token)
			require.NotContains(t, logs.String(), "scoped-token")
			if tt.wantRefusal != "" {
				require.Contains(t, logs.String(), `"reason":"`+tt.wantRefusal+`"`)
				require.Contains(t, logs.String(), projectID.String())
			} else {
				require.NotContains(t, logs.String(), "refuse marketplace repository binding")
			}
			if tt.wantStatus == http.StatusOK {
				rec = httptest.NewRecorder()
				server.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost,
					marketplace.RoutePrefix+token+".git/git-upload-pack", strings.NewReader("want")))
				require.Equal(t, http.StatusOK, rec.Code)
				// Requests of one fetch share the repository-scoped token and
				// the live identity check.
				require.Equal(t, []string{"mint", "verify", "download", "download"}, requests)

				// Once the check is a few seconds old, the next Git request
				// checks the repository's identity and visibility again.
				now = now.Add(11 * time.Second)
				rec = httptest.NewRecorder()
				server.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
					marketplace.RoutePrefix+token+".git/info/refs?service=git-upload-pack", nil))
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, []string{"mint", "verify", "download", "download", "verify", "download"}, requests)
			}
		})
	}
}
