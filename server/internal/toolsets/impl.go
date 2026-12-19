package toolsets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	temporalSDK "go.temporal.io/sdk/temporal"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/toolsets/server"
	gen "github.com/speakeasy-api/gram/server/gen/toolsets"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	domainsRepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	deploymentsRepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/environments/envattach"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/hostedmcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	mcpmetadataRepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/tombstone"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	networkingressRepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	oauthRepo "github.com/speakeasy-api/gram/server/internal/oauth/repo"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	tplRepo "github.com/speakeasy-api/gram/server/internal/templates/repo"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	"github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usageRepo "github.com/speakeasy-api/gram/server/internal/usage/repo"
)

type Service struct {
	tracerProvider           trace.TracerProvider
	tracer                   trace.Tracer
	logger                   *slog.Logger
	db                       *pgxpool.Pool
	policy                   *guardian.Policy
	repo                     *repo.Queries
	auth                     *auth.Auth
	authz                    *authz.Engine
	toolsets                 *Toolsets
	domainsRepo              *domainsRepo.Queries
	usageRepo                *usageRepo.Queries
	oauthRepo                *oauthRepo.Queries
	mcpmetadataRepo          *mcpmetadataRepo.Queries
	toolsetCache             cache.TypedCacheObject[mv.ToolsetBaseContents]
	audit                    *audit.Logger
	temporalEnv              *tenv.Environment
	pluginsGitHubEnabled     bool
	networkAccessEligibility networkaccess.EligibilityChecker
	publicationRequests      plugins.PublicationRequests
	// revoker handles grants orphaned when a deleted hosted server releases its issuer.
	revoker *remotesessions.UpstreamRevoker
}

var _ gen.Service = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	policy *guardian.Policy,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	cacheAdapter cache.Cache,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	temporalEnv *tenv.Environment,
	pluginsGitHubEnabled bool,
	revoker *remotesessions.UpstreamRevoker,
) *Service {
	logger = logger.With(attr.SlogComponent("toolsets"))

	return &Service{
		tracerProvider:           tracerProvider,
		tracer:                   tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/toolsets"),
		logger:                   logger,
		db:                       db,
		policy:                   policy,
		repo:                     repo.New(db),
		auth:                     auth.New(logger, db, sessions, authzEngine),
		authz:                    authzEngine,
		toolsets:                 NewToolsets(db),
		domainsRepo:              domainsRepo.New(db),
		usageRepo:                usageRepo.New(db),
		oauthRepo:                oauthRepo.New(db),
		mcpmetadataRepo:          mcpmetadataRepo.New(db),
		toolsetCache:             cache.NewTypedObjectCache[mv.ToolsetBaseContents](logger.With(attr.SlogCacheNamespace("toolset")), cacheAdapter, cache.SuffixNone),
		audit:                    auditLogger,
		temporalEnv:              temporalEnv,
		pluginsGitHubEnabled:     pluginsGitHubEnabled,
		networkAccessEligibility: networkaccess.DenyAllChecker{},
		publicationRequests:      plugins.PublicationRequests{Enabled: false},
		revoker:                  revoker,
	}
}

func (s *Service) WithNetworkAccessEligibility(checker networkaccess.EligibilityChecker) *Service {
	s.networkAccessEligibility = checker
	return s
}

func (s *Service) WithPublicationRequests(enabled bool) *Service {
	s.publicationRequests.Enabled = enabled
	return s
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	server := srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)
	srv.Mount(mux, server)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

func (s *Service) CreateToolset(ctx context.Context, payload *gen.CreateToolsetPayload) (*types.Toolset, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil || authCtx.OrganizationSlug == "" {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	servers := authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID))
	if err := s.authz.Require(ctx, authz.Either(servers.Create(), servers.Write())); err != nil {
		return nil, err
	}
	creator, err := serveraccess.CreatorOf(ctx, s.authz, *authCtx.ProjectID, conv.PtrValOr(payload.CreatorConnects, false))
	if err != nil {
		return nil, err
	}

	logger := s.logger

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing toolsets").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	var defaultEnvironmentSlug *string
	if payload.DefaultEnvironmentSlug != nil {
		defaultEnvironmentSlug = new(string(*payload.DefaultEnvironmentSlug))
	}
	var originRegistrySpecifier *string
	if payload.Origin != nil {
		originRegistrySpecifier = new(payload.Origin.RegistrySpecifier)
	}
	created, err := CreateToolsetInTransaction(ctx, dbtx, logger, s.audit, ToolsetCreateInput{
		OrganizationID:          authCtx.ActiveOrganizationID,
		OrganizationSlug:        authCtx.OrganizationSlug,
		ProjectID:               *authCtx.ProjectID,
		Authz:                   s.authz,
		ActorUserID:             authCtx.UserID,
		ActorEmail:              authCtx.Email,
		Name:                    payload.Name,
		Description:             payload.Description,
		DefaultEnvironmentSlug:  defaultEnvironmentSlug,
		OriginRegistrySpecifier: originRegistrySpecifier,
		ToolURNs:                payload.ToolUrns,
		ResourceURNs:            payload.ResourceUrns,
		StaysPrivate:            !creator.WritesAll,
	})
	if err != nil {
		return nil, err
	}
	createdToolset := created.Toolset
	if err := creator.Grant(ctx, dbtx, authz.MCPServerIDOf(createdToolset.ID)); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "grant creator access").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error saving toolset").LogError(ctx, logger)
	}

	// Only a toolset that joined the Default plugin changed generated plugin
	// output, so every other creation must not enqueue a publish.
	s.triggerPluginPublish(ctx, authCtx, created.AddedToDefaultPlugin, created.PluginCreated)

	toolsetDetails, err := mv.DescribeToolset(ctx, logger, s.db, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(createdToolset.Slug), &s.toolsetCache, nil)
	if err != nil {
		return nil, err
	}
	s.triggerToolsetIndex(ctx, toolsetDetails)

	return toolsetDetails, nil
}

func (s *Service) attachToDefaultPlugin(ctx context.Context, dbtx pgx.Tx, authCtx *contextvalues.AuthContext, toolsetID uuid.UUID, displayName string) (bool, error) {
	return attachToDefaultPluginInTransaction(ctx, dbtx, s.logger, s.audit, authCtx, toolsetID, displayName)
}

// triggerPluginPublish enqueues the marketplace publish for the project whose
// Default plugin membership just changed. attached is false when the mutation
// could not have changed generated plugin output (a Meta-MCP endpoint, a
// non-MCP toolset, a disabled or endpointless server): those paths must not
// enqueue at all, since a project with no GitHub connection yet treats any
// publish as its first and would get a marketplace repo it has no packages
// for.
func (s *Service) triggerPluginPublish(ctx context.Context, authCtx *contextvalues.AuthContext, attached, pluginCreated bool) {
	if !attached || !s.pluginsGitHubEnabled || authz.RefuseImpersonatedSession(ctx, "plugin publishing") != nil {
		return
	}

	background.TriggerPluginPublish(ctx, s.temporalEnv, s.logger, *authCtx.ProjectID, authCtx.UserID, pluginCreated)
}

func (s *Service) triggerToolsetIndex(ctx context.Context, toolset *types.Toolset) {
	// The dashboard has nowhere to report this: its own response is already
	// shaped and the change has committed. TriggerToolsetIndex logs every
	// failure itself, so discarding the outcome here loses nothing.
	_ = TriggerToolsetIndex(ctx, s.logger, s.db, s.temporalEnv, toolset)
}

// ErrToolsetIndexNotRequired reports that a toolset correctly needs no search
// index, so a caller can tell that apart from a rebuild that failed to start.
//
// The only such case is a version with no tools, and it is not a gap: dynamic
// mode's own gate, requireToolSearchIndex, returns early on exactly the same
// condition and serves the facade tools without consulting the index. The two
// predicates have to stay identical — if that gate ever starts requiring an
// index for an empty version, this skip becomes a way to leave a server
// unable to list its tools.
var ErrToolsetIndexNotRequired = errors.New("toolset needs no search index")

// ErrToolsetIndexUnavailable reports that no rebuild could even be requested,
// which for a dynamic-mode server means it cannot list its tools until the
// periodic sweep reaches it.
var ErrToolsetIndexUnavailable = errors.New("toolset search index rebuild cannot be scheduled")

// TriggerToolsetIndex schedules the search-index rebuild a new toolset version
// needs, and is called after the transaction that created that version has
// committed.
//
// This is not cosmetic upkeep. Dynamic-mode `tools/list` refuses to serve a
// toolset whose current version has no embeddings — `requireToolSearchIndex`
// returns `errToolSearchIndexUnavailable` and the whole request becomes a
// JSON-RPC error, rather than an empty list or a fall back to the static tool
// list. The index is looked up by the *latest* version, read live on every
// request, so creating a version immediately invalidates it. A writer that
// bumps the version without scheduling this leaves an otherwise working server
// unable to list its tools until the five-minute sweep happens to pick it up.
//
// It is exported so every caller that creates a toolset version goes through
// one implementation, and every failure only logs: the caller's change is
// already committed, the sweep is still the backstop, and failing the call
// after the fact would misreport a change that did land.
func TriggerToolsetIndex(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, temporalEnv *tenv.Environment, toolset *types.Toolset) error {
	if logger == nil || db == nil || toolset == nil {
		return ErrToolsetIndexUnavailable
	}
	// Whether an index is needed is asked BEFORE whether one could be
	// scheduled, and the order is load-bearing. These two errors mean opposite
	// things to a caller: "not_required" is a success, while "unavailable"
	// tells an agent a dynamic-mode server may be unable to list its tools.
	// Reporting unavailable for a version that needed no index in the first
	// place sends that agent chasing a failure that did not happen.
	//
	// A version with no tools needs no index, and dynamic mode serves it
	// without one — see ErrToolsetIndexNotRequired. Same for a toolset that is
	// not MCP-enabled: nothing serves it.
	if !conv.PtrValOr(toolset.McpEnabled, false) || len(toolset.Tools) == 0 {
		return ErrToolsetIndexNotRequired
	}
	if temporalEnv == nil {
		logger.ErrorContext(ctx, "no temporal environment to schedule toolset indexing; a dynamic-mode server cannot list its tools until the periodic sweep reaches it")
		return ErrToolsetIndexUnavailable
	}

	projectID, err := uuid.Parse(toolset.ProjectID)
	if err != nil {
		logger.ErrorContext(ctx, "failed to parse project id for toolset indexing", attr.SlogError(err))
		return fmt.Errorf("parse project id for toolset indexing: %w", err)
	}
	toolsetID, err := uuid.Parse(toolset.ID)
	if err != nil {
		logger.ErrorContext(ctx, "failed to parse toolset id for indexing", attr.SlogError(err))
		return fmt.Errorf("parse toolset id for indexing: %w", err)
	}
	deploymentID, err := deploymentsRepo.New(db).GetActiveDeploymentID(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		// No completed deployment means no tool definitions to embed, and the
		// sweep requires one too, so there is nothing to schedule.
		return ErrToolsetIndexNotRequired
	}
	if err != nil {
		logger.ErrorContext(ctx, "failed to load active deployment for toolset indexing", attr.SlogError(err))
		return fmt.Errorf("load active deployment for toolset indexing: %w", err)
	}
	_, err = background.ExecuteIndexToolset(ctx, temporalEnv, background.IndexToolsetParams{
		ProjectID:             projectID,
		ToolsetID:             toolsetID,
		ToolsetSlug:           toolset.Slug,
		ToolsetVersion:        toolset.ToolsetVersion,
		DeploymentID:          deploymentID,
		PermanentFailureCount: 0,
	})
	if err != nil && !temporalSDK.IsWorkflowExecutionAlreadyStartedError(err) {
		logger.ErrorContext(ctx, "failed to start toolset indexing workflow", attr.SlogError(err))
		return fmt.Errorf("start toolset indexing workflow: %w", err)
	}
	return nil
}

// TriggerToolsetIndexForVersion is the entry point for a caller that created a
// toolset version without holding the toolset view, such as the incremental
// tool-exposure change. It loads that view by id and then schedules exactly
// what the dashboard's own update schedules.
func TriggerToolsetIndexForVersion(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, temporalEnv *tenv.Environment, projectID, toolsetID uuid.UUID) error {
	if logger == nil || db == nil || projectID == uuid.Nil || toolsetID == uuid.Nil {
		return ErrToolsetIndexUnavailable
	}
	toolset, err := repo.New(db).GetToolsetByIDAndProject(ctx, repo.GetToolsetByIDAndProjectParams{ID: toolsetID, ProjectID: projectID})
	if err != nil {
		logger.ErrorContext(ctx, "failed to load toolset for indexing after a tool exposure change", attr.SlogError(err))
		return fmt.Errorf("load toolset for indexing after a tool exposure change: %w", err)
	}
	view, err := mv.DescribeToolset(ctx, logger, db, mv.ProjectID(projectID), mv.ToolsetSlug(toolset.Slug), nil, nil)
	if err != nil {
		logger.ErrorContext(ctx, "failed to describe toolset for indexing after a tool exposure change", attr.SlogError(err))
		return fmt.Errorf("describe toolset for indexing after a tool exposure change: %w", err)
	}
	return TriggerToolsetIndex(ctx, logger, db, temporalEnv, view)
}

func (s *Service) ListToolsets(ctx context.Context, payload *gen.ListToolsetsPayload) (*gen.ListToolsetsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	toolsets, err := s.repo.ListToolsetsByProject(ctx, *authCtx.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to list toolsets").LogError(ctx, s.logger)
	}

	toolsetIDs := make([]string, len(toolsets))
	for i, ts := range toolsets {
		toolsetIDs[i] = ts.ID.String()
	}

	checks := make([]authz.Check, len(toolsetIDs))
	for i, id := range toolsetIDs {
		checks[i] = authz.MCPServer(authz.MCPServerIDFrom(id), authz.ProjectIDOf(*authCtx.ProjectID)).Read()
	}
	decisions, err := s.authz.Decide(ctx, checks...)
	if err != nil {
		return nil, err
	}

	allowedToolsets := make([]repo.Toolset, 0, len(toolsets))
	for i, toolset := range toolsets {
		if decisions.Each[i].Allowed {
			allowedToolsets = append(allowedToolsets, toolset)
		}
	}

	result, err := mv.DescribeToolsetEntries(ctx, s.logger, s.db, mv.ProjectID(*authCtx.ProjectID), allowedToolsets)
	if err != nil {
		return nil, err
	}

	return &gen.ListToolsetsResult{
		Toolsets: result,
	}, nil
}

func (s *Service) ListToolsetsForOrg(ctx context.Context, payload *gen.ListToolsetsForOrgPayload) (*gen.ListToolsetSummariesResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	toolsets, err := s.repo.ListToolsetsWithVersionsByOrganization(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to list toolsets for organization").LogError(ctx, s.logger)
	}
	// A project-bound credential sees toolsets from its own project only.
	if boundProjectID, bound := contextvalues.CredentialProject(ctx); bound {
		toolsets = slices.DeleteFunc(toolsets, func(t repo.ListToolsetsWithVersionsByOrganizationRow) bool {
			return t.ProjectID != boundProjectID
		})
	}

	toolsets, connectOnly, err := s.visibleOrgToolsets(ctx, authCtx.ActiveOrganizationID, toolsets)
	if err != nil {
		return nil, err
	}

	result, err := mv.GetToolsetsSummary(ctx, s.logger, s.db, toolsets)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to get toolset summaries").LogError(ctx, s.logger)
	}
	if err := s.limitConnectOnlyTools(ctx, result, connectOnly); err != nil {
		return nil, err
	}

	return &gen.ListToolsetSummariesResult{
		Toolsets: result,
	}, nil
}

// visibleOrgToolsets keeps the toolsets the caller holds mcp:read or
// mcp:connect on. Connect counts because a caller who can connect lists the
// same tools over MCP, and agent setup offers servers by connect. A caller
// holding org:admin, the grant that manages roles, keeps every toolset: the
// role editor grants servers to roles from this list, including servers the
// admin's own role does not read yet, and org:admin can already grant itself
// mcp:read on any of them. The per-toolset checks are a filter, not a request
// for any one server, so they record no access challenges.
//
// The returned set names the toolsets kept through mcp:connect alone; their
// tool entries must be limited to the tools the caller may list over MCP.
func (s *Service) visibleOrgToolsets(ctx context.Context, organizationID string, toolsets []repo.ListToolsetsWithVersionsByOrganizationRow) ([]repo.ListToolsetsWithVersionsByOrganizationRow, map[string]uuid.UUID, error) {
	if len(toolsets) == 0 {
		return toolsets, nil, nil
	}

	admin, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom(organizationID)).Admin())
	if err != nil {
		return nil, nil, err
	}
	if admin.AllAllowed {
		return toolsets, nil, nil
	}

	// Two checks per toolset, read then connect, decided separately so a
	// block on one action does not hide a toolset the other action allows.
	checks := make([]authz.Check, 0, 2*len(toolsets))
	for _, ts := range toolsets {
		server := authz.MCPServer(authz.MCPServerIDOf(ts.ID), authz.ProjectIDOf(ts.ProjectID))
		checks = append(checks, server.Read(), server.Connect().Probe())
	}
	decisions, err := s.authz.Decide(authz.WithoutChallenges(ctx), checks...)
	if err != nil {
		return nil, nil, err
	}

	visible := make([]repo.ListToolsetsWithVersionsByOrganizationRow, 0, len(toolsets))
	connectOnly := make(map[string]uuid.UUID)
	for i, ts := range toolsets {
		canRead, canConnect := decisions.Each[2*i].Allowed, decisions.Each[2*i+1].Allowed
		if !canRead && !canConnect {
			continue
		}
		visible = append(visible, ts)
		if !canRead {
			connectOnly[ts.ID.String()] = ts.ProjectID
		}
	}
	return visible, connectOnly, nil
}

// limitConnectOnlyTools clears the tool entries of each toolset the caller
// reaches through mcp:connect alone, unless that connect covers every tool on
// the server: no tool or disposition limit and no tool block. The summary's
// names and annotations need not match the ones MCP serves (a variation can
// rename a tool or change its hints), so a limited grant cannot be checked per
// entry here; the server stays listed, with no tools.
func (s *Service) limitConnectOnlyTools(ctx context.Context, summaries []*types.ToolsetSummary, connectOnly map[string]uuid.UUID) error {
	if len(connectOnly) == 0 {
		return nil
	}

	limited := make([]*types.ToolsetSummary, 0, len(connectOnly))
	checks := make([]authz.Check, 0, len(connectOnly))
	for _, summary := range summaries {
		projectID, ok := connectOnly[summary.ID]
		if !ok {
			continue
		}
		limited = append(limited, summary)
		// A tool call naming no tool and no disposition matches only an allow
		// without tool or disposition limits, and any block on a tool applies.
		checks = append(checks, authz.MCPServer(authz.MCPServerIDFrom(summary.ID), authz.ProjectIDOf(projectID)).ToolCall("", ""))
	}
	if len(checks) == 0 {
		return nil
	}
	decisions, err := s.authz.Decide(authz.WithoutChallenges(ctx), checks...)
	if err != nil {
		return err
	}
	for i, summary := range limited {
		if !decisions.Each[i].Allowed {
			summary.Tools = []*types.ToolEntry{}
		}
	}
	return nil
}

func (s *Service) UpdateToolset(ctx context.Context, payload *gen.UpdateToolsetPayload) (*types.Toolset, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()), attr.SlogToolsetSlug(string(payload.Slug)))

	candidate, err := s.repo.GetToolset(ctx, repo.GetToolsetParams{Slug: conv.ToLower(payload.Slug), ProjectID: *authCtx.ProjectID})
	if err != nil {
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, logger)
	}
	if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(candidate.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if fields := deprecatedHostingFields(payload); len(fields) > 0 {
		logDeprecatedHostingUse(ctx, logger, authCtx, fields)
		return nil, oops.E(oops.CodeBadRequest, ErrHostingFieldsMoved, "%s cannot be set on a toolset; use mcpServers.update for visibility and network access and mcpEndpoints for addresses", strings.Join(fields, ", "))
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing toolsets").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	if err := tombstone.LockPackageWrites(ctx, dbtx, *authCtx.ProjectID); err != nil {
		return nil, fmt.Errorf("lock marketplace package writes: %w", err)
	}
	if err := admission.LockProject(ctx, dbtx, *authCtx.ProjectID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock project admission")
	}

	tr := s.repo.WithTx(dbtx)

	// First get the existing toolset
	existingToolset, err := tr.GetToolsetForUpdate(ctx, repo.GetToolsetForUpdateParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, logger)
	}

	if existingToolset.ID != candidate.ID {
		return nil, oops.E(oops.CodeConflict, nil, "toolset changed concurrently; retry the request")
	}
	existingView, err := mv.DescribeToolset(ctx, logger, dbtx, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(existingToolset.Slug), new(s.toolsetCache.SkipCache()), nil)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to describe existing toolset").LogError(ctx, logger)
	}

	existingHosting, _, err := hostedmcp.LoadServerState(ctx, dbtx, existingToolset)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load hosted MCP server").LogError(ctx, logger)
	}

	updateParams := repo.UpdateToolsetDetailsParams{
		Slug:                   conv.ToLower(payload.Slug),
		Description:            existingToolset.Description,
		Name:                   existingToolset.Name,
		DefaultEnvironmentSlug: existingToolset.DefaultEnvironmentSlug,
		ProjectID:              *authCtx.ProjectID,
		ToolSelectionMode:      existingToolset.ToolSelectionMode,
	}
	if payload.Name != nil {
		updateParams.Name = *payload.Name
	}
	if payload.Description != nil {
		updateParams.Description = pgtype.Text{String: *payload.Description, Valid: true}
	}

	// Changing the default environment requires enforced RBAC, mcp:write on the
	// toolset, and environment:read on the new environment; resubmitting the current
	// one selects nothing new.
	if payload.DefaultEnvironmentSlug != nil && conv.ToLower(*payload.DefaultEnvironmentSlug) != existingToolset.DefaultEnvironmentSlug.String {
		environment, err := envattach.Authorize(
			ctx,
			logger,
			s.authz,
			dbtx,
			*authCtx.ProjectID,
			toolconfig.Slug(string(*payload.DefaultEnvironmentSlug)),
			authz.MCPServer(authz.MCPServerIDOf(existingToolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write(),
		)
		if err != nil {
			return nil, err
		}
		updateParams.DefaultEnvironmentSlug = conv.ToPGText(environment.Slug)
	}

	if payload.ToolSelectionMode != nil {
		updateParams.ToolSelectionMode = *payload.ToolSelectionMode
	}

	if updateParams.Name != existingToolset.Name {
		if err := requireHostedServerPackageWrite(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, existingToolset.ID); err != nil {
			return nil, err
		}
	}
	if updateParams.DefaultEnvironmentSlug != existingToolset.DefaultEnvironmentSlug || payload.ToolUrns != nil {
		if err := requireToolsetPackageWrite(ctx, dbtx, authCtx, existingToolset.ID); err != nil {
			return nil, err
		}
	}
	addedSources, err := s.createToolsetVersion(ctx, payload.ToolUrns, payload.ResourceUrns, existingToolset.ID, tr)
	if err != nil {
		return nil, err
	}

	updatedToolset, err := tr.UpdateToolsetDetails(ctx, updateParams)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error updating toolset").LogError(ctx, logger)
	}

	// Added tools and resources receive the values of every environment their
	// hosted calls load, so adding them requires environment:read on each.
	// Checked after the default environment update so the toolset's new
	// default is the one that counts.
	if len(addedSources) > 0 {
		if err := envattach.AuthorizeToolsetContent(
			ctx,
			logger,
			s.authz,
			dbtx,
			*authCtx.ProjectID,
			existingToolset.ID,
			addedSources,
			authz.MCPServer(authz.MCPServerIDOf(existingToolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write(),
		); err != nil {
			return nil, err //nolint:wrapcheck // oops and authz errors pass through.
		}
	}
	if err := hostedmcp.Sync(ctx, dbtx, s.audit, hostedActor(authCtx), updatedToolset); err != nil {
		return nil, err //nolint:wrapcheck // oops errors pass through.
	}

	var pluginContentsChanged bool
	if payload.ToolUrns != nil {
		removed, err := reconcileToolsetPluginContent(ctx, dbtx, authCtx, updatedToolset.ID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "update automatic plugin distribution").LogError(ctx, logger)
		}
		carried, err := s.toolsetCarriedByPlugin(ctx, dbtx, authCtx, updatedToolset.ID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "check toolset plugin membership").LogError(ctx, logger)
		}
		pluginContentsChanged = len(removed) > 0 || carried
		if pluginContentsChanged {
			if err := s.requestPluginPublication(ctx, dbtx, authCtx); err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "request plugin publication").LogError(ctx, logger)
			}
		}
	}

	if payload.PromptTemplateNames != nil {
		err = s.updatePromptTemplates(ctx, dbtx, *authCtx.ProjectID, existingToolset.ID, payload.PromptTemplateNames, logger)
		if err != nil {
			return nil, err
		}
	}

	toolsetDetails, err := mv.DescribeToolset(ctx, logger, dbtx, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(updatedToolset.Slug), new(s.toolsetCache.SkipCache()), nil)
	if err != nil {
		return nil, err
	}

	if err := s.audit.LogToolsetUpdate(ctx, dbtx, audit.LogToolsetUpdateEvent{
		OrganizationID:        authCtx.ActiveOrganizationID,
		ProjectID:             *authCtx.ProjectID,
		Actor:                 urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:      authCtx.Email,
		ActorSlug:             nil,
		ToolsetURN:            urn.NewToolset(updatedToolset.ID),
		ToolsetName:           updatedToolset.Name,
		ToolsetSlug:           updatedToolset.Slug,
		ToolsetVersionAfter:   toolsetDetails.ToolsetVersion,
		ToolsetSnapshotBefore: existingView,
		ToolsetSnapshotAfter:  toolsetDetails,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to log toolset update").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error saving updated toolset").LogError(ctx, logger)
	}

	// An enabled toolset publishes too: a rename moves its entry in the
	// generated package even though no attach ran.
	s.triggerPluginPublish(ctx, authCtx, existingHosting.Enabled || pluginContentsChanged, false)
	s.triggerToolsetIndex(ctx, toolsetDetails)

	return toolsetDetails, nil
}

func (s *Service) DeleteToolset(ctx context.Context, payload *gen.DeleteToolsetPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger
	candidate, err := s.repo.GetToolset(ctx, repo.GetToolsetParams{Slug: conv.ToLower(payload.Slug), ProjectID: *authCtx.ProjectID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "failed to get toolset").LogError(ctx, logger)
	}
	if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(candidate.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error accessing toolsets").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	// The hosted server's associations are pruned before commit, which needs
	// the project's writer scope ahead of every lock below.
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock outbound client writer scope")
	}
	if err := networkingressRepo.New(dbtx).AcquireNetworkIngressOrganizationLock(ctx, authCtx.ActiveOrganizationID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock network ingress lifecycle")
	}
	if err := tombstone.LockPackageWrites(ctx, dbtx, *authCtx.ProjectID); err != nil {
		return err //nolint:wrapcheck // oops errors pass through.
	}
	if err := admission.LockProject(ctx, dbtx, *authCtx.ProjectID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock project admission")
	}
	tr := s.repo.WithTx(dbtx)

	toDelete, err := tr.GetToolset(ctx, repo.GetToolsetParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "failed to get toolset").LogError(ctx, logger)
	}

	if toDelete.ID != candidate.ID {
		return oops.E(oops.CodeConflict, nil, "toolset changed concurrently; retry the request")
	}

	// Only an MCP-enabled toolset is in a generated package, so only its
	// deletion can change one. Membership is probed before the hosted wrapper
	// is deleted below, since that deletion detaches wrapper-backed plugins.
	hosting, _, err := hostedmcp.LoadServerState(ctx, dbtx, toDelete)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "load hosted MCP server").LogError(ctx, logger)
	}
	carried := false
	if hosting.Enabled {
		carried, err = s.toolsetCarriedByPlugin(ctx, dbtx, authCtx, toDelete.ID)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "check toolset plugin membership").LogError(ctx, logger)
		}
	}

	deleted, err := tr.DeleteToolset(ctx, repo.DeleteToolsetParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "failed to delete toolset").LogError(ctx, logger)
	}

	hostedDeleted, err := s.deleteHostedServer(ctx, dbtx, authCtx, toDelete)
	if err != nil {
		return err
	}
	// The tombstoned hosted server's associations go with it, and so do the
	// typed links derived from them.
	if err := upstreamclients.ReconcileInLockedTransaction(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, nil); err != nil {
		return oops.E(oops.CodeUnexpected, err, "prune deleted hosted server outbound clients").LogError(ctx, logger)
	}
	if carried {
		if err := s.requestPluginPublication(ctx, dbtx, authCtx); err != nil {
			return oops.E(oops.CodeUnexpected, err, "enqueue toolset plugin publication").LogError(ctx, logger)
		}
	}

	if err := s.audit.LogToolsetDelete(ctx, dbtx, audit.LogToolsetDeleteEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		ToolsetURN:       urn.NewToolset(deleted.ID),
		ToolsetName:      deleted.Name,
		ToolsetSlug:      deleted.Slug,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to log toolset delete").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error saving toolset deletion").LogError(ctx, logger)
	}

	if carried {
		s.publishPluginsAfterToolsetChange(ctx, authCtx)
	}

	// Post-commit, best-effort: RFC 7009 for the orphaned grants.
	s.revoker.RevokeAllDetached(ctx, hostedDeleted.OrphanedCredentials)

	resultsCleaner := background.TemporalRiskPolicyResultsCleaner{TemporalEnv: s.temporalEnv, Logger: logger}
	resultsCleaner.CleanAll(ctx, *authCtx.ProjectID, hostedDeleted.DeletedRiskPolicies)

	return s.reconcileCustomDomains(ctx, hostedDeleted.RootDomainIDs)
}

func (s *Service) GetToolset(ctx context.Context, payload *gen.GetToolsetPayload) (*types.Toolset, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	toolset, err := mv.DescribeToolset(ctx, s.logger, s.db, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(payload.Slug), &s.toolsetCache, nil)
	if err != nil {
		return nil, err
	}

	if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDFrom(toolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	return toolset, nil
}

func (s *Service) ListToolFilters(ctx context.Context, payload *gen.ListToolFiltersPayload) (*types.ListToolFiltersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	toolset, err := s.repo.GetToolset(ctx, repo.GetToolsetParams{
		Slug:      conv.ToLower(string(payload.Slug)),
		ProjectID: *authCtx.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get toolset").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(toolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	// A toolset-backed legacy MCP server has no mcp_servers row, so the toolset's
	// own column is the only explicit source in the resolution chain.
	var toolsetGroupID *uuid.UUID
	if toolset.ToolVariationsGroupID.Valid {
		toolsetGroupID = &toolset.ToolVariationsGroupID.UUID
	}
	resolved := toolfilter.ResolveGroupID(nil, toolsetGroupID)
	if resolved == nil {
		return toolfilter.BuildView(nil, nil, nil), nil
	}

	// DescribeToolset applies the resolved group's variation overrides to the
	// tools, so the derived effective tags match the runtime ?tags= result.
	described, err := mv.DescribeToolset(ctx, s.logger, s.db, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(toolset.Slug), &s.toolsetCache, resolved)
	if err != nil {
		return nil, err
	}

	groupName, err := mv.ToolVariationsGroupName(ctx, s.logger, s.db, *resolved, *authCtx.ProjectID)
	if err != nil {
		return nil, err
	}

	return toolfilter.BuildView(described.Tools, resolved, groupName), nil
}

func (s *Service) CloneToolset(ctx context.Context, payload *gen.CloneToolsetPayload) (*types.Toolset, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()), attr.SlogToolsetSlug(string(payload.Slug)))

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	tr := s.repo.WithTx(dbtx)

	// Get the original toolset
	originalToolset, err := tr.GetToolset(ctx, repo.GetToolsetParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, logger)
	}

	if err := s.authz.Require(
		ctx,
		authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID)).Write(),
		authz.MCPServer(authz.MCPServerIDOf(originalToolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Read(),
	); err != nil {
		return nil, err
	}

	// The clone's default environment reaches every tool it runs, so it is
	// copied only for a caller who can read it.
	defaultEnvironmentSlug, err := readableDefaultEnvironmentSlug(ctx, dbtx, s.authz, *authCtx.ProjectID, originalToolset.DefaultEnvironmentSlug)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to authorize default environment").LogError(ctx, logger)
	}

	// Generate new slug with _copy suffix
	slugSuffix, err := conv.GenerateRandomSlug(5)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to generate random slug").LogError(ctx, logger)
	}

	newName := originalToolset.Name + "_copy"
	newSlug := conv.ToSlug(newName)
	mcpSlug := authCtx.OrganizationSlug + "-" + slugSuffix
	if mcpSlug, err = ensureGeneratedMcpSlug(ctx, dbtx, logger, authCtx.OrganizationSlug, authCtx.ActiveOrganizationID, *authCtx.ProjectID, mcpSlug); err != nil {
		return nil, err
	}

	// Prepare base parameters for creating the cloned toolset
	baseParams := repo.CreateToolsetParams{
		Name:                   newName,
		Slug:                   newSlug,
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Description:            originalToolset.Description,
		DefaultEnvironmentSlug: defaultEnvironmentSlug,
	}

	// Try to create the cloned toolset, handling name conflicts.
	// In a transaction, a unique violation aborts the transaction until rolled back,
	// so each insert attempt needs an isolated savepoint.
	var clonedToolset repo.Toolset
	nameCandidates := []string{newName}
	for i := 2; i <= 10; i++ {
		nameCandidates = append(nameCandidates, fmt.Sprintf("%s_copy%d", originalToolset.Name, i))
	}

	for i, candidateName := range nameCandidates {
		baseParams.Name = candidateName
		baseParams.Slug = conv.ToSlug(candidateName)

		savepointName := fmt.Sprintf("clone_toolset_insert_%d", i)
		if _, err := dbtx.Exec(ctx, "SAVEPOINT "+savepointName); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "failed to clone toolset").LogError(ctx, logger)
		}

		clonedToolset, err = tr.CreateToolset(ctx, baseParams)
		if err == nil {
			if _, releaseErr := dbtx.Exec(ctx, "RELEASE SAVEPOINT "+savepointName); releaseErr != nil {
				return nil, oops.E(oops.CodeUnexpected, releaseErr, "failed to clone toolset").LogError(ctx, logger)
			}
			break
		}

		if _, rollbackErr := dbtx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+savepointName); rollbackErr != nil {
			return nil, oops.E(oops.CodeUnexpected, rollbackErr, "failed to clone toolset").LogError(ctx, logger)
		}
		if _, releaseErr := dbtx.Exec(ctx, "RELEASE SAVEPOINT "+savepointName); releaseErr != nil {
			return nil, oops.E(oops.CodeUnexpected, releaseErr, "failed to clone toolset").LogError(ctx, logger)
		}

		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeUnexpected, err, "failed to clone toolset").LogError(ctx, logger)
		}
	}
	if err != nil {
		return nil, oops.E(oops.CodeConflict, nil, "could not create unique toolset name").LogError(ctx, logger)
	}

	if err := s.audit.LogToolsetCreate(ctx, dbtx, audit.LogToolsetCreateEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		ToolsetURN:       urn.NewToolset(clonedToolset.ID),
		ToolsetName:      clonedToolset.Name,
		ToolsetSlug:      clonedToolset.Slug,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to log toolset create audit event").LogError(ctx, logger)
	}
	// Cloned toolsets start disabled.
	if _, err := hostedmcp.CreateCanonical(ctx, dbtx, s.audit, hostedActor(authCtx), hostedmcp.CreateCanonicalInput{
		Toolset: clonedToolset, Slug: mcpSlug, Visibility: mcpservers.VisibilityDisabled,
	}); err != nil {
		return nil, err //nolint:wrapcheck // oops errors pass through.
	}
	clonedToolset, err = tr.GetToolsetByIDAndProject(ctx, repo.GetToolsetByIDAndProjectParams{ID: clonedToolset.ID, ProjectID: clonedToolset.ProjectID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "reload created toolset").LogError(ctx, logger)
	}

	// Clone the latest toolset version
	latestVersion, err := tr.GetLatestToolsetVersion(ctx, originalToolset.ID)
	if err != nil {
		logger.WarnContext(ctx, "failed to get latest toolset version", attr.SlogError(err))
	} else {
		_, err = tr.CreateToolsetVersion(ctx, repo.CreateToolsetVersionParams{
			ToolsetID:     clonedToolset.ID,
			Version:       1,
			ToolUrns:      latestVersion.ToolUrns,
			ResourceUrns:  latestVersion.ResourceUrns,
			PredecessorID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		})
		if err != nil {
			logger.ErrorContext(ctx, "failed to create toolset version for clone", attr.SlogError(err))
		} else if sources := versionSources(latestVersion); len(sources) > 0 {
			// Hosted calls to the copied tools and resources load the
			// environments linked to their sources, so copying them requires
			// environment:read on each.
			if err := envattach.AuthorizeToolsetContent(ctx, logger, s.authz, dbtx, *authCtx.ProjectID, clonedToolset.ID, sources, authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
				return nil, err //nolint:wrapcheck // oops and authz errors pass through.
			}
		}
	}

	// Clone prompt templates if any
	originalPromptTemplates, err := tr.GetToolsetPromptTemplateNames(ctx, repo.GetToolsetPromptTemplateNamesParams{
		ToolsetID: originalToolset.ID,
		ProjectID: *authCtx.ProjectID,
	})
	if err == nil && len(originalPromptTemplates) > 0 {
		tplr := tplRepo.New(dbtx)
		ptrows, err := tplr.PeekTemplatesByNames(ctx, tplRepo.PeekTemplatesByNamesParams{
			ProjectID: *authCtx.ProjectID,
			Names:     originalPromptTemplates,
		})
		if err == nil {
			additions := make([]repo.AddToolsetPromptTemplatesParams, 0, len(ptrows))
			for _, ptrow := range ptrows {
				additions = append(additions, repo.AddToolsetPromptTemplatesParams{
					ProjectID:        *authCtx.ProjectID,
					ToolsetID:        clonedToolset.ID,
					PromptHistoryID:  ptrow.HistoryID,
					PromptTemplateID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
					PromptName:       ptrow.Name,
				})
			}
			_, err = tr.AddToolsetPromptTemplates(ctx, additions)
			if err != nil {
				logger.WarnContext(ctx, "failed to clone prompt templates", attr.SlogError(err))
			}
		}
	}

	toolsetDetails, err := mv.DescribeToolset(ctx, logger, dbtx, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(clonedToolset.Slug), &s.toolsetCache, nil)
	if err != nil {
		logger.ErrorContext(ctx, "failed to describe cloned toolset", attr.SlogError(err))
		return nil, oops.E(oops.CodeUnexpected, err, "failed to describe cloned toolset").LogError(ctx, logger)
	}

	if toolsetDetails == nil {
		logger.ErrorContext(ctx, "toolsetDetails is nil after successful describe")
		return nil, oops.E(oops.CodeUnexpected, nil, "toolset details is nil").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save cloned toolset").LogError(ctx, logger)
	}

	logger.InfoContext(ctx, "successfully cloned toolset",
		attr.SlogToolsetSlug(string(payload.Slug)),
		attr.SlogToolsetSlug(clonedToolset.Slug))

	return toolsetDetails, nil
}

const (
	externalOAuthServerSlugMaxLength = 40
	externalOAuthServerSlugAttempts  = 5
)

func generatedExternalOAuthServerSlug(toolsetSlug, randomSuffix string) string {
	suffix := "-oauth"
	if randomSuffix != "" {
		suffix += "-" + randomSuffix
	}

	return toolsetSlug[:min(len(toolsetSlug), externalOAuthServerSlugMaxLength-len(suffix))] + suffix
}

func createGeneratedExternalOAuthServerMetadata(
	ctx context.Context,
	queries *oauthRepo.Queries,
	projectID uuid.UUID,
	toolsetSlug string,
	metadata []byte,
	authorizationServerIssuer pgtype.Text,
) (oauthRepo.ExternalOauthServerMetadatum, error) {
	for attempt := range externalOAuthServerSlugAttempts {
		randomSuffix := ""
		if attempt > 0 {
			var err error
			randomSuffix, err = conv.GenerateRandomSlug(5)
			if err != nil {
				return oauthRepo.ExternalOauthServerMetadatum{}, fmt.Errorf("generate external OAuth server slug suffix: %w", err)
			}
		}

		row, err := queries.CreateGeneratedExternalOAuthServerMetadata(ctx, oauthRepo.CreateGeneratedExternalOAuthServerMetadataParams{
			ProjectID:                 projectID,
			Slug:                      generatedExternalOAuthServerSlug(toolsetSlug, randomSuffix),
			Metadata:                  metadata,
			AuthorizationServerIssuer: authorizationServerIssuer,
		})
		if err == nil {
			return row, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return row, fmt.Errorf("create generated external OAuth server metadata: %w", err)
		}
	}

	return oauthRepo.ExternalOauthServerMetadatum{}, fmt.Errorf("generated external OAuth server slug retries exhausted: %w", pgx.ErrNoRows)
}

// externalOAuthIssuerDiscovery names toolset external OAuth issuer validation
// in issuer discovery telemetry.
const externalOAuthIssuerDiscovery wellknown.IssuerDiscoveryCaller = "toolset_external_oauth"

func prepareExternalOAuthSource(ctx context.Context, logger *slog.Logger, policy *guardian.Policy, metadata any, issuer *string) ([]byte, pgtype.Text, error) {
	nullIssuer := pgtype.Text{String: "", Valid: false}
	if (metadata == nil) == (issuer == nil) {
		return nil, nullIssuer, oops.E(oops.CodeBadRequest, nil, "exactly one of metadata and authorization_server_issuer is required")
	}

	if issuer != nil {
		discovered, err := wellknown.IssuerDiscoverer{
			Caller: externalOAuthIssuerDiscovery,
			Mode:   wellknown.StrictRFC8414DiscoveryMode,
			Client: nil,
			Policy: policy,
			Logger: logger,
		}.Discover(ctx, *issuer)
		if err != nil {
			return nil, nullIssuer, oops.E(oops.CodeBadRequest, err, "invalid authorization server issuer")
		}
		if discovered.Document.AuthorizationEndpoint == "" || discovered.Document.TokenEndpoint == "" {
			return nil, nullIssuer, oops.E(oops.CodeBadRequest, errors.New("authorization server metadata must include authorization_endpoint and token_endpoint"), "invalid authorization server issuer")
		}
		return nil, conv.ToPGText(*issuer), nil
	}

	metadataBytes, err := json.Marshal(metadata)
	if err != nil {
		return nil, nullIssuer, oops.E(oops.CodeBadRequest, err, "invalid metadata format")
	}
	var metadataObject map[string]any
	if err := json.Unmarshal(metadataBytes, &metadataObject); err != nil || metadataObject == nil {
		return nil, nullIssuer, oops.E(oops.CodeBadRequest, err, "external OAuth metadata must be a JSON object")
	}
	return metadataBytes, nullIssuer, nil
}

func (s *Service) AddExternalOAuthServer(ctx context.Context, payload *gen.AddExternalOAuthServerPayload) (*types.Toolset, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if authCtx.AccountType == "free" {
		return nil, oops.E(oops.CodeForbidden, nil, "free accounts cannot add external OAuth servers").LogError(ctx, s.logger)
	}

	existingToolset, err := mv.DescribeToolset(ctx, s.logger, s.db, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(payload.Slug), new(s.toolsetCache.SkipCache()), nil)
	if err != nil {
		return nil, err
	}

	if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDFrom(existingToolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	if existingToolset.McpIsPublic == nil || !*existingToolset.McpIsPublic {
		return nil, oops.E(oops.CodeBadRequest, nil, "private MCP servers cannot have external OAuth servers").LogError(ctx, s.logger)
	}

	if existingToolset.ExternalOauthServer != nil {
		return nil, oops.E(oops.CodeConflict, nil, "external OAuth server already exists").LogError(ctx, s.logger)
	}

	if existingToolset.OauthEnablementMetadata != nil && existingToolset.OauthEnablementMetadata.Oauth2SecurityCount > 1 {
		return nil, oops.E(oops.CodeBadRequest, nil, "multiple OAuth2 security schemes detected").LogError(ctx, s.logger)
	}

	metadataBytes, authorizationServerIssuer, err := prepareExternalOAuthSource(ctx, s.logger, s.policy, payload.ExternalOauthServer.Metadata, payload.ExternalOauthServer.AuthorizationServerIssuer)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing external oauth server configuration").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	tr := s.repo.WithTx(dbtx)

	lockedToolset, err := tr.GetToolsetForUpdate(ctx, repo.GetToolsetForUpdateParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, s.logger)
	}
	hosting, _, err := hostedmcp.LoadServerState(ctx, dbtx, lockedToolset)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load hosted MCP server").LogError(ctx, s.logger)
	}
	if !hosting.Public {
		return nil, oops.E(oops.CodeBadRequest, nil, "private MCP servers cannot have external OAuth servers").LogError(ctx, s.logger)
	}
	if lockedToolset.ExternalOauthServerID.Valid {
		return nil, oops.E(oops.CodeConflict, nil, "external OAuth server already exists").LogError(ctx, s.logger)
	}

	// Create the external OAuth server metadata entry. Generated slugs use a
	// conflict-safe insert so a collision does not abort the transaction.
	oauthQueries := s.oauthRepo.WithTx(dbtx)
	var externalOAuthServer oauthRepo.ExternalOauthServerMetadatum
	if payload.ExternalOauthServer.Slug == nil {
		externalOAuthServer, err = createGeneratedExternalOAuthServerMetadata(
			ctx, oauthQueries, *authCtx.ProjectID, conv.ToLower(payload.Slug), metadataBytes, authorizationServerIssuer,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeConflict, err, "could not generate a unique external OAuth server slug").LogError(ctx, s.logger)
		}
	} else {
		externalOAuthServer, err = oauthQueries.CreateExternalOAuthServerMetadata(ctx, oauthRepo.CreateExternalOAuthServerMetadataParams{
			ProjectID:                 *authCtx.ProjectID,
			Slug:                      conv.ToLower(*payload.ExternalOauthServer.Slug),
			Metadata:                  metadataBytes,
			AuthorizationServerIssuer: authorizationServerIssuer,
		})
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeConflict, err, "external OAuth server slug already exists").LogError(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "failed to create external OAuth server").LogError(ctx, s.logger)
	}

	// Associate it with the toolset
	row, err := tr.UpdateToolsetExternalOAuthServer(ctx, repo.UpdateToolsetExternalOAuthServerParams{
		Slug:                  conv.ToLower(payload.Slug),
		ProjectID:             *authCtx.ProjectID,
		ExternalOauthServerID: uuid.NullUUID{UUID: externalOAuthServer.ID, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeConflict, err, "external OAuth server already exists").LogError(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "failed to associate external OAuth server with toolset").LogError(ctx, s.logger)
	}

	updatedToolset, err := mv.DescribeToolset(ctx, s.logger, dbtx, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(payload.Slug), new(s.toolsetCache.SkipCache()), nil)
	if err != nil {
		return nil, err
	}

	if err := s.audit.LogToolsetAttachExternalOAuth(ctx, dbtx, audit.LogToolsetAttachExternalOAuthEvent{
		OrganizationID:               authCtx.ActiveOrganizationID,
		ProjectID:                    *authCtx.ProjectID,
		Actor:                        urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:             authCtx.Email,
		ActorSlug:                    nil,
		ToolsetURN:                   urn.NewToolset(row.ID),
		ToolsetName:                  existingToolset.Name,
		ToolsetSlug:                  row.Slug,
		ToolsetVersionAfter:          updatedToolset.ToolsetVersion,
		ExternalOAuthServerID:        externalOAuthServer.ID.String(),
		ExternalOAuthServerSlug:      externalOAuthServer.Slug,
		AuthorizationServerIssuerSet: authorizationServerIssuer.Valid,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to log toolset update").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error adding external OAuth server").LogError(ctx, s.logger)
	}

	return updatedToolset, nil
}

func (s *Service) UpdateExternalOAuthServer(ctx context.Context, payload *gen.UpdateExternalOAuthServerPayload) (*types.Toolset, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	toolset, err := s.repo.GetToolset(ctx, repo.GetToolsetParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "failed to get toolset").LogError(ctx, s.logger)
	case !toolset.ExternalOauthServerID.Valid:
		return nil, oops.E(oops.CodeConflict, nil, "external OAuth server is not attached").LogError(ctx, s.logger)
	}
	if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(toolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	metadataBytes, authorizationServerIssuer, err := prepareExternalOAuthSource(ctx, s.logger, s.policy, payload.Metadata, payload.AuthorizationServerIssuer)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing external OAuth server configuration").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	tr := s.repo.WithTx(dbtx)
	lockedToolset, err := tr.GetToolsetForUpdate(ctx, repo.GetToolsetForUpdateParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "failed to get toolset").LogError(ctx, s.logger)
	case !lockedToolset.ExternalOauthServerID.Valid:
		return nil, oops.E(oops.CodeConflict, nil, "external OAuth server is not attached").LogError(ctx, s.logger)
	}
	if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(lockedToolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	externalOAuthServer, err := s.oauthRepo.WithTx(dbtx).UpdateExternalOAuthServerSource(ctx, oauthRepo.UpdateExternalOAuthServerSourceParams{
		Metadata:                  metadataBytes,
		AuthorizationServerIssuer: authorizationServerIssuer,
		ProjectID:                 *authCtx.ProjectID,
		ID:                        lockedToolset.ExternalOauthServerID.UUID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeConflict, err, "external OAuth server is not attached").LogError(ctx, s.logger)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to update external OAuth server").LogError(ctx, s.logger)
	}

	updatedToolset, err := mv.DescribeToolset(ctx, s.logger, dbtx, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(payload.Slug), new(s.toolsetCache.SkipCache()), nil)
	if err != nil {
		return nil, err
	}
	if err := s.audit.LogToolsetUpdateExternalOAuthIssuer(ctx, dbtx, audit.LogToolsetUpdateExternalOAuthIssuerEvent{
		OrganizationID:               authCtx.ActiveOrganizationID,
		ProjectID:                    *authCtx.ProjectID,
		Actor:                        urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:             authCtx.Email,
		ActorSlug:                    nil,
		ToolsetURN:                   urn.NewToolset(lockedToolset.ID),
		ToolsetName:                  lockedToolset.Name,
		ToolsetSlug:                  lockedToolset.Slug,
		ToolsetVersionAfter:          updatedToolset.ToolsetVersion,
		ExternalOAuthServerID:        externalOAuthServer.ID.String(),
		ExternalOAuthServerSlug:      externalOAuthServer.Slug,
		AuthorizationServerIssuerSet: authorizationServerIssuer.Valid,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to log external OAuth server update").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error updating external OAuth server").LogError(ctx, s.logger)
	}

	return updatedToolset, nil
}

func (s *Service) RemoveOAuthServer(ctx context.Context, payload *gen.RemoveOAuthServerPayload) (*types.Toolset, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing oauth server configuration").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	tr := s.repo.WithTx(dbtx)

	// Lock the toolset before reading or changing its OAuth association.
	existingToolset, err := tr.GetToolsetForUpdate(ctx, repo.GetToolsetForUpdateParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "failed to get toolset").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(existingToolset.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	var externalServerID *string
	var externalServerSlug *string

	// Remove external OAuth server metadata if it exists
	if existingToolset.ExternalOauthServerID.Valid {
		externalServerID = new(existingToolset.ExternalOauthServerID.UUID.String())

		row, err := s.oauthRepo.WithTx(dbtx).DeleteExternalOAuthServerMetadata(ctx, oauthRepo.DeleteExternalOAuthServerMetadataParams{
			ProjectID: *authCtx.ProjectID,
			ID:        existingToolset.ExternalOauthServerID.UUID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeUnexpected, err, "failed to delete external OAuth server metadata").LogError(ctx, logger)
		}

		if row.Slug != "" {
			externalServerSlug = &row.Slug
		}
	}

	// Clear OAuth server associations from toolset
	_, err = tr.ClearToolsetOAuthServers(ctx, repo.ClearToolsetOAuthServersParams{
		Slug:      conv.ToLower(payload.Slug),
		ProjectID: *authCtx.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "failed to remove OAuth server from toolset").LogError(ctx, logger)
	}

	toolsetDetails, err := mv.DescribeToolset(ctx, logger, dbtx, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(payload.Slug), new(s.toolsetCache.SkipCache()), nil)
	if err != nil {
		return nil, err
	}

	if externalServerID != nil {
		if err := s.audit.LogToolsetDetachExternalOAuth(ctx, dbtx, audit.LogToolsetDetachExternalOAuthEvent{
			OrganizationID:          authCtx.ActiveOrganizationID,
			ProjectID:               *authCtx.ProjectID,
			Actor:                   urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName:        authCtx.Email,
			ActorSlug:               nil,
			ToolsetURN:              urn.NewToolset(existingToolset.ID),
			ToolsetName:             existingToolset.Name,
			ToolsetSlug:             existingToolset.Slug,
			ToolsetVersionAfter:     toolsetDetails.ToolsetVersion,
			ExternalOAuthServerID:   externalServerID,
			ExternalOAuthServerSlug: externalServerSlug,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "failed to log toolset update").LogError(ctx, logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error removing OAuth server").LogError(ctx, logger)
	}

	return toolsetDetails, nil
}

// createToolsetVersion creates a toolset version using the tool URNs and resource URNs from the payload
// and returns the sources of the tools and resources it adds.
func (s *Service) createToolsetVersion(ctx context.Context, toolUrnStrings []string, resourceUrnStrings []string, toolsetID uuid.UUID, tr *repo.Queries) ([]envattach.ContentSource, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	return createToolsetVersionInTransaction(ctx, s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String())), tr, toolsetID, toolUrnStrings, resourceUrnStrings)
}

// updatePromptTemplates updates the prompt templates for a toolset. NOTE: promptTemplates are NOT tools! These correspond to actual "prompts" in MCP
func (s *Service) updatePromptTemplates(ctx context.Context, dbtx pgx.Tx, projectID uuid.UUID, toolsetID uuid.UUID, promptTemplateNames []string, logger *slog.Logger) error {
	tr := repo.New(dbtx)
	tplr := tplRepo.New(dbtx)

	ptrows, err := tplr.PeekTemplatesByNames(ctx, tplRepo.PeekTemplatesByNamesParams{
		ProjectID: projectID,
		Names:     promptTemplateNames,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error validating prompt templates").LogError(ctx, logger)
	}

	err = tr.ClearToolsetPromptTemplates(ctx, repo.ClearToolsetPromptTemplatesParams{
		ProjectID: projectID,
		ToolsetID: toolsetID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error resetting prompt templates for toolset").LogError(ctx, logger)
	}

	additions := make([]repo.AddToolsetPromptTemplatesParams, 0, len(ptrows))
	for _, ptrow := range ptrows {
		additions = append(additions, repo.AddToolsetPromptTemplatesParams{
			ProjectID:        projectID,
			ToolsetID:        toolsetID,
			PromptHistoryID:  ptrow.HistoryID,
			PromptTemplateID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			PromptName:       ptrow.Name,
		})
	}

	_, err = tr.AddToolsetPromptTemplates(ctx, additions)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error adding prompt templates to toolset").LogError(ctx, logger)
	}

	return nil
}

// InvalidateCacheByTool invalidates cache entries for all toolsets that contain the specified tool in their latest version
func (s *Service) InvalidateCacheByTool(ctx context.Context, toolURN urn.Tool, projectID uuid.UUID) error {
	logger := s.logger.With(attr.SlogProjectID(projectID.String()), attr.SlogToolURN(toolURN.String()))

	dr := deploymentsRepo.New(s.db)

	// Get the latest deployment ID for this project
	deploymentID, err := dr.GetActiveDeploymentID(ctx, projectID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to get latest deployment").LogError(ctx, logger)
	}

	// Look up all toolsets that contain this tool in their latest version
	toolsets, err := s.repo.GetToolsetsByToolURN(ctx, repo.GetToolsetsByToolURNParams{
		ProjectID: projectID,
		ToolUrn:   toolURN.String(),
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to get toolsets by tool URN").LogError(ctx, logger)
	}

	// For each toolset, invalidate its cache entry using the version from the query result
	for _, toolset := range toolsets {
		cacheKey := mv.ToolsetCacheKey(toolset.ID.String(), deploymentID.String(), toolset.LatestVersion)
		if err := s.toolsetCache.DeleteByKey(ctx, cacheKey); err != nil {
			logger.WarnContext(ctx, "failed to invalidate cache entry",
				attr.SlogError(err),
				attr.SlogToolsetID(toolset.ID.String()),
				attr.SlogCacheKey(cacheKey))
		} else {
			logger.InfoContext(ctx, "invalidated toolset cache entry",
				attr.SlogToolsetID(toolset.ID.String()),
				attr.SlogCacheKey(cacheKey))
		}
	}

	return nil
}
