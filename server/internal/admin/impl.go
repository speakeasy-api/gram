package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	adminserver "github.com/speakeasy-api/gram/server/gen/http/admin/server"
	usagegen "github.com/speakeasy-api/gram/server/gen/usage"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/blobio"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/audit/securityevent"
	"github.com/speakeasy-api/gram/server/internal/auth/orgslug"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/catalogpromotion"
	"github.com/speakeasy-api/gram/server/internal/chat/analysis"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
	"github.com/speakeasy-api/gram/server/internal/chatanalysis"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	deploymentsrepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/hookversions"
	"github.com/speakeasy-api/gram/server/internal/keys"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/supporthandoff"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpauth"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
	"github.com/speakeasy-api/gram/server/internal/trials"
	trialsRepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usage"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

type Service struct {
	pluginRepositoryGitHub      *plugins.GitHubConfig
	pluginRepositoryGitHubLimit *ratelimit.Limiter

	catalogPromotion   *catalogpromotion.Service
	remoteMCPStaff     *remotemcp.Service
	providerHealth     *mcpconnectionattempts.ProviderHealth
	connectionProblems *enterpriseProblemsReader
	registry           *mcpregistry.Service
	remoteSessions     *remotesessions.Service

	// organizationIssuerHosts are the hosts the shared authorization server of
	// the first MCP sign-in of an organization created here is served on.
	organizationIssuerHosts authserver.Hosts

	assets           *assets.Service
	mcpSourceStorage blobio.Reader

	// gcpIdentity screens and verifies platform external credentials. Nil
	// leaves those methods unavailable.
	gcpIdentity *gcpauth.Identity

	// aiProductListLimit caps one AI client catalog list; zero means
	// maxListedAIProducts. Tests lower it to reach the truncated path.
	aiProductListLimit int

	// cimdCandidateListLimit caps one review queue list; zero means
	// maxListedCIMDClientCandidates. Tests lower it to reach the truncated path.
	cimdCandidateListLimit int

	// cimdInspector fetches and validates live client metadata documents for
	// approvals and re-checks. Nil leaves both unavailable.
	cimdInspector CIMDInspector

	tracerProvider       trace.TracerProvider
	tracer               trace.Tracer
	logger               *slog.Logger
	db                   *pgxpool.Pool
	verifier             *Verifier
	loginStates          cache.TypedCacheObject[LoginState]
	oidc                 *OIDCClient
	sessions             *SessionStore
	allowedOrigins       []string
	dashboardURL         *url.URL
	supportHandoffIssuer supportHandoffIssuer

	// mcpServerURL is the public Speakeasy server origin that platform-domain MCP
	// URLs are built on. Nil leaves those URLs out.
	mcpServerURL *url.URL

	// workosEnvironmentID scopes WorkOS dashboard links. Empty leaves them out.
	workosEnvironmentID string

	// newOrganizationDefaultHost is recorded as the default host of
	// organizations staff create. Null records none.
	newOrganizationDefaultHost pgtype.Text

	// organizationGroups mirrors the internal label to PostHog. Nil leaves it
	// unmirrored.
	organizationGroups OrganizationGroupIdentifier

	orgCreations *orgprovision.CreationRecorder

	// staffOrg is the deployment's Speakeasy staff organization, whose
	// OpenRouter keys bypass the tier credit limits.
	staffOrg staff.Organization

	// stripeDashboardBase roots Stripe dashboard links in the API key's mode.
	// Empty leaves them out.
	stripeDashboardBase string

	// workos creates organizations in the identity provider. Deployments with
	// no WorkOS configuration get orgprovision.Unavailable, whose failure
	// CreateOrganization reports rather than working around.
	workos orgprovision.WorkOSVerifiedDomainCreator

	openRouter           TrialKeyReviver
	openRouterSpendCap   OpenRouterSpendCapScheduler
	openRouterUsage      OpenRouterUsageReader
	productFeatures      *productfeatures.Client
	chatAnalysisSignaler analysis.Signaler
	// memoryEvalStarter starts team memory eval runs. Nil leaves
	// startMemoryEvalRun unavailable.
	memoryEvalStarter MemoryEvalRunStarter

	// chatTranscriptBackfills starts, reads and controls the chat transcript
	// backfill. Nil leaves those endpoints unavailable.
	chatTranscriptBackfills ChatTranscriptBackfills

	// chatTranscriptBackfillSpeed keeps the backfill's speed limit, which a
	// running backfill reads after every chunk.
	chatTranscriptBackfillSpeed ChatTranscriptBackfillSpeed

	// chatTranscriptKeys makes the keys that transcripts are sealed with. Nil
	// leaves changes of a project's transcript mode unavailable.
	chatTranscriptKeys ChatTranscriptKeys

	// projectRedeployer redeploys projects. Nil when this server has no
	// Temporal connection.
	projectRedeployer ProjectRedeployer

	// idleKeyRevocation previews and runs the idle API key revocation. Nil
	// leaves both unavailable.
	idleKeyRevocation *keys.IdleAPIKeyRevocation

	// idleKeyRevocationRunning is held while a run started on this server is
	// in progress, so staff cannot start a second one alongside it.
	idleKeyRevocationRunning sync.Mutex

	// assistantIdentities provisions assistant agent identities. Nil when this
	// server has no Speakeasy signing issuer configured.
	assistantIdentities *assistantidentity.Service

	audit *audit.Logger

	trial   trialemails.Notifier
	billing BillingOperations

	supportCoverage SupportCoverageReader
	mcpServerHealth MCPServerHealthReader

	// scopes reads and writes remote MCP server scope pins.
	scopes *remotemcp.StaffScopes
	// HookClientsCache shares snapshot storage with the nightly worker.
	*HookClientsCache

	hookFleet         HookFleetReader
	hookFleetVersions hookversions.Policy

	// customDomainTargetSuffix is the normalized parent DNS name of per-domain
	// CNAME targets. Empty leaves targets out of listCustomDomains.
	customDomainTargetSuffix string

	// customDomainLifecycle terminates pending registration workflows and
	// dispatches cleanup reconciliation when staff delete custom domains.
	// Nil allows deleting pending unverified claims without Kubernetes
	// resources, while verified or provisioned domains require it.
	customDomainLifecycle CustomDomainLifecycle

	// publicationRequests enqueues organization package refreshes when staff
	// delete a custom domain and cascade its attached MCP endpoints.
	publicationRequests plugins.PublicationRequests

	// orgEncryption reports and changes organization encryption transitions.
	// Nil leaves those methods unavailable.
	orgEncryption *OrganizationEncryption

	// applicationEncryption decrypts/encrypts customer application secrets
	// (such as environment entries and slack_app auth client headers) for
	// staff migrations. Nil leaves those migrations unavailable.
	applicationEncryption *encryption.Client
}

type BillingOperations interface {
	GetPaygBillingSummaryForOrganization(context.Context, string) (*usage.PaygBillingSummary, error)
	GetMeterUsageForOrganization(context.Context, string, *usagegen.GetMeterUsagePayload) (*usagegen.MeterUsageResponse, error)
	GetSpendBreakdownForOrganization(context.Context, string, *usagegen.GetSpendBreakdownPayload) (*usagegen.SpendBreakdownResponse, error)
	// GetCustomerUsage reads usage for many organizations in one query, returning one entry per organization in request order.
	GetCustomerUsage(context.Context, []usage.CustomerUsageOrganization, usage.CustomerUsageInterval) (*usage.CustomerUsageReport, error)
	GetStripeCustomer(context.Context, string) (*stripeclient.CustomerDetails, error)
	// GetStripeSubscriptionByID loads a live Stripe subscription to verify its identity.
	// Pass stripeclient.RequireAdoptionEligibility for catalog validation when linking;
	// omit it for tolerant reads of an existing linked subscription.
	GetStripeSubscriptionByID(context.Context, string, ...stripeclient.GetSubscriptionOption) (*stripeclient.SubscriptionState, error)
	GetStripeSubscriptionForOrganization(context.Context, string) (*usage.StripeSubscription, error)
	SetStripeSubscriptionCancelAtPeriodEndForOrganization(context.Context, string, usage.BillingActor, bool) (*usage.StripeSubscription, error)
}

// TrialKeyReviver is the OpenRouter surface used by admin key operations and
// trial lifecycle replacement. The WithDB removal records local desired state
// only; reconciliation happens after the business transaction commits.
type TrialKeyReviver interface {
	RefreshAPIKeyLimit(ctx context.Context, orgID string, keyType openrouter.KeyType, limit *int) (int, error)
	ReinstateAPIKeyLimit(ctx context.Context, orgID string, keyType openrouter.KeyType, limit *int) (int, error)
	ReinstateAPIKeyLimitWithDB(ctx context.Context, db openrouter.DBTX, orgID string, keyType openrouter.KeyType, limit *int) (int, error)
	RemoveAPIKeyDisableCauseWithDB(ctx context.Context, db openrouter.DBTX, orgID string, keyType openrouter.KeyType, cause openrouter.DisableCause, limit *int) (int, openrouter.DisableCauseChange, error)
	PrepareEnterpriseTrialConversionKeyWithDB(ctx context.Context, db openrouter.DBTX, orgID string, keyType openrouter.KeyType, enterpriseFloor int64) (openrouter.EnterpriseTrialConversionKeyChange, error)
	ReconcileAPIKeyDisabled(ctx context.Context, orgID string, keyType openrouter.KeyType) error
	ReconcileAPIKeyConversionPolicy(ctx context.Context, orgID string, keyType openrouter.KeyType) error
}

type OpenRouterSpendCapScheduler interface {
	SetAdminOpenRouterSpendCap(context.Context, string, string, openrouter.KeyType, int, urn.Principal, *string) (int, error)
}

// OpenRouterUsageReader reads the current monthly usage for a materialized key.
type OpenRouterUsageReader interface {
	GetCreditsUsed(ctx context.Context, orgID string, keyType openrouter.KeyType) (float64, int, error)
}

// AdminOpenRouter is the complete OpenRouter surface used by the admin service.
type AdminOpenRouter interface {
	TrialKeyReviver
	OpenRouterUsageReader
}

// ErrOpenRouterUnavailable reports a deployment that cannot reach OpenRouter.
var ErrOpenRouterUnavailable = errors.New("no usable OpenRouter configuration")

var ErrChatAnalysisTriggerUnavailable = errors.New("chat analysis triggering is not configured")

type ChatAnalysisTriggerUnavailable struct{}

func (ChatAnalysisTriggerUnavailable) Signal(context.Context, uuid.UUID) error {
	return ErrChatAnalysisTriggerUnavailable
}

// TrialKeysUnavailable lets the admin server boot without OpenRouter.
type TrialKeysUnavailable struct{}

func (TrialKeysUnavailable) RefreshAPIKeyLimit(context.Context, string, openrouter.KeyType, *int) (int, error) {
	return 0, ErrOpenRouterUnavailable
}

func (TrialKeysUnavailable) ReinstateAPIKeyLimit(context.Context, string, openrouter.KeyType, *int) (int, error) {
	return 0, ErrOpenRouterUnavailable
}

func (TrialKeysUnavailable) ReinstateAPIKeyLimitWithDB(context.Context, openrouter.DBTX, string, openrouter.KeyType, *int) (int, error) {
	return 0, ErrOpenRouterUnavailable
}

func (TrialKeysUnavailable) RemoveAPIKeyDisableCauseWithDB(context.Context, openrouter.DBTX, string, openrouter.KeyType, openrouter.DisableCause, *int) (int, openrouter.DisableCauseChange, error) {
	return 0, openrouter.DisableCauseChange{}, ErrOpenRouterUnavailable
}

func (TrialKeysUnavailable) PrepareEnterpriseTrialConversionKeyWithDB(context.Context, openrouter.DBTX, string, openrouter.KeyType, int64) (openrouter.EnterpriseTrialConversionKeyChange, error) {
	return openrouter.EnterpriseTrialConversionKeyChange{}, ErrOpenRouterUnavailable
}

func (TrialKeysUnavailable) ReconcileAPIKeyDisabled(context.Context, string, openrouter.KeyType) error {
	return ErrOpenRouterUnavailable
}

func (TrialKeysUnavailable) ReconcileAPIKeyConversionPolicy(context.Context, string, openrouter.KeyType) error {
	return ErrOpenRouterUnavailable
}

func (TrialKeysUnavailable) GetCreditsUsed(context.Context, string, openrouter.KeyType) (float64, int, error) {
	return 0, 0, ErrOpenRouterUnavailable
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	redisClient *redis.Client,
	oidcClient *OIDCClient,
	encryptionClient *encryption.Client,
	allowedOrigins []string,
	workosClient orgprovision.WorkOSVerifiedDomainCreator,
	openRouter AdminOpenRouter,
	trialNotifier trialemails.Notifier,
	productFeatures *productfeatures.Client,
	chatAnalysisSignaler analysis.Signaler,
	openRouterSpendCap OpenRouterSpendCapScheduler,
	billing BillingOperations,
	supportCoverage SupportCoverageReader,
	mcpServerHealth MCPServerHealthReader,
	dashboardURL *url.URL,
	registry *mcpregistry.Service,
	staffOrg staff.Organization,
) *Service {
	logger = logger.With(attr.SlogComponent("admin"))

	if trialNotifier == nil {
		trialNotifier = trialemails.NoopNotifier{}
	}

	adminCache := cache.NewRedisCacheAdapter(redisClient)
	sessionStore := NewSessionStore(
		cache.NewTypedObjectCache[Session](
			logger.With(attr.SlogCacheNamespace("admin_session")),
			adminCache,
			cache.SuffixNone,
		),
		encryptionClient,
	)

	return &Service{organizationGroups: nil, aiProductListLimit: 0, cimdCandidateListLimit: 0, cimdInspector: nil, pluginRepositoryGitHub: nil, orgEncryption: nil, applicationEncryption: nil, mcpSourceStorage: nil, catalogPromotion: nil, remoteMCPStaff: nil, providerHealth: nil, connectionProblems: nil, projectRedeployer: nil, idleKeyRevocation: nil, idleKeyRevocationRunning: sync.Mutex{}, assistantIdentities: nil, remoteSessions: nil, organizationIssuerHosts: authserver.Hosts{ServerURL: "", AuthenticationHostBaseURL: "", PlatformHosts: nil}, assets: nil, gcpIdentity: nil, mcpServerURL: nil, workosEnvironmentID: "", stripeDashboardBase: "", registry: registry,
		pluginRepositoryGitHubLimit: newPluginRepositoryGitHubLimit(redisClient),

		newOrganizationDefaultHost: pgtype.Text{String: "", Valid: false},
		orgCreations:               nil,
		tracerProvider:             tracerProvider,
		tracer:                     tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/admin"),
		logger:                     logger,
		db:                         db,
		oidc:                       oidcClient,
		sessions:                   sessionStore,
		verifier:                   NewVerifier(logger, sessionStore, oidcClient, adminCache),
		allowedOrigins:             allowedOrigins,
		dashboardURL:               dashboardURL,
		supportHandoffIssuer: supporthandoff.NewIssuer(
			supporthandoff.NewStore(adminCache),
		),
		workos:                      workosClient,
		openRouter:                  openRouter,
		openRouterSpendCap:          openRouterSpendCap,
		openRouterUsage:             openRouter,
		productFeatures:             productFeatures,
		chatAnalysisSignaler:        chatAnalysisSignaler,
		memoryEvalStarter:           nil,
		chatTranscriptBackfills:     nil,
		chatTranscriptBackfillSpeed: transcriptbackfill.NewSpeedLimit(redisClient),
		chatTranscriptKeys:          nil,
		audit:                       audit.NewLogger(),
		scopes:                      remotemcp.NewStaffScopes(logger, db, audit.NewLogger()),
		loginStates: cache.NewTypedObjectCache[LoginState](
			logger.With(attr.SlogCacheNamespace("admin_login_state")),
			adminCache,
			cache.SuffixNone,
		),
		trial:                    trialNotifier,
		billing:                  billing,
		supportCoverage:          supportCoverage,
		mcpServerHealth:          mcpServerHealth,
		HookClientsCache:         NewHookClientsCache(logger, adminCache, nil, nil),
		hookFleet:                nil,
		hookFleetVersions:        hookversions.Policy{Latest: nil, Minimum: nil},
		customDomainTargetSuffix: "",
		customDomainLifecycle:    nil,
		publicationRequests:      plugins.PublicationRequests{Enabled: false},
		staffOrg:                 staffOrg,
	}
}

// SetNewOrganizationDefaultHost sets the default host recorded on
// organizations staff create. Unset records none.
func (s *Service) SetNewOrganizationDefaultHost(host pgtype.Text) {
	s.newOrganizationDefaultHost = host
}

// SetOrganizationCreationRecorder wires the counter for organizations staff
// create. Unset records none.
func (s *Service) SetOrganizationCreationRecorder(recorder *orgprovision.CreationRecorder) {
	s.orgCreations = recorder
}

func (s *Service) GetSession(ctx context.Context, _ *gen.GetSessionPayload) (*gen.AdminSession, error) {
	authCtx, ok := contextvalues.GetAdminAuthContext(ctx)
	if !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	return &gen.AdminSession{Email: authCtx.Email, Name: conv.PtrEmpty(authCtx.Name)}, nil
}

func productFeaturesResult(snapshot productfeatures.ProductFeaturesSnapshot) *gen.ProductFeatures {
	return &gen.ProductFeatures{
		LogsEnabled: snapshot.LogsEnabled, ToolIoLogsEnabled: snapshot.ToolIoLogsEnabled, SessionCaptureEnabled: snapshot.SessionCaptureEnabled,
		AuthzChallengeLoggingEnabled: snapshot.AuthzChallengeLoggingEnabled, SsoEnabled: snapshot.SsoEnabled, ScimEnabled: snapshot.ScimEnabled,
		HooksBrowserLoginEnabled: snapshot.HooksBrowserLoginEnabled, HooksFailOpenEnabled: snapshot.HooksFailOpenEnabled,
		CustomModelKeysEnabled: false, SkillsEnabled: snapshot.SkillsEnabled, SkillCaptureMetadataOnly: snapshot.SkillCaptureMetadataOnly,
		AiPlatformPushIntegrationsEnabled: snapshot.AiPlatformPushIntegrationsEnabled, PlatformMcpEnabled: snapshot.PlatformMcpEnabled,
		CustomerManagedEncryptionKeysEnabled: snapshot.CustomerManagedEncryptionKeysEnabled,
		RemoteSessionAutoRefreshEnabled:      false, RemoteSessionAutoRefreshEnforcedEnabled: true,
		NetworkIngressEnabled: snapshot.NetworkIngressEnabled, SessionPortabilityEnabled: snapshot.SessionPortabilityEnabled,
		SignalsIntelligenceEnabled: snapshot.SignalsIntelligenceEnabled, OrganizationGatewayDisabled: snapshot.OrganizationGatewayDisabled,
		PublicSecretServersBlocked: snapshot.PublicSecretServersBlocked,
		CodeModeEnabled:            snapshot.CodeModeEnabled, DeviceAgent: snapshot.DeviceAgent,
		// Deployment-wide settings, not part of an organization's features.
		AssistantsAvailable: nil,
		FunctionsAvailable:  nil,
	}
}

func (s *Service) GetOrganizationFeatures(ctx context.Context, payload *gen.GetOrganizationFeaturesPayload) (*gen.ProductFeatures, error) {
	organizationID, err := s.canonicalAdminOrganizationForRequest(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}
	return productFeaturesResult(s.productFeatures.Snapshot(ctx, organizationID)), nil
}

// GetOrganizationFeaturesStrict is the staff MCP read path. An incomplete flag
// lookup must not be reported as a set of disabled entitlements.
func (s *Service) GetOrganizationFeaturesStrict(ctx context.Context, organizationID string) (*gen.ProductFeatures, error) {
	organizationID, err := s.canonicalAdminOrganizationForRequest(ctx, organizationID)
	if err != nil {
		return nil, err
	}
	snapshot, err := s.productFeatures.SnapshotStrict(ctx, organizationID)
	if err != nil {
		return nil, fmt.Errorf("read organization features: %w", err)
	}
	return productFeaturesResult(snapshot), nil
}

func (s *Service) SetOrganizationFeature(ctx context.Context, payload *gen.SetOrganizationFeaturePayload) (*gen.ProductFeatures, error) {
	organizationID, err := s.canonicalAdminOrganizationForRequest(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}
	feature := productfeatures.Feature(payload.FeatureName)
	if feature.OrganizationAdminsOnly() {
		return nil, oops.E(oops.CodeForbidden, nil, "%s is the organization's own security setting; only its administrators can change it", feature)
	}
	actor, displayName, _ := adminActor(ctx)
	mutator := productfeatures.NewMutator(s.productFeatures, s.audit)
	mutationActor := productfeatures.MutationActor{Principal: actor, DisplayName: displayName, Slug: nil}
	if err := mutator.SetFeature(ctx, organizationID, feature, payload.Enabled, mutationActor); err != nil {
		return nil, fmt.Errorf("set organization feature: %w", err)
	}
	return productFeaturesResult(s.productFeatures.Snapshot(ctx, organizationID)), nil
}

func chatAnalysisSettingsResult(settings chatanalysis.Settings) *gen.AdminChatAnalysisSettings {
	return &gen.AdminChatAnalysisSettings{
		OrganizationID: settings.OrganizationID, WorkUnitsEnabled: settings.WorkUnitsEnabled, WorkUnitsDailyCap: settings.WorkUnitsDailyCap,
		BusinessMemoryEnabled: settings.BusinessMemoryEnabled, BusinessMemoryDailyCap: settings.BusinessMemoryDailyCap, IsDefault: settings.IsDefault,
	}
}

func (s *Service) GetOrganizationChatAnalysisSettings(ctx context.Context, payload *gen.GetOrganizationChatAnalysisSettingsPayload) (*gen.AdminChatAnalysisSettings, error) {
	organizationID, err := s.canonicalAdminOrganizationForRequest(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}
	settings, err := chatanalysis.LoadSettings(ctx, s.db, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load chat analysis settings").LogError(ctx, s.logger)
	}
	return chatAnalysisSettingsResult(settings), nil
}

func (s *Service) SetOrganizationChatAnalysisSettings(ctx context.Context, payload *gen.SetOrganizationChatAnalysisSettingsPayload) (*gen.AdminChatAnalysisSettings, error) {
	organizationID, err := s.canonicalAdminOrganizationForRequest(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}
	actor, displayName, operatorEmail := adminActor(ctx)
	settings, err := chatanalysis.UpsertSettings(ctx, s.db, s.audit, organizationID, payload.Judge, payload.Enabled, payload.DailyCap, actor, displayName)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "update chat analysis settings").LogError(ctx, s.logger)
	}
	s.logger.InfoContext(ctx, "updated chat analysis settings", attr.SlogOrganizationID(organizationID), attr.SlogAuthUserEmail(conv.PtrValOr(operatorEmail, "unknown")))
	return chatAnalysisSettingsResult(settings), nil
}

func (s *Service) TriggerOrganizationChatAnalysis(ctx context.Context, payload *gen.TriggerOrganizationChatAnalysisPayload) (*gen.AdminChatAnalysisTriggerResult, error) {
	organizationID, err := s.canonicalAdminOrganizationForRequest(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}
	projectsSignaled, err := chatanalysis.TriggerOrganization(ctx, s.db, s.chatAnalysisSignaler, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "trigger chat analysis").LogError(ctx, s.logger)
	}
	_, _, operatorEmail := adminActor(ctx)
	s.logger.InfoContext(ctx, "triggered chat analysis", attr.SlogOrganizationID(organizationID), attr.SlogAuthUserEmail(conv.PtrValOr(operatorEmail, "unknown")))
	return &gen.AdminChatAnalysisTriggerResult{ProjectsSignaled: projectsSignaled}, nil
}

func (s *Service) OpenOrganizationInDashboard(ctx context.Context, payload *gen.OpenOrganizationInDashboardPayload) (*gen.AdminDashboardRedirect, error) {
	organizationID := strings.TrimSpace(payload.OrganizationID)
	if organizationID == "" {
		return nil, oops.E(oops.CodeInvalid, nil, "organization_id is required")
	}
	if s.dashboardURL == nil || s.dashboardURL.Scheme == "" || s.dashboardURL.Host == "" {
		return nil, oops.E(oops.CodeUnexpected, nil, "dashboard URL is not configured").LogError(ctx, s.logger)
	}
	organization, err := orgRepo.New(s.db).GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "load support target").LogError(ctx, s.logger)
	}
	if organization.DisabledAt.Valid {
		return nil, oops.C(oops.CodeNotFound)
	}
	redirect, err := s.dashboardRedirect(ctx, organization.ID, organization.Slug, payload.ProjectID, payload.ConnectionProblemKey)
	if err != nil {
		return nil, err
	}
	token, err := s.supportHandoffIssuer.Issue(ctx, organization.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "issue support handoff").LogError(ctx, s.logger)
	}
	query := url.Values{}
	query.Set("support_handoff", token)
	query.Set("redirect", redirect)
	destination := url.URL{Scheme: s.dashboardURL.Scheme, Host: s.dashboardURL.Host, Path: "/rpc/auth.login", RawQuery: query.Encode()}
	return &gen.AdminDashboardRedirect{Location: destination.String(), CacheControl: "no-store"}, nil
}

// connectionProblemKeyShape is a suspected problem's key: the first 16 bytes of a SHA-256, in lowercase hex.
var connectionProblemKeyShape = regexp.MustCompile(`^[0-9a-f]{32}$`)

// dashboardRedirect is where in the organization's dashboard to open: its home, a live project of
// its own on the Overview, or that Overview with a suspected problem open. Built here from checked
// values only; nothing the caller sends is placed in the path as given.
func (s *Service) dashboardRedirect(ctx context.Context, organizationID, organizationSlug string, projectID, problemKey *string) (string, error) {
	// The organization part is built as before targets existed, from its stored slug.
	home := "/" + organizationSlug
	if projectID == nil {
		if problemKey != nil {
			return "", oops.E(oops.CodeBadRequest, nil, "connection_problem_key needs project_id")
		}
		return home, nil
	}
	id, err := uuid.Parse(*projectID)
	if err != nil {
		return "", oops.E(oops.CodeBadRequest, err, "project_id must be a project ID")
	}
	if problemKey != nil && !connectionProblemKeyShape.MatchString(*problemKey) {
		return "", oops.E(oops.CodeBadRequest, nil, "connection_problem_key must be a connection problem key")
	}
	slug, err := repo.New(s.db).AdminGetLiveProjectSlugInOrganization(ctx, repo.AdminGetLiveProjectSlugInOrganizationParams{ProjectID: id, OrganizationID: organizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", oops.C(oops.CodeNotFound)
	}
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "load support target project").LogError(ctx, s.logger)
	}
	redirect := home + "/projects/" + url.PathEscape(slug)
	if problemKey != nil {
		redirect += "?" + url.Values{"problem": {*problemKey}}.Encode()
	}
	return redirect, nil
}

// SetOrganizationIssuerHosts supplies the hosts the first MCP sign-in of an
// organization created here is served on.
func (s *Service) SetOrganizationIssuerHosts(hosts authserver.Hosts) {
	s.organizationIssuerHosts = hosts
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	// Goa lazily assigns a nil error formatter inside a shared request closure.
	// Supply its default eagerly so concurrent error responses do not race.
	server := adminserver.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, goahttp.NewErrorResponse)
	server.Callback = scopeMCPAdminCookie(server.Callback)
	server.ListOrganizations = service.preauthorizeAdmin(service.rejectEmptyOrganizationStatus(server.ListOrganizations))
	server.GetSession = service.preauthorizeAdmin(server.GetSession)
	server.GetOrganizationOnboardingStack = service.preauthorizeAdmin(server.GetOrganizationOnboardingStack)
	server.DeleteCustomDomain = service.strictAdminJSON(server.DeleteCustomDomain, func() any { return new(adminserver.DeleteCustomDomainRequestBody) })
	server.SetOrganizationOnboardingStack = service.strictAdminJSON(server.SetOrganizationOnboardingStack, func() any { return new(adminserver.SetOrganizationOnboardingStackRequestBody) })
	server.GetOnboardingStackOptions = service.preauthorizeAdmin(server.GetOnboardingStackOptions)
	server.ListOnboardingSteps = service.preauthorizeAdmin(server.ListOnboardingSteps)
	server.ListOnboardingUseCases = service.preauthorizeAdmin(server.ListOnboardingUseCases)
	server.CreateOnboardingUseCase = service.strictAdminJSON(server.CreateOnboardingUseCase, func() any { return new(adminserver.CreateOnboardingUseCaseRequestBody) })
	server.UpdateOnboardingUseCase = service.strictAdminJSON(server.UpdateOnboardingUseCase, func() any { return new(adminserver.UpdateOnboardingUseCaseRequestBody) })
	server.DeleteOnboardingUseCase = service.strictAdminJSON(server.DeleteOnboardingUseCase, func() any { return new(adminserver.DeleteOnboardingUseCaseRequestBody) })
	server.ListOnboardingPlaybooks = service.preauthorizeAdmin(server.ListOnboardingPlaybooks)
	server.CreateOnboardingPlaybook = service.strictAdminJSON(server.CreateOnboardingPlaybook, func() any { return new(adminserver.CreateOnboardingPlaybookRequestBody) })
	server.UpdateOnboardingPlaybook = service.strictAdminJSON(server.UpdateOnboardingPlaybook, func() any { return new(adminserver.UpdateOnboardingPlaybookRequestBody) })
	server.DeleteOnboardingPlaybook = service.strictAdminJSON(server.DeleteOnboardingPlaybook, func() any { return new(adminserver.DeleteOnboardingPlaybookRequestBody) })
	server.CloneOnboardingPlaybook = service.strictAdminJSON(server.CloneOnboardingPlaybook, func() any { return new(adminserver.CloneOnboardingPlaybookRequestBody) })
	server.GetOrganizationOnboardingPlaybook = service.preauthorizeAdmin(server.GetOrganizationOnboardingPlaybook)
	server.AssignOrganizationOnboardingPlaybook = service.strictAdminJSON(server.AssignOrganizationOnboardingPlaybook, func() any { return new(adminserver.AssignOrganizationOnboardingPlaybookRequestBody) })
	server.GetOrganizationFeatures = service.preauthorizeAdmin(server.GetOrganizationFeatures)
	server.GetOrganizationDcrUsage = service.preauthorizeAdmin(server.GetOrganizationDcrUsage)
	server.PreviewDcrAdmissionChange = service.preauthorizeAdmin(service.rejectEmptyDCRIssuerID(server.PreviewDcrAdmissionChange))
	server.SetDcrAdmissionMode = service.strictAdminJSON(server.SetDcrAdmissionMode, func() any { return new(adminserver.SetDcrAdmissionModeRequestBody) })
	server.SetOrganizationEmailSuppression = service.strictAdminJSON(server.SetOrganizationEmailSuppression, func() any { return new(adminserver.SetOrganizationEmailSuppressionRequestBody) })
	server.GetOrganizationChatAnalysisSettings = service.preauthorizeAdmin(server.GetOrganizationChatAnalysisSettings)
	server.GetStripeCustomer = service.preauthorizeAdmin(server.GetStripeCustomer)
	server.GetMeterUsage = service.preauthorizeAdmin(server.GetMeterUsage)
	server.GetSpendBreakdown = service.preauthorizeAdmin(server.GetSpendBreakdown)
	server.ListCustomerUsage = service.preauthorizeAdmin(server.ListCustomerUsage)
	server.OpenOrganizationInDashboard = service.preauthorizeAdmin(server.OpenOrganizationInDashboard)
	server.GetMemoryEvalOptions = service.preauthorizeAdmin(server.GetMemoryEvalOptions)
	server.ListMemoryEvalRuns = service.preauthorizeAdmin(server.ListMemoryEvalRuns)
	server.GetMemoryEvalRun = service.preauthorizeAdmin(server.GetMemoryEvalRun)
	server.StartMemoryEvalRun = service.strictAdminJSON(server.StartMemoryEvalRun, func() any { return new(adminserver.StartMemoryEvalRunRequestBody) })
	server.ListPluginRepositoryMigrations = service.preauthorizeAdmin(server.ListPluginRepositoryMigrations)
	server.ApplyPluginRepositoryMigrations = service.strictAdminJSON(server.ApplyPluginRepositoryMigrations, func() any { return new(adminserver.ApplyPluginRepositoryMigrationsRequestBody) })
	server.ReprovisionPluginRepository = service.strictAdminJSON(server.ReprovisionPluginRepository, func() any { return new(adminserver.ReprovisionPluginRepositoryRequestBody) })
	server.GetHooksRollout = service.preauthorizeAdmin(server.GetHooksRollout)
	server.GetHooksReleaseProgress = service.preauthorizeAdmin(server.GetHooksReleaseProgress)
	server.GetOrganizationHooksRollout = service.preauthorizeAdmin(server.GetOrganizationHooksRollout)
	server.SetHooksRolloutDefault = service.strictAdminJSON(server.SetHooksRolloutDefault, func() any { return new(adminserver.SetHooksRolloutDefaultRequestBody) })
	server.SetOrganizationHooksRollout = service.strictAdminJSON(server.SetOrganizationHooksRollout, func() any { return new(adminserver.SetOrganizationHooksRolloutRequestBody) })
	server.ClearOrganizationHooksRollout = service.strictAdminJSON(server.ClearOrganizationHooksRollout, func() any { return new(adminserver.ClearOrganizationHooksRolloutRequestBody) })
	server.SetOrganizationFeature = service.strictAdminJSON(server.SetOrganizationFeature, func() any { return new(adminserver.SetOrganizationFeatureRequestBody) })
	server.SetOrganizationChatAnalysisSettings = service.strictAdminJSON(server.SetOrganizationChatAnalysisSettings, func() any { return new(adminserver.SetOrganizationChatAnalysisSettingsRequestBody) })
	server.SetStripeCustomer = service.strictAdminJSON(server.SetStripeCustomer, func() any { return new(adminserver.SetStripeCustomerRequestBody) })
	server.SetAdoptionDashboardURL = service.strictAdminJSON(server.SetAdoptionDashboardURL, func() any { return new(adminserver.SetAdoptionDashboardURLRequestBody) })
	server.GetStripeSubscriptionCandidate = service.preauthorizeAdmin(server.GetStripeSubscriptionCandidate)
	server.SetStripeSubscription = service.strictAdminJSON(server.SetStripeSubscription, func() any { return new(adminserver.SetStripeSubscriptionRequestBody) })
	server.TriggerOrganizationChatAnalysis = service.strictAdminJSON(server.TriggerOrganizationChatAnalysis, func() any { return new(adminserver.TriggerOrganizationChatAnalysisRequestBody) })
	server.CreateGlobalIssuer = service.strictAdminJSON(server.CreateGlobalIssuer, func() any { return new(adminserver.CreateGlobalIssuerRequestBody) })
	server.GetGlobalIssuerDuplicatePreflight = service.preauthorizeAdmin(server.GetGlobalIssuerDuplicatePreflight)
	server.ListGlobalIssuers = service.preauthorizeAdmin(server.ListGlobalIssuers)
	server.GetGlobalIssuer = service.preauthorizeAdmin(server.GetGlobalIssuer)
	server.UpdateGlobalIssuer = service.strictAdminJSON(server.UpdateGlobalIssuer, func() any { return new(adminserver.UpdateGlobalIssuerRequestBody) })
	server.DeleteGlobalIssuer = service.preauthorizeAdmin(server.DeleteGlobalIssuer)
	server.FetchGlobalIssuerMetadata = service.strictAdminJSON(server.FetchGlobalIssuerMetadata, func() any { return new(adminserver.FetchGlobalIssuerMetadataRequestBody) })
	server.RefreshGlobalIssuerMetadata = service.strictAdminJSON(server.RefreshGlobalIssuerMetadata, func() any { return new(adminserver.RefreshGlobalIssuerMetadataRequestBody) })
	server.ListGlobalIssuerConvergenceCandidates = service.preauthorizeAdmin(server.ListGlobalIssuerConvergenceCandidates)
	server.GetGlobalIssuerMigratePreflight = service.preauthorizeAdmin(server.GetGlobalIssuerMigratePreflight)
	server.MigrateToGlobalIssuer = service.strictAdminJSON(server.MigrateToGlobalIssuer, func() any { return new(adminserver.MigrateToGlobalIssuerRequestBody) })
	server.UploadPlatformImage = service.preauthorizeAdmin(server.UploadPlatformImage)
	server.ListRegistryEntries = service.preauthorizeAdmin(server.ListRegistryEntries)
	server.GetRegistryEntry = service.preauthorizeAdmin(server.GetRegistryEntry)
	server.ListRegistryPromotionCandidates = service.preauthorizeAdmin(server.ListRegistryPromotionCandidates)
	server.GetRegistryPromotionCandidate = service.strictAdminJSON(server.GetRegistryPromotionCandidate, func() any { return new(adminserver.GetRegistryPromotionCandidateRequestBody) })
	server.RetryRegistryPromotionDocs = service.strictAdminJSON(server.RetryRegistryPromotionDocs, func() any { return new(adminserver.RetryRegistryPromotionDocsRequestBody) })
	server.CurateRegistryPromotionCandidate = service.strictAdminJSON(server.CurateRegistryPromotionCandidate, func() any { return new(adminserver.CurateRegistryPromotionCandidateRequestBody) })
	server.PromoteRegistryCandidate = service.strictAdminJSON(server.PromoteRegistryCandidate, func() any { return new(adminserver.PromoteRegistryCandidateRequestBody) })
	server.CreateRegistryEntry = service.strictAdminJSONLimit(server.CreateRegistryEntry, func() any { return new(adminserver.CreateRegistryEntryRequestBody) }, 16<<20)
	server.SaveRegistryEntry = service.strictAdminJSONLimit(server.SaveRegistryEntry, func() any { return new(adminserver.SaveRegistryEntryRequestBody) }, 16<<20)
	server.SetRegistryEntryPublished = service.strictAdminJSON(server.SetRegistryEntryPublished, func() any { return new(adminserver.SetRegistryEntryPublishedRequestBody) })
	server.ListAIProducts = service.preauthorizeAdmin(server.ListAIProducts)
	server.GetAIProduct = service.preauthorizeAdmin(server.GetAIProduct)
	server.CreateAIProduct = service.strictAdminJSON(server.CreateAIProduct, func() any { return new(adminserver.CreateAIProductRequestBody) })
	server.UpdateAIProduct = service.strictAdminJSON(server.UpdateAIProduct, func() any { return new(adminserver.UpdateAIProductRequestBody) })
	server.DeleteAIProduct = service.strictAdminJSON(server.DeleteAIProduct, func() any { return new(adminserver.DeleteAIProductRequestBody) })
	server.RestoreAIProduct = service.strictAdminJSON(server.RestoreAIProduct, func() any { return new(adminserver.RestoreAIProductRequestBody) })
	server.CreateAIProductDocument = service.strictAdminJSON(server.CreateAIProductDocument, func() any { return new(adminserver.CreateAIProductDocumentRequestBody) })
	server.SetAIProductDocumentEnabled = service.strictAdminJSON(server.SetAIProductDocumentEnabled, func() any { return new(adminserver.SetAIProductDocumentEnabledRequestBody) })
	server.DeleteAIProductDocument = service.strictAdminJSON(server.DeleteAIProductDocument, func() any { return new(adminserver.DeleteAIProductDocumentRequestBody) })
	server.ReverifyAIProductDocument = service.strictAdminJSON(server.ReverifyAIProductDocument, func() any { return new(adminserver.ReverifyAIProductDocumentRequestBody) })
	server.ListCIMDClientCandidates = service.preauthorizeAdmin(server.ListCIMDClientCandidates)
	server.GetCIMDClientCandidate = service.preauthorizeAdmin(server.GetCIMDClientCandidate)
	server.DecideCIMDClientCandidate = service.strictAdminJSON(server.DecideCIMDClientCandidate, func() any { return new(adminserver.DecideCIMDClientCandidateRequestBody) })
	server.ApproveCIMDClientCandidate = service.strictAdminJSON(server.ApproveCIMDClientCandidate, func() any { return new(adminserver.ApproveCIMDClientCandidateRequestBody) })
	server.GetSupportMatrix = service.preauthorizeAdmin(server.GetSupportMatrix)
	server.UpdateSupportMatrix = service.strictAdminJSON(server.UpdateSupportMatrix, func() any { return new(adminserver.UpdateSupportMatrixRequestBody) })
	server.SetMcpServerScopePin = service.strictAdminJSON(server.SetMcpServerScopePin, func() any { return new(adminserver.SetMcpServerScopePinRequestBody) })
	server.CreateSignupOffer = service.strictAdminJSON(server.CreateSignupOffer, func() any { return new(adminserver.CreateSignupOfferRequestBody) })
	server.UpdateSignupOffer = service.strictAdminJSON(server.UpdateSignupOffer, func() any { return new(adminserver.UpdateSignupOfferRequestBody) })
	server.GetSelfServeStatus = service.preauthorizeAdmin(server.GetSelfServeStatus)
	server.SetSelfServeDisabled = service.strictAdminJSON(server.SetSelfServeDisabled, func() any { return new(adminserver.SetSelfServeDisabledRequestBody) })
	server.ListPlatformExternalCredentials = service.preauthorizeAdmin(server.ListPlatformExternalCredentials)
	server.GetGcpIamPlatformCredential = service.preauthorizeAdmin(server.GetGcpIamPlatformCredential)
	server.CreateGcpIamPlatformCredential = service.strictAdminJSON(server.CreateGcpIamPlatformCredential, func() any { return new(adminserver.CreateGcpIamPlatformCredentialRequestBody) })
	server.UpdateGcpIamPlatformCredential = service.strictAdminJSON(server.UpdateGcpIamPlatformCredential, func() any { return new(adminserver.UpdateGcpIamPlatformCredentialRequestBody) })
	server.VerifyGcpIamPlatformCredential = service.strictAdminJSON(server.VerifyGcpIamPlatformCredential, func() any { return new(adminserver.VerifyGcpIamPlatformCredentialRequestBody) })
	server.DeleteGcpIamPlatformCredential = service.strictAdminJSON(server.DeleteGcpIamPlatformCredential, func() any { return new(adminserver.DeleteGcpIamPlatformCredentialRequestBody) })
	server.ListAssistantOrganizations = service.preauthorizeAdmin(server.ListAssistantOrganizations)
	server.RepairOrganizationAssistantAgentNames = service.strictAdminJSON(server.RepairOrganizationAssistantAgentNames, func() any { return new(adminserver.RepairOrganizationAssistantAgentNamesRequestBody) })
	server.BackfillOrganizationAssistantBuiltinGrants = service.strictAdminJSON(server.BackfillOrganizationAssistantBuiltinGrants, func() any { return new(adminserver.BackfillOrganizationAssistantBuiltinGrantsRequestBody) })
	server.MigrateOrganizationAssistantSlack = service.strictAdminJSON(server.MigrateOrganizationAssistantSlack, func() any { return new(adminserver.MigrateOrganizationAssistantSlackRequestBody) })
	server.ListOrganizationAssistants = service.preauthorizeAdmin(server.ListOrganizationAssistants)
	server.MigrateOrganizationAssistantIdentities = service.strictAdminJSON(server.MigrateOrganizationAssistantIdentities, func() any { return new(adminserver.MigrateOrganizationAssistantIdentitiesRequestBody) })
	server.MigrateOrganizationAssistantsToKit = service.strictAdminJSON(server.MigrateOrganizationAssistantsToKit, func() any { return new(adminserver.MigrateOrganizationAssistantsToKitRequestBody) })
	server.GetChatTranscriptBackfill = service.preauthorizeAdmin(server.GetChatTranscriptBackfill)
	server.ListChatTranscriptOrganizations = service.preauthorizeAdmin(server.ListChatTranscriptOrganizations)
	server.ListChatTranscriptCompletion = service.preauthorizeAdmin(server.ListChatTranscriptCompletion)
	server.StartChatTranscriptBackfill = service.strictAdminJSON(server.StartChatTranscriptBackfill, func() any { return new(adminserver.StartChatTranscriptBackfillRequestBody) })
	server.ControlChatTranscriptBackfill = service.strictAdminJSON(server.ControlChatTranscriptBackfill, func() any { return new(adminserver.ControlChatTranscriptBackfillRequestBody) })
	server.SetChatTranscriptBackfillSpeed = service.strictAdminJSON(server.SetChatTranscriptBackfillSpeed, func() any { return new(adminserver.SetChatTranscriptBackfillSpeedRequestBody) })
	server.ListChatTranscriptProjects = service.preauthorizeAdmin(server.ListChatTranscriptProjects)
	server.SetChatTranscriptMode = service.strictAdminJSON(server.SetChatTranscriptMode, func() any { return new(adminserver.SetChatTranscriptModeRequestBody) })
	server.GetOrganizationEncryption = service.preauthorizeAdmin(server.GetOrganizationEncryption)
	server.ListOrganizationEncryptionTransitions = service.preauthorizeAdmin(server.ListOrganizationEncryptionTransitions)
	server.EnrollOrganizationEncryption = service.strictAdminJSON(server.EnrollOrganizationEncryption, func() any { return new(adminserver.EnrollOrganizationEncryptionRequestBody) })
	server.RollbackOrganizationEncryption = service.strictAdminJSON(server.RollbackOrganizationEncryption, func() any { return new(adminserver.RollbackOrganizationEncryptionRequestBody) })
	server.RunOrganizationEncryption = service.strictAdminJSON(server.RunOrganizationEncryption, func() any { return new(adminserver.RunOrganizationEncryptionRequestBody) })
	server.FinalizeOrganizationEncryption = service.strictAdminJSON(server.FinalizeOrganizationEncryption, func() any { return new(adminserver.FinalizeOrganizationEncryptionRequestBody) })
	adminserver.Mount(mux, server)
	mux.Handle(http.MethodGet, "/admin/mcpServerSources", service.mcpServerSourcesHandler(false).ServeHTTP)
	mux.Handle(http.MethodGet, "/admin/mcpServerSourceDownload", service.mcpServerSourcesHandler(true).ServeHTTP)

}

// Keep the dashboard's /admin session cookie unchanged. A successful MCP
// login also needs the same session on /admin-mcp for browser consent. A
// dashboard login clears any older MCP-scoped browser cookie.
func scopeMCPAdminCookie(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&adminCallbackWriter{ResponseWriter: w}, r)
	})
}

type adminCallbackWriter struct{ http.ResponseWriter }

func (w *adminCallbackWriter) WriteHeader(status int) {
	if status == http.StatusTemporaryRedirect {
		for _, cookie := range (&http.Response{Header: w.Header()}).Cookies() { //nolint:exhaustruct_v5 // Only response headers are needed to parse cookies.
			if cookie.Name != constants.AdminSessionCookie || cookie.Value == "" {
				continue
			}
			mcpCookie := &http.Cookie{ //nolint:exhaustruct_v5 // No Domain so middleware controls cookie sharing.
				Name:     constants.AdminSessionCookie,
				Path:     "/admin-mcp",
				Secure:   true,
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
			}
			location := w.Header().Get("Location")
			if strings.HasPrefix(location, "/admin-mcp/connect?state=") {
				mcpCookie.Value = cookie.Value
			} else {
				mcpCookie.MaxAge = -1
			}
			http.SetCookie(w.ResponseWriter, mcpCookie)
			break
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

// Goa's optional string query decoder treats present-but-empty values as absent,
// before enum validation. Keep that distinction for the status parameters only;
// omission is unrestricted, but an explicit empty value is not a valid status.
// Mount it inside preauthorizeAdmin: a caller without a staff session is
// refused before any filter is checked.
func (s *Service) rejectEmptyOrganizationStatus(next http.Handler) http.Handler {
	return oops.ErrHandle(s.logger, func(w http.ResponseWriter, r *http.Request) error {
		query := r.URL.Query()
		if query.Has("disabled_status") && query.Get("disabled_status") == "" {
			return oops.E(oops.CodeInvalid, nil, "disabled_status must be all, active, or disabled")
		}
		if query.Has("internal_status") && query.Get("internal_status") == "" {
			return oops.E(oops.CodeInvalid, nil, "internal_status must be all, internal, or external")
		}
		next.ServeHTTP(w, r)
		return nil
	})
}

type adminPreauthorizedKey struct{}

func markAdminPreauthorized(ctx context.Context) context.Context {
	return context.WithValue(ctx, adminPreauthorizedKey{}, true)
}

func (s *Service) preauthorizeAdmin(next http.Handler) http.Handler {
	return oops.ErrHandle(s.logger, func(w http.ResponseWriter, r *http.Request) error {
		ctx, err := s.authorizeAdminRequest(r)
		if err != nil {
			return err
		}
		next.ServeHTTP(w, r.WithContext(markAdminPreauthorized(ctx)))
		return nil
	})
}

const maxAdminJSONBodyBytes = 1 << 20

func (s *Service) strictAdminJSON(next http.Handler, body func() any) http.Handler {
	return s.strictAdminJSONLimit(next, body, maxAdminJSONBodyBytes)
}

func (s *Service) strictAdminJSONLimit(next http.Handler, body func() any, maxBytes int64) http.Handler {
	return oops.ErrHandle(s.logger, func(w http.ResponseWriter, r *http.Request) error {
		ctx, err := s.authorizeAdminRequest(r)
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				return oops.E(oops.CodeRequestTooLarge, err, "read admin request body")
			}
			return oops.E(oops.CodeBadRequest, err, "read admin request body")
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(body()); err != nil {
			return oops.E(oops.CodeBadRequest, err, "decode admin request body")
		}
		if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			return oops.E(oops.CodeBadRequest, err, "decode admin request body")
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		next.ServeHTTP(w, r.WithContext(markAdminPreauthorized(ctx)))
		return nil
	})
}

// Verifier exposes the live staff session verifier to the admin-only MCP transport.
func (s *Service) Verifier() *Verifier { return s.verifier }

// Logger exposes the admin logger to the admin-only MCP transport.
func (s *Service) Logger() *slog.Logger { return s.logger }

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	if preauthorized, _ := ctx.Value(adminPreauthorizedKey{}).(bool); preauthorized {
		return ctx, nil
	}
	ctx, err := s.verifier.Authorize(ctx, key, schema)
	if err != nil {
		return ctx, fmt.Errorf("admin auth: %w", err)
	}
	return ctx, nil
}

func (s *Service) Login(ctx context.Context, payload *gen.LoginPayload) (res *gen.LoginResult, err error) {
	logger := s.logger

	state, err := randomString(32)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to generate oauth state").LogError(ctx, logger)
	}
	verifier, err := randomString(32)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to generate pkce verifier").LogError(ctx, logger)
	}
	challenge := pkceChallenge(verifier)

	returnTo := sanitizeReturnTo(conv.PtrValOrEmpty(payload.ReturnTo, ""), "/", s.allowedOrigins)
	prompt := conv.PtrValOrEmpty(payload.Prompt, "")

	rec := LoginState{
		State:        state,
		CodeVerifier: verifier,
		ReturnTo:     returnTo,
		CreatedAt:    time.Now().UTC(),
	}
	if err := s.loginStates.Store(ctx, rec); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to persist login state").LogError(ctx, logger)
	}

	return &gen.LoginResult{
		Location:    s.oidc.AuthCodeURL(state, challenge, prompt),
		StateCookie: state,
	}, nil
}

func (s *Service) Callback(ctx context.Context, payload *gen.CallbackPayload) (res *gen.CallbackResult, err error) {
	logger := s.logger

	if payload.StateParam == "" {
		return nil, oops.E(oops.CodeInvalid, nil, "missing state parameter")
	}

	// Verify the state cookie matches the state query param to prevent login CSRF.
	// The cookie is set by /admin/auth.login and must echo back the same random value.
	stateCookie := conv.PtrValOrEmpty(payload.StateCookie, "")
	if stateCookie == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "state cookie missing")
	}
	if stateCookie != payload.StateParam {
		return nil, oops.E(oops.CodeBadRequest, nil, "state cookie does not match state parameter")
	}

	rec, err := s.loginStates.Get(ctx, LoginStateCacheKey(payload.StateParam))
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "unknown or expired login state").LogError(ctx, logger)
	}

	if err := s.loginStates.DeleteByKey(ctx, LoginStateCacheKey(payload.StateParam)); err != nil {
		s.logger.WarnContext(ctx, "delete login state", attr.SlogError(err))
	}

	// Handle OAuth errors returned by the provider (e.g. error=login_required when
	// prompt=none was used). Fall back to an interactive login preserving return_to.
	if oauthErr := conv.PtrValOrEmpty(payload.Error, ""); oauthErr != "" {
		s.logger.InfoContext(ctx, fmt.Sprintf("oauth provider returned %q, falling back to interactive login", oauthErr))
		return &gen.CallbackResult{
			Location:  fmt.Sprintf("/admin/auth.login?return_to=%s", url.QueryEscape(rec.ReturnTo)),
			SessionID: "",
		}, nil
	}

	if conv.PtrValOrEmpty(payload.Code, "") == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "missing code parameter")
	}

	tok, err := s.oidc.Exchange(ctx, conv.PtrValOrEmpty(payload.Code, ""), rec.CodeVerifier)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "oauth code exchange failed").LogError(ctx, logger)
	}

	idToken, err := ExtractIDToken(tok)
	if err != nil {
		return nil, oops.E(oops.CodeUnauthorized, err, "oidc id_token missing").LogError(ctx, logger)
	}

	identity, err := s.oidc.VerifyIDToken(ctx, idToken)
	switch {
	case errors.Is(err, ErrAdminDomainNotAllowed):
		return nil, oops.E(oops.CodeForbidden, err, "oidc account is not authorized for admin access").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnauthorized, err, "oidc id_token verification failed").LogError(ctx, logger)
	}

	sessionID, err := s.sessions.Store(ctx, StoreParams{
		Email:        identity.Email,
		Name:         identity.Name,
		OIDCSubject:  identity.OIDCSubject,
		HD:           identity.HD,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresAt:    tok.Expiry,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to persist admin session").LogError(ctx, logger)
	}

	s.logger.InfoContext(ctx, "admin session created", attr.SlogAuthUserEmail(identity.Email))

	return &gen.CallbackResult{
		Location:  rec.ReturnTo,
		SessionID: sessionID,
	}, nil
}

func (s *Service) Logout(ctx context.Context, payload *gen.LogoutPayload) error {
	sessionID := conv.PtrValOrEmpty(payload.SessionID, "")
	if sessionID != "" {
		if err := s.sessions.Delete(ctx, sessionID); err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to delete admin session").LogError(ctx, s.logger)
		}
	}

	// Also honor a context-populated session id in case the cookie is already
	// absent but a token is still present elsewhere (e.g. an admin revoking a
	// session identified by a foreign cookie).
	if tok, ok := contextvalues.GetAdminSessionTokenFromContext(ctx); ok && tok != "" {
		if err := s.sessions.Delete(ctx, tok); err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to delete injected admin session").LogError(ctx, s.logger)
		}
	}

	return nil
}

func (s *Service) GetProject(ctx context.Context, payload *gen.GetProjectPayload) (*gen.AdminProjectDetail, error) {
	queries := repo.New(s.db)

	// The organization is resolved to its id first so that both project
	// addresses below are checked against the same value: the caller names it
	// the way the URL does, by id or slug, and a project row carries only the id.
	var orgID string
	if payload.OrganizationIDOrSlug != nil {
		var err error
		orgID, err = queries.AdminResolveOrganizationID(ctx, *payload.OrganizationIDOrSlug)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, oops.C(oops.CodeNotFound)
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "resolve organization").LogError(ctx, s.logger)
		}
	}

	// A slug is resolved to one id before the detail is read, never counted
	// against directly: slugs are unique only within an organization, and the
	// detail query prices every row it matches. See AdminResolveProjectIDBySlug.
	id, err := uuid.Parse(payload.IDOrSlug)
	if err != nil {
		if orgID != "" {
			id, err = queries.AdminResolveProjectIDBySlugInOrganization(ctx, repo.AdminResolveProjectIDBySlugInOrganizationParams{
				OrganizationID: orgID,
				Slug:           payload.IDOrSlug,
			})
		} else {
			id, err = queries.AdminResolveProjectIDBySlug(ctx, payload.IDOrSlug)
		}
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, oops.C(oops.CodeNotFound)
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "resolve project slug").LogError(ctx, s.logger)
		}
	}

	row, err := queries.AdminGetProjectDetailByID(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lookup project detail by id").LogError(ctx, s.logger)
	}

	// An id addresses a project on its own, so the organization is checked after
	// the read rather than inside it. Duplicating the six-subquery detail read
	// for one comparison would cost more than the comparison saves.
	if orgID != "" && row.OrganizationID != orgID {
		return nil, oops.C(oops.CodeNotFound)
	}

	detail := adminProjectDetailFromIDRow(row)
	activeDeploymentID, err := deploymentsrepo.New(s.db).GetActiveDeploymentID(ctx, row.ID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lookup active deployment").LogError(ctx, s.logger)
	default:
		detail.ActiveDeploymentID = new(activeDeploymentID.String())
	}

	return detail, nil
}

func adminProjectDetailFromIDRow(row repo.AdminGetProjectDetailByIDRow) *gen.AdminProjectDetail {
	logo := uuidPtr(row.LogoAssetID)
	runner := conv.FromPGText[string](row.FunctionsRunnerVersion)
	return &gen.AdminProjectDetail{
		ActiveDeploymentID:     nil,
		ID:                     row.ID.String(),
		Name:                   row.Name,
		Slug:                   row.Slug,
		OrganizationID:         row.OrganizationID,
		LogoAssetID:            logo,
		FunctionsRunnerVersion: runner,
		ToolsetCount:           int(row.ToolsetCount),
		DeploymentCount:        int(row.DeploymentCount),
		HTTPToolCount:          int(row.HttpToolCount),
		EnvironmentCount:       int(row.EnvironmentCount),
		APIKeyCount:            int(row.ApiKeyCount),
		AssistantCount:         int(row.AssistantCount),
		CreatedAt:              row.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:              row.UpdatedAt.Time.Format(time.RFC3339),
	}
}

func uuidPtr(u uuid.NullUUID) *string {
	if !u.Valid {
		return nil
	}
	s := u.UUID.String()
	return &s
}

const (
	listOrganizationsDefaultLimit = 50
	listOrganizationsMaxLimit     = 100
)

// The columns the ORDER BY ladder in AdminListOrganizations knows. The opaque
// ids are absent on purpose: an order built from them tells an operator nothing.
//
// This map cannot widen what the ladder accepts. The ladder matches these eight
// literals and nothing else. Unknown keys use the newest-first default below.
// This is defense in depth, and the one
// place a reader can see the accepted set without reading the SQL.
var listOrganizationsSortColumns = map[string]bool{
	"name":          true,
	"slug":          true,
	"account_type":  true,
	"account_tier":  true,
	"member_count":  true,
	"created_at":    true,
	"disabled_at":   true,
	"trial_ends_at": true,
}

// listOrganizationsFilters unions the legacy scalar account type with the set.
// Unknown account types continue to match nothing.
func listOrganizationsFilters(payload *gen.ListOrganizationsPayload) []string {
	accountTypes := payload.AccountTypes
	if payload.AccountType != nil {
		accountTypes = append(append([]string{}, accountTypes...), *payload.AccountType)
	}
	return accountTypes
}

func (s *Service) ListOrganizations(ctx context.Context, payload *gen.ListOrganizationsPayload) (*gen.AdminListOrganizationsResult, error) {
	bounds, err := listOrganizationsBounds(payload)
	if err != nil {
		return nil, err
	}
	queries := repo.New(s.db)

	limit := int32(listOrganizationsDefaultLimit)
	if payload.Limit != nil {
		l := *payload.Limit
		if l < 1 {
			l = listOrganizationsDefaultLimit
		}
		if l > listOrganizationsMaxLimit {
			l = listOrganizationsMaxLimit
		}
		limit = int32(l)
	}

	// Sort or page selects offset paging. Without either, the request keeps the
	// cursor walk the shipped dashboard still depends on.
	offsetMode := payload.Sort != nil || payload.Page != nil

	// An unknown sort key falls back to the default order instead of failing: the
	// value comes from a URL operators paste to each other, and a typo should not
	// break the page.
	sortBy, sortDir := "created_at", "desc"
	if payload.Sort != nil {
		if key := strings.ToLower(*payload.Sort); listOrganizationsSortColumns[key] {
			sortBy = key
			sortDir = "asc"
			if payload.Direction != nil && strings.EqualFold(*payload.Direction, "desc") {
				sortDir = "desc"
			}
		}
	}

	var afterID pgtype.Text
	var pageOffset int64
	fetchLimit := limit
	if offsetMode {
		pageOffset = listOrganizationsOffset(payload.Page, limit)
	} else {
		afterID = conv.PtrToPGText(payload.Cursor)
		// Over-fetch one row to learn whether a next page exists.
		fetchLimit = limit + 1
	}

	accountTypes := listOrganizationsFilters(payload)

	// Trimmed once for both queries. A pasted id commonly arrives with the
	// newline that ended the line it was copied from, and no arm matches through
	// it; the id arms because they compare exactly, the name and slug arms
	// because the whitespace lands inside the pattern.
	searchTerm := conv.PtrToPGTextTrimmed(payload.Q)

	rows, err := queries.AdminListOrganizations(ctx, repo.AdminListOrganizationsParams{
		Q:              searchTerm,
		AccountTypes:   accountTypes,
		TrialStates:    payload.TrialStates,
		DisabledStatus: bounds.disabledStatus,
		Whitelisted:    conv.PtrToPGBool(payload.Whitelisted),
		InternalStatus: bounds.internalStatus,
		MinMembers:     bounds.minMembers,
		MaxMembers:     bounds.maxMembers,
		CreatedAtGte:   bounds.createdAtGte,
		CreatedAtLt:    bounds.createdAtLt,
		AfterID:        afterID,
		SortBy:         sortBy,
		SortDir:        sortDir,
		PageOffset:     pageOffset,
		PageLimit:      fetchLimit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organizations").LogError(ctx, s.logger)
	}

	// Counted separately from the page. A page past the end holds no row to carry
	// a count, and in cursor mode the page query has already discarded everything
	// before the cursor.
	total, err := queries.AdminCountOrganizations(ctx, repo.AdminCountOrganizationsParams{
		Q:              searchTerm,
		AccountTypes:   accountTypes,
		TrialStates:    payload.TrialStates,
		DisabledStatus: bounds.disabledStatus,
		Whitelisted:    conv.PtrToPGBool(payload.Whitelisted),
		InternalStatus: bounds.internalStatus,
		MinMembers:     bounds.minMembers,
		MaxMembers:     bounds.maxMembers,
		CreatedAtGte:   bounds.createdAtGte,
		CreatedAtLt:    bounds.createdAtLt,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count organizations").LogError(ctx, s.logger)
	}

	var nextCursor *string
	if !offsetMode && len(rows) > int(limit) {
		rows = rows[:limit]
		id := rows[limit-1].ID
		nextCursor = &id
	}

	orgs := make([]*gen.AdminOrganization, len(rows))
	for i := range rows {
		orgs[i] = s.adminOrganizationFromRow(rows[i])
	}

	return &gen.AdminListOrganizationsResult{
		Organizations: orgs,
		NextCursor:    nextCursor,
		Total:         total,
	}, nil
}

// listOrganizationsOffset turns a 1-based page number into a row offset, with
// pages below 1 clamping to the first page.
func listOrganizationsOffset(page *int, limit int32) int64 {
	n := int64(1)
	if page != nil && *page > 1 {
		n = int64(*page)
	}

	// Cap the page so that a hand-typed page number cannot overflow the multiply
	// into a negative offset, which Postgres rejects. Do not add one to this
	// ceiling. limit is a variable, so at limit 1 that addition would itself
	// overflow to MinInt64, the guard would fire on every page, and every page
	// would come back empty. That was the bug this replaced.
	if maxPage := math.MaxInt64 / int64(limit); n > maxPage {
		n = maxPage
	}

	return (n - 1) * int64(limit)
}

// GetOrganizationStats counts the whole platform. It takes no filters, so the
// figures stay put while an operator narrows the list below them.
func (s *Service) GetOrganizationStats(ctx context.Context, payload *gen.GetOrganizationStatsPayload) (*gen.AdminOrganizationStats, error) {
	row, err := repo.New(s.db).AdminGetOrganizationStats(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "organization stats").LogError(ctx, s.logger)
	}

	return &gen.AdminOrganizationStats{
		Total:                     row.Total,
		CreatedLast7Days:          row.CreatedLast7Days,
		Customers:                 row.Customers,
		CustomersCreatedLast7Days: row.CustomersCreatedLast7Days,
		TrialsEndingSoon:          row.TrialsEndingSoon,
		Disabled:                  row.Disabled,
		DisabledLast7Days:         row.DisabledLast7Days,
	}, nil
}

// maxListedOrganizationMembers is how many members listOrganizationMembers
// returns; AdminListOrganizationMembers reads one more to detect truncation.
const maxListedOrganizationMembers = 200

func (s *Service) ListOrganizationMembers(ctx context.Context, payload *gen.ListOrganizationMembersPayload) (*gen.AdminListOrganizationMembersResult, error) {
	rows, err := repo.New(s.db).AdminListOrganizationMembers(ctx, payload.OrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list members for organization").LogError(ctx, s.logger)
	}
	truncated := len(rows) > maxListedOrganizationMembers
	rows = rows[:min(len(rows), maxListedOrganizationMembers)]

	members := make([]*gen.AdminOrganizationMember, len(rows))
	for i, row := range rows {
		var lastLogin *string
		if row.LastLogin.Valid {
			s := row.LastLogin.Time.Format(time.RFC3339)
			lastLogin = &s
		}
		members[i] = &gen.AdminOrganizationMember{
			ID:          row.ID,
			Email:       row.Email,
			DisplayName: row.DisplayName,
			LastLogin:   lastLogin,
			CreatedAt:   row.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:   row.UpdatedAt.Time.Format(time.RFC3339),
		}
	}

	return &gen.AdminListOrganizationMembersResult{Members: members, Truncated: truncated}, nil
}

func (s *Service) ListOrganizationProjects(ctx context.Context, payload *gen.ListOrganizationProjectsPayload) (*gen.AdminListOrganizationProjectsResult, error) {
	rows, err := repo.New(s.db).AdminListProjectsForOrganization(ctx, payload.OrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list projects for organization").LogError(ctx, s.logger)
	}

	projects := make([]*gen.AdminProject, len(rows))
	for i, row := range rows {
		projects[i] = &gen.AdminProject{
			ID:             row.ID.String(),
			Name:           row.Name,
			Slug:           row.Slug,
			McpServerCount: int(row.McpServerCount),
			CreatedAt:      row.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:      row.UpdatedAt.Time.Format(time.RFC3339),
		}
	}

	return &gen.AdminListOrganizationProjectsResult{Projects: projects}, nil
}

func (s *Service) ListOrganizationActivity(ctx context.Context, payload *gen.ListOrganizationActivityPayload) (*gen.AdminListOrganizationActivityResult, error) {
	return s.ListOrganizationActivityFiltered(ctx, OrganizationActivityFilter{
		OrganizationID: payload.OrganizationID, Cursor: payload.Cursor,
		ProjectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, ActorID: nil, Action: nil,
		SubjectType: nil, SubjectID: nil, ActingSurface: nil, From: nil, To: nil,
	})
}

func (s *Service) ListOrganizationActivityFiltered(ctx context.Context, filter OrganizationActivityFilter) (*gen.AdminListOrganizationActivityResult, error) {
	_, err := repo.New(s.db).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{
		ID: filter.OrganizationID, AllowSlug: false,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lookup organization for activity").LogError(ctx, s.logger, attr.SlogOrganizationID(filter.OrganizationID))
	}
	if filter.ProjectID.Valid {
		belongs, err := auditrepo.New(s.db).AuditProjectBelongsToOrganization(ctx, auditrepo.AuditProjectBelongsToOrganizationParams{
			ProjectID: filter.ProjectID.UUID, OrganizationID: filter.OrganizationID,
		})
		switch {
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "lookup activity project organization").LogError(ctx, s.logger)
		case !belongs:
			return nil, oops.C(oops.CodeNotFound)
		}
	}
	if filter.From != nil && filter.To != nil && !filter.From.Before(*filter.To) {
		return nil, oops.E(oops.CodeBadRequest, nil, "from must be before to")
	}

	params := auditrepo.ListAuditLogsParams{
		OrganizationID:         filter.OrganizationID,
		ProjectID:              filter.ProjectID,
		CursorSeq:              pgtype.Int8{Int64: 0, Valid: false},
		ActorID:                conv.PtrToPGTextEmpty(filter.ActorID),
		ActorType:              pgtype.Text{String: "", Valid: false},
		Action:                 conv.PtrToPGTextEmpty(filter.Action),
		SubjectType:            conv.PtrToPGTextEmpty(filter.SubjectType),
		IncludeAssistantEvents: true,
		IncludeInternalEvents:  true,
		SubjectID:              conv.PtrToPGTextEmpty(filter.SubjectID),
		SubjectIds:             nil,
		ActingSurface:          conv.PtrToPGTextEmpty(filter.ActingSurface),
		Origin:                 pgtype.Text{String: "", Valid: false},
		CreatedFrom:            conv.PtrToPGTimestamptz(filter.From),
		CreatedTo:              conv.PtrToPGTimestamptz(filter.To),
	}
	var cursor activityCursor
	if filter.Cursor != nil && *filter.Cursor != "" {
		cursor, err = decodeActivityCursor(*filter.Cursor)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogWarn(ctx, s.logger)
		}
	}

	// Staff read the configuration and security logs as one timeline. Each log
	// pages by its own seq, so the cursor carries a position in each.
	var configuration, security []auditrepo.ListAuditLogsRow
	if !cursor.configuration.done {
		params.CursorSeq = cursor.configuration.seq
		configuration, err = auditrepo.New(s.db).ListAuditLogs(ctx, params)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list organization activity").LogError(ctx, s.logger, attr.SlogOrganizationID(filter.OrganizationID))
		}
	}
	if !cursor.security.done {
		params.CursorSeq = cursor.security.seq
		security, err = securityevent.List(ctx, s.db, params)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list organization security activity").LogError(ctx, s.logger, attr.SlogOrganizationID(filter.OrganizationID))
		}
	}

	const pageSize = 50
	page, next := mergeActivity(configuration, security, cursor, pageSize)
	logs := make([]*gen.AdminAuditLog, 0, len(page))
	for _, entry := range page {
		log, err := adminActivityLog(entry.row, entry.category)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "build organization activity response").LogError(ctx, s.logger)
		}
		logs = append(logs, log)
	}

	var nextCursor *string
	if next != nil {
		nextCursor = new(next.encode())
	}

	return &gen.AdminListOrganizationActivityResult{Logs: logs, NextCursor: nextCursor}, nil
}

func adminActivityLog(row auditrepo.ListAuditLogsRow, category audit.Category) (*gen.AdminAuditLog, error) {
	rawMetadata := row.Metadata
	if audit.HasAssistantToolCallParams(row.Action, row.SubjectType) && len(rawMetadata) > 0 {
		var err error
		rawMetadata, err = audit.StripAssistantToolCallParamsJSON(rawMetadata)
		if err != nil {
			return nil, fmt.Errorf("strip assistant audit log metadata: %w", err)
		}
	}
	var metadata map[string]any
	if len(rawMetadata) > 0 {
		var decoded any
		if err := json.Unmarshal(rawMetadata, &decoded); err != nil {
			return nil, fmt.Errorf("unmarshal metadata: %w", err)
		}
		metadata, _ = decoded.(map[string]any)
	}

	before, after := json.RawMessage(row.BeforeSnapshot), json.RawMessage(row.AfterSnapshot)
	if audit.HasRiskPolicyBypassNote(row.Action) {
		var err error
		if before, err = audit.StripRiskPolicyBypassNote(before); err != nil {
			return nil, fmt.Errorf("strip before snapshot: %w", err)
		}
		if after, err = audit.StripRiskPolicyBypassNote(after); err != nil {
			return nil, fmt.Errorf("strip after snapshot: %w", err)
		}
	}

	// Directory name first, matching the audit feed: every writer stores the
	// acting user's email, so the stored value renders this list as a column
	// of addresses. Actors with no directory row keep what was stored.
	actorDisplayName := conv.FromPGText[string](row.ActorUserDisplayName)
	if actorDisplayName == nil || *actorDisplayName == "" {
		actorDisplayName = conv.FromPGText[string](row.ActorDisplayName)
	}
	if row.ActorID == "system" {
		actorDisplayName = conv.PtrEmpty("System")
	}
	actingSurface := row.ActingSurface.String
	if !row.ActingSurface.Valid || strings.TrimSpace(actingSurface) == "" {
		actingSurface = string(audit.SurfaceUnknown)
	}

	return &gen.AdminAuditLog{
		ID: row.ID.String(), ProjectID: conv.FromNullableUUID(row.ProjectID), ProjectSlug: conv.FromPGText[string](row.ProjectSlug),
		ActorID: row.ActorID, ActorType: row.ActorType, ActorDisplayName: actorDisplayName, ActorSlug: conv.FromPGText[string](row.ActorSlug),
		Action: row.Action, ActingSurface: actingSurface, ActingClientID: conv.FromPGText[string](row.ActingClientID), Category: new(string(category)),
		IsInternal: new(row.IsInternal),
		SubjectID:  row.SubjectID, SubjectType: row.SubjectType, SubjectDisplayName: conv.FromPGText[string](row.SubjectDisplayName), SubjectSlug: conv.FromPGText[string](row.SubjectSlug),
		BeforeSnapshot: before, AfterSnapshot: after, Metadata: metadata, CreatedAt: row.CreatedAt.Time.Format(time.RFC3339),
	}, nil
}

func (s *Service) UpdateOrganization(ctx context.Context, payload *gen.UpdateOrganizationPayload) (*gen.AdminOrganization, error) {
	if payload.AccountType == nil && payload.Whitelisted == nil && payload.Internal == nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "at least one of account_type, whitelisted or internal must be supplied")
	}
	if payload.Internal != nil {
		// Sent alone so a write is never half-applied: the label has its own
		// transaction, apart from the account type and whitelist one.
		if payload.AccountType != nil || payload.Whitelisted != nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "internal cannot be combined with account_type or whitelisted")
		}
		if err := s.setOrganizationInternal(ctx, payload.ID, *payload.Internal); err != nil {
			return nil, err
		}
		// The change is saved, so it is mirrored on the way out whatever
		// happens next. Deferred, the mirror runs after the response is read:
		// it cannot turn the response into a failure, and a failed or
		// cancelled read cannot skip it.
		defer s.mirrorOrganizationInternal(ctx, payload.ID)
		return s.readOrganizationAfterWrite(ctx, payload.ID, "fetch organization after internal change")
	}
	if payload.AccountType == nil {
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "begin organization whitelist change").LogError(ctx, s.logger)
		}
		defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
		actor, displayName, _ := adminActor(ctx)
		if _, err := SetOrganizationWhitelistTx(ctx, tx, s.audit, payload.ID, *payload.Whitelisted, actor, displayName); err != nil {
			if errors.Is(err, ErrOrganizationWhitelistNotFound) {
				return nil, oops.E(oops.CodeNotFound, err, "organization not found")
			}
			return nil, oops.E(oops.CodeUnexpected, err, "set organization whitelist").LogError(ctx, s.logger)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "commit organization whitelist change").LogError(ctx, s.logger)
		}
		return s.readOrganizationAfterWrite(ctx, payload.ID, "fetch organization after whitelist change")
	}
	// See ExtendTrial: the design bounds this too, but generated validation only
	// runs at the HTTP boundary.
	if payload.AccountType != nil && !constants.IsAccountType(*payload.AccountType) {
		return nil, oops.E(oops.CodeInvalid, nil, "account_type must be one of %s, got %q", strings.Join(constants.AccountTypes, ", "), *payload.AccountType)
	}

	updated, err := s.changeAccountTypes(ctx, []string{payload.ID}, *payload.AccountType, payload.Whitelisted)
	if err != nil {
		return nil, err
	}
	if len(updated) == 0 {
		return nil, oops.E(oops.CodeNotFound, nil, "organization not found")
	}

	return s.readOrganizationAfterWrite(ctx, payload.ID, "fetch organization after update")
}

func (s *Service) BulkUpdateAccountType(ctx context.Context, payload *gen.BulkUpdateAccountTypePayload) (*gen.AdminBulkUpdateAccountTypeResult, error) {
	if !constants.IsAccountType(payload.AccountType) {
		return nil, oops.E(oops.CodeInvalid, nil, "account_type must be one of %s, got %q", strings.Join(constants.AccountTypes, ", "), payload.AccountType)
	}

	updated, err := s.changeAccountTypes(ctx, payload.Ids, payload.AccountType, nil)
	if err != nil {
		return nil, err
	}

	written := make(map[string]struct{}, len(updated))
	for _, id := range updated {
		written[id] = struct{}{}
	}

	// Naming the ids that matched nothing is the only way the operator can tell
	// the batch fell short.
	missing := make([]string, 0, len(payload.Ids))
	seen := make(map[string]struct{}, len(payload.Ids))
	for _, id := range payload.Ids {
		if _, ok := written[id]; ok {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		missing = append(missing, id)
	}

	if updated == nil {
		updated = []string{}
	}

	return &gen.AdminBulkUpdateAccountTypeResult{
		UpdatedIds: updated,
		MissingIds: missing,
	}, nil
}

func (s *Service) DisableOrganization(ctx context.Context, payload *gen.DisableOrganizationPayload) (*gen.AdminOrganization, error) {
	return s.setOrganizationAccess(ctx, payload.ID, false, "disable")
}

func (s *Service) EnableOrganization(ctx context.Context, payload *gen.EnableOrganizationPayload) (*gen.AdminOrganization, error) {
	return s.setOrganizationAccess(ctx, payload.ID, true, "enable")
}

func (s *Service) setOrganizationAccess(ctx context.Context, organizationID string, enabled bool, operation string) (*gen.AdminOrganization, error) {
	logger := s.logger.With(attr.SlogOrganizationID(organizationID))
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin organization access transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	actor, actorDisplayName, _ := adminActor(ctx)
	_, err = SetOrganizationAccessTx(ctx, tx, s.audit, organizationID, enabled, actor, actorDisplayName)
	if errors.Is(err, ErrOrganizationAccessNotFound) {
		return nil, oops.C(oops.CodeNotFound)
	}
	if errors.Is(err, ErrLifecycleTransition) || errors.Is(err, ErrLifecycleConflict) {
		return nil, oops.E(oops.CodeConflict, err, "organization lifecycle requires its recovery or cleanup workflow")
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "%s organization", operation).LogError(ctx, logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit organization access change").LogError(ctx, logger)
	}
	return s.readOrganizationAfterWrite(ctx, organizationID, "fetch organization after "+operation)
}

// TrialExtension is the trial end-date transition an extension wrote.
type TrialExtension struct {
	PreviousEndsAt time.Time
	EndsAt         time.Time
}

// ErrTrialNotRunning reports that an organization has no running enterprise
// trial to extend.
var ErrTrialNotRunning = errors.New("organization has no running enterprise trial to extend")

// TrialActor is who the trial extension audit entry names.
type TrialActor struct {
	Principal   urn.Principal
	DisplayName *string
}

// ExtendTrialTx extends a running enterprise trial by days and records its
// audit entry inside the caller's transaction; the caller commits. It returns
// ErrTrialNotRunning when there is no running trial to extend. The admin API
// passes the session operator, and the staff Admin MCP passes its own actor.
func ExtendTrialTx(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, logger *slog.Logger, organizationID string, days int, actor TrialActor) (TrialExtension, error) {
	// Checked on the wide value before narrowing; see ExtendTrial.
	if days < constants.MinTrialExtensionDays || days > constants.MaxTrialExtensionDays {
		return TrialExtension{}, oops.E(oops.CodeInvalid, nil, "days must be between %d and %d", constants.MinTrialExtensionDays, constants.MaxTrialExtensionDays)
	}

	extended, err := trialsRepo.New(tx).ExtendTrial(ctx, trialsRepo.ExtendTrialParams{
		OrganizationID: organizationID,
		ExtendByDays:   int32(days),
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return TrialExtension{}, ErrTrialNotRunning
	case err != nil:
		return TrialExtension{}, oops.E(oops.CodeUnexpected, err, "extend trial").LogError(ctx, logger)
	}

	if err := orglifecycle.ApplySourceChangeTx(ctx, tx, organizationID, "account_type", actor.Principal, auditLogger); err != nil {
		return TrialExtension{}, fmt.Errorf("prepare trial extension lifecycle source: %w", err)
	}

	// The customer's feed names the organization, not only its id, and extend
	// writes nothing on organization_metadata to get those columns back from.
	organization, err := repo.New(tx).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{
		ID:        organizationID,
		AllowSlug: false,
	})
	if err != nil {
		return TrialExtension{}, oops.E(oops.CodeUnexpected, err, "read organization for trial extension").LogError(ctx, logger)
	}

	if err := auditLogger.LogOrganizationEnterpriseTrialExtended(ctx, tx, audit.LogOrganizationEnterpriseTrialExtendedEvent{
		OrganizationID:      organizationID,
		Actor:               actor.Principal,
		ActorDisplayName:    actor.DisplayName,
		ActorSlug:           nil,
		OrganizationName:    organization.Name,
		OrganizationSlug:    organization.Slug,
		ExtendedByDays:      days,
		PreviousTrialEndsAt: extended.PreviousEndsAt.Time,
		TrialEndsAt:         extended.EndsAt.Time,
	}); err != nil {
		return TrialExtension{}, oops.E(oops.CodeUnexpected, err, "log trial extension").LogError(ctx, logger)
	}
	return TrialExtension{PreviousEndsAt: extended.PreviousEndsAt.Time, EndsAt: extended.EndsAt.Time}, nil
}

func (s *Service) ExtendTrial(ctx context.Context, payload *gen.ExtendTrialPayload) (*gen.AdminOrganization, error) {
	// The design bounds this too, but that validation is generated into the
	// request decoder and only runs at the HTTP boundary. Repeating it here is
	// what stops a negative day count from shortening a trial through an
	// endpoint named extend if a future caller reaches the service another way.
	//
	// The check must stay on the wide payload.Days and the int32 narrowing must
	// stay below it. Narrowing first would let 1<<32 + 1 truncate to 1 and
	// quietly extend by a day, and a non-HTTP caller is the only one who can
	// pass a day count that large at all. TestExtendTrial_DayCountBounds pins
	// this order.
	if payload.Days < constants.MinTrialExtensionDays || payload.Days > constants.MaxTrialExtensionDays {
		return nil, oops.E(oops.CodeInvalid, nil, "days must be between %d and %d", constants.MinTrialExtensionDays, constants.MaxTrialExtensionDays)
	}

	logger := s.logger.With(attr.SlogOrganizationID(payload.ID))

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin trial extension transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	actor, actorDisplayName, operatorEmail := adminActor(ctx)
	_, err = ExtendTrialTx(ctx, tx, s.audit, logger, payload.ID, payload.Days, TrialActor{Principal: actor, DisplayName: actorDisplayName})
	switch {
	case errors.Is(err, ErrTrialNotRunning):
		// rejectTrialChange reads on the pool, so this connection goes back
		// before it asks for a second one. The deferred rollback is idempotent.
		_ = tx.Rollback(ctx)
		return nil, s.rejectTrialChange(ctx, logger, payload.ID,
			"look up organization after unextended trial",
			"organization has no running enterprise trial to extend")
	case err != nil:
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit trial extension").LogError(ctx, logger)
	}

	// Speakeasy-only, and the only place the email meets the entry's subject.
	logger.InfoContext(ctx, "extended enterprise trial",
		attr.SlogAuthUserEmail(conv.PtrValOr(operatorEmail, "unknown")),
	)

	return s.readOrganizationAfterWrite(ctx, payload.ID, "fetch organization after trial extension")
}

func (s *Service) ChangeTrialEndDate(ctx context.Context, payload *gen.ChangeTrialEndDatePayload) (*gen.AdminOrganization, error) {
	endsAt, err := time.Parse(time.RFC3339, payload.EndsAt)
	if err != nil || !endsAt.After(time.Now()) {
		return nil, oops.E(oops.CodeInvalid, err, "trial end date must be in the future")
	}

	logger := s.logger.With(attr.SlogOrganizationID(payload.ID))

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin trial end date change transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	changed, err := trialsRepo.New(tx).ChangeTrialEndDate(ctx, trialsRepo.ChangeTrialEndDateParams{
		OrganizationID: payload.ID,
		EndsAt:         conv.ToPGTimestamptz(endsAt),
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// rejectTrialChange reads on the pool, so this connection goes back
		// before it asks for a second one. The deferred rollback is idempotent.
		_ = tx.Rollback(ctx)
		return nil, s.rejectTrialChange(ctx, logger, payload.ID,
			"look up organization after unchanged trial",
			"organization has no running enterprise trial to change")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "change trial end date").LogError(ctx, logger)
	}

	// Include the organization's display name in the audit entry.
	organization, err := repo.New(tx).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{
		ID:        payload.ID,
		AllowSlug: false,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read organization for trial end date change").LogError(ctx, logger)
	}

	actor, actorDisplayName, operatorEmail := adminActor(ctx)
	if !changed.PreviousEndsAt.Time.Equal(changed.EndsAt.Time) {
		if err := orglifecycle.ApplySourceChangeTx(ctx, tx, payload.ID, "account_type", actor, s.audit); err != nil {
			return nil, fmt.Errorf("prepare trial end date lifecycle source: %w", err)
		}
	}
	if err := s.audit.LogOrganizationEnterpriseTrialEndChanged(ctx, tx, audit.LogOrganizationEnterpriseTrialEndChangedEvent{
		OrganizationID:      payload.ID,
		Actor:               actor,
		ActorDisplayName:    actorDisplayName,
		ActorSlug:           nil,
		OrganizationName:    organization.Name,
		OrganizationSlug:    organization.Slug,
		PreviousTrialEndsAt: changed.PreviousEndsAt.Time,
		TrialEndsAt:         changed.EndsAt.Time,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log trial end date change").LogError(ctx, logger)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit trial end date change").LogError(ctx, logger)
	}

	// Speakeasy-only, and the only place the email meets the entry's subject.
	logger.InfoContext(ctx, "changed enterprise trial end date",
		attr.SlogAuthUserEmail(conv.PtrValOr(operatorEmail, "unknown")),
	)

	return s.readOrganizationAfterWrite(ctx, payload.ID, "fetch organization after trial end date change")
}

// rejectTrialChange turns a trial write that touched no row into the error the
// operator should act on. There are two causes and only the second is a
// conflict: the organization does not exist at all, or it exists and its trial
// is in the wrong state. Disable and enable both answer not-found for an id that
// matches nothing, so an operator who pastes one bad id must not be told to go
// and look at a trial by this endpoint alone.
//
// The organization existing means the trial is what blocks the write: converted,
// demoted, expired, or never granted. Which one is not the operator's business,
// and arming a trial that was never granted is the auth flow's job rather than
// this endpoint's. failed_precondition would read better than conflict, but the
// admin service does not declare it, so it would leave as a 500.
//
// The lookup is on the failure path only, and runs on the pool because the
// caller's transaction is already rolled back.
func (s *Service) rejectTrialChange(ctx context.Context, logger *slog.Logger, organizationID string, lookupContext string, conflictMessage string) error {
	_, lookupErr := repo.New(s.db).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{
		ID:        organizationID,
		AllowSlug: false,
	})
	switch {
	case errors.Is(lookupErr, pgx.ErrNoRows):
		return oops.C(oops.CodeNotFound)
	case lookupErr != nil:
		// Falling through to the conflict here would report a trial state we
		// never managed to read.
		return oops.E(oops.CodeUnexpected, lookupErr, "%s", lookupContext).LogError(ctx, logger)
	}

	return oops.E(oops.CodeConflict, nil, "%s", conflictMessage)
}

const organizationCreationUncertain = "Creation could not be confirmed. Check existing organizations before retrying."

// CreateOrganization creates an organization in WorkOS and then in Speakeasy.
//
// The WorkOS create happens before the transaction opens, because it is the one
// step that cannot be rolled back. Everything Speakeasy stores is written inside a
// single transaction afterwards. A transaction failure rolls back local writes;
// a response read failure can occur after those writes have committed.
//
// A webhook can still provision the remote organization after a failed request.
// Repeating the request creates a new WorkOS organization, not an idempotent retry.
func (s *Service) CreateOrganization(ctx context.Context, payload *gen.CreateOrganizationPayload) (*gen.AdminOrganization, error) {
	if !payload.OwnershipConfirmed {
		return nil, oops.E(oops.CodeInvalid, nil, "confirm that the organization owns this domain before creating it")
	}
	hostname, err := organizationHostname(payload.URL)
	if err != nil {
		return nil, err
	}

	requestedName := orgprovision.NameFromHostname(hostname)
	if payload.Name != nil {
		requestedName = *payload.Name
	}
	name, err := orgprovision.ValidateName(requestedName)
	if err != nil {
		return nil, err
	}

	requestedSlug := ""
	if payload.Slug != nil {
		requestedSlug, err = validateOrganizationSlug(*payload.Slug)
		if err != nil {
			return nil, err
		}
	}

	created, err := orgprovision.CreateInWorkOSWithVerifiedDomain(ctx, s.workos, name, hostname)
	switch {
	case errors.Is(err, orgprovision.ErrUnavailable):
		// CodeInvalid and not CodeInvariantViolation, which reads like the
		// better fit and is not. server/design/shared/errors.go maps
		// invariant_violation to 500, and the admin app trusts a response body
		// only below 500, so the explanation below would never reach the
		// operator. oops.CodeMap disagrees and maps it to 422; the Goa HTTP
		// layer does not read that map.
		return nil, oops.E(oops.CodeInvalid, err, "this server has no WorkOS configuration, so it cannot create organizations")
	case errors.Is(err, workos.ErrOrganizationCreationRejected):
		return nil, oops.E(oops.CodeInvalid, err, "WorkOS rejected organization creation. Check the company URL and whether its domain is eligible for verification.").LogWarn(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeGatewayError, err, organizationCreationUncertain).LogError(ctx, s.logger)
	}

	logger := s.logger.With(
		attr.SlogOrganizationID(created.GramOrganizationID),
		attr.SlogWorkOSOrganizationID(created.WorkOSOrganizationID),
	)

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("begin organization creation transaction: %w", err), organizationCreationUncertain).LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	queries := orgRepo.New(tx)

	// A row can already exist under the derived ID: WorkOS fires
	// organization.created the moment the call above returns, so the sync
	// activity can win the race to insert it. Without an explicit slug, that
	// row's slug is kept: re-deriving one would find the base taken by that very
	// row and write a suffixed variant over it.
	uniqueSlug := ""
	if requestedSlug != "" {
		if lockErr := queries.LockOrganizationSlug(ctx, requestedSlug); lockErr != nil {
			return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("lock requested organization slug: %w", lockErr), organizationCreationUncertain).LogError(ctx, logger)
		}

		atRequestedSlug, lookupErr := queries.GetOrganizationMetadataBySlug(ctx, requestedSlug)
		switch {
		case errors.Is(lookupErr, pgx.ErrNoRows):
			uniqueSlug = requestedSlug
		case lookupErr == nil && atRequestedSlug.ID == created.GramOrganizationID:
			// The webhook can have inserted this same organization while the
			// WorkOS request was in flight. In that case the requested slug is
			// already ours, not a collision that needs a suffix.
			uniqueSlug = requestedSlug
		case lookupErr == nil:
			found, findErr := orgslug.FindUnique(ctx, queries, requestedSlug)
			if findErr != nil {
				return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("find unique requested organization slug: %w", findErr), organizationCreationUncertain).LogError(ctx, logger)
			}
			uniqueSlug = found
		default:
			return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("look up requested organization slug: %w", lookupErr), organizationCreationUncertain).LogError(ctx, logger)
		}
	}

	existing, err := queries.GetOrganizationMetadata(ctx, created.GramOrganizationID)
	switch {
	case err == nil && uniqueSlug == "":
		uniqueSlug = existing.Slug
	case (err == nil || errors.Is(err, pgx.ErrNoRows)) && uniqueSlug != "":
		// The explicit slug wins over a row inserted by the WorkOS webhook for
		// this same create. That row derived its slug from the display name and
		// has not represented an operator choice yet.
	case errors.Is(err, pgx.ErrNoRows):
		// Seeded with the WorkOS organization ID rather than randomness so a
		// retry of the same create competes for one advisory-lock key instead
		// of two.
		base, baseErr := orgslug.StableBase(name, created.WorkOSOrganizationID)
		if baseErr != nil {
			return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("derive organization slug: %w", baseErr), organizationCreationUncertain).LogError(ctx, logger)
		}
		if lockErr := queries.LockOrganizationSlug(ctx, base); lockErr != nil {
			return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("lock organization slug: %w", lockErr), organizationCreationUncertain).LogError(ctx, logger)
		}

		// Read again now that the lock is held. The read above was taken before
		// it, and under READ COMMITTED the sync activity can hold the lock,
		// insert this very row under slug base, and commit in the gap. Deciding
		// from the stale read would then hand back a suffixed variant, and the
		// upsert below writes slug unconditionally, so it would overwrite a slug
		// already serving in the organization's URL.
		afterLock, reReadErr := queries.GetOrganizationMetadata(ctx, created.GramOrganizationID)
		switch {
		case reReadErr == nil:
			uniqueSlug = afterLock.Slug
		case errors.Is(reReadErr, pgx.ErrNoRows):
			found, findErr := orgslug.FindUnique(ctx, queries, base)
			if findErr != nil {
				return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("find unique organization slug: %w", findErr), organizationCreationUncertain).LogError(ctx, logger)
			}
			uniqueSlug = found
		default:
			return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("look up organization after slug lock: %w", reReadErr), organizationCreationUncertain).LogError(ctx, logger)
		}
	default:
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("look up organization before create: %w", err), organizationCreationUncertain).LogError(ctx, logger)
	}

	// Keyed on the derived ID with ON CONFLICT (id) DO UPDATE, so a webhook that
	// already created this organization is updated rather than duplicated. The
	// FromWorkOS variants of this query are for the sync path and would insert a
	// second row here.
	org, inserted, err := queries.UpsertOrganizationMetadataWithCreation(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:   created.GramOrganizationID,
		Name: name,
		Slug: uniqueSlug,
		// The unique index over workos_id is what turns a diverging ID
		// derivation into a loud failure instead of a duplicate.
		WorkosID: conv.ToPGText(created.WorkOSOrganizationID),
		// On insert this changes nothing: the query already coalesces a null
		// whitelisted to FALSE. It is a statement of intent at the call site
		// rather than the mechanism, and it does carry weight on the conflict
		// arm, where a null would preserve whatever the existing row holds and
		// FALSE states that an operator creating an organization is not
		// whitelisting it.
		Whitelisted: pgtype.Bool{Bool: false, Valid: true},
		// Records the prospect flow this create starts. The conflict arm above
		// is reachable — the WorkOS webhook can have inserted the row already —
		// and that path records no source, so writing it here is what makes the
		// two orderings agree.
		CreationSource: conv.ToPGText(orgprovision.SourcePlatformAdmin),
		DefaultHost:    s.newOrganizationDefaultHost,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create organization metadata: %w", err), organizationCreationUncertain).LogError(ctx, logger)
	}

	// While self-serve is switched off, an organization row inserted from
	// WorkOS (by this upsert, or by the sync activity winning the race above)
	// starts disabled. Staff creation is exempt from the switch, so lift that
	// quarantine. Only the quarantine applied at insert is cleared: a later
	// disable, such as a WorkOS organization.deleted the sync applied before
	// this upsert, is kept.
	if org.DisabledAt.Valid {
		lifted, err := queries.EnableOrganizationQuarantinedAtCreation(ctx, org.ID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("lift self-serve quarantine on staff-created organization: %w", err), organizationCreationUncertain).LogError(ctx, logger)
		}
		if lifted > 0 {
			org.DisabledAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
		}
	}

	if err := authz.SeedSystemRoleGrantsTx(ctx, tx, org.ID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("provision organization access defaults: %w", err), organizationCreationUncertain).LogError(ctx, logger)
	}
	if err := authz.SeedPersonalAuthClientDefaultTx(ctx, tx, org.ID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("provision auth client defaults: %w", err), organizationCreationUncertain).LogError(ctx, logger)
	}

	if err := productfeatures.SeedNewOrganizationDefaultsTx(ctx, tx, org.ID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("seed organization default entitlements: %w", err), organizationCreationUncertain).LogError(ctx, logger)
	}

	// The organization was just created in WorkOS, so it is new even when the
	// WorkOS webhook inserted its row first.
	actor, actorDisplayName, _ := adminActor(ctx)
	if err := usersessions.ProvisionNewOrganizationIssuerTx(ctx, tx, s.audit, s.organizationIssuerHosts, org.ID, actor, actorDisplayName); err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("provision organization inbound session issuer: %w", err), organizationCreationUncertain).LogError(ctx, logger)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("commit organization creation transaction: %w", err), organizationCreationUncertain).LogError(ctx, logger)
	}
	if inserted {
		s.orgCreations.RecordCreated(ctx, org, "")
	}

	result, err := s.readOrganizationAfterWrite(ctx, org.ID, "fetch organization after create")
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, organizationCreationUncertain)
	}
	return result, nil
}

// RearmTrial atomically replaces trial_demotion with the active-trial key policy.
func (s *Service) RearmTrial(ctx context.Context, payload *gen.RearmTrialPayload) (*gen.AdminOrganization, error) {
	if payload.Days < constants.MinTrialRearmDays || payload.Days > constants.MaxTrialRearmDays {
		return nil, oops.E(oops.CodeInvalid, nil, "days must be between %d and %d", constants.MinTrialRearmDays, constants.MaxTrialRearmDays)
	}

	logger := s.logger.With(attr.SlogOrganizationID(payload.ID))
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin trial re-arm transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	trials := trialsRepo.New(tx)
	lockedTrial, err := trials.LockTrialLifecycle(ctx, payload.ID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		_ = tx.Rollback(ctx)
		return nil, s.rejectTrialChange(ctx, logger, payload.ID, "look up organization after unrearmed trial", "organization has no demoted enterprise trial to re-arm")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lock trial lifecycle for re-arm").LogError(ctx, logger)
	}

	if lockedTrial.ConvertedAt.Valid {
		_ = tx.Rollback(ctx)
		return nil, s.rejectTrialChange(ctx, logger, payload.ID, "look up organization after unrearmed trial", "organization has no demoted enterprise trial to re-arm")
	}

	retryOperations, auditErr := repo.New(tx).AdminGetEnterpriseTrialRetryOperationIDs(ctx, payload.ID)
	if auditErr != nil {
		return nil, oops.E(oops.CodeUnexpected, auditErr, "check trial generation audit operations").LogError(ctx, logger)
	}
	armOperationID, armErr := uuid.Parse(retryOperations.ArmOperationID)
	rearmArmOperationID, rearmErr := uuid.Parse(retryOperations.RearmArmOperationID)

	if !lockedTrial.DemotedAt.Valid {
		sameGeneration := armErr == nil && rearmErr == nil && armOperationID == rearmArmOperationID && retryOperations.MatchingRearmCount == 1
		if sameGeneration && lockedTrial.EndsAt.Valid && lockedTrial.EndsAt.Time.After(time.Now()) {
			if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
				return nil, oops.E(oops.CodeUnexpected, rollbackErr, "close trial re-arm retry transaction").LogError(ctx, logger)
			}
			s.updateTrialFeatureCache(ctx, payload.ID)
			if err := s.reconcileRearmedTrialKeys(ctx, logger, payload.ID, openrouter.AllKeyTypes); err != nil {
				return nil, err
			}
			return s.readOrganizationAfterWrite(ctx, payload.ID, "fetch organization after trial re-arm retry")
		}

		_ = tx.Rollback(ctx)
		return nil, s.rejectTrialChange(ctx, logger, payload.ID, "look up organization after unrearmed trial", "organization has no demoted enterprise trial to re-arm")
	}
	if armErr != nil {
		_ = tx.Rollback(ctx)
		return nil, s.rejectTrialChange(ctx, logger, payload.ID, "look up organization after unaudited trial", "organization trial generation has no valid arm operation")
	}

	// The lifecycle row is locked first. Every transaction advisory lock then
	// follows in canonical order before any key-row access.
	for _, keyType := range openrouter.AllKeyTypes {
		if err := openrouter.AcquireAPIKeyBillingTransactionLock(ctx, tx, payload.ID, keyType); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock openrouter %s key for trial re-arm", keyType).LogError(ctx, logger)
		}
	}

	rearmed, err := trials.RearmTrial(ctx, trialsRepo.RearmTrialParams{OrganizationID: payload.ID, RearmForDays: conv.SafeInt32(payload.Days)})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "re-arm locked trial").LogError(ctx, logger)
	}

	desiredLimit, ok := openrouter.DefaultCreditLimit(s.staffOrg, payload.ID, billing.Tier(rearmed.Tier), true)
	if !ok || desiredLimit <= 0 {
		return nil, oops.E(oops.CodeUnexpected, nil, "trial tier %q has no OpenRouter credit policy", rearmed.Tier).LogError(ctx, logger)
	}

	reconcile := make([]openrouter.KeyType, 0, len(openrouter.AllKeyTypes))
	keyAccessChanged := false
	for _, keyType := range openrouter.AllKeyTypes {
		_, change, removeErr := s.openRouter.RemoveAPIKeyDisableCauseWithDB(ctx, tx, payload.ID, keyType, openrouter.DisableCauseTrialDemotion, &desiredLimit)
		switch {
		case errors.Is(removeErr, ErrOpenRouterUnavailable):
			return nil, oops.E(oops.CodeInvalid, removeErr, "this server cannot update model provider key lifecycle state")
		case removeErr != nil:
			return nil, oops.E(oops.CodeUnexpected, removeErr, "remove trial demotion cause from openrouter %s key", keyType).LogError(ctx, logger)
		}
		keyAccessChanged = keyAccessChanged || change.KeyAccessChanged
		if change.KeyAccessChanged {
			reconcile = append(reconcile, keyType)
		}
	}

	organization, err := trials.RestoreOrganizationFromTrial(ctx, trialsRepo.RestoreOrganizationFromTrialParams{OrganizationID: payload.ID, AccountType: rearmed.Tier})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "restore organization from trial").LogError(ctx, logger)
	}
	if err := productfeatures.SetTrialRuntimeFeaturesTx(ctx, tx, payload.ID, true); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "restore trial runtime features").LogError(ctx, logger)
	}

	actor, actorDisplayName, operatorEmail := adminActor(ctx)
	if err := s.audit.LogOrganizationEnterpriseTrialRearmed(ctx, tx, audit.LogOrganizationEnterpriseTrialRearmedEvent{
		OrganizationID: payload.ID, Actor: actor, ActorDisplayName: actorDisplayName, ActorSlug: nil,
		OrganizationName: organization.Name, OrganizationSlug: organization.Slug, AccountType: rearmed.Tier,
		TrialEndsAt: rearmed.EndsAt.Time, ArmAuditOperation: armOperationID.String(), KeyAccessChanged: keyAccessChanged,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log trial re-arm").LogError(ctx, logger)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit trial re-arm").LogError(ctx, logger)
	}

	s.updateTrialFeatureCache(ctx, payload.ID)
	if err := s.reconcileRearmedTrialKeys(ctx, logger, payload.ID, reconcile); err != nil {
		return nil, err
	}
	logger.InfoContext(ctx, "re-armed enterprise trial", attr.SlogAuthUserEmail(conv.PtrValOr(operatorEmail, "unknown")))
	return s.readOrganizationAfterWrite(ctx, payload.ID, "fetch organization after trial re-arm")
}

// StartTrial grants a new enterprise trial, either to an organization that has
// never trialled or to one whose previous trial expired without converting or
// being demoted.
//
// Key policy is recorded inside the same transaction as the grant, matching
// re-arm: a rollback must not leave live keys on an organization that is still
// without a running trial.
func (s *Service) StartTrial(ctx context.Context, payload *gen.StartTrialPayload) (*gen.AdminOrganization, error) {
	// Defence in depth against a non-HTTP caller: the design's bounds are
	// generated into the request decoder alone. Keep this on the wide
	// payload.Days, above the int32 narrowing, or 1<<32 + 1 truncates into range.
	if payload.Days < constants.MinTrialStartDays || payload.Days > constants.MaxTrialStartDays {
		return nil, oops.E(oops.CodeInvalid, nil, "days must be between %d and %d", constants.MinTrialStartDays, constants.MaxTrialStartDays)
	}

	logger := s.logger.With(attr.SlogOrganizationID(payload.ID))
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin trial start transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	lockedTrial, err := trialsRepo.New(tx).LockTrialLifecycle(ctx, payload.ID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Never trialled: ArmEnterpriseTrialTx inserts the row.
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lock trial lifecycle for start").LogError(ctx, logger)
	default:
		if lockedTrial.ConvertedAt.Valid || lockedTrial.DemotedAt.Valid || (lockedTrial.EndsAt.Valid && lockedTrial.EndsAt.Time.After(time.Now())) {
			_ = tx.Rollback(ctx)
			return nil, s.rejectTrialChange(ctx, logger, payload.ID, "look up organization after unstarted trial", "organization has no startable enterprise trial")
		}
	}

	// The lifecycle row is locked first when it exists. Every transaction
	// advisory lock then follows in canonical order before any key-row access.
	for _, keyType := range openrouter.AllKeyTypes {
		if err := openrouter.AcquireAPIKeyBillingTransactionLock(ctx, tx, payload.ID, keyType); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock openrouter %s key for trial start", keyType).LogError(ctx, logger)
		}
	}

	// The runtime gates ride along with the bundle: an expired trial's
	// demotion sweep turned them off, and a never-trialled organization only
	// has its signup defaults.
	seeder := func(ctx context.Context, tx pgx.Tx, organizationID string) error {
		if err := productfeatures.SeedEnterpriseTrialBundleTx(ctx, tx, organizationID); err != nil {
			return fmt.Errorf("seed enterprise trial bundle: %w", err)
		}
		if err := productfeatures.SetTrialRuntimeFeaturesTx(ctx, tx, organizationID, true); err != nil {
			return fmt.Errorf("enable trial runtime features: %w", err)
		}
		return nil
	}
	started, err := trials.ArmEnterpriseTrialTx(ctx, tx, trials.ArmParams{
		OrganizationID: payload.ID,
		Days:           conv.SafeInt32(payload.Days),
		Seeder:         seeder,
	})
	switch {
	case errors.Is(err, trials.ErrNotStartable):
		_ = tx.Rollback(ctx)
		return nil, s.rejectTrialChange(ctx, logger, payload.ID,
			"look up organization after unstarted trial",
			"organization has no startable enterprise trial")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "start trial").LogError(ctx, logger)
	}

	desiredLimit, ok := openrouter.DefaultCreditLimit(s.staffOrg, payload.ID, billing.Tier(started.Tier), true)
	if !ok || desiredLimit <= 0 {
		return nil, oops.E(oops.CodeUnexpected, nil, "trial tier %q has no OpenRouter credit policy", started.Tier).LogError(ctx, logger)
	}

	reconcile := make([]openrouter.KeyType, 0, len(openrouter.AllKeyTypes))
	for _, keyType := range openrouter.AllKeyTypes {
		_, change, removeErr := s.openRouter.RemoveAPIKeyDisableCauseWithDB(ctx, tx, payload.ID, keyType, openrouter.DisableCauseTrialDemotion, &desiredLimit)
		switch {
		case errors.Is(removeErr, ErrOpenRouterUnavailable):
			return nil, oops.E(oops.CodeInvalid, removeErr, "this server cannot update model provider key lifecycle state")
		case removeErr != nil:
			return nil, oops.E(oops.CodeUnexpected, removeErr, "remove trial demotion cause from openrouter %s key", keyType).LogError(ctx, logger)
		}
		if change.KeyAccessChanged {
			reconcile = append(reconcile, keyType)
		}
	}

	actor, actorDisplayName, operatorEmail := adminActor(ctx)
	if err := s.audit.LogOrganizationEnterpriseTrialStarted(ctx, tx, audit.LogOrganizationEnterpriseTrialStartedEvent{
		OrganizationID:   payload.ID,
		Actor:            actor,
		ActorDisplayName: actorDisplayName,
		ActorSlug:        nil,
		OrganizationName: started.OrganizationName,
		OrganizationSlug: started.OrganizationSlug,
		AccountType:      started.Tier,
		TrialEndsAt:      started.EndsAt,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log trial start").LogError(ctx, logger)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit trial start transaction").LogError(ctx, logger)
	}

	s.updateStartedTrialFeatureCache(ctx, payload.ID)
	if err := s.reconcileRearmedTrialKeys(ctx, logger, payload.ID, reconcile); err != nil {
		return nil, err
	}

	logger.InfoContext(ctx, "started enterprise trial",
		attr.SlogAuthUserEmail(conv.PtrValOr(operatorEmail, "unknown")),
	)

	return s.readOrganizationAfterWrite(ctx, payload.ID, "fetch organization after trial start")
}

func (s *Service) updateTrialFeatureCache(ctx context.Context, organizationID string) {
	s.updateEnabledFeatureCache(ctx, organizationID, productfeatures.TrialRuntimeFeatures)
}

func (s *Service) updateStartedTrialFeatureCache(ctx context.Context, organizationID string) {
	features := make([]productfeatures.Feature, 0, len(productfeatures.EnterpriseAccessBundle)+len(productfeatures.TrialRuntimeFeatures)+1)
	features = append(features, productfeatures.EnterpriseAccessBundle...)
	features = append(features, productfeatures.TrialRuntimeFeatures...)
	features = append(features, productfeatures.FeatureSkills)
	s.updateEnabledFeatureCache(ctx, organizationID, features)
}

func (s *Service) updateEnabledFeatureCache(ctx context.Context, organizationID string, features []productfeatures.Feature) {
	seen := make(map[productfeatures.Feature]struct{}, len(features))
	for _, feature := range features {
		if _, dup := seen[feature]; dup {
			continue
		}
		seen[feature] = struct{}{}
		s.productFeatures.UpdateFeatureCache(ctx, organizationID, feature, true)
	}
}

func (s *Service) reconcileRearmedTrialKeys(ctx context.Context, logger *slog.Logger, organizationID string, keyTypes []openrouter.KeyType) error {
	for _, keyType := range keyTypes {
		if err := s.openRouter.ReconcileAPIKeyDisabled(ctx, organizationID, keyType); err != nil {
			return oops.E(oops.CodeGatewayError, err, "reconcile openrouter %s key after trial re-arm", keyType).LogError(ctx, logger)
		}
	}
	return nil
}

// adminActor identifies the operator behind an admin-app write. An admin session
// carries an OIDC subject rather than a Speakeasy user id, and a call without one
// records the system actor the demotion sweeper uses. The email is returned
// separately for private structured logs.
func adminActor(ctx context.Context) (actor urn.Principal, displayName, operatorEmail *string) {
	authCtx, ok := contextvalues.GetAdminAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.OIDCSubject == "" {
		return urn.NewPrincipal(urn.PrincipalTypeUser, "system"), nil, nil
	}

	name := strings.TrimSpace(authCtx.Name)
	if name == "" {
		name = strings.TrimSpace(authCtx.Email)
	}

	return urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.OIDCSubject), conv.PtrEmpty(name), conv.PtrEmpty(authCtx.Email)
}

// readOrganizationAfterWrite returns the organization a write just landed on.
// The read is keyed on id alone because every admin write is, so resolving a
// slug here could return a different organization than the one written.
func (s *Service) readOrganizationAfterWrite(ctx context.Context, id string, errMsg string) (*gen.AdminOrganization, error) {
	row, err := repo.New(s.db).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{
		ID:        id,
		AllowSlug: false,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "%s", errMsg).LogError(ctx, s.logger)
	}

	return s.adminOrganizationDetail(ctx, row)
}

func (s *Service) GetOrganization(ctx context.Context, payload *gen.GetOrganizationPayload) (*gen.AdminOrganization, error) {
	row, err := repo.New(s.db).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{
		ID:        payload.IDOrSlug,
		AllowSlug: true,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lookup organization by id or slug").LogError(ctx, s.logger)
	}
	return s.adminOrganizationDetail(ctx, row)
}

// adminOrganizationDetail is the record view of one organization: the mapped
// row plus the other organizations that offered the same card as its latest
// one, so staff can see a card that is reused across organizations.
func (s *Service) adminOrganizationDetail(ctx context.Context, row repo.AdminGetOrganizationRow) (*gen.AdminOrganization, error) {
	organization := s.adminOrganizationFromGetRow(row)
	if !row.TrialCardAddedAt.Valid {
		return organization, nil
	}

	sharing, err := trialsRepo.New(s.db).ListOrganizationsSharingTrialCard(ctx, row.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organizations sharing trial card").LogError(ctx, s.logger)
	}
	organization.OrganizationsSharingTrialCard = trialCardSharingOrganizations(sharing)

	return organization, nil
}

// trialCardSharingOrganizations projects the sharing rows without the card or
// Stripe identifiers, which stay server-side.
func trialCardSharingOrganizations(rows []trialsRepo.ListOrganizationsSharingTrialCardRow) []*gen.AdminTrialCardSharingOrganization {
	organizations := make([]*gen.AdminTrialCardSharingOrganization, 0, len(rows))
	for _, row := range rows {
		organizations = append(organizations, &gen.AdminTrialCardSharingOrganization{
			ID:              row.OrganizationID,
			Name:            row.OrganizationName,
			Slug:            row.OrganizationSlug,
			CardAddedAt:     row.OfferedAt.Time.Format(time.RFC3339),
			RejectionReason: conv.FromPGText[string](row.RejectionReason),
		})
	}
	return organizations
}

// adminOrganizationFromGetRow maps the record row alone. The organizations
// sharing its trial card need a second read, which adminOrganizationDetail adds.
func (s *Service) adminOrganizationFromGetRow(row repo.AdminGetOrganizationRow) *gen.AdminOrganization {
	return &gen.AdminOrganization{
		ID:                                       row.ID,
		Name:                                     row.Name,
		Slug:                                     row.Slug,
		AccountType:                              row.AccountType,
		WorkosID:                                 conv.FromPGText[string](row.WorkosID),
		WorkosDashboardURL:                       s.workosDashboardURL(row.WorkosID),
		StripeCustomerID:                         conv.FromPGText[string](row.StripeCustomerID),
		StripeSubscriptionID:                     conv.FromPGText[string](row.StripeSubscriptionID),
		StripeCustomerDashboardURL:               s.stripeCustomerDashboardURL(row.StripeCustomerID),
		StripeSubscriptionDashboardURL:           s.stripeSubscriptionDashboardURL(row.StripeSubscriptionID),
		Whitelisted:                              row.Whitelisted,
		NonMarketingEmailSuppressedAt:            pgTimestampPtr(row.NonMarketingEmailSuppressedAt),
		NonMarketingEmailAutomaticallySuppressed: new(row.TrialDemotedAt.Valid && !row.TrialConvertedAt.Valid),
		DisabledAt:                               pgTimestampPtr(row.DisabledAt),
		TrialState:                               &row.TrialState,
		TrialTier:                                conv.FromPGText[string](row.TrialTier),
		TrialEndsAt:                              pgTimestampPtr(row.TrialEndsAt),
		TrialConvertedAt:                         pgTimestampPtr(row.TrialConvertedAt),
		TrialDemotedAt:                           pgTimestampPtr(row.TrialDemotedAt),
		TrialCardAddedAt:                         pgTimestampPtr(row.TrialCardAddedAt),
		TrialCardRejectionReason:                 conv.FromPGText[string](row.TrialCardRejectionReason),
		OrganizationsSharingTrialCard:            nil,
		CreationSource:                           conv.FromPGText[string](row.CreationSource),
		AdoptionDashboardURL:                     conv.FromPGText[string](row.AdoptionDashboardUrl),
		MemberCount:                              int(row.MemberCount),
		CreatedAt:                                row.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:                                row.UpdatedAt.Time.Format(time.RFC3339),
		Internal:                                 row.Internal,
	}
}

func (s *Service) adminOrganizationFromRow(row repo.AdminListOrganizationsRow) *gen.AdminOrganization {
	return &gen.AdminOrganization{
		ID:                                       row.ID,
		Name:                                     row.Name,
		Slug:                                     row.Slug,
		AccountType:                              row.AccountType,
		WorkosID:                                 conv.FromPGText[string](row.WorkosID),
		WorkosDashboardURL:                       s.workosDashboardURL(row.WorkosID),
		StripeCustomerID:                         conv.FromPGText[string](row.StripeCustomerID),
		StripeSubscriptionID:                     conv.FromPGText[string](row.StripeSubscriptionID),
		StripeCustomerDashboardURL:               s.stripeCustomerDashboardURL(row.StripeCustomerID),
		StripeSubscriptionDashboardURL:           s.stripeSubscriptionDashboardURL(row.StripeSubscriptionID),
		Whitelisted:                              row.Whitelisted,
		NonMarketingEmailSuppressedAt:            nil,
		NonMarketingEmailAutomaticallySuppressed: nil,
		DisabledAt:                               pgTimestampPtr(row.DisabledAt),
		TrialState:                               &row.TrialState,
		TrialTier:                                nil,
		TrialEndsAt:                              pgTimestampPtr(row.TrialEndsAt),
		TrialConvertedAt:                         nil,
		TrialDemotedAt:                           nil,
		Internal:                                 row.Internal,
		// The list reads neither. Each sharing lookup is a second query, so
		// only the record view pays for it.
		TrialCardAddedAt:              nil,
		TrialCardRejectionReason:      nil,
		OrganizationsSharingTrialCard: nil,
		// The list does not select it. The record view asks for one organization
		// and reads it there, like trial_tier above.
		CreationSource:       nil,
		AdoptionDashboardURL: nil,
		MemberCount:          int(row.MemberCount),
		CreatedAt:            row.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:            row.UpdatedAt.Time.Format(time.RFC3339),
	}
}

func pgTimestampPtr(t pgtype.Timestamptz) *string {
	if !t.Valid {
		return nil
	}
	s := t.Time.Format(time.RFC3339)
	return &s
}
