package background

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"time"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/temporal"

	intentpolicyv1 "github.com/speakeasy-api/gram/infra/gen/gram/intentpolicy/v1"
	meteringv1 "github.com/speakeasy-api/gram/infra/gen/gram/metering/v1"
	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	riskv1 "github.com/speakeasy-api/gram/infra/gen/gram/risk/v1"
	telemetryv1 "github.com/speakeasy-api/gram/infra/gen/gram/telemetry/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/infra/pkg/topics"
	"github.com/speakeasy-api/gram/server/internal/aiintegrations"
	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	resolution_activities "github.com/speakeasy-api/gram/server/internal/background/activities/chat_resolutions"
	"github.com/speakeasy-api/gram/server/internal/background/activities/publish_outbox"
	risk_analysis "github.com/speakeasy-api/gram/server/internal/background/activities/risk_analysis"
	"github.com/speakeasy-api/gram/server/internal/background/activities/risk_exclusion"
	risk_policy "github.com/speakeasy-api/gram/server/internal/background/activities/risk_policy"
	spend_rules "github.com/speakeasy-api/gram/server/internal/background/activities/spend_rules"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/billingnotifications"
	"github.com/speakeasy-api/gram/server/internal/businessmemory"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/channels/messagebodies"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/analysis"
	"github.com/speakeasy-api/gram/server/internal/chat/summaryjudge"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/devicecredentials"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/functions/runnerkeys"
	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/killswitches"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	mcpapprovaladvisories "github.com/speakeasy-api/gram/server/internal/mcpapproval/advisories"
	mcpapprovalcatalog "github.com/speakeasy-api/gram/server/internal/mcpapproval/catalog"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/domainmeta"
	mcpapprovalevidence "github.com/speakeasy-api/gram/server/internal/mcpapproval/evidence"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/packagemeta"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/remoteprobe"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/repometa"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/researchagent"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/dailyoutcomes"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/oktaapplications"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	platformresearch "github.com/speakeasy-api/gram/server/internal/platformtools/research"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/celenv"
	riskchrepo "github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/scanners/promptinjection"
	"github.com/speakeasy-api/gram/server/internal/signins"
	"github.com/speakeasy-api/gram/server/internal/skills/efficacy"
	"github.com/speakeasy-api/gram/server/internal/skills/suggest"
	spendrulesch "github.com/speakeasy-api/gram/server/internal/spendrules/chrepo"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/okta"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	slack_client "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
)

type Publishers struct {
	PresidioAnalysis        gcp.Publisher[*riskv1.PresidioAnalysis]
	GitleaksAnalysis        gcp.Publisher[*riskv1.GitleaksAnalysis]
	PromptInjectionAnalysis gcp.Publisher[*riskv1.PromptInjectionAnalysis]
	PromptPolicyAnalysis    gcp.Publisher[*riskv1.PromptPolicyAnalysis]
	CustomRulesAnalysis     gcp.Publisher[*riskv1.CustomRulesAnalysis]
	LLMAnalysis             gcp.Publisher[*riskv1.LLMAnalysis]
	ToolCallAnalysis        gcp.Publisher[*riskv1.ToolCallAnalysis]
	AccountIdentityAnalysis gcp.Publisher[*riskv1.AccountIdentityAnalysis]
	RiskFindings            gcp.Publisher[*riskv1.Finding]
	MeterReadings           gcp.Publisher[*meteringv1.MeterReading]
	TelemetryLogs           gcp.Publisher[*telemetryv1.LogRecord]
	OTELLogs                gcp.Publisher[*otelv1.InboundLogRecord]
	OTELMetrics             gcp.Publisher[*otelv1.InboundMetric]
	OTELSpans               gcp.Publisher[*otelv1.InboundSpan]
	IntentPolicyAssessments gcp.Publisher[*intentpolicyv1.Assessment]
	Outbox                  topics.Publisher
}

type expiredTrialDemoter interface {
	List(context.Context) ([]string, error)
	Demote(context.Context, activities.DemoteExpiredTrialArgs) error
}

type Activities struct {
	trialFixtureHandler              activities.TrialFixtureHandler
	db                               *pgxpool.Pool
	auditLogger                      *audit.Logger
	features                         feature.Provider
	staffOrg                         staff.Organization
	billingRepo                      billing.Repository
	logger                           *slog.Logger
	temporalEnv                      *tenv.Environment
	collectOpenRouterCreditsMetrics  *activities.CollectOpenRouterCreditsMetrics
	collectOpenRouterDailySpend      *activities.CollectOpenRouterDailySpend
	compareOpenRouterUsageLedger     *activities.CompareOpenRouterUsageLedger
	settleStripeInvoiceAllocations   *activities.SettleStripeInvoiceAllocations
	collectPlatformUsageMetrics      *activities.CollectPlatformUsageMetrics
	getAIIntegrationsCandidates      *activities.GetAIIntegrationsCandidates
	pollAIData                       *activities.PollAIData
	getDeviceIntegrationCandidates   *activities.GetDeviceIntegrationSyncCandidates
	runDeviceIntegrationSync         *activities.RunDeviceIntegrationSync
	getOktaApplicationSyncCandidates *activities.GetOktaApplicationSyncCandidates
	runOktaApplicationSync           *activities.RunOktaApplicationSync
	customDomainIngress              *activities.CustomDomainIngress
	customDomainHealth               *activities.CustomDomainHealth
	fireOpenRouterCreditsMetrics     *activities.FireOpenRouterCreditsMetrics
	sendOpenRouterCreditsAlerts      *activities.MaybeSendOpenRouterCreditsAlerts
	firePlatformUsageMetrics         *activities.FirePlatformUsageMetrics
	syncIdentityMap                  *activities.SyncIdentityMap
	syncTenantDimensions             *activities.SyncTenantDimensions
	promoteStagedTelemetry           *activities.PromoteStagedTelemetry
	listStagedTelemetryProjects      *activities.ListStagedTelemetryProjects
	mcpConnectionOutcomesDaily       *activities.MCPConnectionOutcomesDaily
	mcpConnectionProblemAlerts       *activities.MCPConnectionProblemAlerts
	generateChatTitle                *activities.GenerateChatTitle
	memoryDigests                    *activities.MemoryDigests
	processDeployment                *activities.ProcessDeployment
	provisionFunctionsAccess         *activities.ProvisionFunctionsAccess
	deployFunctionRunners            *activities.DeployFunctionRunners
	reapFlyApps                      *activities.ReapFlyApps
	weeklyUsageSummary               *activities.WeeklyUsageSummary
	directoryReviewEmails            *activities.DirectoryReviewEmails
	leakedAPIKeyEmails               *activities.LeakedAPIKeyEmails
	refreshOpenRouterKey             *activities.RefreshOpenRouterKey
	setOpenRouterSpendCap            *activities.SetOpenRouterSpendCap
	reconcilePaygOpenRouterChatKey   *activities.ReconcilePaygOpenRouterChatKey
	reconcileTrialConversionKeys     *activities.ReconcileEnterpriseTrialConversionKeys
	transitionDeployment             *activities.TransitionDeployment
	validateDeployment               *activities.ValidateDeployment
	verifyCustomDomain               *activities.VerifyCustomDomain
	generateToolsetEmbeddings        *activities.GenerateToolsetEmbeddings
	listToolsetsForIndexing          *activities.ListToolsetsForIndexing
	dispatchTrigger                  *activities.DispatchTrigger
	processScheduledTrigger          *activities.ProcessScheduledTrigger
	finalizeWake                     *activities.FinalizeWake
	segmentChat                      *resolution_activities.SegmentChat
	deleteChatResolutions            *resolution_activities.DeleteChatResolutions
	analyzeSegment                   *resolution_activities.AnalyzeSegment
	getUserFeedbackForChat           *resolution_activities.GetUserFeedbackForChat
	fetchUnanalyzedMessages          *risk_analysis.FetchUnanalyzed
	analyzeBatch                     *risk_analysis.AnalyzeBatch
	markMessagesAnalyzed             *risk_analysis.MarkMessagesAnalyzed
	reconcileExclusion               *risk_exclusion.Reconcile
	skillObservationReconciler       *activities.SkillObservationReconciler
	cleanRiskPolicyResults           *risk_policy.Cleanup
	admitAssistantThreads            *activities.AdmitAssistantThreads
	processAssistantThread           *activities.ProcessAssistantThread
	expireAssistantThreadRuntime     *activities.ExpireAssistantThreadRuntime
	reapStuckAssistantRuntimes       *activities.ReapStuckAssistantRuntimes
	reapInactiveAssistantRuntimes    *activities.ReapInactiveAssistantRuntimes
	reapStoppedAssistantRuntimes     *activities.ReapStoppedAssistantRuntimes
	recycleAssistantRuntimeImages    *activities.RecycleAssistantRuntimeImages
	applyStartupSeed                 *activities.ApplyStartupSeed
	reapSoftDeletedAssistantMems     *activities.ReapSoftDeletedAssistantMemories
	signalAssistantCoordinator       *activities.SignalAssistantCoordinator
	signalAssistantThread            *activities.SignalAssistantThread
	processWorkOSOrganizationEvents  *activities.ProcessWorkOSOrganizationEvents
	processWorkOSGlobalRoleEvents    *activities.ProcessWorkOSGlobalRoleEvents
	processWorkOSUserEvents          *activities.ProcessWorkOSUserEvents
	cancelAssistantsSubscription     *activities.CancelAssistantsSubscription
	killswitchMaintenance            *killswitches.MaintenanceService
	publishOutbox                    *publish_outbox.Relay
	pluginPublisher                  *activities.PluginPublisher
	sessionQuarantineReassert        *activities.SessionQuarantineReassert
	listSpendRuleOrgs                *spend_rules.ListOrgs
	evaluateOrgSpendRules            *spend_rules.EvaluateOrg
	skillEfficacyScorer              *activities.SkillEfficacyScorer
	skillSuggestionAnalyzer          *activities.SkillSuggestionAnalyzer
	chatAnalysisScorer               *activities.ChatAnalysisScorer
	remoteSessionRefresh             *activities.RemoteSessionRefresh
	demoteExpiredTrials              expiredTrialDemoter
	trialEmails                      *trialemails.Service
	mcpResearch                      *activities.McpResearch
	memoryEvalRunner                 MemoryEvalRunner
	channelsMessageBodies            *messagebodies.Bodies
	mcpApprovalRecheck               *activities.McpApprovalRecheck
	billingNotifications             *billingnotifications.Service
}

func NewActivities(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	guardianPolicy *guardian.Policy,
	tunnelHTTPClient *tunnelrouting.HTTPClient,
	db *pgxpool.Pool,
	encryption *encryption.Client,
	clientSecrets *clientsecrets.Secrets,
	upstreamTokens *upstreamtokens.Tokens,
	aiProviderKeys *aiproviderkeys.Keys,
	runnerKeys *runnerkeys.Keys,
	deviceCredentials *devicecredentials.Credentials,
	features feature.Provider,
	assetStorage assets.BlobStore,
	slackClient *slack_client.SlackClient,
	openrouterProvisioner openrouter.Provisioner,
	openrouterSpendClient openrouter.SpendClient,
	chatClient *chat.Client,
	k8sClient *k8s.KubernetesClients,
	expectedTargetCNAME string,
	expectedARecords []netip.Addr,
	customDomainTargetSuffix string,
	siteURL *url.URL,
	orgHosts *orghost.Resolver,
	organizationIssuerHosts authserver.Hosts,
	billingTracker billing.Tracker,
	billingRepo billing.Repository,
	stripeClient stripeclient.Client,
	posthogClient *posthog.Posthog,
	functionsDeployer functions.Deployer,
	functionsVersion functions.RunnerVersion,
	ragService *rag.ToolsetVectorStore,
	mcpCatalog *catalogreader.Service,
	temporalEnv *tenv.Environment,
	telemetryLogger *telemetry.Logger,
	chConn clickhouse.Conn,
	meterReadConn clickhouse.Conn,
	telemetryRepo *telemetryrepo.Queries,
	triggerApp *bgtriggers.App,
	cacheAdapter cache.Cache,
	emailService *email.Service,
	assistantsCore *assistants.ServiceCore,
	piScanner *promptinjection.Scanner,
	auditLogger *audit.Logger,
	workosClient activities.WorkOSClient,
	productFeatures *productfeatures.Client,
	pluginPublisher activities.PluginPublishClient,
	chatWriter *chat.ChatMessageWriter,
	publishers *Publishers,
	celEng *celenv.Engine,
	judgeRateLimiter *ratelimit.Limiter,
	trialEmailsService *trialemails.Service,
	trialFixtureHandler activities.TrialFixtureHandler,
	githubEvidenceToken string,
	riskFingerprinter risk.Fingerprinter,
	disableRiskRetroReconcile bool,
	llmAnalyzerEnabled bool,
	idTokenVerifier remotesessions.IDTokenVerifier,
	issuerMetadataRefresher *remotesessions.IssuerMetadataRefresher,
	remoteSessionEnricher *remotesessions.SessionEnricher,
	remoteSessionAssertionSigner remotesessions.TokenEndpointAssertionSigner,
	connections *mcpconnectionattempts.Recorder,
	startupSeeds []activities.StartupSeed,
	signInEpochs signins.EpochRaiser,
	serverURL *url.URL,
	staffOrg staff.Organization,
	transcripts *transcriptstore.Transcripts,
	remoteSessionRefreshPolicy remotesessions.BackgroundRefreshPolicySource,
) *Activities {
	spendRulesCH := spendrulesch.New(chConn)
	riskFindingsCH := riskchrepo.New(chConn)

	riskRecorder := metering.NewRiskRecorder(publishers.MeterReadings)

	analyzeBatch, err := risk_analysis.NewAnalyzeBatch(
		logger,
		tracerProvider,
		meterProvider,
		db,
		assetStorage,
		features,
		publishers.PresidioAnalysis,
		publishers.GitleaksAnalysis,
		publishers.PromptInjectionAnalysis,
		publishers.PromptPolicyAnalysis,
		publishers.CustomRulesAnalysis,
		publishers.LLMAnalysis,
		publishers.ToolCallAnalysis,
		publishers.AccountIdentityAnalysis,
		celEng,
		llmAnalyzerEnabled,
	)
	if err != nil {
		panic(fmt.Errorf("new analyze batch: %w", err))
	}
	analyzeBatch.WithTranscripts(transcripts)

	telemetryLogPublisher := telemetry.NewLogPublisher(logger, tracerProvider, meterProvider, publishers.TelemetryLogs)

	// Directory changes tighten identity-map staleness via an immediate sync
	// trigger; workers without a Temporal env fall back to the schedule alone.
	var identityMapRefresh activities.IdentityMapRefreshSignaler
	if temporalEnv != nil {
		identityMapRefresh = NewIdentityMapRefreshSignaler(temporalEnv, logger)
	}

	// The chat analysis judge roster. Adding a new session analysis is
	// registering its judge here; enabling it per organization is a
	// chat_analysis_settings row.
	chatAnalysisJudges, err := analysis.NewJudges(
		analysis.NewWorkUnitsJudge(logger, tracerProvider, chatClient, judgeRateLimiter),
		businessmemory.NewJudge(logger, tracerProvider, db, chatClient, judgeRateLimiter),
		summaryjudge.NewJudge(logger, db, chatClient, judgeRateLimiter).WithTranscripts(transcripts),
	)
	if err != nil {
		panic(fmt.Errorf("new chat analysis judges: %w", err))
	}

	// Workers wired without the process's client secret seam (test workers)
	// open client secrets as a process without organization encryption.
	if clientSecrets == nil {
		clientSecrets = clientsecrets.WithoutOrganizationEncryption(logger, db, encryption)
	}
	if upstreamTokens == nil {
		upstreamTokens = upstreamtokens.WithoutOrganizationEncryption(logger, db, encryption)
	}
	if runnerKeys == nil {
		runnerKeys = runnerkeys.WithoutOrganizationEncryption(logger, db, encryption)
	}
	if deviceCredentials == nil {
		deviceCredentials = devicecredentials.WithoutOrganizationEncryption(logger, db, encryption)
	}

	// The scheduled refresh shares the remotesessions single-flight primitive,
	// which needs the Redis lock cache; workers wired without one (e.g.
	// deployment-processing test workers) get a nil activity and the wrapper
	// fails loudly if the sweep is ever scheduled there.
	var remoteSessionRefresh *activities.RemoteSessionRefresh
	if cacheAdapter != nil {
		remoteSessionRefresh = activities.NewRemoteSessionRefresh(
			logger,
			db,
			remotesessions.NewRefreshService(logger, meterProvider, db, encryption, guardianPolicy, tunnelHTTPClient, cacheAdapter,
				remotesessions.WithRefreshIDTokenVerifier(idTokenVerifier),
				remotesessions.WithRefreshIssuerMetadataRefresher(issuerMetadataRefresher),
				remotesessions.WithRefreshSessionEnricher(remoteSessionEnricher),
				remotesessions.WithRefreshTokenEndpointAssertionSigner(remoteSessionAssertionSigner),
				remotesessions.WithRefreshConnectionRecorder(connections),
				remotesessions.WithRefreshFeatureFlags(features),
				remotesessions.WithRefreshClientSecrets(clientSecrets),
				remotesessions.WithRefreshUpstreamTokens(upstreamTokens),
			),
			remoteSessionRefreshPolicy,
		)
	}

	// The research agent needs completions and guardian egress; workers wired
	// without either (test workers) get a nil activity and the wrapper fails
	// loudly if a research run is ever scheduled there.
	var mcpResearch *activities.McpResearch
	if db != nil && chatClient != nil && guardianPolicy != nil && piScanner != nil && features != nil {
		// One menu instance shared by search (writer), fetch (enforcer), and
		// the runner (briefing seeder): the run's fetchable URLs are exactly
		// what these three observed.
		researchMenu := platformresearch.NewURLMenu()
		mcpResearch = activities.NewMcpResearch(logger, db, researchagent.New(
			chatClient,
			// Every page the agent fetches goes through the same judge the
			// risk pipeline uses: a page that tries to steer the reviewer is
			// a finding about the server, not just a hazard to the run.
			researchagent.NewScannerJudge(logger, piScanner, riskRecorder),
			researchMenu,
			researchagent.ProductionToolset(
				platformresearch.NewWebSearchTool(platformresearch.NewSearchClient(chatClient), researchMenu),
				platformresearch.NewFetchPageTool(platformresearch.ConfigureFetchClient(guardianPolicy.Client()), researchMenu),
			)...,
		), features)
	}

	// The recheck sweep rebuilds the intake path's evidence assembler from the
	// worker's own clients; workers wired without the full ingredient set
	// (test workers) get a nil activity and no schedule.
	var mcpApprovalRecheck *activities.McpApprovalRecheck
	if db != nil && guardianPolicy != nil && mcpCatalog != nil && auditLogger != nil {
		recheckProber := remoteprobe.New(logger, guardianPolicy)
		mcpApprovalRecheck = activities.NewMcpApprovalRecheck(logger, db, mcpapprovalevidence.NewAssembler(
			packagemeta.NewClient(guardianPolicy.PooledClient()),
			repometa.NewClient(guardianPolicy.PooledClient(), repometa.WithToken(githubEvidenceToken)),
			mcpapprovaladvisories.NewClient(guardianPolicy.PooledClient()),
			domainmeta.NewClient(guardianPolicy.PooledClient()),
			telemetryRepo,
			recheckProber,
			recheckProber,
			mcpapprovalcatalog.New(logger, db, mcpCatalog),
		), auditLogger)
	}

	var skillSuggestionSignaler efficacy.SuggestionSignaler
	if temporalEnv != nil {
		skillSuggestionSignaler = &TemporalSkillSuggestionSignaler{TemporalEnv: temporalEnv, Logger: logger, StartDelay: 0}
	}

	var skillSuggestionAnalyzer *activities.SkillSuggestionAnalyzer
	if db != nil && chatClient != nil && skillSuggestionSignaler != nil && judgeRateLimiter != nil {
		engine, err := suggest.NewEngine(suggest.DefaultConfig(), logger, db, telemetryRepo, efficacy.NewTranscriptSource(db, transcripts), chatClient, judgeRateLimiter)
		if err != nil {
			panic(fmt.Errorf("new skill suggestion engine: %w", err))
		}
		skillSuggestionAnalyzer = activities.NewSkillSuggestionAnalyzer(db, engine, skillSuggestionSignaler)
	}

	conversionPolicyReconciler, _ := openrouterProvisioner.(activities.ConversionPolicyReconciler)

	processWorkOSOrganizationEvents := activities.NewProcessWorkOSOrganizationEvents(logger, db, workosClient, cacheAdapter, identityMapRefresh, organizationIssuerHosts)
	processWorkOSOrganizationEvents.SetNewOrganizationDefaultHost(orgHosts.NewOrganizationDefaultHost())
	processWorkOSOrganizationEvents.SetOrganizationCreationRecorder(orgprovision.NewCreationRecorder(meterProvider))
	processWorkOSOrganizationEvents.SetSignInEnforcement(features, meterProvider, signInEpochs)

	// Built here rather than threaded in: this constructor already holds every
	// dependency the emitter needs, and only the device sync reports growth
	// activity from the worker.
	growthEmitter := growthsignals.NewEmitter(logger, posthogClient, growthsignals.NewDatabaseEnricher(db), siteURL)

	// Without an assertion signer, private_key_jwt connections fail to
	// build their client and their applications sync is recorded as failed.
	var oktaClients okta.ClientFactory
	if guardianPolicy != nil {
		oktaClients = okta.NewClientFactory(logger, guardianPolicy, remoteSessionAssertionSigner)
	}
	oktaApplicationSyncer := oktaapplications.NewSyncer(logger, meterProvider, db, oktaClients, clientSecrets)

	var customDomainIngressOpts []activities.CustomDomainIngressOption
	if temporalEnv != nil {
		reconcileClient := &CustomDomainRegistrationClient{TemporalEnv: temporalEnv}
		customDomainIngressOpts = append(customDomainIngressOpts,
			activities.WithReconcileDispatcher(func(ctx context.Context, customDomainID uuid.UUID) error {
				_, err := reconcileClient.ExecuteCustomDomainReconcile(ctx, customDomainID)
				return err
			}),
			activities.WithSweepReconcileDispatcher(func(ctx context.Context, customDomainID uuid.UUID) error {
				_, err := reconcileClient.SignalCustomDomainReconcileWithin(ctx, customDomainID)
				return err
			}),
		)
	}

	return &Activities{
		db:                               db,
		auditLogger:                      auditLogger,
		features:                         features,
		staffOrg:                         staffOrg,
		billingRepo:                      billingRepo,
		logger:                           logger,
		temporalEnv:                      temporalEnv,
		collectOpenRouterCreditsMetrics:  activities.NewCollectOpenRouterCreditsMetrics(logger, db, openrouterProvisioner),
		collectOpenRouterDailySpend:      activities.NewCollectOpenRouterDailySpend(logger, db),
		compareOpenRouterUsageLedger:     activities.NewCompareOpenRouterUsageLedger(logger, db, openrouterSpendClient),
		settleStripeInvoiceAllocations:   activities.NewSettleStripeInvoiceAllocations(logger, db, stripeClient),
		collectPlatformUsageMetrics:      activities.NewCollectPlatformUsageMetrics(logger, db),
		getAIIntegrationsCandidates:      activities.NewGetAIIntegrationsCandidates(logger, db, aiProviderKeys),
		pollAIData:                       activities.NewPollAIData(logger, db, aiProviderKeys, telemetryLogger, guardianPolicy, chatWriter, features, riskFingerprinter),
		getDeviceIntegrationCandidates:   activities.NewGetDeviceIntegrationSyncCandidates(logger, meterProvider, db, deviceCredentials, guardianPolicy, features, growthEmitter, serverURL),
		runDeviceIntegrationSync:         activities.NewRunDeviceIntegrationSync(logger, meterProvider, db, deviceCredentials, guardianPolicy, features, growthEmitter, serverURL),
		getOktaApplicationSyncCandidates: activities.NewGetOktaApplicationSyncCandidates(oktaApplicationSyncer),
		runOktaApplicationSync:           activities.NewRunOktaApplicationSync(oktaApplicationSyncer),
		customDomainIngress:              activities.NewCustomDomainIngress(logger, db, k8sClient, customDomainIngressOpts...),
		customDomainHealth:               activities.NewCustomDomainHealth(logger, db, k8sClient, expectedTargetCNAME, expectedARecords, customDomainTargetSuffix, emailService, orgHosts),
		fireOpenRouterCreditsMetrics:     activities.NewFireOpenRouterCreditsMetrics(logger, meterProvider),
		sendOpenRouterCreditsAlerts:      activities.NewMaybeSendOpenRouterCreditsAlerts(logger, db, cacheAdapter, emailService, meterProvider),
		firePlatformUsageMetrics:         activities.NewFirePlatformUsageMetrics(logger, billingTracker),
		syncIdentityMap:                  activities.NewSyncIdentityMap(logger, db, chConn, cacheAdapter),
		syncTenantDimensions:             activities.NewSyncTenantDimensions(logger, db, chConn, cacheAdapter),
		promoteStagedTelemetry:           activities.NewPromoteStagedTelemetry(logger, chConn, cacheAdapter, telemetryLogPublisher),
		listStagedTelemetryProjects:      activities.NewListStagedTelemetryProjects(logger, chConn),
		mcpConnectionOutcomesDaily:       activities.NewMCPConnectionOutcomesDaily(logger, meterProvider, db, chConn, staffOrg),
		mcpConnectionProblemAlerts:       activities.NewMCPConnectionProblemAlerts(logger, db, chConn, connectionLogsEnabled(productFeatures), features),
		generateChatTitle:                activities.NewGenerateChatTitle(logger, db, chatClient, transcripts),
		memoryDigests:                    activities.NewMemoryDigests(logger, db, chatClient),
		processDeployment:                activities.NewProcessDeployment(logger, tracerProvider, meterProvider, guardianPolicy, db, features, assetStorage, billingRepo),
		provisionFunctionsAccess:         activities.NewProvisionFunctionsAccess(logger, db, runnerKeys),
		deployFunctionRunners:            activities.NewDeployFunctionRunners(logger, db, functionsDeployer, functionsVersion, runnerKeys),
		reapFlyApps:                      activities.NewReapFlyApps(logger, meterProvider, db, functionsDeployer, 1),
		weeklyUsageSummary:               activities.NewWeeklyUsageSummary(logger, db, meterReadConn, emailService, orgHosts),
		directoryReviewEmails:            activities.NewDirectoryReviewEmails(logger, db, emailService, orgHosts),
		leakedAPIKeyEmails:               activities.NewLeakedAPIKeyEmails(logger, db, emailService, orgHosts),
		refreshOpenRouterKey:             activities.NewRefreshOpenRouterKey(logger, db, openrouterProvisioner),
		setOpenRouterSpendCap:            activities.NewSetOpenRouterSpendCap(logger, db, openrouterProvisioner, auditLogger, cacheAdapter),
		reconcilePaygOpenRouterChatKey:   activities.NewReconcilePaygOpenRouterChatKey(logger, db, openrouterProvisioner),
		reconcileTrialConversionKeys:     activities.NewReconcileEnterpriseTrialConversionKeys(logger, conversionPolicyReconciler),
		transitionDeployment:             activities.NewTransitionDeployment(logger, db),
		validateDeployment:               activities.NewValidateDeployment(logger, db, billingRepo),
		verifyCustomDomain:               activities.NewVerifyCustomDomain(logger, db, auditLogger),
		generateToolsetEmbeddings:        activities.NewGenerateToolsetEmbeddingsActivity(tracerProvider, db, ragService, logger),
		listToolsetsForIndexing:          activities.NewListToolsetsForIndexing(db),
		dispatchTrigger:                  activities.NewDispatchTrigger(triggerApp),
		processScheduledTrigger:          activities.NewProcessScheduledTrigger(triggerApp),
		finalizeWake:                     activities.NewFinalizeWake(triggerApp),
		segmentChat:                      resolution_activities.NewSegmentChat(logger, db, chatClient, transcripts),
		deleteChatResolutions:            resolution_activities.NewDeleteChatResolutions(db),
		analyzeSegment:                   resolution_activities.NewAnalyzeSegment(logger, db, chatClient, telemetryLogger, transcripts),
		getUserFeedbackForChat:           resolution_activities.NewGetUserFeedbackForChat(logger, db),
		fetchUnanalyzedMessages:          risk_analysis.NewFetchUnanalyzed(logger, tracerProvider, db),
		analyzeBatch:                     analyzeBatch,
		markMessagesAnalyzed:             risk_analysis.NewMarkMessagesAnalyzed(logger, tracerProvider, db),
		reconcileExclusion:               risk_exclusion.NewReconcile(logger, tracerProvider, meterProvider, db, riskFindingsCH, riskFingerprinter, assetStorage, disableRiskRetroReconcile).WithTranscripts(transcripts),
		skillObservationReconciler:       activities.NewSkillObservationReconciler(db, telemetryRepo),
		cleanRiskPolicyResults:           risk_policy.NewCleanup(logger, tracerProvider, db),
		admitAssistantThreads:            activities.NewAdmitAssistantThreads(assistantsCore),
		processAssistantThread:           activities.NewProcessAssistantThread(assistantsCore),
		expireAssistantThreadRuntime:     activities.NewExpireAssistantThreadRuntime(assistantsCore),
		reapStuckAssistantRuntimes:       activities.NewReapStuckAssistantRuntimes(assistantsCore),
		reapInactiveAssistantRuntimes:    activities.NewReapInactiveAssistantRuntimes(logger, assistantsCore),
		reapStoppedAssistantRuntimes:     activities.NewReapStoppedAssistantRuntimes(logger, assistantsCore),
		recycleAssistantRuntimeImages:    activities.NewRecycleAssistantRuntimeImages(logger, assistantsCore),
		applyStartupSeed:                 activities.NewApplyStartupSeed(startupSeeds),
		reapSoftDeletedAssistantMems:     activities.NewReapSoftDeletedAssistantMemories(logger, db),
		signalAssistantCoordinator:       activities.NewSignalAssistantCoordinator(&AssistantWorkflowSignaler{TemporalEnv: temporalEnv}),
		signalAssistantThread:            activities.NewSignalAssistantThread(&AssistantWorkflowSignaler{TemporalEnv: temporalEnv}),
		processWorkOSOrganizationEvents:  processWorkOSOrganizationEvents,
		processWorkOSGlobalRoleEvents:    activities.NewProcessWorkOSGlobalRoleEvents(logger, db, workosClient),
		processWorkOSUserEvents:          activities.NewProcessWorkOSUserEvents(logger, db, workosClient),
		cancelAssistantsSubscription:     activities.NewCancelAssistantsSubscription(logger, billingRepo),
		killswitchMaintenance:            killswitches.NewMaintenanceService(db, auditLogger),
		publishOutbox:                    publish_outbox.New(logger, tracerProvider, meterProvider, db, publishers.Outbox),
		pluginPublisher:                  activities.NewPluginPublisher(logger, db, pluginPublisher),
		sessionQuarantineReassert:        activities.NewSessionQuarantineReassert(logger, db, cacheAdapter),
		listSpendRuleOrgs:                spend_rules.NewListOrgs(logger, db),
		demoteExpiredTrials: activities.NewDemoteExpiredTrials(
			logger,
			db,
			openrouterProvisioner,
			auditLogger,
			&TemporalTrialEmailNotifier{TemporalEnv: temporalEnv},
			productFeatures,
			trialFixtureHandler,
		),
		evaluateOrgSpendRules: spend_rules.NewEvaluateOrg(logger, tracerProvider, db, spendRulesCH, cacheAdapter, features),
		// The judge draws on the same per-(org, model) bucket and the same
		// completion client as every other platform judge, so efficacy scoring
		// cannot outspend the org's key behind their backs.
		skillEfficacyScorer: activities.NewSkillEfficacyScorer(
			logger,
			meterProvider,
			db,
			productFeatures,
			efficacy.NewPublisher(logger, tracerProvider, db, telemetryRepo, efficacy.NewJudge(logger, tracerProvider, chatClient, judgeRateLimiter), skillSuggestionSignaler, riskRecorder).WithTranscripts(transcripts),
			&TemporalSkillEfficacySignaler{TemporalEnv: temporalEnv, Logger: logger},
		),
		skillSuggestionAnalyzer: skillSuggestionAnalyzer,
		remoteSessionRefresh:    remoteSessionRefresh,
		trialEmails:             trialEmailsService,
		trialFixtureHandler:     trialFixtureHandler,
		mcpResearch:             mcpResearch,
		memoryEvalRunner:        nil,
		channelsMessageBodies:   nil,
		mcpApprovalRecheck:      mcpApprovalRecheck,
		billingNotifications:    billingnotifications.NewService(logger, db, emailService, orgHosts),
		// The judges draw on the same per-(org, model) bucket and the same
		// completion client as every other platform judge, so chat analysis
		// cannot outspend the org's key behind their backs.
		chatAnalysisScorer: activities.NewChatAnalysisScorer(
			db,
			chatAnalysisJudges,
			analysis.NewPublisher(logger, tracerProvider, db, telemetryRepo, telemetryLogger, chatAnalysisJudges).WithTranscripts(transcripts),
			&TemporalChatAnalysisSignaler{TemporalEnv: temporalEnv, Logger: logger},
		),
	}
}

func (a *Activities) SendTrialLifecycleEmail(ctx context.Context, input TrialLifecycleEmailInput) error {
	if a.trialFixtureHandler != nil {
		handled, err := a.trialFixtureHandler(ctx, input.OrganizationID)
		if err != nil || handled {
			return err
		}
	}
	if a.trialEmails == nil {
		return fmt.Errorf("trial email service is not configured")
	}

	switch input.Kind {
	case TrialStartedEmailKind:
		if err := a.trialEmails.TrialStarted(ctx, input.OrganizationID); err != nil {
			return fmt.Errorf("trial started: %w", err)
		}
		return nil
	case AdminAddedEmailKind:
		if err := a.trialEmails.AdminAdded(ctx, input.OrganizationID, input.UserID); err != nil {
			return fmt.Errorf("admin added: %w", err)
		}
		return nil
	case TrialInactiveEmailKind:
		if err := a.trialEmails.TrialInactive(ctx, input.OrganizationID); err != nil {
			return fmt.Errorf("trial inactive: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("unsupported trial lifecycle email kind %q", input.Kind)
	}
}

func (a *Activities) ResolveTrialEndingReminder(ctx context.Context, organizationID string) (billingnotifications.TrialReminderState, error) {
	if a.trialFixtureHandler != nil {
		handled, err := a.trialFixtureHandler(ctx, organizationID)
		if err != nil || handled {
			return billingnotifications.TrialReminderState{}, err
		}
	}
	if a.billingNotifications == nil {
		return billingnotifications.TrialReminderState{}, fmt.Errorf("billing notification service is not configured")
	}
	state, err := a.billingNotifications.ResolveTrialReminder(ctx, organizationID)
	if err != nil {
		return billingnotifications.TrialReminderState{}, fmt.Errorf("resolve trial reminder: %w", err)
	}
	return state, nil
}

func (a *Activities) SendTrialEndingSoonEmail(ctx context.Context, input billingnotifications.SendTrialEndingSoonInput) (billingnotifications.SendTrialEndingSoonResult, error) {
	if a.trialFixtureHandler != nil {
		handled, err := a.trialFixtureHandler(ctx, input.OrganizationID)
		if err != nil || handled {
			return billingnotifications.SendTrialEndingSoonResult{}, err
		}
	}
	if a.billingNotifications == nil {
		return billingnotifications.SendTrialEndingSoonResult{}, fmt.Errorf("billing notification service is not configured")
	}
	result, err := a.billingNotifications.SendTrialEndingSoon(ctx, input)
	if err != nil {
		return billingnotifications.SendTrialEndingSoonResult{}, fmt.Errorf("send trial ending soon notification: %w", err)
	}
	return result, nil
}

func (a *Activities) SendAccessPausedEmail(ctx context.Context, input billingnotifications.SendAccessPausedInput) error {
	if a.billingNotifications == nil {
		return fmt.Errorf("billing notification service is not configured")
	}
	if err := a.billingNotifications.SendAccessPaused(ctx, input); err != nil {
		return fmt.Errorf("send access paused notification: %w", err)
	}
	return nil
}

func (a *Activities) SendPaygActivatedEmail(ctx context.Context, input billingnotifications.SendPaygActivatedInput) error {
	if a.billingNotifications == nil {
		return fmt.Errorf("billing notification service is not configured")
	}
	if err := a.billingNotifications.SendPaygActivated(ctx, input); err != nil {
		return fmt.Errorf("send PAYG activated notification: %w", err)
	}
	return nil
}

func (a *Activities) SweepSignInRevocations(ctx context.Context) (int, error) {
	return a.processWorkOSOrganizationEvents.SweepSignInRevocations(ctx) //nolint:wrapcheck // wrapped by the activity
}

func (a *Activities) ProcessWorkOSOrganizationEvents(ctx context.Context, params activities.ProcessWorkOSOrganizationEventsParams) (*activities.ProcessWorkOSOrganizationEventsResult, error) {
	return a.processWorkOSOrganizationEvents.Do(ctx, params)
}

func (a *Activities) ProcessWorkOSGlobalRoleEvents(ctx context.Context, params activities.ProcessWorkOSGlobalRoleEventsParams) (*activities.ProcessWorkOSGlobalRoleEventsResult, error) {
	return a.processWorkOSGlobalRoleEvents.Do(ctx, params)
}

func (a *Activities) ProcessWorkOSUserEvents(ctx context.Context, params activities.ProcessWorkOSUserEventsParams) (*activities.ProcessWorkOSUserEventsResult, error) {
	return a.processWorkOSUserEvents.Do(ctx, params)
}

func (a *Activities) TransitionDeployment(ctx context.Context, projectID uuid.UUID, deploymentID uuid.UUID, status string) (*activities.TransitionDeploymentResult, error) {
	return a.transitionDeployment.Do(ctx, projectID, deploymentID, status)
}

func (a *Activities) CompleteDeploymentWithExpectedActive(ctx context.Context, projectID uuid.UUID, deploymentID uuid.UUID, expectedActive uuid.UUID) (*activities.TransitionDeploymentResult, error) {
	result, err := a.transitionDeployment.CompleteWithExpectedActive(ctx, projectID, deploymentID, expectedActive)
	if err != nil {
		return nil, fmt.Errorf("complete deployment with active snapshot guard: %w", err)
	}
	return result, nil
}

func (a *Activities) ProcessDeployment(ctx context.Context, projectID uuid.UUID, deploymentID uuid.UUID) error {
	return a.processDeployment.Do(ctx, projectID, deploymentID)
}

func (a *Activities) RefreshOpenRouterKey(ctx context.Context, input activities.RefreshOpenRouterKeyArgs) error {
	return a.refreshOpenRouterKey.Do(ctx, input)
}

func (a *Activities) SetOpenRouterSpendCap(ctx context.Context, input activities.SetOpenRouterSpendCapArgs) (int, error) {
	return a.setOpenRouterSpendCap.Do(ctx, input)
}

func (a *Activities) ReconcilePaygOpenRouterChatKey(ctx context.Context, input activities.ReconcilePaygOpenRouterChatKeyArgs) error {
	return a.reconcilePaygOpenRouterChatKey.Do(ctx, input)
}

func (a *Activities) ReconcileEnterpriseTrialConversionKeys(ctx context.Context, input activities.ReconcileEnterpriseTrialConversionKeysArgs) error {
	return a.reconcileTrialConversionKeys.Do(ctx, input)
}

func (a *Activities) VerifyCustomDomain(ctx context.Context, input activities.VerifyCustomDomainArgs) (activities.VerifyCustomDomainResult, error) {
	return a.verifyCustomDomain.Do(ctx, input)
}

// VerifyCustomDomainV2 is the polling loop's activity. The distinct name
// keeps a rolling deploy from mixing semantics: a worker predating the loop
// fails an unrecognized activity type with a retryable NotRegistered error,
// so the task retries until a new worker executes it — it can never answer
// with the old fail-fast semantics. The loop treats such retry-exhausted
// errors as another pending tick.
func (a *Activities) VerifyCustomDomainV2(ctx context.Context, input activities.VerifyCustomDomainArgs) (activities.VerifyCustomDomainResult, error) {
	return a.verifyCustomDomain.Do(ctx, input)
}

func (a *Activities) ExpirePendingCustomDomain(ctx context.Context, input activities.VerifyCustomDomainArgs) (activities.ExpirePendingCustomDomainResult, error) {
	result, err := a.verifyCustomDomain.ExpirePending(ctx, input)
	if err != nil {
		return activities.ExpirePendingCustomDomainResult{}, fmt.Errorf("expire pending custom domain: %w", err)
	}
	return result, nil
}

func (a *Activities) CustomDomainIngress(ctx context.Context, input activities.CustomDomainIngressArgs) error {
	return a.customDomainIngress.Do(ctx, input)
}

func (a *Activities) ReconcileCustomDomain(ctx context.Context, input activities.ReconcileCustomDomainArgs) error {
	if err := a.customDomainIngress.ReconcileCustomDomain(ctx, input); err != nil {
		return fmt.Errorf("reconcile custom domain: %w", err)
	}
	return nil
}

func (a *Activities) ListCustomDomainsForHealthCheck(ctx context.Context, input activities.ListCustomDomainsForHealthCheckArgs) ([]activities.CustomDomainHealthCheckTarget, error) {
	targets, err := a.customDomainHealth.List(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("list custom domains for health check: %w", err)
	}
	return targets, nil
}

func (a *Activities) CheckCustomDomainHealth(ctx context.Context, input activities.CheckCustomDomainHealthArgs) (activities.NotifyCustomDomainUnhealthyArgs, error) {
	notification, err := a.customDomainHealth.Check(ctx, input)
	if err != nil {
		var noNotification activities.NotifyCustomDomainUnhealthyArgs
		return noNotification, fmt.Errorf("check custom domain health: %w", err)
	}
	return notification, nil
}

func (a *Activities) NotifyCustomDomainUnhealthy(ctx context.Context, input activities.NotifyCustomDomainUnhealthyArgs) error {
	if err := a.customDomainHealth.NotifyOrgAdmins(ctx, input); err != nil {
		return fmt.Errorf("notify custom domain unhealthy: %w", err)
	}
	return nil
}

func (a *Activities) FindOrphanCustomDomainResources(ctx context.Context) error {
	if err := a.customDomainHealth.FindOrphanResources(ctx); err != nil {
		return fmt.Errorf("find orphan custom domain resources: %w", err)
	}
	return nil
}

func (a *Activities) SweepLegacyCustomDomainResources(ctx context.Context) (activities.SweepLegacyCustomDomainResourcesResult, error) {
	result, err := a.customDomainIngress.SweepLegacyResources(ctx)
	if err != nil {
		return result, fmt.Errorf("sweep legacy custom domain resources: %w", err)
	}
	return result, nil
}

func (a *Activities) CollectPlatformUsageMetrics(ctx context.Context) ([]activities.PlatformUsageMetrics, error) {
	return a.collectPlatformUsageMetrics.Do(ctx)
}

func (a *Activities) FirePlatformUsageMetrics(ctx context.Context, metrics []activities.PlatformUsageMetrics) error {
	return a.firePlatformUsageMetrics.Do(ctx, metrics)
}

func (a *Activities) CollectOpenRouterCreditsMetrics(ctx context.Context, args activities.CollectOpenRouterCreditsMetricsArgs) ([]activities.OpenRouterCreditsMetric, error) {
	return a.collectOpenRouterCreditsMetrics.Do(ctx, args)
}

func (a *Activities) CollectOpenRouterDailySpend(ctx context.Context, args activities.CollectOpenRouterDailySpendArgs) (activities.CollectOpenRouterDailySpendResult, error) {
	result, err := a.collectOpenRouterDailySpend.DoWithResult(ctx, args)
	if err != nil {
		return activities.CollectOpenRouterDailySpendResult{}, fmt.Errorf("collect OpenRouter daily spend: %w", err)
	}
	return result, nil
}

func (a *Activities) CompareOpenRouterUsageLedger(ctx context.Context, args activities.CompareOpenRouterUsageLedgerArgs) (activities.CompareOpenRouterUsageLedgerResult, error) {
	result, err := a.compareOpenRouterUsageLedger.Do(ctx, args)
	if err != nil {
		return activities.CompareOpenRouterUsageLedgerResult{}, fmt.Errorf("compare OpenRouter usage ledger: %w", err)
	}
	return result, nil
}

func (a *Activities) SettleStripeInvoiceAllocations(ctx context.Context, args activities.SettleStripeInvoiceAllocationsArgs) error {
	return a.settleStripeInvoiceAllocations.Do(ctx, args)
}

func (a *Activities) FireOpenRouterCreditsMetrics(ctx context.Context, metrics []activities.OpenRouterCreditsMetric) error {
	return a.fireOpenRouterCreditsMetrics.Do(ctx, metrics)
}

func (a *Activities) MaybeSendOpenRouterCreditsAlerts(ctx context.Context, metrics []activities.OpenRouterCreditsMetric) error {
	return a.sendOpenRouterCreditsAlerts.Do(ctx, metrics)
}

func (a *Activities) GetAIIntegrationsCandidates(ctx context.Context, input activities.GetAIIntegrationsCandidatesInput) ([]aiintegrations.UsagePollCandidate, error) {
	candidates, err := a.getAIIntegrationsCandidates.Do(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("get ai integrations candidates: %w", err)
	}
	return candidates, nil
}

func (a *Activities) PollAIData(ctx context.Context, input string) error {
	return a.pollAIData.Do(ctx, input)
}

func (a *Activities) GetDeviceIntegrationSyncCandidates(ctx context.Context, input activities.GetDeviceIntegrationSyncCandidatesInput) ([]deviceintegrations.SyncCandidate, error) {
	candidates, err := a.getDeviceIntegrationCandidates.Do(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("get device integration sync candidates: %w", err)
	}
	return candidates, nil
}

func (a *Activities) RunDeviceIntegrationSync(ctx context.Context, input string) error {
	return a.runDeviceIntegrationSync.Do(ctx, input)
}

func (a *Activities) GetOktaApplicationSyncCandidates(ctx context.Context, input activities.GetOktaApplicationSyncCandidatesInput) ([]oktaapplications.SyncCandidate, error) {
	candidates, err := a.getOktaApplicationSyncCandidates.Do(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("get okta application sync candidates: %w", err)
	}
	return candidates, nil
}

func (a *Activities) RunOktaApplicationSync(ctx context.Context, input string) error {
	return a.runOktaApplicationSync.Do(ctx, input)
}

func (a *Activities) ListWeeklyUsageSummaryTargets(ctx context.Context) ([]activities.WeeklyUsageSummaryTarget, error) {
	targets, err := a.weeklyUsageSummary.ListTargets(ctx)
	if err != nil {
		return nil, fmt.Errorf("list weekly usage summary targets: %w", err)
	}
	return targets, nil
}

func (a *Activities) SendWeeklyUsageSummary(ctx context.Context, args activities.SendWeeklyUsageSummaryArgs) error {
	if err := a.weeklyUsageSummary.Send(ctx, args); err != nil {
		return fmt.Errorf("send weekly usage summary: %w", err)
	}
	return nil
}

func (a *Activities) ProvisionFunctionsAccess(ctx context.Context, projectID uuid.UUID, deploymentID uuid.UUID) error {
	return a.provisionFunctionsAccess.Do(ctx, projectID, deploymentID)
}

func (a *Activities) DeployFunctionRunners(ctx context.Context, req activities.DeployFunctionRunnersRequest) error {
	return a.deployFunctionRunners.Do(ctx, req)
}

func (a *Activities) ValidateDeployment(ctx context.Context, projectID uuid.UUID, deploymentID uuid.UUID) error {
	return a.validateDeployment.Do(ctx, projectID, deploymentID)
}

func (a *Activities) GenerateToolsetEmbeddings(ctx context.Context, input activities.GenerateToolsetEmbeddingsInput) error {
	return a.generateToolsetEmbeddings.Do(ctx, input)
}

func (a *Activities) ListToolsetsForIndexing(ctx context.Context, input activities.ListToolsetsForIndexingInput) ([]activities.ToolsetIndexTarget, error) {
	return a.listToolsetsForIndexing.Do(ctx, input)
}

func (a *Activities) ListProjectsForToolsetIndexing(ctx context.Context, input activities.ListProjectsForToolsetIndexingInput) ([]uuid.UUID, error) {
	projectIDs, err := a.listToolsetsForIndexing.ListProjects(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("list projects for toolset indexing: %w", err)
	}
	return projectIDs, nil
}

func (a *Activities) ReapFlyApps(ctx context.Context, req activities.ReapFlyAppsRequest) (*activities.ReapFlyAppsResult, error) {
	return a.reapFlyApps.Do(ctx, req)
}

func (a *Activities) BuildMemoryDigests(ctx context.Context, args activities.BuildMemoryDigestsArgs) (activities.BuildMemoryDigestsResult, error) {
	result, err := a.memoryDigests.Build(ctx, args)
	if err != nil {
		return result, fmt.Errorf("build memory digests: %w", err)
	}
	return result, nil
}

func (a *Activities) InvalidateMemoryDigests(ctx context.Context) error {
	if err := a.memoryDigests.Invalidate(ctx); err != nil {
		return fmt.Errorf("invalidate memory digests: %w", err)
	}
	return nil
}

func (a *Activities) GenerateChatTitle(ctx context.Context, input activities.GenerateChatTitleArgs) error {
	return a.generateChatTitle.Do(ctx, input)
}

func (a *Activities) SyncIdentityMap(ctx context.Context) (*activities.SyncIdentityMapResult, error) {
	return a.syncIdentityMap.Do(ctx)
}

func (a *Activities) SyncTenantDimensions(ctx context.Context) (*activities.SyncTenantDimensionsResult, error) {
	return a.syncTenantDimensions.Do(ctx)
}

func (a *Activities) PromoteStagedTelemetry(ctx context.Context, input activities.PromoteStagedTelemetryArgs) (*activities.PromoteStagedTelemetryResult, error) {
	return a.promoteStagedTelemetry.Do(ctx, input)
}

func (a *Activities) ListStagedTelemetryProjects(ctx context.Context) ([]activities.PromoteStagedTelemetryArgs, error) {
	return a.listStagedTelemetryProjects.Do(ctx)
}

func (a *Activities) PlanMCPConnectionOutcomeDays(ctx context.Context, args activities.PlanMCPConnectionOutcomeDaysArgs) ([]time.Time, error) {
	return a.mcpConnectionOutcomesDaily.Plan(ctx, args) //nolint:wrapcheck // wrapped by the activity
}

func (a *Activities) BuildMCPConnectionOutcomesDay(ctx context.Context, args activities.BuildMCPConnectionOutcomesDayArgs) (*dailyoutcomes.Result, error) {
	return a.mcpConnectionOutcomesDaily.Build(ctx, args) //nolint:wrapcheck // wrapped by the activity, and a non-retryable error must keep its type
}

func (a *Activities) ReportMCPConnectionProblems(ctx context.Context) (*problemalerts.Result, error) {
	return a.mcpConnectionProblemAlerts.Do(ctx)
}

// connectionLogsEnabled is the logs check connection reads take. Without a feature client no organization reads as on.
func connectionLogsEnabled(features *productfeatures.Client) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, organizationID string) (bool, error) {
		if features == nil {
			return false, nil
		}
		enabled, err := features.IsFeatureEnabled(ctx, organizationID, productfeatures.FeatureLogs)
		if err != nil {
			return false, fmt.Errorf("check logs enabled: %w", err)
		}
		return enabled, nil
	}
}

func (a *Activities) SegmentChat(ctx context.Context, input resolution_activities.SegmentChatArgs) (*resolution_activities.SegmentChatOutput, error) {
	out, err := a.segmentChat.Do(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("segment chat: %w", err)
	}
	return out, nil
}

func (a *Activities) DeleteChatResolutions(ctx context.Context, input resolution_activities.DeleteChatResolutionsArgs) error {
	if err := a.deleteChatResolutions.Do(ctx, input); err != nil {
		return fmt.Errorf("delete chat resolutions: %w", err)
	}
	return nil
}

func (a *Activities) AnalyzeSegment(ctx context.Context, input resolution_activities.AnalyzeSegmentArgs) error {
	if err := a.analyzeSegment.Do(ctx, input); err != nil {
		return fmt.Errorf("analyze segment: %w", err)
	}
	return nil
}

func (a *Activities) GetUserFeedbackForChat(ctx context.Context, input resolution_activities.GetUserFeedbackForChatArgs) (*resolution_activities.GetUserFeedbackForChatResult, error) {
	result, err := a.getUserFeedbackForChat.Do(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("get user feedback for chat: %w", err)
	}
	return result, nil
}

func (a *Activities) DispatchTrigger(ctx context.Context, input activities.DispatchTriggerInput) error {
	return a.dispatchTrigger.Do(ctx, input)
}

func (a *Activities) ProcessScheduledTrigger(ctx context.Context, input activities.ProcessScheduledTriggerInput) (*activities.ProcessScheduledTriggerResult, error) {
	return a.processScheduledTrigger.Do(ctx, input)
}

func (a *Activities) MarkTriggerFired(ctx context.Context, input activities.FinalizeWakeInput) error {
	if err := a.finalizeWake.MarkFired(ctx, input); err != nil {
		return fmt.Errorf("finalize fired wake: %w", err)
	}
	return nil
}

func (a *Activities) FinalizeFailedWake(ctx context.Context, input activities.FinalizeWakeInput) error {
	return a.finalizeWake.MarkFailed(ctx, input) //nolint:wrapcheck // Temporal requires the non-retryable application error to be returned directly.
}

func (a *Activities) FetchUnanalyzedMessages(ctx context.Context, input risk_analysis.FetchUnanalyzedArgs) (*risk_analysis.FetchUnanalyzedResult, error) {
	result, err := a.fetchUnanalyzedMessages.Do(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("fetch unanalyzed messages: %w", err)
	}
	return result, nil
}

func (a *Activities) AnalyzeBatch(ctx context.Context, input risk_analysis.AnalyzeBatchArgs) (*risk_analysis.AnalyzeBatchResult, error) {
	if a.analyzeBatch == nil {
		return nil, fmt.Errorf("analyze batch: gitleaks detector pool not initialized")
	}
	result, err := a.analyzeBatch.Do(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("analyze batch: %w", err)
	}
	return result, nil
}

func (a *Activities) MarkMessagesAnalyzed(ctx context.Context, input risk_analysis.MarkMessagesAnalyzedArgs) error {
	if err := a.markMessagesAnalyzed.Do(ctx, input); err != nil {
		return fmt.Errorf("mark messages analyzed: %w", err)
	}
	return nil
}

func (a *Activities) ReconcileExclusion(ctx context.Context, input risk_exclusion.ReconcileArgs) error {
	if err := a.reconcileExclusion.Do(ctx, input); err != nil {
		return fmt.Errorf("reconcile exclusion: %w", err)
	}
	return nil
}

func (a *Activities) ReconcileSkillObservations(ctx context.Context, input activities.ReconcileSkillObservationsParams) (*activities.ReconcileSkillObservationsResult, error) {
	result, err := a.skillObservationReconciler.Reconcile(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("reconcile skill observations: %w", err)
	}
	return result, nil
}

func (a *Activities) SyncSkillSessionVersions(ctx context.Context, input activities.SyncSkillSessionVersionsParams) (*activities.SyncSkillSessionVersionsResult, error) {
	result, err := a.skillObservationReconciler.SyncSessionVersions(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("sync skill session versions: %w", err)
	}
	return result, nil
}

func (a *Activities) ListProjectsWithPendingSkillObservations(ctx context.Context, input activities.ListPendingSkillObservationProjectsParams) ([]uuid.UUID, error) {
	projects, err := a.skillObservationReconciler.ListProjects(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("list projects with pending skill observations: %w", err)
	}
	return projects, nil
}

func (a *Activities) CleanRiskPolicyResults(ctx context.Context, input risk_policy.CleanArgs) error {
	if err := a.cleanRiskPolicyResults.Do(ctx, input); err != nil {
		return fmt.Errorf("clean risk policy results: %w", err)
	}
	return nil
}

func (a *Activities) AdmitAssistantThreads(ctx context.Context, input activities.AdmitAssistantThreadsInput) (*activities.AdmitAssistantThreadsResult, error) {
	return a.admitAssistantThreads.Do(ctx, input)
}

func (a *Activities) ProcessAssistantThread(ctx context.Context, input activities.ProcessAssistantThreadInput) (*activities.ProcessAssistantThreadResult, error) {
	return a.processAssistantThread.Do(ctx, input)
}

func (a *Activities) ExpireAssistantThreadRuntime(ctx context.Context, input activities.ExpireAssistantThreadRuntimeInput) (*activities.ExpireAssistantThreadRuntimeResult, error) {
	return a.expireAssistantThreadRuntime.Do(ctx, input)
}

func (a *Activities) ReapStuckAssistantRuntimes(ctx context.Context) (*activities.ReapStuckAssistantRuntimesResult, error) {
	return a.reapStuckAssistantRuntimes.Do(ctx)
}

func (a *Activities) ReapInactiveAssistantRuntimes(ctx context.Context, req activities.ReapInactiveAssistantRuntimesRequest) (*activities.ReapInactiveAssistantRuntimesResult, error) {
	return a.reapInactiveAssistantRuntimes.Do(ctx, req)
}

func (a *Activities) ReapStoppedAssistantRuntimes(ctx context.Context, req activities.ReapStoppedAssistantRuntimesRequest) (*activities.ReapStoppedAssistantRuntimesResult, error) {
	return a.reapStoppedAssistantRuntimes.Do(ctx, req)
}

func (a *Activities) RecycleAssistantRuntimeImages(ctx context.Context) (*activities.RecycleAssistantRuntimeImagesResult, error) {
	return a.recycleAssistantRuntimeImages.Do(ctx)
}

func (a *Activities) ApplyStartupSeed(ctx context.Context, args activities.ApplyStartupSeedArgs) error {
	return a.applyStartupSeed.Do(ctx, args)
}

func (a *Activities) ReapSoftDeletedAssistantMemories(ctx context.Context, cutoff time.Time) (int64, error) {
	return a.reapSoftDeletedAssistantMems.Do(ctx, cutoff)
}

func (a *Activities) SignalAssistantCoordinator(ctx context.Context, input activities.SignalAssistantCoordinatorInput) error {
	return a.signalAssistantCoordinator.Do(ctx, input)
}

func (a *Activities) SignalAssistantThread(ctx context.Context, input activities.SignalAssistantThreadInput) error {
	return a.signalAssistantThread.Do(ctx, input)
}

func (a *Activities) CancelAssistantsSubscription(ctx context.Context, args activities.CancelAssistantsSubscriptionArgs) error {
	return a.cancelAssistantsSubscription.Do(ctx, args)
}

// DrainPublishOutbox claims, publishes and settles one batch in a single
// activity. Keeping it fused is deliberate: splitting claim from publish would
// put message bodies into workflow history.
func (a *Activities) DrainPublishOutbox(ctx context.Context) (publish_outbox.DrainResult, error) {
	result, err := a.publishOutbox.Drain(ctx)
	if err != nil {
		return publish_outbox.DrainResult{}, fmt.Errorf("drain publish outbox: %w", err)
	}
	return result, nil
}

func (a *Activities) GCPublishOutboxDeadLetters(ctx context.Context, cutoff time.Time, batchSize int32) (int64, error) {
	n, err := a.publishOutbox.DeleteDeadLetters(ctx, cutoff, batchSize)
	if err != nil {
		return 0, fmt.Errorf("gc publish outbox dead letters: %w", err)
	}
	return n, nil
}

// RecordDueKillswitchExpiries and CleanupExpiredKillswitchOperations take only
// a batch size and return only aggregate counts: killswitch identifiers,
// notes, and tenant data stay inside the database-backed maintenance
// transactions and never enter Temporal history.
func (a *Activities) RecordDueKillswitchExpiries(ctx context.Context, batchSize int32) (killswitches.ExpiryBatchResult, error) {
	result, err := a.killswitchMaintenance.RecordDueExpiries(ctx, batchSize)
	if err != nil {
		return result, fmt.Errorf("record due killswitch expiries: %w", err)
	}
	return result, nil
}

func (a *Activities) CleanupExpiredKillswitchOperations(ctx context.Context, batchSize int32) (int64, error) {
	n, err := a.killswitchMaintenance.CleanupExpiredOperationsGlobal(ctx, batchSize)
	if err != nil {
		return n, fmt.Errorf("cleanup expired killswitch operations: %w", err)
	}
	return n, nil
}

func (a *Activities) ListPluginPublishCandidates(ctx context.Context, input activities.ListPluginPublishCandidatesInput) (*activities.ListPluginPublishCandidatesResult, error) {
	result, err := a.pluginPublisher.ListCandidates(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("list plugin publish candidates: %w", err)
	}
	return result, nil
}

func (a *Activities) RepairOrphanedAPIKeyCreators(ctx context.Context) error {
	if err := a.pluginPublisher.RepairOrphanedAPIKeyCreators(ctx); err != nil {
		return fmt.Errorf("repair orphaned api key creators: %w", err)
	}
	return nil
}

func (a *Activities) PublishPluginProject(ctx context.Context, input plugins.PublishProjectInput) (*plugins.PublishProjectResult, error) {
	// Returned unwrapped: the Temporal SDK serializes only a top-level
	// *ApplicationError's non-retryable flag and type, so any wrapper here would
	// turn PluginPublisher's permanent rejections back into retried failures
	// the workflow can no longer match on.
	return a.pluginPublisher.PublishProject(ctx, input) //nolint:wrapcheck // PluginPublisher already prefixes its errors; see above
}

func (a *Activities) ListSpendRuleOrgs(ctx context.Context) ([]string, error) {
	orgs, err := a.listSpendRuleOrgs.Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("list spend rule orgs: %w", err)
	}
	return orgs, nil
}

func (a *Activities) ReassertSessionQuarantines(ctx context.Context) error {
	if err := a.sessionQuarantineReassert.Do(ctx); err != nil {
		return fmt.Errorf("reassert session quarantines: %w", err)
	}
	return nil
}

func (a *Activities) EvaluateOrgSpendRules(ctx context.Context, args spend_rules.EvaluateOrgArgs) error {
	if err := a.evaluateOrgSpendRules.Do(ctx, args); err != nil {
		return fmt.Errorf("evaluate org spend rules: %w", err)
	}
	return nil
}

func (a *Activities) RefreshSpendRuleActor(ctx context.Context, args spend_rules.EvaluateActorArgs) error {
	if err := a.evaluateOrgSpendRules.RefreshActor(ctx, args); err != nil {
		return fmt.Errorf("refresh spend rule actor: %w", err)
	}
	return nil
}

func (a *Activities) ClaimDueRemoteSessionRefreshCandidates(
	ctx context.Context,
	input activities.ClaimDueRemoteSessionRefreshCandidatesInput,
) ([]activities.RemoteSessionRefreshCandidate, error) {
	if a.remoteSessionRefresh == nil {
		return nil, fmt.Errorf("claim due remote session refresh candidates: refresh service not configured")
	}
	candidates, err := a.remoteSessionRefresh.ClaimDueCandidates(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("claim due remote session refresh candidates: %w", err)
	}
	return candidates, nil
}

func (a *Activities) RefreshRemoteSession(ctx context.Context, input activities.RefreshRemoteSessionInput) (activities.RefreshRemoteSessionResult, error) {
	if a.remoteSessionRefresh == nil {
		return activities.RefreshRemoteSessionResult{RateLimited: false}, fmt.Errorf("refresh remote session: refresh lock cache not configured")
	}
	result, err := a.remoteSessionRefresh.Do(ctx, input)
	if err != nil {
		return activities.RefreshRemoteSessionResult{RateLimited: false}, fmt.Errorf("refresh remote session: %w", err)
	}
	return result, nil
}

func (a *Activities) ListExpiredTrials(ctx context.Context) ([]string, error) {
	orgs, err := a.demoteExpiredTrials.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list expired trials: %w", err)
	}
	return orgs, nil
}

func (a *Activities) DemoteExpiredTrial(ctx context.Context, args activities.DemoteExpiredTrialArgs) error {
	err := a.demoteExpiredTrials.Demote(ctx, args)
	if err == nil {
		return nil
	}
	if errors.Is(err, openrouter.ErrAPIKeyDisableCausesUnclassified) {
		return temporal.NewNonRetryableApplicationError(
			"demote expired trial: "+err.Error(), "openrouter_disable_causes_unclassified", err,
		)
	}
	return fmt.Errorf("demote expired trial: %w", err)
}

// RunMcpResearch executes one research-agent run for an MCP approval request
// and lands the outcome on its report row.
func (a *Activities) RunMcpResearch(ctx context.Context, input activities.McpResearchInput) error {
	if a.mcpResearch == nil {
		return fmt.Errorf("run mcp research: research activity not configured on this worker")
	}
	if err := a.mcpResearch.Run(ctx, input); err != nil {
		return fmt.Errorf("run mcp research: %w", err)
	}
	return nil
}

// MarkMcpResearchInterrupted resolves a research report whose run died
// without reaching its own failure handling. A no-op for reports that
// already resolved.
func (a *Activities) MarkMcpResearchInterrupted(ctx context.Context, input activities.McpResearchInput) error {
	if a.mcpResearch == nil {
		return fmt.Errorf("mark mcp research interrupted: research activity not configured on this worker")
	}
	if err := a.mcpResearch.MarkInterrupted(ctx, input); err != nil {
		return fmt.Errorf("mark mcp research interrupted: %w", err)
	}
	return nil
}

// ListMcpApprovalRecheckPage returns one page of approved MCP approval
// requests with the decision snapshots their daily recheck compares against.
func (a *Activities) ListMcpApprovalRecheckPage(ctx context.Context, args activities.McpApprovalRecheckPageArgs) ([]activities.McpApprovalRecheckTarget, error) {
	if a.mcpApprovalRecheck == nil {
		return nil, fmt.Errorf("list mcp approval recheck page: recheck activity not configured on this worker")
	}
	targets, err := a.mcpApprovalRecheck.ListPage(ctx, args)
	if err != nil {
		return nil, fmt.Errorf("list mcp approval recheck page: %w", err)
	}
	return targets, nil
}

// RecheckMcpApprovalRequest re-gathers one approved request's evidence and
// flags permission-relevant drift from the snapshot its approval rested on.
func (a *Activities) RecheckMcpApprovalRequest(ctx context.Context, target activities.McpApprovalRecheckTarget) error {
	if a.mcpApprovalRecheck == nil {
		return fmt.Errorf("recheck mcp approval request: recheck activity not configured on this worker")
	}
	if err := a.mcpApprovalRecheck.Recheck(ctx, target); err != nil {
		return fmt.Errorf("recheck mcp approval request: %w", err)
	}
	return nil
}

func (a *Activities) FinalizeOktaApplicationSync(ctx context.Context, input activities.FinalizeOktaApplicationSyncInput) error {
	if err := a.runOktaApplicationSync.Finalize(ctx, input); err != nil {
		return fmt.Errorf("finalize okta application sync: %w", err)
	}
	return nil
}
