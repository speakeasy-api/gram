package gram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/chatredact"
	"github.com/speakeasy-api/gram/server/internal/codemode"
	"github.com/speakeasy-api/gram/server/internal/dataexports"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/internalsessionissuers"
	"github.com/speakeasy-api/gram/server/internal/killswitches/mcptoolexecution"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/otelsink"
	"github.com/speakeasy-api/gram/server/internal/mcpfeedback"
	"github.com/speakeasy-api/gram/server/internal/mcpriskscan"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/oktaresourceconnections"
	otelsvc "github.com/speakeasy-api/gram/server/internal/otel"
	"github.com/speakeasy-api/gram/server/internal/otel/dialect"
	"github.com/speakeasy-api/gram/server/internal/otelpub"
	"github.com/speakeasy-api/gram/server/internal/platformmcp"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/tunnel/metrics"
	"github.com/speakeasy-api/gram/tunnel/metricspub"
	"github.com/speakeasy-api/gram/tunnel/route"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"
)

// gatewayRecordsServiceName is the service.name on gateway tool call records,
// whichever process serves the gateway, so they share one agent_events source.
const gatewayRecordsServiceName = "gram-server"

// newToolCallLogs is the otelpub logger the gateway writes its tool call records through.
func newToolCallLogs(publisher gcp.Publisher[*otelv1.InboundLogRecord]) *otelpub.Logger {
	return otelpub.NewLogger(publisher,
		resource.NewWithAttributes(semconv.SchemaURL, semconv.ServiceNameKey.String(gatewayRecordsServiceName)),
		dialect.GatewayLogScope)
}

// newConnectionLogExport publishes failed connection attempts to the otel pipeline.
func newConnectionLogExport(publisher gcp.Publisher[*otelv1.InboundLogRecord]) mcpconnectionattempts.RecorderOption {
	return mcpconnectionattempts.WithExport(otelsink.New(publisher, gatewayRecordsServiceName))
}

// newDataExportRouteTester composes a test source for every data export source.
func newDataExportRouteTester(logger *slog.Logger, meterProvider metric.MeterProvider, policy *guardian.Policy) (*otelsvc.RouteTester, error) {
	sources := append(otelsvc.NewRouteTestSources(logger, meterProvider),
		otelsink.NewTestSource(otelsvc.NewConnectionLogTestRequestBuilder(logger, meterProvider), gatewayRecordsServiceName),
		mcpfeedback.NewTestSource(otelsvc.NewFeedbackLogTestRequestBuilder(logger, meterProvider), gatewayRecordsServiceName),
	)
	tester, err := otelsvc.NewRouteTester(policy, sources...)
	if err != nil {
		return nil, fmt.Errorf("compose data export route tester: %w", err)
	}
	return tester, nil
}

// newDataExportRouteTests sends export test events with the server's outbound policy, limited per route and per organization.
func newDataExportRouteTests(logger *slog.Logger, meterProvider metric.MeterProvider, db *pgxpool.Pool, auditLogger *audit.Logger, encryptionClient *encryption.Client, policy *guardian.Policy, redisClient *redis.Client) (*dataexports.RouteTestCore, error) {
	tester, err := newDataExportRouteTester(logger, meterProvider, policy)
	if err != nil {
		return nil, err
	}
	store := ratelimit.NewRedisStore(redisClient)
	return dataexports.NewRouteTestCore(logger, db, auditLogger, encryptionClient, tester, dataexports.RouteTestLimits{
		Route:        ratelimit.New(store, dataexports.RouteTestLimitName, ratelimit.PerMinute(dataexports.RouteTestsPerMinute), ratelimit.WithMetrics(meterProvider)),
		Organization: ratelimit.New(store, dataexports.RouteTestOrganizationLimitName, ratelimit.PerMinute(dataexports.RouteTestsPerOrganizationPerMinute), ratelimit.WithMetrics(meterProvider)),
	}), nil
}

type mcpServiceDependencies struct {
	Connections *mcpconnectionattempts.Recorder
	// AICatalog is the process-wide AI client catalog store.
	AICatalog      *aivendors.Store
	TunnelMetrics  *metrics.Collector
	Logger         *slog.Logger
	Tracer         trace.TracerProvider
	Meter          metric.MeterProvider
	DB             *pgxpool.Pool
	Redis          *redis.Client
	Sessions       *sessions.Manager
	ChatSessions   *chatsessions.Manager
	Environment    toolconfig.EnvironmentLoader
	Posthog        *posthog.Posthog
	Features       feature.Provider
	ServerURL      *url.URL
	SiteURL        *url.URL
	Encryption     *encryption.Client
	Guardian       *guardian.Policy
	Functions      functions.ToolCaller
	BillingTracker billing.Tracker
	Billing        billing.Repository
	Telemetry      *tm.Logger
	// ToolCallLogs is closed by the service on Shutdown.
	ToolCallLogs           *otelpub.Logger
	TelemetryService       *tm.Service
	RAG                    *rag.ToolsetVectorStore
	Triggers               *bgtriggers.App
	Authz                  *authz.Engine
	AssistantTokens        *assistanttokens.Manager
	PrincipalCredentials   *principalcredential.Issuer
	ShadowMCP              *shadowmcp.Client
	MCPRisk                *mcpriskscan.Evaluator
	Audit                  *audit.Logger
	PlatformExtras         []platformtools.ExternalTool
	PlatformFeatureChecker platformtools.FeatureChecker
	PlatformToolsets       map[string]platformtools.Toolset
	Identity               mcp.IdentityResolver
	Challenges             *remotesessions.ChallengeManager
	ProtectedResources     *protectedresource.Prober
	CallbackOrigins        remotesessions.CallbackOrigins
	PlatformHosts          map[string]string
	CallerAssertions       *mcpauthz.Issuer
	IssuerGate             *internalsessionissuers.Gate
	IssuerSigner           *internalsessionissuers.Signer
	// EntryPoints are the process's caller-address limiters, built once.
	EntryPoints ratelimit.EntryPoints
}

func newMCPService(c *cli.Context, d mcpServiceDependencies) (service *mcp.Service, err error) {
	cacheImpl := cache.NewRedisCacheAdapter(d.Redis)
	checkpoint, err := mcptoolexecution.NewCheckpoint(d.DB, mcptoolexecution.DefaultEvaluationTimeout, d.Meter, d.Logger)
	if err != nil {
		return nil, fmt.Errorf("initialize mcp tool-execution checkpoint: %w", err)
	}
	proxy := remotemcp.NewProxyManager(d.Logger, d.Tracer, d.Meter, d.DB, d.Guardian, d.Authz, d.Posthog, d.Telemetry, d.Billing, d.BillingTracker,
		mcpservers.NewToolDispositionCache(d.Logger, d.DB, cacheImpl), platformmcp.NewSelectedUseRecorder(d.DB), toolfilter.NewSessionToolWitnessStore(d.Logger, cacheImpl), checkpoint, d.MCPRisk, d.ProtectedResources)
	proxy.TunnelMetrics = d.TunnelMetrics
	proxy.Connections = d.Connections
	proxy.MaxStreamAge = c.Duration("stream-max-age")
	cidrs := c.StringSlice("tunnel-gateway-cidr-blocks")
	for _, cidr := range cidrs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return nil, fmt.Errorf("invalid tunnel gateway CIDR block %q: %w", cidr, err)
		}
	}
	codeExecutor, err := newCodeExecutor(c, d.Logger, d.Guardian, cacheImpl)
	if err != nil {
		return nil, fmt.Errorf("initialize code runtime: %w", err)
	}
	// Service.Shutdown releases the runtime only once a service is returned.
	defer func() {
		if err != nil {
			err = errors.Join(err, releaseCodeExecutor(c.Context, codeExecutor))
		}
	}()
	service, err = mcp.NewService(d.AICatalog, d.Logger, d.Tracer, d.Meter, d.DB, d.Sessions, d.ChatSessions, d.Environment, d.Posthog, d.Features, d.ServerURL, d.SiteURL, d.Encryption, cacheImpl,
		d.Guardian, d.Functions, d.BillingTracker, d.Billing, d.Telemetry, d.ToolCallLogs, d.TelemetryService, d.RAG, d.Triggers, d.Authz, d.AssistantTokens, d.PrincipalCredentials, d.ShadowMCP, d.Audit, d.PlatformExtras, d.PlatformFeatureChecker, d.PlatformToolsets,
		d.Identity, usersessions.NewSigner(c.String(usersessions.JWTSigningKeyFlag)), d.Challenges, d.MCPRisk, proxy, route.NewRedis(d.Redis), c.String("tunnel-forward-token"), cidrs, d.CallerAssertions, d.Redis, d.EntryPoints.ClientRegistration, d.EntryPoints.Authorize,
		mcp.TunnelPublicConfig{SessionTTL: 0, LiveSessionCap: c.Int("public-tunnels-live-session-cap"), InitializeRate: ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0}, RequestRate: ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0}, MaxRequestLifetime: 0},
		mcp.MetaRuntimeConfig{MemberCallTimeout: c.Duration("meta-member-call-timeout"), ValidationTimeout: 0, AutoVerifyWait: 0, RecheckInterval: c.Duration("remote-session-recheck-interval"), RemoteSessionRefreshPolicy: remotesessions.NewFlagBackgroundRefreshPolicy(d.Logger, d.Features, remotesessions.BackgroundRefreshFlag(c.String("environment")))}, codeExecutor, d.Connections)
	if err != nil {
		return nil, fmt.Errorf("initialize MCP service: %w", err)
	}
	service.SetCallbackOrigins(d.CallbackOrigins)
	service.SetFeedback(mcpfeedback.NewRecorder(d.Logger, d.Meter, d.DB, chatredact.New(), mcpfeedback.NewLimits(ratelimit.NewRedisStore(d.Redis), d.Meter), gatewayRecordsServiceName, d.Features))
	service.SetPlatformHosts(d.PlatformHosts)
	service.SetOpenAIAppsChallengeToken(c.String("openai-apps-challenge-token"))
	if err := service.SetMCPRegistryAuth(c.String("mcp-registry-auth")); err != nil {
		return nil, fmt.Errorf("configure MCP registry auth: %w", err)
	}
	delegation := remotesessions.NewDelegationService(d.DB, d.Challenges)
	service.SetFederatedLoginConsumer(mcp.NewFederatedDelegationConsumer(delegation))
	chainer, err := newIdentityChainer(d.Logger, d.Meter, d.DB, d.Redis, d.Encryption, d.Guardian, d.Challenges, delegation, d.Audit)
	if err != nil {
		return nil, err
	}
	chainer.SetSpeakeasyIssuer(d.IssuerGate, d.IssuerSigner, d.Features)
	service.SetIdentityChainer(chainer)
	return service, nil
}

// releaseCodeExecutor stops a code runtime no MCP service took ownership of.
func releaseCodeExecutor(ctx context.Context, executor codemode.Executor) error {
	runtime, ok := executor.(interface{ Shutdown(context.Context) error })
	if !ok {
		return nil
	}
	if err := runtime.Shutdown(ctx); err != nil {
		return fmt.Errorf("release code runtime: %w", err)
	}
	return nil
}

func newIdentityChainer(logger *slog.Logger, meter metric.MeterProvider, db *pgxpool.Pool, redisClient *redis.Client, enc *encryption.Client, policy *guardian.Policy, challenges *remotesessions.ChallengeManager, delegation *remotesessions.DelegationService, auditLogger *audit.Logger) (*identitychaining.Chainer, error) {
	// Identity-assertion grants are verified against the trusted IdP's keys
	// under the same fetch budgets as its ID tokens.
	assertionKeys, err := remotesessions.NewIDTokenKeyResolver(logger, policy, meter, ratelimit.NewRedisStore(redisClient))
	if err != nil {
		return nil, fmt.Errorf("initialize identity chaining key resolver: %w", err)
	}
	chainer := identitychaining.New(logger, db, challenges.UpstreamTokens(), challenges, delegation, assertionKeys, cache.NewRedisCacheAdapter(redisClient))
	chainer.SetResourceResolver(challenges.ResolveEMAResource)
	chainer.SetCachedResourceResolver(challenges.CachedEMAResource)
	chainer.SetMeterProvider(meter)
	chainer.SetObserver(oktaresourceconnections.NewObserver(logger, meter, db, auditLogger))
	return chainer, nil
}

// platformMCPOrganizationGatewayListing lets Platform MCP report the
// organization gateway's serving rules for one server, which only the MCP
// service can evaluate.
func platformMCPOrganizationGatewayListing(service *mcp.Service) platformmcp.OrganizationGatewayListingReader {
	return func(ctx context.Context, organizationID string, projectID, serverID uuid.UUID) (string, error) {
		reason, err := service.OrganizationGatewayListing(ctx, organizationID, projectID, serverID)
		if err != nil {
			return "", fmt.Errorf("evaluate organization gateway listing: %w", err)
		}
		return string(reason), nil
	}
}

// newTunnelMetrics starts request metrics for an MCP server.
// If the publisher is unavailable, requests continue without metrics.
func newTunnelMetrics(ctx context.Context, logger *slog.Logger, broker gcp.PublisherBroker) (*metrics.Collector, func(context.Context) error) {
	const publisherInitTimeout = 5 * time.Second
	initCtx, cancel := context.WithTimeout(ctx, publisherInitTimeout)
	defer cancel()
	pub, err := metricspub.NewPublisher(initCtx, broker)
	if err != nil {
		logger.WarnContext(ctx, "tunnel metrics unavailable", attr.SlogError(err))
		return nil, func(context.Context) error { return nil }
	}
	return metricspub.Start(ctx, pub)
}
