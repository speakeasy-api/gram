package gram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/sourcegraph/conc/pool"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel"
	"go.temporal.io/sdk/client"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/control"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/internalsessionissuers"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/memory"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	oauthregistration "github.com/speakeasy-api/gram/server/internal/oauth/registration"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	platformtoolsruntime "github.com/speakeasy-api/gram/server/internal/platformtools/runtime"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/approval"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	slack_client "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
)

// mcpServerFlags accepts the same runtime configuration as `gram start` so the
// MCP tier can run from the same environment as the API server. Temporal and
// worker flags are accepted but never read: this command has no Temporal
// dependency by design.
func mcpServerFlags() []cli.Flag {
	flags := append(mcpRuntimeFlags(), transcriptFlags()...)
	return append(flags,
		riskFingerprintPepperFlag(),
		&cli.StringFlag{Name: "address", Value: ":8080", Usage: "HTTP address to listen on", EnvVars: []string{"GRAM_SERVER_ADDRESS"}},
		&cli.StringFlag{Name: "ssl-key-file", Usage: "The SSL key file path to use for the server", EnvVars: []string{"GRAM_SSL_KEY_FILE"}},
		&cli.StringFlag{Name: "ssl-cert-file", Usage: "The SSL certificate file path to use for the server", EnvVars: []string{"GRAM_SSL_CERT_FILE"}},
	)
}

// newMCPCommand starts the public MCP and OAuth serving tier: the /mcp
// servers, their OAuth authorization surface and well-known metadata,
// and the retired OAuth proxy tombstone. It deliberately duplicates the parts
// of `gram start` it needs rather than sharing wiring, so the tier's
// dependency graph stays small and explicit. It never constructs a Temporal
// client, so it keeps serving through a Temporal outage.
func newMCPCommand() *cli.Command {
	shutdown := &mcpServerShutdown{
		funcs:              nil,
		dbClose:            func() {},
		redisClose:         func() error { return nil },
		clickhouseShutdown: noopShutdown,
	}
	flags := mcpServerFlags()
	return &cli.Command{
		Name:  "mcp",
		Usage: "Start the MCP and OAuth serving tier (no Temporal dependency)",
		Flags: flags,
		Action: func(c *cli.Context) error {
			return runMCPServer(c, shutdown)
		},
		Before: func(ctx *cli.Context) error {
			return loadConfigFromFile(ctx, flags)
		},
		After: func(c *cli.Context) error {
			ctx := context.WithoutCancel(c.Context)
			logger := PullLogger(c.Context)
			// The datastore clients close last, after every registered
			// shutdown func has had the chance to flush through them.
			defer shutdown.dbClose()
			defer o11y.LogDefer(ctx, logger, "failed to close redis client", shutdown.redisClose)
			defer o11y.LogDefer(ctx, logger, "failed to shut down clickhouse client", func() error { return shutdown.clickhouseShutdown(ctx) })
			return runShutdown(logger, c.Context, shutdown.funcs)
		},
	}
}

// mcpServerShutdown collects what the action opens so the command's After
// hook can release it, mirroring `gram start`. funcs run concurrently through
// runShutdown; the datastore closers run afterwards in After.
type mcpServerShutdown struct {
	funcs              []func(context.Context) error
	dbClose            func()
	redisClose         func() error
	clickhouseShutdown func(context.Context) error
}

func runMCPServer(c *cli.Context, shutdown *mcpServerShutdown) error {
	const serviceName = "gram-mcp"
	serviceEnv := c.String("environment")
	appinfo := o11y.PullAppInfo(c.Context)
	appinfo.Command = "mcp"
	logger := PullLogger(c.Context).With(
		attr.SlogComponent("mcp"),
		attr.SlogServiceName(serviceName),
		attr.SlogServiceVersion(shortGitSHA()),
		attr.SlogServiceEnv(serviceEnv),
	)
	slog.SetDefault(logger)

	ctx, cancel := context.WithCancel(c.Context)
	defer cancel()

	otelShutdown, err := o11y.SetupOTelSDK(ctx, logger, o11y.SetupOTelSDKOptions{
		ServiceName:    serviceName,
		ServiceVersion: shortGitSHA(),
		GitSHA:         GitSHA,
		Partition:      PullPartition(ctx),
		EnableTracing:  c.Bool("with-otel-tracing"),
		EnableMetrics:  c.Bool("with-otel-metrics"),
	})
	if err != nil {
		return fmt.Errorf("setup opentelemetry sdk: %w", err)
	}
	shutdown.funcs = append(shutdown.funcs, otelShutdown)
	tracerProvider, meterProvider := otel.GetTracerProvider(), otel.GetMeterProvider()

	db, err := newDBClient(ctx, logger, meterProvider, c.String("database-url"), dbClientOptions{enableUnsafeLogging: c.Bool("unsafe-db-log")})
	if err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}
	shutdown.dbClose = db.Close
	aiCatalog, stopAICatalog, err := startAICatalog(ctx, db, logger, meterProvider)
	if err != nil {
		return err
	}
	defer stopAICatalog()

	if err := o11y.StartObservers(meterProvider, db); err != nil {
		return fmt.Errorf("start database observers: %w", err)
	}

	chDB, chShutdown, err := newClickhouseClient(ctx, logger, c)
	if err != nil {
		return fmt.Errorf("connect to clickhouse: %w", err)
	}
	shutdown.clickhouseShutdown = chShutdown

	redisClient, err := newRedisClient(ctx, redisClientOptions{
		redisAddr:     c.String("redis-cache-addr"),
		redisPassword: c.String("redis-cache-password"),
		redisCA:       redisCacheCA(c),
		enableTracing: c.Bool("redis-enable-tracing"),
	})
	if err != nil {
		return fmt.Errorf("connect to redis: %w", err)
	}
	shutdown.redisClose = redisClient.Close
	cacheImpl := cache.NewRedisCacheAdapter(redisClient)

	assetStorage, stop, err := newAssetStorage(ctx, logger, assetStorageOptions{assetsBackend: c.String("assets-backend"), assetsURI: c.String("assets-uri")})
	if err != nil {
		return fmt.Errorf("initialize asset storage: %w", err)
	}
	shutdown.funcs = append(shutdown.funcs, stop)

	guardianPolicy, err := newGuardianPolicy(c, logger, tracerProvider, meterProvider, redisClient)
	if err != nil {
		return err
	}
	identityDeps, err := newServerIdentity(ctx, c, logger, tracerProvider, db, redisClient, guardianPolicy)
	if err != nil {
		return err
	}
	posthogClient, featureFlags := identityDeps.Posthog, identityDeps.Features
	billingRepo, billingTracker := identityDeps.Billing, identityDeps.BillingTracker
	productFeatures, siteURL := identityDeps.ProductFeatures, identityDeps.SiteURL
	identityResolver, sessionManager, chatSessions := identityDeps.Identity, identityDeps.Sessions, identityDeps.ChatSessions

	staffOrg, err := staffOrganizationFromCLI(c)
	if err != nil {
		return err
	}
	if err := verifyStaffOrganization(ctx, logger, db, staffOrg); err != nil {
		return err
	}
	serverURL, err := url.Parse(c.String("server-url"))
	if err != nil {
		return fmt.Errorf("parse server url: %w", err)
	}
	if err := validateServerURL(serverURL, serviceEnv); err != nil {
		return fmt.Errorf("invalid server url: %w", err)
	}
	callerAssertions, err := mcpauthz.New(c.String("authz-private-key"), c.String("authz-public-keys"), c.String("authz-issuer-url"), c.String("environment") == "local")
	if err != nil {
		return fmt.Errorf("configure caller assertions: %w", err)
	}

	authenticationHost, err := mcp.NewAuthenticationHost(c.String("authentication-host-url"), serverURL, serviceEnv)
	if err != nil {
		return fmt.Errorf("invalid authentication host url: %w", err)
	}
	platformHosts, err := parsePlatformHosts(c, authenticationHost)
	if err != nil {
		return err
	}
	callbackOrigins, err := callbackOriginsFromCLI(c, serverURL, serviceEnv, platformHosts)
	if err != nil {
		return err
	}
	orgHosts, err := orgHostResolverFromCLI(c, serverURL, siteURL, serviceEnv, platformHosts)
	if err != nil {
		return err
	}
	callbackOrigins.OrganizationHosts = orgHosts
	identityResolver.SetNewOrganizationDefaultHost(orgHosts.NewOrganizationDefaultHost())
	identityResolver.SetOrganizationCreationRecorder(orgprovision.NewCreationRecorder(meterProvider))

	enc, err := encryption.New(c.String("encryption-key"))
	if err != nil {
		return fmt.Errorf("create encryption client: %w", err)
	}
	env := environments.NewEnvironmentEntries(logger, db, enc, mcpmetadata_repo.New(db))
	auditLogger := newAuditLogger()

	gcpIdentity := newGCPIdentity(ctx, logger, c)
	orgEncryption, err := newOrgEncryption(ctx, logger, c, db, gcpIdentity, auditLogger, meterProvider)
	if err != nil {
		return err
	}

	// No key refresher: refreshing a provisioned key is a Temporal workflow,
	// and provisioning tolerates its absence.
	orEndpoints := openrouter.EndpointsFor(PullPartition(ctx))
	var openRouter openrouter.Provisioner
	if serviceEnv == "local" {
		openRouter = openrouter.NewDevelopment(c.String("openrouter-dev-key"))
	} else {
		openRouterFederation, err := newOpenRouterFederation(c, logger, guardianPolicy, orEndpoints)
		if err != nil {
			return err
		}

		openRouter = openrouter.New(logger, tracerProvider, guardianPolicy, db, serviceEnv, PullPartition(ctx), productFeatures, billingTracker, staffOrg, openRouterFederation)
	}

	tigrisStore, stop, err := newTigrisStore(ctx, c, logger)
	if err != nil {
		return fmt.Errorf("create tigris asset store: %w", err)
	}
	shutdown.funcs = append(shutdown.funcs, stop)
	functionsOrchestrator, stop, err := newFunctionOrchestrator(c, logger, tracerProvider, guardianPolicy, db, assetStorage, tigrisStore, orgEncryption.RunnerKeys(logger, enc))
	if err != nil {
		return fmt.Errorf("create functions orchestrator: %w", err)
	}
	shutdown.funcs = append(shutdown.funcs, stop)

	roleClient, err := newAccessRoleProvider(ctx, logger, guardianPolicy, c)
	if err != nil {
		return fmt.Errorf("create access role provider: %w", err)
	}
	authzEngine := authz.NewEngine(logger, db,
		authz.ChallengeLoggingEnabled(newFeatureChecker(logger, productFeatures, productfeatures.FeatureAuthzChallengeLogging)),
		roleClient, authz.EngineOpts{
			AdmitPrincipalCredential:         runtimepolicy.AdmitPrincipalCredential,
			AdmitPrincipalCredentialWithDBTX: runtimepolicy.AdmitPrincipalCredentialWithDBTX,
			AdmitWorkloadSession:             runtimepolicy.AdmitWorkloadSession,
			AdmitWorkloadSessionInTx:         runtimepolicy.AdmitWorkloadSessionInTx,
			DevMode:                          serviceEnv == "local",
			LoadUserPolicy:                   nil,
		})

	_, psbroker, stop, err := newPubSubClient(ctx, c, logger)
	if err != nil {
		return fmt.Errorf("create pubsub client: %w", err)
	}
	pubsubShutdown := len(shutdown.funcs)
	shutdown.funcs = append(shutdown.funcs, stop)
	publishers, stopPublishers, err := newPublishers(ctx, psbroker)
	if err != nil {
		return fmt.Errorf("create publishers: %w", err)
	}
	enforcementDispatcher, enforcementShutdown := newRiskEnforcementDispatcher(
		ctx,
		logger,
		tracerProvider,
		meterProvider,
		redisClient,
		psbroker,
		featureFlags,
	)
	// Shutdown funcs run concurrently, so everything publishing through
	// psbroker stops in order inside its close.
	var drainRisk func(context.Context) error
	var shutdownConnections func(context.Context) error
	stopPubSub := shutdown.funcs[pubsubShutdown]
	shutdown.funcs[pubsubShutdown] = func(ctx context.Context) error {
		var errs []error
		// The recorder publishes its exports, so only the publishers wait for it.
		waitConnections := startShutdown(ctx, shutdownConnections)
		if drainRisk != nil {
			errs = append(errs, drainRisk(ctx))
		}
		if enforcementShutdown != nil {
			errs = append(errs, enforcementShutdown(ctx))
		}
		errs = append(errs, waitConnections())
		return errors.Join(append(errs, stopPublishers(ctx), stopPubSub(ctx))...)
	}

	logsEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureLogs)
	toolIOLogsEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureToolIOLogs)
	sessionCaptureEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureSessionCapture)
	telemLogger, stop := newTelemetryLogger(ctx, logger, tracerProvider, meterProvider, db, cacheImpl, chDB, logsEnabled, toolIOLogsEnabled,
		tm.NewLogPublisher(logger, tracerProvider, meterProvider, publishers.TelemetryLogs))
	shutdown.funcs = append(shutdown.funcs, stop)
	telemSvc := tm.NewService(logger, tracerProvider, db, chDB, chDB, sessionManager, chatSessions, logsEnabled, sessionCaptureEnabled, posthogClient, authzEngine, featureFlags)

	// Platform memory tools and dynamic tool search need a completions client.
	// The chat writer captures any transcript they produce but carries none of
	// the Temporal-backed observers `gram start` attaches.
	chatWriter, stop := chat.NewChatMessageWriter(logger, db, assetStorage)
	shutdown.funcs = append(shutdown.funcs, stop)
	transcripts, stopTranscripts, err := configureTranscripts(ctx, c, db, chatWriter, orgEncryption, featureFlags, logger, tracerProvider, meterProvider)
	if err != nil {
		return err
	}
	shutdown.funcs = append(shutdown.funcs, stopTranscripts)
	completions := openrouter.NewUnifiedClient(logger, guardianPolicy, orEndpoints, openRouter,
		chat.NewChatMessageCaptureStrategy(logger, meterProvider, db, chatWriter), chat.NewDefaultUsageTrackingStrategy(db, logger, billingTracker), nil, telemLogger)
	memoryService := memory.NewMemoryService(logger, tracerProvider, meterProvider, db, completions, auditLogger)
	ragService := rag.NewToolsetVectorStore(logger, tracerProvider, db, completions)
	shadowMCPClient := shadowmcp.NewClient(logger, db, cacheImpl, serverURL).WithFeatureFlags(featureFlags)
	// An unusable keyring keeps the gateway serving: held calls fail closed and
	// warnings become plain blocks, as with no keyring at all.
	riskFingerprinter, err := parseOptionalPepperKeyRing(ctx, logger, c.String("risk-fingerprint-pepper-keyring"))
	if err != nil {
		logger.ErrorContext(ctx, "risk fingerprint pepper keyring is unusable; approval-gated calls and warnings will be blocked", attr.SlogError(err))
		var disabled risk.Fingerprinter
		riskFingerprinter = disabled
	}
	approvalService := approval.NewService(logger, db, serverURL, auditLogger, riskFingerprinter)
	mcpRiskEvaluator, mcpRiskScanner, err := newMCPRiskEvaluator(
		c, logger, tracerProvider, meterProvider, db, enc, redisClient, featureFlags, enforcementDispatcher, completions, guardianPolicy, openRouter, orEndpoints, publishers, shadowMCPClient, toolIOLogsEnabled,
		approvalService, transcripts,
	)
	if err != nil {
		return err
	}
	mcpRiskScanner.SetCallKeys(riskFingerprinter)
	drainRisk = func(ctx context.Context) error {
		return errors.Join(mcpRiskEvaluator.Drain(ctx), mcpRiskScanner.Shutdown(ctx))
	}
	slackClient := slack_client.NewSlackClient(guardianPolicy)
	// Listing and reading triggers works without Temporal; scheduling one
	// returns an error from the trigger tool instead of dispatching.
	assistantIdentities := newAssistantIdentities(c, auditLogger)
	triggerApp := newTriggersApp(logger, db, enc, nil, telemLogger, auditLogger, serverURL, siteURL, platformHosts, slackClient, cacheImpl, assistantIdentities, ratelimit.NewRedisStore(redisClient), meterProvider)
	principalCredentials := principalcredential.New(callerAssertions, db)
	assistantTokenManager := assistanttokens.New(c.String(usersessions.JWTSigningKeyFlag), db, authzEngine, principalCredentials, cacheImpl)
	platformExtras := append([]platformtools.ExternalTool{}, platformtoolsruntime.MemoryExternalTools(memoryService)...)
	platformExtras = append(platformExtras, platformtoolsruntime.AssistantSkillTools(logger, db)...)

	kmsSigningClients, err := newKMSSigningClients(ctx, logger, c)
	if err != nil {
		return fmt.Errorf("build kms signing client factory: %w", err)
	}
	clientAssertionSigner := remotesessions.NewKMSClientAssertionSigner(logger, db, gcpIdentity, kmsSigningClients)
	clientAssertionSigner.PinManagedSigner(c.String(identityProviderSigningServiceAccount))
	issuerGate := newInternalSessionIssuerGate(c, db, featureFlags, false)
	issuerSigner := internalsessionissuers.NewSigner(logger, tracerProvider, meterProvider, db, issuerGate, gcpIdentity, kmsSigningClients, internalIssuerSignerConfig(c, callbackOrigins.Outbound))
	issuerGate.SetSigningAuthority(issuerSigner.CheckAuthority)
	issuerGate.SetEnableAuthority(issuerSigner.CheckEnableAuthority)

	tunnelHTTPClient, err := newTunnelHTTPClient(c, guardianPolicy, redisClient)
	if err != nil {
		return fmt.Errorf("build tunnel http client: %w", err)
	}
	protectedResources := protectedresource.NewProber(db, guardianPolicy)
	connectionRecorder := mcpconnectionattempts.NewRecorder(logger, meterProvider, chDB, logsEnabled, connectionDeviceKeys(ctx, logger, c.String("risk-fingerprint-pepper-keyring")), newConnectionLogExport(publishers.OTELLogs))
	shutdownConnections = connectionRecorderShutdown(connectionRecorder)
	remoteSessionDeps, err := newMCPRemoteSessionDependencies(logger, tracerProvider, meterProvider, db, enc, guardianPolicy, tunnelHTTPClient, redisClient, serverURL, callbackOrigins, auditLogger, clientAssertionSigner, protectedResources, featureFlags, connectionRecorder, orgEncryption)
	if err != nil {
		return err
	}
	tunnelCollector, stopTunnelMetrics := newTunnelMetrics(ctx, logger, psbroker)
	stopClient := shutdown.funcs[pubsubShutdown]
	shutdown.funcs[pubsubShutdown] = func(ctx context.Context) error {
		return errors.Join(stopTunnelMetrics(ctx), stopClient(ctx))
	}
	entryPoints := ratelimit.NewEntryPoints(redisClient, meterProvider, logger)
	mcpService, err := newMCPService(c, mcpServiceDependencies{
		EntryPoints:      entryPoints,
		Connections:      connectionRecorder,
		AICatalog:        aiCatalog,
		CallerAssertions: callerAssertions,
		IssuerGate:       issuerGate, IssuerSigner: issuerSigner,
		Logger: logger, Tracer: tracerProvider, Meter: meterProvider, DB: db, Redis: redisClient,
		TunnelMetrics: tunnelCollector,
		Sessions:      sessionManager, ChatSessions: chatSessions, Environment: env,
		Posthog: posthogClient, Features: featureFlags, ServerURL: serverURL, SiteURL: siteURL,
		Encryption: enc, Guardian: guardianPolicy, Functions: functionsOrchestrator,
		BillingTracker: billingTracker, Billing: billingRepo, Telemetry: telemLogger, TelemetryService: telemSvc,
		ToolCallLogs: newToolCallLogs(publishers.OTELLogs),
		RAG:          ragService, Triggers: triggerApp, Authz: authzEngine, AssistantTokens: assistantTokenManager, PrincipalCredentials: principalCredentials,
		ShadowMCP: shadowMCPClient, MCPRisk: mcpRiskEvaluator, Audit: auditLogger,
		PlatformExtras: platformExtras, PlatformFeatureChecker: productFeatures.PlatformFeatureCheck,
		PlatformToolsets: map[string]platformtools.Toolset{}, Identity: identityResolver, Challenges: remoteSessionDeps.Challenges, CallbackOrigins: callbackOrigins, PlatformHosts: platformHosts,
		ProtectedResources: protectedResources,
	})
	if err != nil {
		return err
	}
	// Consent runs on this tier in production. Compose the same attachment
	// service and transactional owner authorizer as gram start, without mounting
	// its dashboard RPC routes or introducing a Temporal client.
	clientSecrets := orgEncryption.ClientSecrets(logger, enc)
	upstreamTokens := orgEncryption.UpstreamTokens(logger, enc)
	identityCommitter := remotesessions.NewIdentityCommitter(logger, db, enc, clientSecrets, auditLogger, serverURL, guardianPolicy, tunnelHTTPClient, oauthregistration.NewMetrics(logger, meterProvider))
	identityCommitter.SetCallbackOrigins(callbackOrigins)
	remoteSessionsRefresher := remotesessions.NewRefreshService(logger, meterProvider, db, enc, guardianPolicy, tunnelHTTPClient, cacheImpl,
		remotesessions.WithRefreshIDTokenVerifier(remoteSessionDeps.Verifier),
		remotesessions.WithRefreshIssuerMetadataRefresher(remoteSessionDeps.Refresher),
		remotesessions.WithRefreshSessionEnricher(remoteSessionDeps.Enricher),
		remotesessions.WithRefreshTokenEndpointAssertionSigner(clientAssertionSigner),
		remotesessions.WithRefreshConnectionRecorder(connectionRecorder),
		remotesessions.WithRefreshFeatureFlags(featureFlags),
		remotesessions.WithRefreshClientSecrets(clientSecrets),
		remotesessions.WithRefreshUpstreamTokens(upstreamTokens))
	remoteSessionsService := remotesessions.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, enc, clientSecrets, env, guardianPolicy, tunnelHTTPClient, auditLogger, serverURL, identityCommitter, remoteSessionsRefresher, productFeatures, protectedResources)
	remoteSessionsService.SetCallbackOrigins(callbackOrigins)
	remoteSessionsService.SetFeatureFlags(featureFlags)
	remoteSessionsService.SetSpeakeasySigningAvailable(issuerSigner.Available())
	remoteSessionsService.SetBindingAuthorizer(func(ctx context.Context, tx pgx.Tx, id uuid.UUID, write bool) error {
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		if !ok || authCtx == nil {
			return oops.C(oops.CodeNotFound)
		}
		predicate := agentmanagement.OwnedAgentAuthorize
		if write {
			predicate = agentmanagement.OwnedAgentSetup
		}
		authorizer := agentmanagement.NewAuthorizer(authzEngine)
		_, _, err := authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, predicate)
		if err != nil && !write {
			_, _, err = authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, agentmanagement.OwnedAgentSetup)
		}
		if err != nil {
			return fmt.Errorf("authorize attachment owner: %w", err)
		}
		return nil
	})
	bindingRefreshAttempts := remotesessions.NewBindingRefreshAttempts(logger, cache.NewRedisCacheAdapter(redisClient))
	remoteSessionsService.SetBindingRefreshAttempts(bindingRefreshAttempts)
	mcpService.SetBindingRefreshAttempts(bindingRefreshAttempts)
	mcpService.SetConsentBindingService(remoteSessionsService)
	mcpService.StartRemoteSessionRecheck(ctx)

	// Private ingress expansion is never admitted here: the lifecycle
	// reconciler is a Temporal worker this tier does not run. Observation and
	// containment still resolve through the same admission checks.
	admission := networkingress.NewExpansionAdmission(productFeatures, false, c.Bool("network-ingress-enabled"))
	metadata := mcpmetadata.NewService(logger, tracerProvider, meterProvider, db, sessionManager, serverURL, siteURL, cacheImpl, authzEngine, auditLogger, admission.CheckExpansion)
	runtime, err := buildMCPServerRuntime(mcpServerRuntimeDependencies{AICatalog: aiCatalog, MCP: mcpService, Metadata: metadata})
	if err != nil {
		return fmt.Errorf("build MCP server runtime: %w", err)
	}

	mux, err := newMCPServerMux(c, logger, db, serverURL, aiCatalog, authenticationHost, platformHosts, chatSessions, publishers)
	if err != nil {
		return err
	}
	attachMCPRoutes(mux, logger, db, runtime, callbackOrigins.Outbound, siteURL)
	if err := setNotFoundHandler(mux, mcp.NotFoundHandler(logger)); err != nil {
		return err
	}
	mcp.AttachAuthenticationHost(authenticationHost, runtime.MCP)
	attachApprovals(mux, logger, approvalService, runtime.MCP, ratelimit.NewRedisStore(redisClient))
	usersessions.AttachRetiredProxy(mux, logger)

	// Requests get their own base context so the shutdown deadline can cancel
	// the ones still running without cancelling ctx, which the probe drain
	// below still needs.
	requestCtx, cancelRequests := context.WithCancelCause(ctx)
	defer cancelRequests(nil)
	srv := &http.Server{
		Addr:              c.String("address"),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		// Mirrors `gram start`: the fronting load balancer retires idle
		// backend connections at 600s, so the backend must outlast it. No
		// WriteTimeout, since this mux serves long-lived MCP streams.
		IdleTimeout: 620 * time.Second,
		BaseContext: func(net.Listener) context.Context { return requestCtx },
	}

	sigctx, sigcancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer sigcancel()
	group := pool.New()
	group.Go(func() {
		<-sigctx.Done()
		logger.InfoContext(ctx, "shutting down mcp server")
		// Listen streams never finish on their own, so end them first and
		// let their clients reconnect to a replica that is still serving.
		mcpService.StartDrain(requestInterruptAfter)
		drainHTTPServer(ctx, logger, srv, cancelRequests, shutdownDrainTimeout, "failed to shutdown mcp server")
		// Handlers are drained; the automatic remote-session probes they
		// detached still write verdicts, so give them their own budget before
		// the datastores close.
		drainCtx, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), probeDrainTimeout)
		defer cancelDrain()
		if err := mcpService.Shutdown(drainCtx); err != nil {
			logger.ErrorContext(ctx, "drain automatic remote session verifications", attr.SlogError(err))
		}
	})

	stopControl, err := startMCPControlServer(ctx, c, logger, srv.Addr, db, redisClient)
	if err != nil {
		return err
	}
	shutdown.funcs = append(shutdown.funcs, stopControl)

	tlsEnabled := c.String("ssl-key-file") != "" && c.String("ssl-cert-file") != ""
	var serveErr error
	if tlsEnabled {
		logger.InfoContext(ctx, "mcp server started with tls", attr.SlogServerAddress(srv.Addr))
		serveErr = srv.ListenAndServeTLS(c.String("ssl-cert-file"), c.String("ssl-key-file"))
	} else {
		logger.InfoContext(ctx, "mcp server started", attr.SlogServerAddress(srv.Addr))
		serveErr = srv.ListenAndServe()
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil // Shutdown was requested; the drain below is the normal exit.
	}
	if serveErr != nil {
		logger.ErrorContext(ctx, "mcp server error", attr.SlogError(serveErr))
		sigcancel()
	}
	// ListenAndServe returns the instant Shutdown is called. Wait for the drain
	// before cancelling ctx, which is the server's BaseContext.
	group.Wait()
	remoteSessionDeps.Refresher.Shutdown()
	cancel()
	if serveErr != nil {
		return fmt.Errorf("serve mcp: %w", serveErr)
	}
	return nil
}

// attachMCPRoutes mounts the tier's MCP, OAuth and OAuth metadata routes. The
// edge sends all of /.well-known/oauth-client here, so the assistant documents
// are mounted next to the outbound session client documents mcp.Attach mounts.
func attachMCPRoutes(mux goahttp.Muxer, logger *slog.Logger, db *pgxpool.Pool, runtime *mcpServerRuntime, outboundOrigin, siteURL *url.URL) {
	internalsessionissuers.AttachDiscovery(mux, db, logger)
	assistants.AttachClientMetadataDocuments(mux, logger.With(attr.SlogComponent("assistants")), db, outboundOrigin, siteURL)
	mcp.Attach(mux, runtime.MCP, runtime.Metadata)
}

// newMCPServerMux builds the public listener middleware chain for the MCP
// tier. It mirrors the public-route portion of the `gram start` chain and
// omits the marketplace, hooks, and management-API layers.
func newMCPServerMux(c *cli.Context, logger *slog.Logger, db *pgxpool.Pool, serverURL *url.URL, aiCatalog *aivendors.Store, authenticationHost *mcp.AuthenticationHost, platformHosts map[string]string, chatSessions middleware.ChatSessionValidator, publishers *background.Publishers) (goahttp.Muxer, error) {
	mux := goahttp.NewMuxer()
	// Outermost and outside ResponseCompression, as in the `gram start` chain.
	mux.Use(middleware.SafeResponseHeaders)
	mux.Use(middleware.NetworkServingPolicyVersion)
	mux.Use(middleware.StripPrivateIngressHeaders)
	mux.Use(middleware.SpeakeasyAIHeaders(otel.GetMeterProvider()))
	mux.Use(func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
				w.WriteHeader(http.StatusOK)
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	mux.Use(middleware.DropInboundOTelBaggage)
	mux.Use(middleware.PublicHTTPTracing("gram-mcp"))
	mux.Use(middleware.RouteLabelerMiddleware)
	mux.Use(middleware.MCPProtocolVersionTelemetry)
	mux.Use(middleware.NewHTTPLoggingMiddleware(logger))
	mux.Use(middleware.NewRecovery(logger))
	mux.Use(middleware.CORSMiddleware(c.String("environment"), c.String("server-url"), platformOrigins(platformHosts), chatSessions, middleware.WithAuthenticationHost(authenticationHost.Matches)))
	mcpSecurity, err := middleware.MCPSecurity(logger, append([]string{c.String("server-url"), c.String("site-url")}, platformOrigins(platformHosts)...), mcp.ServesInstallPage)
	if err != nil {
		return nil, fmt.Errorf("configure mcp security middleware: %w", err)
	}
	// Response compression and the request body limit live in the app because
	// the Gateway edge offers neither. Below CORS so a 413 carries CORS
	// headers, and outside the bandwidth meter: handlers write uncompressed
	// bytes into the meter, which forwards them to the compressor, so billed
	// egress is the size of the uncompressed body.
	mux.Use(middleware.ResponseCompression())
	mux.Use(middleware.RequestBodyLimit(logger, constants.MaxRequestBodyBytes))
	// Below CORS, which browser OAuth clients need on the authentication
	// host too. Above MCPSecurity, so MCP endpoint paths answer 404 there like
	// every route the host does not serve, and above customdomains.Middleware,
	// which refuses hosts it does not know.
	// Above the authentication host, whose router serves its routes itself.
	mux.Use(aiCatalog.Middleware)
	mux.Use(authenticationHost.Middleware)
	mux.Use(mcpSecurity)
	mux.Use(customdomains.Middleware(logger, db, c.String("environment"), serverURL, platformHosts))
	// Middleware outside the meter must not consume request bodies or buffer,
	// truncate, or replace successful response bodies; those bytes would not
	// be counted. Two exceptions are deliberate. ResponseCompression
	// transforms bytes after the meter has counted them. RequestBodyLimit
	// answers a body that overflows during a read with a 413, so the meter
	// counts the handler's discarded response (a small error body) rather
	// than the 413.
	mux.Use(metering.NewMCPBandwidthMiddleware(logger, publishers.MeterReadings))
	mux.Use(middleware.SessionMiddleware)
	return mux, nil
}

// startMCPControlServer exposes readiness for the tier: the API listener, the
// database, and Redis. There is no Temporal resource to report.
func startMCPControlServer(ctx context.Context, c *cli.Context, logger *slog.Logger, listenAddr string, db *pgxpool.Pool, redisClient *redis.Client) (func(context.Context) error, error) {
	tlsEnabled := c.String("ssl-key-file") != "" && c.String("ssl-cert-file") != ""
	if listenAddr == "" {
		listenAddr = ":8080"
	}
	host, port, _ := net.SplitHostPort(listenAddr)
	if host == "" {
		host = "localhost"
	}
	healthzEndpoint := &o11y.HTTPEndpoint{
		URL: &url.URL{
			Scheme: conv.Ternary(tlsEnabled, "https", "http"),
			Host:   net.JoinHostPort(host, port),
			Path:   "/healthz",
		},
		TLSCertificate: nil,
	}
	if tlsEnabled {
		cert, err := os.ReadFile(c.String("ssl-cert-file"))
		if err != nil {
			return nil, fmt.Errorf("read TLS certificate for health check: %w", err)
		}
		healthzEndpoint.TLSCertificate = cert
	}
	controlServer := control.Server{
		Address:              c.String("control-address"),
		Logger:               logger.With(attr.SlogComponent("control")),
		EnableDebugEndpoints: c.Bool(controlDebugEndpointsFlag),
	}
	stop, err := controlServer.Start(ctx, o11y.NewHealthCheckHandler(
		[]*o11y.NamedResource[*o11y.HTTPEndpoint]{{Name: "api", Resource: healthzEndpoint}},
		[]*o11y.NamedResource[*pgxpool.Pool]{{Name: "default", Resource: db}},
		[]*o11y.NamedResource[*redis.Client]{{Name: "default", Resource: redisClient}},
		[]*o11y.NamedResource[client.Client]{},
	))
	if err != nil {
		return nil, fmt.Errorf("start control server: %w", err)
	}
	return stop, nil
}
