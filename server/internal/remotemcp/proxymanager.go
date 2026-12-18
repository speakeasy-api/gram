package remotemcp

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/killswitches/mcptoolexecution"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpriskscan"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/tooldisposition"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/interceptors"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/tunnel/metrics"
)

// ProxyManager builds configured remote-MCP proxies wired up with the
// MCP-aware interceptor stack: usage limits and tracking, per-tool RBAC,
// argument scrubbing, ClickHouse logging, OTel counters, and PostHog event
// capture.
//
// One factory is constructed at server startup and reused across requests.
// The interceptors that hold no per-request state (usage limits/tracking)
// are constructed once on the factory; the rest are instantiated per-call in
// [ProxyManager.Build] so the closure over the per-server correlation ids
// stays request-scoped.
type proxyBuildOptions struct {
	recordIdentityCoverage bool
	metaMCPServerID        string
	headerPolicy           proxy.HeaderPolicy
	anonymousCaller        bool
	// authClientHeaders, when authClientSelected, are the resolved auth
	// client's headers; the server's credential headers are not sent.
	authClientHeaders  []proxy.ConfiguredHeader
	authClientSelected bool

	// connections, when set, records refused and failed tools/call requests.
	connections *ConnectionAttribution

	// owner names the server's organization, project and slug on the proxy's log lines.
	owner proxy.ServerOwner
}

func newProxyBuildOptions(buildOptions []BuildOption) proxyBuildOptions {
	options := proxyBuildOptions{recordIdentityCoverage: true, metaMCPServerID: "", headerPolicy: proxy.HeaderPolicyRemote, authClientHeaders: nil, authClientSelected: false, anonymousCaller: false, connections: nil, owner: proxy.ServerOwner{OrganizationID: "", OrganizationSlug: "", ProjectID: "", ProjectSlug: "", McpServerSlug: ""}}
	for _, option := range buildOptions {
		if option.apply != nil {
			option.apply(&options)
		}
	}
	return options
}

// BuildOption customizes one proxy without changing the defaults used by
// client-facing MCP routes.
type BuildOption struct {
	apply func(*proxyBuildOptions)
}

// WithoutToolsCallIdentityCoverage omits the mcp_tool_execution census for a
// synthetic exchange whose authoritative route is outside that contract.
func WithoutToolsCallIdentityCoverage() BuildOption {
	return BuildOption{apply: func(options *proxyBuildOptions) {
		options.recordIdentityCoverage = false
	}}
}

// WithMetaMCPServerID attributes the proxy's telemetry and billing to the
// gateway (meta MCP server) that dispatched it.
func WithMetaMCPServerID(metaMCPServerID string) BuildOption {
	return BuildOption{apply: func(options *proxyBuildOptions) {
		options.metaMCPServerID = metaMCPServerID
	}}
}

// WithOwnerSlugs names the server and its owner on the proxy's log lines: the
// organization and project slugs the request already resolved for
// organizationID and projectID, and the server's own slug. projectSlug, when
// set, is used as is. A slug it cannot name is logged as its id.
func WithOwnerSlugs(ctx context.Context, organizationID string, projectID uuid.UUID, projectSlug string, mcpServerSlug string) BuildOption {
	organizationSlug := ""
	if resolved, ok := GetServerContext(ctx); ok && resolved.OrganizationID == organizationID {
		organizationSlug = resolved.OrganizationSlug
		if projectSlug == "" && resolved.ProjectID == projectID {
			projectSlug = resolved.ProjectSlug
		}
	}
	return BuildOption{apply: func(options *proxyBuildOptions) {
		options.owner.OrganizationSlug = organizationSlug
		options.owner.ProjectSlug = projectSlug
		options.owner.McpServerSlug = mcpServerSlug
	}}
}

// WithAuthClientHeaders sends a resolved auth client's headers in place of the
// server's credential headers: the server's other headers first, then the
// client's, then the resolved bearer.
func WithAuthClientHeaders(headers []proxy.ConfiguredHeader) BuildOption {
	return BuildOption{apply: func(options *proxyBuildOptions) {
		options.authClientHeaders = headers
		options.authClientSelected = true
	}}
}

// WithHeaderPolicy selects how configured and copied client headers are
// filtered. Without it the proxy uses [proxy.HeaderPolicyRemote].
func WithHeaderPolicy(policy proxy.HeaderPolicy) BuildOption {
	return BuildOption{apply: func(options *proxyBuildOptions) {
		options.headerPolicy = policy
	}}
}

// WithConnectionAttribution records this proxy's refused and failed tool calls.
func WithConnectionAttribution(attribution ConnectionAttribution) BuildOption {
	return BuildOption{apply: func(options *proxyBuildOptions) {
		options.connections = &attribution
	}}
}

// WithAnonymousCaller marks the caller as admitted without a Speakeasy credential.
// It has no effect on a private server.
func WithAnonymousCaller() BuildOption {
	return BuildOption{apply: func(options *proxyBuildOptions) {
		options.anonymousCaller = true
	}}
}

// SentHeaders returns the configured headers a proxy that Build makes from a
// remote server's headers and these options sends upstream: the server's
// headers, less its credential headers when an auth client is selected, then
// the client's. A resolved upstream token, when there is one, replaces any
// Authorization among them.
func SentHeaders(headers []remotemcprepo.RemoteMcpServerHeader, buildOptions ...BuildOption) []proxy.ConfiguredHeader {
	options := newProxyBuildOptions(buildOptions)
	configured := serverConfiguredHeaders(headers, options.authClientSelected)
	if options.authClientSelected {
		configured = proxy.MergeAuthClientHeaders(options.headerPolicy, configured, options.authClientHeaders)
	}
	return configured
}

// serverConfiguredHeaders converts a remote server's headers to the proxy's
// configured headers. A selected auth client supplies the credentials, so the
// server's own credential headers are left out.
func serverConfiguredHeaders(headers []remotemcprepo.RemoteMcpServerHeader, authClientSelected bool) []proxy.ConfiguredHeader {
	configured := make([]proxy.ConfiguredHeader, 0, len(headers))
	for _, h := range headers {
		if authClientSelected && proxy.IsCredentialHeader(h.Name, h.IsSecret, h.ValueFromRequestHeader.String != "") {
			continue
		}
		configured = append(configured, proxy.ConfiguredHeader{
			Name:                   h.Name,
			StaticValue:            h.Value.String,
			ValueFromRequestHeader: h.ValueFromRequestHeader.String,
			IsRequired:             h.IsRequired,
			IsSecret:               h.IsSecret,
		})
	}
	return configured
}

type ProxyManager struct {
	TunnelMetrics *metrics.Collector

	// Connections records refused and failed tools/call requests; nil records nothing.
	Connections *mcpconnectionattempts.Recorder

	// MaxStreamAge bounds how long a relayed stream stays open before the
	// proxy closes it for the client to reconnect; zero leaves streams open
	// until they end on their own.
	MaxStreamAge   time.Duration
	logger         *slog.Logger
	tracer         trace.Tracer
	db             *pgxpool.Pool
	guardianPolicy *guardian.Policy
	authz          *authz.Engine
	posthog        *posthog.Posthog
	telemLogger    *tm.Logger
	scanEvaluator  *mcpriskscan.Evaluator

	proxyMetrics         *proxy.Metrics
	mcpMetrics           *ProxyMetrics
	identityCoverage     *mcptoolexecution.IdentityCoverageCheckpoint
	killswitchCheckpoint *mcptoolexecution.Checkpoint

	// requestOTELCounterInterceptor emits the shared per-request census
	// counter (mcp.request) for the remote- and tunnel-backed /mcp traffic,
	// which never reaches the mcp package's dispatch where the hosted and
	// platform surfaces emit it.
	requestOTELCounterInterceptor *RequestOTELCounterInterceptor

	toolDispositions ToolCatalogStore

	toolsCallUsageLimitsInterceptor       *ToolsCallUsageLimitsInterceptor
	toolsCallUsageTrackingInterceptor     *ToolsCallUsageTrackingInterceptor
	resourcesReadUsageLimitsInterceptor   *ResourcesReadUsageLimitsInterceptor
	resourcesReadUsageTrackingInterceptor *ResourcesReadUsageTrackingInterceptor

	// toolCatalogRefreshes bounds upstream listings triggered by tools/call for
	// tools missing from the catalog.
	toolCatalogRefreshes *toolCatalogRefreshes

	// witnessStore backs listing-witnessed live enforcement of live
	// annotation grants: the list interceptor records the rows each session
	// was shown, the call interceptor matches against them.
	witnessStore *toolfilter.SessionToolWitnessStore

	challengeScopes *challengeScopesState
	// afterChallengeScopes runs when a challenge-scope observation is handled; tests only.
	afterChallengeScopes func()

	// protectedResources keeps each proxied server's protected resource row
	// fresh; shared with the login path so one replica has one writer.
	protectedResources *protectedresource.Prober

	// drain is shared by every proxy this manager builds, so starting it
	// reaches every stream relayed by this process.
	drain *shutdowndrain.Drain
}

// NewProxyManager wires the MCP-aware proxy stack with its dependencies.
// The factory is safe for reuse across requests; only the per-request
// interceptors materialised in [ProxyManager.Build] are instantiated on
// each call.
func NewProxyManager(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	db *pgxpool.Pool,
	guardianPolicy *guardian.Policy,
	authzEngine *authz.Engine,
	posthogClient *posthog.Posthog,
	telemLogger *tm.Logger,
	billingRepo billing.Repository,
	billingTracker billing.Tracker,
	toolDispositions ToolCatalogStore,
	witnessStore *toolfilter.SessionToolWitnessStore,
	killswitchCheckpoint *mcptoolexecution.Checkpoint,
	scanEvaluator *mcpriskscan.Evaluator,
	protectedResources *protectedresource.Prober,
) *ProxyManager {
	logger = logger.With(attr.SlogComponent("remotemcp"))
	meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/remotemcp")
	mcpMetrics := NewProxyMetrics(meter, logger)
	if protectedResources == nil {
		protectedResources = protectedresource.NewProber(db, guardianPolicy)
	}

	return &ProxyManager{
		TunnelMetrics:                         nil,
		Connections:                           nil,
		MaxStreamAge:                          0,
		logger:                                logger,
		tracer:                                tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/remotemcp"),
		db:                                    db,
		guardianPolicy:                        guardianPolicy,
		authz:                                 authzEngine,
		posthog:                               posthogClient,
		telemLogger:                           telemLogger,
		scanEvaluator:                         scanEvaluator,
		proxyMetrics:                          proxy.NewMetrics(meter, logger),
		mcpMetrics:                            mcpMetrics,
		identityCoverage:                      mcptoolexecution.NewIdentityCoverageCheckpoint(db, mcpMetrics),
		killswitchCheckpoint:                  killswitchCheckpoint,
		requestOTELCounterInterceptor:         NewRequestOTELCounterInterceptor(mcpmetrics.NewRequestCounter(meter, logger)),
		toolDispositions:                      toolDispositions,
		toolsCallUsageLimitsInterceptor:       NewToolsCallUsageLimitsInterceptor(billingRepo, logger),
		toolsCallUsageTrackingInterceptor:     NewToolsCallUsageTrackingInterceptor(billingTracker, logger),
		resourcesReadUsageLimitsInterceptor:   NewResourcesReadUsageLimitsInterceptor(billingRepo, logger),
		resourcesReadUsageTrackingInterceptor: NewResourcesReadUsageTrackingInterceptor(billingTracker, logger),
		toolCatalogRefreshes:                  newToolCatalogRefreshes(),
		witnessStore:                          witnessStore,
		challengeScopes:                       newChallengeScopesState(),
		afterChallengeScopes:                  nil,
		protectedResources:                    protectedResources,
		drain:                                 shutdowndrain.New(),
	}
}

// StartDrain starts the shutdown drain for every stream this manager's
// proxies relay: streams that only carry server-initiated messages end now so
// clients reconnect to a replica that is still serving, and requests still
// waiting on a remote MCP server after interruptAfter are answered with a
// JSON-RPC error. Call it when the server starts shutting down.
func (f *ProxyManager) StartDrain(interruptAfter time.Duration) {
	f.drain.Start(interruptAfter)
}

// ShutdownDrain returns the drain shared by every proxy this manager builds,
// so other request paths in the same process can be drained by the same
// start. A nil manager has no drain.
func (f *ProxyManager) ShutdownDrain() *shutdowndrain.Drain {
	if f == nil {
		return nil
	}
	return f.drain
}

// Build constructs a configured [*proxy.Proxy] for a single request against
// the given remote MCP server. logger should already carry the slug and
// remote-server id attributes the caller wants to propagate to interceptor
// log lines.
//
// upstreamAuth is the Authorization header value to forward upstream
// (typically the inbound session JWT collected by the issuer gate); the proxy
// always drops the incoming Authorization header and only sends an
// upstream Authorization when this is non-empty.
//
// visibility scopes which interceptors attach: per-tool RBAC fires on
// private servers only since public servers bypass server-level RBAC.
// projectID is forwarded to the per-tool authz interceptor as a dimension
// so project-scoped grants can match.
//
// mcpServerID is the mcp_servers row id (NOT the remote_mcp_servers id on
// server). It is the RBAC ResourceID for the per-tool `mcp:connect` checks
// so they resolve grants against the same mcp_servers row that the handler's
// upfront server-level `mcp:connect` check uses, keeping per-tool and
// server-level authorization consistent for the same caller. server.ID still
// drives telemetry/logging dimensions, which are keyed by remote_mcp_servers.
//
// selection is the caller's consent-screen session tool selection. Nil means
// all tools: no selection interceptors attach and strict typed handling stays
// off. Non-nil attaches exact-name tools/list filtering and tools/call
// rejection after any RBAC interceptors, and turns on the proxy's strict
// typed handling so malformed tools traffic fails closed instead of relaying.
func (f *ProxyManager) Build(
	logger *slog.Logger,
	server *remotemcprepo.RemoteMcpServer,
	mcpServerID string,
	headers []remotemcprepo.RemoteMcpServerHeader,
	visibility string,
	organizationID string,
	projectID string,
	upstreamAuth string,
	wwwAuthenticate string,
	selection *toolfilter.SessionSelection,
	options ...BuildOption,
) *proxy.Proxy {
	configured := serverConfiguredHeaders(headers, newProxyBuildOptions(options).authClientSelected)

	p := f.BuildTarget(logger, proxy.ServerIdentity{
		RemoteMCPServerID:   server.ID.String(),
		TunneledMCPServerID: "",
		McpServerID:         mcpServerID,
		MetaMCPServerID:     "",
	}, server.Url, configured, visibility, organizationID, projectID, upstreamAuth, wwwAuthenticate, selection, options...)

	// The server's URL is the resource identifier its protected resource row is keyed by.
	if parsedProjectID, err := uuid.Parse(projectID); err == nil && f.db != nil {
		p.UpstreamResponseInterceptor = func(ctx context.Context, resp *http.Response) error {
			f.protectedResources.ProbeOnUse(ctx, logger, parsedProjectID, organizationID, server.Url)
			f.observeChallengeScopes(ctx, logger, parsedProjectID, server.Url, resp.StatusCode, resp.Header.Values("WWW-Authenticate"))
			return nil
		}
	}
	return p
}

func (f *ProxyManager) BuildTarget(
	logger *slog.Logger,
	identity proxy.ServerIdentity,
	upstreamURL string,
	headers []proxy.ConfiguredHeader,
	visibility string,
	organizationID string,
	projectID string,
	upstreamAuth string,
	wwwAuthenticate string,
	selection *toolfilter.SessionSelection,
	buildOptions ...BuildOption,
) *proxy.Proxy {
	options := newProxyBuildOptions(buildOptions)
	if options.authClientSelected {
		headers = proxy.MergeAuthClientHeaders(options.headerPolicy, headers, options.authClientHeaders)
	}
	if options.metaMCPServerID != "" {
		identity.MetaMCPServerID = options.metaMCPServerID
	}

	// Per-request instance: the interceptor holds a single nilable start
	// timestamp set by the request side and consumed by the response side.
	// A fresh instance per Build makes that field's lifetime match the
	// proxy's, so a stale timestamp from a failure path (request fires,
	// response doesn't) is reclaimed when the proxy is dropped.
	clickHouseLogInterceptor := NewToolsCallClickHouseLogInterceptor(f.telemLogger, identity, logger)

	// Counter records every attempted tools/call, including those later
	// rejected by limits or per-tool authz. This mirrors /mcp, where
	// RecordMCPToolCall fires before the per-tool RBAC check in
	// rpc_tools_call.go.
	//
	// Per-tool RBAC interceptors (ToolsCallAuthzInterceptor on the
	// request side; ToolsListMCPConnectFilterInterceptor on the response
	// side) are only attached for private-visibility servers. Public
	// servers bypass server-level RBAC by design, so per-tool RBAC is
	// also skipped — otherwise an unauthenticated public caller would
	// be unable to invoke any tool, and the tools/list filter would
	// have no grants to consult.
	//
	// The x-gram-toolset-id strip is attached unconditionally — public AND
	// private — because the property is Speakeasy's own envelope rather than
	// anything scoped to an identity or a risk policy. It is a no-op for
	// the arguments that don't carry it.
	connections := newRequestConnections(options.connections, f.Connections, f.proxyMetrics, identity, upstreamURL, upstreamAuth, headers)
	toolsCallPreForwardInterceptors := []proxy.ToolsCallRequestInterceptor(nil)
	if visibility == mcpservers.VisibilityPrivate {
		// Private calls use a method-level preflight so even malformed params
		// reach the checkpoint before any downstream typed or upstream work.
		checkpoint := f.killswitchCheckpoint
		if options.recordIdentityCoverage {
			// Reuse the authoritative enforcement derivation for the census rather
			// than repeating the principal and resource database lookups.
			checkpoint = checkpoint.WithIdentityCoverageRecorder(f.mcpMetrics)
		}
		toolsCallPreForwardInterceptors = []proxy.ToolsCallRequestInterceptor{
			NewToolsCallKillswitchInterceptor(checkpoint, organizationID, identity.McpServerID, logger),
		}
	}
	toolsCallReqInterceptors := []proxy.ToolsCallRequestInterceptor{
		f.toolsCallUsageLimitsInterceptor,
		NewToolsCallStripToolsetIDInterceptor(logger),
		clickHouseLogInterceptor,
	}
	// Remote- and tunneled-backed servers hold a tool catalog; the catalog API
	// rejects every other backend. Private servers use it for RBAC and gateway
	// read-only checks; public servers attach a list-only recorder when reached
	// through a gateway (identity.MetaMCPServerID != "") so gateway discovery
	// seeds execute_read_only_tool without opening anonymous direct endpoints
	// to catalog writes.
	var catalog *toolCatalogSync
	if f.toolDispositions != nil &&
		(identity.RemoteMCPServerID != "" || identity.TunneledMCPServerID != "") &&
		(visibility == mcpservers.VisibilityPrivate || identity.MetaMCPServerID != "") {
		catalog = &toolCatalogSync{
			store:          f.toolDispositions,
			refreshes:      f.toolCatalogRefreshes,
			organizationID: organizationID,
			mcpServerID:    identity.McpServerID,
			projectID:      projectID,
			backend: tooldisposition.ExpectedBackend{
				RemoteMCPServerID:   identity.RemoteMCPServerID,
				TunneledMCPServerID: identity.TunneledMCPServerID,
			},
			metrics:      f.mcpMetrics,
			listUpstream: nil,
			listSession:  nil,
		}
	}

	if visibility == mcpservers.VisibilityPrivate {
		authzInterceptor := NewToolsCallAuthzInterceptor(f.authz, f.toolDispositions, identity.McpServerID, projectID, logger)
		authzInterceptor.catalog = catalog
		toolsCallReqInterceptors = append(toolsCallReqInterceptors, authzInterceptor)
	} else if catalog != nil && identity.TunneledMCPServerID != "" {
		toolsCallReqInterceptors = append(toolsCallReqInterceptors, &publicTunnelReadOnlyInterceptor{catalog: catalog})
	}

	toolsListRespInterceptors := []proxy.ToolsListResponseInterceptor{}
	if visibility == mcpservers.VisibilityPrivate {
		filterInterceptor := NewToolsListMCPConnectFilterInterceptor(f.authz, f.toolDispositions, identity.McpServerID, projectID, logger)
		filterInterceptor.catalog = catalog
		toolsListRespInterceptors = append(toolsListRespInterceptors, ToolsListReservedMetaInterceptor{}, filterInterceptor)
	} else if catalog != nil {
		toolsListRespInterceptors = append(toolsListRespInterceptors, &toolsListCatalogRecorderInterceptor{catalog: catalog, logger: logger})
	}

	// Session-selection enforcement runs after the RBAC interceptors above so
	// the effective catalog is the intersection of RBAC and consent.
	if selection != nil {
		selectionInterceptor := NewSessionSelectionInterceptor(logger, selection, f.witnessStore)
		toolsCallReqInterceptors = append(toolsCallReqInterceptors, selectionInterceptor)
		toolsListRespInterceptors = append(toolsListRespInterceptors, selectionInterceptor)
	}
	riskScanInterceptor := NewToolsCallRiskScanInterceptor(
		f.scanEvaluator,
		mcpriskscan.Event{
			Surface:         mcpriskscan.SurfaceRemoteMCP,
			Method:          mcpriskscan.MethodToolsCall,
			OrganizationID:  organizationID,
			ProjectID:       projectID,
			ServerID:        identity.McpServerID,
			MetaServerID:    identity.MetaMCPServerID,
			ToolsetID:       "",
			ToolName:        "",
			ResourceURI:     "",
			PromptName:      "",
			ChatID:          "",
			ToolAnnotations: nil,
		},
	)
	toolsCallReqInterceptors = append(toolsCallReqInterceptors, riskScanInterceptor)

	// Resources request chain: free-tier ToolCalls usage limits apply to
	// resources/read invocations alongside tools/call. Per-resource RBAC
	// and the resources/list RBAC filter are deferred to a follow-up —
	// the proxy interceptor surface is in place so they can attach later
	// without touching the proxy package again.
	userRequestObservationInterceptors := make([]proxy.UserRequestInterceptor, 0, 3)
	if options.recordIdentityCoverage && visibility != mcpservers.VisibilityPrivate {
		userRequestObservationInterceptors = append(userRequestObservationInterceptors, NewToolsCallIdentityCoverageInterceptor(f.identityCoverage, identity, organizationID))
	}
	userRequestObservationInterceptors = append(userRequestObservationInterceptors,
		NewToolsCallOTELCounterInterceptor(f.mcpMetrics, identity, logger),
		f.requestOTELCounterInterceptor,
	)
	userRequestInterceptors := []proxy.UserRequestInterceptor{
		interceptors.NewFigma(upstreamURL, logger),
	}

	usageTracking := f.toolsCallUsageTrackingInterceptor.WithMCPServerID(identity.McpServerID)
	if identity.MetaMCPServerID != "" {
		usageTracking = usageTracking.WithMetaMCPServerID(identity.MetaMCPServerID)
	}
	toolsCallResponseInterceptors := []proxy.ToolsCallResponseInterceptor{
		usageTracking,
		clickHouseLogInterceptor,
		riskScanInterceptor,
	}

	var observer proxy.RequestObserver
	if f.TunnelMetrics != nil && identity.TunneledMCPServerID != "" {
		observer = func(method, client, outcome string, elapsed time.Duration) {
			f.TunnelMetrics.Observe(identity.TunneledMCPServerID, identity.McpServerID, method, client, outcome, elapsed)
		}
	}
	owner := options.owner
	owner.OrganizationID, owner.ProjectID = organizationID, projectID
	built := &proxy.Proxy{
		RequestObserver:             observer,
		SessionClients:              nil,
		GuardianPolicy:              f.guardianPolicy,
		GuardianClientOptions:       nil,
		Logger:                      logger,
		Tracer:                      f.tracer,
		NonStreamingTimeout:         proxy.DefaultNonStreamingTimeout,
		Drain:                       f.drain,
		StreamingTimeout:            proxy.DefaultStreamingTimeout,
		MaxStreamAge:                f.MaxStreamAge,
		Metrics:                     f.proxyMetrics,
		MaxBufferedBodyBytes:        proxy.DefaultMaxBufferedBodyBytes,
		Identity:                    identity,
		Owner:                       owner,
		RemoteURL:                   upstreamURL,
		Headers:                     headers,
		HeaderPolicy:                options.headerPolicy,
		AuthorizationOverride:       upstreamAuth,
		CallerAssertion:             nil,
		UpstreamResponseRetryer:     nil,
		UpstreamResponseInterceptor: nil,
		DisableRedirects:            false,
		StrictToolSelection:         selection != nil,
		AnonymousCaller:             options.anonymousCaller && visibility == mcpservers.VisibilityPublic,
		WWWAuthenticate:             wwwAuthenticate,
		// The census runs first so every parsed request is counted, including
		// those a later interceptor rejects — matching the hosted dispatch,
		// which records before the method switch can refuse a request.
		UserRequestObservationInterceptors: userRequestObservationInterceptors,
		UserRequestInterceptors:            userRequestInterceptors,
		// Speakeasy-served additions (linked skills) are attached by the
		// caller after the proxy is built.
		LocalAnswerers:  nil,
		ResponseEditors: nil,
		InitializeRequestInterceptors: []proxy.InitializeRequestInterceptor{
			NewInitializePostHogEventInterceptor(f.posthog, identity, logger),
		},
		RemoteMessageInterceptors:       nil,
		ToolsCallPreForwardInterceptors: toolsCallPreForwardInterceptors,
		ToolsCallRequestInterceptors:    toolsCallReqInterceptors,
		ToolsCallResponseInterceptors:   toolsCallResponseInterceptors,
		// Log and connection-outcome rows only: a call with no reply has
		// nothing to bill, scan, or record as a selected use.
		ToolsCallFailureInterceptors:  connections.withFailures([]proxy.ToolsCallFailureInterceptor{clickHouseLogInterceptor}),
		ToolsCallRefusalInterceptors:  connections.refusals(),
		JudgeListingAnswers:           connections.judgesListings(),
		KeepRateLimitStatus:           false,
		RequestFailureInterceptors:    connections.requestFailures(),
		RequestServedInterceptors:     connections.requestsServed(),
		ToolsListRequestInterceptors:  nil,
		ToolsListResponseInterceptors: toolsListRespInterceptors,
		ResourcesReadRequestInterceptors: []proxy.ResourcesReadRequestInterceptor{
			f.resourcesReadUsageLimitsInterceptor,
		},
		ResourcesReadResponseInterceptors: []proxy.ResourcesReadResponseInterceptor{
			f.resourcesReadUsageTrackingInterceptor.WithMCPServerID(identity.McpServerID),
		},
		ResourcesListRequestInterceptors:  nil,
		ResourcesListResponseInterceptors: nil,
	}
	if catalog != nil && identity.TunneledMCPServerID != "" {
		catalog.listSession = built.ListSessionTools
	}
	if catalog != nil && visibility == mcpservers.VisibilityPrivate {
		catalog.listUpstream = built.ListUpstreamTools
	}
	return built
}

// Dispositions supplies the proxy's shared metadata resolver to gateway discovery.
func (f *ProxyManager) Dispositions(ctx context.Context, mcpServerID, projectID string) (map[string]string, error) {
	dispositions, err := f.toolDispositions.Dispositions(ctx, mcpServerID, projectID)
	if err != nil {
		return nil, fmt.Errorf("resolve gateway tool dispositions: %w", err)
	}
	return dispositions, nil
}
