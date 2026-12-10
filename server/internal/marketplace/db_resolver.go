package marketplace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

// RepositoryClient verifies the current GitHub repository identity and returns
// a client whose installation token is scoped to that repository ID.
type RepositoryClient interface {
	ForRepository(ctx context.Context, installationID, repositoryID int64, owner, name string) (*ghclient.Client, error)
}

// DBResolver resolves a marketplace URL token to a verified repository binding
// and obtains a repository-scoped credential for Git fetches.
type DBResolver struct {
	logger  *slog.Logger
	queries *pluginsrepo.Queries
	github  RepositoryClient
	local   bool

	now        func() time.Time
	mu         sync.Mutex
	repository map[verifiedRepositoryKey]verifiedRepository
}

// verifiedRepositoryTTL bounds how long a live identity check is reused. A
// single clone or fetch makes several Git requests in quick succession; this
// lets them share one GitHub API call, while a deleted, renamed, or public
// repository still stops resolving within seconds.
const verifiedRepositoryTTL = 10 * time.Second

const verifiedRepositoryCacheLimit = 1024

// verifiedRepositoryKey identifies a repository by GitHub's immutable IDs,
// never by its name, which can be reused by a different repository.
type verifiedRepositoryKey struct {
	installationID int64
	repositoryID   int64
}

type verifiedRepository struct {
	owner     string
	name      string
	client    *ghclient.Client
	expiresAt time.Time
}

func NewDBResolver(logger *slog.Logger, db *pgxpool.Pool, github RepositoryClient) *DBResolver {
	return &DBResolver{
		logger:     logger.With(attr.SlogComponent("marketplace")),
		queries:    pluginsrepo.New(db),
		github:     github,
		local:      false,
		now:        time.Now,
		mu:         sync.Mutex{},
		repository: make(map[verifiedRepositoryKey]verifiedRepository),
	}
}

// NewLocalDBResolver resolves the same opaque marketplace tokens as production
// without minting a GitHub installation token. It is used only with LocalServer,
// which reads from the standard local in-memory publisher rather than GitHub.
func NewLocalDBResolver(logger *slog.Logger, db *pgxpool.Pool) *DBResolver {
	return &DBResolver{
		logger:     logger.With(attr.SlogComponent("marketplace")),
		queries:    pluginsrepo.New(db),
		github:     nil,
		local:      true,
		now:        time.Now,
		mu:         sync.Mutex{},
		repository: nil,
	}
}

func (r *DBResolver) Resolve(ctx context.Context, token string) (Upstream, error) {
	if token == "" {
		return Upstream{}, ErrNotFound
	}

	conn, err := r.lookup(ctx, token)
	if err != nil {
		return Upstream{}, err
	}

	if r.local {
		return Upstream{Token: token, Owner: conn.RepoOwner, Repo: conn.RepoName, AccessToken: ""}, nil
	}

	binding, err := r.queries.GetPluginRepositoryBinding(ctx, conn.ProjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		r.logger.InfoContext(ctx, "refuse marketplace repository binding",
			attr.SlogProjectID(conn.ProjectID.String()), attr.SlogReason("missing_repository_binding"))
		return Upstream{}, ErrNotFound
	}
	if err != nil {
		return Upstream{}, fmt.Errorf("get marketplace repository binding: %w", err)
	}
	if binding.InstallationID != conn.InstallationID ||
		!strings.EqualFold(binding.RepoOwner, conn.RepoOwner) ||
		!strings.EqualFold(binding.RepoName, conn.RepoName) {
		r.logger.InfoContext(ctx, "refuse marketplace repository binding",
			attr.SlogProjectID(conn.ProjectID.String()), attr.SlogReason("mismatched_repository_binding"))
		return Upstream{}, ErrNotFound
	}

	client, err := r.verifiedRepository(ctx, binding)
	switch {
	case errors.Is(err, ghclient.ErrRepositoryNotAccessible):
		// GitHub refused a token for the pinned repository ID: the repository
		// was deleted, left the installation, or the ID is wrong.
		r.logger.InfoContext(ctx, "refuse marketplace repository binding",
			attr.SlogProjectID(conn.ProjectID.String()), attr.SlogReason("repository_not_accessible"))
		return Upstream{}, ErrNotFound
	case errors.Is(err, ghclient.ErrRepositoryConflict) || errors.Is(err, ghclient.ErrRepoNotFound):
		r.logger.InfoContext(ctx, "refuse marketplace repository binding",
			attr.SlogProjectID(conn.ProjectID.String()), attr.SlogReason("unverified_repository_identity"))
		return Upstream{}, ErrNotFound
	case errors.Is(err, ghclient.ErrServerError):
		return Upstream{}, fmt.Errorf("verify marketplace repository binding: %w: %w", ErrUpstreamUnavailable, err)
	case err != nil:
		return Upstream{}, fmt.Errorf("verify marketplace repository binding: %w", err)
	}
	accessToken, err := client.InstallationToken(ctx, binding.InstallationID)
	if errors.Is(err, ghclient.ErrRepositoryNotAccessible) {
		r.forgetRepository(binding)
		r.logger.InfoContext(ctx, "refuse marketplace repository binding",
			attr.SlogProjectID(conn.ProjectID.String()), attr.SlogReason("repository_not_accessible"))
		return Upstream{}, ErrNotFound
	}
	if errors.Is(err, ghclient.ErrServerError) {
		return Upstream{}, fmt.Errorf("get marketplace repository token: %w: %w", ErrUpstreamUnavailable, err)
	}
	if err != nil {
		return Upstream{}, fmt.Errorf("get marketplace repository token: %w", err)
	}
	return Upstream{
		Token:       token,
		Owner:       binding.RepoOwner,
		Repo:        binding.RepoName,
		AccessToken: accessToken,
	}, nil
}

// verifiedRepository returns a client scoped to the binding's repository ID
// after checking the repository's live identity and visibility on GitHub. A
// successful check is reused for verifiedRepositoryTTL. The cached entry must
// also match the binding's current name, so a renamed binding is checked again.
func (r *DBResolver) verifiedRepository(ctx context.Context, binding pluginsrepo.PluginRepositoryBinding) (*ghclient.Client, error) {
	key := verifiedRepositoryKey{installationID: binding.InstallationID, repositoryID: binding.RepositoryID}
	now := r.now()

	r.mu.Lock()
	entry, ok := r.repository[key]
	r.mu.Unlock()
	if ok && now.Before(entry.expiresAt) &&
		strings.EqualFold(entry.owner, binding.RepoOwner) && strings.EqualFold(entry.name, binding.RepoName) {
		return entry.client, nil
	}

	client, err := r.github.ForRepository(ctx, binding.InstallationID, binding.RepositoryID, binding.RepoOwner, binding.RepoName)
	if err != nil {
		r.forgetRepository(binding)
		return nil, fmt.Errorf("verify bound repository: %w", err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.repository) >= verifiedRepositoryCacheLimit {
		for k, e := range r.repository {
			if !now.Before(e.expiresAt) {
				delete(r.repository, k)
			}
		}
		if len(r.repository) >= verifiedRepositoryCacheLimit {
			clear(r.repository)
		}
	}
	r.repository[key] = verifiedRepository{
		owner:     binding.RepoOwner,
		name:      binding.RepoName,
		client:    client,
		expiresAt: now.Add(verifiedRepositoryTTL),
	}
	return client, nil
}

func (r *DBResolver) forgetRepository(binding pluginsrepo.PluginRepositoryBinding) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.repository, verifiedRepositoryKey{installationID: binding.InstallationID, repositoryID: binding.RepositoryID})
}

// lookup finds the connection a token belongs to by the token's hash. A token
// whose organization is disabled is not found, so no installation token is
// minted for it. Until the marketplace token backfill moves every connection,
// a token stored in the deprecated plaintext column still resolves; each such
// lookup is logged so the backfill's progress shows in the logs.
func (r *DBResolver) lookup(ctx context.Context, token string) (pluginsrepo.PluginGithubConnection, error) {
	row, err := r.queries.ResolveGitHubConnectionByMarketplaceToken(ctx, pluginsrepo.ResolveGitHubConnectionByMarketplaceTokenParams{
		MarketplaceTokenHash: pgtype.Text{String: marketplacetokens.Hash(token), Valid: true},
		MarketplaceToken:     token,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return pluginsrepo.PluginGithubConnection{}, ErrNotFound
	case err != nil:
		return pluginsrepo.PluginGithubConnection{}, fmt.Errorf("lookup connection by marketplace token: %w", err)
	}

	if row.OrganizationDisabled {
		r.logger.InfoContext(ctx, "refuse marketplace token for disabled organization",
			attr.SlogProjectID(row.PluginGithubConnection.ProjectID.String()), attr.SlogReason("organization_disabled"))
		return pluginsrepo.PluginGithubConnection{}, ErrNotFound
	}

	if row.PlaintextToken {
		r.logger.InfoContext(ctx, "marketplace token resolved from the plaintext column; run the marketplace token backfill",
			attr.SlogProjectID(row.PluginGithubConnection.ProjectID.String()))
	}

	return row.PluginGithubConnection, nil
}
