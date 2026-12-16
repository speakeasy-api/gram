package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/internalsessionissuers"
	"github.com/speakeasy-api/gram/server/internal/management/readmodel"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
)

// JWTAuthenticator validates Platform MCP access tokens. A token is accepted
// only on the platform origin it was minted for: its issuer and audience must
// equal the resource of the origin the request arrived on (RFC 8707), so a
// token minted on one platform host is rejected on another.
type JWTAuthenticator struct {
	signer      *sessiontokens.Signer
	store       *platformrepo.Queries
	credentials *CredentialCodec
	userBlock   *userblock.Gate
	logger      *slog.Logger

	// baseURL is the configured server URL, whose resource applies to
	// requests that carry no platform origin.
	baseURL *url.URL
}

func NewJWTAuthenticator(signer *sessiontokens.Signer, db *pgxpool.Pool, encryptionClient *encryption.Client, baseURL *url.URL) (*JWTAuthenticator, error) {
	if baseURL == nil || baseURL.Scheme == "" || baseURL.Host == "" {
		return nil, errors.New("platform MCP authenticator requires a base URL")
	}
	credentials, err := NewCredentialCodec(encryptionClient)
	if err != nil {
		return nil, fmt.Errorf("create platform MCP credential codec: %w", err)
	}
	return &JWTAuthenticator{
		signer:      signer,
		store:       platformrepo.New(db),
		credentials: credentials,
		userBlock:   userblock.NewGate(db),
		logger:      nil,
		baseURL:     baseURL,
	}, nil
}

// WithLogger sets the logger that records refusals of blocked users.
func (a *JWTAuthenticator) WithLogger(logger *slog.Logger) *JWTAuthenticator {
	if a != nil {
		a.logger = logger
	}
	return a
}

func (a *JWTAuthenticator) Authenticate(ctx context.Context, token string) (Principal, error) {
	if a.signer == nil || a.store == nil || a.credentials == nil || a.baseURL == nil {
		return Principal{}, ErrUnavailable
	}

	resource := platformResource(platformBaseURL(ctx, a.baseURL))
	claims, err := a.signer.ValidateExactAudience(token, resource)
	if err != nil || claims.Issuer != resource {
		return Principal{}, ErrUnauthorized
	}
	subject, err := urn.ParseSessionSubject(claims.Subject)
	if err != nil || subject.Kind != urn.SessionSubjectKindUser {
		return Principal{}, ErrUnauthorized
	}

	organizationID, err := a.credentials.OrganizationID(accessJTICredential, claims.ID)
	if err != nil {
		return Principal{}, ErrUnauthorized
	}
	session, err := a.store.GetActivePlatformMCPSessionByJTI(ctx, platformrepo.GetActivePlatformMCPSessionByJTIParams{
		OrganizationID: organizationID,
		Jti:            claims.ID,
	})
	if err != nil {
		return Principal{}, jwtAuthenticationStoreError(err)
	}
	if session.SubjectUrn != subject.String() || session.ClientID != claims.ClientID || session.ConnectionGeneration != session.ActiveGeneration {
		return Principal{}, ErrUnauthorized
	}
	if a.userBlock != nil {
		blocked, err := a.userBlock.Blocked(ctx, subject.ID)
		if err != nil {
			return Principal{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		if blocked {
			if a.logger != nil {
				userblock.LogRefusal(ctx, a.logger, "platform_mcp", subject.ID)
			}
			return Principal{}, ErrUnauthorized
		}
	}

	return Principal{
		Surface:        SurfacePlatformMCP,
		UserID:         subject.ID,
		OrganizationID: session.OrganizationID,
		ConnectionID:   session.ConnectionID.String(),
		Generation:     session.ConnectionGeneration.String(),
		ClientID:       session.ClientID,
	}, nil
}

type LiveOrgAdminAuthorizer struct {
	db           *pgxpool.Pool
	engine       *authz.Engine
	dashboardURL *url.URL
	serverURL    *url.URL
}

func jwtAuthenticationStoreError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnauthorized
	}
	return fmt.Errorf("%w: lookup active platform mcp session: %w", ErrUnavailable, err)
}

func NewLiveOrgAdminAuthorizer(db *pgxpool.Pool, engine *authz.Engine) *LiveOrgAdminAuthorizer {
	return &LiveOrgAdminAuthorizer{db: db, engine: engine, dashboardURL: nil, serverURL: nil}
}

func (a *LiveOrgAdminAuthorizer) WithDashboardURL(dashboardURL *url.URL) *LiveOrgAdminAuthorizer {
	if a != nil && validDashboardURL(dashboardURL) {
		copyURL := *dashboardURL
		a.dashboardURL = &copyURL
	}
	return a
}

// WithServerURL sets the configured server URL, which tells an extra platform
// host apart from the canonical one when building request-access links.
func (a *LiveOrgAdminAuthorizer) WithServerURL(serverURL *url.URL) *LiveOrgAdminAuthorizer {
	if a != nil && serverURL != nil && serverURL.Host != "" {
		copyURL := *serverURL
		a.serverURL = &copyURL
	}
	return a
}

// LiveOrganizationSelector returns active organization memberships. Per-call
// RBAC determines what the user may do after connecting.
type LiveOrganizationSelector struct {
	db         *pgxpool.Pool
	authorizer Authorizer
}

func NewLiveOrganizationSelector(db *pgxpool.Pool, authorizer Authorizer) *LiveOrganizationSelector {
	return &LiveOrganizationSelector{db: db, authorizer: authorizer}
}

func (s *LiveOrganizationSelector) EligibleOrganizations(ctx context.Context, userID string) ([]OrganizationOption, error) {
	if s == nil || s.db == nil || s.authorizer == nil || userID == "" {
		return nil, ErrUnavailable
	}
	organizations, err := organizationsrepo.New(s.db).ListOrganizationsForUser(ctx, pgtype.Text{String: userID, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("list organizations for Platform MCP selection: %w", err)
	}
	options := make([]OrganizationOption, 0, len(organizations))
	for _, organization := range organizations {
		principal := Principal{UserID: userID, OrganizationID: organization.ID, ConnectionID: "", Generation: "", ClientID: "", Surface: SurfacePlatformMCP}
		if err := s.authorizer.RequireLiveMembership(ctx, principal); err != nil {
			if isAuthorizationDenied(err) {
				continue
			}
			return nil, fmt.Errorf("check organization membership eligibility: %w", err)
		}
		options = append(options, OrganizationOption{ID: organization.ID, Name: organization.Name, WorkOSID: organization.WorkosID.String})
	}
	return options, nil
}

func isAuthorizationDenied(err error) bool {
	if errors.Is(err, ErrForbidden) {
		return true
	}
	var shareable *oops.ShareableError
	return errors.As(err, &shareable) && shareable.Code == oops.CodeForbidden
}

func (a *LiveOrgAdminAuthorizer) RequireLiveMembership(ctx context.Context, principal Principal) error {
	if a == nil || a.db == nil || principal.UserID == "" || principal.OrganizationID == "" {
		return ErrUnavailable
	}
	// A disabled organization denies exactly like a lapsed membership. Every
	// Platform MCP request and OAuth exchange passes through here, so
	// disabling an organization also cuts off tokens issued before it.
	member, err := platformrepo.New(a.db).HasActiveMembershipInEnabledOrganization(ctx, platformrepo.HasActiveMembershipInEnabledOrganizationParams{
		UserID:         principal.UserID,
		OrganizationID: principal.OrganizationID,
	})
	if err != nil {
		return fmt.Errorf("check active organization membership: %w", err)
	}
	if !member {
		return ErrForbidden
	}
	return nil
}

// HasLiveOrgAdmin checks current membership and grants without recording a
// denied access challenge. Use it only for capability-shaped presentation; an
// attempted admin operation must still call RequireLiveOrgAdmin.
func (a *LiveOrgAdminAuthorizer) HasLiveOrgAdmin(ctx context.Context, principal Principal) (bool, error) {
	if a == nil || a.db == nil || a.engine == nil || principal.UserID == "" || principal.OrganizationID == "" {
		return false, ErrUnavailable
	}
	if err := a.RequireLiveMembership(ctx, principal); err != nil {
		return false, err
	}
	principals, err := authz.ResolveUserPrincipals(ctx, a.db, principal.OrganizationID, principal.UserID)
	if err != nil {
		return false, fmt.Errorf("resolve live admin principals: %w", err)
	}
	grants, err := authz.LoadGrants(ctx, a.db, principal.OrganizationID, principals)
	if err != nil {
		return false, fmt.Errorf("load live admin grants: %w", err)
	}
	allowed, err := authz.GrantsAuthorize(grants, authz.Org(authz.OrgIDFrom(principal.OrganizationID)).Admin())
	if err != nil {
		return false, fmt.Errorf("authorize live admin grants: %w", err)
	}
	return allowed, nil
}

func (a *LiveOrgAdminAuthorizer) RequireLiveOrgAdmin(ctx context.Context, principal Principal) error {
	if a == nil || a.db == nil || a.engine == nil || principal.UserID == "" || principal.OrganizationID == "" {
		return ErrUnavailable
	}
	if err := a.RequireLiveMembership(ctx, principal); err != nil {
		return err
	}

	principals, err := authz.ResolveUserPrincipals(ctx, a.db, principal.OrganizationID, principal.UserID)
	if err != nil {
		return fmt.Errorf("resolve live admin principals: %w", err)
	}
	grants, err := authz.LoadGrants(ctx, a.db, principal.OrganizationID, principals)
	if err != nil {
		return fmt.Errorf("load live admin grants: %w", err)
	}
	if err := a.engine.EvaluateLoadedGrants(ctx, grants, authz.Org(authz.OrgIDFrom(principal.OrganizationID)).Admin()); err != nil {
		return fmt.Errorf("require live org admin: %w", err)
	}
	return nil
}

type PostgresNewModelEligibility struct {
	store *platformrepo.Queries
}

func NewPostgresNewModelEligibility(db *pgxpool.Pool) *PostgresNewModelEligibility {
	return &PostgresNewModelEligibility{store: platformrepo.New(db)}
}

func (e *PostgresNewModelEligibility) EligibleForPlatformMCP(ctx context.Context, organizationID string) (bool, error) {
	if e == nil || e.store == nil || organizationID == "" {
		return false, ErrUnavailable
	}
	eligible, err := e.store.IsPlatformMCPNewModelEligible(ctx, organizationID)
	if err != nil {
		return false, fmt.Errorf("check Platform MCP new-model eligibility: %w", err)
	}
	return eligible, nil
}

// Lifecycle is the safe management projection for the active organization. It
// deliberately excludes OAuth client, subject, token, JTI, and session values.
type Lifecycle struct {
	DefaultProjectID     string
	MarketplacePublished bool
	Connections          []LifecycleConnection
}

type LifecycleConnection struct {
	ID             string
	AuthorizedAt   *time.Time
	ReauthorizedAt *time.Time
	Ready          bool
}

type PostgresLifecycleStore struct {
	store *platformrepo.Queries
	oauth *PostgresOAuthStore
}

func NewPostgresLifecycleStore(db *pgxpool.Pool) *PostgresLifecycleStore {
	return &PostgresLifecycleStore{store: platformrepo.New(db), oauth: NewPostgresOAuthStore(db)}
}

func (s *PostgresLifecycleStore) GetLifecycle(ctx context.Context, organizationID string) (Lifecycle, error) {
	if s == nil || s.store == nil || organizationID == "" {
		return Lifecycle{}, ErrUnavailable
	}
	row, err := s.store.GetPlatformMCPLifecycle(ctx, organizationID)
	if err != nil {
		return Lifecycle{}, fmt.Errorf("get Platform MCP lifecycle: %w", err)
	}
	connections, err := s.store.ListPlatformMCPConnections(ctx, organizationID)
	if err != nil {
		return Lifecycle{}, fmt.Errorf("list Platform MCP connections: %w", err)
	}
	lifecycle := Lifecycle{
		DefaultProjectID:     uuidString(row.DefaultProjectID),
		MarketplacePublished: row.MarketplacePublished,
		Connections:          make([]LifecycleConnection, 0, len(connections)),
	}
	for _, connection := range connections {
		lifecycle.Connections = append(lifecycle.Connections, LifecycleConnection{
			ID:             connection.ID.String(),
			AuthorizedAt:   timePointer(connection.AuthorizedAt),
			ReauthorizedAt: timePointer(connection.ReauthorizedAt),
			Ready:          connection.Ready,
		})
	}
	return lifecycle, nil
}

func (s *PostgresLifecycleStore) RevokeConnection(ctx context.Context, organizationID, connectionID string, now time.Time) error {
	if s == nil || s.oauth == nil {
		return ErrUnavailable
	}
	return s.oauth.RevokeConnection(ctx, organizationID, connectionID, now)
}

type PostgresReadinessRecorder struct {
	store *platformrepo.Queries
}

func NewPostgresReadinessRecorder(db *pgxpool.Pool) *PostgresReadinessRecorder {
	return &PostgresReadinessRecorder{store: platformrepo.New(db)}
}

func (r *PostgresReadinessRecorder) RecordReady(ctx context.Context, principal Principal, _ time.Time) error {
	if r == nil || r.store == nil || principal.OrganizationID == "" || principal.ConnectionID == "" || principal.Generation == "" {
		return ErrUnavailable
	}
	connectionID, err := uuid.Parse(principal.ConnectionID)
	if err != nil {
		return fmt.Errorf("parse Platform MCP readiness connection id: %w", err)
	}
	generation, err := uuid.Parse(principal.Generation)
	if err != nil {
		return fmt.Errorf("parse Platform MCP readiness generation: %w", err)
	}
	if err := r.store.RecordPlatformMCPConnectionReady(ctx, platformrepo.RecordPlatformMCPConnectionReadyParams{
		OrganizationID:       principal.OrganizationID,
		ConnectionID:         uuid.NullUUID{UUID: connectionID, Valid: true},
		ConnectionGeneration: uuid.NullUUID{UUID: generation, Valid: true},
	}); err != nil {
		return fmt.Errorf("record Platform MCP connection readiness: %w", err)
	}
	return nil
}

type PostgresReader struct {
	// customDomainTargetSuffix is the normalized parent of designated CNAME destinations.
	customDomainTargetSuffix  string
	xaaReadiness              *xaaReadinessService
	freeTrial                 *FreeTrialStatus
	issuerGate                *internalsessionissuers.Gate
	logger                    *slog.Logger
	db                        *pgxpool.Pool
	reader                    *readmodel.Reader
	inventory                 *platformrepo.Queries
	auditLogs                 CustomerAuditReader
	inventoryCursor           *inventoryCursorCodec
	metadataVersionKey        []byte
	riskReads                 *RiskReadService
	riskAnalysisStatus        *RiskAnalysisStatusService
	riskFindings              riskFindingsLister
	riskFindingList           riskFindingListLister
	chatMetadata              *ChatMetadataService
	chatSearch                *ChatSearchService
	teamMemory                *TeamMemoryService
	mcpFeedback               *MCPFeedbackReadService
	organizationGateway       *OrganizationGatewayService
	inboundEMATrust           *InboundEMATrustService
	gatewaySessions           GatewaySessionManagement
	agentIdentityReads        *AgentIdentityReadService
	channelsAccess            *ChannelsAccessService
	dataExports               *DataExportReadService
	dataExportMutations       *dataExportMutationService
	dataExportRouteToggle     *DataExportRouteToggleService
	dataExportTestEvent       *DataExportTestEventService
	recentToolCalls           *RecentToolCallReadService
	connectionHealth          *ConnectionHealthService
	networkTraffic            MCPNetworkTrafficReader
	networkTrafficLogsEnabled FeatureChecker
	networkIngress            *NetworkIngressStatusService
	authz                     *authz.Engine
	identityGate              CanonicalIdentityGate
	shadowInventory           *ShadowInventoryService
	shadowDecisions           *ShadowDecisionService
	shadowAI                  *ShadowAIService
	deviceCoverage            *DeviceCoverageService
	gatewayActivity           *OrganizationGatewayActivityService
	reviewRequests            MCPReviewRequestService
	reviewRequestBudget       OperationBudget
	reviewLinks               ShadowMCPReviewLinker
	toolExposure              *MCPToolExposureService
	gateways                  *GatewayService
	deploymentRedeploy        *DeploymentRedeployService
	workloadAssertionReuse    *WorkloadAssertionReuseService
	projectLifecycle          *ProjectLifecycleService
	analytics                 *AnalyticsService
	widgets                   *WidgetService
	dashboards                *DashboardsService
	deviceProfiles            *DeviceProfilesService
	codeModeAvailable         CodeModeAvailability

	// organizationGatewayListing reports whether the organization gateway
	// lists a server. Nil leaves connection settings without that section.
	organizationGatewayListing OrganizationGatewayListingReader

	// functionsDisabled is true when the deployment runs with the disabled
	// Functions provider, so tools that work with function tools refuse.
	functionsDisabled bool
}

func NewPostgresReader(logger *slog.Logger, db *pgxpool.Pool) *PostgresReader {
	return &PostgresReader{
		customDomainTargetSuffix:   "",
		logger:                     logger.With(attr.SlogComponent("platformmcp")),
		db:                         db,
		reader:                     readmodel.New(db),
		inventory:                  platformrepo.New(db),
		auditLogs:                  nil,
		inventoryCursor:            nil,
		metadataVersionKey:         nil,
		riskReads:                  nil,
		riskAnalysisStatus:         nil,
		riskFindings:               nil,
		riskFindingList:            nil,
		chatMetadata:               nil,
		chatSearch:                 nil,
		teamMemory:                 nil,
		mcpFeedback:                nil,
		organizationGateway:        nil,
		inboundEMATrust:            nil,
		gatewaySessions:            nil,
		agentIdentityReads:         nil,
		channelsAccess:             nil,
		dataExports:                nil,
		dataExportMutations:        nil,
		dataExportRouteToggle:      nil,
		dataExportTestEvent:        nil,
		recentToolCalls:            nil,
		connectionHealth:           nil,
		networkTraffic:             nil,
		networkTrafficLogsEnabled:  nil,
		networkIngress:             nil,
		xaaReadiness:               nil,
		freeTrial:                  nil,
		issuerGate:                 nil,
		authz:                      nil,
		identityGate:               nil,
		shadowInventory:            nil,
		shadowDecisions:            nil,
		shadowAI:                   nil,
		deviceCoverage:             nil,
		gatewayActivity:            nil,
		reviewRequests:             nil,
		reviewRequestBudget:        OperationBudget{Connection: nil, Organization: nil},
		reviewLinks:                nil,
		toolExposure:               nil,
		gateways:                   nil,
		deploymentRedeploy:         nil,
		workloadAssertionReuse:     nil,
		projectLifecycle:           nil,
		analytics:                  nil,
		widgets:                    nil,
		dashboards:                 nil,
		deviceProfiles:             nil,
		codeModeAvailable:          nil,
		organizationGatewayListing: nil,
		functionsDisabled:          false,
	}
}

// WithCustomDomainTargetSuffix supplies the deployment's normalized CNAME suffix.
func (r *PostgresReader) WithCustomDomainTargetSuffix(suffix string) *PostgresReader {
	r.customDomainTargetSuffix = suffix
	return r
}

// WithFunctionsDisabled marks a deployment that runs with the disabled
// Functions provider, so creating an MCP server from functions refuses.
func (r *PostgresReader) WithFunctionsDisabled(disabled bool) *PostgresReader {
	if r != nil {
		r.functionsDisabled = disabled
	}
	return r
}

// WithCodeModeAvailability lets gateway connection settings report the
// discovery mode a gateway serves while Code Mode is unavailable.
func (r *PostgresReader) WithCodeModeAvailability(check CodeModeAvailability) *PostgresReader {
	if r != nil {
		r.codeModeAvailable = check
	}
	return r
}

// WithOrganizationGatewayListing lets MCP server connection settings report
// whether the organization gateway lists the server.
func (r *PostgresReader) WithOrganizationGatewayListing(reader OrganizationGatewayListingReader) *PostgresReader {
	if r != nil {
		r.organizationGatewayListing = reader
	}
	return r
}

func (r *PostgresReader) WithAuthorization(engine *authz.Engine) *PostgresReader {
	if r != nil {
		r.authz = engine
	}
	return r
}

// WithCanonicalIdentityGate folds a member's own-scope email the same way the
// telemetry APIs do, so their hook rows match either way.
func (r *PostgresReader) WithCanonicalIdentityGate(gate CanonicalIdentityGate) *PostgresReader {
	if r != nil {
		r.identityGate = gate
	}
	return r
}

// WithDeploymentRedeploy composes project snapshot redeployment; without it the
// tool retains its contract and returns a bounded unavailable refusal.
func (r *PostgresReader) WithDeploymentRedeploy(service *DeploymentRedeployService) *PostgresReader {
	if r != nil {
		r.deploymentRedeploy = service
	}
	return r
}

// WithToolExposure composes the reads and writes that decide which tools a
// hosted MCP server exposes. Without it the tools stay in the catalogue as
// stable refusals rather than disappearing from it.
func (r *PostgresReader) WithToolExposure(service *MCPToolExposureService) *PostgresReader {
	if r != nil {
		r.toolExposure = service
	}
	return r
}

// WithGateways composes gateway creation and membership changes. Without it
// the tools stay in the catalogue as stable refusals rather than disappearing.
func (r *PostgresReader) WithGateways(service *GatewayService) *PostgresReader {
	if r != nil {
		r.gateways = service
	}
	return r
}

// WithProjectLifecycle composes project creation and renaming. Without it the
// tools stay in the catalogue as stable refusals rather than disappearing.
func (r *PostgresReader) WithProjectLifecycle(service *ProjectLifecycleService) *PostgresReader {
	if r != nil {
		r.projectLifecycle = service
	}
	return r
}

// ResolveReviewProject preserves the existing approval-intake policy: asking
// needs no admin or MCP-specific grant, but the explicit project must be one the
// member may read. A failed organization or project boundary is deliberately
// indistinguishable from a missing project.
// pluginNamesVisible reports whether this caller may see plugin names and slugs
// on an MCP's memberships. list_plugins shows a member only the plugins
// assigned to them, so naming every plugin that carries a server would let a
// member read past that boundary through the inventory instead.
func (r *PostgresReader) pluginNamesVisible(ctx context.Context, principal Principal) bool {
	if r.authz == nil || principal.OrganizationID == "" {
		return false
	}
	// Decide asks which checks pass; Require asserts that they must. Asking
	// records the org:admin check as a filter, where Require would record every
	// ordinary member read as a denied requirement.
	decision, err := r.authz.Decide(ctx, authz.Org(authz.OrgIDFrom(principal.OrganizationID)).Admin())
	return err == nil && decision.AllAllowed
}

// redactPluginNames strips the human-readable plugin fields, leaving the
// opaque id the inventory already exposed.
func redactPluginNames(byMCPServer map[uuid.UUID][]MCPDistribution) {
	for id, memberships := range byMCPServer {
		for i := range memberships {
			memberships[i].PluginName = ""
			memberships[i].PluginSlug = ""
		}
		byMCPServer[id] = memberships
	}
}

func (r *PostgresReader) ResolveReviewProject(ctx context.Context, principal Principal, rawProjectID string) (ResolvedProject, error) {
	if r == nil || r.reader == nil || r.authz == nil || principal.OrganizationID == "" {
		return ResolvedProject{}, ErrUnavailable
	}
	projectID, err := uuid.Parse(rawProjectID)
	if err != nil {
		return ResolvedProject{}, oops.E(oops.CodeBadRequest, err, "project_id must be a UUID")
	}
	project, err := r.reader.GetProject(ctx, projectID, principal.OrganizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ResolvedProject{}, oops.E(oops.CodeNotFound, err, "project not found")
	}
	if err != nil {
		return ResolvedProject{}, fmt.Errorf("resolve platform MCP review project: %w", err)
	}
	if err := r.authz.Require(ctx, authz.Project(authz.ProjectIDOf(projectID)).Read()); err != nil {
		if isAuthorizationDenied(err) {
			return ResolvedProject{}, oops.E(oops.CodeNotFound, err, "project not found")
		}
		return ResolvedProject{}, err
	}
	return ResolvedProject{ID: project.ID, Name: project.Name, Slug: project.Slug}, nil
}

func (r *PostgresReader) WithReviewRequests(service MCPReviewRequestService, budget OperationBudget) *PostgresReader {
	if r != nil && service != nil && budget.valid() {
		r.reviewRequests = service
		r.reviewRequestBudget = budget
	}
	return r
}

// WithShadowMCPReviewLinks lets review-request tools return the dashboard page
// where a request is reviewed.
func (r *PostgresReader) WithShadowMCPReviewLinks(links ShadowMCPReviewLinker) *PostgresReader {
	if r != nil && links != nil {
		r.reviewLinks = links
	}
	return r
}

func (r *PostgresReader) WithShadowDecisions(service *ShadowDecisionService) *PostgresReader {
	if r != nil && service != nil && service.valid() {
		r.shadowDecisions = service
	}
	return r
}

func (r *PostgresReader) WithShadowInventory(service *ShadowInventoryService) *PostgresReader {
	if r != nil && service != nil && service.valid() {
		r.shadowInventory = service
	}
	return r
}

// WithRiskAnalysisStatus attaches the Watchdog analysis run-state reads. A nil
// or incomplete service leaves the tool served as a stub.
func (r *PostgresReader) WithRiskAnalysisStatus(service *RiskAnalysisStatusService) *PostgresReader {
	if r != nil && service.valid() {
		r.riskAnalysisStatus = service
	}
	return r
}

// WithRiskFindings attaches privacy-safe Watchdog finding reads behind a required
// dedicated budget. A missing budget leaves the tool unavailable.
func (r *PostgresReader) WithRiskFindings(service *RiskFindingsService, budget OperationBudget) *PostgresReader {
	if r != nil && service.valid() {
		r.riskFindings = &budgetedRiskFindings{service: service, budget: budget}
	}
	return r
}

// WithAnalytics attaches the analytics reads. A nil or incomplete service
// leaves the three tools served as stubs.
func (r *PostgresReader) WithAnalytics(service *AnalyticsService) *PostgresReader {
	if r != nil && service.valid() {
		r.analytics = service
	}
	return r
}

// WithDashboards attaches the dashboard tools. A nil or incomplete service
// leaves them listed with the same contract, answering unavailable.
func (r *PostgresReader) WithDashboards(service *DashboardsService) *PostgresReader {
	if r != nil && service.valid() {
		r.dashboards = service
	}
	return r
}

// WithDeviceProfiles attaches the device profile tools. A nil or incomplete
// service leaves them listed with the same contract, answering unavailable.
func (r *PostgresReader) WithDeviceProfiles(service *DeviceProfilesService) *PostgresReader {
	if r != nil && service.valid() {
		r.deviceProfiles = service
	}
	return r
}

// WithRiskFindingList attaches the per-finding reads behind the same required
// row-level budget as the Watchdog alerts. A missing budget leaves the tools
// served as stubs.
func (r *PostgresReader) WithRiskFindingList(service *RiskFindingListService, budget OperationBudget) *PostgresReader {
	if r != nil && service.valid() {
		r.riskFindingList = &budgetedRiskFindingList{service: service, budget: budget}
	}
	return r
}

// WithChatMetadata attaches the metadata-only chat listing. A nil or
// incomplete service leaves list_chats served as a stub.
func (r *PostgresReader) WithChatMetadata(service *ChatMetadataService) *PostgresReader {
	if r != nil && service.valid() {
		r.chatMetadata = service
	}
	return r
}

// WithChatSearch attaches explicitly authorized transcript search and reads.
func (r *PostgresReader) WithChatSearch(service *ChatSearchService) *PostgresReader {
	if r != nil && service.valid() {
		r.chatSearch = service
	}
	return r
}

// WithTeamMemory attaches the project team memory tools.
func (r *PostgresReader) WithTeamMemory(service *TeamMemoryService) *PostgresReader {
	if r != nil && service.valid() {
		r.teamMemory = service
	}
	return r
}

// WithMCPFeedback serves list_mcp_feedback.
func (r *PostgresReader) WithMCPFeedback(service *MCPFeedbackReadService) *PostgresReader {
	if r != nil && service.valid() {
		r.mcpFeedback = service
	}
	return r
}

// WithOrganizationGateway serves get_my_organization_gateway.
func (r *PostgresReader) WithOrganizationGateway(service *OrganizationGatewayService) *PostgresReader {
	if r != nil && service.valid() {
		r.organizationGateway = service
	}
	return r
}

// WithChannelsAccess serves get_my_channels_access. A nil or incomplete
// service leaves the tool registered as a stub, so it does not appear on and
// disappear from the catalogue as the rollout flips.
func (r *PostgresReader) WithChannelsAccess(service *ChannelsAccessService) *PostgresReader {
	if r != nil && service.valid() {
		r.channelsAccess = service
	}
	return r
}

func (r *PostgresReader) WithShadowAI(service *ShadowAIService) *PostgresReader {
	if r != nil && service.valid() {
		r.shadowAI = service
	}
	return r
}

// WithOrganizationGatewayActivity serves the organization-wide gateway
// activity read.
func (r *PostgresReader) WithOrganizationGatewayActivity(service *OrganizationGatewayActivityService) *PostgresReader {
	if r != nil && service.valid() {
		r.gatewayActivity = service
	}
	return r
}

// WithDeviceCoverage serves the MDM coverage reads.
func (r *PostgresReader) WithDeviceCoverage(service *DeviceCoverageService) *PostgresReader {
	if r != nil && service.valid() {
		r.deviceCoverage = service
	}
	return r
}

func (r *PostgresReader) setInventoryCursorKey(keyMaterial string) {
	codec, err := newInventoryCursorCodec(keyMaterial)
	if err == nil {
		r.inventoryCursor = codec
		r.metadataVersionKey = lifecycleMetadataVersionKey(keyMaterial)
	}
	if riskReads, riskErr := newRiskReadService(r.db, keyMaterial); riskErr == nil {
		r.riskReads = riskReads
	}
}

const (
	projectCandidatePageSize = 100
	maxProjectCandidates     = 1000
)

func (r *PostgresReader) ListProjects(ctx context.Context, principal Principal, input ListProjectsInput) (ListProjectsOutput, error) {
	if r.reader == nil || r.authz == nil {
		return ListProjectsOutput{}, ErrUnavailable
	}
	limit := boundedLimit(input.Limit)
	projects := make([]Project, 0, limit+1)
	filtered := false
	exhausted := false
	afterID := uuid.Nil
	candidatesRead := 0

	for len(projects) <= limit && candidatesRead < maxProjectCandidates {
		pageLimit := min(projectCandidatePageSize, maxProjectCandidates-candidatesRead)
		rows, err := r.reader.ListProjectsPage(ctx, principal.OrganizationID, afterID, int32(pageLimit)) // #nosec G115 -- both constants fit in int32.
		if err != nil {
			return ListProjectsOutput{}, fmt.Errorf("list platform mcp project page: %w", err)
		}
		if len(rows) == 0 {
			exhausted = true
			break
		}
		candidatesRead += len(rows)
		afterID = rows[len(rows)-1].ID

		checks := make([]authz.Check, 0, len(rows))
		for _, row := range rows {
			checks = append(checks, authz.Project(authz.ProjectIDOf(row.ID)).Read())
		}
		decisions, err := r.authz.Decide(ctx, checks...)
		if err != nil {
			return ListProjectsOutput{}, fmt.Errorf("filter platform mcp project page: %w", err)
		}
		for i, row := range rows {
			if !decisions.Each[i].Allowed {
				filtered = true
				continue
			}
			if len(projects) <= limit {
				projects = append(projects, Project{ID: row.ID.String(), Name: row.Name, Slug: row.Slug})
			}
		}
		if len(rows) < pageLimit {
			exhausted = true
			break
		}
	}

	projects, visibleTruncated := boundedRows(projects, limit)
	return ListProjectsOutput{
		Projects:              projects,
		Truncated:             visibleTruncated || !exhausted,
		authorizationFiltered: filtered,
	}, nil
}

func (r *PostgresReader) FindMCP(ctx context.Context, principal Principal, input FindMCPInput) (FindMCPOutput, error) {
	if r.reader == nil || r.inventory == nil || r.inventoryCursor == nil || r.authz == nil {
		return FindMCPOutput{}, ErrUnavailable
	}
	if input.ProjectID != "" && input.ProjectSlug != "" {
		return FindMCPOutput{}, fmt.Errorf("only one of project_id or project_slug may be supplied")
	}
	if input.Readiness != "" && !isInventoryReadinessState(input.Readiness) {
		return FindMCPOutput{}, fmt.Errorf("invalid readiness filter")
	}
	connectionID, generation, err := inventoryConnection(principal)
	if err != nil {
		return FindMCPOutput{}, err
	}
	query := normalizeInventoryQuery(input.Query)
	if query != "" && input.Cursor != "" {
		return FindMCPOutput{}, ErrInventoryCursorInvalid
	}

	projectID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	var cursorProject ResolvedProject
	if input.ProjectID != "" || input.ProjectSlug != "" || query == "" {
		cursorProject, err = r.ResolveProjectRead(ctx, principal, input)
		if err != nil {
			return FindMCPOutput{}, err
		}
		projectID = uuid.NullUUID{UUID: cursorProject.ID, Valid: true}
	}

	limit := boundedLimit(input.Limit)
	afterID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if query == "" && input.Cursor != "" {
		cursor, err := r.inventoryCursor.Decode(input.Cursor, principal, cursorProject.ID, query)
		if err != nil {
			return FindMCPOutput{}, err
		}
		afterID = uuid.NullUUID{UUID: cursor, Valid: true}
	}
	if query != "" {
		limit = min(limit, 10)
	}
	allowedMCPIDs, err := r.allowedMCPIDs(ctx, principal.OrganizationID, projectID, afterID, query)
	if err != nil {
		return FindMCPOutput{}, err
	}
	if len(allowedMCPIDs) == 0 {
		return FindMCPOutput{MCPs: []MCP{}, NextCursor: ""}, nil
	}
	rows, err := r.inventory.ListPlatformMCPInventory(ctx, platformrepo.ListPlatformMCPInventoryParams{
		OrganizationID: principal.OrganizationID,
		ConnectionID:   connectionID, ConnectionGeneration: generation,
		UserID: inventoryText(principal.UserID), ActingSurface: inventoryText(string(principal.surface())),
		SkipAuthorizationFilter: false, AllowedMcpIds: allowedMCPIDs,
		ProjectID: projectID, AfterMcpID: afterID, QueryText: query, ReadinessState: inventoryText(input.Readiness),
		LimitValue: int32(limit + 1), // #nosec G115 -- boundedLimit caps the value at 100.
	})
	if err != nil {
		r.logger.ErrorContext(ctx, "list platform MCP inventory", attr.SlogError(err))
		return FindMCPOutput{}, fmt.Errorf("%w: inventory could not be read", ErrUnavailable)
	}
	mcpServerIDs := inventoryMCPServerIDs(rows)
	byMCPServer := map[uuid.UUID][]MCPDistribution{}
	if len(mcpServerIDs) > 0 {
		memberships, err := r.inventory.ListPlatformMCPInventoryPluginMemberships(ctx, platformrepo.ListPlatformMCPInventoryPluginMembershipsParams{
			OrganizationID: principal.OrganizationID,
			ProjectID:      projectID, McpServerIds: mcpServerIDs,
		})
		if err != nil {
			r.logger.ErrorContext(ctx, "list platform MCP inventory plugin memberships", attr.SlogError(err))
			return FindMCPOutput{}, fmt.Errorf("%w: inventory could not be read", ErrUnavailable)
		}
		byMCPServer = inventoryDistributions(memberships)
		if !r.pluginNamesVisible(ctx, principal) {
			redactPluginNames(byMCPServer)
		}
	}
	mcps := make([]MCP, 0, len(rows))
	for _, row := range rows {
		mcp := mcpFromInventoryRow(row, byMCPServer)
		r.setInventoryVersion(&mcp)
		mcps = append(mcps, mcp)
	}
	if query != "" {
		return FindMCPOutput{MCPs: inventoryQueryResult(mcps, query, limit), NextCursor: ""}, nil
	}
	output := FindMCPOutput{MCPs: mcps, NextCursor: ""}
	if len(output.MCPs) > limit {
		last := output.MCPs[limit-1]
		output.MCPs = output.MCPs[:limit]
		output.NextCursor, err = r.inventoryCursor.Encode(inventoryCursor{
			OrganizationID: principal.OrganizationID,
			Binding:        principalCursorBinding(principal),
			ProjectID:      cursorProject.ID.String(),
			Query:          query,
			AfterMCPID:     last.ID,
		})
		if err != nil {
			return FindMCPOutput{}, err
		}
	}
	return output, nil
}

func (r *PostgresReader) GetMCP(ctx context.Context, principal Principal, input GetMCPInput) (MCP, error) {
	if r == nil || r.reader == nil || r.inventory == nil || r.authz == nil {
		return MCP{}, ErrUnavailable
	}
	projectID, err := uuid.Parse(input.ProjectID)
	if err != nil {
		return MCP{}, fmt.Errorf("parse project id: %w", err)
	}
	mcpID, err := uuid.Parse(input.MCPID)
	if err != nil {
		return MCP{}, fmt.Errorf("parse mcp id: %w: %w", ErrMCPIDInvalid, err)
	}
	if err := r.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(mcpID), authz.ProjectIDOf(projectID)).Read()); err != nil {
		if isAuthorizationDenied(err) {
			return MCP{}, ErrForbidden
		}
		return MCP{}, err
	}
	// A tool_cursor's signature and binding are checked before the inventory
	// is read, so a malformed or foreign one costs no queries. Whether the
	// list it pins still stands is checked by the page read itself. Without an
	// exposure read nothing could continue any cursor, so that is reported as
	// the read being unavailable, the same as ExposurePage reports it.
	if input.ToolCursor != "" {
		if !r.toolExposure.valid() {
			return MCP{}, ErrUnavailable
		}
		if _, err := r.toolExposure.openExposureCursor(principal, projectID, mcpID, input.ToolCursor); err != nil {
			return MCP{}, err
		}
	}
	return r.getMCPInventory(ctx, principal, projectID, mcpID, true, input.ToolCursor)
}

// GetMCPForDiagnostics reads one MCP after project:read has been enforced. The
// diagnostics projection is project-operational data rather than the MCP's
// configuration, so it deliberately does not require the narrower mcp:read
// grant used by get_mcp.
func (r *PostgresReader) GetMCPForDiagnostics(ctx context.Context, principal Principal, input GetMCPInput) (MCP, error) {
	project, err := r.ResolveProjectRead(ctx, principal, FindMCPInput{ProjectID: input.ProjectID, ProjectSlug: "", Query: "", Cursor: "", Limit: 0, Readiness: ""})
	if err != nil {
		return MCP{}, err
	}
	mcpID, err := uuid.Parse(input.MCPID)
	if err != nil {
		return MCP{}, fmt.Errorf("parse mcp id: %w: %w", ErrMCPIDInvalid, err)
	}
	mcp, err := r.getMCPInventory(ctx, principal, project.ID, mcpID, false, "")
	// The project is readable, so a server it does not list is reported as not found:
	// gone, never there, or a gateway, alike.
	if errors.Is(err, ErrForbidden) {
		return MCP{}, ErrDiagnosticsTargetNotFound
	}
	return mcp, err
}

// getMCPInventory reads one MCP. withPluginMembership stays false for callers
// admitted on project-read alone: which plugins carry a server is inventory
// detail, and a caller who has not cleared the MCP-read boundary has no claim
// on it.
func (r *PostgresReader) getMCPInventory(ctx context.Context, principal Principal, projectID, mcpID uuid.UUID, withPluginMembership bool, toolCursor string) (MCP, error) {
	if r == nil || r.inventory == nil {
		return MCP{}, ErrUnavailable
	}
	connectionID, generation, err := inventoryConnection(principal)
	if err != nil {
		return MCP{}, err
	}
	row, err := r.inventory.GetPlatformMCPInventoryItem(ctx, platformrepo.GetPlatformMCPInventoryItemParams{
		OrganizationID: principal.OrganizationID,
		ConnectionID:   connectionID, ConnectionGeneration: generation,
		UserID: inventoryText(principal.UserID), ActingSurface: inventoryText(string(principal.surface())),
		McpServerID: mcpID, ProjectID: projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return MCP{}, ErrForbidden
	}
	if err != nil {
		return MCP{}, fmt.Errorf("get platform MCP inventory item: %w", err)
	}
	byMCPServer := map[uuid.UUID][]MCPDistribution{}
	if withPluginMembership && row.McpServerID != uuid.Nil {
		memberships, err := r.inventory.ListPlatformMCPInventoryPluginMemberships(ctx, platformrepo.ListPlatformMCPInventoryPluginMembershipsParams{
			OrganizationID: principal.OrganizationID,
			ProjectID:      uuid.NullUUID{UUID: projectID, Valid: true},
			McpServerIds:   []uuid.UUID{row.McpServerID},
		})
		if err != nil {
			return MCP{}, fmt.Errorf("list platform MCP inventory plugin memberships: %w", err)
		}
		byMCPServer = inventoryDistributions(memberships)
		if !r.pluginNamesVisible(ctx, principal) {
			redactPluginNames(byMCPServer)
		}
	}
	mcp := mcpFromInventoryItem(row, byMCPServer)
	r.setInventoryVersion(&mcp)
	// The exposure read rides the same mcp:read boundary as the rest of the
	// detail, so it is filled in only where plugin membership is: a caller
	// admitted on project read alone gets the operational projection, not the
	// server's configuration.
	if withPluginMembership && r.toolExposure.valid() && row.McpServerID != uuid.Nil {
		exposure, err := r.toolExposure.ExposurePage(ctx, principal, projectID, row.McpServerID, toolCursor)
		switch {
		case err == nil:
			mcp.ToolExposure = &exposure
		case errors.Is(err, ErrMCPToolExposureMissing):
			// Not a hosted toolset-backed server: its tools are its upstream's.
		default:
			return MCP{}, fmt.Errorf("read platform MCP tool exposure: %w", err)
		}
	} else if toolCursor != "" {
		// Ignoring the cursor would hand back the first page's projection as
		// if it continued the read.
		return MCP{}, toolExposureCursorInvalid()
	}
	return mcp, nil
}

func (r *PostgresReader) setInventoryVersion(mcp *MCP) {
	if r == nil || mcp == nil || mcp.Registration == nil || len(r.metadataVersionKey) == 0 {
		return
	}
	mcp.Version = lifecycleMetadataVersion(r.metadataVersionKey, mcp.ID, mcp.ProjectID, inventoryMCPDisplayName(mcp), mcp.Slug, mcp.Visibility)
}

func inventoryMCPDisplayName(mcp *MCP) string {
	if mcp == nil {
		return ""
	}
	if mcp.Name != "" {
		return mcp.Name
	}
	if mcp.Slug != "" {
		return mcp.Slug
	}
	return mcp.ID
}

const maxInventoryAuthorizationCandidates = 1000

func (r *PostgresReader) allowedMCPIDs(ctx context.Context, organizationID string, projectID, afterID uuid.NullUUID, query string) ([]uuid.UUID, error) {
	servers, err := r.inventory.ListPlatformMCPInventoryAuthorizationCandidatePage(ctx, platformrepo.ListPlatformMCPInventoryAuthorizationCandidatePageParams{
		OrganizationID: organizationID,
		ProjectID:      projectID,
		AfterMcpID:     afterID,
		QueryText:      query,
		LimitValue:     maxInventoryAuthorizationCandidates + 1,
	})
	if err != nil {
		return nil, fmt.Errorf("list platform mcp authorization candidates: %w", err)
	}
	if len(servers) > maxInventoryAuthorizationCandidates {
		return nil, fmt.Errorf("%w: inventory authorization candidate limit exceeded", ErrUnavailable)
	}
	checks := make([]authz.Check, 0, len(servers))
	for _, server := range servers {
		checks = append(checks, authz.MCPServer(authz.MCPServerIDOf(server.ID), authz.ProjectIDOf(server.ProjectID)).Read())
	}
	decisions, err := r.authz.Decide(ctx, checks...)
	if err != nil {
		return nil, fmt.Errorf("filter platform mcp authorization candidates: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(servers))
	for i, server := range servers {
		if decisions.Each[i].Allowed {
			ids = append(ids, server.ID)
		}
	}
	return ids, nil
}

// ResolveProjectRead resolves one exact project under the principal's
// organization and enforces the existing project:read scope before callers read
// project-operational data.
func (r *PostgresReader) ResolveProjectRead(ctx context.Context, principal Principal, input FindMCPInput) (ResolvedProject, error) {
	return r.resolveProjectWithScope(ctx, principal, input, authz.ProjectRef.Read)
}

// ResolveProjectLogRead resolves one exact project under the principal's
// organization and enforces log:read before callers list that project's
// individual tool calls. project:read alone does not satisfy it.
func (r *PostgresReader) ResolveProjectLogRead(ctx context.Context, principal Principal, input FindMCPInput) (ResolvedProject, error) {
	if r == nil || r.reader == nil || r.authz == nil {
		return ResolvedProject{}, ErrUnavailable
	}
	project, err := r.resolveInventoryProject(ctx, principal.OrganizationID, input)
	if err != nil {
		return ResolvedProject{}, err
	}
	// Tool calls are customer content, so the shared content rule applies on
	// top of the grant.
	if err := r.authz.RequireContentRead(ctx, authz.Project(authz.ProjectIDOf(project.ID)).LogRead()); err != nil {
		if isAuthorizationDenied(err) {
			return ResolvedProject{}, ErrForbidden
		}
		return ResolvedProject{}, err
	}
	return project, nil
}

// ResolveProjectLogScope resolves one exact project and decides how much of its
// tool calls the caller may list: everything with log:read, otherwise a member's
// own sessions and owned agents, the rule the management API's Tool Logs apply.
func (r *PostgresReader) ResolveProjectLogScope(ctx context.Context, principal Principal, input FindMCPInput) (ResolvedProject, *telemetryrepo.OwnScope, error) {
	if r == nil || r.reader == nil || r.authz == nil || r.db == nil {
		return ResolvedProject{}, nil, ErrUnavailable
	}
	// Only the OAuth-authenticated member surface reads as a person; the
	// assistant runtime keeps the plain check whatever its context carries.
	if principal.surface() != SurfacePlatformMCP {
		project, err := r.ResolveProjectLogRead(ctx, principal, input)
		return project, nil, err
	}
	project, err := r.resolveInventoryProject(ctx, principal.OrganizationID, input)
	if err != nil {
		return ResolvedProject{}, nil, err
	}
	readScope, err := r.authz.ResolveReadScope(ctx, authz.ScopeLogRead, project.ID.String())
	if err != nil {
		if isAuthorizationDenied(err) {
			return ResolvedProject{}, nil, ErrForbidden
		}
		return ResolvedProject{}, nil, fmt.Errorf("resolve tool log scope: %w", err)
	}
	if readScope.Unrestricted() {
		return project, nil, nil
	}
	return project, telemetryrepo.OwnScopeFrom(readScope, r.canonicalIdentityOrg(ctx, principal.OrganizationID)), nil
}

func (r *PostgresReader) canonicalIdentityOrg(ctx context.Context, organizationID string) string {
	if r == nil || r.identityGate == nil {
		return ""
	}
	return r.identityGate.CanonicalOrgFor(ctx, organizationID)
}

func (r *PostgresReader) resolveProjectWithScope(ctx context.Context, principal Principal, input FindMCPInput, permission func(authz.ProjectRef) authz.Check) (ResolvedProject, error) {
	if r == nil || r.reader == nil || r.authz == nil {
		return ResolvedProject{}, ErrUnavailable
	}
	project, err := r.resolveInventoryProject(ctx, principal.OrganizationID, input)
	if err != nil {
		return ResolvedProject{}, err
	}
	if err := r.authz.Require(ctx, permission(authz.Project(authz.ProjectIDOf(project.ID)))); err != nil {
		if isAuthorizationDenied(err) {
			return ResolvedProject{}, ErrForbidden
		}
		return ResolvedProject{}, err
	}
	return project, nil
}

func (r *PostgresReader) resolveInventoryProject(ctx context.Context, organizationID string, input FindMCPInput) (ResolvedProject, error) {
	if input.ProjectID != "" && input.ProjectSlug != "" {
		return ResolvedProject{}, fmt.Errorf("only one of project_id or project_slug may be supplied")
	}
	var projectID uuid.UUID
	var projectName, projectSlug string
	var err error
	switch {
	case input.ProjectID != "":
		projectID, err = uuid.Parse(input.ProjectID)
		if err == nil {
			project, getErr := r.reader.GetProject(ctx, projectID, organizationID)
			err = getErr
			projectName, projectSlug = project.Name, project.Slug
		}
	case input.ProjectSlug != "":
		project, getErr := r.reader.GetProjectBySlug(ctx, input.ProjectSlug, organizationID)
		err = getErr
		projectID, projectName, projectSlug = project.ID, project.Name, project.Slug
	default:
		project, getErr := r.reader.GetProjectBySlug(ctx, "default", organizationID)
		err = getErr
		projectID, projectName, projectSlug = project.ID, project.Name, project.Slug
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ResolvedProject{}, ErrForbidden
	}
	if err != nil {
		return ResolvedProject{}, fmt.Errorf("resolve platform MCP inventory project: %w", err)
	}
	return ResolvedProject{ID: projectID, Name: projectName, Slug: projectSlug}, nil
}

func boundedRows[T any](rows []T, limit int) ([]T, bool) {
	if len(rows) <= limit {
		return rows, false
	}
	return rows[:limit], true
}

func uuidString(value uuid.NullUUID) string {
	if !value.Valid {
		return ""
	}
	return value.UUID.String()
}

func inventoryText(value string) pgtype.Text {
	return pgtype.Text{String: value, Valid: value != ""}
}

func inventoryConnection(principal Principal) (uuid.NullUUID, uuid.NullUUID, error) {
	if !principal.HasConnection() {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	connectionID, err := uuid.Parse(principal.ConnectionID)
	if err != nil {
		return uuid.NullUUID{}, uuid.NullUUID{}, fmt.Errorf("parse platform MCP inventory connection: %w", err)
	}
	generation, err := uuid.Parse(principal.Generation)
	if err != nil {
		return uuid.NullUUID{}, uuid.NullUUID{}, fmt.Errorf("parse platform MCP inventory generation: %w", err)
	}
	return uuid.NullUUID{UUID: connectionID, Valid: true}, uuid.NullUUID{UUID: generation, Valid: true}, nil
}

func normalizeInventoryQuery(query string) string {
	return strings.ToLower(strings.Join(strings.Fields(query), " "))
}

func isInventoryReadinessState(value string) bool {
	if value == "unknown" || value == "unsupported" {
		return true
	}
	return isReadinessState(ReadinessState(value))
}

// inventoryQueryResult relies on ListPlatformMCPInventory ordering exact matches
// before substring candidates. The query intentionally requests one extra row,
// so inspecting the first two rows distinguishes a unique exact match from an
// ambiguous exact result without widening the bounded candidate response.
func inventoryQueryResult(mcps []MCP, query string, limit int) []MCP {
	if len(mcps) == 0 {
		return mcps
	}
	if inventoryExactMatch(mcps[0], query) {
		if len(mcps) == 1 || !inventoryExactMatch(mcps[1], query) {
			return mcps[:1]
		}
	}
	return mcps[:min(len(mcps), limit)]
}

// WithGatewaySessions shares the dashboard gateway connection reads.
func (r *PostgresReader) WithGatewaySessions(service GatewaySessionManagement) *PostgresReader {
	if r != nil {
		r.gatewaySessions = service
	}
	return r
}

// WithAgentIdentityReads serves an agent identity's MCP servers and
// authorization checks.
func (r *PostgresReader) WithAgentIdentityReads(service *AgentIdentityReadService) *PostgresReader {
	if r != nil {
		r.agentIdentityReads = service
	}
	return r
}

func inventoryExactMatch(mcp MCP, query string) bool {
	return mcp.ID == query || strings.EqualFold(mcp.Name, query) || strings.EqualFold(mcp.Slug, query) || (mcp.sourceURL != "" && strings.EqualFold(mcp.sourceURL, query))
}
