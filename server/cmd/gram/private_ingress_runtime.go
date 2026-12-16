package gram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel"

	meteringv1 "github.com/speakeasy-api/gram/infra/gen/gram/metering/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"

	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/analysis"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/internalsessionissuers"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	metadatarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/memory"
	"github.com/speakeasy-api/gram/server/internal/netingress"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	platformruntime "github.com/speakeasy-api/gram/server/internal/platformtools/runtime"
	platformskills "github.com/speakeasy-api/gram/server/internal/platformtools/skills"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/skills/efficacy"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	slackapi "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/api"
	slackclient "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
)

// connectionRecorderDrainTimeout bounds the connection outcome writer's drain, so a
// stalled ClickHouse leaves the cleanups that run after it their share of the budget.
const connectionRecorderDrainTimeout = 30 * time.Second

type privateIngressRuntime struct {
	DB       *pgxpool.Pool
	Redis    *redis.Client
	Temporal *tenv.Environment
	Runtime  *mcpServerRuntime
	cleanup  []func(context.Context) error

	// MeterReadings publishes metering readings, including MCP bandwidth.
	MeterReadings gcp.Publisher[*meteringv1.MeterReading]

	// TokenReviewer verifies attestation tokens: Kubernetes TokenReview in a
	// cluster, or the HMAC-signed local tokens in local development.
	TokenReviewer netingress.TokenReviewer
}

func (r *privateIngressRuntime) Close(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownDrainTimeout)
	defer cancel()
	for _, v := range slices.Backward(r.cleanup) {
		_ = o11y.LogDefer(ctx, slog.Default(), "close private ingress dependency", func() error { return v(ctx) })
	}
}

func validatePrivateIngressTemporalConfig(c *cli.Context) error {
	if c.String("temporal-address") == "" || c.String("temporal-namespace") == "" || c.String("temporal-task-queue") == "" {
		return fmt.Errorf("private ingress Temporal address, namespace, and task queue are required")
	}
	return validateNetworkIngressWorkerTemporalTLS(c.String("environment"), c.String("temporal-client-cert"), c.String("temporal-client-key"))
}

func newPrivateIngressRuntime(ctx context.Context, c *cli.Context, logger *slog.Logger) (_ *privateIngressRuntime, err error) {
	if err := validatePrivateIngressTemporalConfig(c); err != nil {
		return nil, err
	}
	r := &privateIngressRuntime{DB: nil, Redis: nil, Temporal: nil, Runtime: nil, cleanup: nil, MeterReadings: nil, TokenReviewer: nil}
	defer func() {
		if err != nil {
			r.Close(ctx)
		}
	}()
	tracerProvider, meterProvider := otel.GetTracerProvider(), otel.GetMeterProvider()
	db, err := newDBClient(ctx, logger, meterProvider, c.String("database-url"), dbClientOptions{enableUnsafeLogging: c.Bool("unsafe-db-log")})
	if err != nil {
		return nil, err
	}
	r.DB = db
	r.cleanup = append(r.cleanup, func(context.Context) error { db.Close(); return nil })
	aiCatalog, stopAICatalog, err := startAICatalog(ctx, db, logger, meterProvider)
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, func(context.Context) error { stopAICatalog(); return nil })
	chDB, stop, err := newClickhouseClient(ctx, logger, c)
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, stop)
	if err := o11y.StartObservers(meterProvider, db); err != nil {
		return nil, fmt.Errorf("start private ingress database observers: %w", err)
	}
	assetStorage, stop, err := newAssetStorage(ctx, logger, assetStorageOptions{assetsBackend: c.String("assets-backend"), assetsURI: c.String("assets-uri")})
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, stop)
	redisClient, err := newRedisClient(ctx, redisClientOptions{redisAddr: c.String("redis-cache-addr"), redisPassword: c.String("redis-cache-password"), redisCA: redisCacheCA(c), enableTracing: c.Bool("redis-enable-tracing")})
	if err != nil {
		return nil, err
	}
	r.Redis = redisClient
	r.cleanup = append(r.cleanup, func(context.Context) error { return redisClient.Close() })
	cacheImpl := cache.NewRedisCacheAdapter(redisClient)
	guardianPolicy, err := newGuardianPolicy(c, logger, tracerProvider, meterProvider, redisClient)
	if err != nil {
		return nil, err
	}
	identityDeps, err := newServerIdentity(ctx, c, logger, tracerProvider, db, redisClient, guardianPolicy)
	if err != nil {
		return nil, err
	}
	posthogClient, featureFlags := identityDeps.Posthog, identityDeps.Features
	billingRepo, billingTracker := identityDeps.Billing, identityDeps.BillingTracker
	productFeatures, siteURL := identityDeps.ProductFeatures, identityDeps.SiteURL
	identityResolver, sessionManager, chatSessions := identityDeps.Identity, identityDeps.Sessions, identityDeps.ChatSessions
	staffOrg, err := staffOrganizationFromCLI(c)
	if err != nil {
		return nil, err
	}
	if err := verifyStaffOrganization(ctx, logger, db, staffOrg); err != nil {
		return nil, err
	}
	serverURL, err := url.Parse(c.String("server-url"))
	if err != nil {
		return nil, fmt.Errorf("parse server URL: %w", err)
	}
	if err := validateServerURL(serverURL, c.String("environment")); err != nil {
		return nil, err
	}

	callerAssertions, err := mcpauthz.New(c.String("authz-private-key"), c.String("authz-public-keys"), c.String("authz-issuer-url"), c.String("environment") == "local")
	if err != nil {
		return nil, fmt.Errorf("configure caller assertions: %w", err)
	}

	enc, err := encryption.New(c.String("encryption-key"))
	if err != nil {
		return nil, fmt.Errorf("create private ingress encryption client: %w", err)
	}
	env := environments.NewEnvironmentEntries(logger, db, enc, metadatarepo.New(db))
	r.TokenReviewer, err = newPrivateIngressTokenReviewer(ctx, logger, c.String("environment"), c.String("netingress-local-token-key-file"))
	if err != nil {
		return nil, err
	}
	r.Temporal, stop, err = newTemporalClient(logger, meterProvider, temporalClientOptions{
		address: c.String("temporal-address"), namespace: c.String("temporal-namespace"), taskQueue: c.String("temporal-task-queue"),
		certPEMBlock: []byte(c.String("temporal-client-cert")), keyPEMBlock: []byte(c.String("temporal-client-key")),
	})
	if err != nil {
		return nil, err
	}
	if r.Temporal != nil {
		r.cleanup = append(r.cleanup, stop)
	}
	auditLogger := newAuditLogger()

	gcpIdentity := newGCPIdentity(ctx, logger, c)
	orgEncryption, err := newOrgEncryption(ctx, logger, c, db, gcpIdentity, auditLogger, meterProvider)
	if err != nil {
		return nil, err
	}
	orEndpoints := openrouter.EndpointsFor(PullPartition(ctx))
	var openRouter openrouter.Provisioner
	if c.String("environment") == "local" {
		openRouter = openrouter.NewDevelopment(c.String("openrouter-dev-key"))
	} else {
		openRouterFederation, err := newOpenRouterFederation(c, logger, guardianPolicy, orEndpoints)
		if err != nil {
			return nil, err
		}

		openRouter = openrouter.New(logger, tracerProvider, guardianPolicy, db, c.String("environment"), PullPartition(ctx), productFeatures, billingTracker, staffOrg, openRouterFederation)
	}
	tigrisStore, stop, err := newTigrisStore(ctx, c, logger)
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, stop)
	functionsOrchestrator, stop, err := newFunctionOrchestrator(c, logger, tracerProvider, guardianPolicy, db, assetStorage, tigrisStore, orgEncryption.RunnerKeys(logger, enc))
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, stop)
	roleClient, err := newAccessRoleProvider(ctx, logger, guardianPolicy, c)
	if err != nil {
		return nil, err
	}
	authzEngine := authz.NewEngine(logger, db, authz.ChallengeLoggingEnabled(newFeatureChecker(logger, productFeatures, productfeatures.FeatureAuthzChallengeLogging)), roleClient, authz.EngineOpts{
		AdmitPrincipalCredential: runtimepolicy.AdmitPrincipalCredential, AdmitPrincipalCredentialWithDBTX: runtimepolicy.AdmitPrincipalCredentialWithDBTX,
		AdmitWorkloadSession:     runtimepolicy.AdmitWorkloadSession,
		AdmitWorkloadSessionInTx: runtimepolicy.AdmitWorkloadSessionInTx,
		DevMode:                  c.String("environment") == "local",
		LoadUserPolicy:           nil,
	})
	_, broker, stop, err := newPubSubClient(ctx, c, logger)
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, stop)
	publishers, stop, err := newPublishers(ctx, broker)
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, stop)
	r.MeterReadings = publishers.MeterReadings
	enforcementDispatcher, enforcementShutdown := newRiskEnforcementDispatcher(
		ctx,
		logger,
		tracerProvider,
		meterProvider,
		redisClient,
		broker,
		featureFlags,
	)
	if enforcementShutdown != nil {
		r.cleanup = append(r.cleanup, enforcementShutdown)
	}
	logsEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureLogs)
	toolIOLogsEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureToolIOLogs)
	telemLogger, stop := newTelemetryLogger(ctx, logger, tracerProvider, meterProvider, db, cacheImpl, chDB, logsEnabled,
		toolIOLogsEnabled, tm.NewLogPublisher(logger, tracerProvider, meterProvider, publishers.TelemetryLogs))
	r.cleanup = append(r.cleanup, stop)
	telemSvc := tm.NewService(logger, tracerProvider, db, chDB, chDB, sessionManager, chatSessions, logsEnabled, newFeatureChecker(logger, productFeatures, productfeatures.FeatureSessionCapture), posthogClient, authzEngine, featureFlags)
	chatWriter, stop := chat.NewChatMessageWriter(logger, db, assetStorage)
	r.cleanup = append(r.cleanup, stop)
	turnStream := chat.NewTurnStream(redisClient)
	chatWriter = chatWriter.WithTurnStream(turnStream)
	transcripts, stopTranscripts, err := configureTranscripts(ctx, c, db, chatWriter, orgEncryption, featureFlags, logger, tracerProvider, meterProvider)
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, stopTranscripts)
	efficacySignaler := background.NewThrottledSignaler(&background.TemporalSkillEfficacySignaler{TemporalEnv: r.Temporal, Logger: logger}, background.SkillEfficacySignalCooldown, logger)
	analysisSignaler := background.NewThrottledSignaler(&background.TemporalChatAnalysisSignaler{TemporalEnv: r.Temporal, Logger: logger}, background.ChatAnalysisSignalCooldown, logger)
	r.cleanup = append(r.cleanup, efficacySignaler.Shutdown, analysisSignaler.Shutdown)
	chatWriter.AddObserver(efficacy.NewObserver(logger, efficacySignaler))
	chatWriter.AddObserver(analysis.NewObserver(logger, analysisSignaler))
	completions := openrouter.NewUnifiedClient(logger, guardianPolicy, orEndpoints, openRouter, chat.NewChatMessageCaptureStrategy(logger, meterProvider, db, chatWriter), chat.NewDefaultUsageTrackingStrategy(db, logger, billingTracker), &background.TemporalChatTitleGenerator{TemporalEnv: r.Temporal}, telemLogger)
	shadowMCPClient := shadowmcp.NewClient(logger, db, cacheImpl, serverURL).WithFeatureFlags(featureFlags)
	mcpRiskEvaluator, mcpRiskScanner, err := newMCPRiskEvaluator(
		c, logger, tracerProvider, meterProvider, db, enc, redisClient, featureFlags, enforcementDispatcher, completions, guardianPolicy, openRouter, orEndpoints, publishers, shadowMCPClient, toolIOLogsEnabled,
		// The approval routes are not served behind private ingress, so
		// require_approval policies deny here with a clear message instead of
		// pointing agents at a server they may not reach.
		nil,
		transcripts,
	)
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, mcpRiskScanner.Shutdown, mcpRiskEvaluator.Drain)
	memoryService := memory.NewMemoryService(logger, tracerProvider, meterProvider, db, completions, auditLogger)
	ragService := rag.NewToolsetVectorStore(logger, tracerProvider, db, completions)
	slackClient := slackclient.NewSlackClient(guardianPolicy)
	authenticationHost, err := mcp.NewAuthenticationHost(c.String("authentication-host-url"), serverURL, c.String("environment"))
	if err != nil {
		return nil, fmt.Errorf("invalid authentication host url: %w", err)
	}
	platformHosts, err := parsePlatformHosts(c, authenticationHost)
	if err != nil {
		return nil, err
	}
	assistantIdentities := newAssistantIdentities(c, auditLogger)
	callbackOrigins, err := callbackOriginsFromCLI(c, serverURL, c.String("environment"), platformHosts)
	if err != nil {
		return nil, err
	}
	orgHosts, err := orgHostResolverFromCLI(c, serverURL, siteURL, c.String("environment"), platformHosts)
	if err != nil {
		return nil, err
	}
	identityResolver.SetNewOrganizationDefaultHost(orgHosts.NewOrganizationDefaultHost())
	identityResolver.SetOrganizationCreationRecorder(orgprovision.NewCreationRecorder(meterProvider))
	triggerApp := newTriggersApp(logger, db, enc, r.Temporal, telemLogger, auditLogger, serverURL, siteURL, platformHosts, slackClient, cacheImpl, assistantIdentities, ratelimit.NewRedisStore(redisClient), meterProvider)
	principalCredentials := principalcredential.New(callerAssertions, db)
	assistantTokenManager := assistanttokens.New(c.String(usersessions.JWTSigningKeyFlag), db, authzEngine, principalCredentials, cacheImpl)
	assistantRuntime, err := newAssistantRuntime(ctx, logger, tracerProvider, c, guardianPolicy, db, serverURL)
	if err != nil {
		return nil, err
	}
	contextWindowResolver := openrouter.NewContextWindowResolver(logger, guardianPolicy, cacheImpl, orEndpoints)
	assistantsCore := assistants.NewServiceCore(logger, tracerProvider, meterProvider, db, guardianPolicy, enc, assistantRuntime, slackClient, assistantTokenManager, serverURL, telemLogger, contextWindowResolver, auditLogger, assistantIdentities, authzEngine)
	assistantsCore.SetWakeCanceller(triggerApp)
	assistantsCore.SetDashboardIngestor(triggerApp)
	assistantsCore.SetChatMessageWriter(chatWriter)
	assistantsCore.SetTurnStream(turnStream)
	if err := installKitLocalRuntimeFromCLI(logger, c, assistantsCore, db, auditLogger, redisClient, serverURL, orgHosts); err != nil {
		return nil, err
	}
	assistantsCore.SetAssetStorage(assetStorage)
	assistantsCore.SetAssetSigningKey(c.String(usersessions.JWTSigningKeyFlag))
	assistantsCore.SetSlackImageInlining(env, slackapi.NewClient("", guardianPolicy.PooledClient()))
	assistantsCore.SetFeatureProvider(featureFlags)
	assistantsCore.SetSiteURL(siteURL)
	assistantsCore.SetOutboundCallbackOrigin(callbackOrigins.Outbound)
	speakeasyIssuerOrigins := []string{authenticationHost.BaseURL()}
	for _, baseURL := range platformHosts {
		speakeasyIssuerOrigins = append(speakeasyIssuerOrigins, baseURL)
	}
	assistantsCore.SetSpeakeasyIssuerOrigins(speakeasyIssuerOrigins)
	triggerApp.RegisterDispatcher(assistants.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, assistantsCore, &background.AssistantWorkflowSignaler{TemporalEnv: r.Temporal}, ratelimit.NewRedisStore(redisClient)))
	platformExtras := append([]platformtools.ExternalTool{}, platformruntime.MemoryExternalTools(memoryService)...)
	platformExtras = append(platformExtras, platformruntime.AssistantSkillTools(logger, db, platformskills.WithEfficacySignaler(efficacySignaler))...)
	kmsSigningClients, err := newKMSSigningClients(ctx, logger, c)
	if err != nil {
		return nil, fmt.Errorf("build kms signing client factory: %w", err)
	}
	clientAssertionSigner := remotesessions.NewKMSClientAssertionSigner(logger, db, gcpIdentity, kmsSigningClients)
	clientAssertionSigner.PinManagedSigner(c.String(identityProviderSigningServiceAccount))
	assistantsCore.SetTranscripts(transcripts)
	issuerGate := newInternalSessionIssuerGate(c, db, featureFlags, false)
	issuerSigner := internalsessionissuers.NewSigner(logger, tracerProvider, meterProvider, db, issuerGate, gcpIdentity, kmsSigningClients, internalIssuerSignerConfig(c, callbackOrigins.Outbound))
	issuerGate.SetSigningAuthority(issuerSigner.CheckAuthority)
	issuerGate.SetEnableAuthority(issuerSigner.CheckEnableAuthority)
	tunnelHTTPClient, err := newTunnelHTTPClient(c, guardianPolicy, redisClient)
	if err != nil {
		return nil, fmt.Errorf("build tunnel http client: %w", err)
	}
	protectedResources := protectedresource.NewProber(db, guardianPolicy)
	connectionRecorder := mcpconnectionattempts.NewRecorder(logger, meterProvider, chDB, logsEnabled, connectionDeviceKeys(ctx, logger, c.String("risk-fingerprint-pepper-keyring")), newConnectionLogExport(publishers.OTELLogs))
	r.cleanup = append(r.cleanup, func(ctx context.Context) error {
		drainCtx, cancel := context.WithTimeout(ctx, connectionRecorderDrainTimeout)
		defer cancel()
		return connectionRecorder.ShutdownAndWait(drainCtx)
	})
	remoteSessionDeps, err := newMCPRemoteSessionDependencies(logger, tracerProvider, meterProvider, db, enc, guardianPolicy, tunnelHTTPClient, redisClient, serverURL, callbackOrigins, auditLogger, clientAssertionSigner, protectedResources, featureFlags, connectionRecorder, orgEncryption)
	if err != nil {
		return nil, err
	}
	r.cleanup = append(r.cleanup, func(context.Context) error { remoteSessionDeps.Refresher.Shutdown(); return nil })
	challengeManager := remoteSessionDeps.Challenges
	tunnelCollector, stopTunnelMetrics := newTunnelMetrics(ctx, logger, broker)
	r.cleanup = append(r.cleanup, stopTunnelMetrics)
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
		PlatformToolsets: map[string]platformtools.Toolset{}, Identity: identityResolver, Challenges: challengeManager, CallbackOrigins: callbackOrigins, PlatformHosts: platformHosts,
		ProtectedResources: protectedResources,
	})
	if err != nil {
		return nil, err
	}
	assistantsCore.SetProjectGatewayEvaluator(mcpService)
	// The private ingress serves no authentication host routes, but must know
	// the host to derive the shared authorization servers issuers pin there.
	mcp.RecordAuthenticationHost(authenticationHost, mcpService)
	r.cleanup = append(r.cleanup, func(ctx context.Context) error {
		drainCtx, cancel := context.WithTimeout(ctx, probeDrainTimeout)
		defer cancel()
		return mcpService.Shutdown(drainCtx)
	})
	mcpService.StartRemoteSessionRecheck(ctx)
	admission := networkingress.NewExpansionAdmission(productFeatures, false, c.Bool("network-ingress-enabled"))
	metadata := mcpmetadata.NewService(logger, tracerProvider, meterProvider, db, sessionManager, serverURL, siteURL, cacheImpl, authzEngine, auditLogger, admission.CheckExpansion)
	r.Runtime, err = buildMCPServerRuntime(mcpServerRuntimeDependencies{AICatalog: aiCatalog, MCP: mcpService, Metadata: metadata})
	if err != nil {
		return nil, err
	}
	return r, nil
}

// newPrivateIngressTokenReviewer returns the attestation token reviewer. A
// local token key selects the HMAC reviewer, which is accepted only in the
// local environment; otherwise tokens are reviewed by the cluster.
func newPrivateIngressTokenReviewer(ctx context.Context, logger *slog.Logger, environment, localKeyFile string) (netingress.TokenReviewer, error) {
	if localKeyFile != "" {
		if environment != "local" {
			return nil, errors.New("local attestation tokens are only accepted in the local environment")
		}
		key, err := netingress.ReadLocalTokenKey(localKeyFile)
		if err != nil {
			return nil, fmt.Errorf("load local attestation key: %w", err)
		}
		reviewer, err := netingress.NewLocalTokenReviewer(key)
		if err != nil {
			return nil, fmt.Errorf("create local attestation reviewer: %w", err)
		}
		return reviewer, nil
	}

	clients, err := k8s.InitializeK8sClient(ctx, logger, environment, "", "", "")
	if err != nil {
		return nil, fmt.Errorf("create private ingress Kubernetes client: %w", err)
	}
	if clients.Clientset == nil {
		return nil, errors.New("private network ingress listener requires an in-cluster Kubernetes client, or a local token key in local development")
	}
	return clients.Clientset.AuthenticationV1().TokenReviews(), nil
}
