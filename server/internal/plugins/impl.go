package plugins

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	redisCache "github.com/go-redis/cache/v9"

	srv "github.com/speakeasy-api/gram/server/gen/http/plugins/server"
	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/hooksrollout"
	"github.com/speakeasy-api/gram/server/internal/hostedmcp"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/marketplace"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/visibility"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	pluginassignments "github.com/speakeasy-api/gram/server/internal/plugins/assignments"
	"github.com/speakeasy-api/gram/server/internal/plugins/configwrite"
	"github.com/speakeasy-api/gram/server/internal/plugins/installmode"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
	"github.com/speakeasy-api/gram/server/internal/staff"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// GitHub usernames: 1-39 chars, starts with alphanumeric, alphanumeric or hyphen.
// Strict enough to prevent path traversal in API URL construction.
var validGitHubUsername = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}$`)

// marketplaceCollaboratorPermission is admin because some marketplace setup
// (e.g. Cursor's "Serve Marketplace From Cursor") requires repo admin.
const marketplaceCollaboratorPermission = "admin"

// GitHubPublisher provisions repositories and opens identity-scoped clients.
type GitHubPublisher interface {
	CreatePrivateRepository(ctx context.Context, installationID int64, owner, name string) (int64, error)
	ForRepository(ctx context.Context, installationID, repositoryID int64, owner, name string) (GitHubRepository, error)
}

// GitHubRepository operates with an installation token restricted to a single repository.
type GitHubRepository interface {
	PushFiles(ctx context.Context, installationID int64, owner, repo, branch, commitMsg string, files map[string][]byte) (string, error)
	AddCollaborator(ctx context.Context, installationID int64, owner, repo, username, permission string) error
	HasDirectCollaborator(ctx context.Context, installationID int64, owner, repo string) (bool, error)
	// GetRepoFiles returns the current published files so a publish can carry an
	// unchanged plugin component (hooks or MCP) verbatim into a fresh push,
	// leaving the other component's files and configuration untouched. A non-nil
	// include restricts the result (and the blobs fetched) to accepted paths.
	// Returns ghclient.ErrRepoNotFound when nothing has been published yet.
	GetRepoFiles(ctx context.Context, installationID int64, owner, repo, branch string, include func(path string) bool) (map[string][]byte, error)
	// GetFileContent returns one file's raw content from the given branch.
	// GetPublishStatus uses it to read the live plugin.json manifest version
	// without walking the whole repo. Returns ghclient.ErrFileNotFound when
	// the repo, branch, or path is absent.
	GetFileContent(ctx context.Context, installationID int64, owner, repo, branch, path string) ([]byte, error)
}

// GitHubConfig holds the configured GitHub client and the Speakeasy-owned org
// where plugin repos are created. Nil means GitHub publishing is disabled.
type GitHubConfig struct {
	Client         GitHubPublisher
	Org            string
	InstallationID int64
}

// GitHubConfigInput is the deployment-time configuration for plugin
// GitHub publishing. All fields must be set together (the feature is on) or
// all must be unset (the feature is off). Pass to NewGitHubConfig.
//
// Client is constructed by the caller (typically once in cmd/gram, then
// shared with other consumers like the marketplace proxy that need to mint
// installation tokens against the same App).
type GitHubConfigInput struct {
	Client         *ghclient.Client
	Org            string
	InstallationID int64
}

// NewGitHubConfig validates a GitHubConfigInput holistically and returns:
//   - (nil, nil)        when no fields are set: feature is disabled
//   - (config, nil)     when all fields are set: feature is enabled
//   - (nil, error)      when only some fields are set: deployment is misconfigured
//
// The all-or-nothing check prevents the silent-disable footgun where setting
// two of three inputs (e.g. forgetting GRAM_PLUGINS_GITHUB_ORG) leaves the
// deployment running with publishing inexplicably off.
func NewGitHubConfig(in GitHubConfigInput) (*GitHubConfig, error) {
	set := 0
	missing := []string{}
	if in.Client != nil {
		set++
	} else {
		missing = append(missing, "plugins-github-client")
	}
	if in.Org != "" {
		set++
	} else {
		missing = append(missing, "plugins-github-org")
	}
	if in.InstallationID != 0 {
		set++
	} else {
		missing = append(missing, "plugins-github-installation-id")
	}

	switch set {
	case 0:
		return nil, nil
	case 3:
		return &GitHubConfig{
			Client:         githubProvisioner{in.Client},
			Org:            in.Org,
			InstallationID: in.InstallationID,
		}, nil
	default:
		return nil, fmt.Errorf("plugin github publishing requires client, plugins-github-org, plugins-github-installation-id; missing: %s", strings.Join(missing, ", "))
	}
}

type Service struct {
	legacyHooksPassive legacyHooksPassive

	tracer    trace.Tracer
	logger    *slog.Logger
	db        *pgxpool.Pool
	repo      *repo.Queries
	auth      *auth.Auth
	authz     *authz.Engine
	audit     *audit.Logger
	cache     cache.Cache
	github    *GitHubConfig
	serverURL string
	keyPrefix string
	// hooksPins and features drive the phased hooks rollout gate applied to
	// every publish (see publishProject): the admin-managed pins decide, and the
	// legacy FlagHooksRollout payload covers orgs no pin applies to yet. Both
	// the automated publisher (NewPublisher) and the dashboard service
	// (NewService) set them, so interactive publishes are gated too. Either one
	// failing or missing fails CLOSED — non-canary orgs are treated as not
	// eligible and carry their existing hooks — so it can never force-advance
	// an org.
	hooksPins hooksrollout.PinReader
	features  feature.Provider
	// publisher enqueues the republish that propagates a plugin change to the
	// project's marketplace repo. Nil on the automated publisher (which is
	// itself the thing doing the publishing) and in tests; signalPublish is a
	// no-op then.
	publisher             PluginPublishSignaler
	publicationRequests   PublicationRequests
	distributionAdmission *admission.Guard

	// orgHosts resolves the platform host stored as an organization's default
	// host, which generated plugins use for server routes and MCP addresses.
	// Nil, or an organization without a stored platform host, uses serverURL.
	orgHosts *orghost.Resolver

	// staffOrg is the deployment's Speakeasy staff organization, which always
	// receives the current hooksGeneratorVersion immediately.
	staffOrg staff.Organization

	// marketplaceTokens mints a connection's marketplace token on its first
	// publish and opens it to show the marketplace URL again.
	marketplaceTokens *marketplacetokens.Tokens
}

var (
	_ gen.Service = (*Service)(nil)
	_ gen.Auther  = (*Service)(nil)
)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	cacheImpl cache.Cache,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	github *GitHubConfig,
	env string,
	serverURL string,
	features feature.Provider,
	publisher PluginPublishSignaler,
	staffOrg staff.Organization,
	marketplaceTokens *marketplacetokens.Tokens,
) *Service {
	logger = logger.With(attr.SlogComponent("plugins"))

	return &Service{
		legacyHooksPassive: newLegacyHooksPassive(),
		tracer:             tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/plugins"),
		logger:             logger,
		db:                 db,
		repo:               repo.New(db),
		auth:               auth.New(logger, db, sessions, authzEngine),
		authz:              authzEngine,
		audit:              auditLogger,
		cache:              cacheImpl,
		github:             github,
		serverURL:          serverURL,
		keyPrefix:          auth.APIKeyPrefix(env),
		// hooksPins and features gate human/dashboard-initiated hook-output
		// changes (marketplace rename via UpdateMarketplaceSettings,
		// browser-login toggle via productfeatures) on the phased hooks rollout,
		// mirroring the automated publisher.
		hooksPins:             hooksrollout.NewStore(db),
		features:              features,
		publisher:             publisher,
		publicationRequests:   PublicationRequests{Enabled: false},
		distributionAdmission: admission.NewGuard(),
		orgHosts:              nil,
		staffOrg:              staffOrg,
		marketplaceTokens:     marketplaceTokens,
	}
}

func (s *Service) WithPublicationRequests(enabled bool) *Service {
	s.publicationRequests.Enabled = enabled
	return s
}

func NewPublisher(
	logger *slog.Logger,
	db *pgxpool.Pool,
	auditLogger *audit.Logger,
	github *GitHubConfig,
	env string,
	serverURL string,
	features feature.Provider,
	staffOrg staff.Organization,
	marketplaceTokens *marketplacetokens.Tokens,
) *Service {
	logger = logger.With(attr.SlogComponent("plugins"))

	return &Service{
		legacyHooksPassive: newLegacyHooksPassive(),
		tracer:             nil,
		logger:             logger,
		db:                 db,
		repo:               repo.New(db),
		auth:               nil,
		authz:              nil,
		audit:              auditLogger,
		cache:              nil,
		github:             github,
		serverURL:          serverURL,
		keyPrefix:          auth.APIKeyPrefix(env),
		hooksPins:          hooksrollout.NewStore(db),
		features:           features,
		// The publisher runs the publish workflow itself; it never signals one.
		publisher:             nil,
		publicationRequests:   PublicationRequests{Enabled: false},
		distributionAdmission: admission.NewGuard(),
		orgHosts:              nil,
		staffOrg:              staffOrg,
		marketplaceTokens:     marketplaceTokens,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(
		mux,
		srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil),
	)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	// Only the minimal discovery handlers own skill-scoped project access.
	// Keep the existing upstream project checks for every full/admin endpoint.
	switch ctx.Value(goa.MethodKey) {
	case "listDistributionPlugins", "getDistributionPlugin":
		return s.auth.AuthorizeWithHandlerProjectAccess(ctx, key, schema)
	}
	return s.auth.Authorize(ctx, key, schema)
}

// --- Plugin CRUD ---

func (s *Service) ListPlugins(ctx context.Context, payload *gen.ListPluginsPayload) (*gen.ListPluginsResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.requirePluginRead(ctx, ac); err != nil {
		return nil, err
	}

	// Projects created before the Default plugin existed never got one
	// provisioned. Heal that lazily here so the dashboard always has a
	// plugin to publish to, mirroring the AttachToDefaultPlugin callers in
	// toolsets/mcpendpoints.
	if err := s.ensureDefaultPlugin(ctx, ac); err != nil {
		return nil, err
	}

	rows, err := s.repo.ListPlugins(ctx, repo.ListPluginsParams{
		OrganizationID: ac.ActiveOrganizationID,
		ProjectID:      *ac.ProjectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugins").LogError(ctx, s.logger)
	}

	pluginIDs := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		pluginIDs[i] = r.ID
	}
	allServers, err := s.repo.ListPluginServersByPluginIDs(ctx, repo.ListPluginServersByPluginIDsParams{
		PluginIds: pluginIDs,
		ProjectID: *ac.ProjectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin servers").LogError(ctx, s.logger)
	}
	serversByPlugin := make(map[uuid.UUID][]repo.PluginServer, len(rows))
	listed := make([]repo.PluginServer, 0, len(allServers))
	for _, srv := range allServers {
		listed = append(listed, srv)
		serversByPlugin[srv.PluginID] = append(serversByPlugin[srv.PluginID], srv)
	}
	compatibility, addressIssues, err := s.resolveAgentPluginCompatibility(ctx, *ac.ProjectID, pluginIDs...)
	if err != nil {
		return nil, err
	}
	wrappers, err := canonicalWrapperIDs(ctx, s.repo, *ac.ProjectID, listed...)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin servers").LogError(ctx, s.logger)
	}

	plugins := make([]*gen.Plugin, 0, len(rows))
	for _, r := range rows {
		servers := serversByPlugin[r.ID]
		genServers := make([]*gen.PluginServer, 0, len(servers))
		for _, srv := range servers {
			genServers = append(genServers, pluginServerToGen(srv, wrappers, addressIssues))
		}

		plugins = append(plugins, &gen.Plugin{
			ID:                       r.ID.String(),
			Name:                     r.Name,
			Slug:                     r.Slug,
			Description:              conv.FromPGText[string](r.Description),
			IsDefault:                conv.FromPGBool[bool](r.IsDefault),
			AutoCreated:              r.AutoCreated,
			AutoSyncEnabled:          PluginAutoSyncEnabled(r.AutoSyncEnabled),
			AutoAddServersEnabled:    r.AutoAddServersEnabled,
			ServerCount:              &r.ServerCount,
			SkillCount:               &r.SkillCount,
			AssignmentCount:          &r.AssignmentCount,
			AgentPluginsV1Compatible: compatibility[r.Slug],
			Servers:                  genServers,
			Assignments:              nil,
			CreatedAt:                formatTime(r.CreatedAt),
			UpdatedAt:                formatTime(r.UpdatedAt),
		})
	}

	for _, plugin := range plugins {
		if _, err := s.filterPluginAudience(ctx, ac, plugin); err != nil {
			return nil, err
		}
	}
	return &gen.ListPluginsResult{Plugins: plugins}, nil
}

// requirePluginRead admits content writers to their project inventory without
// implying organization scopes. An existing organization reader retains read
// access even if plugin writes are explicitly excluded.
func (s *Service) requirePluginRead(ctx context.Context, ac *contextvalues.AuthContext) error {
	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read())
	if err != nil {
		return fmt.Errorf("evaluate plugin read access: %w", err)
	}
	if decision.AllAllowed {
		return nil
	}
	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return fmt.Errorf("authorize plugin read via write access: %w", err)
	}
	return nil
}

// filterPluginAudience keeps recipient identities and counts on the same
// admin-only boundary as the assignment management API, including mutations.
func (s *Service) filterPluginAudience(ctx context.Context, ac *contextvalues.AuthContext, plugin *gen.Plugin) (*gen.Plugin, error) {
	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin())
	if err != nil {
		return nil, fmt.Errorf("evaluate plugin administrator access: %w", err)
	}
	if !decision.AllAllowed {
		plugin.Assignments = nil
		plugin.AssignmentCount = nil
	}
	return plugin, nil
}

// ensureDefaultPlugin provisions the project's Default plugin if it doesn't
// exist yet, covering projects created before CreateProject started
// provisioning one. No-ops (no audit event, no error) when the plugin
// already exists, or when the caller lacks the plugin write permission that plugin
// creation normally requires (CreatePlugin/AddPluginServer) — a read-only
// viewer loading the dashboard shouldn't be able to trigger a write.
func (s *Service) ensureDefaultPlugin(ctx context.Context, ac *contextvalues.AuthContext) error {
	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return nil
	}

	// A healthy project needs no transaction or repository lock on this read path.
	_, err := s.repo.GetDefaultPlugin(ctx, repo.GetDefaultPluginParams{OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID})
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, err, "get default plugin").LogError(ctx, s.logger)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	allowed, err := configwrite.AllowOptional(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check default plugin backfill eligibility").LogError(ctx, s.logger)
	}
	if !allowed {
		return nil
	}

	ensured, err := EnsureDefaultPlugin(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "ensure default plugin").LogError(ctx, s.logger)
	}
	if !ensured.Created {
		return nil
	}

	if err := s.audit.LogPluginCreate(ctx, tx, audit.LogPluginCreateEvent{
		OrganizationID:      ac.ActiveOrganizationID,
		ProjectID:           *ac.ProjectID,
		Actor:               urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName:    ac.Email,
		ActorSlug:           nil,
		PluginID:            ensured.Plugin.ID,
		PluginName:          ensured.Plugin.Name,
		PluginSlug:          ensured.Plugin.Slug,
		PluginSnapshotAfter: PluginAuditSnapshot(ensured.Plugin),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "audit log default plugin create").LogError(ctx, s.logger)
	}

	if err := s.publicationRequests.Project(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID, ac.UserID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "enqueue default plugin publication").LogError(ctx, s.logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	// A legacy project gets its Default plugin here, on a read. That is a
	// change to what a publish would generate like any other, so it signals
	// too rather than waiting out the rollout sweep.
	s.signalPublish(ctx, *ac.ProjectID, ac.UserID)

	return nil
}

func (s *Service) GetPlugin(ctx context.Context, payload *gen.GetPluginPayload) (*gen.Plugin, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.requirePluginRead(ctx, ac); err != nil {
		return nil, err
	}

	pluginID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid plugin id").LogError(ctx, s.logger)
	}

	pluginRow, err := s.repo.GetPluginWithCounts(ctx, repo.GetPluginWithCountsParams{
		ID:             pluginID,
		OrganizationID: ac.ActiveOrganizationID,
		ProjectID:      *ac.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get plugin").LogError(ctx, s.logger)
	}

	servers, err := listPluginServers(ctx, s.repo, pluginID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin servers").LogError(ctx, s.logger)
	}

	assignments, err := s.repo.ListPluginAssignments(ctx, repo.ListPluginAssignmentsParams{PluginID: pluginID, OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin assignments").LogError(ctx, s.logger)
	}

	compatibility, addressIssues, err := s.resolveAgentPluginCompatibility(ctx, *ac.ProjectID, pluginID)
	if err != nil {
		return nil, err
	}
	wrappers, err := canonicalWrapperIDs(ctx, s.repo, *ac.ProjectID, servers...)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin servers").LogError(ctx, s.logger)
	}

	plugin := pluginRow.Plugin
	result := pluginToGen(plugin, servers, wrappers, addressIssues, assignments, compatibility[plugin.Slug])
	result.ServerCount = &pluginRow.ServerCount
	result.SkillCount = &pluginRow.SkillCount
	result.AssignmentCount = &pluginRow.AssignmentCount
	return s.filterPluginAudience(ctx, ac, result)
}

func (s *Service) CreatePlugin(ctx context.Context, payload *gen.CreatePluginPayload) (*gen.Plugin, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return nil, fmt.Errorf("authorize plugin write: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	if err := s.requirePluginConfigWrite(ctx, tx, ac); err != nil {
		return nil, err
	}

	created, err := NewPluginMetadataCore(s.audit, s.publicationRequests).CreateInTransaction(ctx, tx, CreatePluginMutation{
		OrganizationID:        ac.ActiveOrganizationID,
		ProjectID:             *ac.ProjectID,
		Name:                  payload.Name,
		Slug:                  payload.Slug,
		Description:           payload.Description,
		AutoSyncEnabled:       payload.AutoSyncEnabled,
		AutoAddServersEnabled: payload.AutoAddServersEnabled,
		Actor:                 PluginMetadataActor{UserID: ac.UserID, DisplayName: ac.Email},
	})
	if err != nil {
		return nil, s.pluginMetadataError(ctx, err, "create plugin")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	s.signalPublish(ctx, *ac.ProjectID, ac.UserID)

	plugin := created.Plugin
	return pluginToGen(plugin, nil, nil, nil, nil, classifyAgentPlugin(PluginInfo{
		Name: plugin.Name, Slug: plugin.Slug, Description: conv.FromPGTextOrEmpty[string](plugin.Description), Servers: nil, Skills: nil, AgentPluginsV1Issues: nil, UnresolvedServers: nil,
	}).Compatible), nil
}

// pluginMetadataError maps the shared metadata core's refusals to the client
// errors the management API returns for them.
func (s *Service) pluginMetadataError(ctx context.Context, err error, operation string) error {
	switch {
	case errors.Is(err, ErrPluginSlugInvalid), errors.Is(err, ErrPluginSlugTooLong), errors.Is(err, ErrPluginSlugUnavailable), errors.Is(err, ErrPluginNameWithoutSlug), errors.Is(err, ErrPluginNameEmpty):
		return oops.E(oops.CodeBadRequest, nil, "%s", err.Error())
	case errors.Is(err, ErrPluginSlugConflict):
		return oops.E(oops.CodeConflict, nil, "%s", err.Error())
	case errors.Is(err, ErrPluginSlugLockedWhileAutoSyncOff):
		return oops.E(oops.CodeFailedPrecondition, nil, "%s", err.Error())
	case errors.Is(err, ErrPluginMetadataTargetNotFound):
		return oops.C(oops.CodeNotFound)
	default:
		return oops.E(oops.CodeUnexpected, err, "%s", operation).LogError(ctx, s.logger)
	}
}

func (s *Service) UpdatePlugin(ctx context.Context, payload *gen.UpdatePluginPayload) (*gen.Plugin, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return nil, fmt.Errorf("authorize plugin write: %w", err)
	}

	pluginID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid plugin id").LogError(ctx, s.logger)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	if err := s.requirePluginConfigWrite(ctx, tx, ac); err != nil {
		return nil, err
	}

	if payload.AutoSyncEnabled != nil && !*payload.AutoSyncEnabled {
		if err := s.requireAutoSyncCanTurnOff(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID, pluginID, payload); err != nil {
			return nil, err
		}
	}

	// Turning on automatic server adding fills the plugin from its role
	// audiences. Like adding a server by hand, an organization administrator's
	// own change is recorded as the Shadow MCP approval it stands for.
	updateCtx := ctx
	if payload.AutoAddServersEnabled != nil && *payload.AutoAddServersEnabled {
		admissionCtx, admissionErr := admission.AdministratorWriteContext(ctx, s.authz, ac.ActiveOrganizationID)
		if admissionErr != nil {
			return nil, oops.E(oops.CodeUnavailable, admissionErr, "distribution approval could not be verified safely").LogError(ctx, s.logger)
		}
		updateCtx = admissionCtx
	}

	updated, err := NewPluginMetadataCore(s.audit, s.publicationRequests).UpdateInTransaction(updateCtx, tx, UpdatePluginMutation{
		OrganizationID:        ac.ActiveOrganizationID,
		ProjectID:             *ac.ProjectID,
		PluginID:              pluginID,
		Name:                  &payload.Name,
		Slug:                  &payload.Slug,
		Description:           payload.Description,
		KeepDescription:       false,
		AutoSyncEnabled:       payload.AutoSyncEnabled,
		AutoAddServersEnabled: payload.AutoAddServersEnabled,
		DeliveryGuard:         s.distributionAdmission,
		Actor:                 PluginMetadataActor{UserID: ac.UserID, DisplayName: ac.Email},
	})
	if err != nil {
		// Turning on automatic server adding fills the plugin from its role
		// audiences, which the Shadow MCP admission guard can refuse.
		if errors.Is(err, admission.ErrApprovalRequired) || errors.Is(err, admission.ErrPrivateGatewayAudience) || errors.Is(err, admission.ErrUnavailable) {
			return nil, mapDistributionAdmissionError(err)
		}
		return nil, s.pluginMetadataError(ctx, err, "update plugin")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	// Also covers turning auto sync back on: the publish this signals sends
	// the changes that were held while it was off.
	s.signalPublish(ctx, *ac.ProjectID, ac.UserID)
	plugin := updated.Plugin

	servers, err := listPluginServers(ctx, s.repo, pluginID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin servers").LogError(ctx, s.logger)
	}

	assignments, err := s.repo.ListPluginAssignments(ctx, repo.ListPluginAssignmentsParams{PluginID: pluginID, OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin assignments").LogError(ctx, s.logger)
	}

	compatibility, addressIssues, err := s.resolveAgentPluginCompatibility(ctx, *ac.ProjectID, pluginID)
	if err != nil {
		return nil, err
	}
	wrappers, err := canonicalWrapperIDs(ctx, s.repo, *ac.ProjectID, servers...)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin servers").LogError(ctx, s.logger)
	}
	return s.filterPluginAudience(ctx, ac, pluginToGen(plugin, servers, wrappers, addressIssues, assignments, compatibility[plugin.Slug]))
}

// requireAutoSyncCanTurnOff refuses an update that turns a plugin's auto sync
// off while the plugin has changes that haven't been synced, or while the same
// update edits the plugin: from then on automatic publishes keep the plugin as
// it was last published, so anything unsynced would be stranded. It also
// refuses while one of the plugin's package directories is also another
// package's, which no automatic publish could keep apart. Turning it off when
// it already is off needs no check. A nil payload is an update that changes
// nothing but auto sync.
//
// It runs in tx, the transaction that writes the setting, and its locks hold
// until that transaction ends. A change to the plugin's content that commits
// before the write is then always one the check saw: every such change requests
// a publication, which takes the project's package content lock shared, and
// the check takes it exclusively before reading the live state. One that
// commits after the write is held like any change made while auto sync is off.
// The locks go in the order the metadata write and most content changes take
// theirs (the project's admission lock, then the plugin row) with the package
// content lock last, because content changes take it last too: one holding it
// shared never waits on a lock held here, so neither side can deadlock.
func (s *Service) requireAutoSyncCanTurnOff(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID uuid.UUID, payload *gen.UpdatePluginPayload) error {
	if err := admission.LockProject(ctx, tx, projectID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock plugin selection").LogError(ctx, s.logger)
	}
	current, err := s.repo.WithTx(tx).GetPluginForUpdate(ctx, repo.GetPluginForUpdateParams{
		ID:             pluginID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return oops.C(oops.CodeNotFound)
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get plugin").LogError(ctx, s.logger)
	}
	if !PluginAutoSyncEnabled(current.AutoSyncEnabled) {
		return nil
	}
	if payload != nil && (payload.Name != current.Name ||
		payload.Slug != current.Slug ||
		conv.PtrValOr(payload.Description, "") != conv.FromPGTextOrEmpty[string](current.Description)) {
		return oops.E(oops.CodeFailedPrecondition, nil, "%s", autoSyncOffWithOtherChangesMessage)
	}
	return s.requirePluginSyncedForPause(ctx, tx, current, true)
}

// RequireAutoSyncCanTurnOffInTransaction is the check UpdatePlugin makes before
// turning a plugin's auto sync off, for a caller that changes nothing else
// about the plugin, such as the Platform MCP. Run it in the transaction that
// writes the setting, before the write: the locks it takes there are what keep
// a change to the plugin from committing unseen in between. A refusal because
// the plugin has changes that haven't been synced matches
// ErrPluginHasUnsyncedChanges, and one because a package directory is shared
// carries a PluginPackagesSharedError naming it. The caller must already have
// authorized plugin write for the project.
func (s *Service) RequireAutoSyncCanTurnOffInTransaction(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID uuid.UUID) error {
	return s.requireAutoSyncCanTurnOff(ctx, tx, organizationID, projectID, pluginID, nil)
}

// RequireAutoSyncCanTurnOff is RequireAutoSyncCanTurnOffInTransaction without
// the plugin row and package content locks, for refusing early before any
// write begins. Passing it doesn't make the write safe: the write must still
// run the locked check.
func (s *Service) RequireAutoSyncCanTurnOff(ctx context.Context, organizationID string, projectID, pluginID uuid.UUID) error {
	current, err := s.repo.GetPlugin(ctx, repo.GetPluginParams{
		ID:             pluginID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return oops.C(oops.CodeNotFound)
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get plugin").LogError(ctx, s.logger)
	}
	if !PluginAutoSyncEnabled(current.AutoSyncEnabled) {
		return nil
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	return s.requirePluginSyncedForPause(ctx, tx, current, false)
}

func (s *Service) DeletePlugin(ctx context.Context, payload *gen.DeletePluginPayload) error {
	ac, err := s.authContext(ctx)
	if err != nil {
		return oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return fmt.Errorf("authorize plugin write: %w", err)
	}

	pluginID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid plugin id").LogError(ctx, s.logger)
	}

	// Verify the plugin belongs to this project before mutating.
	plugin, err := s.repo.GetPlugin(ctx, repo.GetPluginParams{ID: pluginID, OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.C(oops.CodeNotFound)
		}
		return oops.E(oops.CodeUnexpected, err, "verify plugin ownership").LogError(ctx, s.logger)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	if err := s.requirePluginConfigWrite(ctx, tx, ac); err != nil {
		return err
	}

	txRepo := s.repo.WithTx(tx)

	// Serialize all deletes with Default creation and attachment before taking
	// the plugin row lock, without requiring admission to remove access.
	if err := lockDistributionAdmission(ctx, tx, *ac.ProjectID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock distribution admission").LogError(ctx, s.logger)
	}

	// Soft-delete the plugin first: its row lock serializes this transaction
	// against skills.Distribute, which share-locks the plugin row before
	// inserting a distribution. Revoking distributions after taking the lock
	// guarantees no active distribution survives on a tombstoned plugin.
	if err := txRepo.DeletePlugin(ctx, repo.DeletePluginParams{
		ID:             pluginID,
		OrganizationID: ac.ActiveOrganizationID,
		ProjectID:      *ac.ProjectID,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete plugin").LogError(ctx, s.logger)
	}

	if err := txRepo.SoftDeletePluginServers(ctx, pluginID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "soft-delete plugin servers").LogError(ctx, s.logger)
	}

	if _, err := txRepo.RemoveAllPluginAssignments(ctx, repo.RemoveAllPluginAssignmentsParams{PluginID: pluginID, OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "remove plugin assignments").LogError(ctx, s.logger)
	}

	revokedDistributions, err := txRepo.RevokeSkillDistributionsByPlugin(ctx, repo.RevokeSkillDistributionsByPluginParams{
		ProjectID: *ac.ProjectID,
		PluginID:  uuid.NullUUID{UUID: pluginID, Valid: true},
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "revoke skill distributions for plugin").LogError(ctx, s.logger)
	}
	for _, revoked := range revokedDistributions {
		afterSnapshot := &audit.SkillDistributionSnapshot{
			ID:                revoked.ID.String(),
			ProjectID:         revoked.ProjectID.String(),
			SkillID:           revoked.SkillID.String(),
			PluginID:          conv.FromNullableUUID(revoked.PluginID),
			AssistantID:       conv.FromNullableUUID(revoked.AssistantID),
			PinnedVersionID:   conv.FromNullableUUID(revoked.PinnedVersionID),
			ResolvedVersionID: conv.FromNullableUUID(conv.NilableToNullUUID(revoked.ResolvedVersionID)),
			Channel:           revoked.Channel,
			CreatedByUserID:   revoked.CreatedByUserID,
			RevokedAt:         conv.PtrEmpty(conv.FromPGTimestamptz(revoked.RevokedAt)),
			CreatedAt:         conv.FromPGTimestamptz(revoked.CreatedAt),
			UpdatedAt:         conv.FromPGTimestamptz(revoked.UpdatedAt),
		}
		beforeSnapshot := *afterSnapshot
		beforeSnapshot.RevokedAt = nil
		beforeSnapshot.UpdatedAt = conv.FromPGTimestamptz(revoked.PreviousUpdatedAt)
		if auditErr := s.audit.LogSkillUndistribute(ctx, tx, audit.LogSkillUndistributeEvent{
			OrganizationID:             ac.ActiveOrganizationID,
			ProjectID:                  *ac.ProjectID,
			Actor:                      urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
			ActorDisplayName:           ac.Email,
			ActorSlug:                  nil,
			SkillURN:                   urn.NewSkill(revoked.SkillID),
			SkillName:                  revoked.SkillName,
			SkillDisplayName:           revoked.SkillDisplayName,
			DistributionSnapshotBefore: &beforeSnapshot,
			DistributionSnapshotAfter:  afterSnapshot,
		}); auditErr != nil {
			return oops.E(oops.CodeUnexpected, auditErr, "audit log skill undistribution for deleted plugin").LogError(ctx, s.logger)
		}
	}

	if err := s.audit.LogPluginDelete(ctx, tx, audit.LogPluginDeleteEvent{
		OrganizationID:   ac.ActiveOrganizationID,
		ProjectID:        *ac.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName: ac.Email,
		ActorSlug:        nil,
		PluginID:         plugin.ID,
		PluginName:       plugin.Name,
		PluginSlug:       plugin.Slug,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "audit log plugin delete").LogError(ctx, s.logger)
	}

	if err := s.publicationRequests.Project(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID, ac.UserID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "enqueue plugin publication").LogError(ctx, s.logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	s.signalPublish(ctx, *ac.ProjectID, ac.UserID)

	return nil
}

// --- Plugin Servers ---

func (s *Service) AddPluginServer(ctx context.Context, payload *gen.AddPluginServerPayload) (*gen.PluginServer, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return nil, fmt.Errorf("authorize plugin write: %w", err)
	}

	pluginID, err := uuid.Parse(payload.PluginID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid plugin id").LogError(ctx, s.logger)
	}

	backend, err := parseServerBackend(payload.ToolsetID, payload.McpServerID, payload.MetaMcpServerID)
	if err != nil {
		return nil, err
	}
	if backend.metaMcpServerID.Valid {
		project, err := projectsrepo.New(s.db).GetProjectByID(ctx, *ac.ProjectID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "resolve gateway attachment project").LogError(ctx, s.logger)
		}
		state, err := feature.EvaluateFlag(ctx, s.features, feature.FlagGatewayPluginMembership, ac.ActiveOrganizationID, feature.OrgProjectGroups(ac.OrganizationSlug, project.Slug))
		if err != nil || state == feature.EvaluationIndeterminate {
			return nil, oops.E(oops.CodeUnavailable, err, "gateway plugin attachment is unavailable")
		}
		if state != feature.EvaluationEnabled {
			return nil, oops.E(oops.CodeForbidden, nil, "gateway plugin attachment is disabled")
		}
	}

	// Verify the plugin belongs to this project.
	plugin, err := s.repo.GetPlugin(ctx, repo.GetPluginParams{ID: pluginID, OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "verify plugin ownership").LogError(ctx, s.logger)
	}

	displayName := ""
	if payload.DisplayName != nil {
		displayName = strings.TrimSpace(*payload.DisplayName)
	}

	if backend.mcpServerID.Valid {
		// Verify the mcp_server exists in this project and is publishable.
		server, mcpErr := s.repo.GetMcpServerForPluginServer(ctx, repo.GetMcpServerForPluginServerParams{
			McpServerID: backend.mcpServerID.UUID,
			ProjectID:   *ac.ProjectID,
		})
		if mcpErr != nil {
			if errors.Is(mcpErr, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeBadRequest, nil, "mcp server not found")
			}
			return nil, oops.E(oops.CodeUnexpected, mcpErr, "verify mcp server").LogError(ctx, s.logger)
		}
		// Unproxied-backed servers are never proxied, so they never gain an
		// mcp_endpoints row; exempt them from the has_endpoint requirement.
		if server.Visibility == visibility.Disabled || (!server.HasEndpoint && !server.IsUnproxied) {
			return nil, oops.E(oops.CodeBadRequest, nil, "mcp server is disabled or has no published endpoint")
		}
		if displayName == "" {
			// mcpServerDisplayName always returns a non-empty value (name, then
			// slug, then the UUID id), so display_name is guaranteed set here.
			displayName = mcpServerDisplayName(server)
		}
	} else if !backend.metaMcpServerID.Valid {
		// Verify the toolset exists and belongs to the same project.
		toolset, tErr := toolsetsrepo.New(s.db).GetToolsetByIDAndProject(ctx, toolsetsrepo.GetToolsetByIDAndProjectParams{
			ID:        backend.toolsetID.UUID,
			ProjectID: *ac.ProjectID,
		})
		if tErr != nil {
			if errors.Is(tErr, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeBadRequest, nil, "toolset not found")
			}
			return nil, oops.E(oops.CodeUnexpected, tErr, "verify toolset").LogError(ctx, s.logger)
		}
		hosting, wrapper, wErr := hostedmcp.LoadServerState(ctx, s.db, toolset)
		if wErr != nil {
			return nil, oops.E(oops.CodeUnexpected, wErr, "verify toolset mcp server").LogError(ctx, s.logger)
		}
		hosted := false
		if wrapper != nil && hosting.Enabled {
			server, mcpErr := s.repo.GetMcpServerForPluginServer(ctx, repo.GetMcpServerForPluginServerParams{McpServerID: wrapper.ID, ProjectID: *ac.ProjectID})
			if mcpErr != nil && !errors.Is(mcpErr, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeUnexpected, mcpErr, "verify toolset mcp server").LogError(ctx, s.logger)
			}
			hosted = mcpErr == nil && server.HasEndpoint
		}
		switch {
		case !hosted && hosting.Enabled:
			return nil, oops.E(oops.CodeBadRequest, nil, "toolset has no published MCP endpoint")
		case !hosted:
			return nil, oops.E(oops.CodeBadRequest, nil, "toolset does not have MCP enabled")
		}
		if displayName == "" {
			// toolsets.name is NOT NULL CHECK (name <> ''), so display_name is
			// guaranteed non-empty here.
			displayName = toolset.Name
		}
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	if err := s.requirePluginConfigWrite(ctx, tx, ac); err != nil {
		return nil, err
	}
	// Serialize all backend representations with role delivery before checking identity.
	if err := lockDistributionAdmission(ctx, tx, *ac.ProjectID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock distribution admission").LogError(ctx, s.logger)
	}
	if backend.mcpServerID.Valid || backend.metaMcpServerID.Valid {
		if backend.metaMcpServerID.Valid {
			gateway, gatewayErr := s.repo.WithTx(tx).GetGatewayForPluginServer(ctx, repo.GetGatewayForPluginServerParams{
				MetaMcpServerID: backend.metaMcpServerID.UUID,
				ProjectID:       *ac.ProjectID,
			})
			if gatewayErr != nil {
				if errors.Is(gatewayErr, pgx.ErrNoRows) {
					return nil, oops.E(oops.CodeBadRequest, nil, "gateway not found")
				}
				return nil, oops.E(oops.CodeUnexpected, gatewayErr, "verify gateway").LogError(ctx, s.logger)
			}
			if gateway.Visibility == visibility.Disabled || !gateway.HasEndpoint || !gateway.HasOauth {
				return nil, oops.E(oops.CodeBadRequest, nil, "gateway must be enabled with a published endpoint and OAuth")
			}
			if displayName == "" {
				displayName = gateway.Name
			}
		}
		// Adding a server to a plugin is a write: an organization administrator's
		// own addition is recorded as the Shadow MCP approval it stands for.
		admissionCtx, admissionErr := admission.AdministratorWriteContext(ctx, s.authz, ac.ActiveOrganizationID)
		if admissionErr != nil {
			return nil, oops.E(oops.CodeUnavailable, admissionErr, "distribution approval could not be verified safely").LogError(ctx, s.logger)
		}
		if backend.metaMcpServerID.Valid {
			admissionErr = s.distributionAdmission.CheckGatewayAttachment(admissionCtx, tx, ac.ActiveOrganizationID, *ac.ProjectID, pluginID, backend.metaMcpServerID.UUID)
		} else {
			admissionErr = s.distributionAdmission.CheckAttachment(admissionCtx, tx, ac.ActiveOrganizationID, *ac.ProjectID, pluginID, backend.mcpServerID.UUID)
		}
		if err := admissionErr; err != nil {
			if errors.Is(err, admission.ErrApprovalRequired) || errors.Is(err, admission.ErrPrivateGatewayAudience) || errors.Is(err, admission.ErrUnavailable) {
				return nil, mapDistributionAdmissionError(err)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "check direct-remote distribution admission").LogError(ctx, s.logger)
		}
	}

	if !backend.metaMcpServerID.Valid {
		legacyToolsetID := backend.toolsetID
		backend.mcpServerID, err = hostedEntryKey(ctx, s.repo.WithTx(tx), *ac.ProjectID, backend.toolsetID, backend.mcpServerID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "resolve plugin server key").LogError(ctx, s.logger)
		}
		if !backend.mcpServerID.Valid {
			return nil, oops.E(oops.CodeBadRequest, nil, hostedmcp.NoServerMessage).LogWarn(ctx, s.logger)
		}
		backend.toolsetID = uuid.NullUUID{UUID: uuid.Nil, Valid: false}
		exists, err := s.repo.WithTx(tx).HasRoleDeliveryMembership(ctx, repo.HasRoleDeliveryMembershipParams{
			PluginID: pluginID, OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID,
			McpServerID: backend.mcpServerID, LegacyToolsetID: legacyToolsetID, PreserveRemoval: false,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "check plugin server identity").LogError(ctx, s.logger)
		}
		if exists {
			return nil, oops.E(oops.CodeConflict, nil, "this server has already been added to the plugin")
		}
	}

	var row repo.PluginServer
	if backend.metaMcpServerID.Valid {
		added, addErr := s.repo.WithTx(tx).AddGatewayPluginServer(ctx, repo.AddGatewayPluginServerParams{
			PluginID:        pluginID,
			ProjectID:       *ac.ProjectID,
			MetaMcpServerID: backend.metaMcpServerID,
			DisplayName:     displayName,
			Policy:          payload.Policy,
			SortOrder:       payload.SortOrder,
		})
		row, err = added, addErr
	} else {
		added, addErr := s.repo.WithTx(tx).AddPluginServer(ctx, repo.AddPluginServerParams{
			PluginID:    pluginID,
			McpServerID: backend.mcpServerID,
			DisplayName: displayName,
			Policy:      payload.Policy,
			SortOrder:   payload.SortOrder,
		})
		row, err = added, addErr
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			switch pgErr.ConstraintName {
			case "plugin_servers_plugin_id_mcp_server_id_key", "plugin_servers_plugin_id_meta_mcp_server_id_key":
				return nil, oops.E(oops.CodeConflict, nil, "this server has already been added to the plugin")
			default:
				return nil, oops.E(oops.CodeConflict, nil, "a server with this display name already exists in the plugin")
			}
		}
		return nil, oops.E(oops.CodeUnexpected, err, "add plugin server").LogError(ctx, s.logger)
	}

	toolsetURN, mcpServerURN, gatewayURN := backend.auditURNs()
	if err := s.audit.LogPluginServerAdd(ctx, tx, audit.LogPluginServerAddEvent{
		OrganizationID:    ac.ActiveOrganizationID,
		ProjectID:         *ac.ProjectID,
		Actor:             urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName:  ac.Email,
		ActorSlug:         nil,
		PluginID:          plugin.ID,
		PluginName:        plugin.Name,
		PluginSlug:        plugin.Slug,
		ServerID:          row.ID,
		ServerDisplayName: row.DisplayName,
		ServerPolicy:      row.Policy,
		ServerSortOrder:   row.SortOrder,
		ToolsetURN:        toolsetURN,
		McpServerURN:      mcpServerURN,
		MetaMcpServerURN:  gatewayURN,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "audit log plugin server add").LogError(ctx, s.logger)
	}

	if err := s.publicationRequests.Project(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID, ac.UserID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "enqueue plugin publication").LogError(ctx, s.logger)
	}
	wrappers, err := canonicalWrapperIDs(ctx, s.repo.WithTx(tx), *ac.ProjectID, row)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load plugin server").LogError(ctx, s.logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	s.signalPublish(ctx, *ac.ProjectID, ac.UserID)

	return pluginServerToGen(row, wrappers, nil), nil
}

// serverBackend identifies exactly one backend of a plugin member.
type serverBackend struct {
	toolsetID       uuid.NullUUID
	mcpServerID     uuid.NullUUID
	metaMcpServerID uuid.NullUUID
}

func parseServerBackend(toolsetID, mcpServerID, metaMcpServerID *string) (serverBackend, error) {
	// A hosted entry echoed from a read carries both ids, equal; it names the toolset.
	if toolsetID != nil && mcpServerID != nil {
		if t, err := uuid.Parse(*toolsetID); err == nil {
			if m, err := uuid.Parse(*mcpServerID); err == nil && t == m {
				mcpServerID = nil
			}
		}
	}
	count := 0
	for _, id := range []*string{toolsetID, mcpServerID, metaMcpServerID} {
		if id != nil && *id != "" {
			count++
		}
	}
	if count != 1 {
		return serverBackend{}, oops.E(oops.CodeBadRequest, nil, "provide exactly one of toolset_id, mcp_server_id, or meta_mcp_server_id")
	}
	parse := func(value *string, label string) (uuid.NullUUID, error) {
		id, err := uuid.Parse(*value)
		if err != nil {
			return uuid.NullUUID{}, oops.E(oops.CodeBadRequest, err, "invalid %s", label)
		}
		return uuid.NullUUID{UUID: id, Valid: true}, nil
	}
	var backend serverBackend
	var err error
	switch {
	case toolsetID != nil && *toolsetID != "":
		backend.toolsetID, err = parse(toolsetID, "toolset_id")
	case mcpServerID != nil && *mcpServerID != "":
		backend.mcpServerID, err = parse(mcpServerID, "mcp_server_id")
	default:
		backend.metaMcpServerID, err = parse(metaMcpServerID, "meta_mcp_server_id")
	}
	return backend, err
}

func (b serverBackend) auditURNs() (*urn.Toolset, *urn.McpServer, *urn.MetaMcpServer) {
	if b.mcpServerID.Valid {
		u := urn.NewMcpServer(b.mcpServerID.UUID)
		return nil, &u, nil
	}
	if b.metaMcpServerID.Valid {
		u := urn.NewMetaMcpServer(b.metaMcpServerID.UUID)
		return nil, nil, &u
	}
	u := urn.NewToolset(b.toolsetID.UUID)
	return &u, nil, nil
}

// mcpServerDisplayName derives a default plugin-server display name from an
// mcp_server, preferring its name, then slug, then id.
func mcpServerDisplayName(server repo.GetMcpServerForPluginServerRow) string {
	if name := conv.FromPGText[string](server.Name); name != nil && *name != "" {
		return *name
	}
	if slug := conv.FromPGText[string](server.Slug); slug != nil && *slug != "" {
		return *slug
	}
	return server.ID.String()
}

func (s *Service) UpdatePluginServer(ctx context.Context, payload *gen.UpdatePluginServerPayload) (*gen.PluginServer, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return nil, fmt.Errorf("authorize plugin write: %w", err)
	}

	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid server id").LogError(ctx, s.logger)
	}
	pluginID, err := uuid.Parse(payload.PluginID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid plugin id").LogError(ctx, s.logger)
	}

	// Verify the plugin belongs to this project.
	plugin, err := s.repo.GetPlugin(ctx, repo.GetPluginParams{ID: pluginID, OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "verify plugin ownership").LogError(ctx, s.logger)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	if err := s.requirePluginConfigWrite(ctx, tx, ac); err != nil {
		return nil, err
	}

	updated, err := s.repo.WithTx(tx).UpdatePluginServer(ctx, repo.UpdatePluginServerParams{
		ID:          serverID,
		PluginID:    pluginID,
		DisplayName: payload.DisplayName,
		Policy:      payload.Policy,
		SortOrder:   payload.SortOrder,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update plugin server").LogError(ctx, s.logger)
	}
	if err := s.audit.LogPluginServerUpdate(ctx, tx, audit.LogPluginServerUpdateEvent{
		OrganizationID:     ac.ActiveOrganizationID,
		ProjectID:          *ac.ProjectID,
		Actor:              urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName:   ac.Email,
		ActorSlug:          nil,
		PluginID:           plugin.ID,
		PluginName:         plugin.Name,
		PluginSlug:         plugin.Slug,
		ServerID:           updated.ID,
		ServerDisplayName:  updated.DisplayName,
		ServerPolicy:       updated.Policy,
		ServerSortOrder:    updated.SortOrder,
		McpServerURN:       nil,
		PreviousToolsetURN: nil,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "audit log plugin server update").LogError(ctx, s.logger)
	}

	if err := s.publicationRequests.Project(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID, ac.UserID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "enqueue plugin publication").LogError(ctx, s.logger)
	}
	wrappers, err := canonicalWrapperIDs(ctx, s.repo.WithTx(tx), *ac.ProjectID, updated)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load plugin server").LogError(ctx, s.logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	s.signalPublish(ctx, *ac.ProjectID, ac.UserID)

	return pluginServerToGen(updated, wrappers, nil), nil
}

func (s *Service) RemovePluginServer(ctx context.Context, payload *gen.RemovePluginServerPayload) error {
	ac, err := s.authContext(ctx)
	if err != nil {
		return oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return fmt.Errorf("authorize plugin write: %w", err)
	}

	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid server id").LogError(ctx, s.logger)
	}
	pluginID, err := uuid.Parse(payload.PluginID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid plugin id").LogError(ctx, s.logger)
	}

	// Verify the plugin belongs to this project.
	plugin, err := s.repo.GetPlugin(ctx, repo.GetPluginParams{ID: pluginID, OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.C(oops.CodeNotFound)
		}
		return oops.E(oops.CodeUnexpected, err, "verify plugin ownership").LogError(ctx, s.logger)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	if err := s.requirePluginConfigWrite(ctx, tx, ac); err != nil {
		return err
	}

	row, err := s.repo.WithTx(tx).RemovePluginServer(ctx, repo.RemovePluginServerParams{
		ID:       serverID,
		PluginID: pluginID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.C(oops.CodeNotFound)
		}
		return oops.E(oops.CodeUnexpected, err, "remove plugin server").LogError(ctx, s.logger)
	}

	toolsetURN, mcpServerURN, gatewayURN := serverBackend{toolsetID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, mcpServerID: row.McpServerID, metaMcpServerID: row.MetaMcpServerID}.auditURNs()
	if err := s.audit.LogPluginServerRemove(ctx, tx, audit.LogPluginServerRemoveEvent{
		OrganizationID:   ac.ActiveOrganizationID,
		ProjectID:        *ac.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName: ac.Email,
		ActorSlug:        nil,
		PluginID:         plugin.ID,
		PluginName:       plugin.Name,
		PluginSlug:       plugin.Slug,
		ServerID:         serverID,
		ToolsetURN:       toolsetURN,
		McpServerURN:     mcpServerURN,
		MetaMcpServerURN: gatewayURN,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "audit log plugin server remove").LogError(ctx, s.logger)
	}

	if err := s.publicationRequests.Project(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID, ac.UserID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "enqueue plugin publication").LogError(ctx, s.logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	s.signalPublish(ctx, *ac.ProjectID, ac.UserID)

	return nil
}

// --- Assignments ---

func (s *Service) ListAudiences(ctx context.Context, payload *gen.ListAudiencesPayload) (*gen.ListAudiencesResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	audiences, err := ResolveAudiences(ctx, s.db, ac.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin audience options").LogError(ctx, s.logger)
	}

	result := &gen.ListAudiencesResult{Audiences: make([]*gen.PluginAudience, 0, len(audiences))}
	for _, audience := range audiences {
		result.Audiences = append(result.Audiences, &gen.PluginAudience{
			Kind:         audience.Kind,
			DisplayName:  audience.DisplayName,
			MemberCount:  audience.MemberCount,
			PrincipalUrn: audience.PrincipalURN,
		})
	}
	return result, nil
}

func (s *Service) SetPluginAssignments(ctx context.Context, payload *gen.SetPluginAssignmentsPayload) (*gen.SetPluginAssignmentsResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	pluginID, err := uuid.Parse(payload.PluginID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid plugin id").LogError(ctx, s.logger)
	}
	if pluginID == uuid.Nil {
		return nil, oops.E(oops.CodeBadRequest, pluginassignments.ErrInvalid, "invalid plugin id").LogError(ctx, s.logger)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	if err := s.requirePluginConfigWrite(ctx, tx, ac); err != nil {
		return nil, err
	}
	if err := lockDistributionAdmission(ctx, tx, *ac.ProjectID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock distribution admission").LogError(ctx, s.logger)
	}

	locked, err := pluginassignments.Lock(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID, pluginID)
	if errors.Is(err, pluginassignments.ErrNotFound) {
		return nil, oops.C(oops.CodeNotFound)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock plugin assignments target").LogError(ctx, s.logger)
	}
	result, err := pluginassignments.Replace(ctx, tx, s.audit, locked, pluginassignments.Input{
		OrganizationID:   ac.ActiveOrganizationID,
		ProjectID:        *ac.ProjectID,
		PluginID:         pluginID,
		PrincipalURNs:    payload.PrincipalUrns,
		InstallModes:     payload.InstallModes,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
		ActorDisplayName: ac.Email,
		ActorSlug:        nil,
	}, pluginassignments.Dependencies{Guard: s.assignmentAdmissionGuard(), BeforeReplace: nil, DeliveryGuard: s.distributionAdmission})
	if err != nil {
		switch {
		case errors.Is(err, pluginassignments.ErrNotFound):
			return nil, oops.C(oops.CodeNotFound)
		case errors.Is(err, pluginassignments.ErrInvalid):
			return nil, oops.E(oops.CodeBadRequest, err, "invalid plugin assignment")
		case errors.Is(err, admission.ErrApprovalRequired), errors.Is(err, admission.ErrPrivateGatewayAudience), errors.Is(err, admission.ErrUnavailable):
			return nil, mapDistributionAdmissionError(err)
		default:
			return nil, oops.E(oops.CodeUnexpected, err, "set plugin assignments").LogError(ctx, s.logger)
		}
	}
	if result.ContentChanged {
		if err := s.publicationRequests.Project(ctx, tx, ac.ActiveOrganizationID, *ac.ProjectID, ac.UserID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "request role audience publication").LogError(ctx, s.logger)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	if result.ContentChanged {
		s.signalPublish(ctx, *ac.ProjectID, ac.UserID)
	}

	assignments := make([]*gen.PluginAssignment, 0, len(result.Assignments))
	for _, assignment := range result.Assignments {
		assignments = append(assignments, pluginAssignmentToGen(assignment))
	}
	return &gen.SetPluginAssignmentsResult{Assignments: assignments}, nil
}

func (s *Service) DownloadPluginPackage(ctx context.Context, payload *gen.DownloadPluginPackagePayload) (*gen.DownloadPluginPackageResult, io.ReadCloser, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.requirePluginRead(ctx, ac); err != nil {
		return nil, nil, err
	}

	pluginID, err := uuid.Parse(payload.PluginID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeBadRequest, err, "invalid plugin id").LogError(ctx, s.logger)
	}

	// Look up the plugin to get its slug.
	dbPlugin, err := s.repo.GetPlugin(ctx, repo.GetPluginParams{
		ID:             pluginID,
		OrganizationID: ac.ActiveOrganizationID,
		ProjectID:      *ac.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, oops.C(oops.CodeNotFound)
		}
		return nil, nil, oops.E(oops.CodeUnexpected, err, "get plugin").LogError(ctx, s.logger)
	}

	// Resolve all plugin infos and find the matching one.
	allInfos, serverURL, err := s.resolvePluginInfos(ctx, requireAddresses, *ac.ProjectID, pluginID)
	if err != nil {
		return nil, nil, err
	}

	var pluginInfo *PluginInfo
	for i := range allInfos {
		if allInfos[i].Slug == dbPlugin.Slug {
			pluginInfo = &allInfos[i]
			break
		}
	}
	if pluginInfo == nil {
		return nil, nil, oops.E(oops.CodeUnexpected, nil, "resolve plugin package").LogError(ctx, s.logger)
	}

	projectSlug := ""
	if ac.ProjectSlug != nil {
		projectSlug = *ac.ProjectSlug
	}
	publishedHooksConfig, err := s.publishedHooksConfig(ctx, *ac.ProjectID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "read published marketplace name").LogError(ctx, s.logger)
	}
	cfg := s.generateConfig(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug, projectSlug, *ac.ProjectID, serverURL, publishedHooksConfig)

	files, err := GenerateSinglePluginPackage(*pluginInfo, cfg, payload.Platform)
	if err != nil {
		if payload.Platform == "agent-plugin" && errors.Is(err, ErrAgentPluginsV1Incompatible) {
			return nil, nil, oops.E(oops.CodeFailedPrecondition, err, "plugin is not compatible with Agent Plugins 1.0")
		}
		return nil, nil, oops.E(oops.CodeUnexpected, err, "generate plugin package").LogError(ctx, s.logger)
	}

	var buf bytes.Buffer
	if err := writePluginZip(&buf, files); err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "build plugin zip").LogError(ctx, s.logger)
	}

	return &gen.DownloadPluginPackageResult{
		ContentType:        "application/zip",
		ContentDisposition: fmt.Sprintf(`attachment; filename="%s.zip"`, dbPlugin.Slug),
	}, io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

func (s *Service) DownloadObservabilityPlugin(ctx context.Context, payload *gen.DownloadObservabilityPluginPayload) (*gen.DownloadObservabilityPluginResult, io.ReadCloser, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, pluginKeyMintingAction); err != nil {
		return nil, nil, err
	}

	if ac.ProjectSlug == nil {
		return nil, nil, oops.E(oops.CodeUnauthorized, nil, "observability plugin download requires a session-authenticated context")
	}

	observabilityEnabled, err := s.projectObservabilityEnabled(ctx, *ac.ProjectID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "read observability plugin setting").LogError(ctx, s.logger)
	}
	if !observabilityEnabled {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, observabilityDisabledMessage)
	}

	publishedHooksConfig, err := s.publishedHooksConfig(ctx, *ac.ProjectID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "read published marketplace name").LogError(ctx, s.logger)
	}

	cfg := s.generateConfig(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug, *ac.ProjectSlug, *ac.ProjectID, s.projectServerURL(ctx, *ac.ProjectID), publishedHooksConfig)

	// For vibe, check the gate before minting anything: a pinned release
	// without the provider, or an org name that breaks the AP1.0 name schema,
	// is a failed precondition, not a 500 — and must not store a hooks key.
	if payload.Platform == "vibe" && !VibeObservabilityPluginAvailable(cfg) {
		if !vibeProviderReleased() {
			return nil, nil, oops.E(oops.CodeFailedPrecondition, nil, "the pinned speakeasy-hooks release ("+hooksBinaryVersion+") does not carry the vibe provider; it opens when a release with hooks/relay/vibe.go is pinned")
		}
		return nil, nil, oops.E(oops.CodeFailedPrecondition, nil, "the organization name produces a plugin name that does not satisfy the Agent Plugins 1.0 name schema (max 64 characters, starting with a letter or digit)")
	}

	candidate, err := s.buildPluginAPIKeyCandidate(ctx, auth.APIKeyScopeHooks, "hooks-download")
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "build hooks api key").LogError(ctx, s.logger)
	}
	cfg.HooksAPIKey = candidate.fullKey
	cfg.InstallRoute = InstallRouteDownload

	// Generate first, persist the key only on success: a failed generation
	// (e.g. an org name the schema rejects) must not leave a stored hooks key
	// behind — each attempt used to mint one.
	archive, err := ObservabilityPluginZip(cfg, payload.Platform)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "generate observability plugin package").LogError(ctx, s.logger)
	}
	if err := s.persistDownloadAPIKey(ctx, ac, candidate); err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "persist hooks api key").LogError(ctx, s.logger)
	}

	filename := "observability"
	switch payload.Platform {
	case "cursor":
		filename = "observability-cursor"
	case "codex":
		filename = "observability-codex"
	case "opencode":
		filename = "observability-opencode"
	case "copilot":
		filename = "observability-copilot"
	case "openclaw":
		filename = "observability-openclaw"
	case "pi":
		filename = "observability-pi"
	case "vibe":
		filename = "observability-vibe"
	}
	return &gen.DownloadObservabilityPluginResult{
		ContentType:        "application/zip",
		ContentDisposition: fmt.Sprintf(`attachment; filename="%s.zip"`, filename),
	}, io.NopCloser(bytes.NewReader(archive)), nil
}

func (s *Service) DownloadCodexInstallScript(ctx context.Context, payload *gen.DownloadCodexInstallScriptPayload) (*gen.DownloadCodexInstallScriptResult, io.ReadCloser, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, pluginKeyMintingAction); err != nil {
		return nil, nil, err
	}

	if s.github == nil {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "GitHub publishing is not configured; publish plugins first to get a marketplace URL")
	}

	destination, err := s.repo.GetPluginPublishDestination(ctx, *ac.ProjectID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "no published marketplace found; publish plugins first")
	}
	if !destination.Bound {
		return nil, nil, oops.E(oops.CodeConflict, ErrGitHubRepoConflict, "the plugin repository must be migrated before it can be installed").LogWarn(ctx, s.logger)
	}
	conn := destination.PluginGithubConnection

	if !marketplacetokens.FromConnection(conn).Has() || s.serverURL == "" {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "marketplace URL not available; publish plugins first")
	}

	observabilityEnabled, err := s.projectObservabilityEnabled(ctx, *ac.ProjectID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "read observability plugin setting").LogError(ctx, s.logger)
	}
	if !observabilityEnabled {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, observabilityDisabledMessage)
	}

	conn, err = s.reconcileLegacyHooks(ctx, *ac.ProjectID, ac.ActiveOrganizationID, conn, legacyHooksCheck{rename: false, orgSlug: "", flatProof: nil})
	if err != nil {
		return nil, nil, err
	}
	// Approvals are generated only for the current publication contract, not
	// arbitrary held releases, including the pre-bootstrap version 13 publisher
	// whose historical layout may have been recovered during reconciliation.
	// An absent layout is normal for current publications; a verified bootstrap
	// layout is also supported, but unknown or historical layouts are not.
	// Refuse before opening marketplace credentials or creating a download key.
	layout := hooksLayout(conn.PublishedHooksConfig)
	if conv.FromPGTextOrEmpty[string](conn.PublishedHooksVersion) != hooksGeneratorVersion || (layout != "" && layout != "bootstrap") {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "The quick installer does not support this historical Codex package. Install the Codex plugin manually from the published marketplace, then review and enable its hooks in Codex Settings → Hooks. Existing managed installations are unchanged.")
	}

	// Codex hashes the published hook command bytes. A live policy toggle may
	// not have been published yet, so never derive approvals from that flag.
	var publishedPolicy struct {
		InstallFailOpen *bool `json:"install_fail_open"`
	}
	if err := json.Unmarshal(conn.PublishedHooksConfig, &publishedPolicy); err != nil || publishedPolicy.InstallFailOpen == nil {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "The quick installer cannot verify this published Codex package's install-failure setting. Install the Codex plugin manually from the published marketplace, then review and enable its hooks in Codex Settings → Hooks. Existing managed installations are unchanged.")
	}

	if !publishedHooksPlatform(conn, "codex") {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "The Codex observability package is not published. Publish the marketplace before downloading its installer.")
	}

	token, err := s.marketplaceTokens.Open(ctx, s.db, marketplacetokens.FromConnection(conn))
	if err != nil {
		return nil, nil, marketplacetokens.OpenError(ctx, s.logger, err, ac.ActiveOrganizationID)
	}
	marketplaceURL := fmt.Sprintf("%s%s%s.git", s.serverURL, marketplace.RoutePrefix, token)

	candidate, err := s.buildPluginAPIKeyCandidate(ctx, auth.APIKeyScopeHooks, "hooks-download")
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "build hooks api key").LogError(ctx, s.logger)
	}

	cfg := s.generateConfig(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug, conv.PtrValOr(ac.ProjectSlug, ""), *ac.ProjectID, s.projectServerURL(ctx, *ac.ProjectID), conn.PublishedHooksConfig)
	cfg.InstallFailOpen = *publishedPolicy.InstallFailOpen
	cfg.HooksAPIKey = candidate.fullKey
	// The script's plugin key and hook approvals must name the codex plugin as
	// it exists in the published repo, which a rollout-gated carry may have
	// pinned under a pre-rename org name.
	cfg.HooksOrgName = naming.PublishedHooksOrgName(conn.PublishedHooksConfig)

	script, err := GenerateCodexInstallScript(marketplaceURL, cfg)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "generate codex install script").LogError(ctx, s.logger)
	}

	if err := s.persistDownloadAPIKey(ctx, ac, candidate); err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "persist hooks api key").LogError(ctx, s.logger)
	}

	return &gen.DownloadCodexInstallScriptResult{
		ContentType:        "text/x-shellscript",
		ContentDisposition: `attachment; filename="gram-codex-install.sh"`,
	}, io.NopCloser(bytes.NewReader(script)), nil
}

// writePluginZip serializes the file map as a deterministic ZIP, marking shell
// scripts and skill scripts executable so they run after extraction. The GitHub
// publish path applies the same rule via Tree mode 100755 in
// thirdparty/github/repo.go; keep them in sync. Git has no owner-only mode, so
// only the ZIP marks the key-bearing files (speakeasy.json, the root
// install.sh) owner-only.
func writePluginZip(w io.Writer, files map[string][]byte) error {
	zw := zip.NewWriter(w)
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	layout := skilltree.NewPackageLayout(files)
	for _, p := range paths {
		// Mirrors zip.Writer.Create's defaults: Method=Deflate, Modified=now.
		// SetMode below populates ExternalAttrs + CreatorVersion to mark the
		// entry as Unix-mode so the execute bit survives extraction. The
		// remaining fields are computed by the writer (sizes, CRC) or
		// intentionally zero (no comments / extra metadata).
		header := &zip.FileHeader{
			Name:               p,
			Comment:            "",
			NonUTF8:            false,
			CreatorVersion:     0,
			ReaderVersion:      0,
			Flags:              0,
			Method:             zip.Deflate,
			Modified:           time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC),
			ModifiedTime:       0,
			ModifiedDate:       0,
			CRC32:              0,
			CompressedSize:     0,
			UncompressedSize:   0,
			CompressedSize64:   0,
			UncompressedSize64: 0,
			Extra:              nil,
			ExternalAttrs:      0,
		}
		var mode os.FileMode = 0o644
		switch {
		case p == "install.sh":
			// The root install script embeds the hooks API key, so it stays
			// owner-only while still runnable.
			mode = 0o700
		case layout.IsExecutable(p):
			mode = 0o755
		case path.Base(p) == "speakeasy.json" && !layout.IsSkillFile(p):
			// The generated config carries the hooks API key, so extraction
			// must leave it owner-only. A skill asset of the same name is an
			// ordinary file.
			mode = 0o600
		}
		header.SetMode(mode)
		f, err := zw.CreateHeader(header)
		if err != nil {
			return fmt.Errorf("create zip entry %q: %w", p, err)
		}
		if _, err := f.Write(files[p]); err != nil {
			return fmt.Errorf("write zip entry %q: %w", p, err)
		}
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("close zip writer: %w", err)
	}
	return nil
}

// persistDownloadAPIKey writes a single hooks-scoped key for a plugin download.
// Distinct from persistPluginAPIKeys because it does not touch the GitHub
// connection record. API key creation is intentionally excluded from the audit
// log here — plugin asset downloads are automated and would otherwise flood the
// log with api_key:create events.
func (s *Service) persistDownloadAPIKey(ctx context.Context, ac *contextvalues.AuthContext, candidate pluginAPIKeyCandidate) error {
	projectID := uuid.NullUUID{UUID: *ac.ProjectID, Valid: true}
	_, err := keysrepo.New(s.db).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  ac.ActiveOrganizationID,
		Name:            candidate.keyName,
		KeyHash:         candidate.keyHash,
		KeyPrefix:       candidate.keyPrefix,
		Scopes:          []string{candidate.scope.String()},
		CreatedByUserID: ac.UserID,
		ProjectID:       projectID,
	})
	if err != nil {
		return fmt.Errorf("create api key: %w", err)
	}
	return nil
}

// --- Publish & Distribution ---

func (s *Service) GetPublishStatus(ctx context.Context, payload *gen.GetPublishStatusPayload) (*gen.PublishStatusResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.requirePluginRead(ctx, ac); err != nil {
		return nil, err
	}

	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin())
	if err != nil {
		return nil, fmt.Errorf("evaluate plugin administrator access: %w", err)
	}

	configurationWriteAllowed, err := configwrite.Allowed(ctx, s.repo, ac.ActiveOrganizationID, *ac.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("evaluate plugin configuration eligibility: %w", err)
	}

	result := &gen.PublishStatusResult{
		ConfigurationWriteAllowed:  &configurationWriteAllowed,
		ObservabilityPublished:     false,
		Configured:                 s.github != nil,
		Connected:                  false,
		RepoOwner:                  nil,
		RepoName:                   nil,
		RepoURL:                    nil,
		MarketplaceURL:             nil,
		ClaudeObservabilityPlugin:  nil,
		CodexObservabilityPlugin:   nil,
		CursorObservabilityPlugin:  nil,
		VibeObservabilityPlugin:    nil,
		VibeObservabilityAvailable: nil,
		HasCollaborators:           nil,
		UpToDate:                   nil,
		AutomaticSyncPending:       nil,
		Plugins:                    nil,
		LastPublishedAt:            nil,
		LiveVersion:                nil,
	}

	if s.github != nil {
		destination, err := s.repo.GetPluginPublishDestination(ctx, *ac.ProjectID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeUnexpected, err, "get github connection").LogError(ctx, s.logger)
		}
		conn := destination.PluginGithubConnection
		// The marketplace refuses a repository without a verified binding
		// until staff migrate it, so its install URL and freshness would both
		// mislead. Such a project reads as not connected; publishing explains
		// that the repository needs migration.
		if err == nil && destination.Bound {
			reconciled, reconcileErr := s.reconcileLegacyHooksPassive(ctx, *ac.ProjectID, ac.ActiveOrganizationID, conn)
			legacyVerificationFailed := reconcileErr != nil
			if reconcileErr != nil {
				s.logger.WarnContext(ctx, "legacy hooks verification unresolved during status read", attr.SlogProjectID(ac.ProjectID.String()), attr.SlogError(reconcileErr))
			} else {
				conn = reconciled
			}
			result.Connected = true
			result.RepoOwner = &conn.RepoOwner
			result.RepoName = &conn.RepoName
			repoURL := fmt.Sprintf("https://github.com/%s/%s", conn.RepoOwner, conn.RepoName)
			result.RepoURL = &repoURL
			// The observability plugin slugs are org-name-derived (see naming
			// package); surface them so install UIs never re-derive the formula.
			// HooksOrgName keeps the reported slugs pointing at the published
			// directories when a rename happened while the rollout gate carried
			// the hooks subtree.
			slugCfg := GenerateConfig{
				publishedHooksPlatforms: nil,
				publishedHooksLayout:    "",

				OrgName:          s.resolveOrganizationName(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug),
				OrgEmail:         "",
				OrgID:            "",
				ServerURL:        "",
				APIKey:           "",
				HooksAPIKey:      "",
				HooksKeyIsAgent:  false,
				ProjectSlug:      "",
				IsDefaultProject: false,
				Version:          "",
				MarketplaceName:  "",
				HooksOrgName:     naming.PublishedHooksOrgName(conn.PublishedHooksConfig),
				BrowserLogin:     false,
				InstallRoute:     InstallRouteMarketplace,
				InstallFailOpen:  false,
			}
			observabilityEnabled, err := s.projectObservabilityEnabled(ctx, *ac.ProjectID)
			if err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "read observability plugin setting").LogError(ctx, s.logger)
			}
			if observabilityEnabled {
				project, err := projectsrepo.New(s.db).GetProjectWithOrganizationMetadata(ctx, *ac.ProjectID)
				if err != nil {
					return nil, oops.E(oops.CodeUnexpected, err, "read observability publication context").LogError(ctx, s.logger)
				}
				projectSlug := project.Slug
				if ac.ProjectSlug != nil {
					projectSlug = *ac.ProjectSlug
				}
				cfg := s.generateConfig(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug, projectSlug, *ac.ProjectID, s.organizationServerURL(project.DefaultHost), conn.PublishedHooksConfig)
				result.ObservabilityPublished = observabilityPublicationCurrent(conn, cfg)
				if !legacyVerificationFailed && publishedHooksPlatform(conn, "claude") {
					result.ClaudeObservabilityPlugin = conv.PtrEmpty(ClaudeObservabilitySlug(slugCfg))
				}
				if !legacyVerificationFailed && publishedHooksPlatform(conn, "codex") {
					result.CodexObservabilityPlugin = conv.PtrEmpty(CodexObservabilitySlug(slugCfg))
				}
				if !legacyVerificationFailed && publishedHooksPlatform(conn, "cursor") {
					result.CursorObservabilityPlugin = conv.PtrEmpty(CursorObservabilitySlug(slugCfg))
				}
				// The ZIP download depends only on the pin and the org name,
				// not on the marketplace repo, so availability is reported
				// on VibeObservabilityPluginAvailable alone. The slug is
				// reported from what was actually published: the stored
				// published hooks version matching the current generator —
				// a first publish skips the rollout gate and writes the
				// current hooks subtree, so rollout eligibility is the wrong
				// signal here.
				vibeStatus := VibeObservabilityStatusFor(slugCfg, conv.FromPGTextOrEmpty[string](conn.PublishedHooksVersion))
				result.VibeObservabilityAvailable = &vibeStatus.Available
				if vibeStatus.Published && publishedHooksPlatform(conn, "vibe") {
					result.VibeObservabilityPlugin = conv.PtrEmpty(vibeStatus.Plugin)
				}
			}
			// The marketplace URL contains a bearer token, not just a package
			// location, and keeps granting package access after a support or
			// impersonated session ends, so those sessions never receive it.
			showMarketplaceURL := decision.AllAllowed && authz.RefuseImpersonatedSession(ctx, "marketplace URL access") == nil
			if stored := marketplacetokens.FromConnection(conn); showMarketplaceURL && stored.Has() && s.serverURL != "" {
				token, err := s.marketplaceTokens.Open(ctx, s.db, stored)
				if err != nil {
					return nil, marketplacetokens.OpenError(ctx, s.logger, err, ac.ActiveOrganizationID)
				}
				marketplaceURL := fmt.Sprintf("%s%s%s.git", s.serverURL, marketplace.RoutePrefix, token)
				result.MarketplaceURL = &marketplaceURL
			}
			// Only a successful publish moves updated_at (recording or dropping
			// the published marketplace name leaves it alone), so it is a
			// faithful last-published timestamp.
			if conn.UpdatedAt.Valid {
				lastPublishedAt := formatTime(conn.UpdatedAt)
				result.LastPublishedAt = &lastPublishedAt
			}
			if !legacyVerificationFailed {
				if freshness := s.publishFreshness(ctx, ac, conn, observabilityEnabled); freshness != nil {
					result.UpToDate = new(freshness.UpToDate())
					result.AutomaticSyncPending = new(freshness.AutomaticPublishPending)
					result.Plugins = publishStatusPlugins(*freshness)
				}
			}
			result.LiveVersion = s.cachedLiveManifestVersion(ctx, ac, conn)

			if decision.AllAllowed {
				hasCollaborators, err := s.cachedHasDirectCollaborator(ctx, *ac.ProjectID, conn.RepoOwner, conn.RepoName)
				if err != nil {
					// Degrade rather than fail the whole status read — the
					// dashboard treats a missing value as "unknown", not "false".
					s.logger.WarnContext(ctx, "check repo collaborators", attr.SlogError(err))
				} else {
					result.HasCollaborators = &hasCollaborators
				}
			}
		}
	}

	return result, nil
}

// hasCollaboratorsCacheTTL bounds how stale the collaborator flag can be.
// GetPublishStatus is polled by the dashboard on every page load/refetch, so
// checking GitHub live on each call burns installation rate limits for data
// that only changes on publish or (async, outside our control) invitation
// acceptance — a short cache absorbs that traffic while staying close enough
// to real-time for the UI to reflect a just-added collaborator promptly.
const hasCollaboratorsCacheTTL = 60 * time.Second

func collaboratorCacheKey(owner, repo string) string {
	return fmt.Sprintf("plugins:has-collaborator:%s/%s", owner, repo)
}

// cachedHasDirectCollaborator wraps GitHubRepository.HasDirectCollaborator
// with a short-lived cache. Falls back to an uncached live call when no
// cache is configured (e.g. the publish-only worker instance from
// NewPublisher, which never serves GetPublishStatus).
func (s *Service) cachedHasDirectCollaborator(ctx context.Context, projectID uuid.UUID, owner, repo string) (bool, error) {
	key := collaboratorCacheKey(owner, repo)

	if s.cache != nil {
		var cached bool
		switch err := s.cache.Get(ctx, key, &cached); {
		case err == nil:
			return cached, nil
		case errors.Is(err, redisCache.ErrCacheMiss):
		default:
			s.logger.WarnContext(ctx, "read collaborator cache", attr.SlogError(err))
		}
	}
	client, err := s.projectRepository(ctx, projectID, owner, repo)
	if err != nil {
		return false, err
	}
	hasCollaborators, err := client.HasDirectCollaborator(ctx, s.github.InstallationID, owner, repo)
	if err != nil {
		return false, fmt.Errorf("check repo collaborators: %w", err)
	}
	if s.cache != nil {
		if err := s.cache.Set(ctx, key, &hasCollaborators, hasCollaboratorsCacheTTL); err != nil {
			s.logger.WarnContext(ctx, "write collaborator cache", attr.SlogError(err))
		}
	}

	return hasCollaborators, nil
}

// liveVersionCacheTTL bounds how stale the live manifest version can be. Like
// the collaborator flag, GetPublishStatus is polled by the dashboard, so
// reading GitHub on every call would burn installation rate limits for a value
// that only changes on publish. A manual publish busts the cache immediately;
// background auto-publishes run on the cache-less NewPublisher instance, so
// their version bump shows up within the TTL instead.
const liveVersionCacheTTL = 60 * time.Second

func liveVersionCacheKey(owner, repo string) string {
	return fmt.Sprintf("plugins:live-version:%s/%s", owner, repo)
}

// cachedLiveManifestVersion returns the manifest version currently live in the
// published repo — the version generateConfig stamped into the plugin.json
// files last pushed to GitHub, which is what plugin clients (Claude Code,
// Cursor, Codex) report for installed plugins. Cached per repo; a cached empty
// string records a definitive "no live manifest". Returns nil ("unknown") on
// any failure so a GitHub hiccup degrades the status read rather than failing
// it.
func (s *Service) cachedLiveManifestVersion(ctx context.Context, ac *contextvalues.AuthContext, conn repo.PluginGithubConnection) *string {
	key := liveVersionCacheKey(conn.RepoOwner, conn.RepoName)
	if s.cache != nil {
		var cached string
		switch err := s.cache.Get(ctx, key, &cached); {
		case err == nil:
			if cached == "" {
				return nil
			}
			return &cached
		case errors.Is(err, redisCache.ErrCacheMiss):
			// Fall through to the live read below.
		default:
			s.logger.WarnContext(ctx, "read live version cache", attr.SlogError(err))
		}
	}

	version, ok := s.liveManifestVersion(ctx, ac, conn)
	if !ok {
		// Transient failure: report unknown without caching so the next
		// uncached status read retries.
		return nil
	}

	if s.cache != nil {
		if err := s.cache.Set(ctx, key, &version, liveVersionCacheTTL); err != nil {
			s.logger.WarnContext(ctx, "write live version cache", attr.SlogError(err))
		}
	}

	if version == "" {
		return nil
	}
	return &version
}

// liveManifestVersion reads the version stamped into the live repo's Claude
// plugin.json, trying each of the project's current plugin slugs until one
// resolves — a plugin created after the last publish has no file yet, but the
// manifests a publish generates share one version, so any live one answers for
// the project. Plugins whose auto sync is off are tried last: an automatic
// publish copies their manifests unchanged, so theirs can be older. ok is false
// when the read failed transiently (GitHub error, malformed manifest), so the
// caller skips negative caching; a clean "no live manifest" returns ("", true).
func (s *Service) liveManifestVersion(ctx context.Context, ac *contextvalues.AuthContext, conn repo.PluginGithubConnection) (version string, ok bool) {
	pluginInfos, _, err := s.resolvePluginInfos(ctx, reportUnresolvedAddresses, *ac.ProjectID)
	if err != nil {
		// resolvePluginInfos already logged the underlying error.
		return "", false
	}
	pausedSlugs, err := s.repo.ListAutoSyncPausedPluginSlugs(ctx, *ac.ProjectID)
	if err != nil {
		s.logger.WarnContext(ctx, "live version: list plugins with auto sync off", attr.SlogError(err))
		return "", false
	}
	sort.SliceStable(pluginInfos, func(i, j int) bool {
		return !slices.Contains(pausedSlugs, pluginInfos[i].Slug) && slices.Contains(pausedSlugs, pluginInfos[j].Slug)
	})

	client, err := s.projectRepository(ctx, *ac.ProjectID, conn.RepoOwner, conn.RepoName)
	if err != nil {
		s.logger.WarnContext(ctx, "live version: verify repository", attr.SlogError(err))
		return "", false
	}
	for _, p := range pluginInfos {
		content, err := client.GetFileContent(ctx, s.github.InstallationID, conn.RepoOwner, conn.RepoName, "main", p.Slug+"/.claude-plugin/plugin.json")
		if errors.Is(err, ghclient.ErrFileNotFound) {
			continue
		}
		if err != nil {
			s.logger.WarnContext(ctx, "live version: get plugin manifest", attr.SlogError(err))
			return "", false
		}

		var manifest struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(content, &manifest); err != nil {
			s.logger.WarnContext(ctx, "live version: parse plugin manifest", attr.SlogError(err))
			return "", false
		}
		return manifest.Version, true
	}

	// None of the current plugins has a live manifest (e.g. they were all
	// created after the last publish): definitively absent.
	return "", true
}

// publishFreshness compares the project's current plugin state with what was
// last published, project-wide and per plugin. Nil means unknown: the
// connection predates fingerprints, or a transient compute error degraded the
// status read rather than failing it.
func (s *Service) publishFreshness(ctx context.Context, ac *contextvalues.AuthContext, conn repo.PluginGithubConnection, observabilityEnabled bool) *marketplaceFreshness {
	// Connections published before the hooks/MCP split carry no stored MCP
	// fingerprints, so there's nothing to compare against.
	if len(conn.PublishedMcpFingerprints) == 0 {
		return nil
	}

	// The fingerprint embeds the project slug, so it must match the slug used at
	// publish time. Sessions carry it; fall back to the project row otherwise.
	projectSlug := conv.PtrValOr(ac.ProjectSlug, "")
	if projectSlug == "" {
		project, err := projectsrepo.New(s.db).GetProjectByID(ctx, *ac.ProjectID)
		if err != nil {
			s.logger.WarnContext(ctx, "publish freshness: get project", attr.SlogError(err))
			return nil
		}
		projectSlug = project.Slug
	}

	pluginInfos, serverURL, err := s.resolvePluginInfos(ctx, requireAddresses, *ac.ProjectID)
	if err != nil {
		// resolvePluginInfos already logged the underlying error.
		return nil
	}

	// The eligibility inputs for the hooks component mirror the dashboard
	// publish path (PublishPlugins), which passes the same auth-context org id
	// and slug.
	freshness, err := s.resolveMarketplaceFreshness(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug, projectSlug, *ac.ProjectID, pluginInfos, serverURL, conn, observabilityEnabled)
	if err != nil {
		s.logger.WarnContext(ctx, "publish freshness: compare with the published marketplace", attr.SlogError(err))
		return nil
	}
	return &freshness
}

// publishStatusPlugins lists each plugin's freshness for the status result,
// in slug order.
func publishStatusPlugins(freshness marketplaceFreshness) []*gen.PluginPublishStatus {
	out := make([]*gen.PluginPublishStatus, 0, len(freshness.Plugins))
	for _, slug := range slices.Sorted(maps.Keys(freshness.Plugins)) {
		out = append(out, &gen.PluginPublishStatus{Slug: slug, UpToDate: freshness.Plugins[slug], AwaitingManualSync: freshness.AwaitingManualSync(slug)})
	}
	return out
}

// decodeMCPFingerprints parses the JSON per-plugin fingerprint map stored on a
// connection. It returns nil on empty or malformed input, so a decode failure is
// treated as "nothing matches" — the safe direction, forcing a republish that
// backfills a valid value.
func decodeMCPFingerprints(raw []byte) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	m := make(map[string]string)
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

func (s *Service) PublishPlugins(ctx context.Context, payload *gen.PublishPluginsPayload) (*gen.PublishPluginsResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequirePluginWrite(ctx, ac.ActiveOrganizationID, ac.ProjectID.String()); err != nil {
		return nil, fmt.Errorf("authorize plugin write: %w", err)
	}
	// A publish mints plugin keys and grants the named GitHub users access to
	// the repository that holds them.
	if err := authz.RefuseImpersonatedSession(ctx, "plugin publishing"); err != nil {
		return nil, err
	}

	if s.github == nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "GitHub publishing is not configured")
	}

	for _, u := range payload.GithubUsernames {
		if u == "" || !validGitHubUsername.MatchString(u) {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid github username: %q", u)
		}
	}

	// PublishPlugins is session-only — repo names embed the project slug,
	// which API key auth doesn't populate.
	if ac.ProjectSlug == nil {
		return nil, oops.E(oops.CodeUnauthorized, nil, "publish requires a session-authenticated context")
	}

	outcome, err := s.publishProject(ctx, publishProjectInput{
		ProjectID:        *ac.ProjectID,
		ProjectName:      "",
		ProjectSlug:      *ac.ProjectSlug,
		OrganizationID:   ac.ActiveOrganizationID,
		OrganizationSlug: ac.OrganizationSlug,
		Actor: publishActor{
			Principal:       urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
			DisplayName:     ac.Email,
			Slug:            nil,
			CreatedByUserID: ac.UserID,
		},
		GitHubUsernames: payload.GithubUsernames,
		CommitMessage:   "Update plugin packages",
		// A human clicked Publish: always republish so the manifest version
		// bumps and installed copies refresh. The hooks component is still gated
		// by the rollout inside publishProject — clicking Publish cannot force a
		// hooks upgrade onto an org the rollout hasn't cleared.
		SkipIfUnchanged: false,
		// Only manual sync includes pending edits of paused plugins. Setup and
		// collaborator actions explicitly opt out, even with a stale status read.
		IncludePausedPlugins: payload.IncludePausedPlugins == nil || *payload.IncludePausedPlugins,
		RotateHooksKey:       false,
		HooksKeyCandidate:    nil,
	})
	if err != nil {
		return nil, err
	}

	return &gen.PublishPluginsResult{RepoURL: outcome.RepoURL}, nil
}

type PublishProjectInput struct {
	ProjectID       uuid.UUID
	CreatedByUserID string
	CommitMessage   string
	// SkipIfUnchanged short-circuits the publish when the project's current
	// fingerprint matches the one last published, avoiding a no-op GitHub
	// commit and fresh API keys. Set by the automated rollout; the dashboard
	// publish leaves it false so a human-initiated publish always refreshes.
	//
	// There is deliberately NO flag to opt a publish into (or out of) hooks-
	// version gating: every publish path is gated unconditionally inside
	// publishProject, so no caller can force a hooks upgrade onto an org the
	// rollout hasn't cleared. The only lever to advance hooks is the org's
	// rollout pin in the admin dashboard (plus the staff organization canary, and the
	// legacy hooks-rollout flag for orgs no pin covers yet).
	SkipIfUnchanged bool
	// IncludePausedPlugins makes this a manual sync, like the dashboard's
	// PublishPlugins: it also publishes the pending changes of plugins whose
	// auto sync is off. Set only for a sync someone asked for.
	IncludePausedPlugins bool
}

type PublishProjectResult struct {
	RepoURL string
	// Skipped is true when SkipIfUnchanged was set and the fingerprint matched,
	// so nothing was published.
	Skipped bool
}

// UsableAPIKeyCreatorID reports whether userID is shaped like a value that can
// be written to api_keys.created_by_user_id such that GetAPIKeyByKeyHash (which
// JOINs users) will find the key. The empty string and the historical 'system'
// placeholder fail that JOIN. This is the cheap shape check only -- it says
// nothing about whether the id belongs to a current member of the target
// organization, which requirePluginAPIKeyCreator establishes against the
// database. Exported so the rollout workflow can drop a candidate the actor
// resolution found no member for, without a second copy of the sentinel values.
func UsableAPIKeyCreatorID(userID string) bool {
	return userID != "" && userID != "system"
}

func requirePluginAPIKeyCreator(ctx context.Context, db usersrepo.DBTX, organizationID, userID string) error {
	if !UsableAPIKeyCreatorID(userID) {
		return fmt.Errorf("created by user id must be a real user")
	}
	members, err := usersrepo.New(db).GetConnectedUsersByIDs(ctx, usersrepo.GetConnectedUsersByIDsParams{
		Ids:            []string{userID},
		OrganizationID: organizationID,
	})
	if err != nil {
		return fmt.Errorf("get plugin api key creator: %w", err)
	}
	if len(members) == 0 {
		return fmt.Errorf("%w: created by user id %q", ErrPluginAPIKeyCreatorNotMember, userID)
	}
	return nil
}

// ErrPluginAPIKeyCreatorNotMember reports that no current member of the
// project's organization could be resolved as the publish actor: the
// organization has nobody the minted API keys could be attributed to. Retrying
// the same publish cannot change that.
var ErrPluginAPIKeyCreatorNotMember = errors.New("no organization member is available as the plugin publish actor")

// ErrOrganizationDisabled reports that the project's organization is disabled,
// so nothing is published for it: no GitHub commit and no new plugin API keys.
// Retrying is refused the same way until the organization is re-enabled.
var ErrOrganizationDisabled = errors.New("organization is disabled")

// resolvePublishActor picks the users.id the publish's API keys are attributed
// to (see ResolvePluginPublishActor). The user who made the change wins while
// they are a member of the organization; a Speakeasy admin editing another
// organization, the rollout sweep, and the CLI restore all fall back to an
// existing member so the publish goes out immediately under an id that
// authenticates.
func (s *Service) resolvePublishActor(ctx context.Context, projectID uuid.UUID, organizationID, preferredUserID string) (string, error) {
	actor, err := s.repo.ResolvePluginPublishActor(ctx, repo.ResolvePluginPublishActorParams{
		OrganizationID:  organizationID,
		PreferredUserID: preferredUserID,
		ProjectID:       projectID,
	})
	if err != nil {
		return "", fmt.Errorf("resolve plugin publish actor: %w", err)
	}
	if !UsableAPIKeyCreatorID(actor) {
		return "", fmt.Errorf("%w: organization %q", ErrPluginAPIKeyCreatorNotMember, organizationID)
	}
	return actor, nil
}

func (s *Service) PublishProject(ctx context.Context, input PublishProjectInput) (*PublishProjectResult, error) {
	project, err := projectsrepo.New(s.db).GetProjectWithOrganizationMetadata(ctx, input.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("get project with organization metadata: %w", err)
	}
	if s.github == nil {
		return nil, fmt.Errorf("github publishing is not configured")
	}

	actorDisplayName := "Speakeasy"
	result, err := s.publishProject(ctx, publishProjectInput{
		ProjectID:        project.ProjectID,
		ProjectName:      project.ProjectName,
		ProjectSlug:      project.ProjectSlug,
		OrganizationID:   project.ID,
		OrganizationSlug: project.Slug,
		Actor: publishActor{
			Principal:       urn.NewPrincipal(urn.PrincipalTypeUser, "system"),
			DisplayName:     &actorDisplayName,
			Slug:            nil,
			CreatedByUserID: input.CreatedByUserID,
		},
		GitHubUsernames:      nil,
		CommitMessage:        conv.Default(input.CommitMessage, "Update plugin packages"),
		SkipIfUnchanged:      input.SkipIfUnchanged,
		IncludePausedPlugins: input.IncludePausedPlugins,
		RotateHooksKey:       false,
		HooksKeyCandidate:    nil,
	})
	if err != nil {
		return nil, err
	}

	return &PublishProjectResult{RepoURL: result.RepoURL, Skipped: result.Skipped}, nil
}

type publishActor struct {
	Principal       urn.Principal
	DisplayName     *string
	Slug            *string
	CreatedByUserID string
}

type publishProjectInput struct {
	ProjectID        uuid.UUID
	ProjectName      string
	ProjectSlug      string
	OrganizationID   string
	OrganizationSlug string
	Actor            publishActor
	GitHubUsernames  []string
	CommitMessage    string
	SkipIfUnchanged  bool
	// IncludePausedPlugins publishes the pending changes of plugins whose auto
	// sync is off. Only a manual sync sets it: the dashboard's PublishPlugins,
	// or a PublishProject someone asked for. Every other publish is automatic
	// and keeps each such plugin as it was last published, or leaves it out if
	// it was never published.
	IncludePausedPlugins bool
	// RotateHooksKey makes this a hooks-only publish: the hooks subtree
	// regenerates so HooksKeyCandidate is baked into the published observability
	// plugin, and the MCP component is carried untouched so the consumer key
	// customers already installed keeps working.
	RotateHooksKey bool
	// HooksKeyCandidate is the already-minted hooks key to embed when
	// RotateHooksKey is set. persistPluginAPIKeys writes it after a successful
	// GitHub push.
	HooksKeyCandidate *pluginAPIKeyCandidate
}

// CurrentHooksGeneratorVersion reports hooksGeneratorVersion as a number: the
// hooks version this build publishes to an organization once its rollout pin
// reaches it.
func CurrentHooksGeneratorVersion() (int, error) {
	current, err := strconv.Atoi(hooksGeneratorVersion)
	if err != nil {
		return 0, fmt.Errorf("parse hooks generator version: %w", err)
	}
	return current, nil
}

// hooksRolloutEligible reports whether the org is cleared to receive the current
// hooksGeneratorVersion. The staff organization, the canary, always is: that is
// configuration rather than a pin so a missing or mistaken pin can never strand
// our own team on a stale hooks version. Otherwise the org's effective
// rollout pin — its override, or else the platform-wide default, both set from
// the admin dashboard — must reach the current version. Until a default pin
// exists, an org without an override falls back to the legacy FlagHooksRollout
// payload. It fails closed: a pin read error, a missing provider or payload, or
// a parse error all mean "not eligible", so the org keeps its published hooks
// rather than rolling forward on an incomplete signal.
func (s *Service) hooksRolloutEligible(ctx context.Context, orgID, orgSlug string) bool {
	if s.staffOrg.Is(orgID) {
		return true
	}

	// hooksGeneratorVersion is a compile-time numeric constant; a non-numeric
	// value would be a programming error, so treat it as "no one is eligible"
	// rather than silently rolling everyone forward.
	current, err := CurrentHooksGeneratorVersion()
	if err != nil {
		return false
	}

	if s.hooksPins == nil {
		return false
	}
	pins, err := s.hooksPins.OrganizationPins(ctx, orgID)
	if err != nil {
		s.logger.WarnContext(ctx, "read hooks rollout pins; carrying current hooks",
			attr.SlogOrganizationID(orgID),
			attr.SlogError(err),
		)
		return false
	}
	if pin, _ := pins.Effective(orgID); pin != nil {
		return pin.Version >= current
	}

	return s.legacyHooksRolloutFlagEligible(ctx, orgID, orgSlug, current)
}

// legacyHooksRolloutFlagEligible reads the FlagHooksRollout payload — JSON
// {"version": N} naming the highest hooks version cleared for the org — for
// orgs no admin pin covers yet.
func (s *Service) legacyHooksRolloutFlagEligible(ctx context.Context, orgID, orgSlug string, current int) bool {
	if s.features == nil {
		return false
	}

	payload, err := s.features.FlagPayload(ctx, feature.FlagHooksRollout, orgID, feature.OrgProjectGroups(orgSlug, ""))
	if err != nil {
		s.logger.WarnContext(ctx, "resolve hooks rollout flag payload; carrying current hooks",
			attr.SlogOrganizationID(orgID),
			attr.SlogError(err),
		)
		return false
	}
	if len(payload) == 0 {
		return false
	}

	var pin struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(payload, &pin); err != nil {
		s.logger.WarnContext(ctx, "parse hooks rollout flag payload; carrying current hooks",
			attr.SlogOrganizationID(orgID),
			attr.SlogError(err),
		)
		return false
	}

	return pin.Version >= current
}

// publishOutcome is the internal result of publishProject. Skipped is true when
// SkipIfUnchanged was set and the fingerprint matched, in which case no GitHub
// commit was made and RepoURL points at the existing repo (or is empty if the
// project has no connection yet).
type publishOutcome struct {
	RepoURL string
	Skipped bool
	// HooksConfigDeferred is true when hook-output-affecting config changed (a
	// marketplace rename or browser-login toggle) but the org isn't cleared
	// for the current hooks version, so the hooks subtree was carried unchanged
	// rather than regenerated (which would advance the org past the rollout gate).
	// The change applies automatically once the org becomes eligible. MCP and the
	// shared marketplace manifests still publish; only the observability hooks lag.
	HooksConfigDeferred bool
	// HooksKeyPublished is true when a RotateHooksKey publish actually baked the
	// caller's HooksKeyCandidate into the repo AND persisted it. It is false
	// whenever the rotation was held back — by the rollout gate re-read here, or
	// by a skip — and the caller then owns persisting that candidate, because the
	// plaintext has already been handed out.
	HooksKeyPublished bool
}

func (s *Service) publishProject(ctx context.Context, input publishProjectInput) (*publishOutcome, error) {
	// A publish mints plugin keys and pushes them to the marketplace
	// repository, so a support or impersonated session cannot run one.
	// Background publishes carry no such session.
	if err := authz.RefuseImpersonatedSession(ctx, "plugin publishing"); err != nil {
		return nil, err
	}

	// Every publish path ends here, including background publishes that were
	// queued before the organization was disabled.
	disabled, err := s.repo.IsOrganizationDisabled(ctx, input.OrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "check organization status").LogError(ctx, s.logger)
	}
	if disabled {
		return nil, oops.E(oops.CodeForbidden, ErrOrganizationDisabled, "organization is disabled")
	}

	actorID, err := s.resolvePublishActor(ctx, input.ProjectID, input.OrganizationID, input.Actor.CreatedByUserID)
	if err != nil {
		return nil, err
	}
	input.Actor.CreatedByUserID = actorID

	destination, connErr := s.repo.GetPluginPublishDestination(ctx, input.ProjectID)
	if connErr != nil && !errors.Is(connErr, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, connErr, "get github connection").LogError(ctx, s.logger)
	}
	hasConnection := connErr == nil
	var firstPublishConn *pgxpool.Conn
	if !hasConnection {
		// Take the project repository lock before loading any package inputs.
		// Disconnected support writes either commit before this snapshot or
		// see the connection once this publish finishes. Use the same reserved
		// session for provisioning and persistence to avoid relocking it from
		// a separate pool connection.
		var release func()
		firstPublishConn, release, err = s.acquireProjectRepositoryLock(ctx, input.ProjectID)
		if err != nil {
			return nil, s.repositoryResolutionError(ctx, err)
		}
		defer release()
		destination, connErr = repo.New(firstPublishConn).GetPluginPublishDestination(ctx, input.ProjectID)
		if connErr != nil && !errors.Is(connErr, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeUnexpected, connErr, "recheck github connection").LogError(ctx, s.logger)
		}
		hasConnection = connErr == nil
	}
	pluginInfos, serverURL, err := s.resolvePluginInfos(ctx, requireAddresses, input.ProjectID)
	if err != nil {
		return nil, err
	}

	projectName := input.ProjectName
	if projectName == "" {
		project, err := projectsrepo.New(s.db).GetProjectByID(ctx, input.ProjectID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "get project").LogError(ctx, s.logger)
		}
		projectName = project.Name
	}
	if hasConnection && !destination.Bound {
		if input.RotateHooksKey {
			// The marketplace cannot be republished until staff bind its
			// repository, but a leaked credential must still be replaceable.
			// The caller persists the candidate in the database and reports
			// the marketplace update as deferred, as it does for a held-back
			// rollout.
			s.logger.InfoContext(ctx, "defer observability credential republish until the plugin repository is bound",
				attr.SlogProjectID(input.ProjectID.String()))
			return &publishOutcome{
				RepoURL:             "",
				Skipped:             true,
				HooksConfigDeferred: true,
				HooksKeyPublished:   false,
			}, nil
		}
		return nil, oops.E(oops.CodeConflict, ErrGitHubRepoConflict, "no verified binding for the plugin repository").LogWarn(ctx, s.logger)
	}
	existing := destination.PluginGithubConnection
	var flatProof flatCredentialReference
	approvedHooksUpgrade := s.approvedHooksReplacement(ctx, existing, input.OrganizationID, input.OrganizationSlug, pluginInfos)
	if hasConnection && !approvedHooksUpgrade {
		existing, err = s.reconcileLegacyHooks(ctx, input.ProjectID, input.OrganizationID, existing, legacyHooksCheck{rename: false, orgSlug: "", flatProof: &flatProof})
		if err != nil {
			return nil, err
		}
	}
	publishedMCPFingerprints := decodeMCPFingerprints(existing.PublishedMcpFingerprints)
	// A verified replacement can already have a connection row without any
	// published files to carry. Treat it as an initial publication for generation,
	// but still require its exact binding and never create another repository.
	firstPublish := len(publishedMCPFingerprints) == 0 &&
		conv.FromPGTextOrEmpty[string](existing.PublishedFingerprint) == "" &&
		conv.FromPGTextOrEmpty[string](existing.PublishedHooksVersion) == ""

	// MCP distribution may precede observability. Only an existing hooks
	// publication is an upgrade subject to the hooks rollout/carry gate.
	firstHooksPublish := conv.FromPGTextOrEmpty[string](existing.PublishedHooksVersion) == ""

	// The stored snapshot carries the marketplace name the repo was last
	// published under, so cfg.MarketplaceName stays frozen across org renames,
	// project slug changes, and default-project changes.
	cfg := s.generateConfig(ctx, input.OrganizationID, input.OrganizationSlug, input.ProjectSlug, input.ProjectID, serverURL, existing.PublishedHooksConfig)

	// GitHub repo owner/name are case-insensitive. Normalize at the boundary
	// so the rows we persist round-trip cleanly through the case-insensitive
	// unique index on (installation_id, LOWER(repo_owner), LOWER(repo_name)).
	repoOwner := strings.ToLower(s.github.Org)
	repoName := strings.ToLower(input.OrganizationSlug + "-" + input.ProjectSlug + "-plugins")
	if hasConnection {
		// A project slug change must not move an existing publication to a new repository.
		// projectRepository verifies this stored name against the immutable binding before I/O.
		repoName = existing.RepoName
	}
	repoURL := fmt.Sprintf("https://github.com/%s/%s", repoOwner, repoName)

	// Package admission is available before the first Platform MCP connection,
	// but placement remains restricted to the organization's default-project
	// marketplace so other project repositories never receive this org package.
	// The per-plugin MCP fingerprints and the hooks generator version are the two
	// independent rollout signals. Compute both up front so we can short-circuit
	// unchanged publishes before touching GitHub and persist them after a
	// successful push.
	observabilityEnabled, err := s.projectObservabilityEnabled(ctx, input.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read observability plugin setting").LogError(ctx, s.logger)
	}
	// rotateHooks is decided below, once the rollout gate has resolved the hooks
	// version this org may receive; a rotation the gate holds back must not
	// change what this publish does at all.
	rotateHooks := false

	// Snapshot the hook-output-affecting config (resolved marketplace name,
	// browser login, server URL, etc.). A rename or browser-login toggle
	// changes generated hook content while leaving hooksGeneratorVersion untouched,
	// so this snapshot is the only signal that catches those; without it the hooks
	// subtree would be carried stale. The version and this config together decide
	// whether hooks must regenerate.
	currentHooksConfig := hooksConfigSnapshot(cfg)
	currentHooksConfigJSON, err := marshalHooksConfig(currentHooksConfig)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "marshal hooks config").LogError(ctx, s.logger)
	}
	currentHooksConfigHash := hooksConfigHash(currentHooksConfig)
	publishedHooksConfigHash := storedHooksConfigHash(existing.PublishedHooksConfig)

	// The hooks version + config this org should converge to. This gate is
	// UNCONDITIONAL — it is not an opt-in per call site — so no publish path (the
	// automated rollout, a dashboard publish, a marketplace rename, an
	// browser-login toggle) can force a hooks change onto an org that the
	// rollout hasn't cleared. The single lever to advance an org is its rollout
	// pin in the admin dashboard (plus the staff organization canary, and the legacy
	// hooks-rollout flag for orgs no pin covers yet); see
	// hooksRolloutEligible. When an org isn't eligible we carry its already-
	// published hooks verbatim (both version AND config), because regenerating
	// always lands on the current generator version and would advance it past the
	// gate. A first hooks publication gets the current values even if MCP is
	// already published: there is no prior hooks subtree to carry. The gate
	// only holds back upgrades to existing hooks publications.
	targetHooksVersion := hooksGeneratorVersion
	targetHooksConfigJSON := currentHooksConfigJSON
	targetHooksConfigHash := currentHooksConfigHash
	hooksConfigDeferred := false
	// An organization rename must not move hooks over an existing plugin's
	// package. Keep the published hooks until those slugs no longer conflict.
	hooksCollision := observabilityEnabled && hooksPackagesCollide(pluginInfos, cfg.OrgName)
	if hooksCollision && (firstPublish || naming.PublishedHooksOrgName(existing.PublishedHooksConfig) == "" || hooksPackagesCollide(pluginInfos, naming.PublishedHooksOrgName(existing.PublishedHooksConfig))) {
		return nil, oops.E(oops.CodeFailedPrecondition, nil, "Observability package directories conflict with a plugin. Resolve the plugin slug conflict before publishing.")
	}
	if !firstHooksPublish && (hooksCollision || !s.hooksRolloutEligible(ctx, input.OrganizationID, input.OrganizationSlug)) {
		// A pin change, failed pin read or newly conflicting slug can turn
		// a planned upgrade into a carry. Restore the skipped proof before
		// deriving fingerprints or accepting an unchanged publication.
		if approvedHooksUpgrade && observabilityEnabled {
			existing, err = s.reconcileLegacyHooks(ctx, input.ProjectID, input.OrganizationID, existing, legacyHooksCheck{rename: false, orgSlug: "", flatProof: &flatProof})
			if err != nil {
				return nil, err
			}
			publishedHooksConfigHash = storedHooksConfigHash(existing.PublishedHooksConfig)
		}
		targetHooksVersion = conv.FromPGTextOrEmpty[string](existing.PublishedHooksVersion)
		targetHooksConfigJSON = existing.PublishedHooksConfig
		targetHooksConfigHash = publishedHooksConfigHash
		if publishedHooksConfigHash != currentHooksConfigHash {
			// Hook-affecting config changed but the org isn't cleared for the
			// current hooks version, so we carry the published hooks rather than
			// regenerate (which would advance it). The change applies automatically
			// once the org becomes eligible; callers may surface the deferral.
			hooksConfigDeferred = true
			s.logger.InfoContext(ctx, "hooks config change deferred until org eligible for current hooks version",
				attr.SlogOrganizationID(input.OrganizationID))
		}
	}
	if !observabilityEnabled {
		// Omit the hooks subtree entirely. An empty published version is the
		// disabled project's target so later unchanged publishes skip, and
		// re-enabling looks like a first hooks publish. The stored config then
		// records authoritative absence and the marketplace name. Config never decides a
		// disabled project's hooks change: a leftover published hooks version is
		// what marks a subtree still to remove.
		targetHooksVersion = ""
		targetHooksConfigJSON = []byte(`{"hooks_verified_absent":true}`)
		targetHooksConfigHash = publishedHooksConfigHash
		hooksConfigDeferred = false
	}
	// A credential rotation regenerates the hooks subtree, which always lands on
	// the CURRENT generator version — so it has to clear the same gate as any
	// other hooks change. The gate is re-read here rather than trusted from the
	// caller: between the caller's check and this point a flag flip could
	// otherwise push an uncleared version onto the org. A held-back rotation
	// leaves the published credential in place and is reported as deferred.
	if input.RotateHooksKey {
		if !firstHooksPublish && observabilityEnabled && !hooksCollision && targetHooksVersion == hooksGeneratorVersion {
			rotateHooks = true
		} else {
			// Publish nothing. This call exists only to carry a new credential
			// into an existing marketplace, and there is either no publication
			// yet or the rollout gate says it may not proceed — so falling
			// through to an ordinary publish would do work the caller never
			// asked for: regenerating MCP (minting a consumer key customers did
			// not ask to rotate), or regenerating the hooks subtree through the
			// not-carriable fallback below, which mints a THIRD hooks key and
			// advances a gated org past the very gate that just held it back.
			// The caller persists its candidate instead and reports the
			// marketplace update as deferred.
			return &publishOutcome{
				RepoURL:             repoURL,
				Skipped:             true,
				HooksConfigDeferred: true,
				HooksKeyPublished:   false,
			}, nil
		}
	}

	// Plugins whose auto sync is off keep what was last published on every
	// publish except the manual sync: held ones are copied from the repo with
	// their stored fingerprint, never-published ones are left out. Every
	// decision below works from this plan, so a held plugin's pending changes
	// neither trigger nor ride along with an automatic publish.
	hooksChanged := firstPublish ||
		rotateHooks ||
		conv.FromPGTextOrEmpty[string](existing.PublishedHooksVersion) != targetHooksVersion ||
		publishedHooksConfigHash != targetHooksConfigHash
	carryHooks := observabilityEnabled && !hooksChanged
	carryHooksOrgName, hooksPrefixes := hooksCarryPrefixes(targetHooksConfigJSON, cfg.OrgName)
	planCfg := cfg
	if carryHooks {
		// Reconciliation may legitimately skip proof after an opt-out.
		// An earlier enabled snapshot cannot authorize carrying that package.
		if hooksLayout(targetHooksConfigJSON) == flatHooksLayout && flatProof.keyHash == "" {
			return nil, oops.E(oops.CodeConflict, nil, "Marketplace observability changed during publication. Retry the operation.")
		}
		// Generators 12, 14, 15 and 16 predate layout/platform metadata and shipped
		// only Claude, Cursor and Codex. Select that historical contract rather
		// than requiring roots introduced later. carryHooksSubtree still proves
		// every artifact against the frozen renderer before anything is pushed.
		if (targetHooksVersion == "12" || targetHooksVersion == "14" || targetHooksVersion == "15" || targetHooksVersion == "16") && hooksLayout(targetHooksConfigJSON) == "" {
			targetHooksConfigJSON, err = verifiedHooksSnapshot(targetHooksConfigJSON, carryHooksOrgName, input.OrganizationID, preBootstrapHooksLayout, []string{"claude", "cursor", "codex"}, true)
			if err != nil {
				return nil, fmt.Errorf("select historical hooks carry contract: %w", err)
			}
		}
		cfg.publishedHooksPlatforms = naming.PublishedHooksPlatforms(targetHooksConfigJSON)
		cfg.publishedHooksLayout = hooksLayout(targetHooksConfigJSON)
		planCfg.publishedHooksPlatforms = cfg.publishedHooksPlatforms
		planCfg.publishedHooksLayout = cfg.publishedHooksLayout
		planCfg.HooksOrgName = carryHooksOrgName
	}
	plan := allPluginsActive(pluginInfos)
	// Fingerprints stored before the files-v2 encoding still describe an
	// unchanged plugin; compare against their upgraded values so such a plugin
	// is neither held for a manual sync nor read as changed.
	publishedMCPFingerprints, err = upgradeLegacyFingerprints(publishedMCPFingerprints, pluginInfos, planCfg, observabilityEnabled)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "upgrade stored mcp fingerprints").LogError(ctx, s.logger)
	}
	// Recovery has no fingerprints from which to carry paused packages. Only
	// an intentional manual sync may publish their drafts into the new repo.
	if !input.IncludePausedPlugins && hasConnection && firstPublish {
		paused, err := s.repo.ListAutoSyncPausedPluginSlugs(ctx, input.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("read paused plugins for repository recovery: %w", err)
		}
		if len(paused) > 0 {
			return nil, oops.E(oops.CodeFailedPrecondition, nil, "Repository recovery cannot preserve paused plugin packages without publication fingerprints. Run an intentional manual sync to recover the marketplace.")
		}
	}
	if !input.IncludePausedPlugins {
		plan, err = s.planPausedPlugins(ctx, input.ProjectID, repoOwner, repoName, pluginInfos, publishedMCPFingerprints, planCfg, observabilityEnabled)
		if err != nil {
			return nil, err
		}
	}

	// Decide which components to (re)generate. A human publish refreshes customer
	// MCP packages so installed copies pick up a new manifest version. A
	// Platform-only transition deliberately carries those customer packages
	// unchanged. Hooks change independently based on their version and
	// output-affecting config. A credential rotation is hooks-only: it never
	// treats MCP as changed, so the consumer packages customers installed -- and
	// the consumer key baked into them -- are carried untouched.

	// A carried hooks subtree keeps the directory names it was published under,
	// which diverge from cfg.OrgName after an org rename, and the shared
	// manifests point their observability entries at those directories.
	// Fingerprint the manifests as this publish will push them, or every
	// automatic publish after such a rename would read them as changed.
	fingerprintCfg := cfg
	if carryHooks {
		fingerprintCfg.HooksOrgName = carryHooksOrgName
	}
	mcpFingerprints, err := publishMCPFingerprints(plan.Active, plan.Held, fingerprintCfg, observabilityEnabled)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "compute mcp fingerprints").LogError(ctx, s.logger)
	}
	mcpChanged := !rotateHooks && (firstPublish ||
		!input.SkipIfUnchanged ||
		!maps.Equal(mcpFingerprints, publishedMCPFingerprints))

	if input.SkipIfUnchanged && !mcpChanged && !hooksChanged {
		// The shared MCP fingerprint hashes the marketplace manifests, so a match
		// proves the repo already carries the resolved name. Record it without a
		// republish: this freezes the name of a project that last published
		// before names were recorded. Best effort, since the next sweep retries.
		//
		// Only the computed name is recorded. An override fixes the name by
		// itself, and clearing a published override returns to the computed
		// name whether or not it was recorded. Recording an override could also
		// land just after an admin cleared it, when the clear found no recorded
		// name to forget, and so freeze the cleared name.
		recorded := naming.PublishedMarketplaceName(existing.PublishedHooksConfig)
		computed := naming.MarketplaceName(cfg.OrgName, cfg.ProjectSlug, cfg.IsDefaultProject)
		if recorded == "" && cfg.MarketplaceName == computed {
			if err := s.repo.RecordPublishedMarketplaceName(ctx, repo.RecordPublishedMarketplaceNameParams{
				MarketplaceName:         cfg.MarketplaceName,
				ProjectID:               input.ProjectID,
				RecordedMarketplaceName: conv.ToPGTextEmpty(recorded),
			}); err != nil {
				s.logger.WarnContext(ctx, "record published marketplace name for unchanged publish",
					attr.SlogProjectID(input.ProjectID.String()),
					attr.SlogError(err),
				)
			}
		}
		return &publishOutcome{RepoURL: repoURL, Skipped: true, HooksConfigDeferred: hooksConfigDeferred, HooksKeyPublished: false}, nil
	}

	// Only a project without a connection may create and bind a repository.
	var provision *repositoryProvisioning
	if !hasConnection {
		provision = &repositoryProvisioning{OrganizationID: input.OrganizationID, Actor: input.Actor, Conn: firstPublishConn}
	}
	client, repoName, err := s.resolveProjectRepository(ctx, input.ProjectID, repoOwner, repoName, provision)
	if err != nil {
		return nil, s.repositoryResolutionError(ctx, err)
	}
	repoURL = fmt.Sprintf("https://github.com/%s/%s", repoOwner, repoName)

	// When exactly one component changed, carry the other verbatim from the
	// existing repo so its files (and their embedded API key) are untouched.
	// Fetch only the files a carry reads: each is a GitHub round trip, and a
	// dashboard publish regenerates MCP, so fetching the whole repo would spend
	// most of the publish downloading files that are about to be replaced. A
	// first publish or a both-components change regenerates everything and
	// needs no fetch.
	var mcpPaths []string
	var optionalMCPPaths []string
	if !mcpChanged {
		mcpPaths, err = mcpFilePaths(plan.Active, cfg)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "enumerate mcp files").LogError(ctx, s.logger)
		}
		for _, p := range plan.Active {
			optionalMCPPaths = append(optionalMCPPaths, path.Join(p.Slug, pluginSkippedEnvVarsFilename))
		}
	}
	var existingFiles map[string][]byte
	if !firstPublish && (!mcpChanged || carryHooks) {
		mcpPathSet := make(map[string]struct{}, len(mcpPaths)+len(optionalMCPPaths))
		for _, p := range mcpPaths {
			mcpPathSet[p] = struct{}{}
		}
		for _, p := range optionalMCPPaths {
			mcpPathSet[p] = struct{}{}
		}
		include := func(path string) bool {
			if _, ok := mcpPathSet[path]; ok {
				return true
			}
			return carryHooks && slices.ContainsFunc(hooksPrefixes, func(prefix string) bool {
				return strings.HasPrefix(path, prefix)
			})
		}
		existingFiles, err = client.GetRepoFiles(ctx, s.github.InstallationID, repoOwner, repoName, "main", include)
		if err != nil {
			if !errors.Is(err, ghclient.ErrRepoNotFound) {
				return nil, oops.E(oops.CodeGatewayError, err, "get existing repo files").LogError(ctx, s.logger)
			}
			// The connection row exists but the repo is gone or empty; regenerate
			// both components rather than carrying stale files.
			existingFiles = nil
		}
	}

	// carry copies the given paths from the existing repo into dst; it reports
	// false when the fetch failed or any expected file is missing, so the caller
	// falls back to regenerating that component.
	carry := func(dst map[string][]byte, paths []string) bool {
		if existingFiles == nil {
			return false
		}
		staged := make(map[string][]byte, len(paths))
		for _, p := range paths {
			content, ok := existingFiles[p]
			if !ok {
				return false
			}
			staged[p] = content
		}
		maps.Copy(dst, staged)
		return true
	}

	files := make(map[string][]byte)
	// Held plugins keep the files they were last published with, including the
	// consumer key baked into them: publishing never revokes an older consumer
	// key, so those packages keep working. They go in first, so on any path
	// collision the files generated or carried below win.
	for _, held := range plan.Held {
		maps.Copy(files, held.Files)
	}
	var candidates []pluginAPIKeyCandidate
	var hooksCandidate *pluginAPIKeyCandidate
	if rotateHooks && input.HooksKeyCandidate != nil {
		hooksCandidate = input.HooksKeyCandidate
		candidates = append(candidates, *input.HooksKeyCandidate)
	}

	// MCP component: carry when unchanged, otherwise regenerate with a fresh key.
	carriedMCP := false
	if !mcpChanged {
		carriedMCP = carry(files, mcpPaths)
		if carriedMCP {
			for _, p := range optionalMCPPaths {
				if content, ok := existingFiles[p]; ok {
					files[p] = content
				}
			}
		}
	}
	if rotateHooks && !carriedMCP {
		// Regenerating MCP here would mint a replacement consumer key and rewrite
		// the packages customers already installed — the opposite of what a
		// hooks-only rotation promises. Refuse instead, and let the caller
		// republish the marketplace first.
		return nil, oops.E(oops.CodeFailedPrecondition, nil,
			"cannot rotate the observability credential while the published MCP packages are out of date or unreadable: publish the marketplace first").LogWarn(ctx, s.logger)
	}
	if !carriedMCP {
		mcpCandidate, err := s.buildPluginAPIKeyCandidate(ctx, auth.APIKeyScopeConsumer, "mcp")
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "build plugin mcp api key").LogError(ctx, s.logger)
		}
		cfg.APIKey = mcpCandidate.fullKey
		mcpFiles, err := generateMCPFiles(plan.Active, cfg)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "generate mcp files").LogError(ctx, s.logger)
		}
		maps.Copy(files, mcpFiles)
		candidates = append(candidates, mcpCandidate)
	}
	// Hooks component: carry when the target version+config match what's
	// published (including gated orgs pinned to an older version), otherwise
	// regenerate with a fresh hooks key. The carry is prefix-based so it works
	// across generator versions with different file layouts — enumerating the
	// CURRENT generator's paths would fail against an older published layout
	// and silently regenerate past the rollout gate.
	carriedHooks := false
	if carryHooks {
		_, carriedHooks = carryHooksSubtree(files, existingFiles, targetHooksConfigJSON, cfg.OrgName)
		if !carriedHooks && (hooksLayout(targetHooksConfigJSON) != "" || targetHooksVersion != hooksGeneratorVersion) {
			return nil, oops.E(oops.CodeFailedPrecondition, nil, "Cannot preserve the verified historical observability package because its published artifacts are unavailable or incomplete. No packages were changed.")
		}
		if carriedHooks && hooksLayout(targetHooksConfigJSON) == preBootstrapHooksLayout {
			if err := retargetPreBootstrapMarketplace(files, targetHooksConfigJSON, carryHooksOrgName, cfg.MarketplaceName); err != nil {
				return nil, oops.E(oops.CodeFailedPrecondition, err, "Cannot preserve the historical Codex package across this marketplace rename. No packages were changed.")
			}
		}
		if hooksCollision && !carriedHooks {
			return nil, oops.E(oops.CodeFailedPrecondition, nil, "Cannot preserve observability packages during a slug conflict because their published files are unavailable. Resolve the plugin slug conflict before publishing.")
		}
	}
	if carriedHooks && targetHooksVersion == "" {
		// Pre-split hooks have no recorded generator version. Keep a non-empty
		// legacy marker when writing split metadata so the next publish still
		// recognizes this carried subtree as an existing opt-in.
		targetHooksVersion = "legacy"
	}
	if observabilityEnabled && !carriedHooks {
		if hooksCandidate == nil {
			candidate, err := s.buildPluginAPIKeyCandidate(ctx, auth.APIKeyScopeHooks, "hooks")
			if err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "build plugin hooks api key").LogError(ctx, s.logger)
			}
			hooksCandidate = &candidate
			candidates = append(candidates, candidate)
		}
		cfg.HooksAPIKey = hooksCandidate.fullKey
		hooksFiles, err := generateHooksFiles(cfg)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "generate hooks files").LogError(ctx, s.logger)
		}
		maps.Copy(files, hooksFiles)
		// What lands in the repo is the CURRENT generator's output; persist that
		// truthfully even when the rollout gate had pinned an older published
		// version — recording the stale version would make every subsequent
		// publish repeat this fallback and mint another hooks key. Reaching here
		// past the gate is only possible when the published subtree is missing
		// or unreadable, and regenerating is the one way to keep the repo
		// installable.
		if targetHooksVersion != hooksGeneratorVersion {
			s.logger.WarnContext(ctx, "published hooks subtree not carriable; regenerating at current hooks version despite rollout gate",
				attr.SlogOrganizationID(input.OrganizationID))
		}
		targetHooksVersion = hooksGeneratorVersion
		platforms := []string{"claude", "cursor", "codex", "opencode", "copilot", "openclaw", "pi"}
		if VibeObservabilityPluginAvailable(cfg) {
			platforms = append(platforms, "vibe")
		}
		currentHooksConfigJSON, err = verifiedHooksSnapshot(currentHooksConfigJSON, cfg.OrgName, cfg.OrgID, "bootstrap", platforms, true)
		if err != nil {
			return nil, fmt.Errorf("record generated hooks platforms: %w", err)
		}
		cfg.publishedHooksPlatforms = nil
		cfg.publishedHooksLayout = ""
		targetHooksConfigJSON = currentHooksConfigJSON
		hooksConfigDeferred = false
	}

	// Record the name the shared manifests below are pushed under, whichever
	// way the hooks subtree went. A carried snapshot would otherwise keep the
	// name from its last hooks regeneration, and a disabled project would
	// record none. The key sits outside the hashed hooks config fields, so
	// stamping it never changes what the next publish treats as a hooks change.
	persistedHooksConfigJSON, err := naming.WithPublishedMarketplaceName(targetHooksConfigJSON, cfg.MarketplaceName)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "record published marketplace name").LogError(ctx, s.logger)
	}

	// Shared files (marketplace manifests + README) reference both components but
	// embed no per-publish secret or version, so they're always regenerated from
	// a config with non-empty key sentinels: only key presence matters here (it
	// selects the codex auth policy and lists the observability entry), and a
	// published repo always has both keys. Using sentinels keeps these files
	// byte-identical to what MCPFingerprint hashed.
	sharedCfg := cfg
	sharedCfg.APIKey = fingerprintAPIKeySentinel
	sharedCfg.HooksAPIKey = ""
	if observabilityEnabled {
		sharedCfg.HooksAPIKey = fingerprintHooksKeySentinel
	}
	// Point the observability entries at a carried subtree's directories, as
	// the fingerprint did, so they stay resolvable.
	if carriedHooks {
		sharedCfg.HooksOrgName = carryHooksOrgName
	}
	sharedEntries := sharedPublishEntries(plan.Active, plan.Held, sharedCfg)
	if carriedMCP {
		sharedEntries = carriedSharedPublishEntries(ctx, s.logger, input.ProjectID, plan.Active, plan.Held, files, sharedCfg)
	}
	sharedFiles, err := generateSharedFilesFromEntries(sharedEntries, sharedCfg)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "generate shared files").LogError(ctx, s.logger)
	}
	// Persist the fingerprint of what is actually pushed. During indeterminate
	// admission this may intentionally be the B1-compatible manifests without
	// Cursor/Codex listings; unrelated customer plugin changes must still advance
	// the shared fingerprint truthfully.
	mcpFingerprints[mcpSharedFingerprintKey] = hashFiles(mcpGeneratorVersion, sharedFiles)
	maps.Copy(files, sharedFiles)

	_, err = client.PushFiles(
		ctx,
		s.github.InstallationID,
		repoOwner,
		repoName,
		"main",
		input.CommitMessage,
		files,
	)
	if err != nil {
		return nil, oops.E(oops.CodeGatewayError, err, "push plugin files to GitHub").LogError(ctx, s.logger)
	}

	for _, username := range input.GitHubUsernames {
		if err := client.AddCollaborator(ctx, s.github.InstallationID, repoOwner, repoName, username, marketplaceCollaboratorPermission); err != nil {
			s.logger.WarnContext(ctx, "failed to add collaborator (non-fatal)",
				attr.SlogOrganizationID(input.OrganizationID),
				attr.SlogGitHubUsername(username),
				attr.SlogError(err),
			)
		}
	}

	// Bust the short-lived HasDirectCollaborator cache so the next
	// GetPublishStatus read reflects a just-added collaborator immediately
	// instead of the stale cached value for up to hasCollaboratorsCacheTTL.
	if len(input.GitHubUsernames) > 0 && s.cache != nil {
		if err := s.cache.Delete(ctx, collaboratorCacheKey(repoOwner, repoName)); err != nil {
			s.logger.WarnContext(ctx, "invalidate collaborator cache", attr.SlogError(err))
		}
	}

	pluginSlugs := plan.Slugs()

	// Persist the fingerprints of what the repo now actually holds. When the MCP
	// component was carried verbatim, that is still the previously published set
	// -- recording the live one would mark a pending MCP change as published and
	// let the next publish skip it.
	persistedMCPFingerprints := mcpFingerprints
	if carriedMCP {
		persistedMCPFingerprints = publishedMCPFingerprints
	}
	mcpFingerprintsJSON, err := json.Marshal(persistedMCPFingerprints)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "marshal mcp fingerprints").LogError(ctx, s.logger)
	}

	// Persist the API keys, audit logs, and github connection atomically only
	// after the GitHub publish has succeeded. This prevents leaking valid
	// credentials when GitHub fails. If this transaction itself fails, the
	// published repo contains key strings with no DB records — re-publish
	// overwrites them with fresh valid keys.
	// The MCP files a fresh consumer key is baked into are the active plugins'.
	activeSlugs := make([]string, 0, len(plan.Active))
	for _, info := range plan.Active {
		activeSlugs = append(activeSlugs, info.Slug)
	}
	if err := s.persistPluginAPIKeys(ctx, firstPublishConn, input, candidates, activeSlugs, projectName, repoOwner, repoName, pluginSlugs, mcpFingerprintsJSON, targetHooksVersion, persistedHooksConfigJSON); err != nil {
		if errors.Is(err, ErrGitHubRepoConflict) {
			return nil, oops.E(oops.CodeConflict, err, "persist plugin api keys").LogWarn(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "persist plugin api keys").LogError(ctx, s.logger)
	}

	// Bust the live-version cache so the dashboard's current-version readout
	// reflects this publish immediately instead of after the TTL.
	if s.cache != nil {
		if err := s.cache.Delete(ctx, liveVersionCacheKey(repoOwner, repoName)); err != nil {
			s.logger.WarnContext(ctx, "invalidate live version cache", attr.SlogError(err))
		}
	}

	// Report publication from the candidate that actually reached the repo and
	// persistPluginAPIKeys, not from the rotation flag: if some future path
	// regenerates hooks with a key of its own, the caller must still learn that
	// ITS candidate was never written and persist it.
	rotatedKeyPublished := input.HooksKeyCandidate != nil && hooksCandidate == input.HooksKeyCandidate

	return &publishOutcome{RepoURL: repoURL, Skipped: false, HooksConfigDeferred: hooksConfigDeferred, HooksKeyPublished: rotatedKeyPublished}, nil
}

// hooksCarryPrefixes resolves the org name a published hooks subtree was
// generated under — the published hooks config's org name, since the org may
// have been renamed since publish, falling back to the current org name when
// the stored config predates the snapshot — and every directory prefix
// (required and optional) carryHooksSubtree reads under it.
func hooksCarryPrefixes(publishedConfig []byte, currentOrgName string) (string, []string) {
	orgName := conv.Default(naming.PublishedHooksOrgName(publishedConfig), currentOrgName)
	if hooksLayout(publishedConfig) == flatHooksLayout {
		return orgName, []string{naming.ObservabilitySlug(orgName) + "/", naming.ObservabilitySlug(orgName) + "-cursor/"}
	}
	return orgName, allHooksSubtreePrefixes(orgName)
}

// carryHooksSubtree copies the published hooks (observability) subtree
// verbatim into dst by directory prefix (see hooksSubtreePrefixes), with the
// org name resolved by hooksCarryPrefixes. Returns the org name the carried
// directories derive from (for GenerateConfig.HooksOrgName) and whether the
// carry succeeded; false means a platform's subtree is missing and the caller
// must regenerate.
func carryHooksSubtree(dst, existing map[string][]byte, publishedConfig []byte, currentOrgName string) (string, bool) {
	if len(existing) == 0 {
		return "", false
	}
	orgName, _ := hooksCarryPrefixes(publishedConfig, currentOrgName)
	if hooksLayout(publishedConfig) == flatHooksLayout {
		if !completeRecordedFlatHooksArtifacts(existing, publishedConfig, orgName) {
			return "", false
		}
		for p, content := range existing {
			if strings.HasPrefix(p, naming.ObservabilitySlug(orgName)+"/") || strings.HasPrefix(p, naming.ObservabilitySlug(orgName)+"-cursor/") {
				dst[p] = content
			}
		}
		return orgName, true
	}
	if hooksLayout(publishedConfig) == preBootstrapHooksLayout {
		var identity struct {
			OrgID string `json:"org_id"`
		}
		if json.Unmarshal(publishedConfig, &identity) != nil || !completePreBootstrapHooksArtifacts(existing, orgName, identity.OrgID) {
			return "", false
		}
		for _, prefix := range []string{naming.ObservabilitySlug(orgName) + "/", cursorPluginRoot + "/" + naming.ObservabilitySlug(orgName) + "-cursor/", naming.ObservabilitySlug(orgName) + "-codex/"} {
			found := false
			for p, content := range existing {
				if strings.HasPrefix(p, prefix) {
					dst[p] = content
					found = true
				}
			}
			if !found {
				return "", false
			}
		}
		return orgName, true
	}
	if hooksLayout(publishedConfig) == "bootstrap" && !completeRecordedBootstrapHooksArtifacts(existing, publishedConfig, orgName) {
		return "", false
	}
	staged := make(map[string][]byte)
	for _, prefix := range hooksSubtreePrefixes(orgName) {
		found := false
		for p, content := range existing {
			if strings.HasPrefix(p, prefix) {
				staged[p] = content
				found = true
			}
		}
		if !found {
			return "", false
		}
	}
	// Platforms added after first publish are carried when present but never
	// fail the carry: absence is the published version's legitimate state.
	for _, prefix := range hooksOptionalSubtreePrefixes(orgName) {
		for p, content := range existing {
			if strings.HasPrefix(p, prefix) {
				staged[p] = content
			}
		}
	}
	maps.Copy(dst, staged)
	return orgName, true
}

// validMarketplaceName matches identifiers Claude Code, Cursor, and Codex
// accept as the marketplace name in marketplace.json — lowercase alphanumerics
// and hyphens, 1–64 chars, can't start or end with a hyphen.
var validMarketplaceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)

func (s *Service) GetMarketplaceSettings(ctx context.Context, payload *gen.GetMarketplaceSettingsPayload) (*gen.MarketplaceSettingsResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	var override string
	settings, err := s.repo.GetMarketplaceSettings(ctx, *ac.ProjectID)
	switch {
	case err == nil:
		override = conv.FromPGTextOrEmpty[string](settings.MarketplaceName)
	case errors.Is(err, pgx.ErrNoRows):
		// Missing and NULL settings both use the publication-derived default.
	default:
		return nil, oops.E(oops.CodeUnexpected, err, "get marketplace settings").LogError(ctx, s.logger)
	}
	if !settings.ObservabilityEnabled.Valid || settings.ObservabilityEnabled.Bool {
		connection, connErr := s.repo.GetGitHubConnection(ctx, *ac.ProjectID)
		if connErr != nil && !errors.Is(connErr, pgx.ErrNoRows) {
			return nil, fmt.Errorf("read legacy hooks connection: %w", connErr)
		}
		if connErr == nil {
			if _, err := s.reconcileLegacyHooksPassive(ctx, *ac.ProjectID, ac.ActiveOrganizationID, connection); err != nil {
				s.logger.WarnContext(ctx, "legacy hooks verification unresolved during settings read", attr.SlogProjectID(ac.ProjectID.String()), attr.SlogError(err))
			}
		}
	}
	observabilityEnabled, err := ResolveObservabilityEnabled(ctx, s.repo, *ac.ProjectID, settings.ObservabilityEnabled)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get marketplace settings").LogError(ctx, s.logger)
	}

	defaultName, effective, err := s.resolveMarketplaceNames(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug, *ac.ProjectID, override)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve marketplace name").LogError(ctx, s.logger)
	}

	return &gen.MarketplaceSettingsResult{
		MarketplaceName:      conv.PtrEmpty(override),
		DefaultName:          defaultName,
		EffectiveName:        effective,
		ObservabilityEnabled: observabilityEnabled,
	}, nil
}

func (s *Service) UpdateMarketplaceSettings(ctx context.Context, payload *gen.UpdateMarketplaceSettingsPayload) (*gen.UpdateMarketplaceSettingsResult, error) {
	ac, err := s.authContext(ctx)
	if err != nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(ac.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}
	// A settings change republishes the marketplace with fresh plugin keys, so
	// the refusal runs before the settings are saved.
	if err := authz.RefuseImpersonatedSession(ctx, "plugin publishing"); err != nil {
		return nil, err
	}

	// Empty / whitespace-only input clears the override. A non-empty value must
	// be a valid marketplace slug for all three platforms. Each field is written
	// only when the payload carried it, so an observability-only update leaves
	// the name override alone (and vice versa) without a read-modify-write.
	var marketplaceName pgtype.Text
	if payload.MarketplaceName != nil {
		name := strings.TrimSpace(*payload.MarketplaceName)
		if name != "" && !validMarketplaceName.MatchString(name) {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid marketplace name: must be 1-64 chars of lowercase letters, digits, or hyphens, and may not start or end with a hyphen")
		}
		marketplaceName = conv.ToPGTextEmpty(name)
	}

	project, err := projectsrepo.New(s.db).GetProjectByID(ctx, *ac.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get project").LogError(ctx, s.logger)
	}

	// A name-only save may forget the frozen name inside the transaction below.
	// Verify ambiguous publication state first, outside the transaction, so that
	// dropping the name cannot erase the guard protecting still-working hooks.
	// An explicit opt-out never needs inheritance proof and must remain usable.
	if payload.MarketplaceName != nil && (payload.ObservabilityEnabled == nil || *payload.ObservabilityEnabled) {
		connection, connErr := s.repo.GetGitHubConnection(ctx, *ac.ProjectID)
		if connErr != nil && !errors.Is(connErr, pgx.ErrNoRows) {
			return nil, fmt.Errorf("read legacy publication before marketplace rename: %w", connErr)
		}
		if connErr == nil {
			if _, err := s.reconcileLegacyHooks(ctx, *ac.ProjectID, ac.ActiveOrganizationID, connection, legacyHooksCheck{rename: true, orgSlug: ac.OrganizationSlug, flatProof: nil}); err != nil {
				return nil, err
			}
		}
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	txRepo := repo.New(tx)

	// Read the pre-update state under a row lock so the audit entry's before
	// snapshot describes the row this update actually replaces, even when two
	// admins save settings at the same time.
	current, err := txRepo.LockMarketplaceSettings(ctx, *ac.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock marketplace settings").LogError(ctx, s.logger)
	}
	beforeEnabled, err := ResolveObservabilityEnabled(ctx, txRepo, *ac.ProjectID, current.ObservabilityEnabled)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve current observability setting").LogError(ctx, s.logger)
	}
	before := marketplaceSettingsSnapshot(current, beforeEnabled)

	settings, err := txRepo.UpsertMarketplaceSettings(ctx, repo.UpsertMarketplaceSettingsParams{
		ProjectID:               *ac.ProjectID,
		SetMarketplaceName:      payload.MarketplaceName != nil,
		MarketplaceName:         marketplaceName,
		SetObservabilityEnabled: payload.ObservabilityEnabled != nil,
		ObservabilityEnabled:    conv.PtrToPGBool(payload.ObservabilityEnabled),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "upsert marketplace settings").LogError(ctx, s.logger)
	}

	// Clearing an override is an explicit rename back to the project's default
	// name, the one the dashboard showed before the save. If the override
	// already published, the recorded published name is that override rather
	// than a default, so drop it and let the project return to its computed
	// name. If it never published, the recorded name is still live in the repo
	// and stays frozen. Done here, in the settings transaction, so the outcome
	// does not hang on the republish below succeeding.
	clearedOverride := conv.FromPGTextOrEmpty[string](current.MarketplaceName)
	if clearedOverride != "" && conv.FromPGTextOrEmpty[string](settings.MarketplaceName) == "" {
		if err := txRepo.ForgetPublishedMarketplaceName(ctx, repo.ForgetPublishedMarketplaceNameParams{
			ProjectID:       *ac.ProjectID,
			ClearedOverride: clearedOverride,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "forget published marketplace name").LogError(ctx, s.logger)
		}
	}

	// A re-save that lands on the values already stored is not a change: an
	// audit entry whose snapshots match would read as one.
	observabilityEnabled, err := ResolveObservabilityEnabled(ctx, txRepo, *ac.ProjectID, settings.ObservabilityEnabled)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve updated observability setting").LogError(ctx, s.logger)
	}
	after := marketplaceSettingsSnapshot(settings, observabilityEnabled)
	settingsChanged := !marketplaceSettingsEqual(before, after)
	if settingsChanged {
		if err := s.audit.LogPluginMarketplaceSettingsUpdate(ctx, tx, audit.LogPluginMarketplaceSettingsUpdateEvent{
			OrganizationID:   ac.ActiveOrganizationID,
			ProjectID:        *ac.ProjectID,
			ProjectName:      project.Name,
			ProjectSlug:      project.Slug,
			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
			ActorDisplayName: ac.Email,
			ActorSlug:        nil,
			SnapshotBefore:   &before,
			SnapshotAfter:    &after,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "audit log marketplace settings update").LogError(ctx, s.logger)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, s.logger)
	}

	override := conv.FromPGTextOrEmpty[string](settings.MarketplaceName)

	// Republish only when GitHub is configured AND a connection already exists
	// for this project. A first-time publish goes through PublishPlugins so the
	// caller can supply collaborator usernames.
	republished := false
	hooksUpdateDeferred := false
	if s.github != nil && ac.ProjectSlug != nil {
		_, connErr := s.repo.GetGitHubConnection(ctx, *ac.ProjectID)
		switch {
		case connErr == nil:
			outcome, err := s.publishProject(ctx, publishProjectInput{
				ProjectID:        *ac.ProjectID,
				ProjectName:      "",
				ProjectSlug:      *ac.ProjectSlug,
				OrganizationID:   ac.ActiveOrganizationID,
				OrganizationSlug: ac.OrganizationSlug,
				Actor: publishActor{
					Principal:       urn.NewPrincipal(urn.PrincipalTypeUser, ac.UserID),
					DisplayName:     ac.Email,
					Slug:            nil,
					CreatedByUserID: ac.UserID,
				},
				GitHubUsernames: nil,
				CommitMessage:   "Update marketplace settings",
				// A human changed a setting: always republish so the new value
				// propagates to installed copies (MCP + marketplace.json). The
				// hooks component is gated by the rollout inside publishProject:
				// if the org isn't cleared, the new name still reaches MCP and the
				// marketplace manifests while the Codex hooks are carried and catch
				// up once eligible; the outcome reports that so we can tell the user.
				// A re-save that changed nothing falls back to the freshness check,
				// which still republishes real drift (an org rename changes the
				// manifests' owner name without touching these settings) but
				// spares the marketplace a commit for a no-op save.
				SkipIfUnchanged: !settingsChanged,
				// A settings change is not a sync: plugins whose auto sync is
				// off keep what was last published.
				IncludePausedPlugins: false,
				RotateHooksKey:       false,
				HooksKeyCandidate:    nil,
			})
			if err != nil {
				return nil, err
			}
			republished = !outcome.Skipped
			hooksUpdateDeferred = outcome.HooksConfigDeferred
		case errors.Is(connErr, pgx.ErrNoRows):
			// No published marketplace yet — settings saved, no republish.
		default:
			return nil, oops.E(oops.CodeUnexpected, connErr, "get github connection").LogError(ctx, s.logger)
		}
	}

	defaultName, effective, err := s.resolveMarketplaceNames(ctx, ac.ActiveOrganizationID, ac.OrganizationSlug, *ac.ProjectID, override)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve marketplace name").LogError(ctx, s.logger)
	}

	return &gen.UpdateMarketplaceSettingsResult{
		Settings: &gen.MarketplaceSettingsResult{
			MarketplaceName:      conv.PtrEmpty(override),
			DefaultName:          defaultName,
			EffectiveName:        effective,
			ObservabilityEnabled: observabilityEnabled,
		},
		Republished:         republished,
		HooksUpdateDeferred: &hooksUpdateDeferred,
	}, nil
}

// marketplaceSettingsSnapshot renders a settings row for an audit entry,
// resolving the unset columns to the defaults the rest of the service applies.
func marketplaceSettingsSnapshot(row repo.ProjectMarketplaceSetting, observabilityEnabled bool) audit.MarketplaceSettingsSnapshot {
	return audit.MarketplaceSettingsSnapshot{
		MarketplaceName:      conv.PtrEmpty(conv.FromPGTextOrEmpty[string](row.MarketplaceName)),
		ObservabilityEnabled: observabilityEnabled,
	}
}

// marketplaceSettingsEqual compares two snapshots by value; the name override
// is a pointer, so the struct can't be compared directly.
func marketplaceSettingsEqual(a, b audit.MarketplaceSettingsSnapshot) bool {
	return conv.PtrValOr(a.MarketplaceName, "") == conv.PtrValOr(b.MarketplaceName, "") &&
		a.ObservabilityEnabled == b.ObservabilityEnabled
}

// observabilityDisabledMessage refuses an observability plugin download or
// credential rotation for a project that turned the plugin off. The dashboard
// shows it as is, so it says how to turn the plugin back on.
const observabilityDisabledMessage = "Observability is turned off for this project. Turn on the observability plugin on the Plugins page, then try again."

// projectObservabilityEnabled reports whether the project ships observability.
// Both missing settings and NULL observability values require opt-in unless
// hooks were previously published. Explicit settings always win.
func (s *Service) projectObservabilityEnabled(ctx context.Context, projectID uuid.UUID) (bool, error) {
	settings, err := s.repo.GetMarketplaceSettings(ctx, projectID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("get marketplace settings: %w", err)
	}
	return ResolveObservabilityEnabled(ctx, s.repo, projectID, settings.ObservabilityEnabled)
}

// ResolveObservabilityEnabled also accepts a transaction-bound repository so
// settings updates and their audit snapshots resolve the same effective value.
func ResolveObservabilityEnabled(ctx context.Context, queries *repo.Queries, projectID uuid.UUID, setting pgtype.Bool) (bool, error) {
	if setting.Valid {
		return setting.Bool, nil
	}
	connection, err := queries.GetGitHubConnection(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get published observability setting: %w", err)
	}
	return EffectiveObservabilityEnabled(setting, connection), nil
}

// EffectiveObservabilityEnabled resolves desired intent, not download readiness.
// Explicit choice and inherited intent win; verified absence opts fresh MCP-only
// publications out, while unmarked published records retain the legacy default.
func EffectiveObservabilityEnabled(setting pgtype.Bool, connection repo.PluginGithubConnection) bool {
	if setting.Valid {
		return setting.Bool
	}
	var intent struct {
		Desired *bool `json:"observability_desired"`
		Absent  bool  `json:"hooks_verified_absent"`
	}
	if json.Unmarshal(connection.PublishedHooksConfig, &intent) == nil && intent.Desired != nil {
		return *intent.Desired
	}
	if intent.Absent {
		return false
	}
	// Unmarked published records retain the historical default, including
	// split metadata that cannot distinguish a legacy carry from removal.
	// Fresh MCP-only publication records verified absence atomically.
	return conv.FromPGTextOrEmpty[string](connection.PublishedHooksVersion) != "" ||
		conv.FromPGTextOrEmpty[string](connection.PublishedFingerprint) != "" || marketplacetokens.FromConnection(connection).Has()
}

// resolveMarketplaceNames returns a project's default marketplace name (the
// one it publishes under without an override, and so returns to when its
// override is cleared) and its effective name. Both come from the shared
// naming resolver over the same inputs generateConfig uses, so the dashboard
// shows exactly the name the publish path writes and the device agent emits.
// The org name comes from organization_metadata, falling back to the auth
// context slug. The project slug and default-ness are read from the project
// row (not the auth context, which some flows like project-scoped API keys
// leave unset) so a non-default project gets its project-scoped name.
func (s *Service) resolveMarketplaceNames(ctx context.Context, orgID, orgSlug string, projectID uuid.UUID, override string) (defaultName, effectiveName string, err error) {
	publishedHooksConfig, err := s.publishedHooksConfig(ctx, projectID)
	if err != nil {
		return "", "", err
	}
	orgName := s.resolveOrganizationName(ctx, orgID, orgSlug)

	pctx, err := s.repo.GetProjectMarketplaceNameContext(ctx, projectID)
	if err != nil {
		// Without the project row we can't safely scope the computed name; the
		// bare org-derived name is the least-surprising fallback for display.
		s.logger.WarnContext(ctx, "failed to resolve project marketplace context, falling back to org default name",
			attr.SlogProjectID(projectID.String()),
			attr.SlogError(err),
		)
		pctx = repo.GetProjectMarketplaceNameContextRow{ProjectSlug: "", IsDefaultProject: true}
	}

	defaultName = naming.DefaultMarketplaceName(override, publishedHooksConfig, orgName, pctx.ProjectSlug, pctx.IsDefaultProject)
	effectiveName = naming.ResolveMarketplaceName(override, publishedHooksConfig, orgName, pctx.ProjectSlug, pctx.IsDefaultProject)
	return defaultName, effectiveName, nil
}

// publishedHooksConfig returns the project's stored published hooks config
// snapshot, which records the marketplace name the project last published
// under. Nil when the project has never published.
func (s *Service) publishedHooksConfig(ctx context.Context, projectID uuid.UUID) ([]byte, error) {
	conn, err := s.repo.GetGitHubConnection(ctx, projectID)
	switch {
	case err == nil:
		return conn.PublishedHooksConfig, nil
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	default:
		return nil, fmt.Errorf("get github connection: %w", err)
	}
}

// resolveOrganizationName returns the org's display name, falling back to the
// auth-context slug when the org row is missing or unreadable. The name feeds
// the org-derived marketplace and observability-plugin slug formulas.
func (s *Service) resolveOrganizationName(ctx context.Context, orgID, orgSlug string) string {
	orgName := orgSlug
	switch fetched, err := s.repo.GetOrganizationName(ctx, orgID); {
	case err == nil:
		orgName = fetched
	case errors.Is(err, pgx.ErrNoRows):
		// Use the slug from auth context.
	default:
		s.logger.WarnContext(ctx, "failed to fetch organization name, falling back to slug",
			attr.SlogOrganizationID(orgID),
			attr.SlogError(err),
		)
	}
	return orgName
}

// pluginMCPKeyPolicy is the policy a plugin's consumer key is minted with, so
// the key reaches what it is published for without waiting for a default auth
// permission run: mcp:connect on each server the plugins named by slugs
// present the key to, and mcp:auth on the project's shared auth clients. The
// servers are the ones a publish distributes, read as it reads them, less
// those the generated config never sends the key to: public, OAuth and
// unproxied servers, and gateways, which sign in through OAuth. A key
// represents no user, so it never holds personal or identity chaining clients.
func pluginMCPKeyPolicy(ctx context.Context, dbtx repo.DBTX, projectID uuid.UUID, slugs []string) ([]*authz.RoleGrant, error) {
	project := projectID.String()
	shared := &authz.RoleGrant{Scope: string(authz.ScopeMCPAuth), Selectors: []authz.Selector{
		authz.AuthClientTypeSelector(authz.AuthClientTypeServiceAccount, project),
		authz.AuthClientTypeSelector(authz.AuthClientTypeStaticCredential, project),
		authz.AuthClientTypeSelector(authz.AuthClientTypePassThrough, project),
	}}
	policy := []*authz.RoleGrant{shared}

	rows, err := repo.New(dbtx).ListPluginsWithMcpServersForProject(ctx, repo.ListPluginsWithMcpServersForProjectParams{ProjectID: projectID, PluginIds: nil})
	if err != nil {
		return nil, fmt.Errorf("list plugin servers: %w", err)
	}
	// mcp:connect is checked on the server's id on every path a plugin's
	// address reaches: a toolset served at its own address is the wrapper
	// whose id is the toolset's.
	var resources []string
	for _, row := range rows {
		if !slices.Contains(slugs, row.PluginSlug) || row.McpServerIsPublic || row.McpServerIsOauth || row.UnproxiedUrl.Valid || !row.McpServerID.Valid {
			continue
		}
		resources = append(resources, row.McpServerID.UUID.String())
	}
	slices.Sort(resources)
	resources = slices.Compact(resources)
	if len(resources) > 0 {
		connect := &authz.RoleGrant{Scope: string(authz.ScopeMCPConnect), Selectors: make([]authz.Selector, 0, len(resources))}
		for _, id := range resources {
			selector := authz.NewSelector(authz.ScopeMCPConnect, id)
			selector[authz.SelectorKeyProjectID] = project
			connect.Selectors = append(connect.Selectors, selector)
		}
		policy = append(policy, connect)
	}
	for _, grant := range policy {
		for _, selector := range grant.Selectors {
			if err := authz.ValidateAPIKeyPolicyGrant(authz.Scope(grant.Scope), selector); err != nil {
				return nil, fmt.Errorf("validate plugin key policy: %w", err)
			}
		}
	}
	return policy, nil
}

// pluginAPIKeyCandidate is the in-memory shape of a generated plugin API key
// that has not yet been persisted to the database. It is built before GitHub
// publishing so the key can be embedded in the published files, and only
// persisted if the GitHub side succeeds.
type pluginAPIKeyCandidate struct {
	fullKey   string
	keyHash   string
	keyPrefix string
	keyName   string
	scope     auth.APIKeyScope
}

// pluginKeyMintingAction names plugin API key minting in the refusal a
// support or impersonated session receives.
const pluginKeyMintingAction = "plugin credential issuance"

// buildPluginAPIKeyCandidate generates an API key in memory without writing
// to the database. The caller must subsequently call persistPluginAPIKeys to
// commit the key. `purpose` is embedded in the key name so admins can tell
// distinct keys apart in the dashboard (e.g., "mcp" vs "hooks").
//
// It refuses a support or impersonated session: a plugin key outlives the
// session that minted it. Handlers that mint keys refuse such a session before
// doing any work, so this check is the backstop for every minting path.
func (s *Service) buildPluginAPIKeyCandidate(ctx context.Context, scope auth.APIKeyScope, purpose string) (pluginAPIKeyCandidate, error) {
	if err := authz.RefuseImpersonatedSession(ctx, pluginKeyMintingAction); err != nil {
		return pluginAPIKeyCandidate{}, err
	}

	fullKey, keyHash, displayPrefix, err := auth.GenerateAPIKeyMaterial(s.keyPrefix)
	if err != nil {
		return pluginAPIKeyCandidate{}, fmt.Errorf("generate api key: %w", err)
	}
	// The name embeds the first six random characters as the minting marker
	// that auth.IsOrgWidePluginHooksAPIKey checks.
	tokenMarker := fullKey[len(s.keyPrefix) : len(s.keyPrefix)+6]

	return pluginAPIKeyCandidate{
		fullKey:   fullKey,
		keyHash:   keyHash,
		keyPrefix: displayPrefix,
		keyName:   fmt.Sprintf("%s%s-%s-%s", auth.PluginAPIKeyNamePrefix, purpose, time.Now().UTC().Format("20060102-150405"), tokenMarker),
		scope:     scope,
	}, nil
}

// ErrGitHubRepoConflict indicates that this project cannot prove exclusive
// ownership of the target repository. Retrying must not adopt it by name.
var ErrGitHubRepoConflict = ghclient.ErrRepositoryConflict

// upsertGitHubConnection wraps UpsertGitHubConnection with a SAVEPOINT so a
// plugin_github_connections_installation_repo_key conflict can self-heal in
// band instead of always surfacing to the caller. repoName is derived from
// org/project slugs (see publishProject), and projects_organization_id_slug_key
// is a partial unique index scoped to non-deleted projects — so a
// soft-deleted project's slug can be reused, but its plugin_github_connections
// row is never cleaned up (soft deletes don't cascade). When that's the
// blocking row, it's safe to reclaim: delete the stale connection and retry
// once. A conflict against a still-active project's connection can't be
// resolved here (its slug is legitimately still in use) and surfaces as
// ErrGitHubRepoConflict — this should be rare to impossible given active
// slugs are unique, but is not provably unreachable (e.g. two installations
// mapping to the same org externally), so it's handled rather than assumed
// away.
//
// Takes the raw transaction for the same reason as EnsureDefaultPlugin: a
// Postgres transaction aborts after any failed statement, so recovering from
// the expected unique-violation to run the reclaim + retry needs a savepoint.
func (s *Service) upsertGitHubConnection(ctx context.Context, tx pgx.Tx, params repo.UpsertGitHubConnectionParams) (repo.PluginGithubConnection, error) {
	q := repo.New(tx)

	const savepoint = "upsert_github_connection"
	if _, err := tx.Exec(ctx, "SAVEPOINT "+savepoint); err != nil {
		return repo.PluginGithubConnection{}, fmt.Errorf("begin savepoint: %w", err)
	}

	conn, err := q.UpsertGitHubConnection(ctx, params)
	if err == nil {
		if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT "+savepoint); err != nil {
			return repo.PluginGithubConnection{}, fmt.Errorf("release savepoint: %w", err)
		}
		return conn, nil
	}

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.UniqueViolation || pgErr.ConstraintName != "plugin_github_connections_installation_repo_key" {
		return repo.PluginGithubConnection{}, fmt.Errorf("upsert github connection: %w", err)
	}

	if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+savepoint); err != nil {
		return repo.PluginGithubConnection{}, fmt.Errorf("rollback savepoint after repo conflict: %w", err)
	}

	owner, err := q.GetGitHubConnectionOwner(ctx, repo.GetGitHubConnectionOwnerParams{
		InstallationID: params.InstallationID,
		RepoOwner:      params.RepoOwner,
		RepoName:       params.RepoName,
	})
	if err != nil {
		return repo.PluginGithubConnection{}, fmt.Errorf("%w: %s/%s (owner lookup failed: %w)", ErrGitHubRepoConflict, params.RepoOwner, params.RepoName, err)
	}
	if !owner.ProjectDeleted {
		return repo.PluginGithubConnection{}, fmt.Errorf("%w: %s/%s", ErrGitHubRepoConflict, params.RepoOwner, params.RepoName)
	}

	if err := q.DeleteGitHubConnection(ctx, owner.ProjectID); err != nil {
		return repo.PluginGithubConnection{}, fmt.Errorf("reclaim stale github connection: %w", err)
	}

	conn, err = q.UpsertGitHubConnection(ctx, params)
	if err != nil {
		return repo.PluginGithubConnection{}, fmt.Errorf("upsert github connection after reclaiming stale connection: %w", err)
	}
	return conn, nil
}

// persistPluginAPIKeys atomically writes one or more API keys, their audit
// log entries, the plugin publish audit log entry, and the GitHub
// connection record in a single transaction. All-or-nothing: if any
// candidate fails to insert, none are persisted. A consumer key is written
// with its own policy, pluginMCPKeyPolicy over the plugins in mcpKeySlugs.
func (s *Service) persistPluginAPIKeys(
	ctx context.Context,
	firstPublishConn *pgxpool.Conn,
	input publishProjectInput,
	candidates []pluginAPIKeyCandidate,
	mcpKeySlugs []string,
	projectName string,
	repoOwner, repoName string,
	pluginSlugs []string,
	mcpFingerprintsJSON []byte,
	hooksVersion string,
	hooksConfigJSON []byte,
) error {
	projectID := uuid.NullUUID{UUID: input.ProjectID, Valid: true}

	begin := s.db.Begin
	if firstPublishConn != nil {
		begin = firstPublishConn.Begin
	}
	tx, err := begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	if err := repo.New(tx).LockPluginRepositoryBinding(ctx, input.ProjectID); err != nil {
		return fmt.Errorf("lock plugin repository binding: %w", err)
	}
	if err := requirePluginAPIKeyCreator(ctx, tx, input.OrganizationID, input.Actor.CreatedByUserID); err != nil {
		return fmt.Errorf("refusing to mint plugin api key: %w", err)
	}

	keysQ := keysrepo.New(tx)
	for _, candidate := range candidates {
		scopes := []string{candidate.scope.String()}
		createdKey, err := keysQ.CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
			OrganizationID:  input.OrganizationID,
			Name:            candidate.keyName,
			KeyHash:         candidate.keyHash,
			KeyPrefix:       candidate.keyPrefix,
			Scopes:          scopes,
			CreatedByUserID: input.Actor.CreatedByUserID,
			ProjectID:       projectID,
		})
		if err != nil {
			return fmt.Errorf("create api key %s: %w", candidate.keyName, err)
		}

		var policy []*authz.RoleGrant
		if candidate.scope == auth.APIKeyScopeConsumer {
			policy, err = pluginMCPKeyPolicy(ctx, tx, input.ProjectID, mcpKeySlugs)
			if err != nil {
				return fmt.Errorf("plan api key %s policy: %w", candidate.keyName, err)
			}
			if err := authz.PatchPrincipalGrants(ctx, tx, input.OrganizationID, urn.NewAPIKeyPrincipal(createdKey.ID), policy, nil); err != nil {
				return fmt.Errorf("grant api key %s policy: %w", candidate.keyName, err)
			}
		}
		policyAudit, err := keys.PolicyAuditPayload(policy)
		if err != nil {
			return fmt.Errorf("audit api key %s policy: %w", candidate.keyName, err)
		}

		if err := s.audit.LogKeyCreate(ctx, tx, audit.LogKeyCreateEvent{
			OrganizationID:   input.OrganizationID,
			ProjectID:        projectID,
			Actor:            input.Actor.Principal,
			ActorDisplayName: input.Actor.DisplayName,
			ActorSlug:        input.Actor.Slug,
			KeyURN:           urn.NewAPIKey(createdKey.ID),
			KeyName:          candidate.keyName,
			Scopes:           scopes,
			AgentCredential:  nil,
			PolicyGrants:     policyAudit,
		}); err != nil {
			return fmt.Errorf("audit log key creation %s: %w", candidate.keyName, err)
		}
	}

	conn, err := s.upsertGitHubConnection(ctx, tx, repo.UpsertGitHubConnectionParams{
		ProjectID:                input.ProjectID,
		OrganizationID:           conv.ToPGText(input.OrganizationID),
		InstallationID:           s.github.InstallationID,
		RepoOwner:                repoOwner,
		RepoName:                 repoName,
		PublishedMcpFingerprints: mcpFingerprintsJSON,
		PublishedHooksVersion:    conv.ToPGText(hooksVersion),
		PublishedHooksConfig:     hooksConfigJSON,
	})
	if err != nil {
		return err
	}

	// A first publish mints the connection's marketplace token. The upsert
	// holds the row's lock until commit, so a concurrent publish cannot mint a
	// second one, and a connection that already holds a token keeps it: token
	// rotation goes through a dedicated path.
	if err := s.marketplaceTokens.Ensure(ctx, tx, conn); err != nil {
		return fmt.Errorf("ensure marketplace token: %w", err)
	}

	if err := s.audit.LogPluginPublish(ctx, tx, audit.LogPluginPublishEvent{
		OrganizationID:   input.OrganizationID,
		ProjectID:        input.ProjectID,
		ProjectName:      projectName,
		ProjectSlug:      input.ProjectSlug,
		Actor:            input.Actor.Principal,
		ActorDisplayName: input.Actor.DisplayName,
		ActorSlug:        input.Actor.Slug,
		PluginSlugs:      pluginSlugs,
		RepoOwner:        repoOwner,
		RepoName:         repoName,
	}); err != nil {
		return fmt.Errorf("audit log plugin publish: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	return nil
}

// --- Internal helpers ---

// addressResolution says what resolvePluginInfos does with a server whose
// address cannot be resolved.
type addressResolution int

const (
	// requireAddresses fails the resolution, so a package never omits or
	// misaddresses a server.
	requireAddresses addressResolution = iota
	// reportUnresolvedAddresses leaves the server out of Servers and records
	// why on UnresolvedServers. Only for reads that display plugins.
	reportUnresolvedAddresses
)

// loadsSkillFiles reports whether a resolution loads skill supporting-file
// bodies. Only resolutions that build, fingerprint or publish packages
// require addresses, and only those need the bytes; display reads never put
// files in front of anyone.
func (a addressResolution) loadsSkillFiles() bool {
	return a == requireAddresses
}

// resolvePluginInfos also returns the base URL of the organization's server
// routes, which generateConfig takes so server_url matches the MCP addresses.
func (s *Service) resolvePluginInfos(ctx context.Context, addresses addressResolution, projectID uuid.UUID, pluginIDs ...uuid.UUID) ([]PluginInfo, string, error) {

	// Resolve external rollout state before taking the shared project lock.
	// Even an empty initial gateway set must be read under the lock so a
	// concurrent attachment cannot publish a package that omits it.
	project, err := projectsrepo.New(s.db).GetProjectWithOrganizationMetadata(ctx, projectID)
	if err != nil {
		return nil, "", oops.E(oops.CodeUnavailable, err, "resolve gateway distribution project").LogError(ctx, s.logger)
	}
	serverURL := s.organizationServerURL(project.DefaultHost)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, "", oops.E(oops.CodeUnexpected, err, "begin gateway distribution check").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	infos, err := s.resolvePluginInfosInTx(ctx, tx, addresses, project.ID, projectID, serverURL, pluginIDs...)
	if err != nil {
		return nil, "", err
	}
	return infos, serverURL, nil
}

// resolvePluginInfosInTx is resolvePluginInfos inside the caller's transaction,
// which it takes the project's admission lock in.
func (s *Service) resolvePluginInfosInTx(ctx context.Context, tx pgx.Tx, addresses addressResolution, organizationID string, projectID uuid.UUID, serverURL string, pluginIDs ...uuid.UUID) ([]PluginInfo, error) {
	if err := admission.LockProject(ctx, tx, projectID); err != nil {
		return nil, oops.E(oops.CodeUnavailable, err, "lock gateway distribution check").LogError(ctx, s.logger)
	}
	lockedRepo := s.repo.WithTx(tx)
	plugins, err := lockedRepo.ListActivePluginsForProject(ctx, repo.ListActivePluginsForProjectParams{ProjectID: projectID, PluginIds: pluginIDs})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list active plugins").LogError(ctx, s.logger)
	}
	mcpRows, err := lockedRepo.ListPluginsWithMcpServersForProject(ctx, repo.ListPluginsWithMcpServersForProjectParams{ProjectID: projectID, PluginIds: pluginIDs})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugins with mcp servers").LogError(ctx, s.logger)
	}
	gatewayRows, err := lockedRepo.ListPluginsWithGatewaysForProject(ctx, repo.ListPluginsWithGatewaysForProjectParams{ProjectID: projectID, PluginIds: pluginIDs})
	if err != nil {
		return nil, oops.E(oops.CodeUnavailable, err, "list live plugin gateways").LogError(ctx, s.logger)
	}
	if len(gatewayRows) > 0 && s.distributionAdmission == nil {
		return nil, mapDistributionAdmissionError(admission.ErrUnavailable)
	}
	for _, gateway := range gatewayRows {
		if err := s.distributionAdmission.CheckGatewayAttachment(ctx, tx, organizationID, projectID, gateway.PluginID, gateway.GatewayID); err != nil {
			return nil, mapDistributionAdmissionError(err)
		}
	}

	skillRows, err := lockedRepo.ListPluginSkillsForProject(ctx, repo.ListPluginSkillsForProjectParams{ProjectID: projectID, PluginIds: pluginIDs})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin skills").LogError(ctx, s.logger)
	}
	skillVersionIDs := make([]uuid.UUID, 0, len(skillRows))
	for _, sk := range skillRows {
		skillVersionIDs = append(skillVersionIDs, sk.SkillVersionID)
	}
	// Every package path fingerprints and publishes the whole skill
	// directory, so the files are loaded with their content like SKILL.md.
	// Display reads (compatibility checks, the live manifest lookup) need
	// skill names only, so they skip the file bodies rather than pull up to
	// 10 MiB per version while holding the project lock.
	skillFiles := make(map[uuid.UUID][]PluginSkillFile)
	if len(skillVersionIDs) > 0 && addresses.loadsSkillFiles() {
		skillFileRows, err := lockedRepo.ListPluginSkillFilesForProject(ctx, repo.ListPluginSkillFilesForProjectParams{ProjectID: projectID, SkillVersionIds: skillVersionIDs})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list plugin skill files").LogError(ctx, s.logger)
		}
		for _, file := range skillFileRows {
			skillFiles[file.SkillVersionID] = append(skillFiles[file.SkillVersionID], PluginSkillFile{Path: file.Path, Content: file.Content})
		}
	}
	envRows, err := lockedRepo.ListPluginEnvironmentConfigsForProject(ctx, repo.ListPluginEnvironmentConfigsForProjectParams{ProjectID: projectID, PluginIds: pluginIDs})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list plugin environment configs").LogError(ctx, s.logger)
	}
	compatibilityIssues, err := lockedRepo.ListAgentPluginCompatibilityIssuesForProject(ctx, repo.ListAgentPluginCompatibilityIssuesForProjectParams{ProjectID: projectID, PluginIds: pluginIDs})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list Agent Plugins compatibility issues").LogError(ctx, s.logger)
	}

	// serverBuild carries the row's sort_order so the merged server and
	// gateway entries can be re-sorted per plugin (the per-query SQL
	// ordering is lost once the result sets are combined).
	type serverBuild struct {
		info      PluginServerInfo
		sortOrder int32
	}
	type pluginBuild struct {
		info    PluginInfo
		servers []serverBuild
	}
	pluginMap := make(map[uuid.UUID]*pluginBuild, len(plugins))

	ensurePlugin := func(id uuid.UUID, name, slug string, description pgtype.Text) *pluginBuild {
		pb, ok := pluginMap[id]
		if !ok {
			pb = &pluginBuild{
				info: PluginInfo{
					Name:                 name,
					Slug:                 slug,
					Description:          conv.FromPGTextOrEmpty[string](description),
					Servers:              nil,
					Skills:               nil,
					AgentPluginsV1Issues: nil,
					UnresolvedServers:    nil,
				},
				servers: nil,
			}
			pluginMap[id] = pb
		}
		return pb
	}
	for _, plugin := range plugins {
		ensurePlugin(plugin.ID, plugin.Name, plugin.Slug, plugin.Description)
	}

	envConfigs := make(map[uuid.UUID][]ServerEnvConfig)
	invalidEnvConfig := make(map[uuid.UUID]bool)
	for _, env := range envRows {
		if !env.HeaderDisplayName.Valid {
			invalidEnvConfig[env.ToolsetID] = true
			continue
		}
		envConfigs[env.ToolsetID] = append(envConfigs[env.ToolsetID], ServerEnvConfig{VariableName: env.VariableName, DisplayName: env.HeaderDisplayName.String})
	}

	var unresolvedServerIDs []string
	// unresolved returns nil when a read reports the server instead of failing.
	unresolved := func(pb *pluginBuild, serverID uuid.UUID, serverName string, err error, unexpected string) error {
		issue, ok := addressIssue(err)
		if !ok {
			return oops.E(oops.CodeUnexpected, err, "%s", unexpected).LogError(ctx, s.logger)
		}
		if addresses == requireAddresses {
			return oops.E(oops.CodeFailedPrecondition, err, "Plugin packages can't include server %q in plugin %q: it %s.", serverName, pb.info.Name, issue.describe()).LogWarn(ctx, s.logger)
		}
		pb.info.UnresolvedServers = append(pb.info.UnresolvedServers, UnresolvedPluginServer{ID: serverID, Issue: issue})
		pb.info.AgentPluginsV1Issues = append(pb.info.AgentPluginsV1Issues, "server has no usable address")
		unresolvedServerIDs = append(unresolvedServerIDs, serverID.String())
		return nil
	}

	for _, m := range mcpRows {
		pb := ensurePlugin(m.PluginID, m.PluginName, m.PluginSlug, m.PluginDescription)

		mcpURL, isUnproxied, err := remoteServerURL(serverURL, m)
		if err != nil {
			if err := unresolved(pb, m.ServerID, m.ServerDisplayName, err, "resolve MCP plugin address"); err != nil {
				return nil, err
			}
			continue
		}

		var serverEnv []ServerEnvConfig
		if m.McpServerIsPublic && m.EnvToolsetID.Valid {
			serverEnv = append(serverEnv, envConfigs[m.EnvToolsetID.UUID]...)
			if invalidEnvConfig[m.EnvToolsetID.UUID] {
				pb.info.AgentPluginsV1Issues = append(pb.info.AgentPluginsV1Issues, "environment header is unresolved")
			}
		}
		mcpServerID := ""
		if m.McpServerID.Valid {
			mcpServerID = m.McpServerID.UUID.String()
		}
		serverInfo := PluginServerInfo{
			ID:          mcpServerID,
			Slug:        m.McpServerSlug.String,
			DisplayName: m.ServerDisplayName,
			Policy:      m.ServerPolicy,
			MCPURL:      mcpURL,
			IsPublic:    m.McpServerIsPublic,
			IsOAuth:     m.McpServerIsOauth,
			IsUnproxied: isUnproxied,
			EnvConfigs:  serverEnv,
		}
		if !serverInfo.IsUnproxied && !serverInfo.IsOAuth && serverInfo.IsPublic {
			for _, ec := range serverInfo.EnvConfigs {
				if _, err := PluginEnvVarName(serverInfo, ec.VariableName); err != nil {
					s.logger.WarnContext(ctx, "skipping plugin server environment variable outside identifier grammar",
						attr.SlogProjectID(projectID.String()),
						attr.SlogPluginSlug(pb.info.Slug),
						attr.SlogError(err),
					)
				}
			}
		}
		pb.servers = append(pb.servers, serverBuild{
			info:      serverInfo,
			sortOrder: m.ServerSortOrder,
		})
	}

	for _, gateway := range gatewayRows {
		if !gateway.GatewayIsOauth {
			return nil, oops.E(oops.CodeUnavailable, nil, "gateway plugin member has no OAuth issuer").LogError(ctx, s.logger)
		}
		pb := ensurePlugin(gateway.PluginID, gateway.PluginName, gateway.PluginSlug, gateway.PluginDescription)
		mcpBase := serverURL
		if cd := conv.FromPGText[string](gateway.EndpointCustomDomain); cd != nil {
			mcpBase = fmt.Sprintf("https://%s", *cd)
		}
		mcpURL, err := packageMCPURL(gateway.NetworkAccessMode, mcpBase, gateway.EndpointSlug, gateway.PrivateDnsName.String, gateway.PrivateEndpointSlug)
		if err != nil {
			if err := unresolved(pb, gateway.ServerID, gateway.ServerDisplayName, err, "resolve gateway plugin address"); err != nil {
				return nil, err
			}
			continue
		}
		if gateway.EndpointIsDomainRoot && gateway.EndpointCustomDomain.Valid && gateway.NetworkAccessMode.String != "private_only" {
			mcpURL = mcpBase
		}
		pb.servers = append(pb.servers, serverBuild{
			info: PluginServerInfo{
				ID:          gateway.GatewayID.String(),
				Slug:        gateway.EndpointSlug,
				DisplayName: gateway.ServerDisplayName,
				Policy:      gateway.ServerPolicy,
				MCPURL:      mcpURL,
				IsPublic:    gateway.GatewayIsPublic,
				IsOAuth:     gateway.GatewayIsOauth,
				IsUnproxied: false,
				EnvConfigs:  nil,
			},
			sortOrder: gateway.ServerSortOrder,
		})
	}

	if len(unresolvedServerIDs) > 0 {
		s.logger.WarnContext(ctx, "plugin servers have no usable address",
			attr.SlogProjectID(projectID.String()),
			attr.SlogPluginServerIDs(unresolvedServerIDs),
		)
	}

	// The query returns rows ordered by (plugin slug, skill name), so each
	// plugin's Skills slice is name-sorted without a second pass. ensurePlugin
	// (rather than a lookup) keeps a skills-only plugin publishing a package.
	for _, sk := range skillRows {
		pb := ensurePlugin(sk.PluginID, sk.PluginName, sk.PluginSlug, sk.PluginDescription)
		pb.info.Skills = append(pb.info.Skills, PluginSkillInfo{
			Name:    sk.SkillName,
			Content: sk.SkillContent,
			Files:   skillFiles[sk.SkillVersionID],
		})
	}
	for _, issue := range compatibilityIssues {
		if pb := pluginMap[issue.PluginID]; pb != nil {
			pb.info.AgentPluginsV1Issues = append(pb.info.AgentPluginsV1Issues, issue.Reason)
		}
	}

	pluginInfos := make([]PluginInfo, 0, len(pluginMap))
	for _, pb := range pluginMap {
		// Re-sort the merged server and gateway entries by sort_order (then
		// display name for a stable tiebreak) since combining the query result
		// sets discards their per-query ordering.
		sort.SliceStable(pb.servers, func(i, j int) bool {
			if pb.servers[i].sortOrder != pb.servers[j].sortOrder {
				return pb.servers[i].sortOrder < pb.servers[j].sortOrder
			}
			return pb.servers[i].info.DisplayName < pb.servers[j].info.DisplayName
		})
		servers := make([]PluginServerInfo, 0, len(pb.servers))
		for _, sb := range pb.servers {
			servers = append(servers, sb.info)
		}
		pb.info.Servers = servers
		pluginInfos = append(pluginInfos, pb.info)
	}
	sort.Slice(pluginInfos, func(i, j int) bool {
		return pluginInfos[i].Slug < pluginInfos[j].Slug
	})
	return pluginInfos, nil
}

// resolveAgentPluginCompatibility reports each plugin's Agent Plugins 1.0
// compatibility by slug, and why each plugin server with no usable address has
// none, by plugin server id.
func (s *Service) resolveAgentPluginCompatibility(ctx context.Context, projectID uuid.UUID, pluginIDs ...uuid.UUID) (map[string]bool, map[uuid.UUID]AddressIssue, error) {
	plugins, _, err := s.resolvePluginInfos(ctx, reportUnresolvedAddresses, projectID, pluginIDs...)
	if err != nil {
		return nil, nil, err
	}
	result := make(map[string]bool, len(plugins))
	addressIssues := make(map[uuid.UUID]AddressIssue)
	for _, plugin := range plugins {
		result[plugin.Slug] = classifyAgentPlugin(plugin).Compatible
		for _, server := range plugin.UnresolvedServers {
			addressIssues[server.ID] = server.Issue
		}
	}
	return result, addressIssues, nil
}

// generateConfig builds the org- and project-level configuration for package
// generation. publishedHooksConfig is the project's stored published hooks
// config snapshot (nil before its first publish); it carries the marketplace
// name the project last published under, which freezes the resolved name.
// serverURL is the organization's server base URL from resolvePluginInfos or
// projectServerURL, so server_url matches the plugins' MCP addresses.
func (s *Service) generateConfig(ctx context.Context, orgID, orgSlug, projectSlug string, projectID uuid.UUID, serverURL string, publishedHooksConfig []byte) GenerateConfig {
	cfg := GenerateConfig{
		publishedHooksPlatforms: nil,
		publishedHooksLayout:    "",

		OrgName:         orgSlug,
		OrgEmail:        "",
		OrgID:           orgID,
		ServerURL:       serverURL,
		APIKey:          "",
		HooksAPIKey:     "",
		HooksKeyIsAgent: false,
		ProjectSlug:     projectSlug,
		// Milliseconds rather than seconds so publishes close together (e.g. a
		// settings flip right after a publish) still mint distinct manifest
		// versions; the 13-digit patch also sorts numerically above the
		// 10-digit second epochs already in installed caches.
		Version:          fmt.Sprintf("%d", time.Now().UnixMilli()),
		MarketplaceName:  "",
		HooksOrgName:     "",
		IsDefaultProject: s.isDefaultProject(ctx, projectID),
		BrowserLogin:     false,
		InstallRoute:     InstallRouteMarketplace,
		InstallFailOpen:  false,
	}
	orgName, err := s.repo.GetOrganizationName(ctx, orgID)
	switch {
	case err == nil:
		cfg.OrgName = orgName
	case !errors.Is(err, pgx.ErrNoRows):
		s.logger.WarnContext(ctx, "failed to fetch organization name, falling back to slug",
			attr.SlogOrganizationID(orgID),
			attr.SlogError(err),
		)
	}
	override := ""
	settings, err := s.repo.GetMarketplaceSettings(ctx, projectID)
	switch {
	case err == nil:
		override = conv.FromPGTextOrEmpty[string](settings.MarketplaceName)
	case !errors.Is(err, pgx.ErrNoRows):
		s.logger.WarnContext(ctx, "failed to fetch marketplace settings, falling back to default",
			attr.SlogProjectID(projectID.String()),
			attr.SlogError(err),
		)
	}
	cfg.MarketplaceName = naming.ResolveMarketplaceName(override, publishedHooksConfig, cfg.OrgName, projectSlug, cfg.IsDefaultProject)
	// hooks_browser_login is the org-level opt-in for the interactive browser
	// token exchange. Off (or unreadable), the generated plugin never opens a
	// browser: senders authenticate through env credentials, a previously
	// cached key, or the baked org-wide key.
	browserLogin, err := s.repo.IsOrganizationFeatureEnabled(ctx, repo.IsOrganizationFeatureEnabledParams{
		OrganizationID: orgID,
		FeatureName:    string(productfeatures.FeatureHooksBrowserLogin),
	})
	if err != nil {
		s.logger.WarnContext(ctx, "failed to read hooks browser login flag, defaulting to no browser login",
			attr.SlogOrganizationID(orgID),
			attr.SlogError(err),
		)
	}
	cfg.BrowserLogin = browserLogin
	// The bootstrap install-failure policy is the publish-time snapshot of the
	// org's hooks_fail_open posture: a cold install has no binary (and no
	// cached org settings) to consult, so only the baked exit code can honor
	// the org's outage tolerance. It refreshes on the next publish after a
	// toggle; the installed binary tracks the live value via ingest effects.
	// Off (or unreadable), a distribution failure fails closed — the same
	// posture as every other unobtainable verdict.
	installFailOpen, err := s.repo.IsOrganizationFeatureEnabled(ctx, repo.IsOrganizationFeatureEnabledParams{
		OrganizationID: orgID,
		FeatureName:    string(productfeatures.FeatureHooksFailOpen),
	})
	if err != nil {
		s.logger.WarnContext(ctx, "failed to read hooks fail-open flag, defaulting to fail closed",
			attr.SlogOrganizationID(orgID),
			attr.SlogError(err),
		)
	}
	cfg.InstallFailOpen = installFailOpen
	return cfg
}

// resolveDefaultProject reports whether projectID is the org's default project
// (its oldest by created_at, then id). Callers deciding package presence must retain the
// error so a transient lookup failure cannot be mistaken for package removal.
func (s *Service) resolveDefaultProject(ctx context.Context, projectID uuid.UUID) (bool, error) {
	pctx, err := s.repo.GetProjectMarketplaceNameContext(ctx, projectID)
	if err != nil {
		return false, fmt.Errorf("get project marketplace name context: %w", err)
	}
	return pctx.IsDefaultProject, nil
}

// isDefaultProject is the best-effort variant used for marketplace naming. On
// lookup failure it keeps the project-scoped name, avoiding a collision with
// the real default project's organization-scoped marketplace name.
func (s *Service) isDefaultProject(ctx context.Context, projectID uuid.UUID) bool {
	isDefault, err := s.resolveDefaultProject(ctx, projectID)
	if err != nil {
		s.logger.WarnContext(ctx, "failed to resolve org default project; treating as non-default",
			attr.SlogProjectID(projectID.String()),
			attr.SlogError(err),
		)
		return false
	}
	return isDefault
}

func (s *Service) organizationAuthContext(ctx context.Context) (*contextvalues.AuthContext, error) {
	ac, ok := contextvalues.GetAuthContext(ctx)
	if !ok || ac == nil || ac.ActiveOrganizationID == "" {
		return nil, errors.New("missing organization auth context")
	}
	return ac, nil
}

func (s *Service) authContext(ctx context.Context) (*contextvalues.AuthContext, error) {
	ac, err := s.organizationAuthContext(ctx)
	if err != nil || ac.ProjectID == nil {
		return nil, errors.New("missing auth context")
	}
	return ac, nil
}

// --- Conversion helpers ---

func pluginToGen(p repo.Plugin, servers []repo.PluginServer, wrappers map[uuid.UUID]bool, addressIssues map[uuid.UUID]AddressIssue, assignments []repo.PluginAssignment, agentPluginsV1Compatible bool) *gen.Plugin {
	result := &gen.Plugin{
		ID:                       p.ID.String(),
		Name:                     p.Name,
		Slug:                     p.Slug,
		Description:              conv.FromPGText[string](p.Description),
		IsDefault:                conv.FromPGBool[bool](p.IsDefault),
		AutoCreated:              p.AutoCreated,
		AutoSyncEnabled:          PluginAutoSyncEnabled(p.AutoSyncEnabled),
		AutoAddServersEnabled:    p.AutoAddServersEnabled,
		ServerCount:              nil,
		SkillCount:               nil,
		AssignmentCount:          nil,
		AgentPluginsV1Compatible: agentPluginsV1Compatible,
		Servers:                  nil,
		Assignments:              nil,
		CreatedAt:                formatTime(p.CreatedAt),
		UpdatedAt:                formatTime(p.UpdatedAt),
	}

	if servers != nil {
		genServers := make([]*gen.PluginServer, 0, len(servers))
		for _, s := range servers {
			genServers = append(genServers, pluginServerToGen(s, wrappers, addressIssues))
		}
		result.Servers = genServers
	}

	if assignments != nil {
		genAssignments := make([]*gen.PluginAssignment, 0, len(assignments))
		for _, a := range assignments {
			genAssignments = append(genAssignments, pluginAssignmentToGen(a))
		}
		result.Assignments = genAssignments
	}

	return result
}

func listPluginServers(ctx context.Context, q *repo.Queries, pluginID uuid.UUID) ([]repo.PluginServer, error) {
	rows, err := q.ListPluginServers(ctx, pluginID)
	if err != nil {
		return nil, fmt.Errorf("list plugin servers: %w", err)
	}
	return rows, nil
}

// canonicalWrapperIDs returns which of the servers' hosted backends are a live canonical wrapper in the project.
func canonicalWrapperIDs(ctx context.Context, q *repo.Queries, projectID uuid.UUID, servers ...repo.PluginServer) (map[uuid.UUID]bool, error) {
	ids := make([]uuid.UUID, 0, len(servers))
	for _, srv := range servers {
		if srv.McpServerID.Valid {
			ids = append(ids, srv.McpServerID.UUID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	found, err := q.ListCanonicalWrapperIDs(ctx, repo.ListCanonicalWrapperIDsParams{ProjectID: projectID, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("list canonical wrapper ids: %w", err)
	}
	wrappers := make(map[uuid.UUID]bool, len(found))
	for _, id := range found {
		wrappers[id] = true
	}
	return wrappers, nil
}

func pluginServerToGen(s repo.PluginServer, wrappers map[uuid.UUID]bool, addressIssues map[uuid.UUID]AddressIssue) *gen.PluginServer {
	result := &gen.PluginServer{
		ID:              s.ID.String(),
		ToolsetID:       nil,
		McpServerID:     nil,
		MetaMcpServerID: nil,
		DisplayName:     s.DisplayName,
		Policy:          s.Policy,
		SortOrder:       s.SortOrder,
		CreatedAt:       formatTime(s.CreatedAt),
		AddressIssue:    nil,
	}
	if issue, ok := addressIssues[s.ID]; ok {
		result.AddressIssue = conv.PtrEmpty(string(issue))
	}
	if s.McpServerID.Valid {
		id := s.McpServerID.UUID.String()
		result.McpServerID = &id
	}
	if s.MetaMcpServerID.Valid {
		id := s.MetaMcpServerID.UUID.String()
		result.MetaMcpServerID = &id
	}
	// A hosted entry reports both ids; a canonical wrapper shares its toolset's id.
	if s.McpServerID.Valid && wrappers[s.McpServerID.UUID] {
		toolsetID := s.McpServerID.UUID.String()
		result.ToolsetID = &toolsetID
	}
	return result
}

func pluginAssignmentToGen(a repo.PluginAssignment) *gen.PluginAssignment {
	return &gen.PluginAssignment{
		ID:           a.ID.String(),
		PrincipalUrn: a.PrincipalUrn,
		InstallMode:  string(installmode.FromStored(a.InstallMode)),
		CreatedAt:    formatTime(a.CreatedAt),
	}
}

func formatTime(t pgtype.Timestamptz) string {
	if !t.Valid {
		return ""
	}
	return t.Time.UTC().Format(time.RFC3339)
}
