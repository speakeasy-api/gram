package background

import (
	"context"
	"errors"
	"fmt"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"log/slog"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	intentpolicyv1 "github.com/speakeasy-api/gram/infra/gen/gram/intentpolicy/v1"
	meteringv1 "github.com/speakeasy-api/gram/infra/gen/gram/metering/v1"
	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	riskv1 "github.com/speakeasy-api/gram/infra/gen/gram/risk/v1"
	telemetryv1 "github.com/speakeasy-api/gram/infra/gen/gram/telemetry/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/infra/pkg/topics"
	"github.com/speakeasy-api/gram/server/internal/access/slackrequests"
	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	activitiespkg "github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/background/interceptors"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/channels/messagebodies"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/devicecredentials"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/functions/runnerkeys"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	"github.com/speakeasy-api/gram/server/internal/openrouterkeys"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/approval"
	"github.com/speakeasy-api/gram/server/internal/risk/approval/slackapproval"
	"github.com/speakeasy-api/gram/server/internal/risk/celenv"
	"github.com/speakeasy-api/gram/server/internal/scanners/promptinjection"
	"github.com/speakeasy-api/gram/server/internal/signins"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/slackcredentials"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	slackapi "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/api"
	slack_client "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
)

type WorkerOptions struct {
	// FleetHealthCache refreshes the staff dashboard snapshot; nil disables its schedule.
	FleetHealthCache FleetHealthCacheRefresher

	// HookFleetMetrics emits the per-organization hooks fleet gauges; nil disables its schedule.
	HookFleetMetrics HookFleetMetricsEmitter

	// CatalogPromotions runs staff catalogue discovery and durable delivery.
	CatalogPromotions CatalogPromotionJobs

	// MemoryEvals executes staff-started team memory eval runs. Nil makes a
	// scheduled run fail with a configuration error.
	MemoryEvals MemoryEvalRunner

	// ChannelsMessageBodies seals Channels message bodies stored in plaintext
	// before bodies were sealed, during the hourly Channels cleanup. Nil skips
	// sealing.
	ChannelsMessageBodies *messagebodies.Bodies

	// CatalogPromotionDeliveryPaused suspends external guide writes without dropping jobs.
	CatalogPromotionDeliveryPaused bool

	GuardianPolicy *guardian.Policy

	// RemoteSessionRefreshPolicy lets background refresh keep members'
	// upstream grants alive without a live MCP sign-in. Nil keeps requiring a
	// live sign-in or agent attachment.
	RemoteSessionRefreshPolicy remotesessions.BackgroundRefreshPolicySource

	// TunnelHTTPClient carries back-channel OAuth calls for remote session
	// clients bound to an MCP tunnel. Nil means tunnel-bound refreshes fail
	// closed with a configuration error.
	TunnelHTTPClient *tunnelrouting.HTTPClient
	DB               *pgxpool.Pool
	EncryptionClient *encryption.Client

	// ClientSecrets opens outbound session client secrets over the process's
	// organization encryption. Nil opens them as a process without
	// organization encryption.
	ClientSecrets *clientsecrets.Secrets

	// UpstreamTokens opens and stores outbound OAuth tokens over the process's
	// organization encryption. Nil handles them as a process without
	// organization encryption.
	UpstreamTokens *upstreamtokens.Tokens

	// AIProviderKeys opens AI provider and model keys over the process's
	// organization encryption. Nil opens them as a process without
	// organization encryption.
	AIProviderKeys *aiproviderkeys.Keys

	// RunnerKeys stores and opens Speakeasy Functions runner keys over the
	// process's organization encryption. Nil handles them as a process
	// without organization encryption.
	RunnerKeys *runnerkeys.Keys

	// DeviceIntegrationCredentials opens device integration credentials over
	// the process's organization encryption. Nil opens them as a process
	// without organization encryption.
	DeviceIntegrationCredentials *devicecredentials.Credentials

	// SlackDirectoryCredentials opens and stores Slack workspace token
	// bundles over the process's organization encryption. Nil handles them
	// as a process without organization encryption.
	SlackDirectoryCredentials *slackcredentials.Credentials

	FeatureProvider feature.Provider
	AssetStorage    assets.BlobStore
	SlackClient     *slack_client.SlackClient
	// SlackDirectoryTokenRefresher renews rotating Slack directory tokens; nil leaves expired tokens needing reconnect.
	SlackDirectoryTokenRefresher slackdirectoryconnections.TokenRefresher
	ChatMessageWriter            *chat.ChatMessageWriter

	// Transcripts reads chat message bodies, opening encrypted shadows for the
	// projects that keep them. Nil reads plaintext for every project.
	Transcripts         *transcriptstore.Transcripts
	ChatClient          *chat.Client
	OpenRouter          openrouter.Provisioner
	OpenRouterSpend     openrouter.SpendClient
	K8sClient           *k8s.KubernetesClients
	ExpectedTargetCNAME string
	// ExpectedARecords are the static ingress IPs apex custom domains point A
	// records at; used alongside ExpectedTargetCNAME for verification/health.
	ExpectedARecords []netip.Addr

	// CustomDomainTargetSuffix is the normalized parent DNS name of per-domain
	// CNAME targets (<token>.<suffix>); empty disables per-domain targets.
	CustomDomainTargetSuffix string

	// GitHubEvidenceToken authenticates the recheck sweep's repository
	// lookups; empty falls back to GitHub's small unauthenticated budget.
	GitHubEvidenceToken string
	SiteURL             *url.URL
	// ServerURL is the API origin. Approval requests sent to Slack use it
	// through the approvals service.
	ServerURL *url.URL
	// OrgHosts resolves the host of links sent to an organization by email.
	OrgHosts *orghost.Resolver
	// OrganizationIssuerHosts are the hosts the shared authorization server of
	// a new organization's first MCP sign-in is served on.
	OrganizationIssuerHosts authserver.Hosts
	// StaffOrganization is the deployment's Speakeasy staff organization. Its
	// connection attempts do not count toward the daily outcomes label
	// threshold.
	StaffOrganization staff.Organization
	BillingTracker    billing.Tracker
	BillingRepository billing.Repository
	StripeClient      stripeclient.Client
	RedisClient       *redis.Client
	CacheAdapter      cache.Cache
	EmailService      *email.Service
	PosthogClient     *posthog.Posthog
	FunctionsDeployer functions.Deployer
	FunctionsVersion  functions.RunnerVersion
	RagService        *rag.ToolsetVectorStore
	MCPCatalog        *catalogreader.Service
	TelemetryLogger   *telemetry.Logger
	ClickhouseConn    clickhouse.Conn
	// MeterReadConn uses the least-privilege ClickHouse reader for billing summaries.
	MeterReadConn       clickhouse.Conn
	TelemetryRepo       *telemetryrepo.Queries
	TriggersApp         *bgtriggers.App
	AssistantsCore      *assistants.ServiceCore
	TemporalEnv         *tenv.Environment
	PIScanner           *promptinjection.Scanner
	AuditLogger         *audit.Logger
	WorkOSClient        activitiespkg.WorkOSClient
	ProductFeatures     *productfeatures.Client
	PluginPublisher     *plugins.Service
	PublicationRequests plugins.PublicationRequests
	Publishers          *Publishers

	// IssuerMetadataRefresher is optional. Share it with every in-process producer;
	// the constructing caller owns it and must call Wait after those producers stop.
	IssuerMetadataRefresher *remotesessions.IssuerMetadataRefresher
	// RemoteSessionAssertionSigner enables scheduled refreshes for clients that
	// authenticate with private_key_jwt.
	RemoteSessionAssertionSigner remotesessions.TokenEndpointAssertionSigner
	// Connections records scheduled refresh outcomes. Optional.
	Connections *mcpconnectionattempts.Recorder
	// IssuerKeySweeper retires expired internal session issuer keys; nil sweeps nothing.
	IssuerKeySweeper InternalSessionIssuerKeySweeper

	// OrganizationEncryptionSweeper probes organization encryption keys and
	// disables unused managed ones; nil sweeps nothing.
	OrganizationEncryptionSweeper OrganizationEncryptionSweeper

	// OrganizationEncryptionMigrator backfills, verifies and sweeps the use
	// cases moving to organization keys; nil does nothing hourly and rejects
	// on-demand runs.
	OrganizationEncryptionMigrator OrganizationEncryptionMigrator

	// StartupSeeds is the reference data this worker keeps applied. The
	// worker kicks one run per seed version when it starts.
	StartupSeeds []activitiespkg.StartupSeed

	// TrialEmailsService synchronizes trial lifecycle changes with Loops.
	TrialEmailsService *trialemails.Service

	// TrialFixtureHandler is installed exclusively by local worker wiring.
	TrialFixtureHandler func(context.Context, string) (bool, error)

	// RiskFingerprinter matches exact-value exclusions against the tenant
	// fingerprints stored on ClickHouse findings during the retroactive
	// exclusion reconcile. Zero value = pepper keyring not configured; that
	// reconcile phase degrades with a loud log.
	RiskFingerprinter risk.Fingerprinter

	// DisableRiskRetroReconcile is the kill switch for propagating
	// retroactive exclusion changes into ClickHouse: the reconcile activity
	// gets no ClickHouse repo and degrades to its Postgres phases.
	DisableRiskRetroReconcile bool

	// LLMAnalyzerEnabled reports whether the streams process has a fine-tuned
	// risk model configured (GRAM_RISK_LLM_URL). When false, batch scans for
	// organizations on the LLM analyzer flag fall back to the legacy engines
	// instead of publishing requests nobody evaluates.
	LLMAnalyzerEnabled bool
}

// defaultFingerprinter merges WorkerOptions fingerprinters: the override wins
// when it carries any keys (Fingerprinter holds a map, so conv.Default's
// comparable constraint cannot apply).
func defaultFingerprinter(override, base risk.Fingerprinter) risk.Fingerprinter {
	if len(override.Versions()) > 0 {
		return override
	}
	return base
}

func ForDeploymentProcessing(
	guardianPolicy *guardian.Policy,
	db *pgxpool.Pool,
	f feature.Provider,
	assetStorage assets.BlobStore,
	enc *encryption.Client,
	deployer functions.Deployer,
	auditLogger *audit.Logger,
) *WorkerOptions {
	validator, err := mcpregistry.LoadValidator()
	if err != nil {
		panic(fmt.Errorf("load test worker catalog validator: %w", err))
	}
	return &WorkerOptions{
		Transcripts:                    nil,
		PublicationRequests:            plugins.PublicationRequests{Enabled: false},
		FleetHealthCache:               nil,
		HookFleetMetrics:               nil,
		CatalogPromotions:              nil,
		MemoryEvals:                    nil,
		ChannelsMessageBodies:          nil,
		CatalogPromotionDeliveryPaused: false,
		DB:                             db,
		GuardianPolicy:                 guardianPolicy,
		TunnelHTTPClient:               nil,
		EncryptionClient:               enc,
		ClientSecrets:                  nil,
		UpstreamTokens:                 nil,
		AIProviderKeys:                 nil,
		RunnerKeys:                     nil,
		DeviceIntegrationCredentials:   nil,
		SlackDirectoryCredentials:      nil,
		FeatureProvider:                f,
		AssetStorage:                   assetStorage,
		FunctionsDeployer:              deployer,
		FunctionsVersion:               "local", // Test deployers don't use baked versions
		MCPCatalog:                     catalogreader.New(db, catalogreader.NewNativeReader(mcpregistry.New(db, validator))),
		AuditLogger:                    auditLogger,
		RemoteSessionAssertionSigner:   nil,
		Connections:                    nil,
		IssuerKeySweeper:               nil,
		OrganizationEncryptionSweeper:  nil,
		OrganizationEncryptionMigrator: nil,
		StartupSeeds:                   nil,
		SlackClient:                    nil,
		SlackDirectoryTokenRefresher:   nil,
		ChatMessageWriter:              nil,
		ChatClient:                     nil,
		OpenRouter:                     nil,
		OpenRouterSpend:                nil,
		K8sClient:                      nil,
		ExpectedTargetCNAME:            "",
		ExpectedARecords:               nil,
		CustomDomainTargetSuffix:       "",
		GitHubEvidenceToken:            "",
		RemoteSessionRefreshPolicy:     nil,
		SiteURL:                        nil,
		ServerURL:                      nil,
		OrgHosts:                       orghost.New(orghost.Config{ServerURL: nil, SiteURL: nil, PlatformHosts: nil, LegacyDefaultHost: nil, NewOrganizationDefaultHost: nil}),
		OrganizationIssuerHosts:        authserver.Hosts{ServerURL: "", AuthenticationHostBaseURL: "", PlatformHosts: nil},
		StaffOrganization:              staff.Organization{},
		BillingTracker:                 nil,
		BillingRepository:              nil,
		StripeClient:                   nil,
		RagService:                     nil,
		RedisClient:                    nil,
		PosthogClient:                  nil,
		TelemetryLogger:                nil,
		MeterReadConn:                  nil,
		TelemetryRepo:                  nil,
		TriggersApp:                    nil,
		CacheAdapter:                   nil,
		IssuerMetadataRefresher:        nil,
		EmailService:                   nil,
		AssistantsCore:                 nil,
		TemporalEnv:                    nil,
		PIScanner:                      nil,
		WorkOSClient:                   workos.NewStubClient(),
		ProductFeatures:                nil,
		ClickhouseConn:                 nil,
		PluginPublisher:                nil,
		Publishers: &Publishers{
			PresidioAnalysis:        gcp.NewNoopPublisher[*riskv1.PresidioAnalysis](),
			GitleaksAnalysis:        gcp.NewNoopPublisher[*riskv1.GitleaksAnalysis](),
			PromptInjectionAnalysis: gcp.NewNoopPublisher[*riskv1.PromptInjectionAnalysis](),
			PromptPolicyAnalysis:    gcp.NewNoopPublisher[*riskv1.PromptPolicyAnalysis](),
			CustomRulesAnalysis:     gcp.NewNoopPublisher[*riskv1.CustomRulesAnalysis](),
			LLMAnalysis:             gcp.NewNoopPublisher[*riskv1.LLMAnalysis](),
			ToolCallAnalysis:        gcp.NewNoopPublisher[*riskv1.ToolCallAnalysis](),
			AccountIdentityAnalysis: gcp.NewNoopPublisher[*riskv1.AccountIdentityAnalysis](),
			RiskFindings:            gcp.NewNoopPublisher[*riskv1.Finding](),
			MeterReadings:           gcp.NewNoopPublisher[*meteringv1.MeterReading](),
			TelemetryLogs:           gcp.NewNoopPublisher[*telemetryv1.LogRecord](),
			OTELLogs:                gcp.NewNoopPublisher[*otelv1.InboundLogRecord](),
			OTELMetrics:             gcp.NewNoopPublisher[*otelv1.InboundMetric](),
			OTELSpans:               gcp.NewNoopPublisher[*otelv1.InboundSpan](),
			IntentPolicyAssessments: gcp.NewNoopPublisher[*intentpolicyv1.Assessment](),
			Outbox:                  topics.NewNoopPublisher(),
		},
		TrialEmailsService:        nil,
		TrialFixtureHandler:       nil,
		RiskFingerprinter:         risk.Fingerprinter{},
		DisableRiskRetroReconcile: false,
		LLMAnalyzerEnabled:        false,
	}
}

func newWorkerInterceptors() []interceptor.WorkerInterceptor {
	return []interceptor.WorkerInterceptor{
		&interceptors.Recovery{WorkerInterceptorBase: interceptor.WorkerInterceptorBase{}},
		&interceptors.InjectExecutionInfo{WorkerInterceptorBase: interceptor.WorkerInterceptorBase{}},
		&interceptors.Logging{
			WorkerInterceptorBase: interceptor.WorkerInterceptorBase{},
			ExpectedRejections:    []string{activitiespkg.ErrTypePluginServerAddressUnresolved},
		},
	}
}

// workerStopTimeout is how long a stopping worker lets in-flight activities
// finish before cancelling them. A deploy stops every worker pod, and an
// activity cancelled mid-flight is reported as a failed attempt that the
// next pod repeats; letting short activities complete keeps a rollout from
// looking like a failure burst. It must fit inside the pod's termination
// drain window (60s after the preStop sleep) with room for the Temporal
// client to respond.
const workerStopTimeout = 45 * time.Second

func NewTemporalWorker(
	env *tenv.Environment,
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	options ...*WorkerOptions,
) *Workers {
	opts := &WorkerOptions{
		Transcripts:                    nil,
		PublicationRequests:            plugins.PublicationRequests{Enabled: false},
		FleetHealthCache:               nil,
		HookFleetMetrics:               nil,
		CatalogPromotions:              nil,
		MemoryEvals:                    nil,
		ChannelsMessageBodies:          nil,
		CatalogPromotionDeliveryPaused: false,
		MCPCatalog:                     nil,
		GuardianPolicy:                 nil,
		TunnelHTTPClient:               nil,
		DB:                             nil,
		EncryptionClient:               nil,
		ClientSecrets:                  nil,
		UpstreamTokens:                 nil,
		AIProviderKeys:                 nil,
		RunnerKeys:                     nil,
		DeviceIntegrationCredentials:   nil,
		SlackDirectoryCredentials:      nil,
		FeatureProvider:                nil,
		AssetStorage:                   nil,
		SlackClient:                    nil,
		SlackDirectoryTokenRefresher:   nil,
		ChatMessageWriter:              nil,
		ChatClient:                     nil,
		OpenRouter:                     nil,
		OpenRouterSpend:                nil,
		K8sClient:                      nil,
		ExpectedTargetCNAME:            "",
		ExpectedARecords:               nil,
		CustomDomainTargetSuffix:       "",
		GitHubEvidenceToken:            "",
		RemoteSessionRefreshPolicy:     nil,
		SiteURL:                        nil,
		ServerURL:                      nil,
		OrgHosts:                       orghost.New(orghost.Config{ServerURL: nil, SiteURL: nil, PlatformHosts: nil, LegacyDefaultHost: nil, NewOrganizationDefaultHost: nil}),
		OrganizationIssuerHosts:        authserver.Hosts{ServerURL: "", AuthenticationHostBaseURL: "", PlatformHosts: nil},
		StaffOrganization:              staff.Organization{},
		BillingTracker:                 nil,
		BillingRepository:              nil,
		StripeClient:                   nil,
		RedisClient:                    nil,
		PosthogClient:                  nil,
		FunctionsDeployer:              nil,
		FunctionsVersion:               "",
		RagService:                     nil,
		TelemetryLogger:                nil,
		MeterReadConn:                  nil,
		TelemetryRepo:                  nil,
		TriggersApp:                    nil,
		CacheAdapter:                   nil,
		IssuerMetadataRefresher:        nil,
		RemoteSessionAssertionSigner:   nil,
		Connections:                    nil,
		IssuerKeySweeper:               nil,
		OrganizationEncryptionSweeper:  nil,
		OrganizationEncryptionMigrator: nil,
		StartupSeeds:                   nil,
		EmailService:                   nil,
		AssistantsCore:                 nil,
		TemporalEnv:                    env,
		PIScanner:                      nil,
		AuditLogger:                    nil,
		WorkOSClient:                   workos.NewStubClient(),
		ProductFeatures:                nil,
		ClickhouseConn:                 nil,
		PluginPublisher:                nil,
		Publishers:                     nil,
		TrialEmailsService:             nil,
		TrialFixtureHandler:            nil,
		RiskFingerprinter:              risk.Fingerprinter{},
		DisableRiskRetroReconcile:      false,
		LLMAnalyzerEnabled:             false,
	}

	for _, o := range options {
		opts = &WorkerOptions{
			Transcripts:                    conv.Default(o.Transcripts, opts.Transcripts),
			FleetHealthCache:               conv.Default(o.FleetHealthCache, opts.FleetHealthCache),
			HookFleetMetrics:               conv.Default(o.HookFleetMetrics, opts.HookFleetMetrics),
			CatalogPromotions:              conv.Default(o.CatalogPromotions, opts.CatalogPromotions),
			MemoryEvals:                    conv.Default(o.MemoryEvals, opts.MemoryEvals),
			ChannelsMessageBodies:          conv.Default(o.ChannelsMessageBodies, opts.ChannelsMessageBodies),
			CatalogPromotionDeliveryPaused: o.CatalogPromotionDeliveryPaused || opts.CatalogPromotionDeliveryPaused,
			GuardianPolicy:                 conv.Default(o.GuardianPolicy, opts.GuardianPolicy),
			TunnelHTTPClient:               conv.Default(o.TunnelHTTPClient, opts.TunnelHTTPClient),
			DB:                             conv.Default(o.DB, opts.DB),
			EncryptionClient:               conv.Default(o.EncryptionClient, opts.EncryptionClient),
			ClientSecrets:                  conv.Default(o.ClientSecrets, opts.ClientSecrets),
			UpstreamTokens:                 conv.Default(o.UpstreamTokens, opts.UpstreamTokens),
			AIProviderKeys:                 conv.Default(o.AIProviderKeys, opts.AIProviderKeys),
			RunnerKeys:                     conv.Default(o.RunnerKeys, opts.RunnerKeys),
			DeviceIntegrationCredentials:   conv.Default(o.DeviceIntegrationCredentials, opts.DeviceIntegrationCredentials),
			SlackDirectoryCredentials:      conv.Default(o.SlackDirectoryCredentials, opts.SlackDirectoryCredentials),
			FeatureProvider:                conv.Default(o.FeatureProvider, opts.FeatureProvider),
			AssetStorage:                   conv.Default(o.AssetStorage, opts.AssetStorage),
			SlackClient:                    conv.Default(o.SlackClient, opts.SlackClient),
			SlackDirectoryTokenRefresher:   conv.Default(o.SlackDirectoryTokenRefresher, opts.SlackDirectoryTokenRefresher),
			ChatMessageWriter:              conv.Default(o.ChatMessageWriter, opts.ChatMessageWriter),
			OpenRouter:                     conv.Default(o.OpenRouter, opts.OpenRouter),
			OpenRouterSpend:                conv.Default(o.OpenRouterSpend, opts.OpenRouterSpend),
			ChatClient:                     conv.Default(o.ChatClient, opts.ChatClient),
			K8sClient:                      conv.Default(o.K8sClient, opts.K8sClient),
			ExpectedTargetCNAME:            conv.Default(o.ExpectedTargetCNAME, opts.ExpectedTargetCNAME),
			ExpectedARecords:               conv.DefaultSlice(o.ExpectedARecords, opts.ExpectedARecords),
			CustomDomainTargetSuffix:       conv.Default(o.CustomDomainTargetSuffix, opts.CustomDomainTargetSuffix),
			GitHubEvidenceToken:            conv.Default(o.GitHubEvidenceToken, opts.GitHubEvidenceToken),
			RemoteSessionRefreshPolicy:     conv.Default(o.RemoteSessionRefreshPolicy, opts.RemoteSessionRefreshPolicy),
			SiteURL:                        conv.Default(o.SiteURL, opts.SiteURL),
			ServerURL:                      conv.Default(o.ServerURL, opts.ServerURL),
			OrgHosts:                       conv.Default(o.OrgHosts, opts.OrgHosts),
			OrganizationIssuerHosts:        organizationIssuerHostsOr(o.OrganizationIssuerHosts, opts.OrganizationIssuerHosts),
			StaffOrganization:              conv.Default(o.StaffOrganization, opts.StaffOrganization),
			BillingTracker:                 conv.Default(o.BillingTracker, opts.BillingTracker),
			BillingRepository:              conv.Default(o.BillingRepository, opts.BillingRepository),
			StripeClient:                   conv.Default(o.StripeClient, opts.StripeClient),
			RedisClient:                    conv.Default(o.RedisClient, opts.RedisClient),
			PosthogClient:                  conv.Default(o.PosthogClient, opts.PosthogClient),
			FunctionsDeployer:              conv.Default(o.FunctionsDeployer, opts.FunctionsDeployer),
			FunctionsVersion:               conv.Default(o.FunctionsVersion, opts.FunctionsVersion),
			RagService:                     conv.Default(o.RagService, opts.RagService),
			MCPCatalog:                     conv.Default(o.MCPCatalog, opts.MCPCatalog),
			TelemetryLogger:                conv.Default(o.TelemetryLogger, opts.TelemetryLogger),
			MeterReadConn:                  conv.Default(o.MeterReadConn, opts.MeterReadConn),
			TelemetryRepo:                  conv.Default(o.TelemetryRepo, opts.TelemetryRepo),
			TriggersApp:                    conv.Default(o.TriggersApp, opts.TriggersApp),
			CacheAdapter:                   conv.Default(o.CacheAdapter, opts.CacheAdapter),
			IssuerMetadataRefresher:        conv.Default(o.IssuerMetadataRefresher, opts.IssuerMetadataRefresher),
			RemoteSessionAssertionSigner:   conv.Default(o.RemoteSessionAssertionSigner, opts.RemoteSessionAssertionSigner),
			Connections:                    conv.Default(o.Connections, opts.Connections),
			IssuerKeySweeper:               conv.Default(o.IssuerKeySweeper, opts.IssuerKeySweeper),
			OrganizationEncryptionSweeper:  conv.Default(o.OrganizationEncryptionSweeper, opts.OrganizationEncryptionSweeper),
			OrganizationEncryptionMigrator: conv.Default(o.OrganizationEncryptionMigrator, opts.OrganizationEncryptionMigrator),
			StartupSeeds:                   conv.DefaultSlice(o.StartupSeeds, opts.StartupSeeds),
			EmailService:                   conv.Default(o.EmailService, opts.EmailService),
			AssistantsCore:                 conv.Default(o.AssistantsCore, opts.AssistantsCore),
			TemporalEnv:                    conv.Default(o.TemporalEnv, opts.TemporalEnv),
			PIScanner:                      conv.Default(o.PIScanner, opts.PIScanner),
			AuditLogger:                    conv.Default(o.AuditLogger, opts.AuditLogger),
			WorkOSClient:                   conv.Default(o.WorkOSClient, opts.WorkOSClient),
			ProductFeatures:                conv.Default(o.ProductFeatures, opts.ProductFeatures),
			ClickhouseConn:                 conv.Default(o.ClickhouseConn, opts.ClickhouseConn),
			PluginPublisher:                conv.Default(o.PluginPublisher, opts.PluginPublisher),
			PublicationRequests:            conv.Default(o.PublicationRequests, opts.PublicationRequests),
			Publishers:                     conv.Default(o.Publishers, opts.Publishers),
			TrialEmailsService:             conv.Default(o.TrialEmailsService, opts.TrialEmailsService),
			TrialFixtureHandler: func() func(context.Context, string) (bool, error) {
				if o.TrialFixtureHandler != nil {
					return o.TrialFixtureHandler
				}
				return opts.TrialFixtureHandler
			}(),
			RiskFingerprinter:         defaultFingerprinter(o.RiskFingerprinter, opts.RiskFingerprinter),
			DisableRiskRetroReconcile: conv.Default(o.DisableRiskRetroReconcile, opts.DisableRiskRetroReconcile),
			LLMAnalyzerEnabled:        conv.Default(o.LLMAnalyzerEnabled, opts.LLMAnalyzerEnabled),
		}
	}

	workerInterceptors := newWorkerInterceptors()

	temporalWorker := worker.New(env.Client(), string(env.Queue()), worker.Options{
		Interceptors:      workerInterceptors,
		WorkerStopTimeout: workerStopTimeout,
	})

	riskWorker := worker.New(env.Client(), RiskAnalysisTaskQueue(env.Queue()), worker.Options{
		Interceptors:                       workerInterceptors,
		WorkerStopTimeout:                  workerStopTimeout,
		MaxConcurrentActivityExecutionSize: perPodAnalyzeBatchConcurrency,
	})

	aiUsageWorker := worker.New(env.Client(), AIUsagePollerTaskQueue(env.Queue()), worker.Options{
		Interceptors:                       workerInterceptors,
		WorkerStopTimeout:                  workerStopTimeout,
		MaxConcurrentActivityExecutionSize: perPodAIUsagePollerConcurrency,
	})

	skillEfficacyWorker := worker.New(env.Client(), SkillEfficacyTaskQueue(env.Queue()), worker.Options{
		Interceptors:                       workerInterceptors,
		WorkerStopTimeout:                  workerStopTimeout,
		MaxConcurrentActivityExecutionSize: perPodSkillEfficacyPublishConcurrency,
	})

	// The CEL engine is immutable + thread-safe; build one for this worker's
	// risk activities and pass it down. Construction is deterministic and only
	// fails on a malformed descriptor (a bug caught by tests), so log and carry
	// on rather than failing worker startup.
	celEng, celErr := celenv.New()
	if celErr != nil {
		logger.ErrorContext(context.Background(), "build CEL engine for risk activities", attr.SlogError(celErr))
	}

	judgeRateLimiter := openrouter.NewJudgeRateLimiter(ratelimit.NewRedisStore(opts.RedisClient))

	// Identity capture is best effort: without a policy the sweep stores no identity.
	idTokenVerifier := remotesessions.NoIDTokenVerifier()
	var remoteSessionEnricher *remotesessions.SessionEnricher
	if opts.GuardianPolicy != nil {
		if idTokenKeys, err := remotesessions.NewIDTokenKeyResolver(logger, opts.GuardianPolicy, meterProvider, ratelimit.NewRedisStore(opts.RedisClient)); err != nil {
			logger.ErrorContext(context.Background(), "build id token key resolver for the refresh sweep", attr.SlogError(err))
		} else {
			idTokenVerifier = remotesessions.NewIDTokenVerifier(idTokenKeys)
			remoteSessionEnricher = remotesessions.NewSessionEnricher(logger, opts.EncryptionClient, opts.GuardianPolicy, idTokenKeys,
				ratelimit.New(ratelimit.NewRedisStore(opts.RedisClient), "remote_session_enrichment", remotesessions.EnrichmentRate, ratelimit.WithMetrics(meterProvider)), opts.TunnelHTTPClient, opts.IssuerMetadataRefresher)
		}
	}

	// Workers wired without the process's seam (test workers) open AI
	// provider keys as a process without organization encryption.
	aiProviderKeys := opts.AIProviderKeys
	if aiProviderKeys == nil {
		aiProviderKeys = aiproviderkeys.WithoutOrganizationEncryption(logger, opts.DB, opts.EncryptionClient)
	}
	slackDirectoryCredentials := opts.SlackDirectoryCredentials
	if slackDirectoryCredentials == nil {
		slackDirectoryCredentials = slackcredentials.WithoutOrganizationEncryption(logger, opts.DB, opts.EncryptionClient)
	}

	activities := NewActivities(
		logger,
		tracerProvider,
		meterProvider,
		opts.GuardianPolicy,
		opts.TunnelHTTPClient,
		opts.DB,
		opts.EncryptionClient,
		opts.ClientSecrets,
		opts.UpstreamTokens,
		aiProviderKeys,
		opts.RunnerKeys,
		opts.DeviceIntegrationCredentials,
		opts.FeatureProvider,
		opts.AssetStorage,
		opts.SlackClient,
		opts.OpenRouter,
		opts.OpenRouterSpend,
		opts.ChatClient,
		opts.K8sClient,
		opts.ExpectedTargetCNAME,
		opts.ExpectedARecords,
		opts.CustomDomainTargetSuffix,
		opts.SiteURL,
		opts.OrgHosts,
		opts.OrganizationIssuerHosts,
		opts.BillingTracker,
		opts.BillingRepository,
		opts.StripeClient,
		opts.PosthogClient,
		opts.FunctionsDeployer,
		opts.FunctionsVersion,
		opts.RagService,
		opts.MCPCatalog,
		opts.TemporalEnv,
		opts.TelemetryLogger,
		opts.ClickhouseConn,
		opts.MeterReadConn,
		opts.TelemetryRepo,
		opts.TriggersApp,
		opts.CacheAdapter,
		opts.EmailService,
		opts.AssistantsCore,
		opts.PIScanner,
		opts.AuditLogger,
		opts.WorkOSClient,
		opts.ProductFeatures,
		opts.PluginPublisher,
		opts.ChatMessageWriter,
		opts.Publishers,
		celEng,
		judgeRateLimiter,
		opts.TrialEmailsService,
		opts.TrialFixtureHandler,
		opts.GitHubEvidenceToken,
		opts.RiskFingerprinter,
		opts.DisableRiskRetroReconcile,
		opts.LLMAnalyzerEnabled,
		idTokenVerifier,
		opts.IssuerMetadataRefresher,
		remoteSessionEnricher,
		opts.RemoteSessionAssertionSigner,
		opts.Connections,
		opts.StartupSeeds,
		signInEpochs(opts.RedisClient),
		opts.ServerURL,
		opts.StaffOrganization,
		opts.Transcripts,
		opts.RemoteSessionRefreshPolicy,
	)
	activities.memoryEvalRunner = opts.MemoryEvals
	registerChatTranscriptBackfill(temporalWorker, transcriptbackfill.NewSealer(logger, tracerProvider, opts.DB, opts.Transcripts, chatTranscriptBackfillSpeedLimit(opts.RedisClient)))
	activities.channelsMessageBodies = opts.ChannelsMessageBodies

	if opts.FleetHealthCache != nil {
		temporalWorker.RegisterActivityWithOptions(opts.FleetHealthCache.Refresh, activity.RegisterOptions{Name: fleetHealthCacheActivity})
		temporalWorker.RegisterWorkflow(FleetHealthCacheWorkflow)
	}

	if opts.DB != nil {
		temporalWorker.RegisterActivityWithOptions(newHooksRolloutStageAdvancer(logger, opts.DB).Advance, activity.RegisterOptions{Name: hooksRolloutStagesActivity})
		temporalWorker.RegisterWorkflow(HooksRolloutStagesWorkflow)
	}

	if opts.HookFleetMetrics != nil {
		temporalWorker.RegisterActivityWithOptions(opts.HookFleetMetrics.Emit, activity.RegisterOptions{Name: hookFleetMetricsActivity})
		temporalWorker.RegisterWorkflow(HookFleetMetricsWorkflow)
	}

	temporalWorker.RegisterActivity(activities.ProcessDeployment)
	temporalWorker.RegisterActivity(activities.TransitionDeployment)
	temporalWorker.RegisterActivity(activities.CompleteDeploymentWithExpectedActive)
	temporalWorker.RegisterActivity(activities.ProvisionFunctionsAccess)
	temporalWorker.RegisterActivity(activities.DeployFunctionRunners)
	temporalWorker.RegisterActivity(activities.ReapFlyApps)
	temporalWorker.RegisterActivity(activities.RefreshOpenRouterKey)
	temporalWorker.RegisterActivity(activities.SetOpenRouterSpendCap)
	temporalWorker.RegisterActivity(activities.ReconcilePaygOpenRouterChatKey)
	temporalWorker.RegisterActivity(activities.ReconcileEnterpriseTrialConversionKeys)
	adminReconciler := openrouterkeys.NewAdminReconciliationExecutor(logger, opts.DB, opts.OpenRouter)
	adminReconciliationActivities := NewOpenRouterAdminReconciliationActivities(logger, adminReconciler)
	temporalWorker.RegisterActivityWithOptions(adminReconciliationActivities.CaptureCursor, activity.RegisterOptions{Name: OpenRouterAdminCaptureCursorActivityName})
	temporalWorker.RegisterActivityWithOptions(adminReconciliationActivities.Reconcile, activity.RegisterOptions{Name: OpenRouterAdminReconcileActivityName})
	issuerKeySweep := NewInternalSessionIssuerKeySweepActivities(logger, meterProvider, opts.IssuerKeySweeper)
	temporalWorker.RegisterActivityWithOptions(issuerKeySweep.Sweep, activity.RegisterOptions{Name: InternalSessionIssuerKeySweepActivityName})
	organizationEncryptionSweep := NewOrganizationEncryptionSweepActivities(logger, opts.OrganizationEncryptionSweeper)
	temporalWorker.RegisterActivityWithOptions(organizationEncryptionSweep.Sweep, activity.RegisterOptions{Name: OrganizationEncryptionSweepActivityName})
	remoteSessionRevokeRetrySweep := NewRemoteSessionRevokeRetrySweepActivities(logger, newRemoteSessionRevokeRetrier(logger, tracerProvider, meterProvider, opts))
	temporalWorker.RegisterActivityWithOptions(remoteSessionRevokeRetrySweep.Sweep, activity.RegisterOptions{Name: RemoteSessionRevokeRetrySweepActivityName})
	organizationEncryptionBackfill := NewOrganizationEncryptionBackfillActivities(logger, opts.OrganizationEncryptionMigrator)
	temporalWorker.RegisterActivityWithOptions(organizationEncryptionBackfill.Backfill, activity.RegisterOptions{Name: OrganizationEncryptionBackfillActivityName})
	temporalWorker.RegisterActivityWithOptions(organizationEncryptionBackfill.BackfillOrganization, activity.RegisterOptions{Name: OrganizationEncryptionBackfillOrganizationActivityName})
	temporalWorker.RegisterActivity(activities.VerifyCustomDomain)
	temporalWorker.RegisterActivity(activities.VerifyCustomDomainV2)
	temporalWorker.RegisterActivity(activities.ExpirePendingCustomDomain)
	temporalWorker.RegisterActivity(activities.CustomDomainIngress)
	temporalWorker.RegisterActivity(activities.ReconcileCustomDomain)
	temporalWorker.RegisterActivity(activities.SignalCustomDomainReconcile)
	temporalWorker.RegisterActivity(activities.ListCustomDomainsForHealthCheck)
	temporalWorker.RegisterActivity(activities.CheckCustomDomainHealth)
	temporalWorker.RegisterActivity(activities.NotifyCustomDomainUnhealthy)
	temporalWorker.RegisterActivity(activities.FindOrphanCustomDomainResources)
	temporalWorker.RegisterActivity(activities.SweepLegacyCustomDomainResources)
	temporalWorker.RegisterActivity(activities.CollectOpenRouterCreditsMetrics)
	temporalWorker.RegisterActivity(activities.CollectOpenRouterDailySpend)
	temporalWorker.RegisterActivity(activities.SettleStripeInvoiceAllocations)
	temporalWorker.RegisterActivity(activities.CompareOpenRouterUsageLedger)
	temporalWorker.RegisterActivity(activities.FireOpenRouterCreditsMetrics)
	temporalWorker.RegisterActivity(activities.MaybeSendOpenRouterCreditsAlerts)
	temporalWorker.RegisterActivity(activities.CollectPlatformUsageMetrics)
	temporalWorker.RegisterActivity(activities.FirePlatformUsageMetrics)
	temporalWorker.RegisterActivity(activities.GetAIIntegrationsCandidates)
	temporalWorker.RegisterActivity(activities.GetDeviceIntegrationSyncCandidates)
	temporalWorker.RegisterActivity(activities.RunDeviceIntegrationSync)
	temporalWorker.RegisterActivity(activities.GetOktaApplicationSyncCandidates)
	temporalWorker.RegisterActivity(activities.RunOktaApplicationSync)
	temporalWorker.RegisterActivity(activities.FinalizeOktaApplicationSync)
	temporalWorker.RegisterActivity(activities.ListWeeklyUsageSummaryTargets)
	temporalWorker.RegisterActivity(activities.SendWeeklyUsageSummary)
	temporalWorker.RegisterActivity(activities.ValidateDeployment)
	temporalWorker.RegisterActivity(activities.GenerateToolsetEmbeddings)
	temporalWorker.RegisterActivity(activities.ListProjectsForToolsetIndexing)
	temporalWorker.RegisterActivity(activities.ListToolsetsForIndexing)
	temporalWorker.RegisterActivity(activities.GenerateChatTitle)
	temporalWorker.RegisterActivity(activities.BuildMemoryDigests)
	temporalWorker.RegisterActivity(activities.InvalidateMemoryDigests)
	temporalWorker.RegisterActivity(activities.SyncIdentityMap)
	temporalWorker.RegisterActivity(activities.SyncTenantDimensions)
	temporalWorker.RegisterActivity(activities.PromoteStagedTelemetry)
	temporalWorker.RegisterActivity(activities.ListStagedTelemetryProjects)
	temporalWorker.RegisterActivity(activities.PlanMCPConnectionOutcomeDays)
	temporalWorker.RegisterActivity(activities.BuildMCPConnectionOutcomesDay)
	temporalWorker.RegisterActivity(activities.ReportMCPConnectionProblems)
	temporalWorker.RegisterActivity(activities.SegmentChat)
	temporalWorker.RegisterActivity(activities.DeleteChatResolutions)
	temporalWorker.RegisterActivity(activities.AnalyzeSegment)
	temporalWorker.RegisterActivity(activities.GetUserFeedbackForChat)
	// Trigger related activities
	temporalWorker.RegisterActivity(activities.DispatchTrigger)
	temporalWorker.RegisterActivity(activities.ProcessScheduledTrigger)
	temporalWorker.RegisterActivity(activities.MarkTriggerFired)
	temporalWorker.RegisterActivity(activities.FinalizeFailedWake)
	// Risk analysis activities — AnalyzeBatch on the dedicated worker.
	temporalWorker.RegisterActivity(activities.FetchUnanalyzedMessages)
	temporalWorker.RegisterActivity(activities.MarkMessagesAnalyzed)
	temporalWorker.RegisterActivity(activities.ReconcileExclusion)
	temporalWorker.RegisterActivity(activities.ReconcileSkillObservations)
	temporalWorker.RegisterActivity(activities.SyncSkillSessionVersions)
	temporalWorker.RegisterActivity(activities.ListProjectsWithPendingSkillObservations)
	temporalWorker.RegisterActivity(activities.CleanRiskPolicyResults)
	riskWorker.RegisterActivity(activities.AnalyzeBatch)
	// Assistant activities
	temporalWorker.RegisterActivity(activities.AdmitAssistantThreads)
	temporalWorker.RegisterActivity(activities.ProcessAssistantThread)
	temporalWorker.RegisterActivity(activities.ExpireAssistantThreadRuntime)
	temporalWorker.RegisterActivity(activities.ReapStuckAssistantRuntimes)
	temporalWorker.RegisterActivity(activities.ReapInactiveAssistantRuntimes)
	temporalWorker.RegisterActivity(activities.ReapStoppedAssistantRuntimes)
	temporalWorker.RegisterActivity(activities.RecycleAssistantRuntimeImages)
	temporalWorker.RegisterActivity(activities.ApplyStartupSeed)
	temporalWorker.RegisterActivity(activities.ReapSoftDeletedAssistantMemories)
	temporalWorker.RegisterActivity(activities.SignalAssistantCoordinator)
	temporalWorker.RegisterActivity(activities.SignalAssistantThread)
	temporalWorker.RegisterActivity(activities.CancelAssistantsSubscription)
	// WorkOS sync activities
	temporalWorker.RegisterActivity(activities.ProcessWorkOSOrganizationEvents)
	temporalWorker.RegisterActivity(activities.SweepSignInRevocations)
	temporalWorker.RegisterActivity(activities.ProcessWorkOSGlobalRoleEvents)
	temporalWorker.RegisterActivity(activities.ProcessWorkOSUserEvents)
	// Killswitch maintenance activities
	temporalWorker.RegisterActivity(activities.RecordDueKillswitchExpiries)
	temporalWorker.RegisterActivity(activities.CleanupExpiredKillswitchOperations)
	temporalWorker.RegisterActivity(activities.CleanupTrustedDelegationCredentials)
	temporalWorker.RegisterActivity(activities.CleanupChannelsHistory)
	temporalWorker.RegisterActivity(activities.CleanupMCPFindingEvidence)
	temporalWorker.RegisterActivity(activities.ReapStalePluginAPIKeys)
	temporalWorker.RegisterActivity(activities.RevokeIdleAPIKeys)
	temporalWorker.RegisterActivity(activities.SweepDirectoryReviews)
	temporalWorker.RegisterActivity(activities.ExpireStaleDevices)
	temporalWorker.RegisterActivity(activities.SendDirectoryReviewEmails)
	temporalWorker.RegisterActivity(activities.SendLeakedAPIKeyEmail)
	// Publish outbox relay activities
	temporalWorker.RegisterActivity(activities.DrainPublishOutbox)
	temporalWorker.RegisterActivity(activities.GCPublishOutboxDeadLetters)
	temporalWorker.RegisterActivity(activities.GCExpiredPlatformMCPReceipts)
	// Plugin publishing activities
	temporalWorker.RegisterActivity(activities.ListPluginPublishCandidates)
	temporalWorker.RegisterActivity(activities.RepairOrphanedAPIKeyCreators)
	temporalWorker.RegisterActivity(activities.PublishPluginProject)
	// Spend rule evaluation activities
	temporalWorker.RegisterActivity(activities.ReassertSessionQuarantines)
	temporalWorker.RegisterActivity(activities.ListSpendRuleOrgs)
	temporalWorker.RegisterActivity(activities.EvaluateOrgSpendRules)
	temporalWorker.RegisterActivity(activities.RefreshSpendRuleActor)
	// Pre-emptive remote session refresh activities
	temporalWorker.RegisterActivity(activities.ClaimDueRemoteSessionRefreshCandidates)
	temporalWorker.RegisterActivity(activities.RefreshRemoteSession)
	// Trial expiry activities
	temporalWorker.RegisterActivity(activities.ListExpiredTrials)
	temporalWorker.RegisterActivity(activities.DemoteExpiredTrial)
	temporalWorker.RegisterActivity(activities.RunMcpResearch)
	temporalWorker.RegisterActivity(activities.MarkMcpResearchInterrupted)
	temporalWorker.RegisterActivity(activities.RunMemoryEval)
	temporalWorker.RegisterActivity(activities.MarkMemoryEvalInterrupted)
	temporalWorker.RegisterActivity(activities.SendTrialLifecycleEmail)
	temporalWorker.RegisterActivity(activities.ResolveTrialEndingReminder)
	temporalWorker.RegisterActivity(activities.SendTrialEndingSoonEmail)
	temporalWorker.RegisterActivity(activities.SendAccessPausedEmail)
	temporalWorker.RegisterActivity(activities.SendPaygActivatedEmail)
	// Skill efficacy activities — the database steps run on the main queue and
	// only the judged publication goes to the dedicated worker.
	temporalWorker.RegisterActivity(activities.skillEfficacyScorer.EnqueueSkillEfficacyPage)
	temporalWorker.RegisterActivity(activities.skillEfficacyScorer.ReserveSkillEfficacyEvaluations)
	temporalWorker.RegisterActivity(activities.skillEfficacyScorer.LoadReservedSkillEfficacyEvaluations)
	temporalWorker.RegisterActivity(activities.skillEfficacyScorer.ListSkillEfficacyProjects)
	temporalWorker.RegisterActivity(activities.skillEfficacyScorer.ResetStaleSkillEfficacyReservations)
	temporalWorker.RegisterActivity(activities.skillEfficacyScorer.SignalSkillEfficacyCoordinator)
	skillEfficacyWorker.RegisterActivity(activities.skillEfficacyScorer.PublishSkillEfficacyBatch)
	// Chat analysis activities — same split as skill efficacy: database steps on
	// the main queue, the judged publication on the shared judged-publication
	// worker so one per-pod cap bounds both pipelines' model conversations.
	temporalWorker.RegisterActivity(activities.chatAnalysisScorer.EnqueueChatAnalysisPage)
	temporalWorker.RegisterActivity(activities.chatAnalysisScorer.ReserveChatAnalysisEvaluations)
	temporalWorker.RegisterActivity(activities.chatAnalysisScorer.LoadReservedChatAnalysisEvaluations)
	temporalWorker.RegisterActivity(activities.chatAnalysisScorer.ListChatAnalysisProjects)
	temporalWorker.RegisterActivity(activities.chatAnalysisScorer.ResetStaleChatAnalysisReservations)
	temporalWorker.RegisterActivity(activities.chatAnalysisScorer.SignalChatAnalysisCoordinator)
	skillEfficacyWorker.RegisterActivity(activities.chatAnalysisScorer.PublishChatAnalysisBatch)
	if activities.skillSuggestionAnalyzer != nil {
		temporalWorker.RegisterActivity(activities.skillSuggestionAnalyzer.ListSkillSuggestionProjects)
		temporalWorker.RegisterActivity(activities.skillSuggestionAnalyzer.ListRecentlyActiveSuggestionSkills)
		temporalWorker.RegisterActivity(activities.skillSuggestionAnalyzer.SignalSkillSuggestions)
		skillEfficacyWorker.RegisterActivity(activities.skillSuggestionAnalyzer.AnalyzeSkillSuggestion)
		temporalWorker.RegisterWorkflow(SkillSuggestionWorkflow)
		temporalWorker.RegisterWorkflow(SkillSuggestionAnalysisWorkflow)
		temporalWorker.RegisterWorkflow(SkillSuggestionSweepWorkflow)
	}

	// AI integration usage syncing runs on its own worker and task queue.
	aiUsageWorker.RegisterActivity(activities.PollAIData)
	// Legacy alias for workflow histories started before the
	// PollAIUsage -> PollAIData rename. Remove once drained.
	aiUsageWorker.RegisterActivityWithOptions(activities.PollAIData, activity.RegisterOptions{
		Name: "PollAIUsage",
	})

	temporalWorker.RegisterWorkflow(ProcessDeploymentWorkflow)
	temporalWorker.RegisterWorkflow(ProcessGuardedDeploymentWorkflow)
	temporalWorker.RegisterWorkflow(FunctionsReaperWorkflow)
	temporalWorker.RegisterWorkflow(OpenrouterKeyRefreshWorkflow)
	temporalWorker.RegisterWorkflow(OpenRouterSpendCapWorkflow)
	temporalWorker.RegisterWorkflow(AdminOpenRouterSpendCapWorkflow)
	temporalWorker.RegisterWorkflow(PaygOpenRouterChatKeyReconcileWorkflow)
	temporalWorker.RegisterWorkflow(EnterpriseTrialConversionKeyReconcileWorkflow)
	temporalWorker.RegisterWorkflow(CustomDomainRegistrationWorkflow)
	temporalWorker.RegisterWorkflow(CustomDomainDeletionWorkflow)
	temporalWorker.RegisterWorkflow(CustomDomainUpdateWorkflow)
	temporalWorker.RegisterWorkflow(CustomDomainReconcileWorkflow)
	temporalWorker.RegisterWorkflow(CustomDomainHealthCheckWorkflow)
	temporalWorker.RegisterWorkflow(CustomDomainUnhealthyNotifyWorkflow)
	temporalWorker.RegisterWorkflow(CustomDomainHealthSweepWorkflow)
	temporalWorker.RegisterWorkflow(CollectOpenRouterCreditsMetricsWorkflow)
	temporalWorker.RegisterWorkflow(CollectOpenRouterDailySpendWorkflow)
	temporalWorker.RegisterWorkflow(CollectPlatformUsageMetricsWorkflow)
	temporalWorker.RegisterWorkflow(AIUsagePollerCoordinatorWorkflow)
	temporalWorker.RegisterWorkflow(DeviceIntegrationSyncCoordinatorWorkflow)
	temporalWorker.RegisterWorkflow(DeviceIntegrationSyncWorkflow)
	temporalWorker.RegisterWorkflow(SlackDirectorySyncWorkflow)
	temporalWorker.RegisterWorkflow(SlackDirectorySweepWorkflow)
	if opts.DB != nil && opts.EncryptionClient != nil && opts.GuardianPolicy != nil {
		slackDirectory := newSlackDirectoryActivities(opts.DB, slackDirectoryCredentials, opts.GuardianPolicy.PooledClient(), opts.SlackDirectoryTokenRefresher)
		temporalWorker.RegisterActivity(slackDirectory.SyncSlackDirectory)
		temporalWorker.RegisterActivity(slackDirectory.ListDueSlackDirectories)
		if opts.ServerURL != nil {
			approvals := approval.NewService(logger, opts.DB, opts.ServerURL, opts.AuditLogger, opts.RiskFingerprinter)
			cards := slackapproval.NewCards(opts.DB, approvals, opts.OrgHosts)
			notifier := slackapproval.NewNotifier(logger, cards, slackDirectory.sync, slackapi.NewClient("", opts.GuardianPolicy.PooledClient()))
			riskApprovalSlack := &riskApprovalSlackActivities{logger: logger, notifier: notifier}
			temporalWorker.RegisterActivity(riskApprovalSlack.NotifyRiskApprovalApprovers)
			temporalWorker.RegisterActivity(riskApprovalSlack.FinishRiskApprovalCards)
		}
		requestNotifier := slackrequests.NewNotifier(logger, slackrequests.NewCards(opts.DB, opts.OrgHosts), slackDirectory.sync, slackapi.NewClient("", opts.GuardianPolicy.PooledClient()))
		accessRequestSlack := &accessRequestSlackActivities{logger: logger, notifier: requestNotifier}
		temporalWorker.RegisterActivity(accessRequestSlack.NotifyAccessRequestAdmins)
		temporalWorker.RegisterActivity(accessRequestSlack.FinishAccessRequestCards)
	}
	temporalWorker.RegisterWorkflow(RiskApprovalSlackWorkflow)
	temporalWorker.RegisterWorkflow(AccessRequestSlackWorkflow)
	temporalWorker.RegisterWorkflow(OktaApplicationSyncCoordinatorWorkflow)
	temporalWorker.RegisterWorkflow(OktaApplicationSyncWorkflow)
	temporalWorker.RegisterWorkflow(InternalSessionIssuerKeySweepWorkflow)
	temporalWorker.RegisterWorkflow(OrganizationEncryptionSweepWorkflow)
	temporalWorker.RegisterWorkflow(OrganizationEncryptionBackfillWorkflow)
	temporalWorker.RegisterWorkflow(OrganizationEncryptionBackfillOrganizationWorkflow)
	temporalWorker.RegisterWorkflow(AIUsagePollerWorkflow)
	temporalWorker.RegisterWorkflow(WeeklyUsageSummaryWorkflow)
	temporalWorker.RegisterWorkflow(IndexToolsetWorkflow)
	temporalWorker.RegisterWorkflow(IndexToolsetSweepWorkflow)
	if opts.CatalogPromotions != nil {
		temporalWorker.RegisterWorkflow(CatalogPromotionWorkflow)
		temporalWorker.RegisterWorkflow(CatalogPromotionDeliveryWorkflow)
		temporalWorker.RegisterWorkflow(CatalogPromotionReviewWorkflow)
		promotionActivities := &catalogPromotionActivities{jobs: opts.CatalogPromotions, deliveryPaused: opts.CatalogPromotionDeliveryPaused, now: time.Now}
		temporalWorker.RegisterActivityWithOptions(promotionActivities.reviewBatch, activity.RegisterOptions{Name: catalogPromotionReviewBatchActivity})
		temporalWorker.RegisterActivityWithOptions(promotionActivities.discover, activity.RegisterOptions{Name: catalogPromotionDiscoverActivity})
		temporalWorker.RegisterActivityWithOptions(promotionActivities.dispatch, activity.RegisterOptions{Name: catalogPromotionDispatchActivity})
	}
	temporalWorker.RegisterWorkflow(GenerateChatTitleWorkflow)
	temporalWorker.RegisterWorkflow(MemoryDigestsWorkflow)
	temporalWorker.RegisterWorkflow(SyncIdentityMapWorkflow)
	temporalWorker.RegisterWorkflow(SyncTenantDimensionsWorkflow)
	temporalWorker.RegisterWorkflow(PromoteStagedTelemetryWorkflow)
	temporalWorker.RegisterWorkflow(StagedTelemetrySweepWorkflow)
	temporalWorker.RegisterWorkflow(MCPConnectionOutcomesSweepWorkflow)
	temporalWorker.RegisterWorkflow(MCPConnectionOutcomesDayWorkflow)
	temporalWorker.RegisterWorkflow(MCPConnectionProblemAlertsWorkflow)
	temporalWorker.RegisterWorkflow(AnalyzeChatResolutionsWorkflow)
	temporalWorker.RegisterWorkflow(DelayedChatResolutionAnalysisWorkflow)
	// Trigger workflows
	temporalWorker.RegisterWorkflow(TriggerCronWorkflow)
	temporalWorker.RegisterWorkflow(TriggerDispatchWorkflow)
	temporalWorker.RegisterWorkflow(TriggerWakeWorkflow)
	// Risk analysis coordinator workflow
	temporalWorker.RegisterWorkflow(RiskAnalysisCoordinatorWorkflow)
	// Retire per-policy executions created before the coordinator migration.
	temporalWorker.RegisterWorkflowWithOptions(legacyDrainRiskAnalysisWorkflow, workflow.RegisterOptions{
		Name:                          legacyDrainRiskAnalysisWorkflowName,
		DisableAlreadyRegisteredCheck: false,
	})
	temporalWorker.RegisterWorkflow(RiskExclusionReconcileWorkflow)
	temporalWorker.RegisterWorkflow(ReconcileSkillObservationsWorkflow)
	temporalWorker.RegisterWorkflow(SkillObservationReconciliationSweepWorkflow)
	temporalWorker.RegisterWorkflow(RiskPolicyCleanupWorkflow)
	temporalWorker.RegisterWorkflow(AssistantCoordinatorWorkflow)
	temporalWorker.RegisterWorkflow(AssistantThreadWorkflow)
	temporalWorker.RegisterWorkflow(AssistantReaperWorkflow)
	temporalWorker.RegisterWorkflow(AssistantRuntimeJanitorWorkflow)
	temporalWorker.RegisterWorkflow(AssistantRuntimeImageRecycleWorkflow)
	temporalWorker.RegisterWorkflow(AssistantMemoriesReaperWorkflow)
	// WorkOS sync workflows
	temporalWorker.RegisterWorkflow(ProcessWorkOSOrganizationEventsWorkflow)
	temporalWorker.RegisterWorkflow(ProcessWorkOSOrganizationEventsWorkflowDebounced)
	temporalWorker.RegisterWorkflow(ProcessWorkOSGlobalRoleEventsWorkflow)
	temporalWorker.RegisterWorkflow(ProcessWorkOSGlobalRoleEventsWorkflowDebounced)
	temporalWorker.RegisterWorkflow(ProcessWorkOSUserEventsWorkflow)
	temporalWorker.RegisterWorkflow(ProcessWorkOSUserEventsWorkflowDebounced)
	// Assistants signup followups
	temporalWorker.RegisterWorkflow(CancelAssistantsSubscriptionWorkflow)
	// Killswitch expiry history and receipt retention
	temporalWorker.RegisterWorkflow(KillswitchMaintenanceWorkflow)
	temporalWorker.RegisterWorkflow(TrustedDelegationCleanupWorkflow)
	temporalWorker.RegisterWorkflow(ChannelsRetentionWorkflow)
	temporalWorker.RegisterWorkflow(MCPFindingEvidenceCleanupWorkflow)
	temporalWorker.RegisterWorkflow(PluginAPIKeyReapWorkflow)
	temporalWorker.RegisterWorkflow(IdleAPIKeyRevocationWorkflow)
	temporalWorker.RegisterWorkflow(DirectoryReviewSweepWorkflow)
	temporalWorker.RegisterWorkflow(DeviceExpirySweepWorkflow)
	temporalWorker.RegisterWorkflow(DirectoryReviewEmailsWorkflow)
	temporalWorker.RegisterWorkflow(LeakedAPIKeyEmailWorkflow)
	// Publish outbox -> Pub/Sub workflow and dead letter GC
	temporalWorker.RegisterWorkflow(PublishOutboxWorkflow)
	temporalWorker.RegisterWorkflow(PublishOutboxGCWorkflow)
	temporalWorker.RegisterWorkflow(PlatformMCPReceiptGCWorkflow)
	temporalWorker.RegisterWorkflow(SignInRevocationSweepWorkflow)
	temporalWorker.RegisterWorkflow(RemoteSessionRevokeRetrySweepWorkflow)
	temporalWorker.RegisterWorkflow(PluginGeneratorRolloutWorkflow)
	temporalWorker.RegisterWorkflow(PluginPublishWorkflow)
	temporalWorker.RegisterWorkflow(PluginPublishWorkflowDebounced)
	// Deprecated: superseded by PluginPublishWorkflowDebounced. Kept registered
	// for one release so executions in flight across the deploy can finish;
	// nothing starts it any more. Safe to delete once none are running.
	temporalWorker.RegisterWorkflow(PluginInitialPublishWorkflow)
	// Spend rule evaluation workflows
	temporalWorker.RegisterWorkflow(SessionQuarantineReassertWorkflow)
	temporalWorker.RegisterWorkflow(SpendRuleEvaluationWorkflow)
	temporalWorker.RegisterWorkflow(SpendRuleOrgEvaluationWorkflow)
	temporalWorker.RegisterWorkflow(SpendRuleOrgEvaluationWorkflowDebounced)
	temporalWorker.RegisterWorkflow(SpendRuleActorEvaluationWorkflow)
	temporalWorker.RegisterWorkflow(SpendRuleActorEvaluationWorkflowDebounced)
	// Skill efficacy workflows
	temporalWorker.RegisterWorkflow(SkillEfficacyCoordinatorWorkflow)
	temporalWorker.RegisterWorkflow(SkillEfficacySweepWorkflow)
	// Chat analysis workflows
	temporalWorker.RegisterWorkflow(McpResearchWorkflow)
	temporalWorker.RegisterWorkflow(MemoryEvalRunWorkflow)
	temporalWorker.RegisterWorkflow(ChatAnalysisCoordinatorWorkflow)
	temporalWorker.RegisterWorkflow(ChatAnalysisSweepWorkflow)
	// Pre-emptive remote session refresh workflows
	temporalWorker.RegisterWorkflow(RemoteSessionRefreshWorkflow)
	// Trial expiry workflows
	temporalWorker.RegisterWorkflow(DemoteExpiredTrialsWorkflow)
	temporalWorker.RegisterWorkflow(StartupSeedWorkflow)
	temporalWorker.RegisterWorkflow(TrialLifecycleEmailWorkflow)
	temporalWorker.RegisterWorkflow(AccessPausedEmailWorkflow)
	temporalWorker.RegisterWorkflow(PaygActivatedEmailWorkflow)
	temporalWorker.RegisterWorkflow(OpenRouterAdminReconciliationWorkflow)

	return &Workers{
		main:                temporalWorker,
		riskAnalysis:        riskWorker,
		aiUsage:             aiUsageWorker,
		skillEfficacy:       skillEfficacyWorker,
		env:                 env,
		logger:              logger,
		opts:                opts,
		hasSkillSuggester:   activities.skillSuggestionAnalyzer != nil,
		networkIngressQueue: "",
	}
}

// registerSchedules installs the fleet's recurring Temporal schedules and the
// one-shot startup kicks that belong with them. Every schedule is best-effort:
// a failure is logged and the worker still comes up, because a missing sweep
// degrades a background pipeline rather than the request path.
func (w *Workers) registerSchedules(ctx context.Context) {
	env, logger, opts := w.env, w.logger, w.opts
	if w.networkIngressQueue != "" {
		if err := addNetworkIngressSweep(ctx, env); err != nil {
			logger.ErrorContext(ctx, "register network ingress sweep", attr.SlogError(err))
		}
	}

	// Schedules whose ID names the task queue: every worker owns its own copy.
	if err := AddSlackDirectorySweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add Slack directory sweep schedule", attr.SlogError(err))
	}

	if err := AddOktaApplicationSyncCoordinatorSchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add okta application sync schedule", attr.SlogError(err))
		}
	}

	if err := AddTrustedDelegationCleanupSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add trusted delegation cleanup schedule", attr.SlogError(err))
	}

	if err := AddChannelsRetentionSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add channels retention schedule", attr.SlogError(err))
	}

	if err := AddTenantDimensionsSyncSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add tenant dimension sync schedule", attr.SlogError(err))
	}

	if err := AddIndexToolsetSweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add index toolset sweep schedule", attr.SlogError(err))
	}

	// Each queue seeds its own database, so PR previews get the reference
	// data too. A run per seed version, not per start.
	if err := KickStartupSeeds(ctx, env, opts.StartupSeeds); err != nil {
		logger.ErrorContext(ctx, "failed to kick startup seeds", attr.SlogError(err))
	}

	// Everything below is registered under a fixed ID and belongs to the
	// shared queue. PR previews poll their own queue in the dev namespace; if
	// they registered these, each preview would re-point dev's schedule at its
	// own queue and dev's jobs would stop once that preview went away. Giving
	// previews their own copies instead would still collide with dev, because
	// the per-row workflows these sweeps start are keyed by database IDs and
	// preview databases are clones of dev's.
	if env.Queue() != sharedTaskQueue {
		logger.InfoContext(ctx, "skipping fleet-wide schedules on non-shared task queue")
		return
	}

	if opts.FleetHealthCache != nil {
		if err := addFleetHealthCacheSchedule(ctx, env); err != nil {
			logger.ErrorContext(ctx, "register fleet health cache schedule", attr.SlogError(err))
		}
	}

	if opts.DB != nil {
		go retryScheduleRegistration(ctx, logger, "hooks rollout stages", func(ctx context.Context) error {
			return addHooksRolloutStagesSchedule(ctx, env)
		}, time.Second, 5*time.Minute)
	}

	if opts.HookFleetMetrics != nil {
		if err := addHookFleetMetricsSchedule(ctx, env); err != nil {
			logger.ErrorContext(ctx, "register hook fleet metrics schedule", attr.SlogError(err))
		}
	}

	if opts.CatalogPromotions != nil {
		if err := addCatalogPromotionSchedule(ctx, env); err != nil {
			logger.ErrorContext(ctx, "register catalogue promotion schedule", attr.SlogError(err))
		}
	}

	// The sweep disables KMS versions. Preview databases clone dev's keys,
	// so only the shared queue may run it.
	if err := AddInternalSessionIssuerKeySweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add internal session issuer key sweep schedule", attr.SlogError(err))
	}

	// The sweep suspends organizations and disables managed KMS keys.
	// Preview databases clone dev's keys, so only the shared queue may run it.
	if err := AddOrganizationEncryptionSweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add organization encryption sweep schedule", attr.SlogError(err))
	}

	// The backfill seals values under organization keys and destroys
	// platform-key copies. Preview databases clone dev's keys, so only the
	// shared queue may run it hourly; previews can still start one
	// organization's run on demand.
	if err := AddOrganizationEncryptionBackfillSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add organization encryption backfill schedule", attr.SlogError(err))
	}

	if err := AddPlatformUsageMetricsSchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add platform usage metrics schedule", attr.SlogError(err))
		}
	}

	if err := AddOpenRouterCreditsMetricsSchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add openrouter credits metrics schedule", attr.SlogError(err))
		}
	}

	if err := AddOpenRouterDailySpendSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add openrouter daily spend schedule", attr.SlogError(err))
	}

	if err := AddDeviceIntegrationSyncCoordinatorSchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add device integration sync schedule", attr.SlogError(err))
		}
	}

	if err := AddAIUsagePollerCoordinatorSchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add ai integration usage polling schedule", attr.SlogError(err))
		}
	}

	if err := AddWeeklyUsageSummarySchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add weekly usage summary schedule", attr.SlogError(err))
		}
	}

	if err := AddMemoryDigestsSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add memory digests schedule", attr.SlogError(err))
	}

	// A deployment with the disabled runtime provider and no backend has no
	// runtime to reap, so its namespace never gets these schedules. One
	// switched to disabled keeps any it already has; the sweeps then return
	// without work.
	if opts.AssistantsCore == nil || opts.AssistantsCore.RuntimeHasBackends() {
		if err := AddAssistantReaperSchedule(ctx, env); err != nil {
			logger.ErrorContext(ctx, "failed to add assistant reaper schedule", attr.SlogError(err))
		}

		if err := AddAssistantRuntimeJanitorSchedule(ctx, env); err != nil {
			logger.ErrorContext(ctx, "failed to add assistant runtime janitor schedule", attr.SlogError(err))
		}
	}

	// One image recycle sweep per deployed runtime image: a new worker build
	// carries a new image ref, so kicking on startup is the deploy signal.
	// Best-effort — a failed kick just leaves runtimes to the lazy
	// per-admission recycle.
	if opts.AssistantsCore != nil {
		if imageRef := opts.AssistantsCore.RuntimeImageRef(); imageRef != "" {
			if err := KickAssistantRuntimeImageRecycle(ctx, env, imageRef); err != nil {
				logger.ErrorContext(ctx, "failed to kick assistant runtime image recycle", attr.SlogError(err))
			}
		}
	}

	if err := AddAssistantMemoriesReaperSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add assistant memories reaper schedule", attr.SlogError(err))
	}

	if err := AddMCPFindingEvidenceCleanupSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add MCP finding evidence cleanup schedule", attr.SlogError(err))
	}

	if err := AddPluginAPIKeyReapSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add plugin API key reaper schedule", attr.SlogError(err))
	}

	if err := AddIdleAPIKeyRevocationSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add idle API key revocation schedule", attr.SlogError(err))
	}

	if err := AddDirectoryReviewSweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add directory review sweep schedule", attr.SlogError(err))
	}

	if err := AddDeviceExpirySweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add device expiry sweep schedule", attr.SlogError(err))
	}

	if err := AddDirectoryReviewEmailsSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add directory review emails schedule", attr.SlogError(err))
	}

	if err := AddKillswitchMaintenanceSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add killswitch maintenance schedule", attr.SlogError(err))
	}

	if err := AddPublishOutboxSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add publish outbox schedule", attr.SlogError(err))
	}

	if err := AddPublishOutboxGCSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add publish outbox gc schedule", attr.SlogError(err))
	}

	if err := AddPlatformMCPReceiptGCSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add platform mcp receipt gc schedule", attr.SlogError(err))
	}

	if err := AddSignInRevocationSweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add sign-in revocation sweep schedule", attr.SlogError(err))
	}

	// The sweep revokes grants at real upstream providers. Preview databases
	// clone dev's removed grants, so only the shared queue may run it. Nothing
	// else drains the retries, so a failed registration is tried again.
	go retryScheduleRegistration(ctx, logger, "remote session revoke retry sweep", func(ctx context.Context) error {
		return AddRemoteSessionRevokeRetrySweepSchedule(ctx, env)
	}, time.Second, 5*time.Minute)

	if err := AddStagedTelemetrySweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add staged telemetry sweep schedule", attr.SlogError(err))
	}

	if err := AddMCPConnectionOutcomesSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add MCP connection outcomes schedule", attr.SlogError(err))
	}

	if err := AddMCPConnectionProblemAlertsSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add MCP connection problem alerts schedule", attr.SlogError(err))
	}

	if err := AddIdentityMapSyncSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add identity map sync schedule", attr.SlogError(err))
	}

	if err := AddSpendRuleEvaluationSchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add spend rule evaluation schedule", attr.SlogError(err))
		}
	}

	if err := AddSessionQuarantineReassertSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add session quarantine reassert schedule", attr.SlogError(err))
	}

	if err := AddSkillObservationReconciliationSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add skill observation reconciliation schedule", attr.SlogError(err))
	}

	if err := AddSkillEfficacySweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add skill efficacy sweep schedule", attr.SlogError(err))
	}

	if err := AddChatAnalysisSweepSchedule(ctx, env); err != nil {
		logger.ErrorContext(ctx, "failed to add chat analysis sweep schedule", attr.SlogError(err))
	}

	if err := AddRemoteSessionRefreshSchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add remote session refresh schedule", attr.SlogError(err))
		}
	}

	if err := AddTrialDemotionSchedule(ctx, env); err != nil {
		if !errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
			logger.ErrorContext(ctx, "failed to add trial demotion schedule", attr.SlogError(err))
		}
	}

	if w.hasSkillSuggester {
		if err := AddSkillSuggestionSweepSchedule(ctx, env); err != nil {
			logger.ErrorContext(ctx, "failed to add skill suggestion sweep schedule", attr.SlogError(err))
		}
	}

	if opts.DB != nil && opts.K8sClient != nil && (opts.ExpectedTargetCNAME != "" || len(opts.ExpectedARecords) > 0) {
		if err := AddCustomDomainHealthSchedule(ctx, env); err != nil {
			logger.ErrorContext(ctx, "failed to add custom domain health schedule", attr.SlogError(err))
		}
	}

	if opts.PluginPublisher != nil {
		if err := AddPluginGeneratorRolloutSchedule(ctx, env); err != nil {
			logger.ErrorContext(ctx, "failed to add plugin generator rollout schedule", attr.SlogError(err))
		}
	}
}

// Fleet-wide cap on in-flight AnalyzeBatch per worker pod — the only knob
// in the chain that doesn't multiply with N policies or N batches.
const perPodAnalyzeBatchConcurrency = 20

func RiskAnalysisTaskQueue(mainQueue tenv.TaskQueueName) string {
	return string(mainQueue) + "-risk-analysis"
}

const perPodAIUsagePollerConcurrency = 5

func AIUsagePollerTaskQueue(mainQueue tenv.TaskQueueName) string {
	return string(mainQueue) + "-ai-integration-usage"
}

// Fleet-wide cap on in-flight skill efficacy publications per worker pod. One
// publication judges a whole reserved batch sequentially, so this is the number
// of concurrent judge conversations a pod can hold open.
const perPodSkillEfficacyPublishConcurrency = 5

func SkillEfficacyTaskQueue(mainQueue tenv.TaskQueueName) string {
	return string(mainQueue) + "-skill-efficacy"
}

// Workers bundles the main and dedicated Temporal workers.
type Workers struct {
	main          worker.Worker
	riskAnalysis  worker.Worker
	aiUsage       worker.Worker
	skillEfficacy worker.Worker

	// Retained so Run can install the recurring schedules; see
	// registerSchedules.
	env                 *tenv.Environment
	logger              *slog.Logger
	opts                *WorkerOptions
	hasSkillSuggester   bool
	networkIngressQueue string
}

// Run registers the recurring schedules, starts every worker, then blocks
// until interruptCh receives and the workers have stopped.
func (w *Workers) Run(interruptCh <-chan any) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.registerSchedules(ctx)

	if err := w.Start(); err != nil {
		return err
	}
	<-interruptCh
	cancel()
	w.Stop()
	return nil
}

// Start starts all workers without blocking. Pair with Stop (used by tests).
//
// Unlike Run, this deliberately does not register the recurring schedules. A
// test builds a throwaway namespace per test case and only exercises the
// workflow it started; installing ~20 scheduler workflows in each of those
// namespaces made the shared dev server, not the code under test, the
// bottleneck.
func (w *Workers) Start() error {
	if err := w.main.Start(); err != nil {
		return fmt.Errorf("start main worker: %w", err)
	}
	if err := w.riskAnalysis.Start(); err != nil {
		w.main.Stop()
		return fmt.Errorf("start risk analysis worker: %w", err)
	}
	if err := w.aiUsage.Start(); err != nil {
		w.riskAnalysis.Stop()
		w.main.Stop()
		return fmt.Errorf("start ai integration usage worker: %w", err)
	}
	if err := w.skillEfficacy.Start(); err != nil {
		w.aiUsage.Stop()
		w.riskAnalysis.Stop()
		w.main.Stop()
		return fmt.Errorf("start skill efficacy worker: %w", err)
	}
	return nil
}

// Stop stops every worker at once. Each stop waits up to workerStopTimeout
// for its in-flight activities, so stopping them one after another would
// multiply that wait past the pod's termination budget.
func (w *Workers) Stop() {
	var wg sync.WaitGroup
	for _, stop := range []func(){w.skillEfficacy.Stop, w.aiUsage.Stop, w.riskAnalysis.Stop, w.main.Stop} {
		wg.Go(stop)
	}
	wg.Wait()
}

// signInEpochs lets the revocation sweep retry sign-out-everywhere epochs.
func signInEpochs(redisClient *redis.Client) signins.EpochRaiser {
	if redisClient == nil {
		return nil
	}
	return sessions.NewEpochStore(redisClient)
}

// chatTranscriptBackfillSpeedLimit is the speed limit staff set from the admin
// page. A worker without Redis keeps to the default.
func chatTranscriptBackfillSpeedLimit(redisClient *redis.Client) transcriptbackfill.SpeedLimitReader {
	if redisClient == nil {
		return transcriptbackfill.FixedSpeedLimit(transcriptbackfill.DefaultMessagesPerSecond)
	}
	return transcriptbackfill.NewSpeedLimit(redisClient)
}

// organizationIssuerHostsOr returns hosts, or def when hosts names no server.
// Hosts carries a slice, so conv.Default cannot compare it.
func organizationIssuerHostsOr(hosts, def authserver.Hosts) authserver.Hosts {
	if hosts.ServerURL == "" {
		return def
	}
	return hosts
}
