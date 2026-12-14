package mcpmetadata

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/mcp_metadata/server"
	gen "github.com/speakeasy-api/gram/server/gen/mcp_metadata"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	customdomains_repo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/environments/envattach"
	environments_repo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/hostedmcp"
	"github.com/speakeasy-api/gram/server/internal/hostedmcp/hostingstate"
	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	mcpendpoints_repo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata/templatefuncs"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcp_repo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	networkingress_repo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizations_repo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	projects_repo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

//go:embed hosted_page.html.tmpl
var hostedPageTmplData string

//go:embed not_found_page.html.tmpl
var notFoundPageTmplData string

//go:embed hosted_page.js
var hostedPageScriptData []byte

var errToolsetNotFound = errors.New("toolset not found")

type securityMode string

const (
	securityModePublic securityMode = "public"
	securityModeGram   securityMode = "gram"
	securityModeOAuth  securityMode = "oauth"
)

type securityInput struct {
	SystemName  string
	DisplayName string
	Sensitive   bool
}

// speakeasyAIEnvironmentInput is the security input that selects the
// environment of a Speakeasy-key MCP server. Its header keeps the "AI"
// initialism that the generic title-casing in toolconfig.ToHTTPHeader drops.
const speakeasyAIEnvironmentInput = "speakeasy_ai_environment"

// HTTPHeader returns the HTTP header the input is sent as.
func (i securityInput) HTTPHeader() string {
	if i.SystemName == speakeasyAIEnvironmentInput {
		return "Speakeasy-AI-Environment"
	}
	return toolconfig.ToHTTPHeader(i.SystemName)
}

type IDEInstallLinkConfig struct {
	// Required for vscode, cursor
	URL string `json:"url"`
	// Applicable for vscode, cursor
	Headers map[string]string `json:"headers"`
	// Required for vscode
	Name *string `json:"name,omitempty"`
	// Required for vscode ("http" only)
	Type *string `json:"type,omitempty"`
}

type toolInfo struct {
	Name            string
	Description     string
	Title           string
	ReadOnlyHint    bool
	DestructiveHint bool
	IdempotentHint  bool
	OpenWorldHint   bool
	// Tags are the tool's effective filter tags (see toolfilter.EffectiveToolTags).
	// Rendered onto each tool row so the install-page JS can filter the list by
	// the selected scope without re-deriving tags client-side.
	Tags []string
}

// scopeInfo is one selectable filter scope (a single tag) shown as a chip on the
// install page, along with the number of tools that carry that tag.
type scopeInfo struct {
	Tag       string
	ToolCount int
}

// scopeConnection holds the per-scope connection strings the install-page JS
// swaps in when a scope chip is selected. Every value is built server-side from
// the existing Go URL builders so the client performs no URL/encoding logic and
// cannot drift from the runtime ?tags= behavior. The map emitted to the page is
// keyed by tag, with the empty-string key holding the unfiltered defaults.
type scopeConnection struct {
	URL    string       `json:"url"`
	Config string       `json:"config"`
	Cursor template.URL `json:"cursor"`
	VSCode template.URL `json:"vscode"`
}

func applyAnnotations(info *toolInfo, a *types.ToolAnnotations) {
	if a == nil {
		return
	}
	if a.Title != nil {
		info.Title = *a.Title
	}
	if a.ReadOnlyHint != nil {
		info.ReadOnlyHint = *a.ReadOnlyHint
	}
	if a.DestructiveHint != nil {
		info.DestructiveHint = *a.DestructiveHint
	}
	if a.IdempotentHint != nil {
		info.IdempotentHint = *a.IdempotentHint
	}
	if a.OpenWorldHint != nil {
		info.OpenWorldHint = *a.OpenWorldHint
	}
}

type jsonSnippetData struct {
	MCPName        string
	MCPSlug        string
	MCPDescription string
	SecurityInputs []securityInput
	MCPURL         string
	Tools          []toolInfo
}

type hostedPageData struct {
	jsonSnippetData
	// Snippets are the copyable install snippets for the unfiltered MCP URL.
	Snippets          installSnippets
	CursorInstallLink template.URL
	VSCodeInstallLink template.URL
	OrganizationName  string
	PublicPageURL     string
	ScriptURL         string
	LogoAssetURL      string
	DocsURL           string
	DocsText          string
	Instructions      string
	IsPublic          bool
	// IsOAuth is true when the server authenticates via OAuth (proxy, external,
	// or user-session issuer). Drives the OAuth-only install steps (e.g. the
	// Codex `codex mcp login` step).
	IsOAuth bool
	// FilteringEnabled gates the scope chip bar and related UI.
	FilteringEnabled bool
	// Scopes are the selectable filter tags rendered as chips.
	Scopes []scopeInfo
	// ScopeVariantsJSON is a JSON object keyed by tag (empty-string key = the
	// unfiltered default) mapping to that scope's connection strings. It is
	// emitted into a data-* attribute and read by the install-page JS;
	// html/template auto-escapes it in attribute context.
	ScopeVariantsJSON string
}

type Service struct {
	tracer               trace.Tracer
	logger               *slog.Logger
	db                   *pgxpool.Pool
	repo                 *repo.Queries
	toolsetRepo          *toolsets_repo.Queries
	mcpServersRepo       *mcpservers_repo.Queries
	projectsRepo         *projects_repo.Queries
	orgsRepo             *organizations_repo.Queries
	domainsRepo          *customdomains_repo.Queries
	auth                 *auth.Auth
	authz                *authz.Engine
	serverURL            *url.URL
	siteURL              *url.URL
	toolsetCache         cache.TypedCacheObject[mv.ToolsetBaseContents]
	audit                *audit.Logger
	metaInstallAdmission func(context.Context, string) error

	// publicationRequests and publisher refresh plugin packages after a
	// metadata write changes what they render. publisher is nil when GitHub
	// publishing is not configured.
	publicationRequests plugins.PublicationRequests
	publisher           plugins.PluginPublishSignaler

	// Hosted install page script (embedded and served with cache-busting hash)
	installPageScriptHash string
	installPageScriptData []byte
}

var (
	_ gen.Service = (*Service)(nil)
	_ gen.Auther  = (*Service)(nil)
)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	serverURL *url.URL,
	siteURL *url.URL,
	cacheAdapter cache.Cache,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	metaInstallAdmission func(context.Context, string) error,
) *Service {
	logger = logger.With(attr.SlogComponent("mcp_metadata"))

	// Calculate content hash for install page script (for cache busting)
	scriptHash := sha256.Sum256(hostedPageScriptData)
	scriptHashStr := hex.EncodeToString(scriptHash[:])[:8]

	return &Service{
		tracer:         tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/mcpmetadata"),
		logger:         logger,
		db:             db,
		repo:           repo.New(db),
		toolsetRepo:    toolsets_repo.New(db),
		mcpServersRepo: mcpservers_repo.New(db),
		projectsRepo:   projects_repo.New(db),
		orgsRepo:       organizations_repo.New(db),
		domainsRepo:    customdomains_repo.New(db),
		auth:           auth.New(logger, db, sessions, authzEngine),
		authz:          authzEngine,
		serverURL:      serverURL,
		siteURL:        siteURL,
		toolsetCache:   cache.NewTypedObjectCache[mv.ToolsetBaseContents](logger.With(attr.SlogCacheNamespace("toolset")), cacheAdapter, cache.SuffixNone),
		audit:          auditLogger,

		metaInstallAdmission:  metaInstallAdmission,
		publicationRequests:   plugins.PublicationRequests{Enabled: false},
		publisher:             nil,
		installPageScriptHash: scriptHashStr,
		installPageScriptData: hostedPageScriptData,
	}
}

func (s *Service) WithPluginPublication(publicationRequests bool, publisher plugins.PluginPublishSignaler) *Service {
	s.publicationRequests.Enabled = publicationRequests
	s.publisher = publisher
	return s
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
	return s.auth.Authorize(ctx, key, schema)
}

func (s *Service) GetMcpMetadata(ctx context.Context, payload *gen.GetMcpMetadataPayload) (*gen.GetMcpMetadataResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(
		attr.SlogProjectID(authCtx.ProjectID.String()),
		attr.SlogProjectSlug(conv.PtrValOr(authCtx.ProjectSlug, "")),
	)

	backend, err := resolveMetadataBackend(ctx, logger, s.toolsetRepo, s.mcpServersRepo, *authCtx.ProjectID, payload.ToolsetSlug, payload.McpServerID)
	if err != nil {
		return nil, err
	}

	record, err := s.repo.GetMetadataByBackendID(ctx, repo.GetMetadataByBackendIDParams{ProjectID: *authCtx.ProjectID, BackendID: backend.backendID(), ToolsetBackend: backend.toolset != nil})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "no MCP install page metadata for this backend")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "fetch MCP install page metadata").LogError(ctx, logger)
	}

	metadata, err := ToMCPMetadata(ctx, s.repo, record)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "convert metadata").LogError(ctx, logger)
	}
	wrapperID, err := backend.canonicalWrapperID(ctx, s.toolsetRepo, s.mcpServersRepo, *authCtx.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "fetch canonical MCP server").LogError(ctx, logger)
	}
	backend.reportBackendIDs(metadata, wrapperID)

	return &gen.GetMcpMetadataResult{
		Metadata: metadata,
	}, nil
}

func (s *Service) SetMcpMetadata(ctx context.Context, payload *gen.SetMcpMetadataPayload) (*types.McpMetadata, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}

	logger := s.logger.With(
		attr.SlogProjectID(authCtx.ProjectID.String()),
		attr.SlogProjectSlug(conv.PtrValOr(authCtx.ProjectSlug, "")),
	)

	if payload.InstallationOverrideURL != nil && *payload.InstallationOverrideURL != "" {
		if err := validateInstallationOverrideURL(*payload.InstallationOverrideURL); err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid installation override URL: %s", err.Error()).LogWarn(ctx, logger)
		}
	}

	// A user-provided variable is supplied through an MCP-<name> request
	// header (or MCP-<display name>), and the hosted runtime never reads a
	// standard MCP request header such as Mcp-Name as a variable, so such a
	// name could never receive a value.
	for _, config := range payload.EnvironmentConfigs {
		if config == nil || config.ProvidedBy != providedByUser {
			continue
		}
		if httpheaders.IsReservedVariableHeaderName(config.VariableName) {
			return nil, oops.E(oops.CodeBadRequest, nil, "variable name %q is reserved: its %s request header is a standard MCP protocol header", config.VariableName, httpheaders.VariableHeaderName(config.VariableName)).LogWarn(ctx, logger)
		}
		if config.HeaderDisplayName != nil && httpheaders.IsReservedVariableHeaderName(*config.HeaderDisplayName) {
			return nil, oops.E(oops.CodeBadRequest, nil, "header display name %q for variable %q is reserved: its %s request header is a standard MCP protocol header", *config.HeaderDisplayName, config.VariableName, httpheaders.VariableHeaderName(*config.HeaderDisplayName)).LogWarn(ctx, logger)
		}
	}

	// Hosted tool calls resolve variable names case-insensitively, so two
	// settings whose names differ only in case would leave the effective
	// provider to storage order.
	seenVariables := make(map[string]string, len(payload.EnvironmentConfigs))
	for _, config := range payload.EnvironmentConfigs {
		if config == nil {
			continue
		}
		folded := strings.ToLower(config.VariableName)
		if prior, dup := seenVariables[folded]; dup {
			return nil, oops.E(oops.CodeBadRequest, nil, "variable names %q and %q are the same variable: names are case-insensitive", prior, config.VariableName).LogWarn(ctx, logger)
		}
		seenVariables[folded] = config.VariableName
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "access mcp server metadata").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	mcpr := repo.New(dbtx)
	tr := toolsets_repo.New(dbtx)
	msr := mcpservers_repo.New(dbtx)

	backend, err := resolveMetadataBackend(ctx, logger, tr, msr, *authCtx.ProjectID, payload.ToolsetSlug, payload.McpServerID)
	if err != nil {
		return nil, err
	}

	// The same permission mcpServers.update asks for, checked before the save
	// takes any lock so a caller without it cannot contend the backend lock.
	targetWrite := authz.MCPServer(authz.MCPServerIDFrom(backend.grantResourceID()), authz.ProjectIDOf(*authCtx.ProjectID)).Write()
	if err := s.authz.Require(ctx, targetWrite); err != nil {
		return nil, err
	}

	switch {
	case backend.toolset != nil:
		logger = logger.With(
			attr.SlogToolsetID(backend.toolset.ID.String()),
			attr.SlogToolsetSlug(backend.toolset.Slug),
		)
	default:
		logger = logger.With(
			attr.SlogMcpServerID(backend.mcpServer.ID.String()),
		)
	}

	var existing *types.McpMetadata
	if err := mcpr.AcquireMetadataBackendLock(ctx, repo.AcquireMetadataBackendLockParams{ProjectID: *authCtx.ProjectID, BackendID: backend.backendID()}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock MCP server metadata").LogError(ctx, logger)
	}
	wrapperID, err := backend.canonicalWrapperID(ctx, tr, msr, *authCtx.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "fetch canonical MCP server").LogError(ctx, logger)
	}
	if backend.toolset != nil && !wrapperID.Valid {
		return nil, oops.E(oops.CodeBadRequest, nil, hostedmcp.NoServerMessage).LogWarn(ctx, logger)
	}
	var existingRow *repo.McpMetadatum
	row, err := mcpr.LockMetadataByBackendID(ctx, repo.LockMetadataByBackendIDParams{ProjectID: *authCtx.ProjectID, BackendID: backend.backendID(), ToolsetBackend: backend.toolset != nil})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "fetch existing MCP server metadata").LogError(ctx, logger)
	default:
		existingRow = &row
		existing, err = ToMCPMetadata(ctx, mcpr, row)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "convert existing MCP server metadata").LogError(ctx, logger)
		}
	}

	var logoID uuid.NullUUID
	if payload.LogoAssetID != nil {
		parsedLogoID, err := uuid.Parse(*payload.LogoAssetID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid logo asset ID").LogError(ctx, logger)
		}
		logoID = uuid.NullUUID{UUID: parsedLogoID, Valid: true}
	}

	var externalDocURL pgtype.Text
	if payload.ExternalDocumentationURL != nil {
		externalDocURL = conv.ToPGText(*payload.ExternalDocumentationURL)
	}

	var externalDocText pgtype.Text
	if payload.ExternalDocumentationText != nil {
		externalDocText = conv.ToPGText(*payload.ExternalDocumentationText)
	}

	var instructions pgtype.Text
	if payload.Instructions != nil {
		instructions = conv.ToPGText(*payload.Instructions)
	}

	var existingDefaultID uuid.NullUUID
	if existingRow != nil {
		existingDefaultID = existingRow.DefaultEnvironmentID
	}

	var defaultEnvironmentID uuid.NullUUID
	detachingDefault := false
	if payload.DefaultEnvironmentID != nil {
		if backend.mcpServer != nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "default_environment_id is not yet supported for mcp_server-backed install pages").LogError(ctx, logger)
		}

		parsedDefaultEnvironmentID, err := uuid.Parse(*payload.DefaultEnvironmentID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid default environment ID (not a valid UUID)").LogError(ctx, logger)
		}

		defaultEnvironmentID = uuid.NullUUID{UUID: parsedDefaultEnvironmentID, Valid: true}
	} else if existingDefaultID.Valid {
		// Branding/instructions-only edits (EnvironmentConfigs omitted) and
		// mcp_server-keyed edits preserve the stored default environment and its
		// variable-filtering state. Omitting default_environment_id with
		// environment_configs present detaches the stored environment.
		if backend.mcpServer != nil || payload.EnvironmentConfigs == nil {
			defaultEnvironmentID = existingDefaultID
		} else {
			detachingDefault = true
		}
	}

	var installationOverrideURL pgtype.Text
	if payload.InstallationOverrideURL != nil {
		installationOverrideURL = conv.ToPGText(*payload.InstallationOverrideURL)
	}

	envRepo := environments_repo.New(dbtx)
	if detachingDefault {
		linked, lookupErr := envRepo.GetEnvironmentByID(ctx, environments_repo.GetEnvironmentByIDParams{
			ID:        existingDefaultID.UUID,
			ProjectID: *authCtx.ProjectID,
		})
		if err := envattach.AuthorizeUnlink(ctx, logger, s.authz, *authCtx.ProjectID, linked, lookupErr, targetWrite); err != nil {
			return nil, err
		}
	}

	// Any change to the attached default environment or per-variable provider
	// policy can alter which environment supplies a hosted tool's variables, so
	// require attachment authorization on every environment that supplies one.
	// Resubmitting the stored default with the stored policy selects nothing new.
	defaultChanged := defaultEnvironmentID != existingDefaultID
	noDefault := !defaultEnvironmentID.Valid && !existingDefaultID.Valid
	policyChanged := payload.EnvironmentConfigs != nil && !equalVariablePolicies(existing, payload.EnvironmentConfigs, noDefault)
	if defaultChanged || policyChanged {
		authorizedEnvIDs := map[uuid.UUID]struct{}{}
		if defaultEnvironmentID.Valid {
			if _, err := envattach.Authorize(ctx, logger, s.authz, dbtx, *authCtx.ProjectID, toolconfig.ID(defaultEnvironmentID.UUID), targetWrite); err != nil {
				return nil, err
			}
			authorizedEnvIDs[defaultEnvironmentID.UUID] = struct{}{}
		}
		if err := s.authorizeSupplyingEnvironments(ctx, logger, dbtx, tr, envRepo, *authCtx.ProjectID, backend, targetWrite, authorizedEnvIDs); err != nil {
			return nil, err
		}
	}

	result, err := mcpr.UpsertMetadataByMcpServerID(ctx, repo.UpsertMetadataByMcpServerIDParams{
		McpServerID:               backend.backendID(),
		ProjectID:                 *authCtx.ProjectID,
		ExternalDocumentationUrl:  externalDocURL,
		ExternalDocumentationText: externalDocText,
		LogoID:                    logoID,
		Instructions:              instructions,
		DefaultEnvironmentID:      defaultEnvironmentID,
		InstallationOverrideUrl:   installationOverrideURL,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "upsert MCP server metadata").LogError(ctx, logger)
	}

	// Update environment entries
	if payload.EnvironmentConfigs != nil {
		if err := validateEnvironmentConfigNames(existing, payload.EnvironmentConfigs); err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogWarn(ctx, logger)
		}

		// Delete all existing entries
		if err := mcpr.DeleteAllEnvironmentConfigs(ctx, result.ID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "delete existing environment configs").LogError(ctx, logger)
		}

		for _, config := range payload.EnvironmentConfigs {
			var headerDisplayName pgtype.Text
			if config.HeaderDisplayName != nil {
				headerDisplayName = conv.ToPGText(*config.HeaderDisplayName)
			}

			_, err := mcpr.UpsertEnvironmentConfig(ctx, repo.UpsertEnvironmentConfigParams{
				ProjectID:         *authCtx.ProjectID,
				McpMetadataID:     result.ID,
				VariableName:      config.VariableName,
				HeaderDisplayName: headerDisplayName,
				ProvidedBy:        config.ProvidedBy,
			})
			if err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "upsert environment config").LogError(ctx, logger)
			}
		}
	}

	metadata, err := ToMCPMetadata(ctx, mcpr, result)
	if err != nil {
		return nil, err
	}

	packageChanged := payload.EnvironmentConfigs != nil && renderedHeadersChanged(backend, existing, metadata)
	if packageChanged {
		if err := s.requestPluginPublicationForBackend(ctx, dbtx, authCtx, backend); err != nil {
			if failure, ok := errors.AsType[*oops.ShareableError](err); ok {
				return nil, failure
			}
			return nil, oops.E(oops.CodeUnexpected, err, "enqueue MCP metadata plugin publication").LogError(ctx, logger)
		}
	}

	switch {
	case backend.toolset != nil:
		if err := s.audit.LogMCPMetadataUpdate(ctx, dbtx, audit.LogMCPMetadataUpdateEvent{
			OrganizationID: authCtx.ActiveOrganizationID,
			ProjectID:      *authCtx.ProjectID,

			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName: authCtx.Email,
			ActorSlug:        nil,

			ToolsetURN:  urn.NewToolset(backend.toolset.ID),
			ToolsetName: backend.toolset.Name,
			ToolsetSlug: backend.toolset.Slug,

			MCPMetadataSnapshotBefore: existing,
			MCPMetadataSnapshotAfter:  metadata,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "log MCP server metadata update event").LogError(ctx, logger)
		}
	default:
		if err := s.audit.LogMCPMetadataUpdateForMcpServer(ctx, dbtx, audit.LogMCPMetadataUpdateForMcpServerEvent{
			OrganizationID: authCtx.ActiveOrganizationID,
			ProjectID:      *authCtx.ProjectID,

			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName: authCtx.Email,
			ActorSlug:        nil,

			McpServerURN:  urn.NewMcpServer(backend.mcpServer.ID),
			McpServerName: conv.FromPGTextOrEmpty[string](backend.mcpServer.Name),
			McpServerSlug: conv.FromPGTextOrEmpty[string](backend.mcpServer.Slug),

			MCPMetadataSnapshotBefore: existing,
			MCPMetadataSnapshotAfter:  metadata,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "log MCP server metadata update event").LogError(ctx, logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "save MCP server metadata").LogError(ctx, logger)
	}

	if packageChanged {
		s.publishPluginsForBackend(ctx, authCtx, backend)
	}

	backend.reportBackendIDs(metadata, wrapperID)
	return metadata, nil
}

func (s *Service) ExportMcpMetadata(ctx context.Context, payload *gen.ExportMcpMetadataPayload) (*types.McpExport, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	toolset, metadataBackendIDs, err := s.resolveExportToolset(ctx, *authCtx.ProjectID, payload)
	if err != nil {
		return nil, err
	}

	hosting, _, err := hostedmcp.LoadServerState(ctx, s.db, toolset)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to load MCP server").LogError(ctx, s.logger)
	}
	if !hosting.Enabled {
		return nil, oops.E(oops.CodeNotFound, nil, "MCP server not found")
	}

	toolsetDetails, err := mv.DescribeToolset(ctx, s.logger, s.db, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(toolset.Slug), &s.toolsetCache, nil)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to describe toolset").LogError(ctx, s.logger)
	}

	// Load MCP metadata (logo, docs, instructions)
	var logoURL *string
	var docsURL *string
	var instructions *string
	headerDisplayNames := make(map[string]string)
	variableProvidedBy := make(map[string]string)

	var metadataRecord repo.McpMetadatum
	metadataErr := pgx.ErrNoRows
	for _, backendID := range metadataBackendIDs {
		found, findErr := s.repo.GetMetadataByBackendID(ctx, repo.GetMetadataByBackendIDParams{ProjectID: *authCtx.ProjectID, BackendID: backendID, ToolsetBackend: true})
		metadataRecord, metadataErr = found, findErr
		if !errors.Is(metadataErr, pgx.ErrNoRows) {
			break
		}
	}
	if metadataErr == nil {
		if metadataRecord.LogoID.Valid {
			logoURL = new(assets.ServeImageURL(s.serverURL, metadataRecord.LogoID.UUID))
		}
		docsURL = conv.FromPGText[string](metadataRecord.ExternalDocumentationUrl)
		instructions = conv.FromPGText[string](metadataRecord.Instructions)
		if len(metadataRecord.HeaderDisplayNames) > 0 {
			if err := json.Unmarshal(metadataRecord.HeaderDisplayNames, &headerDisplayNames); err != nil {
				s.logger.ErrorContext(ctx, "failed to unmarshal header display names", attr.SlogError(err))
			}
		}

		metadata, err := ToMCPMetadata(ctx, s.repo, metadataRecord)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "failed to convert metadata").LogError(ctx, s.logger)
		}
		for _, config := range metadata.EnvironmentConfigs {
			variableProvidedBy[config.VariableName] = config.ProvidedBy
			if config.HeaderDisplayName != nil {
				headerDisplayNames[config.VariableName] = *config.HeaderDisplayName
			}
		}
	} else if !errors.Is(metadataErr, pgx.ErrNoRows) {
		s.logger.WarnContext(ctx, "failed to load MCP metadata", attr.SlogToolsetID(toolset.ID.String()), attr.SlogError(metadataErr))
	}

	mcpURL, hasAddress, err := s.resolveMCPURL(ctx, toolset, s.serverURL.String())
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to resolve MCP URL").LogError(ctx, s.logger)
	}
	if !hasAddress {
		return nil, oops.E(oops.CodeNotFound, nil, "MCP server has no address")
	}

	// Collect security inputs
	securityMode := s.resolveSecurityMode(&toolset, hosting, nil)
	securityInputs := s.collectEnvironmentVariables(securityMode, toolsetDetails, headerDisplayNames, variableProvidedBy)

	// Build tools list
	exportTools := s.buildExportTools(ctx, toolsetDetails)

	// Build authentication info
	authRequired := len(securityInputs) > 0
	authHeaders := make([]*types.McpExportAuthHeader, 0, len(securityInputs))
	for _, input := range securityInputs {
		authHeaders = append(authHeaders, &types.McpExportAuthHeader{
			Name:        input.HTTPHeader(),
			DisplayName: input.DisplayName,
		})
	}

	return &types.McpExport{
		Name:             toolset.Name,
		Slug:             toolset.Slug,
		Description:      conv.FromPGText[string](toolset.Description),
		ServerURL:        mcpURL,
		DocumentationURL: docsURL,
		LogoURL:          logoURL,
		Instructions:     instructions,
		Tools:            exportTools,
		Authentication: &types.McpExportAuthentication{
			Required: authRequired,
			Headers:  authHeaders,
		},
	}, nil
}

// resolveExportToolset resolves the export target to its backing toolset and
// the ids its metadata may be keyed under, most specific first.
func (s *Service) resolveExportToolset(ctx context.Context, projectID uuid.UUID, payload *gen.ExportMcpMetadataPayload) (toolsets_repo.Toolset, []uuid.UUID, error) {
	mcpSlugProvided := payload.McpSlug != nil && *payload.McpSlug != ""
	mcpServerProvided := payload.McpServerID != nil && *payload.McpServerID != ""

	switch {
	case !mcpSlugProvided && !mcpServerProvided:
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeBadRequest, nil, "mcp_slug or mcp_server_id is required")
	case mcpSlugProvided && mcpServerProvided:
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeBadRequest, nil, "mcp_slug and mcp_server_id are mutually exclusive")
	case mcpSlugProvided:
		mcpSlug := conv.ToLower(string(*payload.McpSlug))
		endpoints, err := mcpendpoints_repo.New(s.db).ListMCPEndpointsByProjectAndSlug(ctx, mcpendpoints_repo.ListMCPEndpointsByProjectAndSlugParams{ProjectID: projectID, Slug: mcpSlug})
		if err != nil {
			return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeUnexpected, err, "failed to fetch MCP endpoint").LogError(ctx, s.logger, attr.SlogToolsetMCPSlug(mcpSlug))
		}
		for _, endpoint := range endpoints {
			if endpoint.McpServerID.Valid {
				return s.resolveExportToolsetByServer(ctx, projectID, endpoint.McpServerID.UUID)
			}
		}
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeNotFound, nil, "MCP server not found")
	}

	serverID, err := uuid.Parse(*payload.McpServerID)
	if err != nil {
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeBadRequest, err, "invalid mcp_server_id (not a valid UUID)")
	}
	return s.resolveExportToolsetByServer(ctx, projectID, serverID)
}

func (s *Service) resolveExportToolsetByServer(ctx context.Context, projectID, serverID uuid.UUID) (toolsets_repo.Toolset, []uuid.UUID, error) {
	server, err := s.mcpServersRepo.GetMCPServerByIDAndProjectID(ctx, mcpservers_repo.GetMCPServerByIDAndProjectIDParams{
		ID:        serverID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeNotFound, err, "MCP server not found")
	case err != nil:
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeUnexpected, err, "failed to fetch MCP server").LogError(ctx, s.logger, attr.SlogMcpServerID(serverID.String()))
	case !isCanonicalWrapper(&server):
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeBadRequest, nil, "export supports canonical toolset-backed MCP servers only")
	}
	toolset, err := s.toolsetRepo.GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{
		ID:        server.ToolsetID.UUID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeNotFound, err, "MCP server not found")
	case err != nil:
		return toolsets_repo.Toolset{}, nil, oops.E(oops.CodeUnexpected, err, "failed to fetch MCP server toolset").LogError(ctx, s.logger, attr.SlogMcpServerID(serverID.String()))
	}
	return toolset, []uuid.UUID{toolset.ID}, nil
}

func (s *Service) buildExportTools(ctx context.Context, toolsetDetails *types.Toolset) []*types.McpExportTool {
	tools := make([]*types.McpExportTool, 0, len(toolsetDetails.Tools))

	for _, toolDesc := range toolsetDetails.Tools {
		baseTool, err := conv.ToBaseTool(toolDesc)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to convert tool to base tool", attr.SlogError(err))
			continue
		}

		// Parse schema from JSON string to any
		var inputSchema any
		if baseTool.Schema != "" {
			if err := json.Unmarshal([]byte(baseTool.Schema), &inputSchema); err != nil {
				s.logger.WarnContext(ctx, "failed to unmarshal tool schema",
					attr.SlogError(err),
					attr.SlogToolName(baseTool.Name))
			}
		}
		if inputSchema == nil {
			inputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
		}

		tools = append(tools, &types.McpExportTool{
			Name:        baseTool.Name,
			Description: baseTool.Description,
			InputSchema: inputSchema,
		})
	}

	return tools
}

// resolvedMetadataBackend identifies the backing record for an install-page
// metadata RPC. Exactly one of toolset or mcpServer is non-nil. The toolset is
// scoped to the caller's project via toolsets.get; the mcp server is scoped via
// the (id, project_id) IDOR check on mcp_servers.get_by_id.
type resolvedMetadataBackend struct {
	toolset *toolsets_repo.Toolset
	// hosting is the toolset's hosting state; set only with toolset.
	hosting   hostingstate.Hosting
	mcpServer *mcpservers_repo.McpServer
}

// backendID matches the row under either key; a canonical wrapper shares its toolset's id.
func (b *resolvedMetadataBackend) backendID() uuid.UUID {
	if b.toolset != nil {
		return b.toolset.ID
	}
	return b.mcpServer.ID
}

// grantResourceID is the id mcp grants name the backend by: the toolset's for
// a hosted backend under either key, the server's own otherwise.
func (b *resolvedMetadataBackend) grantResourceID() string {
	if b.toolset != nil {
		return b.toolset.ID.String()
	}
	if b.mcpServer.ToolsetID.Valid {
		return b.mcpServer.ToolsetID.UUID.String()
	}
	return b.mcpServer.ID.String()
}

// equalVariablePolicies reports whether a save leaves every variable's provider
// as stored. Names compare exactly: the attached-default loader matches them
// exactly, and the hosted provider map folds them. Without a default
// environment before or after the save, "none" and "system" select the same
// sources, so they compare equal.
func equalVariablePolicies(existing *types.McpMetadata, next []*types.McpEnvironmentConfigInput, noDefault bool) bool {
	provider := func(providedBy string) string {
		if noDefault && providedBy == providedByNone {
			return providedBySystem
		}
		return providedBy
	}
	before := map[string]string{}
	if existing != nil {
		for _, cfg := range existing.EnvironmentConfigs {
			if cfg == nil {
				continue
			}
			before[cfg.VariableName] = provider(cfg.ProvidedBy)
		}
	}
	after := map[string]string{}
	for _, cfg := range next {
		if cfg == nil {
			continue
		}
		after[cfg.VariableName] = provider(cfg.ProvidedBy)
	}
	return maps.Equal(before, after)
}

// canonicalWrapperID returns the live canonical wrapper of a hosted backend whose toolset is live.
func (b *resolvedMetadataBackend) canonicalWrapperID(ctx context.Context, tr *toolsets_repo.Queries, msr *mcpservers_repo.Queries, projectID uuid.UUID) (uuid.NullUUID, error) {
	server := b.mcpServer
	if server == nil {
		found, err := msr.GetMCPServerByIDAndProjectID(ctx, mcpservers_repo.GetMCPServerByIDAndProjectIDParams{ID: b.toolset.ID, ProjectID: projectID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
		case err != nil:
			return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, fmt.Errorf("get canonical mcp server: %w", err)
		}
		server = &found
	}
	if !isCanonicalWrapper(server) {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	if b.toolset == nil {
		_, err := tr.GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{ID: server.ID, ProjectID: projectID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
		case err != nil:
			return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, fmt.Errorf("get canonical mcp server toolset: %w", err)
		}
	}
	return uuid.NullUUID{UUID: server.ID, Valid: true}, nil
}

// reportBackendIDs gives a hosted backend's metadata both ids, whichever key its row uses.
func (b *resolvedMetadataBackend) reportBackendIDs(metadata *types.McpMetadata, wrapperID uuid.NullUUID) {
	if b.toolset != nil && metadata.ToolsetID == nil {
		metadata.ToolsetID = new(b.toolset.ID.String())
	}
	if wrapperID.Valid {
		metadata.ToolsetID, metadata.McpServerID = new(wrapperID.UUID.String()), new(wrapperID.UUID.String())
	}
}

func (b *resolvedMetadataBackend) toolsetID() (uuid.UUID, bool) {
	if b.toolset != nil {
		return b.toolset.ID, true
	}
	if b.mcpServer != nil && b.mcpServer.ToolsetID.Valid {
		return b.mcpServer.ToolsetID.UUID, true
	}
	return uuid.Nil, false
}

// authorizeSupplyingEnvironments requires attachment authorization on every
// environment that can supply variables to the backend's hosted calls besides
// the metadata default: the toolset's linked environment and its sources'
// linked environments, the toolset's default environment, the environment on
// each MCP server that serves the toolset, and the environment each assistant
// binds to those servers. Variable settings belong to the toolset, so they
// filter calls through all of these.
func (s *Service) authorizeSupplyingEnvironments(
	ctx context.Context,
	logger *slog.Logger,
	dbtx pgx.Tx,
	tr *toolsets_repo.Queries,
	envRepo *environments_repo.Queries,
	projectID uuid.UUID,
	backend *resolvedMetadataBackend,
	targetWrite authz.Check,
	authorized map[uuid.UUID]struct{},
) error {
	toolsetID, ok := backend.toolsetID()
	if !ok {
		return nil
	}

	authorizeEnv := func(envID uuid.UUID) error {
		if _, seen := authorized[envID]; seen {
			return nil
		}
		if _, err := envattach.Authorize(ctx, logger, s.authz, dbtx, projectID, toolconfig.ID(envID), targetWrite); err != nil {
			return err
		}
		authorized[envID] = struct{}{}
		return nil
	}

	toolsetEnv, err := envRepo.GetEnvironmentForToolset(ctx, environments_repo.GetEnvironmentForToolsetParams{
		ToolsetID: toolsetID,
		ProjectID: projectID,
	})
	switch {
	case err == nil:
		if err := authorizeEnv(toolsetEnv.ID); err != nil {
			return err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeUnexpected, err, "fetch linked toolset environment").LogError(ctx, logger)
	}

	servingEnvIDs, err := envRepo.ListServingEnvironmentIDsForToolset(ctx, environments_repo.ListServingEnvironmentIDsForToolsetParams{
		ToolsetID: toolsetID,
		ProjectID: projectID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list environments serving toolset").LogError(ctx, logger)
	}
	for _, envID := range servingEnvIDs {
		if err := authorizeEnv(envID); err != nil {
			return err
		}
	}

	version, err := tr.GetLatestToolsetVersion(ctx, toolsetID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "fetch toolset version for environment authorization").LogError(ctx, logger)
	}

	type sourceKey struct {
		kind string
		slug string
	}
	sources := map[sourceKey]struct{}{}
	for _, toolURN := range version.ToolUrns {
		sources[sourceKey{kind: string(toolURN.Kind), slug: toolURN.Source}] = struct{}{}
	}
	for _, resourceURN := range version.ResourceUrns {
		sources[sourceKey{kind: string(resourceURN.Kind), slug: resourceURN.Source}] = struct{}{}
	}

	for src := range sources {
		sourceEnv, err := envRepo.GetEnvironmentForSource(ctx, environments_repo.GetEnvironmentForSourceParams{
			SourceKind: src.kind,
			SourceSlug: src.slug,
			ProjectID:  projectID,
		})
		switch {
		case err == nil:
			if err := authorizeEnv(sourceEnv.ID); err != nil {
				return err
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return oops.E(oops.CodeUnexpected, err, "fetch linked source environment").LogError(ctx, logger)
		}
	}

	return nil
}

func isCanonicalWrapper(server *mcpservers_repo.McpServer) bool {
	return server.ToolsetID.Valid && server.ToolsetID.UUID == server.ID
}

// resolveMetadataBackend validates the XOR shape on the payload, performs the
// project-scoped lookup that doubles as the IDOR check, and returns the
// resolved backend. The toolset/mcpServer queries are passed through so the
// caller can run either against the service pool or a transaction.
func resolveMetadataBackend(
	ctx context.Context,
	logger *slog.Logger,
	toolsetQueries *toolsets_repo.Queries,
	mcpServerQueries *mcpservers_repo.Queries,
	projectID uuid.UUID,
	toolsetSlug *types.Slug,
	mcpServerID *string,
) (*resolvedMetadataBackend, error) {
	toolsetProvided := toolsetSlug != nil && *toolsetSlug != ""
	mcpServerProvided := mcpServerID != nil && *mcpServerID != ""

	switch {
	case !toolsetProvided && !mcpServerProvided:
		return nil, oops.E(oops.CodeBadRequest, nil, "toolset_slug or mcp_server_id is required").LogError(ctx, logger)
	case toolsetProvided:
		slug := conv.ToLower(string(*toolsetSlug))
		toolset, err := toolsetQueries.GetToolset(ctx, toolsets_repo.GetToolsetParams{
			Slug:      slug,
			ProjectID: projectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, oops.E(oops.CodeBadRequest, err, "toolset not found").LogError(ctx, logger, attr.SlogToolsetSlug(slug))
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "fetch toolset").LogError(ctx, logger, attr.SlogToolsetSlug(slug))
		}
		// A read-modify-write echoes the mcp_server_id of a server-keyed row: its canonical wrapper shares the toolset's id.
		if mcpServerProvided {
			if parsedID, err := uuid.Parse(*mcpServerID); err != nil || parsedID != toolset.ID {
				return nil, oops.E(oops.CodeBadRequest, err, "toolset_slug and mcp_server_id are mutually exclusive").LogError(ctx, logger)
			}
		}
		wrapper, err := mcpServerQueries.GetMCPServerByIDAndProjectID(ctx, mcpservers_repo.GetMCPServerByIDAndProjectIDParams{ID: toolset.ID, ProjectID: projectID})
		var hosting hostingstate.Hosting
		switch {
		case err == nil:
			hosting = hostedmcp.ServerHosting(toolset, &wrapper)
		case errors.Is(err, pgx.ErrNoRows):
			hosting = hostedmcp.ServerHosting(toolset, nil)
		default:
			return nil, oops.E(oops.CodeUnexpected, err, "fetch toolset mcp server").LogError(ctx, logger, attr.SlogToolsetSlug(slug))
		}
		return &resolvedMetadataBackend{toolset: &toolset, hosting: hosting, mcpServer: nil}, nil
	default:
		parsedID, err := uuid.Parse(*mcpServerID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp_server_id (not a valid UUID)").LogError(ctx, logger)
		}
		server, err := mcpServerQueries.GetMCPServerByIDAndProjectID(ctx, mcpservers_repo.GetMCPServerByIDAndProjectIDParams{
			ID:        parsedID,
			ProjectID: projectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, oops.E(oops.CodeBadRequest, err, "mcp server not found").LogError(ctx, logger, attr.SlogMcpServerID(parsedID.String()))
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "fetch mcp server").LogError(ctx, logger, attr.SlogMcpServerID(parsedID.String()))
		}
		return &resolvedMetadataBackend{toolset: nil, hosting: hostingstate.NotHosted(), mcpServer: &server}, nil
	}
}

func ToMCPMetadata(ctx context.Context, queries *repo.Queries, record repo.McpMetadatum) (*types.McpMetadata, error) {
	// Parse header display names from JSONB (deprecated field)
	headerDisplayNames := make(map[string]string)
	if len(record.HeaderDisplayNames) > 0 {
		_ = json.Unmarshal(record.HeaderDisplayNames, &headerDisplayNames)
	}

	// Fetch environment entries from the new table
	envEntries, err := queries.ListEnvironmentConfigs(ctx, record.ID)
	if err != nil {
		return nil, fmt.Errorf("list environment entries: %w", err)
	}

	// Create a map of existing entries by variable name
	existingEntries := make(map[string]repo.McpEnvironmentConfig)
	for _, entry := range envEntries {
		existingEntries[entry.VariableName] = entry
	}

	// Merge: start with entries from the new table, then add any from deprecated column that don't exist
	environmentConfigs := make([]*types.McpEnvironmentConfig, 0, len(envEntries)+len(headerDisplayNames))

	// Add all entries from the new table
	for _, entry := range envEntries {
		// Use header_display_name from the new table if set, otherwise check deprecated column
		var headerDisplayName *string
		if displayName := conv.FromPGText[string](entry.HeaderDisplayName); displayName != nil {
			headerDisplayName = displayName
		} else if deprecatedName, ok := headerDisplayNames[entry.VariableName]; ok {
			headerDisplayName = &deprecatedName
		}

		apiEntry := &types.McpEnvironmentConfig{
			ID:                entry.ID.String(),
			VariableName:      entry.VariableName,
			HeaderDisplayName: headerDisplayName,
			ProvidedBy:        entry.ProvidedBy,
			CreatedAt:         entry.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:         entry.UpdatedAt.Time.Format(time.RFC3339),
		}

		environmentConfigs = append(environmentConfigs, apiEntry)
	}

	// Add entries that only exist in the deprecated column (for backwards compatibility)
	for varName, displayName := range headerDisplayNames {
		if _, exists := existingEntries[varName]; !exists {
			// Create a synthetic entry for backwards compatibility
			apiEntry := &types.McpEnvironmentConfig{
				ID:                uuid.Nil.String(), // No ID since it's not in the new table
				VariableName:      varName,
				HeaderDisplayName: &displayName,
				ProvidedBy:        "user", // Default to user-provided
				CreatedAt:         record.CreatedAt.Time.Format(time.RFC3339),
				UpdatedAt:         record.UpdatedAt.Time.Format(time.RFC3339),
			}
			environmentConfigs = append(environmentConfigs, apiEntry)
		}
	}

	metadata := &types.McpMetadata{
		ID:                        record.ID.String(),
		ToolsetID:                 nil,
		McpServerID:               new(record.McpServerID.String()),
		CreatedAt:                 record.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:                 record.UpdatedAt.Time.Format(time.RFC3339),
		ExternalDocumentationURL:  conv.FromPGText[string](record.ExternalDocumentationUrl),
		ExternalDocumentationText: conv.FromPGText[string](record.ExternalDocumentationText),
		LogoAssetID:               conv.FromNullableUUID(record.LogoID),
		Instructions:              conv.FromPGText[string](record.Instructions),
		DefaultEnvironmentID:      conv.FromNullableUUID(record.DefaultEnvironmentID),
		InstallationOverrideURL:   conv.FromPGText[string](record.InstallationOverrideUrl),
		EnvironmentConfigs:        environmentConfigs,
	}
	return metadata, nil
}

func buildCursorInstallURL(toolsetName, mcpURL string, inputs []securityInput) (string, error) {
	config := IDEInstallLinkConfig{
		URL:     mcpURL,
		Headers: map[string]string{},
		Name:    nil,
		Type:    nil,
	}

	for _, input := range inputs {
		headerKey := input.HTTPHeader()
		config.Headers[headerKey] = fmt.Sprintf("{{%s}}", input.DisplayName)
	}

	configBytes, err := json.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("failed to marshal config: %w", err)
	}

	u := &url.URL{
		Scheme: "cursor",
		Host:   "anysphere.cursor-deeplink",
		Path:   "/mcp/install",
		RawQuery: url.Values{
			"name":   {toolsetName},
			"config": {base64.StdEncoding.EncodeToString(configBytes)},
		}.Encode(),
	}
	return u.String(), nil
}

func buildVSCodeInstallURL(toolsetName, mcpURL string, inputs []securityInput) (string, error) {
	config := IDEInstallLinkConfig{
		Name:    &toolsetName,
		Type:    new("http"),
		URL:     mcpURL,
		Headers: map[string]string{},
	}

	for _, input := range inputs {
		headerKey := input.HTTPHeader()
		config.Headers[headerKey] = fmt.Sprintf("your-%s-value", input.DisplayName)
	}

	configBytes, err := json.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("failed to marshal config: %w", err)
	}

	u := &url.URL{
		Scheme: "vscode",
		Opaque: "mcp/install?" + url.QueryEscape(string(configBytes)),
	}
	return u.String(), nil
}

// appendTagsQuery returns mcpURL with a ?tags=<tag> query parameter added. The
// install-page MCP URLs are clean (no existing query), so this encodes the
// single selected tag the same way the runtime ?tags= filter expects.
func appendTagsQuery(mcpURL, tag string) string {
	u, err := url.Parse(mcpURL)
	if err != nil {
		return mcpURL + "?tags=" + url.QueryEscape(tag)
	}
	q := u.Query()
	q.Set("tags", tag)
	u.RawQuery = q.Encode()
	return u.String()
}

// installContext is the resolved subject of an install-page request, reached
// through mcp_endpoints. For an mcp_server with toolset_id set, toolset is also
// non-nil and drives the toolset-flavored rendering path. mcpEndpoint supplies
// the public install URL.
type installContext struct {
	toolset        *toolsets_repo.Toolset
	mcpServer      *mcpservers_repo.McpServer
	metaServer     *metamcp_repo.MetaMcpServer
	mcpEndpoint    *mcpendpoints_repo.McpEndpoint
	organization   organizations_repo.OrganizationMetadatum
	mcpURLOverride string
	// selected is true when the request named a namespace (?network=private
	// or ?domain=), which needs the visitor's organization.
	selected bool
}

// isPublic reports whether the mcp_servers row is public. Gateways are never
// public.
func (ic *installContext) isPublic() bool {
	return ic.mcpServer != nil && ic.mcpServer.Visibility == mcpservers.VisibilityPublic
}

// organizationID returns the organization that owns the install. Toolsets
// carry it directly; mcp_servers go through the owning project.
func (ic *installContext) organizationID() string {
	return ic.organization.ID
}

// serverReadChecks returns the checks the management API applies to read the
// install target: project:read on its project, and mcp:read on the server's
// grant id (its toolset for a hosted server) for an mcp_server, or on the
// gateway itself, as metaMcp.getMetaMcpServer asks. It returns nil when the
// install target has neither.
func (ic *installContext) serverReadChecks() []authz.Check {
	switch {
	case ic.mcpServer != nil:
		grantID := ic.mcpServer.ID
		if ic.mcpServer.ToolsetID.Valid {
			grantID = ic.mcpServer.ToolsetID.UUID
		}
		project := authz.ProjectIDOf(ic.mcpServer.ProjectID)
		return []authz.Check{
			authz.Project(project).Read(),
			authz.MCPServer(authz.MCPServerIDOf(grantID), project).Read(),
		}
	case ic.metaServer != nil:
		project := authz.ProjectIDOf(ic.metaServer.ProjectID)
		return []authz.Check{
			authz.Project(project).Read(),
			authz.MCPServer(authz.MCPServerIDOf(ic.metaServer.ID), project).Read(),
		}
	default:
		return nil
	}
}

// installationOverrideURLChars is the character set an override may use:
// printable ASCII other than space and backslash, with every "%" starting a
// two-digit hex escape. Non-ASCII hosts and paths are written in their
// punycode and percent-encoded forms.
var installationOverrideURLChars = regexp.MustCompile(`^(?:[!-$&-\[\]-~]|%[0-9A-Fa-f]{2})+$`)

// installationOverrideURLPrefix matches the scheme and authority of an
// override: https, a DNS host name whose last label starts with a letter (so
// no IP literal, userinfo or escape), and an optional port.
var installationOverrideURLPrefix = regexp.MustCompile(`^[Hh][Tt][Tt][Pp][Ss]://(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?::([0-9]{1,5}))?(?:[/?#]|$)`)

// validateInstallationOverrideURL accepts an install page override only as an
// https URL on a DNS host name with a port of at most 65535. The dashboard
// applies the same two patterns (installationOverrideUrl.ts), so both sides
// accept the same values without depending on either URL parser. The install
// page redirects to the validated string as stored.
func validateInstallationOverrideURL(raw string) error {
	if !installationOverrideURLChars.MatchString(raw) {
		return errors.New("the URL must use printable ASCII characters without spaces or backslashes, and valid percent escapes")
	}
	prefix := installationOverrideURLPrefix.FindStringSubmatch(raw)
	if prefix == nil {
		return errors.New("the URL must start with https:// followed by a host name")
	}
	if port := prefix[1]; port != "" {
		if n, err := strconv.Atoi(port); err != nil || n > 65535 {
			return errors.New("the URL port must be at most 65535")
		}
	}
	if _, err := url.Parse(raw); err != nil {
		return errors.New("the URL could not be parsed")
	}
	return nil
}

func (s *Service) ServeInstallPage(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	// The same URL answers differently per session, so no answer is cached.
	w.Header().Set("Cache-Control", "no-store")

	mcpSlug := chi.URLParam(r, "mcpSlug")
	if mcpSlug == "" {
		return oops.E(oops.CodeBadRequest, nil, "an mcp slug must be provided").LogError(ctx, s.logger)
	}

	// A failed check is an error only where a session is needed.
	ctx, authCtx, sessionErr := s.authorizeSession(ctx)

	network := r.URL.Query().Get("network")
	if network != "" && network != "private" {
		return oops.E(oops.CodeBadRequest, nil, "unsupported install page network")
	}
	privateNetworkInstall := network == "private"
	// Set by dashboard links: resolve the slug on the signed-in org's custom
	// domain. The value is that domain's ID, or "custom" in links made before
	// the ID was carried.
	domainSelector := r.URL.Query().Get("domain")
	orgDomainInstall := !privateNetworkInstall && domainSelector != "" && customdomains.FromContext(ctx) == nil
	var expectedDomainID uuid.NullUUID
	validDomainSelector := true
	if orgDomainInstall && domainSelector != customDomainSelector {
		id, parseErr := uuid.Parse(domainSelector)
		validDomainSelector = parseErr == nil && id.String() == domainSelector
		expectedDomainID = uuid.NullUUID{UUID: id, Valid: validDomainSelector}
	}

	// Both selectors resolve the slug within the visitor's organization.
	if privateNetworkInstall || orgDomainInstall {
		if authCtx == nil {
			return s.requireSignIn(w, r, mcpSlug, sessionErr)
		}
		// Login cannot give a signed-in visitor an organization; redirecting would loop.
		if authCtx.ActiveOrganizationID == "" {
			return s.serveNotFoundPage(w, mcpSlug)
		}
		// A selector resolves within the visitor's organization, so on a custom
		// domain it is only answered for the organization that owns the domain.
		if domain := customdomains.FromContext(ctx); domain != nil && domain.OrganizationID != authCtx.ActiveOrganizationID {
			s.logger.InfoContext(ctx, "serving not found page: custom domain belongs to another organization", attr.SlogToolsetMCPSlug(mcpSlug))
			return s.serveNotFoundPage(w, mcpSlug)
		}
	}
	if !validDomainSelector {
		s.logger.InfoContext(ctx, "serving not found page: malformed custom domain selector", attr.SlogToolsetMCPSlug(mcpSlug))
		return s.serveNotFoundPage(w, mcpSlug)
	}

	var ic *installContext
	var err error
	if privateNetworkInstall {
		if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
			return err
		}
		ic, err = s.resolvePrivateInstallContext(ctx, mcpSlug, authCtx.ActiveOrganizationID)
	} else if orgDomainInstall {
		ic, err = s.resolveOrgCustomDomainInstallContext(ctx, mcpSlug, authCtx.ActiveOrganizationID, expectedDomainID)
	} else {
		ic, err = s.resolveInstallContext(ctx, mcpSlug)
	}
	switch {
	case errors.Is(err, errToolsetNotFound):
		s.logger.InfoContext(ctx, "install target not resolved", attr.SlogToolsetMCPSlug(mcpSlug), attr.SlogError(err))
		// Signed out, a missing server looks like a private one.
		if authCtx == nil {
			return s.requireSignIn(w, r, mcpSlug, sessionErr)
		}
		return s.serveNotFoundPage(w, mcpSlug)
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "load mcp server").LogError(ctx, s.logger, attr.SlogToolsetMCPSlug(mcpSlug))
	}
	ic.selected = privateNetworkInstall || orgDomainInstall

	// A public server's page is open to everyone. Other pages require the
	// visitor's active organization to own the server.
	if !ic.isPublic() {
		if authCtx == nil {
			return s.requireSignIn(w, r, mcpSlug, sessionErr)
		}
		// A session presented on a custom domain follows the rule its links do:
		// the page is for the organization that owns the domain.
		if domain := customdomains.FromContext(ctx); domain != nil && domain.OrganizationID != authCtx.ActiveOrganizationID {
			s.logger.InfoContext(ctx, "serving not found page: custom domain belongs to another organization", attr.SlogToolsetMCPSlug(mcpSlug))
			return s.serveNotFoundPage(w, mcpSlug)
		}
		// Ought one to check if the user has access to the organization rather than just if the org is active?
		if authCtx.ActiveOrganizationID != ic.organizationID() {
			s.logger.InfoContext(ctx, "serving not found page: wrong org", attr.SlogToolsetMCPSlug(mcpSlug))
			return s.serveNotFoundPage(w, mcpSlug)
		}

		// The same grants the management API asks for to read this server.
		readChecks := ic.serverReadChecks()
		if len(readChecks) == 0 {
			s.logger.InfoContext(ctx, "serving not found page: install target has no server", attr.SlogToolsetMCPSlug(mcpSlug))
			return s.serveNotFoundPage(w, mcpSlug)
		}
		if err := s.authz.Require(ctx, readChecks...); err != nil {
			if shareable, isShareable := errors.AsType[*oops.ShareableError](err); isShareable && (shareable.Code == oops.CodeForbidden || shareable.Code == oops.CodeUnauthorized) {
				s.logger.InfoContext(ctx, "serving not found page: no read grant on server", attr.SlogToolsetMCPSlug(mcpSlug))
				return s.serveNotFoundPage(w, mcpSlug)
			}
			return err
		}
	} else if sessionErr != nil {
		s.logger.WarnContext(ctx, "serving public install page without a session check", attr.SlogToolsetMCPSlug(mcpSlug), attr.SlogError(sessionErr))
	}

	// Load metadata from the server's row, falling back to the backing
	// toolset's canonical wrapper row.
	metadataRecord, metadataErr := s.loadInstallPageMetadata(ctx, ic)
	if metadataErr != nil && !errors.Is(metadataErr, pgx.ErrNoRows) {
		s.logger.WarnContext(ctx, "load mcp install page metadata",
			attr.SlogToolsetMCPSlug(mcpSlug),
			attr.SlogError(metadataErr))
	}

	// Private installs must keep using the authenticated Speakeasy-hosted renderer:
	// an external override cannot securely derive the live organization ingress.
	if !privateNetworkInstall && metadataRecord != nil {
		if overrideURL := conv.FromPGText[string](metadataRecord.InstallationOverrideUrl); overrideURL != nil && *overrideURL != "" {
			// A stored value that fails the check renders the default page.
			err := validateInstallationOverrideURL(*overrideURL)
			if err == nil {
				http.Redirect(w, r, *overrideURL, http.StatusFound)
				return nil
			}
			s.logger.WarnContext(ctx, "ignoring invalid installation override URL", attr.SlogToolsetMCPSlug(mcpSlug), attr.SlogError(err))
		}
	}

	switch {
	case ic.toolset != nil:
		return s.renderToolsetInstallPage(ctx, w, ic, mcpSlug, metadataRecord)
	case ic.metaServer != nil:
		return s.renderMetaMcpInstallPage(ctx, w, ic)
	default:
		return s.renderRemoteMcpInstallPage(ctx, w, ic, metadataRecord)
	}
}

// requireSignIn answers a visitor without a usable session on a page that
// needs one. A session that could not be checked is an error; otherwise the
// visitor is sent to sign in.
func (s *Service) requireSignIn(w http.ResponseWriter, r *http.Request, mcpSlug string, sessionErr error) error {
	if sessionErr != nil {
		return sessionErr
	}
	if s.serverURL == nil {
		s.logger.InfoContext(r.Context(), "serving not found page: serverURL is nil", attr.SlogToolsetMCPSlug(mcpSlug))
		return s.serveNotFoundPage(w, mcpSlug)
	}
	// The dashboard reloads the page after login only for the /install form;
	// a bare MCP URL would route as an org slug.
	http.Redirect(w, r, s.loginRedirectURL(r, "/mcp/"+url.PathEscape(mcpSlug)+"/install"), http.StatusFound)
	return nil
}

// customDomainSelector is the domain query value of install links that name
// no particular custom domain.
const customDomainSelector = "custom"

// authorizeSession authenticates the visitor's dashboard session. It returns
// no auth context and no error when there is no session or it has expired, so
// the caller can send the visitor to sign in; any other failure is an error.
func (s *Service) authorizeSession(ctx context.Context) (context.Context, *contextvalues.AuthContext, error) {
	// A session already validated for this request is not authenticated again.
	if contextvalues.HasValidatedGramSession(ctx) {
		authCtx, _ := contextvalues.GetAuthContext(ctx)
		return ctx, authCtx, nil
	}

	sessionToken, _ := contextvalues.GetSessionTokenFromContext(ctx)
	if sessionToken == "" {
		return ctx, nil, nil
	}
	authorized, err := s.auth.Authorize(ctx, sessionToken, &security.APIKeyScheme{
		Name:           constants.SessionSecurityScheme,
		Scopes:         []string{},
		RequiredScopes: []string{},
	})
	if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code == oops.CodeUnauthorized {
		return ctx, nil, nil
	}
	if err != nil {
		return ctx, nil, fmt.Errorf("authorize install page session: %w", err)
	}

	authCtx, ok := contextvalues.GetAuthContext(authorized)
	if !ok || authCtx == nil || authCtx.UserID == "" {
		return ctx, nil, nil
	}
	return authorized, authCtx, nil
}

// loginRedirectURL returns the dashboard login URL that brings the visitor back
// to returnPath with the request's query. It stays on the platform host the
// request arrived on, because the session cookie is host-only. The return
// target is a path, never an absolute URL, so it cannot send the visitor to
// another origin.
func (s *Service) loginRedirectURL(r *http.Request, returnPath string) string {
	loginURL := s.siteURL.JoinPath("login")
	if base, err := url.Parse(requestorigin.PlatformHostBaseURL(r.Context(), s.serverURL.String(), s.siteURL.String())); err == nil {
		loginURL = base.JoinPath("login")
	}
	redirect := url.URL{Path: returnPath, RawQuery: r.URL.RawQuery}
	if domain := customdomains.FromContext(r.Context()); domain != nil {
		// The slug only exists on the custom domain the visitor is leaving.
		redirectQuery := redirect.Query()
		redirectQuery.Set("domain", domain.DomainID.String())
		redirect.RawQuery = redirectQuery.Encode()
	}
	query := loginURL.Query()
	query.Set("redirect", redirect.RequestURI())
	loginURL.RawQuery = query.Encode()
	return loginURL.String()
}

func (s *Service) resolvePrivateInstallContext(ctx context.Context, mcpSlug, organizationID string) (*installContext, error) {
	ingress, err := networkingress_repo.New(s.db).GetNetworkIngressByOrganization(ctx, organizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: private network ingress is unavailable", errToolsetNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("load private network ingress: %w", err)
	}
	if !ingress.Enabled || ingress.Deleted || ingress.Status != "online" || !ingress.DnsName.Valid || ingress.DnsName.String == "" {
		return nil, fmt.Errorf("%w: private network ingress is unavailable", errToolsetNotFound)
	}

	result, err := mcpendpoints.Resolve(ctx, s.db, s.logger, mcpendpoints.ResolutionInput{
		Slug:                 mcpSlug,
		NamespaceKind:        mcpendpoints.NamespaceKind(ingress.EndpointNamespaceKind),
		CustomDomainID:       ingress.CustomDomainID,
		ExpectedOrganization: organizationID,
		Surface:              networkaccess.SurfacePrivate,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve private mcp endpoint: %w", err)
	}
	if !result.Found || !result.Allowed || result.Endpoint == nil {
		return nil, fmt.Errorf("%w: endpoint is unavailable on the private network", errToolsetNotFound)
	}

	var bridgeToolset *toolsets_repo.Toolset
	if result.Server != nil && result.Server.ToolsetID.Valid {
		toolset, loadErr := s.toolsetRepo.GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{ID: result.Server.ToolsetID.UUID, ProjectID: result.Server.ProjectID})
		if loadErr != nil && !errors.Is(loadErr, pgx.ErrNoRows) {
			return nil, fmt.Errorf("load toolset for private mcp_server: %w", loadErr)
		}
		if loadErr == nil {
			bridgeToolset = &toolset
		}
	}

	var org organizations_repo.OrganizationMetadatum
	if result.MetaServer != nil {
		if err := s.requireMetaInstallAdmission(ctx, result.Mode, result.MetaServer.OrganizationID); err != nil {
			return nil, err
		}
		org, err = s.orgsRepo.GetOrganizationMetadata(ctx, result.MetaServer.OrganizationID)
	} else {
		org, err = s.lookupInstallOrganization(ctx, bridgeToolset, result.Server)
	}
	if err != nil {
		return nil, err
	}

	return &installContext{
		toolset:        bridgeToolset,
		mcpServer:      result.Server,
		metaServer:     result.MetaServer,
		mcpEndpoint:    result.Endpoint,
		organization:   org,
		mcpURLOverride: "https://" + ingress.DnsName.String + "/mcp/" + url.PathEscape(result.Endpoint.Slug),
		selected:       false,
	}, nil
}

// resolveInstallContext resolves the slug through mcp_endpoints → mcp_server.
// A miss and a policy denial are both not found.
func (s *Service) resolveInstallContext(ctx context.Context, mcpSlug string) (*installContext, error) {
	endpoint, server, metaServer, err := mcpendpoints.BySlugAndCustomDomain(ctx, s.db, s.logger, mcpSlug)
	switch {
	case mcpendpoints.IsAddressMiss(err):
		return nil, fmt.Errorf("%w: no endpoint holds the slug", errToolsetNotFound)
	case mcpendpoints.IsPolicyDenied(err):
		return nil, fmt.Errorf("%w: endpoint is not available on this network surface", errToolsetNotFound)
	case err != nil:
		return nil, fmt.Errorf("resolve mcp endpoint: %w", err)
	default:
		return s.endpointInstallContext(ctx, endpoint, server, metaServer, "")
	}
}

// resolveOrgCustomDomainInstallContext resolves mcpSlug on the organization's
// custom domain for a page opened on the platform host. A valid
// expectedDomainID must name that domain.
func (s *Service) resolveOrgCustomDomainInstallContext(ctx context.Context, mcpSlug, organizationID string, expectedDomainID uuid.NullUUID) (*installContext, error) {
	domain, err := s.domainsRepo.GetCustomDomainByOrganization(ctx, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, fmt.Errorf("%w: organization has no custom domain", errToolsetNotFound)
	case err != nil:
		return nil, fmt.Errorf("load organization custom domain: %w", err)
	}
	if !domain.Verified || !domain.Activated {
		return nil, fmt.Errorf("%w: custom domain is not active", errToolsetNotFound)
	}
	if expectedDomainID.Valid && expectedDomainID.UUID != domain.ID {
		return nil, fmt.Errorf("%w: link names another custom domain", errToolsetNotFound)
	}
	result, err := mcpendpoints.Resolve(ctx, s.db, s.logger, mcpendpoints.ResolutionInput{
		Slug:                 mcpSlug,
		NamespaceKind:        mcpendpoints.NamespaceCustomDomain,
		CustomDomainID:       uuid.NullUUID{UUID: domain.ID, Valid: true},
		ExpectedOrganization: organizationID,
		Surface:              networkaccess.SurfacePublic,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve custom-domain mcp endpoint: %w", err)
	}
	if !result.Found || !result.Allowed || result.Endpoint == nil {
		return nil, fmt.Errorf("%w: endpoint is not available on the custom domain", errToolsetNotFound)
	}
	mcpURL, err := mcpEndpointURL("https://"+domain.Domain, result.Endpoint)
	if err != nil {
		return nil, err
	}
	return s.endpointInstallContext(ctx, result.Endpoint, result.Server, result.MetaServer, mcpURL)
}

// endpointInstallContext builds the install context for a resolver-admitted endpoint.
func (s *Service) endpointInstallContext(ctx context.Context, endpoint *mcpendpoints_repo.McpEndpoint, server *mcpservers_repo.McpServer, metaServer *metamcp_repo.MetaMcpServer, mcpURLOverride string) (*installContext, error) {
	if metaServer != nil {
		org, err := s.orgsRepo.GetOrganizationMetadata(ctx, metaServer.OrganizationID)
		if err != nil {
			return nil, fmt.Errorf("load organization: %w", err)
		}
		return &installContext{
			toolset:        nil,
			mcpServer:      nil,
			metaServer:     metaServer,
			mcpEndpoint:    endpoint,
			organization:   org,
			mcpURLOverride: mcpURLOverride,
			selected:       false,
		}, nil
	}

	if server == nil {
		return nil, fmt.Errorf("%w: endpoint has no backend", errToolsetNotFound)
	}
	var bridgeToolset *toolsets_repo.Toolset
	if server.ToolsetID.Valid {
		ts, err := s.toolsetRepo.GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{
			ID:        server.ToolsetID.UUID,
			ProjectID: server.ProjectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// Bridge target gone — render as Remote-MCP-flavored.
		case err != nil:
			return nil, fmt.Errorf("load toolset for mcp_server: %w", err)
		default:
			bridgeToolset = &ts
		}
	}
	org, err := s.lookupInstallOrganization(ctx, bridgeToolset, server)
	if err != nil {
		return nil, err
	}
	return &installContext{
		toolset:        bridgeToolset,
		mcpServer:      server,
		metaServer:     nil,
		mcpEndpoint:    endpoint,
		organization:   org,
		mcpURLOverride: mcpURLOverride,
		selected:       false,
	}, nil
}

// requireMetaInstallAdmission gates the private-network gateway install page on
// the private-ingress rollout; the public page relies on the resolver's mode check.
func (s *Service) requireMetaInstallAdmission(ctx context.Context, mode networkaccess.Mode, organizationID string) error {
	if mode.IsPublicOnly() {
		return nil
	}
	if s.metaInstallAdmission == nil {
		return fmt.Errorf("%w: meta install page is unavailable", errToolsetNotFound)
	}
	if err := s.metaInstallAdmission(ctx, organizationID); err != nil {
		return fmt.Errorf("%w: meta install page is unavailable", errToolsetNotFound)
	}
	return nil
}

// lookupInstallOrganization resolves the organization metadata that owns the
// install. Toolsets carry organization_id directly; mcp_servers don't, so we
// chase the FK through the owning project. toolset takes precedence when both
// are present (toolset-backed mcp_servers share the toolset's org through the
// project FK anyway, so the result is identical).
func (s *Service) lookupInstallOrganization(ctx context.Context, toolset *toolsets_repo.Toolset, server *mcpservers_repo.McpServer) (organizations_repo.OrganizationMetadatum, error) {
	var orgID string
	switch {
	case toolset != nil:
		orgID = toolset.OrganizationID
	case server != nil:
		project, err := s.projectsRepo.GetProjectByID(ctx, server.ProjectID)
		if err != nil {
			return organizations_repo.OrganizationMetadatum{}, fmt.Errorf("load project: %w", err)
		}
		orgID = project.OrganizationID
	default:
		return organizations_repo.OrganizationMetadatum{}, fmt.Errorf("install context has no backend")
	}
	org, err := s.orgsRepo.GetOrganizationMetadata(ctx, orgID)
	if err != nil {
		return organizations_repo.OrganizationMetadatum{}, fmt.Errorf("load organization: %w", err)
	}
	return org, nil
}

// loadInstallPageMetadata picks the right metadata row for the install
// context. Returns pgx.ErrNoRows when neither backend has metadata so callers
// can distinguish "no branding configured" from a real lookup failure.
func (s *Service) loadInstallPageMetadata(ctx context.Context, ic *installContext) (*repo.McpMetadatum, error) {
	if ic.mcpServer != nil {
		rec, err := s.repo.GetMetadataByBackendID(ctx, repo.GetMetadataByBackendIDParams{ProjectID: ic.mcpServer.ProjectID, BackendID: ic.mcpServer.ID, ToolsetBackend: false})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// Fall through to the backing toolset's metadata.
		case err != nil:
			return nil, fmt.Errorf("get mcp server metadata: %w", err)
		default:
			return &rec, nil
		}
	}
	if ic.toolset != nil && (ic.mcpServer == nil || ic.mcpServer.ID != ic.toolset.ID) {
		rec, err := s.repo.GetMetadataByBackendID(ctx, repo.GetMetadataByBackendIDParams{ProjectID: ic.toolset.ProjectID, BackendID: ic.toolset.ID, ToolsetBackend: true})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, pgx.ErrNoRows
		case err != nil:
			return nil, fmt.Errorf("get toolset metadata: %w", err)
		}
		return &rec, nil
	}
	return nil, pgx.ErrNoRows
}

func (s *Service) renderToolsetInstallPage(ctx context.Context, w http.ResponseWriter, ic *installContext, mcpSlug string, metadataRecord *repo.McpMetadatum) error {
	toolset := ic.toolset

	// Resolve the effective tool-variations group with the same precedence chain
	// as the runtime (mcp_servers value wins, then the toolset's own column).
	// When a group is resolved we describe the toolset against it so the tools —
	// and the tags we derive below — carry that group's variation overrides,
	// matching exactly what the ?tags= runtime filter would return. A nil result
	// means no explicit group (filtering disabled); the page renders as before.
	var mcpServerGroupID *uuid.UUID
	if ic.mcpServer != nil && ic.mcpServer.ToolVariationsGroupID.Valid {
		mcpServerGroupID = &ic.mcpServer.ToolVariationsGroupID.UUID
	}
	var toolsetGroupID *uuid.UUID
	if toolset.ToolVariationsGroupID.Valid {
		toolsetGroupID = &toolset.ToolVariationsGroupID.UUID
	}
	resolvedGroupID := toolfilter.ResolveGroupID(mcpServerGroupID, toolsetGroupID)

	toolsetDetails, err := mv.DescribeToolset(ctx, s.logger, s.db, mv.ProjectID(toolset.ProjectID), mv.ToolsetSlug(toolset.Slug), &s.toolsetCache, resolvedGroupID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "describe toolset").LogError(ctx, s.logger)
	}

	logoAssetURL := s.siteURL.String() + "/external/sticker-logo.png"

	var docsURL string
	var docsText string
	var instructions string
	headerDisplayNames := make(map[string]string)
	variableProvidedBy := make(map[string]string)

	if metadataRecord != nil {
		if metadataRecord.LogoID.Valid {
			logoAssetURL = assets.ServeImageURL(s.serverURL, metadataRecord.LogoID.UUID)
		}
		if docs := conv.FromPGText[string](metadataRecord.ExternalDocumentationUrl); docs != nil {
			docsURL = strings.TrimSpace(*docs)
		}
		if docs := conv.FromPGText[string](metadataRecord.ExternalDocumentationText); docs != nil {
			docsText = strings.TrimSpace(*docs)
		}
		if inst := conv.FromPGText[string](metadataRecord.Instructions); inst != nil {
			instructions = strings.TrimSpace(*inst)
		}

		// Load header display names from environment entries table and deprecated column
		metadata, err := ToMCPMetadata(ctx, s.repo, *metadataRecord)
		if err != nil {
			s.logger.WarnContext(ctx, "convert metadata to get header display names", attr.SlogToolsetID(toolset.ID.String()), attr.SlogError(err))
		} else {
			for _, config := range metadata.EnvironmentConfigs {
				variableProvidedBy[config.VariableName] = config.ProvidedBy
				if config.HeaderDisplayName != nil {
					headerDisplayNames[config.VariableName] = *config.HeaderDisplayName
				}
			}
		}
	}

	securityMode := s.resolveSecurityMode(toolset, hostingstate.NotHosted(), ic.mcpServer)
	securityInputs := s.collectEnvironmentVariables(securityMode, toolsetDetails, headerDisplayNames, variableProvidedBy)

	tools := []toolInfo{}

	for _, toolDesc := range toolsetDetails.Tools {
		baseTool, err := conv.ToBaseTool(toolDesc)
		if err != nil {
			s.logger.WarnContext(ctx, "convert tool to base tool", attr.SlogError(err))
			continue
		}
		info := toolInfo{
			Name:            baseTool.Name,
			Description:     baseTool.Description,
			Title:           "",
			ReadOnlyHint:    false,
			DestructiveHint: false,
			IdempotentHint:  false,
			OpenWorldHint:   false,
			Tags:            toolfilter.EffectiveToolTags(toolDesc),
		}
		applyAnnotations(&info, baseTool.Annotations)
		tools = append(tools, info)
	}

	// Build the selectable scopes from the tools' effective tags (same source as
	// the per-row Tags above, so chips and client-side filtering agree). Filtering
	// is only surfaced when an explicit group is resolved AND it yields at least
	// one tag; an empty group falls back to the unfiltered view (no chips).
	filteringEnabled := false
	scopes := []scopeInfo{}
	if resolvedGroupID != nil {
		tagCounts := map[string]int{}
		for _, t := range tools {
			// Dedupe a tool's tags so a tool that repeats a tag is counted once
			// per scope, matching toolfilter.groupByEffectiveTags.
			seen := map[string]struct{}{}
			for _, tag := range t.Tags {
				if _, ok := seen[tag]; ok {
					continue
				}
				seen[tag] = struct{}{}
				tagCounts[tag]++
			}
		}
		if len(tagCounts) > 0 {
			for _, tag := range slices.Sorted(maps.Keys(tagCounts)) {
				scopes = append(scopes, scopeInfo{Tag: tag, ToolCount: tagCounts[tag]})
			}
			filteringEnabled = true
		}
	}

	// The endpoint the request resolved through is authoritative for the
	// advertised URL.
	var mcpURL string
	switch {
	case ic.mcpURLOverride != "":
		mcpURL = ic.mcpURLOverride
	case ic.mcpEndpoint != nil:
		mcpURL, err = s.resolveMcpEndpointURL(ctx, ic.mcpEndpoint)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "resolve toolset mcp url").LogError(ctx, s.logger)
		}
	default:
		return oops.E(oops.CodeNotFound, nil, "MCP server not found")
	}

	publicSlug := mcpSlug
	if publicSlug == "" && ic.mcpEndpoint != nil {
		publicSlug = ic.mcpEndpoint.Slug
	}
	return s.writeInstallPage(ctx, w, hostedPageRenderInputs{
		MCPName:          toolset.Name,
		MCPSlug:          publicSlug,
		MCPDescription:   toolset.Description.String,
		MCPURL:           mcpURL,
		PublicPageURL:    s.publicPageURL(ctx, ic, publicSlug),
		SecurityInputs:   securityInputs,
		Tools:            tools,
		LogoAssetURL:     logoAssetURL,
		DocsURL:          docsURL,
		DocsText:         docsText,
		Instructions:     instructions,
		IsPublic:         ic.isPublic(),
		IsOAuth:          securityMode == securityModeOAuth,
		OrgName:          ic.organization.Name,
		FilteringEnabled: filteringEnabled,
		Scopes:           scopes,
	})
}

func (s *Service) renderRemoteMcpInstallPage(ctx context.Context, w http.ResponseWriter, ic *installContext, metadataRecord *repo.McpMetadatum) error {
	mcpServer := ic.mcpServer
	endpoint := ic.mcpEndpoint
	// Construction invariant: the Remote-MCP renderer is only reached via the
	// mcp_endpoints resolution path, so both fields are guaranteed non-nil.
	// Belt-and-suspenders so a future change to the dispatcher can't silently
	// nil-deref through here.
	if mcpServer == nil || endpoint == nil {
		return oops.E(oops.CodeUnexpected, nil, "remote mcp install context missing backend or endpoint").LogError(ctx, s.logger)
	}

	logoAssetURL := s.siteURL.String() + "/external/sticker-logo.png"
	var docsURL, docsText, instructions string
	if metadataRecord != nil {
		if metadataRecord.LogoID.Valid {
			logoAssetURL = assets.ServeImageURL(s.serverURL, metadataRecord.LogoID.UUID)
		}
		if docs := conv.FromPGText[string](metadataRecord.ExternalDocumentationUrl); docs != nil {
			docsURL = strings.TrimSpace(*docs)
		}
		if docs := conv.FromPGText[string](metadataRecord.ExternalDocumentationText); docs != nil {
			docsText = strings.TrimSpace(*docs)
		}
		if inst := conv.FromPGText[string](metadataRecord.Instructions); inst != nil {
			instructions = strings.TrimSpace(*inst)
		}
	}

	mcpURL := ic.mcpURLOverride
	var err error
	if mcpURL == "" {
		mcpURL, err = s.resolveMcpEndpointURL(ctx, endpoint)
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "resolve mcp endpoint url").LogError(ctx, s.logger, attr.SlogMcpServerID(mcpServer.ID.String()))
	}

	// Anonymous public tunnels are served without OAuth even though the schema
	// forces an issuer on every tunneled backend (mirrors serveendpoint.go issuerGated).
	tunneledPublic := mcpServer.TunneledMcpServerID.Valid && mcpServer.Visibility == mcpservers.VisibilityPublic

	return s.writeInstallPage(ctx, w, hostedPageRenderInputs{
		// Remote-MCP-backed installs don't expose Speakeasy-side env vars or a tools
		// list yet: the page renders the URL + branding only.
		MCPName:        conv.FromPGTextOrEmpty[string](mcpServer.Name),
		MCPSlug:        endpoint.Slug,
		MCPDescription: "",
		MCPURL:         mcpURL,
		PublicPageURL:  s.publicPageURL(ctx, ic, endpoint.Slug),
		SecurityInputs: []securityInput{},
		Tools:          []toolInfo{},
		LogoAssetURL:   logoAssetURL,
		DocsURL:        docsURL,
		DocsText:       docsText,
		Instructions:   instructions,
		IsPublic:       ic.isPublic(),
		IsOAuth:        mcpServer.UserSessionIssuerID.Valid && !tunneledPublic,
		OrgName:        ic.organization.Name,
		// Remote-MCP-backed installs have no tool list, so no filter scopes.
		FilteringEnabled: false,
		Scopes:           nil,
	})
}

// renderMetaMcpInstallPage renders the install page for a gateway
// (meta_mcp_servers) endpoint. Gateways carry no branding metadata and expose
// no Speakeasy-side env vars or tool list, so the page is the URL plus defaults.
func (s *Service) renderMetaMcpInstallPage(ctx context.Context, w http.ResponseWriter, ic *installContext) error {
	metaServer := ic.metaServer
	endpoint := ic.mcpEndpoint
	if metaServer == nil || endpoint == nil {
		return oops.E(oops.CodeUnexpected, nil, "meta mcp install context missing backend or endpoint").LogError(ctx, s.logger)
	}

	mcpURL := ic.mcpURLOverride
	var err error
	if mcpURL == "" {
		mcpURL, err = s.resolveMcpEndpointURL(ctx, endpoint)
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "resolve mcp endpoint url").LogError(ctx, s.logger, attr.SlogMetaMcpServerID(metaServer.ID.String()))
	}

	return s.writeInstallPage(ctx, w, hostedPageRenderInputs{
		MCPName:          metaServer.Name,
		MCPSlug:          endpoint.Slug,
		MCPDescription:   "",
		MCPURL:           mcpURL,
		PublicPageURL:    "",
		SecurityInputs:   []securityInput{},
		Tools:            []toolInfo{},
		LogoAssetURL:     s.siteURL.String() + "/external/sticker-logo.png",
		DocsURL:          "",
		DocsText:         "",
		Instructions:     "",
		IsPublic:         false,
		IsOAuth:          metaServer.UserSessionIssuerID.Valid,
		OrgName:          ic.organization.Name,
		FilteringEnabled: false,
		Scopes:           nil,
	})
}

// hostedPageRenderInputs gathers the per-install variables passed into the
// page template so the toolset and Remote-MCP renderers share one writer.
type hostedPageRenderInputs struct {
	MCPName        string
	MCPSlug        string
	MCPDescription string
	MCPURL         string
	// PublicPageURL is the address a public page is shared at. When set, the
	// page carries link preview tags and may be indexed.
	PublicPageURL  string
	SecurityInputs []securityInput
	Tools          []toolInfo
	LogoAssetURL   string
	DocsURL        string
	DocsText       string
	Instructions   string
	IsPublic       bool
	// IsOAuth is true when the server authenticates via OAuth (proxy, external,
	// or user-session issuer).
	IsOAuth bool
	OrgName string
	// FilteringEnabled is true when the install context resolves an explicit
	// tool-variations group with at least one tag; it gates all scope UI.
	FilteringEnabled bool
	// Scopes are the selectable filter tags (sorted), each with its tool count.
	Scopes []scopeInfo
}

func (s *Service) writeInstallPage(ctx context.Context, w http.ResponseWriter, in hostedPageRenderInputs) error {
	configSnippetData := jsonSnippetData{
		MCPName:        in.MCPName,
		MCPSlug:        in.MCPSlug,
		MCPDescription: in.MCPDescription,
		MCPURL:         in.MCPURL,
		SecurityInputs: in.SecurityInputs,
		Tools:          in.Tools,
	}

	snippetInputs := newInstallSnippetInputs(in.SecurityInputs)

	// buildConn assembles the connection strings for a single MCP URL, reusing
	// the same Go builders for every scope so the client never encodes a URL or
	// deep link itself (no drift from the runtime ?tags= behavior).
	buildConn := func(mcpURL string) (scopeConnection, installSnippets, error) {
		snippets, err := buildInstallSnippets(in.MCPSlug, mcpURL, snippetInputs)
		if err != nil {
			return scopeConnection{}, installSnippets{}, fmt.Errorf("build install snippets: %w", err)
		}

		cursorURL, err := buildCursorInstallURL(in.MCPName, mcpURL, in.SecurityInputs)
		if err != nil {
			return scopeConnection{}, installSnippets{}, fmt.Errorf("build cursor install URL: %w", err)
		}
		safeCursorURL, err := safeTemplateURL(cursorURL, "cursor")
		if err != nil {
			return scopeConnection{}, installSnippets{}, fmt.Errorf("sanitize cursor install URL: %w", err)
		}

		vsCodeURL, err := buildVSCodeInstallURL(in.MCPName, mcpURL, in.SecurityInputs)
		if err != nil {
			return scopeConnection{}, installSnippets{}, fmt.Errorf("build vscode install URL: %w", err)
		}
		safeVsCodeURL, err := safeTemplateURL(vsCodeURL, "vscode")
		if err != nil {
			return scopeConnection{}, installSnippets{}, fmt.Errorf("sanitize vscode install URL: %w", err)
		}

		return scopeConnection{
			URL:    mcpURL,
			Config: snippets.RawConfig,
			Cursor: safeCursorURL,
			VSCode: safeVsCodeURL,
		}, snippets, nil
	}

	defaultConn, defaultSnippets, err := buildConn(in.MCPURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build default connection").LogError(ctx, s.logger)
	}

	// When filtering is enabled, build one connection variant per scope (plus the
	// unfiltered default under the empty-string key) and emit them as JSON for the
	// install-page JS to swap in when a scope chip is selected.
	var scopeVariantsJSON string
	if in.FilteringEnabled {
		variants := map[string]scopeConnection{"": defaultConn}
		for _, scope := range in.Scopes {
			conn, _, err := buildConn(appendTagsQuery(in.MCPURL, scope.Tag))
			if err != nil {
				return oops.E(oops.CodeUnexpected, err, "build scope connection").LogError(ctx, s.logger)
			}
			variants[scope.Tag] = conn
		}
		encoded, err := json.Marshal(variants)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "marshal scope variants").LogError(ctx, s.logger)
		}
		// Emitted into a data-* attribute (not a <script>), so html/template's
		// attribute auto-escaping handles it — no template.JS / nosec needed.
		scopeVariantsJSON = string(encoded)
	}

	data := hostedPageData{
		jsonSnippetData:   configSnippetData,
		Snippets:          defaultSnippets,
		CursorInstallLink: defaultConn.Cursor,
		VSCodeInstallLink: defaultConn.VSCode,
		OrganizationName:  in.OrgName,
		PublicPageURL:     in.PublicPageURL,
		ScriptURL:         "/mcp/install-page-" + s.installPageScriptHash + ".js",
		LogoAssetURL:      in.LogoAssetURL,
		DocsURL:           in.DocsURL,
		DocsText:          in.DocsText,
		Instructions:      in.Instructions,
		IsPublic:          in.IsPublic,
		IsOAuth:           in.IsOAuth,
		FilteringEnabled:  in.FilteringEnabled,
		Scopes:            in.Scopes,
		ScopeVariantsJSON: scopeVariantsJSON,
	}

	hostedPageTmpl, err := template.New("hosted_page").Funcs(templatefuncs.FuncMap()).Parse(hostedPageTmplData)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "parse hosted page template").LogError(ctx, s.logger)
	}

	buf := &bytes.Buffer{}
	if err := hostedPageTmpl.Execute(buf, data); err != nil {
		s.logger.ErrorContext(ctx, "execute hosted page template", attr.SlogError(err))
		return oops.E(oops.CodeUnexpected, err, "execute hosted page template")
	}

	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(http.StatusOK)
	if _, writeErr := w.Write(buf.Bytes()); writeErr != nil {
		s.logger.ErrorContext(ctx, "write response body", attr.SlogError(writeErr))
	}

	return nil
}

// resolveMcpEndpointURL builds the MCP URL advertised by an endpoint-routed
// install from the current request origin. A domain-root endpoint remains bare.
func (s *Service) resolveMcpEndpointURL(ctx context.Context, endpoint *mcpendpoints_repo.McpEndpoint) (string, error) {
	return mcpEndpointURL(requestorigin.BaseURL(ctx, s.serverURL.String()), endpoint)
}

// publicPageURL is the address a public install page is shared at, on the
// custom domain the request arrived on or the site URL otherwise. It is empty
// unless an anonymous visitor could open the same page: a public server
// reached without a namespace selector.
func (s *Service) publicPageURL(ctx context.Context, ic *installContext, mcpSlug string) string {
	if !ic.isPublic() || ic.selected {
		return ""
	}
	base := s.siteURL
	if domain := customdomains.FromContext(ctx); domain != nil {
		base = &url.URL{Scheme: "https", Host: domain.Domain}
	}
	// Domain-root endpoints also serve their page at /mcp/<slug>/install.
	return base.JoinPath("mcp", mcpSlug, "install").String()
}

func mcpEndpointURL(baseURL string, endpoint *mcpendpoints_repo.McpEndpoint) (string, error) {
	if endpoint.IsDomainRoot.Valid && endpoint.IsDomainRoot.Bool {
		return baseURL, nil
	}
	mcpURL, err := url.JoinPath(baseURL, "mcp", endpoint.Slug)
	if err != nil {
		return "", fmt.Errorf("build endpoint URL: %w", err)
	}
	return mcpURL, nil
}

func (s *Service) serveNotFoundPage(w http.ResponseWriter, _ string) error {
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(notFoundPageTmplData))

	return nil
}

// InstallPageScriptHash returns the cache-busting hash for the install page script.
func (s *Service) InstallPageScriptHash() string {
	return s.installPageScriptHash
}

// ServeInstallPageScript serves the hosted install page JavaScript with immutable cache headers.
func (s *Service) ServeInstallPageScript(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	hash := chi.URLParam(r, "hash")
	if hash != s.installPageScriptHash {
		w.WriteHeader(http.StatusNotFound)
		return nil
	}

	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)

	if _, err := w.Write(s.installPageScriptData); err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to write script response").LogError(ctx, s.logger)
	}

	return nil
}

// Ensure that the provided rawURL uses the allowedScheme. allowedScheme may
// not be a dangerous scheme (eg: "javascript"). The returned URL is also
// HTML-escaped.
func safeTemplateURL(rawURL string, allowedScheme string) (template.URL, error) {
	dangerousURLSchemes := []string{"javascript", "data", "vbscript", "file", "about", "blob"}

	for _, dangerousScheme := range dangerousURLSchemes {
		if strings.HasPrefix(strings.ToLower(rawURL), dangerousScheme+":") {
			return template.URL(""), oops.E(
				oops.CodeBadRequest,
				nil,
				"%s scheme is not allowed",
				dangerousScheme,
			).LogError(context.Background(), nil)
		}
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return template.URL(""), oops.E(
			oops.CodeBadRequest,
			err,
			"invalid URL",
		).LogError(context.Background(), nil)
	}

	if u.Scheme != allowedScheme {
		return template.URL(""), oops.E(
			oops.CodeBadRequest,
			nil,
			"invalid URL scheme: %s",
			u.Scheme,
		).LogError(context.Background(), nil)
	}

	return template.URL(u.String()), nil // #nosec G203 // This has been checked and escaped
}

// resolveMCPURL builds a toolset's MCP URL from its canonical server's primary endpoint, a live custom domain
// before the platform as endpointaddr.PrimaryEndpoint picks. A domain-root endpoint is the bare domain, as
// endpointaddr.EndpointURL renders it. ok is false when the server has no addressable endpoint.
func (s *Service) resolveMCPURL(ctx context.Context, toolset toolsets_repo.Toolset, serverUrl string) (string, bool, error) {
	hosting, err := hostingstate.Load(ctx, s.db, toolset.OrganizationID, []uuid.UUID{toolset.ID})
	if err != nil {
		return "", false, fmt.Errorf("load hosted MCP address: %w", err)
	}
	row := hostingstate.For(hosting, toolset.ID)
	if row == nil || !row.Canonical || !row.HasEndpoint {
		return "", false, nil
	}
	address := hostingstate.Address{Slug: pgtype.Text{String: row.EndpointSlug, Valid: true}, CustomDomainID: row.EndpointCustomDomainID}

	baseURL := serverUrl + "/mcp"

	if address.CustomDomainID.Valid {
		customDomain, err := s.domainsRepo.GetCustomDomainByID(ctx, address.CustomDomainID.UUID)
		if err != nil {
			return "", false, fmt.Errorf("failed to get custom domain: %w", err)
		}

		if row.EndpointIsDomainRoot {
			return "https://" + customDomain.Domain, true, nil
		}
		baseURL = fmt.Sprintf("https://%s/mcp", customDomain.Domain)
	}

	MCPURL, err := url.JoinPath(baseURL, address.Slug.String)
	if err != nil {
		return "", false, fmt.Errorf("failed to join URL path: %w", err)
	}
	return MCPURL, true, nil
}

// resolveSecurityMode determines the security mode based on toolset and
// mcp_server configuration. OAuth wins regardless of public/private: when
// OAuth applies, identity auth is delegated to the OAuth flow and the install
// instructions must not ask the user for an Authorization/SPEAKEASY_AI_API_KEY header.
//
// When an mcp_servers row is present (server non-nil) it governs: OAuth is
// decided by the wrapper's user_session_issuer with the toolset's external
// OAuth reference as the only toolset input, and publicness comes from the
// wrapper's visibility. Without one, the given hosting state decides.
func (s *Service) resolveSecurityMode(toolset *toolsets_repo.Toolset, hosting hostingstate.Hosting, server *mcpservers_repo.McpServer) securityMode {
	if server != nil {
		sessionGated := server.UserSessionIssuerID.Valid ||
			(toolset != nil && toolset.ExternalOauthServerID.Valid)
		switch {
		case sessionGated:
			return securityModeOAuth
		case server.Visibility == mcpservers.VisibilityPublic:
			return securityModePublic
		default:
			return securityModeGram
		}
	}

	oauthRequired := toolset.ExternalOauthServerID.Valid ||
		hosting.UserSessionIssuerID.Valid
	if oauthRequired {
		return securityModeOAuth
	}

	if hosting.Public {
		return securityModePublic
	}

	return securityModeGram
}

// collectEnvironmentVariables returns security inputs based on the security mode.
// headerDisplayNames maps env var names to their custom display names (from MCP metadata).
func (s *Service) collectEnvironmentVariables(mode securityMode, toolsetDetails *types.Toolset, headerDisplayNames map[string]string, variableProvidedBy map[string]string) []securityInput {
	switch mode {
	case securityModeGram:
		return []securityInput{
			{
				SystemName:  speakeasyAIEnvironmentInput,
				DisplayName: "speakeasy-ai-environment",
				Sensitive:   false,
			},
			{
				SystemName:  "authorization",
				DisplayName: "speakeasy-ai-api-key",
				Sensitive:   true,
			},
		}

	case securityModePublic, securityModeOAuth:
		var inputs []securityInput
		isOAuthEnabled := mode == securityModeOAuth
		seen := make(map[string]bool)

		isExplicitlyNotUserProvided := func(variableName string) bool {
			// This exists check ensure backwards compatibility for when there are no environment entries for a variable
			providedBy, exists := variableProvidedBy[variableName]
			return exists && providedBy != "user"
		}

		for _, secVar := range toolsetDetails.SecurityVariables {
			for _, envVar := range secVar.EnvVariables {
				envVarLower := strings.ToLower(envVar)
				if strings.HasSuffix(envVarLower, "token_url") {
					continue
				}
				// Skip access_token env vars if OAuth is enabled
				if isOAuthEnabled && strings.HasSuffix(envVarLower, "access_token") {
					continue
				}

				if isExplicitlyNotUserProvided(envVar) {
					continue
				}

				if !seen[envVar] {
					seen[envVar] = true

					// Priority for display name:
					// 1. Per-env-var display name from headerDisplayNames (keyed by env var name)
					// 2. Derive from env var name
					displayName := fmt.Sprintf("MCP-%s", strings.ReplaceAll(envVar, "_", "-"))
					if customName, ok := headerDisplayNames[envVar]; ok && customName != "" {
						displayName = customName
					}

					inputs = append(inputs, securityInput{
						SystemName:  fmt.Sprintf("MCP-%s", envVar),
						DisplayName: displayName,
						Sensitive:   true,
					})
				}
			}
		}

		for _, functionEnvVar := range toolsetDetails.FunctionEnvironmentVariables {
			if !seen[functionEnvVar.Name] {
				seen[functionEnvVar.Name] = true
				if isOAuthEnabled && functionEnvVar.AuthInputType != nil && *functionEnvVar.AuthInputType == "oauth2" {
					continue
				}
				if isExplicitlyNotUserProvided(functionEnvVar.Name) {
					continue
				}

				// Check for custom display name for function env vars too
				displayName := fmt.Sprintf("MCP-%s", strings.ReplaceAll(functionEnvVar.Name, "_", "-"))
				if customName, ok := headerDisplayNames[functionEnvVar.Name]; ok && customName != "" {
					displayName = customName
				}

				inputs = append(inputs, securityInput{
					SystemName:  fmt.Sprintf("MCP-%s", functionEnvVar.Name),
					DisplayName: displayName,
					Sensitive:   true,
				})
			}
		}

		// Add in any variables that were explicitly set to "user provided"
		for variableName, providedBy := range variableProvidedBy {
			if providedBy != "user" {
				continue
			}
			if !seen[variableName] {
				seen[variableName] = true
				inputs = append(inputs, securityInput{
					SystemName:  fmt.Sprintf("MCP-%s", variableName),
					DisplayName: fmt.Sprintf("MCP-%s", strings.ReplaceAll(variableName, "_", "-")),
					Sensitive:   true,
				})
			}
		}

		return inputs

	default:
		return []securityInput{}
	}
}
