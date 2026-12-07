//nolint:exhaustruct_v5,wrapcheck // Composition intentionally relies on documented optional zero values.
package gram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/access"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/codemode"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/dashboards"
	"github.com/speakeasy-api/gram/server/internal/dataexports"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/externalmcp"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/identityproviderconnections"
	"github.com/speakeasy-api/gram/server/internal/internalsessionissuers"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	"github.com/speakeasy-api/gram/server/internal/mcpfeedback"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oktaresourceconnections"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	"github.com/speakeasy-api/gram/server/internal/platformmcp"
	"github.com/speakeasy-api/gram/server/internal/platformmcp/localfixture"
	"github.com/speakeasy-api/gram/server/internal/platformmcp/remotesessionprovider"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/platformmcp/setupcorpus"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/projects"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/analysisstatus"
	"github.com/speakeasy-api/gram/server/internal/risk/chatfindings"
	"github.com/speakeasy-api/gram/server/internal/risk/policycore"
	"github.com/speakeasy-api/gram/server/internal/sessionhandoff"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/sigint"
	"github.com/speakeasy-api/gram/server/internal/telemetry/analytics"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/toolsets"
	"github.com/speakeasy-api/gram/server/internal/widgets"
)

type platformMCPConfig struct {
	// AICatalog is the process-wide AI client catalog store.
	AICatalog *aivendors.Store

	// CustomDomainTargetSuffix is the normalized parent of designated CNAME destinations.
	CustomDomainTargetSuffix string
	// GatewaySessions shares dashboard session scoping and pagination.
	GatewaySessions platformmcp.GatewaySessionManagement
	// AgentAuthorizationChecks is the dashboard's authorization check listing
	// the agent identity reads use.
	AgentAuthorizationChecks platformmcp.AgentAuthorizationChecks
	DeploymentRedeploy       platformmcp.DeploymentRedeployManagement
	AssistantIdentity        platformmcp.AssistantIdentityManagement
	WorkloadAssertionReuse   platformmcp.WorkloadAssertionReuseManagement
	// InboundEMAUserIssuers and InboundEMARemoteIssuers are the organization
	// issuer management APIs the inbound EMA trust tools act through.
	InboundEMAUserIssuers   platformmcp.InboundEMAUserIssuerManagement
	InboundEMARemoteIssuers platformmcp.InboundEMARemoteIssuerManagement
	// Workspaces creates the first organization for a user who connects with
	// none. Nil refuses such a user, as before self-serve signup existed.
	Workspaces      platformmcp.WorkspaceProvisioner
	SignalAuthoring *sigint.Service
	Logger          *slog.Logger
	MeterProvider   metric.MeterProvider
	TracerProvider  trace.TracerProvider
	Mux             goahttp.Muxer
	DB              *pgxpool.Pool
	Redis           *redis.Client
	ServerURL       *url.URL
	DashboardURL    *url.URL
	// DashboardInspectClientID and DashboardInspectRedirectURIs are the
	// built-in Inspect client's current callbacks, reported in redirect host
	// inventories in place of its persisted registration.
	DashboardInspectClientID     string
	DashboardInspectRedirectURIs []string
	Environment                  string
	JWTSigningKey                string
	ProductFeatures              *productfeatures.Client
	IssuerGate                   *internalsessionissuers.Gate
	IssuerSigner                 *internalsessionissuers.Signer
	FeatureFlags                 feature.Provider
	DistributionAdmission        *admission.Guard
	Authz                        *authz.Engine
	Encryption                   *encryption.Client

	// UpstreamTokens opens stored upstream OAuth tokens over the process's
	// organization encryption.
	UpstreamTokens         *upstreamtokens.Tokens
	Identity               *identity.Resolver
	Sessions               *sessions.Manager
	Catalog                *externalmcp.CatalogService
	GuardianPolicy         *guardian.Policy
	RemoteChallengeManager *remotesessions.ChallengeManager
	IdentityCommitter      *remotesessions.IdentityCommitter
	AuditLogger            *audit.Logger
	AccessRoles            access.RoleProvider
	PluginPublisher        *plugins.Service
	PluginManagement       *plugins.Service
	// DataExportRouteTests is shared with the dashboard, so both spend the same allowances.
	DataExportRouteTests *dataexports.RouteTestCore
	// DirectoryReview backs the directory review tools with the dashboard's
	// access service, so they share its authorization, checks and audit.
	DirectoryReview        platformmcp.DirectoryReviewBackend
	PluginPublishSignaler  plugins.PluginSyncSignaler
	NetworkAccessAdmission networkaccess.EligibilityChecker
	PublicationRequests    plugins.PublicationRequests
	TemporalEnv            *tenv.Environment
	// ProjectCore is the projects management API's create and rename path,
	// shared so create_project and rename_project make exactly the projects
	// the dashboard makes. Nil keeps both tools visible as unavailable.
	ProjectCore *projects.Core
	Skills      platformmcp.SkillsManagement
	// CallbackOrigins resolves new-client redirect URIs shown in setup guides.
	CallbackOrigins remotesessions.CallbackOrigins
	// OutboundCallbackOrigin is the pinned origin of the identity provider
	// callback the Platform MCP OAuth login registers.
	OutboundCallbackOrigin *url.URL
	// SkillInsights is the ClickHouse read behind the skill insight tools.
	// Startup always supplies it; a nil reader keeps the tools registered as
	// stubs rather than answering with empty insights.
	SkillInsights            platformmcp.SkillInsightsReader
	RiskPolicyApprovals      policycore.ApprovalCoordinator
	RiskPolicySignaler       policycore.PolicySignaler
	RiskPolicyCache          policycore.PolicyCacheInvalidator
	RiskExclusionReconciler  risk.RiskExclusionReconciler
	RegistryDiscoveryEnabled bool
	// CodeModeAvailable lets gateway connection settings report whether Code
	// Mode is served. Nil reports it unavailable.
	CodeModeAvailable platformmcp.CodeModeAvailability
	// OrganizationGatewayListing lets MCP server connection settings report
	// whether the organization gateway lists the server. Nil omits it.
	OrganizationGatewayListing platformmcp.OrganizationGatewayListingReader
	// FunctionsDisabled is true when the deployment runs with the disabled
	// Functions provider, so creating an MCP server from functions refuses.
	FunctionsDisabled bool
	// CodeExecutor runs Platform MCP execute programs for connections the
	// discovery flag serves Code Mode. Nil keeps Code Mode unavailable.
	CodeExecutor codemode.Executor
	// ChannelsAccess is optional discovery; Channels authentication is composed separately.
	ChannelsAccess *platformmcp.ChannelsAccessService
	// RiskAnalysisDescriber reports the run state of a project's Watchdog
	// analysis. Nil keeps get_risk_analysis_status visible as a stub rather
	// than reporting a state nothing observed.
	RiskAnalysisDescriber analysisstatus.Describer
	RiskFindings          platformmcp.RiskFindingsReader
	// RiskFindingList is the ClickHouse read path for individual findings. It
	// also masks session recall digests, which are unavailable without it.
	RiskFindingList platformmcp.RiskFindingListReader
	// ChatRiskFindings serves chat metadata risk counts and filters from ClickHouse.
	// Nil registers list_chats as unavailable.
	ChatRiskFindings chatfindings.FindingReader
	// RiskFalsePositiveFindings receives dismissal state copies. Nil makes
	// the dismiss and restore tools fail rather than skip ClickHouse.
	RiskFalsePositiveFindings risk.FalsePositiveFindingsStore
	// Telemetry is the Speakeasy-owned ClickHouse read model the diagnostics tools
	// answer from. Nil disables them rather than serving an empty answer, which
	// a caller would read as "nothing is wrong".
	Telemetry platformmcp.DiagnosticsTelemetryReader
	// ToolUsage is the target-aware tool usage read behind
	// get_tool_usage_summary: the same pipeline the dashboard Insights board
	// reads. Nil keeps the
	// tool visible as unavailable rather than serving an empty breakdown.
	ToolUsage platformmcp.ToolUsageBreakdownReader
	// SessionCapture resolves the organization's metrics mode, which decides
	// what a project overview's active-user count measures. Shared with the
	// telemetry service so both surfaces answer from the same source.
	SessionCapture platformmcp.FeatureChecker
	// CanonicalIdentity applies the telemetry service's rollout-aware email fold
	// to usage attribution. Nil preserves literal identity buckets.
	CanonicalIdentity platformmcp.CanonicalIdentityGate
	// SessionPortability gates the session-recall tools (list_my_sessions /
	// continue_session). Sibling of SessionCapture: capture records sessions,
	// portability serves them back as redacted handoff digests.
	SessionPortability platformmcp.FeatureChecker
	// TelemetryDrilldown is the row-level half of the same read model. Nil
	// withholds the drill-down tools while leaving the overview-first entry
	// points serving.
	TelemetryDrilldown platformmcp.DrilldownTelemetryReader

	// GatewayActivity reads Organization Gateway activity across an
	// organization's projects. Nil keeps get_organization_gateway_activity
	// unavailable.
	GatewayActivity platformmcp.OrganizationGatewayActivityReader
	// UserSearch is the per-person read model behind search_users and
	// get_user_metrics_summary. Nil keeps both visible as unavailable.
	UserSearch platformmcp.UserSearchReader
	// ToolCallSearch is the bounded Tool Logs summary list and attribute key
	// inventory behind search_tool_calls and list_attribute_keys. Nil keeps
	// both visible as unavailable.
	ToolCallSearch platformmcp.ToolCallSearchReader
	// Analytics is the engine behind the three analytics tools, shared with
	// the analytics RPC. Nil keeps them visible as unavailable.
	Analytics platformmcp.AnalyticsEngine
	// ConversationAccess is the exact-resource gate shared with transcript reads.
	ConversationAccess analytics.ConversationAccess
	// Widgets is the widgets service behind the five widget tools, shared
	// with the widgets RPC. Nil keeps them visible as unavailable.
	Widgets *widgets.Service
	// Dashboards is the dashboards service behind the dashboard tools, shared
	// with the dashboards RPC. Nil keeps them visible as unavailable.
	Dashboards *dashboards.Service

	// WorkflowRun delivers shipped-workflow run reports to Speakeasy's own
	// analytics. Nil registers record_workflow_run as a stub, so the tool
	// refuses readably rather than vanishing from the catalogue.
	WorkflowRun platformmcp.WorkflowRunEmitter
	// RecentToolCalls reads only the bounded Tool Logs summary path.
	// Nil keeps the tool visible as unavailable rather than returning an empty list.
	RecentToolCalls platformmcp.RecentToolCallReader
	NetworkTraffic  platformmcp.MCPNetworkTrafficReader
	// EventFeed reads the org-scoped OpenTelemetry event feed. Nil keeps the
	// tool visible as unavailable rather than returning an empty list.
	EventFeed platformmcp.EventFeedReader
	// LogsEnabled is the same product-feature gate the dashboard Event Feed
	// uses. Nil, or a false result for the caller's organization, withholds
	// live organization-event reads.
	LogsEnabled     platformmcp.FeatureChecker
	ShadowInventory *access.Service
	// ServerIcons fetches a logo for each MCP server Platform MCP adds, the
	// same way the dashboard does. Nil leaves new servers without one.
	ServerIcons mcpservers.DefaultServerIconSetter
	// AssetStorage reads stored MCP server logos for result cards. Nil makes
	// every card show the server's first letter.
	AssetStorage assets.BlobStore
	ShadowReview *mcpapproval.Service
	LocalFixture *platformMCPLocalFixtureConfig
}

func recallRiskFindingReader(reader platformmcp.RiskFindingListReader) platformmcp.RecallRiskFindingReader {
	recall, _ := reader.(platformmcp.RecallRiskFindingReader)
	return recall
}

var platformMCPLocalFixtureLoopbackCIDRBlocks = []string{"127.0.0.0/8", "::1/128"}

const platformMCPLocalFixtureReadinessLifetime = 15 * time.Minute

// configurePlatformMCP composes the Platform MCP HTTP surfaces separately from
// the general server startup flow. Dashboard and MCP authentication remain at
// their respective transports; shared management reads are composed inside the
// Platform MCP runtime.
// AssistantSurface is what a project's managed assistant needs to reach the
// Platform MCP catalogue: the tools admitted to its audience, and the
// authorizer every one of its calls is rechecked against. Reviewed guides
// reach it through read_gram_doc rather than a second resource channel — the
// assistant's tool transport has no resources/* methods to serve.
type AssistantSurface struct {
	Tools      []platformmcp.Descriptor
	Authorizer platformmcp.Authorizer
	// ConsentSignIn lets a server card's Connect connect the server's sign-in
	// provider on its consent page. Nil when Platform MCP is not configured.
	ConsentSignIn *platformmcp.ConsentSignInConnector
}

func configurePlatformMCP(ctx context.Context, config platformMCPConfig) (AssistantSurface, error) {
	if config.LocalFixture != nil {
		return configureLocalFixturePlatformMCP(ctx, config)
	}
	return configureBrowserPlatformMCP(ctx, config)
}

func configureLocalFixturePlatformMCP(ctx context.Context, config platformMCPConfig) (AssistantSurface, error) {
	fixtureConfig := config.LocalFixture.Fixture
	if fixtureConfig == nil {
		return AssistantSurface{}, errors.New("local Platform MCP fixture configuration is incomplete")
	}
	if config.RegistryDiscoveryEnabled {
		fixtureConfig.SetRegistryPrefix("/platform-mcp/local-fixture/registry")
	}
	fixtureRegistry := externalmcp.NewRegistryClient(config.Logger, config.TracerProvider, config.GuardianPolicy, cache.NewRedisCacheAdapter(config.Redis)).WithAllowedCIDRBlocks(platformMCPLocalFixtureLoopbackCIDRBlocks...)
	if err := fixtureRegistry.ClearCache(ctx, fixtureConfig.Registry().URL); err != nil {
		return AssistantSurface{}, fmt.Errorf("clear local Platform MCP fixture registry cache: %w", err)
	}

	gate := platformmcp.NewOrganizationGate(config.ProductFeatures)
	authorizer := platformmcp.NewLiveOrgAdminAuthorizer(config.DB, config.Authz).WithDashboardURL(config.DashboardURL).WithServerURL(config.ServerURL)
	oauthTelemetry := platformmcp.NewOAuthTelemetry(config.Logger, config.MeterProvider)
	oauthStore := platformmcp.NewPostgresOAuthStore(config.DB).WithTelemetry(oauthTelemetry)
	oauth, err := platformmcp.NewOAuthHTTP(platformmcp.OAuthHTTPConfig{
		AICatalog:     config.AICatalog,
		BaseURL:       config.ServerURL,
		Environment:   config.Environment,
		Cache:         cache.NewRedisCacheAdapter(config.Redis),
		Store:         oauthStore,
		Identity:      config.Identity,
		Gate:          gate,
		Authorizer:    authorizer,
		Organizations: platformmcp.NewLiveOrganizationSelector(config.DB, authorizer),
		Workspaces:    config.Workspaces,
		Signer:        sessiontokens.NewSigner(config.JWTSigningKey),
		Encryption:    config.Encryption,
		Telemetry:     oauthTelemetry,
		Logger:        config.Logger,
		// Backs the inbound CIMD document fetcher's SSRF protection. Dynamic
		// client registration is refused, so without it the authorization
		// server admits no new clients.
		GuardianPolicy:     config.GuardianPolicy,
		MeterProvider:      config.MeterProvider,
		IDPCallbackBaseURL: config.OutboundCallbackOrigin,
	})
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create local Platform MCP OAuth service: %w", err)
	}
	authenticator, err := platformmcp.NewJWTAuthenticator(sessiontokens.NewSigner(config.JWTSigningKey), config.DB, config.Encryption, config.ServerURL)
	authenticator = authenticator.WithLogger(config.Logger)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create local Platform MCP authenticator: %w", err)
	}

	chaining := platformMCPIdentityChaining(config)
	fixtureOAuth := localfixture.NewOAuthHTTP(fixtureConfig)
	fixtureMCP := localfixture.NewMCPHTTP(fixtureOAuth)
	catalog := platformmcp.NewDynamicRegistryCatalogSources(func(ctx context.Context) ([]platformmcp.RegistryCatalogSource, error) {
		browserSources, err := loadBrowserPlatformMCPCatalogDescriptors(ctx, config.Catalog)
		if err != nil {
			return nil, err
		}
		return append(browserSources, platformmcp.RegistryCatalogSource{Client: fixtureRegistry, Descriptors: []platformmcp.CatalogDescriptor{fixtureConfig.CatalogDescriptor()}}), nil
	})
	store, err := platformmcp.NewRegistrationStore(config.DB)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create local Platform MCP registration store: %w", err)
	}
	store = store.WithServerIcons(config.ServerIcons)
	registrationGate := platformmcp.NewCatalogRegistrationGate(gate)
	fixtureAdapter := remotesessionprovider.New(
		config.GuardianPolicy,
		config.RemoteChallengeManager,
		remotesessionprovider.Descriptor{
			ProviderKey:                localfixture.ProviderKey,
			RemoteSessionIssuerID:      fixtureConfig.RemoteSessionIssuerID(),
			StreamableHTTPURL:          fixtureConfig.RemoteURL(),
			ProviderSetupCompletionURL: oauth.ProviderSetupCompletionURL(),
			Resource:                   fixtureConfig.RemoteURL(),
			TestOnlyAllowedCIDRBlocks:  platformMCPLocalFixtureLoopbackCIDRBlocks,
			TestOnlyReadinessLifetime:  platformMCPLocalFixtureReadinessLifetime,
		},
		localfixture.NewClientConfigurator(fixtureConfig, fixtureOAuth, config.DB, config.GuardianPolicy),
	).WithIdentityChaining(chaining)
	adapters := platformmcp.NewProviderAdapters([]platformmcp.ProviderAdapter{fixtureAdapter})
	limitStore := ratelimit.NewRedisStore(config.Redis)
	newBudget := func(connectionName, organizationName string) platformmcp.OperationBudget {
		return platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, connectionName, ratelimit.PerMinute(5), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, organizationName, ratelimit.PerMinute(50), ratelimit.WithMetrics(config.MeterProvider)),
		}
	}
	budgets := platformmcp.OperationBudgets{
		Catalog:      newBudget(platformmcp.CatalogConnectionLimitName, platformmcp.CatalogOrganizationLimitName),
		Registration: newBudget(platformmcp.RegistrationConnectionLimitName, platformmcp.RegistrationOrganizationLimitName),
		ReviewRequests: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.ReviewRequestConnectionLimitName, ratelimit.PerMinute(platformmcp.ReviewRequestsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.ReviewRequestOrganizationLimitName, ratelimit.PerMinute(platformmcp.ReviewRequestsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		Handoff:    newBudget(platformmcp.HandoffConnectionLimitName, platformmcp.HandoffOrganizationLimitName),
		SetupStart: newBudget(platformmcp.SetupConnectionLimitName, platformmcp.SetupOrganizationLimitName),
		Repair:     newBudget(platformmcp.RepairConnectionLimitName, platformmcp.RepairOrganizationLimitName),
		// Documentation search is metered on its own allowances rather than the
		// shared five-per-minute budget: retrieval is in-process and reading is
		// what the corpus is for, so a caller researching a setup should not
		// spend the budget that its registration call needs.
		Docs: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.DocsConnectionLimitName, ratelimit.PerMinute(platformmcp.DocsQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.DocsOrganizationLimitName, ratelimit.PerMinute(platformmcp.DocsQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		Skills: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.SkillsConnectionLimitName, ratelimit.PerMinute(platformmcp.SkillsOperationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.SkillsOrganizationLimitName, ratelimit.PerMinute(platformmcp.SkillsOperationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		LifecycleMetadata: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.LifecycleConnectionLimitName, ratelimit.PerMinute(platformmcp.LifecycleOperationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.LifecycleOrganizationLimitName, ratelimit.PerMinute(platformmcp.LifecycleOperationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		RiskFindings: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.RiskFindingsConnectionLimitName, ratelimit.PerMinute(platformmcp.RiskFindingsQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.RiskFindingsOrganizationLimitName, ratelimit.PerMinute(platformmcp.RiskFindingsQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		RiskMutations: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.RiskMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.RiskMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.RiskMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.RiskMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},

		// Diagnostics are read-only aggregate queries an administrator runs
		// while investigating, so they are metered well above the shared
		// five-per-minute mutation budget.
		Diagnostics: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.DiagnosticsConnectionLimitName, ratelimit.PerMinute(platformmcp.DiagnosticQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.DiagnosticsOrganizationLimitName, ratelimit.PerMinute(platformmcp.DiagnosticQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		Plugins: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.PluginsConnectionLimitName, ratelimit.PerMinute(platformmcp.PluginQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.PluginsOrganizationLimitName, ratelimit.PerMinute(platformmcp.PluginQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		AccessReads: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.AccessReadsConnectionLimitName, ratelimit.PerMinute(platformmcp.AccessReadQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.AccessReadsOrganizationLimitName, ratelimit.PerMinute(platformmcp.AccessReadQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		AccessRoleMutations: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.AccessRoleMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.AccessRoleMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.AccessRoleMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.AccessRoleMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		// Metered separately and lower: personal-data reads (this and session
		// recall below, each on its own budget) must not be fundable by
		// spending the ordinary diagnostic allowance.
		SensitiveDiagnostics: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.SensitiveDiagnosticsConnectionLimitName, ratelimit.PerMinute(platformmcp.SensitiveDiagnosticQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.SensitiveDiagnosticsOrganizationLimitName, ratelimit.PerMinute(platformmcp.SensitiveDiagnosticQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		// Session recall serves whole-transcript digests, so it is metered on
		// its own low allowance that no other budget can fund.
		SensitiveSessionRecall: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.SessionRecallConnectionLimitName, ratelimit.PerMinute(platformmcp.SessionRecallsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.SessionRecallOrganizationLimitName, ratelimit.PerMinute(platformmcp.SessionRecallsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		// Team memory returns masked summaries and memos; its own allowance
		// keeps it from starving session recall and the reverse.
		TeamMemory: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.TeamMemoryConnectionLimitName, ratelimit.PerMinute(platformmcp.TeamMemoryCallsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.TeamMemoryOrganizationLimitName, ratelimit.PerMinute(platformmcp.TeamMemoryCallsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		// The second drill-down cap: what a connection may accumulate over ten
		// minutes, rather than how often it may call. Both buckets refill over
		// that window, so a caller paging steadily under the per-minute rate
		// still runs out of rows before it has walked a whole window.
		DrilldownVolume: platformmcp.DrilldownVolumeBudget{
			Rows: ratelimit.New(limitStore, platformmcp.DrilldownRowsLimitName, ratelimit.Rate{
				Tokens:   platformmcp.DrilldownRowsPerConnectionPerWindow,
				Interval: platformmcp.DrilldownVolumeWindow,
				Burst:    platformmcp.DrilldownRowsPerConnectionPerWindow,
			}, ratelimit.WithMetrics(config.MeterProvider)),
			MetricQueries: ratelimit.New(limitStore, platformmcp.DrilldownMetricQueriesLimitName, ratelimit.Rate{
				Tokens:   platformmcp.DrilldownMetricQueriesPerConnectionPerWindow,
				Interval: platformmcp.DrilldownVolumeWindow,
				Burst:    platformmcp.DrilldownMetricQueriesPerConnectionPerWindow,
			}, ratelimit.WithMetrics(config.MeterProvider)),
		},
	}
	if !budgets.Valid() {
		return AssistantSurface{}, errors.New("local Platform MCP operation budgets are incomplete")
	}
	telemetry := platformmcp.NewLifecycleTelemetry(config.Logger, config.MeterProvider)
	riskTelemetry := platformmcp.NewRiskTelemetry(config.Logger, config.MeterProvider)
	readiness := platformmcp.NewReadinessService(
		store,
		registrationGate,
		adapters,
		ratelimit.New(limitStore, platformmcp.ForcedReadinessProbeLimit, ratelimit.PerMinute(platformmcp.ForcedReadinessProbesPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		budgets.Repair,
		platformmcp.NewRemoteMCPReadinessProber(config.AICatalog, config.Logger, config.DB, config.Encryption, config.GuardianPolicy, config.RemoteChallengeManager).WithIdentityChaining(chaining),
	).WithTelemetry(telemetry)
	lifecycleMetadata, err := newPlatformMCPLifecycleMetadataService(config)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create Platform MCP lifecycle metadata service: %w", err)
	}
	lifecycleVisibility, err := newPlatformMCPLifecycleVisibilityService(config, readiness)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create Platform MCP lifecycle visibility service: %w", err)
	}
	shadowReviewLinks := platformmcp.NewShadowMCPReviewLinkService(config.DashboardURL, platformmcp.NewPostgresOrganizationSlugResolver(config.DB))
	registrations := platformmcp.NewRegistrationService(catalog, registrationGate, store).
		WithDirectRemoteInspector(platformmcp.NewGuardianDirectRemoteInspector(config.GuardianPolicy)).
		WithLifecycleMetadata(lifecycleMetadata).
		WithLifecycleVisibility(lifecycleVisibility).
		WithOperationBudgets(budgets).
		WithReadiness(readiness).
		WithDashboardURL(config.DashboardURL).
		WithIdentityProviderAttachment(platformmcp.NewCatalogIdentityProviderAttachmentService(config.Logger, config.MeterProvider, config.DB, config.IdentityCommitter, config.GuardianPolicy, config.ServerURL)).
		WithClientAdmission(platformmcp.NewClientAdmissionService(config.DB, config.AuditLogger).WithDashboardInspectClientRedirects(config.DashboardInspectClientID, config.DashboardInspectRedirectURIs)).
		WithCardLogos(config.Logger, config.DB, config.AssetStorage).
		WithCatalogLogos(config.Logger, config.GuardianPolicy.PooledClient()).
		WithSignInConnectLinks(config.DB, config.ServerURL).
		WithTelemetry(telemetry)
	dashboardSetupStarter := platformmcp.NewDashboardSetupService(store, registrationGate, authorizer, adapters, budgets.SetupStart)
	feedback := platformmcp.NewFeedbackService(config.DB)
	workflowRun := platformmcp.NewWorkflowRunService(config.Logger, config.WorkflowRun)
	setupResources, err := platformMCPSetupResources(config)
	if err != nil {
		return AssistantSurface{}, err
	}
	pluginAssignmentMutationBudget := platformmcp.OperationBudget{
		Connection:   ratelimit.New(limitStore, platformmcp.PluginAssignmentMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.PluginAssignmentMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		Organization: ratelimit.New(limitStore, platformmcp.PluginAssignmentMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.PluginAssignmentMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
	}
	organizationSlugs := platformmcp.NewPostgresOrganizationSlugResolver(config.DB)
	distributionAdmissionReads := platformmcp.NewShadowDistributionReadService(config.Logger, config.DB)
	pluginInventory := platformmcp.NewPluginsService(config.DB, budgets.Plugins, config.JWTSigningKey).
		WithAuthorization(config.Authz).
		WithRemoteSessions(config.RemoteChallengeManager).
		WithIdentityChaining(chaining).
		WithInstallLinks(config.DashboardURL, config.ServerURL).
		WithOrganizationHosts(config.CallbackOrigins.OrganizationHosts, config.Logger).
		WithAssignmentMutations(config.FeatureFlags, organizationSlugs, config.AuditLogger, pluginAssignmentMutationBudget).
		WithMetadataMutations(config.Logger, plugins.NewPluginMetadataCore(config.AuditLogger, config.PublicationRequests), platformMCPPluginMetadataBudget(config, limitStore)).
		WithPublicationRequests(config.PublicationRequests).
		WithDistributionAdmission(config.DistributionAdmission).
		WithDistributionAdmissionReads(distributionAdmissionReads)
	if err := withPlatformMCPPublicationEvidence(pluginInventory, config); err != nil {
		return AssistantSurface{}, err
	}
	pluginInventory.WithRepublish(config.PublicationRequests, config.PluginPublishSignaler, platformmcp.OperationBudget{
		Connection:   ratelimit.New(limitStore, platformmcp.PluginRepublishConnectionLimitName, ratelimit.PerMinute(platformmcp.PluginRepublishesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		Organization: ratelimit.New(limitStore, platformmcp.PluginRepublishOrganizationLimitName, ratelimit.PerMinute(platformmcp.PluginRepublishesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
	})
	// Without Temporal there is no publish workflow to describe, so the latest
	// attempt is reported as unavailable rather than as a call that always fails.
	if config.TemporalEnv != nil {
		pluginInventory.WithPublishStatus(&background.TemporalPluginPublisher{TemporalEnv: config.TemporalEnv})
	}
	if config.PluginManagement != nil {
		pluginInventory.WithServerRemoval(config.PluginManagement).WithAutoSyncGuard(config.PluginManagement)
	}
	accessReads := platformmcp.NewAccessReadService(config.Logger, config.DB, budgets.AccessReads, config.JWTSigningKey)
	if config.DirectoryReview != nil {
		accessReads.WithDirectoryReview(config.DirectoryReview)
	}
	accessRoleMutations, accessRoleMutationErr := platformmcp.NewAccessRoleMutationService(accessReads, config.FeatureFlags, budgets.AccessRoleMutations, config.JWTSigningKey, access.NewRoleManager(config.Logger, config.DB, config.AccessRoles, config.AuditLogger, config.PublicationRequests, config.DistributionAdmission).WithPluginPublisher(config.PluginPublishSignaler))
	if accessRoleMutationErr != nil {
		config.Logger.WarnContext(ctx, "Platform MCP access role mutations unavailable", attr.SlogError(accessRoleMutationErr))
	}
	accessRoleMutations = accessRoleMutations.WithAuthClientAudit(config.AuditLogger)
	distributions := newPlatformMCPDistributionService(config, pluginInventory).
		WithDistributionAdmission(config.DistributionAdmission).
		WithShadowMCPStanding(distributionAdmissionReads, shadowReviewLinks).
		WithAdministratorAuthorization(config.Authz)

	// Keep the local fixture on its original paths unless discovery owns them.
	registryPrefix := ""
	if config.RegistryDiscoveryEnabled {
		registryPrefix = "/platform-mcp/local-fixture/registry"
	}
	registryHandler := localfixture.NewRegistryHTTP(fixtureConfig).Handler()
	if registryPrefix != "" {
		registryHandler = http.StripPrefix(registryPrefix, registryHandler)
	}
	config.Mux.Handle(http.MethodGet, registryPrefix+"/v0.1/servers", registryHandler.ServeHTTP)
	config.Mux.Handle(http.MethodGet, fixtureConfig.RegistryDetailsPath(), registryHandler.ServeHTTP)
	config.Mux.Handle(http.MethodGet, "/.well-known/oauth-authorization-server/platform-mcp/local-fixture", fixtureOAuth.Handler().ServeHTTP)
	config.Mux.Handle(http.MethodGet, "/platform-mcp/local-fixture/authorize", fixtureOAuth.Handler().ServeHTTP)
	config.Mux.Handle(http.MethodPost, "/platform-mcp/local-fixture/register", fixtureOAuth.Handler().ServeHTTP)
	config.Mux.Handle(http.MethodPost, "/platform-mcp/local-fixture/token", fixtureOAuth.Handler().ServeHTTP)
	config.Mux.Handle(http.MethodPost, "/platform-mcp/local-fixture/revoke", fixtureOAuth.Handler().ServeHTTP)
	config.Mux.Handle(http.MethodPost, "/platform-mcp/local-fixture/mcp", fixtureMCP.Handler().ServeHTTP)

	skillAuthoring := platformmcp.NewSkillsService(config.Skills, platformmcp.NewPostgresSkillTargets(config.DB), store, config.Authz, registrationGate, budgets.Skills).
		WithInsights(config.SkillInsights, budgets.Diagnostics)
	platformReader := platformmcp.NewPostgresReader(config.Logger, config.DB).
		WithCustomDomainTargetSuffix(config.CustomDomainTargetSuffix).
		WithCodeModeAvailability(config.CodeModeAvailable).
		WithOrganizationGatewayListing(config.OrganizationGatewayListing).
		WithFunctionsDisabled(config.FunctionsDisabled).
		WithXAAReadiness(oktaresourceconnections.NewService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, config.AuditLogger, config.FeatureFlags), newPlatformMCPOktaSignIn(config), config.FeatureFlags).
		WithInternalSessionIssuer(config.IssuerGate).
		WithInboundEMATrust(config.InboundEMAUserIssuers, config.InboundEMARemoteIssuers).
		WithXAAIdentityChaining(chaining, config.OutboundCallbackOrigin).
		WithAuthorization(config.Authz).
		WithReviewRequests(config.ShadowReview, budgets.ReviewRequests).
		WithShadowMCPReviewLinks(shadowReviewLinks).
		WithDataExports(config.Encryption, config.DashboardURL).
		WithDataExportMutations(config.AuditLogger, config.DashboardURL).
		WithDataExportRouteToggle(newPlatformMCPDataExportRouteToggle(config, authorizer, limitStore)).
		WithDataExportTestEvent(platformmcp.NewDataExportTestEventService(config.Logger, config.DB, config.DataExportRouteTests, authorizer)).
		WithCanonicalIdentityGate(config.CanonicalIdentity).
		WithRecentToolCalls(config.RecentToolCalls, config.DashboardURL).
		WithMCPNetworkTraffic(config.NetworkTraffic, config.LogsEnabled).
		WithOrganizationEvents(config.EventFeed, config.LogsEnabled, config.DashboardURL).
		WithNetworkIngressStatus(config.DashboardURL).
		WithFreeTrialStatus(config.FeatureFlags, config.DashboardURL, config.ServerURL).
		WithRiskAnalysisStatus(platformmcp.NewRiskAnalysisStatusService(config.Logger, config.DB, config.RiskAnalysisDescriber)).
		WithRiskFindings(platformmcp.NewRiskFindingsService(config.DB, config.RiskFindings, config.JWTSigningKey), budgets.RiskFindings).
		WithRiskFindingList(platformmcp.NewRiskFindingListService(config.DB, config.RiskFindingList, config.JWTSigningKey), budgets.RiskFindings).
		// Metered on the sensitive allowance: a chat page carries masked
		// participants and person references, like the drill-down reads.
		WithChatMetadata(platformmcp.NewChatMetadataService(config.DB, config.Authz, chatfindings.New(config.DB, config.ChatRiskFindings), budgets.SensitiveDiagnostics, config.JWTSigningKey)).
		WithChatSearch(platformmcp.NewChatSearchService(config.DB, config.Authz, config.AuditLogger, budgets.SensitiveSessionRecall, config.JWTSigningKey)).
		WithTeamMemory(platformmcp.NewTeamMemoryService(config.DB, config.Authz, config.AuditLogger, budgets.TeamMemory, platformmcp.NewChatSearchRedactor())).
		// The feedback service runs the dashboard's own mcp:read check on the
		// exact server; the read is metered like the other diagnostic reads.
		WithMCPFeedback(platformmcp.NewMCPFeedbackReadService(mcpfeedback.NewService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, config.AuditLogger), budgets.Diagnostics)).
		WithOrganizationGateway(platformmcp.NewOrganizationGatewayService(config.DB, config.ServerURL).WithOrganizationHosts(config.CallbackOrigins.OrganizationHosts)).
		WithGatewaySessions(config.GatewaySessions).
		WithAgentIdentityReads(platformmcp.NewAgentIdentityReadService(config.Logger, config.DB, config.UpstreamTokens, config.Authz, config.AgentAuthorizationChecks, budgets.Diagnostics)).
		WithChannelsAccess(config.ChannelsAccess).
		WithToolExposure(newPlatformMCPToolExposure(config, authorizer, limitStore)).
		WithGateways(newPlatformMCPGateways(config, authorizer, limitStore)).
		WithProjectLifecycle(newPlatformMCPProjectLifecycle(config, authorizer, limitStore))
	platformReader.WithDeploymentRedeploy(newPlatformMCPDeploymentRedeploy(config, platformReader, limitStore))
	platformReader.WithWorkloadAssertionReuse(config.WorkloadAssertionReuse)
	// Metered on the diagnostics allowance, like the other aggregate reads.
	platformReader.WithAnalytics(platformmcp.NewAnalyticsService(config.Logger, config.Analytics, config.FeatureFlags, organizationSlugs, platformReader, budgets.Diagnostics, config.ProductFeatures).WithConversationAccess(config.ConversationAccess))
	platformReader.WithWidgets(platformmcp.NewWidgetService(config.Logger, config.Widgets, platformReader, config.Authz, config.FeatureFlags, organizationSlugs, config.JWTSigningKey))
	platformReader.WithDashboards(platformmcp.NewDashboardsService(config.Logger, config.Dashboards, platformReader, config.Authz, config.FeatureFlags, organizationSlugs, config.JWTSigningKey))
	attachDeviceProfiles(platformReader, config)
	attachShadowInventory(platformReader, config, budgets.SensitiveDiagnostics)
	attachShadowAI(platformReader, config, authorizer, budgets.SensitiveDiagnostics)
	attachDeviceCoverage(platformReader, config, budgets.SensitiveDiagnostics)
	attachOrganizationGatewayActivity(platformReader, config, budgets.Diagnostics)
	diagnostics := platformmcp.NewDiagnosticsService(config.DB, config.Telemetry, config.SessionCapture, platformReader, readiness, budgets.Diagnostics).
		WithCanonicalIdentityGate(config.CanonicalIdentity).
		WithToolUsageBreakdown(config.ToolUsage).
		WithDrilldown(config.TelemetryDrilldown, config.JWTSigningKey, budgets.SensitiveDiagnostics, budgets.DrilldownVolume, platformmcp.NewPostgresDrilldownAuditor(config.DB)).
		WithUserSearch(config.UserSearch).
		WithToolCallSearch(config.ToolCallSearch).
		WithAuthorization(config.Authz)
	sessionRecall := platformmcp.NewSessionRecallService(config.Logger, config.DB, platformrepo.New(config.DB), audit.NewLogger(), config.SessionPortability, recallRiskFindingReader(config.RiskFindingList), budgets.SensitiveSessionRecall).
		WithHandoffMinter(sessionhandoff.NewSessionHandoffMinter(config.Logger, config.DB, config.AssetStorage, config.ServerURL.String(), audit.NewLogger()))
	riskMutationControls, err := platformmcp.NewRiskMutationControls(config.DB, config.FeatureFlags, platformmcp.NewPostgresOrganizationSlugResolver(config.DB), budgets.RiskMutations, config.JWTSigningKey)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create local Platform MCP risk mutation controls: %w", err)
	}
	riskMutations, err := platformmcp.NewRiskMutationHandlers(
		config.DB,
		riskMutationControls,
		risk.NewPolicyMutationCore(config.DB, config.AuditLogger, config.RiskPolicyApprovals, config.RiskPolicySignaler, config.RiskPolicyCache),
		risk.NewExclusionMutationCore(config.Logger, config.DB, config.AuditLogger, config.RiskExclusionReconciler, config.JWTSigningKey),
		risk.NewFalsePositiveCore(config.AuditLogger, config.RiskFalsePositiveFindings),
	)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create local Platform MCP risk policy mutations: %w", err)
	}
	runtime := platformmcp.NewRuntimeWithRiskMutations(
		config.Logger,
		authenticator,
		gate,
		authorizer,
		oauth.ProtectedResourceURL(),
		config.JWTSigningKey,
		platformReader,
		catalog,
		registrations,
		platformmcp.NewPostgresReadinessRecorder(config.DB),
		// The fixture guide plus the reviewed corpus: local runs exercise the
		// synthetic provider, but they must see the same real guides production
		// serves or a corpus defect would only ever surface in production.
		append(fixtureConfig.SetupResources(), setupResources...),
		feedback,
		platformmcp.NewOnboardingService(config.DB),
		distributions,
		skillAuthoring,
		diagnostics,
		workflowRun,
		pluginInventory,
		sessionRecall,
		riskMutations,
		fixtureConfig.CatalogDescriptor(),
		accessReads,
		accessRoleMutations,
		platformmcp.NewAssistantIdentityService(config.AssistantIdentity, platformReader),
		platformmcp.NewSignalAuthoringService(config.SignalAuthoring, platformReader, config.Authz, config.JWTSigningKey),
		newPlatformMCPConnectionMutations(config),
	).WithAICatalog(config.AICatalog).WithOAuthTelemetry(oauthTelemetry).WithRiskTelemetry(riskTelemetry).WithDashboardLinks(config.DashboardURL, config.ServerURL, config.DB).WithDiscovery(platformmcp.DiscoveryConfig{Flags: config.FeatureFlags, CodeExecutor: config.CodeExecutor, CodeModeAvailable: config.CodeModeAvailable})
	runtime, err = withPlatformMCPSkills(runtime, config)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("serve local Platform MCP skills: %w", err)
	}
	oauth.Attach(config.Mux)
	platformmcp.NewDashboardSetupHTTP(dashboardSetupStarter, config.Sessions).Attach(config.Mux)
	platformmcp.AttachManagement(config.Mux, platformmcp.NewManagementService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, gate, authorizer, config.ServerURL.JoinPath("platform-mcp").String(), registrations, readiness, distributions, config.JWTSigningKey, catalog))
	o11y.AttachHandler(config.Mux, http.MethodPost, platformmcp.Path, runtime.Handler().ServeHTTP)
	return AssistantSurface{Tools: runtime.AssistantTools(), Authorizer: authorizer, ConsentSignIn: platformmcp.NewConsentSignInConnector(config.DB, registrations, authorizer)}, nil
}

// withPlatformMCPSkills serves the embedded Platform MCP skills over the
// Skills extension on the external endpoint, behind the skills-over-mcp flag.
func withPlatformMCPSkills(runtime *platformmcp.Runtime, config platformMCPConfig) (*platformmcp.Runtime, error) {
	catalog, err := mcpskills.NewEmbeddedCatalog()
	if err != nil {
		return nil, fmt.Errorf("load embedded skill catalog: %w", err)
	}
	return runtime.WithSkills(catalog, platformmcp.NewFeatureSkillsGate(config.Logger, config.FeatureFlags, platformmcp.NewPostgresOrganizationSlugResolver(config.DB)))
}

// attachShadowInventory keeps the Shadow MCP tools registered on both browser
// and local-fixture surfaces. Missing dependencies degrade to stable
// unavailable descriptors, but the capability loss is logged rather than
// silently hidden.
//
// It deliberately does NOT attach the Shadow AI reads. They are
// organization-scoped and depend on the detection inventory and the scan
// library, none of which this constructor supplies, so hanging them off its
// success would report them unavailable whenever an unrelated Shadow MCP
// dependency is missing. Callers attach the two independently.
func attachShadowInventory(reader *platformmcp.PostgresReader, config platformMCPConfig, budget platformmcp.OperationBudget) bool {
	shadowInventory, err := platformmcp.NewShadowInventoryService(config.ShadowInventory, config.ShadowReview, platformrepo.New(config.DB), budget, config.JWTSigningKey)
	if err != nil {
		config.Logger.WarnContext(context.Background(), "platform mcp shadow inventory unavailable", attr.SlogError(err))
		return false
	}
	shadowInventory.WithDistributionAdmissionReads(platformmcp.NewShadowDistributionReadService(config.Logger, config.DB))
	reader.WithShadowInventory(shadowInventory)
	return true
}

// attachShadowAI registers the Shadow AI reads — what enrolled devices are
// running, and what the agents probe for. Organization-scoped, so unlike the
// MCP half it needs no project resolver or cursor key; it needs the live
// org:admin authorizer, because the per-tool user and device counts are
// attribution the dashboard withholds below that grant.
func attachShadowAI(reader *platformmcp.PostgresReader, config platformMCPConfig, authorizer platformmcp.Authorizer, budget platformmcp.OperationBudget) {
	service := platformmcp.NewShadowAIService(
		config.ShadowInventory,
		platformmcp.NewPostgresShadowAILibrary(agentrepo.New(config.DB)),
		authorizer,
		budget,
	)
	if service == nil {
		config.Logger.WarnContext(context.Background(), "platform mcp shadow ai unavailable")
		return
	}
	reader.WithShadowAI(service)
}

// attachOrganizationGatewayActivity registers the Organization Gateway
// activity read, authorized live on org:read like the dashboard's tab.
func attachOrganizationGatewayActivity(reader *platformmcp.PostgresReader, config platformMCPConfig, budget platformmcp.OperationBudget) {
	if config.GatewayActivity == nil {
		return
	}
	service := platformmcp.NewOrganizationGatewayActivityService(config.DB, config.GatewayActivity, config.Authz, budget)
	if service == nil {
		config.Logger.WarnContext(context.Background(), "platform mcp organization gateway activity unavailable")
		return
	}
	reader.WithOrganizationGatewayActivity(service)
}

// attachDeviceProfiles registers the device profile tools over the
// deviceProfiles management API, which authorizes and audits each call.
func attachDeviceProfiles(reader *platformmcp.PostgresReader, config platformMCPConfig) {
	service := platformmcp.NewDeviceProfilesService(
		config.Logger,
		deviceprofiles.NewService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, config.AuditLogger),
		config.DB,
	)
	if service == nil {
		config.Logger.WarnContext(context.Background(), "platform mcp device profiles unavailable")
		return
	}
	reader.WithDeviceProfiles(service)
}

// attachDeviceCoverage registers the MDM coverage reads, authorized live on
// org:read like the dashboard's device pages.
func attachDeviceCoverage(reader *platformmcp.PostgresReader, config platformMCPConfig, budget platformmcp.OperationBudget) {
	service := platformmcp.NewDeviceCoverageService(
		deviceintegrations.NewReader(config.Logger, config.DB, config.FeatureFlags),
		config.Authz,
		budget,
	)
	if service == nil {
		config.Logger.WarnContext(context.Background(), "platform mcp device coverage unavailable")
		return
	}
	reader.WithDeviceCoverage(service)
}

// platformMCPSetupResources builds the reviewed setup corpus this deployment
// serves. A failure here is a composition failure, not a degraded feature: a
// corpus that silently lost a provider looks exactly like one that never
// covered it, and the model would be left to invent the steps.
func platformMCPSetupResources(config platformMCPConfig) ([]platformmcp.SetupResource, error) {
	// The redirect_uri a newly created client registers, derived the same way
	// externalmcp, remotesessions, and the dashboard derive it.
	callbackURL := remotesessions.RemoteLoginCallbackURL(config.CallbackOrigins.ForNewClient(true))
	if config.CallbackOrigins.OrganizationHosts != nil {
		callbackURL = "{{organization_oauth_callback_url}}"
	}
	resources, err := setupcorpus.Build(setupcorpus.Options{OAuthCallbackURL: callbackURL})
	if err != nil {
		return nil, fmt.Errorf("build platform mcp setup corpus: %w", err)
	}
	if config.CallbackOrigins.OrganizationHosts != nil {
		resources = platformmcp.WithSetupCallbackResolver(resources, callbackURL, func(ctx context.Context, organizationID string) (string, error) {
			base, err := config.CallbackOrigins.ResolveNewClientBaseURL(ctx, config.DB, organizationID)
			if err != nil {
				return "", err
			}
			return remotesessions.RemoteLoginCallbackURL(config.CallbackOrigins.ForClient(base)), nil
		})
	}
	return resources, nil
}

func newPlatformMCPLifecycleMetadataService(config platformMCPConfig) (*platformmcp.LifecycleMetadataService, error) {
	return platformmcp.NewLifecycleMetadataService(config.DB, func(ctx context.Context, tx pgx.Tx, existing mcpserversrepo.McpServer, input platformmcp.LifecycleMetadataUpdate) (mcpserversrepo.McpServer, error) {
		name := input.Name
		return mcpservers.UpdateMCPServerLifecycleInTransaction(ctx, tx, config.AuditLogger, existing, mcpservers.LifecycleUpdateInput{
			OrganizationID:         input.OrganizationID,
			ProjectID:              input.ProjectID,
			ActorUserID:            input.ActorUserID,
			ActorEmail:             nil,
			ServerID:               input.ServerID,
			Name:                   &name,
			Visibility:             existing.Visibility,
			EnvironmentID:          existing.EnvironmentID,
			UserSessionIssuerID:    existing.UserSessionIssuerID,
			ClearUserSessionIssuer: false,
			RemoteMcpServerID:      existing.RemoteMcpServerID,
			TunneledMcpServerID:    existing.TunneledMcpServerID,
			ToolsetID:              existing.ToolsetID,
			UnproxiedMcpServerID:   existing.UnproxiedMcpServerID,
			ToolVariationsGroupID:  existing.ToolVariationsGroupID,
		})
	}, config.JWTSigningKey)
}

func newPlatformMCPLifecycleVisibilityService(config platformMCPConfig, readiness *platformmcp.ReadinessService) (*platformmcp.LifecycleVisibilityService, error) {
	service, err := platformmcp.NewLifecycleVisibilityService(config.DB, config.AuditLogger, mcpservers.LockMCPServerVisibilityDependencies, func(ctx context.Context, tx pgx.Tx, existing mcpserversrepo.McpServer, input platformmcp.LifecycleVisibilityUpdate) (platformmcp.LifecycleVisibilityUpdateResult, error) {
		updated, err := mcpservers.UpdateMCPServerVisibilityInTransaction(ctx, tx, config.AuditLogger, existing, mcpservers.LifecycleUpdateInput{
			OrganizationID:         input.OrganizationID,
			ProjectID:              input.ProjectID,
			ActorUserID:            input.ActorUserID,
			ActorEmail:             nil,
			ServerID:               input.ServerID,
			Name:                   nil,
			Visibility:             input.Visibility,
			EnvironmentID:          existing.EnvironmentID,
			UserSessionIssuerID:    existing.UserSessionIssuerID,
			ClearUserSessionIssuer: false,
			RemoteMcpServerID:      existing.RemoteMcpServerID,
			TunneledMcpServerID:    existing.TunneledMcpServerID,
			ToolsetID:              existing.ToolsetID,
			UnproxiedMcpServerID:   existing.UnproxiedMcpServerID,
			ToolVariationsGroupID:  existing.ToolVariationsGroupID,
		})
		if err != nil {
			return platformmcp.LifecycleVisibilityUpdateResult{}, err
		}
		return platformmcp.LifecycleVisibilityUpdateResult{Server: updated.Server, ClearedRootDomainIDs: updated.ClearedRootDomainIDs}, nil
	}, func(ctx context.Context, projectID uuid.UUID, userID, commitMessage string) error {
		if config.PluginPublisher == nil {
			return fmt.Errorf("plugin publishing is not configured")
		}
		_, err := config.PluginPublisher.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: projectID, CreatedByUserID: userID, CommitMessage: commitMessage, SkipIfUnchanged: true, IncludePausedPlugins: false})
		return err
	}, platformMCPReconcileCustomDomains(config), readiness, config.JWTSigningKey)
	if err != nil {
		return nil, err
	}
	return service.WithDistributionAdmission(config.DistributionAdmission).WithAdministratorAuthorization(config.Authz), nil
}

// withPlatformMCPPublicationEvidence composes get_plugin's publication
// evidence from the plugins management service, whose reads authorize the
// caller and cache held plugins' manifest entries. The publisher has neither,
// so evidence read through it would always be unavailable: a service that
// can't authorize is refused rather than composed. Evidence stays off while
// GitHub publishing is, as there is no marketplace to compare with.
func withPlatformMCPPublicationEvidence(inventory *platformmcp.PluginsService, config platformMCPConfig) error {
	if config.PluginPublisher == nil {
		return nil
	}
	if err := config.PluginManagement.CanResolvePublicationEvidence(); err != nil {
		return fmt.Errorf("compose Platform MCP publication evidence: %w", err)
	}
	inventory.WithPublicationEvidence(config.PluginManagement)
	return nil
}

func newPlatformMCPDistributionService(config platformMCPConfig, pluginInventory *platformmcp.PluginsService) *platformmcp.DistributionService {
	return platformmcp.NewDistributionService(
		config.DB,
		config.AuditLogger,
		func(ctx context.Context, tx pgx.Tx, authCtx *contextvalues.AuthContext, organizationID string, projectID, pluginID, mcpServerID uuid.UUID, displayName string) (uuid.UUID, bool, error) {
			attached, err := plugins.AttachToExistingPluginAudited(ctx, tx, config.AuditLogger, authCtx, organizationID, projectID, pluginID, mcpServerID, displayName)
			if err != nil {
				return uuid.Nil, false, err
			}
			if attached == nil {
				return uuid.Nil, false, nil
			}
			return attached.Server.ID, true, nil
		},
		func(ctx context.Context, projectID uuid.UUID, userID, commitMessage string) error {
			if config.PluginPublisher == nil {
				return fmt.Errorf("plugin publishing is not configured")
			}
			_, err := config.PluginPublisher.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: projectID, CreatedByUserID: userID, CommitMessage: commitMessage, SkipIfUnchanged: true, IncludePausedPlugins: false})
			return err
		},
		pluginInventory,
	).WithManualSyncEvidence(pluginInventory)
}

// newPlatformMCPDataExportRouteToggle composes pausing and resuming one data
// export route. A composition failure leaves both tools registered as stable
// refusals rather than removing them from the catalogue.
func newPlatformMCPDataExportRouteToggle(config platformMCPConfig, authorizer platformmcp.Authorizer, limitStore ratelimit.Store) *platformmcp.DataExportRouteToggleService {
	service, err := platformmcp.NewDataExportRouteToggleService(
		config.Logger, config.DB, dataexports.NewRouteEnabledCore(config.AuditLogger, config.Encryption), authorizer,
		platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.DataExportToggleConnectionLimitName, ratelimit.PerMinute(platformmcp.DataExportTogglesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.DataExportToggleOrganizationLimitName, ratelimit.PerMinute(platformmcp.DataExportTogglesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
	)
	if err != nil {
		config.Logger.WarnContext(context.Background(), "Platform MCP data export pause and resume unavailable", attr.SlogError(err))
		return nil
	}
	return service.WithRouteLevel(dataexports.NewRouteLevelCore(config.AuditLogger))
}

// newPlatformMCPToolExposure composes the reads and the incremental write that
// decide which tools a hosted MCP server exposes. A composition failure leaves
// the tools registered as stable refusals rather than removing them from the
// catalogue.
// platformMCPPluginMetadataBudget meters creating and renaming plugins on one
// shared allowance, so alternating between the two cannot multiply the rate.
func platformMCPPluginMetadataBudget(config platformMCPConfig, limitStore ratelimit.Store) platformmcp.OperationBudget {
	return platformmcp.OperationBudget{
		Connection:   ratelimit.New(limitStore, platformmcp.PluginMetadataMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.PluginMetadataMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		Organization: ratelimit.New(limitStore, platformmcp.PluginMetadataMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.PluginMetadataMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
	}
}

func newPlatformMCPToolExposure(config platformMCPConfig, authorizer platformmcp.Authorizer, limitStore ratelimit.Store) *platformmcp.MCPToolExposureService {
	service, err := platformmcp.NewMCPToolExposureService(
		config.Logger, config.DB, config.AuditLogger, config.Authz, authorizer, config.JWTSigningKey,
		config.PublicationRequests, config.PluginPublishSignaler,
		// The catalogue read is metered well above the write: an administrator
		// narrowing down one tool legitimately pages through it, while each
		// write locks the toolset and republishes every plugin carrying the
		// server. Separate allowances so neither can fund the other.
		platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.ToolExposureReadConnectionLimitName, ratelimit.PerMinute(platformmcp.ToolExposureReadsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.ToolExposureReadOrganizationLimitName, ratelimit.PerMinute(platformmcp.ToolExposureReadsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.ToolExposureMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.ToolExposureMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.ToolExposureMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.ToolExposureMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
	)
	if err != nil {
		config.Logger.WarnContext(context.Background(), "Platform MCP tool exposure unavailable", attr.SlogError(err))
		return nil
	}
	// A new toolset version has no search index, and dynamic-mode tools/list
	// refuses to serve a version without one, so a committed change must
	// schedule the rebuild the dashboard's own toolset update schedules.
	// Without it the periodic sweep is the only recovery and an otherwise
	// working server cannot list its tools in the meantime.
	// Composed even without a Temporal environment: the helper then reports
	// ErrToolsetIndexUnavailable, which surfaces as index_signal
	// "unavailable" so the caller can say the server may not list its tools
	// until the sweep — rather than the result implying a rebuild happened.
	if config.TemporalEnv == nil {
		config.Logger.WarnContext(context.Background(), "Platform MCP tool exposure cannot schedule toolset indexing; changes will report index_signal unavailable until the periodic sweep runs")
	}
	return service.WithIndexing(func(ctx context.Context, projectID, toolsetID uuid.UUID) error {
		return toolsets.TriggerToolsetIndexForVersion(ctx, config.Logger, config.DB, config.TemporalEnv, projectID, toolsetID)
	})
}

// newPlatformMCPProjectLifecycle composes create_project and rename_project
// over the projects management API's own core. A composition failure leaves
// the tools registered as stable refusals rather than removing them from the
// catalogue.
func newPlatformMCPProjectLifecycle(config platformMCPConfig, authorizer platformmcp.Authorizer, limitStore ratelimit.Store) *platformmcp.ProjectLifecycleService {
	if config.ProjectCore == nil {
		return nil
	}
	service, err := platformmcp.NewProjectLifecycleService(
		config.Logger, config.DB, config.ProjectCore, config.Authz, authorizer,
		platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.ProjectMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.ProjectMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.ProjectMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.ProjectMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
	)
	if err != nil {
		config.Logger.WarnContext(context.Background(), "Platform MCP project lifecycle unavailable", attr.SlogError(err))
		return nil
	}
	return service
}

// newPlatformMCPGateways composes create_gateway and set_gateway_members
// over the gateway management API's own core. A composition failure leaves
// the tools registered as stable refusals rather than removing them from the
// catalogue.
func newPlatformMCPGateways(config platformMCPConfig, authorizer platformmcp.Authorizer, limitStore ratelimit.Store) *platformmcp.GatewayService {
	service, err := platformmcp.NewGatewayService(
		config.Logger, config.DB, config.AuditLogger, config.Authz, authorizer, config.DistributionAdmission,
		mcpendpoints.NewService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, config.AuditLogger, config.TemporalEnv, config.PluginPublisher != nil),
		config.PublicationRequests, config.PluginPublishSignaler,
		platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.GatewayMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.GatewayMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.GatewayMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.GatewayMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
	)
	if err != nil {
		config.Logger.WarnContext(context.Background(), "Platform MCP gateways unavailable", attr.SlogError(err))
		return nil
	}
	return service
}

// platformMCPReconcileCustomDomains reconciles custom domains whose root a committed write cleared.
func platformMCPReconcileCustomDomains(config platformMCPConfig) func(context.Context, []uuid.UUID) error {
	return func(ctx context.Context, domainIDs []uuid.UUID) error {
		if config.TemporalEnv == nil {
			return nil
		}
		var result []error
		for _, domainID := range domainIDs {
			if _, err := (&background.CustomDomainRegistrationClient{TemporalEnv: config.TemporalEnv}).ExecuteCustomDomainReconcile(ctx, domainID); err != nil {
				result = append(result, err)
			}
		}
		return errors.Join(result...)
	}
}

func newPlatformMCPConnectionMutations(config platformMCPConfig) *platformmcp.MCPConnectionMutationService {
	service, err := platformmcp.NewMCPConnectionMutationService(
		config.DB,
		platformmcp.NewMCPConnectionSettingsService(config.DB).WithCodeModeAvailability(config.CodeModeAvailable),
		mcpendpoints.NewService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, config.AuditLogger, config.TemporalEnv, config.PluginPublisher != nil),
		config.AuditLogger, config.Authz, config.NetworkAccessAdmission, config.PublicationRequests, config.PluginPublishSignaler,
	)
	if err != nil {
		config.Logger.WarnContext(context.Background(), "Platform MCP connection mutations unavailable", attr.SlogError(err))
		return nil
	}
	return service.WithCustomDomainReconcile(platformMCPReconcileCustomDomains(config))
}

func loadBrowserPlatformMCPCatalogDescriptors(ctx context.Context, catalog *externalmcp.CatalogService) ([]platformmcp.RegistryCatalogSource, error) {
	if catalog == nil {
		return nil, errors.New("shared MCP catalogue service is not configured")
	}
	sources, err := catalog.Sources(ctx)
	if err != nil {
		return nil, fmt.Errorf("list reviewed MCP catalogue sources for Platform MCP: %w", err)
	}
	result := make([]platformmcp.RegistryCatalogSource, 0, len(sources))
	for _, source := range sources {
		reader, err := catalog.ReaderFor(source)
		if err != nil {
			return nil, fmt.Errorf("resolve reviewed MCP catalogue source %q: %w", source.SourceKey, err)
		}
		// Keep the source sequence from CatalogService, which is ordered by
		// operator-defined priority and source key; grouping through a map would
		// discard that deterministic composition order.
		result = append(result, platformmcp.RegistryCatalogSource{
			Client:      reader,
			Descriptors: []platformmcp.CatalogDescriptor{platformmcp.BrowserCatalogDescriptor(source.Registry)},
		})
	}
	return result, nil
}

// newPlatformMCPOktaSignIn reads Okta sign-in setup for get_xaa_readiness.
func newPlatformMCPOktaSignIn(config platformMCPConfig) *identityproviderconnections.SignInReader {
	origin := config.OutboundCallbackOrigin
	if origin == nil {
		origin = config.ServerURL
	}
	return identityproviderconnections.NewSignInReader(config.Logger, config.DB, remotesessions.DefaultCallbackOrigins(origin))
}

// platformMCPWorkspaces adapts the auth service, which owns organization
// signup, and the organizations service, which owns invitations, to the
// Platform MCP OAuth flow.
type platformMCPWorkspaces struct {
	auth          *auth.Service
	organizations *organizations.Service
}

func (w platformMCPWorkspaces) SuggestedWorkspaceName(ctx context.Context, userID string) (string, error) {
	name, err := w.auth.PlatformMCPWorkspaceNameSuggestion(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("suggest workspace name: %w", err)
	}
	return name, nil
}

func (w platformMCPWorkspaces) ProvisionWorkspace(ctx context.Context, userID, name, clientName string) (platformmcp.OrganizationOption, error) {
	id, stored, err := w.auth.ProvisionPlatformMCPWorkspace(ctx, userID, name, clientName)
	if err != nil {
		return platformmcp.OrganizationOption{}, fmt.Errorf("provision workspace: %w", err)
	}
	return platformmcp.OrganizationOption{ID: id, Name: stored}, nil
}

func (w platformMCPWorkspaces) PendingInvitations(ctx context.Context, verifiedEmail, ssoOrganizationID string) ([]platformmcp.WorkspaceInvitation, error) {
	pending, err := w.organizations.PendingInvitationsForEmail(ctx, verifiedEmail, ssoOrganizationID)
	if err != nil {
		return nil, fmt.Errorf("list pending invitations: %w", err)
	}
	invitations := make([]platformmcp.WorkspaceInvitation, 0, len(pending))
	for _, invitation := range pending {
		invitations = append(invitations, platformmcp.WorkspaceInvitation{
			ID:                  invitation.ID,
			OrganizationID:      invitation.OrganizationID,
			OrganizationName:    invitation.OrganizationName,
			VerifiedDomainMatch: invitation.VerifiedDomainMatch,
			RequiresSSO:         invitation.RequiresSSO,
		})
	}
	return invitations, nil
}

func (w platformMCPWorkspaces) JoinInvitedWorkspace(ctx context.Context, userID, verifiedEmail, ssoOrganizationID, invitationID string) (platformmcp.OrganizationOption, error) {
	joined, err := w.organizations.AcceptPendingInvitationForUser(ctx, userID, verifiedEmail, ssoOrganizationID, invitationID)
	if errors.Is(err, organizations.ErrInvitationRequiresSSO) {
		return platformmcp.OrganizationOption{}, fmt.Errorf("join invited workspace: %w", platformmcp.ErrInvitationRequiresSSO)
	}
	if err != nil {
		return platformmcp.OrganizationOption{}, fmt.Errorf("join invited workspace: %w", err)
	}
	return platformmcp.OrganizationOption{ID: joined.OrganizationID, Name: joined.OrganizationName}, nil
}

// newAgentConnectionStatuses builds the reader behind the device agent's
// getMyConnections from the Platform MCP's sign-in status logic. The agent
// endpoint is not metered by the Platform MCP operation budget.
func newAgentConnectionStatuses(config platformMCPConfig) *platformmcp.PluginsService {
	return platformmcp.NewPluginsService(config.DB, platformmcp.OperationBudget{}, config.JWTSigningKey).
		WithAuthorization(config.Authz).
		WithRemoteSessions(config.RemoteChallengeManager).
		WithIdentityChaining(platformMCPIdentityChaining(config)).
		WithInstallLinks(config.DashboardURL, config.ServerURL).
		WithOrganizationHosts(config.CallbackOrigins.OrganizationHosts, config.Logger)
}

// platformMCPIdentityChaining builds the identity chaining governor
// authenticated status surfaces consult, or nil when remote sessions are off.
func platformMCPIdentityChaining(config platformMCPConfig) platformmcp.IdentityChainingGovernor {
	if config.RemoteChallengeManager == nil {
		return nil
	}
	g := identitychaining.NewGovernor(config.Logger, config.DB, config.UpstreamTokens, remotesessions.NewDelegationService(config.DB, config.RemoteChallengeManager))
	g.SetSpeakeasyIssuer(config.IssuerGate, config.IssuerSigner, config.FeatureFlags)
	g.SetResourceResolver(config.RemoteChallengeManager.ResolveEMAResource)
	return g
}

func configureBrowserPlatformMCP(ctx context.Context, config platformMCPConfig) (AssistantSurface, error) {
	gate := platformmcp.NewOrganizationGate(config.ProductFeatures)
	authorizer := platformmcp.NewLiveOrgAdminAuthorizer(config.DB, config.Authz).WithDashboardURL(config.DashboardURL).WithServerURL(config.ServerURL)
	oauthTelemetry := platformmcp.NewOAuthTelemetry(config.Logger, config.MeterProvider)
	oauthStore := platformmcp.NewPostgresOAuthStore(config.DB).WithTelemetry(oauthTelemetry)
	oauth, err := platformmcp.NewOAuthHTTP(platformmcp.OAuthHTTPConfig{
		AICatalog:     config.AICatalog,
		BaseURL:       config.ServerURL,
		Environment:   config.Environment,
		Cache:         cache.NewRedisCacheAdapter(config.Redis),
		Store:         oauthStore,
		Identity:      config.Identity,
		Gate:          gate,
		Authorizer:    authorizer,
		Organizations: platformmcp.NewLiveOrganizationSelector(config.DB, authorizer),
		Workspaces:    config.Workspaces,
		Signer:        sessiontokens.NewSigner(config.JWTSigningKey),
		Encryption:    config.Encryption,
		Telemetry:     oauthTelemetry,
		Logger:        config.Logger,
		// Backs the inbound CIMD document fetcher's SSRF protection. Dynamic
		// client registration is refused, so without it the authorization
		// server admits no new clients.
		GuardianPolicy:     config.GuardianPolicy,
		MeterProvider:      config.MeterProvider,
		IDPCallbackBaseURL: config.OutboundCallbackOrigin,
	})
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create platform mcp oauth service: %w", err)
	}
	authenticator, err := platformmcp.NewJWTAuthenticator(sessiontokens.NewSigner(config.JWTSigningKey), config.DB, config.Encryption, config.ServerURL)
	authenticator = authenticator.WithLogger(config.Logger)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create platform mcp authenticator: %w", err)
	}

	chaining := platformMCPIdentityChaining(config)
	catalog := platformmcp.NewDynamicRegistryCatalogSources(func(ctx context.Context) ([]platformmcp.RegistryCatalogSource, error) {
		return loadBrowserPlatformMCPCatalogDescriptors(ctx, config.Catalog)
	}).WithIdentityService(config.Catalog)
	store, err := platformmcp.NewRegistrationStore(config.DB)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create Platform MCP registration store: %w", err)
	}
	store = store.WithServerIcons(config.ServerIcons)
	registrationGate := platformmcp.NewCatalogRegistrationGate(gate)
	adapters := platformmcp.NewProviderAdapters(nil)
	limitStore := ratelimit.NewRedisStore(config.Redis)
	newBudget := func(connectionName, organizationName string) platformmcp.OperationBudget {
		return platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, connectionName, ratelimit.PerMinute(5), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, organizationName, ratelimit.PerMinute(50), ratelimit.WithMetrics(config.MeterProvider)),
		}
	}
	budgets := platformmcp.OperationBudgets{
		Catalog:      newBudget(platformmcp.CatalogConnectionLimitName, platformmcp.CatalogOrganizationLimitName),
		Registration: newBudget(platformmcp.RegistrationConnectionLimitName, platformmcp.RegistrationOrganizationLimitName),
		ReviewRequests: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.ReviewRequestConnectionLimitName, ratelimit.PerMinute(platformmcp.ReviewRequestsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.ReviewRequestOrganizationLimitName, ratelimit.PerMinute(platformmcp.ReviewRequestsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		Handoff:    newBudget(platformmcp.HandoffConnectionLimitName, platformmcp.HandoffOrganizationLimitName),
		SetupStart: newBudget(platformmcp.SetupConnectionLimitName, platformmcp.SetupOrganizationLimitName),
		Repair:     newBudget(platformmcp.RepairConnectionLimitName, platformmcp.RepairOrganizationLimitName),
		// Documentation search is metered on its own allowances rather than the
		// shared five-per-minute budget: retrieval is in-process and reading is
		// what the corpus is for, so a caller researching a setup should not
		// spend the budget that its registration call needs.
		Docs: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.DocsConnectionLimitName, ratelimit.PerMinute(platformmcp.DocsQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.DocsOrganizationLimitName, ratelimit.PerMinute(platformmcp.DocsQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		Skills: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.SkillsConnectionLimitName, ratelimit.PerMinute(platformmcp.SkillsOperationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.SkillsOrganizationLimitName, ratelimit.PerMinute(platformmcp.SkillsOperationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		LifecycleMetadata: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.LifecycleConnectionLimitName, ratelimit.PerMinute(platformmcp.LifecycleOperationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.LifecycleOrganizationLimitName, ratelimit.PerMinute(platformmcp.LifecycleOperationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		RiskFindings: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.RiskFindingsConnectionLimitName, ratelimit.PerMinute(platformmcp.RiskFindingsQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.RiskFindingsOrganizationLimitName, ratelimit.PerMinute(platformmcp.RiskFindingsQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		RiskMutations: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.RiskMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.RiskMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.RiskMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.RiskMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},

		// Diagnostics are read-only aggregate queries an administrator runs
		// while investigating, so they are metered well above the shared
		// five-per-minute mutation budget.
		Diagnostics: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.DiagnosticsConnectionLimitName, ratelimit.PerMinute(platformmcp.DiagnosticQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.DiagnosticsOrganizationLimitName, ratelimit.PerMinute(platformmcp.DiagnosticQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		Plugins: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.PluginsConnectionLimitName, ratelimit.PerMinute(platformmcp.PluginQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.PluginsOrganizationLimitName, ratelimit.PerMinute(platformmcp.PluginQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		AccessReads: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.AccessReadsConnectionLimitName, ratelimit.PerMinute(platformmcp.AccessReadQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.AccessReadsOrganizationLimitName, ratelimit.PerMinute(platformmcp.AccessReadQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		AccessRoleMutations: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.AccessRoleMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.AccessRoleMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.AccessRoleMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.AccessRoleMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		// Metered separately and lower: personal-data reads (this and session
		// recall below, each on its own budget) must not be fundable by
		// spending the ordinary diagnostic allowance.
		SensitiveDiagnostics: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.SensitiveDiagnosticsConnectionLimitName, ratelimit.PerMinute(platformmcp.SensitiveDiagnosticQueriesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.SensitiveDiagnosticsOrganizationLimitName, ratelimit.PerMinute(platformmcp.SensitiveDiagnosticQueriesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		// Session recall serves whole-transcript digests, so it is metered on
		// its own low allowance that no other budget can fund.
		SensitiveSessionRecall: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.SessionRecallConnectionLimitName, ratelimit.PerMinute(platformmcp.SessionRecallsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.SessionRecallOrganizationLimitName, ratelimit.PerMinute(platformmcp.SessionRecallsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		// Team memory returns masked summaries and memos; its own allowance
		// keeps it from starving session recall and the reverse.
		TeamMemory: platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.TeamMemoryConnectionLimitName, ratelimit.PerMinute(platformmcp.TeamMemoryCallsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.TeamMemoryOrganizationLimitName, ratelimit.PerMinute(platformmcp.TeamMemoryCallsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		},
		// The second drill-down cap: what a connection may accumulate over ten
		// minutes, rather than how often it may call. Both buckets refill over
		// that window, so a caller paging steadily under the per-minute rate
		// still runs out of rows before it has walked a whole window.
		DrilldownVolume: platformmcp.DrilldownVolumeBudget{
			Rows: ratelimit.New(limitStore, platformmcp.DrilldownRowsLimitName, ratelimit.Rate{
				Tokens:   platformmcp.DrilldownRowsPerConnectionPerWindow,
				Interval: platformmcp.DrilldownVolumeWindow,
				Burst:    platformmcp.DrilldownRowsPerConnectionPerWindow,
			}, ratelimit.WithMetrics(config.MeterProvider)),
			MetricQueries: ratelimit.New(limitStore, platformmcp.DrilldownMetricQueriesLimitName, ratelimit.Rate{
				Tokens:   platformmcp.DrilldownMetricQueriesPerConnectionPerWindow,
				Interval: platformmcp.DrilldownVolumeWindow,
				Burst:    platformmcp.DrilldownMetricQueriesPerConnectionPerWindow,
			}, ratelimit.WithMetrics(config.MeterProvider)),
		},
	}
	if !budgets.Valid() {
		return AssistantSurface{}, errors.New("platform MCP operation budgets are incomplete")
	}
	telemetry := platformmcp.NewLifecycleTelemetry(config.Logger, config.MeterProvider)
	riskTelemetry := platformmcp.NewRiskTelemetry(config.Logger, config.MeterProvider)
	readiness := platformmcp.NewReadinessService(
		store,
		registrationGate,
		adapters,
		ratelimit.New(limitStore, platformmcp.ForcedReadinessProbeLimit, ratelimit.PerMinute(platformmcp.ForcedReadinessProbesPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		budgets.Repair,
		platformmcp.NewRemoteMCPReadinessProber(config.AICatalog, config.Logger, config.DB, config.Encryption, config.GuardianPolicy, config.RemoteChallengeManager).WithIdentityChaining(chaining),
	).WithTelemetry(telemetry)
	lifecycleMetadata, err := newPlatformMCPLifecycleMetadataService(config)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create local Platform MCP lifecycle metadata service: %w", err)
	}
	lifecycleVisibility, err := newPlatformMCPLifecycleVisibilityService(config, readiness)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create browser Platform MCP lifecycle visibility service: %w", err)
	}
	shadowReviewLinks := platformmcp.NewShadowMCPReviewLinkService(config.DashboardURL, platformmcp.NewPostgresOrganizationSlugResolver(config.DB))
	registrations := platformmcp.NewRegistrationService(catalog, registrationGate, store).
		WithDirectRemoteInspector(platformmcp.NewGuardianDirectRemoteInspector(config.GuardianPolicy)).
		WithLifecycleMetadata(lifecycleMetadata).
		WithLifecycleVisibility(lifecycleVisibility).
		WithOperationBudgets(budgets).
		WithReadiness(readiness).
		WithDashboardURL(config.DashboardURL).
		WithIdentityProviderAttachment(platformmcp.NewCatalogIdentityProviderAttachmentService(config.Logger, config.MeterProvider, config.DB, config.IdentityCommitter, config.GuardianPolicy, config.ServerURL)).
		WithClientAdmission(platformmcp.NewClientAdmissionService(config.DB, config.AuditLogger).WithDashboardInspectClientRedirects(config.DashboardInspectClientID, config.DashboardInspectRedirectURIs)).
		WithCardLogos(config.Logger, config.DB, config.AssetStorage).
		WithCatalogLogos(config.Logger, config.GuardianPolicy.PooledClient()).
		WithSignInConnectLinks(config.DB, config.ServerURL).
		WithTelemetry(telemetry)
	dashboardSetupStarter := platformmcp.NewDashboardSetupService(store, registrationGate, authorizer, adapters, budgets.SetupStart)
	feedback := platformmcp.NewFeedbackService(config.DB)
	workflowRun := platformmcp.NewWorkflowRunService(config.Logger, config.WorkflowRun)
	setupResources, err := platformMCPSetupResources(config)
	if err != nil {
		return AssistantSurface{}, err
	}
	pluginAssignmentMutationBudget := platformmcp.OperationBudget{
		Connection:   ratelimit.New(limitStore, platformmcp.PluginAssignmentMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.PluginAssignmentMutationsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		Organization: ratelimit.New(limitStore, platformmcp.PluginAssignmentMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.PluginAssignmentMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
	}
	organizationSlugs := platformmcp.NewPostgresOrganizationSlugResolver(config.DB)
	distributionAdmissionReads := platformmcp.NewShadowDistributionReadService(config.Logger, config.DB)
	pluginInventory := platformmcp.NewPluginsService(config.DB, budgets.Plugins, config.JWTSigningKey).
		WithAuthorization(config.Authz).
		WithRemoteSessions(config.RemoteChallengeManager).
		WithIdentityChaining(chaining).
		WithInstallLinks(config.DashboardURL, config.ServerURL).
		WithOrganizationHosts(config.CallbackOrigins.OrganizationHosts, config.Logger).
		WithAssignmentMutations(config.FeatureFlags, organizationSlugs, config.AuditLogger, pluginAssignmentMutationBudget).
		WithMetadataMutations(config.Logger, plugins.NewPluginMetadataCore(config.AuditLogger, config.PublicationRequests), platformMCPPluginMetadataBudget(config, limitStore)).
		WithPublicationRequests(config.PublicationRequests).
		WithDistributionAdmission(config.DistributionAdmission).
		WithDistributionAdmissionReads(distributionAdmissionReads)
	if err := withPlatformMCPPublicationEvidence(pluginInventory, config); err != nil {
		return AssistantSurface{}, err
	}
	pluginInventory.WithRepublish(config.PublicationRequests, config.PluginPublishSignaler, platformmcp.OperationBudget{
		Connection:   ratelimit.New(limitStore, platformmcp.PluginRepublishConnectionLimitName, ratelimit.PerMinute(platformmcp.PluginRepublishesPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		Organization: ratelimit.New(limitStore, platformmcp.PluginRepublishOrganizationLimitName, ratelimit.PerMinute(platformmcp.PluginRepublishesPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
	})
	// Without Temporal there is no publish workflow to describe, so the latest
	// attempt is reported as unavailable rather than as a call that always fails.
	if config.TemporalEnv != nil {
		pluginInventory.WithPublishStatus(&background.TemporalPluginPublisher{TemporalEnv: config.TemporalEnv})
	}
	if config.PluginManagement != nil {
		pluginInventory.WithServerRemoval(config.PluginManagement).WithAutoSyncGuard(config.PluginManagement)
	}
	accessReads := platformmcp.NewAccessReadService(config.Logger, config.DB, budgets.AccessReads, config.JWTSigningKey)
	if config.DirectoryReview != nil {
		accessReads.WithDirectoryReview(config.DirectoryReview)
	}
	accessRoleMutations, accessRoleMutationErr := platformmcp.NewAccessRoleMutationService(accessReads, config.FeatureFlags, budgets.AccessRoleMutations, config.JWTSigningKey, access.NewRoleManager(config.Logger, config.DB, config.AccessRoles, config.AuditLogger, config.PublicationRequests, config.DistributionAdmission).WithPluginPublisher(config.PluginPublishSignaler))
	if accessRoleMutationErr != nil {
		config.Logger.WarnContext(ctx, "Platform MCP access role mutations unavailable", attr.SlogError(accessRoleMutationErr))
	}
	accessRoleMutations = accessRoleMutations.WithAuthClientAudit(config.AuditLogger)
	distributions := newPlatformMCPDistributionService(config, pluginInventory).
		WithDistributionAdmission(config.DistributionAdmission).
		WithShadowMCPStanding(distributionAdmissionReads, shadowReviewLinks).
		WithAdministratorAuthorization(config.Authz)
	skillAuthoring := platformmcp.NewSkillsService(config.Skills, platformmcp.NewPostgresSkillTargets(config.DB), store, config.Authz, registrationGate, budgets.Skills).
		WithInsights(config.SkillInsights, budgets.Diagnostics)
	platformReader := platformmcp.NewPostgresReader(config.Logger, config.DB).
		WithCustomDomainTargetSuffix(config.CustomDomainTargetSuffix).
		WithCodeModeAvailability(config.CodeModeAvailable).
		WithOrganizationGatewayListing(config.OrganizationGatewayListing).
		WithFunctionsDisabled(config.FunctionsDisabled).
		WithXAAReadiness(oktaresourceconnections.NewService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, config.AuditLogger, config.FeatureFlags), newPlatformMCPOktaSignIn(config), config.FeatureFlags).
		WithInternalSessionIssuer(config.IssuerGate).
		WithInboundEMATrust(config.InboundEMAUserIssuers, config.InboundEMARemoteIssuers).
		WithXAAIdentityChaining(chaining, config.OutboundCallbackOrigin).
		WithAuthorization(config.Authz).
		WithReviewRequests(config.ShadowReview, budgets.ReviewRequests).
		WithShadowMCPReviewLinks(shadowReviewLinks).
		WithDataExports(config.Encryption, config.DashboardURL).
		WithDataExportMutations(config.AuditLogger, config.DashboardURL).
		WithDataExportRouteToggle(newPlatformMCPDataExportRouteToggle(config, authorizer, limitStore)).
		WithDataExportTestEvent(platformmcp.NewDataExportTestEventService(config.Logger, config.DB, config.DataExportRouteTests, authorizer)).
		WithCanonicalIdentityGate(config.CanonicalIdentity).
		WithRecentToolCalls(config.RecentToolCalls, config.DashboardURL).
		WithMCPNetworkTraffic(config.NetworkTraffic, config.LogsEnabled).
		WithOrganizationEvents(config.EventFeed, config.LogsEnabled, config.DashboardURL).
		WithNetworkIngressStatus(config.DashboardURL).
		WithFreeTrialStatus(config.FeatureFlags, config.DashboardURL, config.ServerURL).
		WithRiskAnalysisStatus(platformmcp.NewRiskAnalysisStatusService(config.Logger, config.DB, config.RiskAnalysisDescriber)).
		WithRiskFindings(platformmcp.NewRiskFindingsService(config.DB, config.RiskFindings, config.JWTSigningKey), budgets.RiskFindings).
		WithRiskFindingList(platformmcp.NewRiskFindingListService(config.DB, config.RiskFindingList, config.JWTSigningKey), budgets.RiskFindings).
		// Metered on the sensitive allowance: a chat page carries masked
		// participants and person references, like the drill-down reads.
		WithChatMetadata(platformmcp.NewChatMetadataService(config.DB, config.Authz, chatfindings.New(config.DB, config.ChatRiskFindings), budgets.SensitiveDiagnostics, config.JWTSigningKey)).
		WithChatSearch(platformmcp.NewChatSearchService(config.DB, config.Authz, config.AuditLogger, budgets.SensitiveSessionRecall, config.JWTSigningKey)).
		WithTeamMemory(platformmcp.NewTeamMemoryService(config.DB, config.Authz, config.AuditLogger, budgets.TeamMemory, platformmcp.NewChatSearchRedactor())).
		// The feedback service runs the dashboard's own mcp:read check on the
		// exact server; the read is metered like the other diagnostic reads.
		WithMCPFeedback(platformmcp.NewMCPFeedbackReadService(mcpfeedback.NewService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, config.AuditLogger), budgets.Diagnostics)).
		WithOrganizationGateway(platformmcp.NewOrganizationGatewayService(config.DB, config.ServerURL).WithOrganizationHosts(config.CallbackOrigins.OrganizationHosts)).
		WithGatewaySessions(config.GatewaySessions).
		WithAgentIdentityReads(platformmcp.NewAgentIdentityReadService(config.Logger, config.DB, config.UpstreamTokens, config.Authz, config.AgentAuthorizationChecks, budgets.Diagnostics)).
		WithChannelsAccess(config.ChannelsAccess).
		WithToolExposure(newPlatformMCPToolExposure(config, authorizer, limitStore)).
		WithGateways(newPlatformMCPGateways(config, authorizer, limitStore)).
		WithProjectLifecycle(newPlatformMCPProjectLifecycle(config, authorizer, limitStore))
	platformReader.WithDeploymentRedeploy(newPlatformMCPDeploymentRedeploy(config, platformReader, limitStore))
	platformReader.WithWorkloadAssertionReuse(config.WorkloadAssertionReuse)
	// Metered on the diagnostics allowance, like the other aggregate reads.
	platformReader.WithAnalytics(platformmcp.NewAnalyticsService(config.Logger, config.Analytics, config.FeatureFlags, organizationSlugs, platformReader, budgets.Diagnostics, config.ProductFeatures).WithConversationAccess(config.ConversationAccess))
	platformReader.WithWidgets(platformmcp.NewWidgetService(config.Logger, config.Widgets, platformReader, config.Authz, config.FeatureFlags, organizationSlugs, config.JWTSigningKey))
	platformReader.WithDashboards(platformmcp.NewDashboardsService(config.Logger, config.Dashboards, platformReader, config.Authz, config.FeatureFlags, organizationSlugs, config.JWTSigningKey))
	attachDeviceProfiles(platformReader, config)
	shadowInventory, shadowErr := platformmcp.NewShadowInventoryService(config.ShadowInventory, config.ShadowReview, platformrepo.New(config.DB), budgets.SensitiveDiagnostics, config.JWTSigningKey)
	if shadowErr != nil {
		config.Logger.WarnContext(context.Background(), "platform mcp shadow inventory unavailable", attr.SlogError(shadowErr))
	} else {
		shadowInventory.WithDistributionAdmissionReads(distributionAdmissionReads)
		platformReader.WithShadowInventory(shadowInventory)
		shadowDecisionBudget := platformmcp.OperationBudget{
			Connection:   ratelimit.New(limitStore, platformmcp.ShadowAccessDecisionConnectionLimitName, ratelimit.PerMinute(platformmcp.ShadowAccessDecisionsPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
			Organization: ratelimit.New(limitStore, platformmcp.ShadowAccessDecisionOrganizationLimitName, ratelimit.PerMinute(platformmcp.ShadowAccessDecisionsPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		}
		platformReader.WithShadowDecisions(platformmcp.NewShadowDecisionService(config.DB, shadowInventory, config.ShadowReview, pluginInventory, config.FeatureFlags, platformmcp.NewPostgresOrganizationSlugResolver(config.DB), shadowDecisionBudget))
	}
	// Outside the branch on purpose: the Shadow AI reads answer an
	// organization-scoped question and share none of the Shadow MCP
	// inventory's dependencies, so a failure there must not take them down.
	attachShadowAI(platformReader, config, authorizer, budgets.SensitiveDiagnostics)
	attachDeviceCoverage(platformReader, config, budgets.SensitiveDiagnostics)
	attachOrganizationGatewayActivity(platformReader, config, budgets.Diagnostics)
	diagnostics := platformmcp.NewDiagnosticsService(config.DB, config.Telemetry, config.SessionCapture, platformReader, readiness, budgets.Diagnostics).
		WithCanonicalIdentityGate(config.CanonicalIdentity).
		WithToolUsageBreakdown(config.ToolUsage).
		WithDrilldown(config.TelemetryDrilldown, config.JWTSigningKey, budgets.SensitiveDiagnostics, budgets.DrilldownVolume, platformmcp.NewPostgresDrilldownAuditor(config.DB)).
		WithUserSearch(config.UserSearch).
		WithToolCallSearch(config.ToolCallSearch).
		WithAuthorization(config.Authz)
	sessionRecall := platformmcp.NewSessionRecallService(config.Logger, config.DB, platformrepo.New(config.DB), audit.NewLogger(), config.SessionPortability, recallRiskFindingReader(config.RiskFindingList), budgets.SensitiveSessionRecall).
		WithHandoffMinter(sessionhandoff.NewSessionHandoffMinter(config.Logger, config.DB, config.AssetStorage, config.ServerURL.String(), audit.NewLogger()))
	riskMutationControls, err := platformmcp.NewRiskMutationControls(config.DB, config.FeatureFlags, platformmcp.NewPostgresOrganizationSlugResolver(config.DB), budgets.RiskMutations, config.JWTSigningKey)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create browser Platform MCP risk mutation controls: %w", err)
	}
	riskMutations, err := platformmcp.NewRiskMutationHandlers(
		config.DB,
		riskMutationControls,
		risk.NewPolicyMutationCore(config.DB, config.AuditLogger, config.RiskPolicyApprovals, config.RiskPolicySignaler, config.RiskPolicyCache),
		risk.NewExclusionMutationCore(config.Logger, config.DB, config.AuditLogger, config.RiskExclusionReconciler, config.JWTSigningKey),
		risk.NewFalsePositiveCore(config.AuditLogger, config.RiskFalsePositiveFindings),
	)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("create browser Platform MCP risk policy mutations: %w", err)
	}
	runtime := platformmcp.NewRuntimeWithRiskMutations(
		config.Logger,
		authenticator,
		gate,
		authorizer,
		oauth.ProtectedResourceURL(),
		config.JWTSigningKey,
		platformReader,
		catalog,
		registrations,
		platformmcp.NewPostgresReadinessRecorder(config.DB),
		setupResources,
		feedback,
		platformmcp.NewOnboardingService(config.DB),
		distributions,
		skillAuthoring,
		diagnostics,
		workflowRun,
		pluginInventory,
		sessionRecall,
		riskMutations,
		platformmcp.CatalogDescriptor{},
		accessReads,
		accessRoleMutations,
		platformmcp.NewAssistantIdentityService(config.AssistantIdentity, platformReader),
		platformmcp.NewSignalAuthoringService(config.SignalAuthoring, platformReader, config.Authz, config.JWTSigningKey),
		newPlatformMCPConnectionMutations(config),
	).WithAICatalog(config.AICatalog).WithOAuthTelemetry(oauthTelemetry).WithRiskTelemetry(riskTelemetry).WithDashboardLinks(config.DashboardURL, config.ServerURL, config.DB).WithDiscovery(platformmcp.DiscoveryConfig{Flags: config.FeatureFlags, CodeExecutor: config.CodeExecutor, CodeModeAvailable: config.CodeModeAvailable})
	runtime, err = withPlatformMCPSkills(runtime, config)
	if err != nil {
		return AssistantSurface{}, fmt.Errorf("serve browser Platform MCP skills: %w", err)
	}
	oauth.Attach(config.Mux)
	platformmcp.NewDashboardSetupHTTP(dashboardSetupStarter, config.Sessions).Attach(config.Mux)
	platformmcp.AttachManagement(config.Mux, platformmcp.NewManagementService(config.Logger, config.TracerProvider, config.DB, config.Sessions, config.Authz, gate, authorizer, config.ServerURL.JoinPath("platform-mcp").String(), registrations, readiness, distributions, config.JWTSigningKey, catalog))
	o11y.AttachHandler(config.Mux, http.MethodPost, platformmcp.Path, runtime.Handler().ServeHTTP)
	return AssistantSurface{Tools: runtime.AssistantTools(), Authorizer: authorizer, ConsentSignIn: platformmcp.NewConsentSignInConnector(config.DB, registrations, authorizer)}, nil
}

func newPlatformMCPDeploymentRedeploy(config platformMCPConfig, projects *platformmcp.PostgresReader, limitStore ratelimit.Store) *platformmcp.DeploymentRedeployService {
	if config.TemporalEnv == nil {
		return nil
	}
	return platformmcp.NewDeploymentRedeployService(config.DB, config.DeploymentRedeploy, projects, platformmcp.OperationBudget{
		Connection:   ratelimit.New(limitStore, platformmcp.DeploymentRedeployConnectionLimitName, ratelimit.PerMinute(platformmcp.DeploymentRedeploysPerConnectionPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
		Organization: ratelimit.New(limitStore, platformmcp.DeploymentRedeployOrganizationLimitName, ratelimit.PerMinute(platformmcp.DeploymentRedeploysPerOrganizationPerMinute), ratelimit.WithMetrics(config.MeterProvider)),
	})
}
