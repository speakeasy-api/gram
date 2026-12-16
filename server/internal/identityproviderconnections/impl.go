package identityproviderconnections

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"weak"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/identity_provider_connections/server"
	gen "github.com/speakeasy-api/gram/server/gen/identity_provider_connections"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/identityproviderconnections/repo"
	jwksrepo "github.com/speakeasy-api/gram/server/internal/jsonwebkeysets/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oktaapplications"
	"github.com/speakeasy-api/gram/server/internal/oktacredentials"
	"github.com/speakeasy-api/gram/server/internal/oktaresourceconnections"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/okta"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// discoveryTimeout bounds the issuer metadata probe of an admin-supplied host.
	discoveryTimeout = 10 * time.Second

	// verifyTimeout bounds one verification's Okta round trips under the row lock.
	verifyTimeout = 15 * time.Second

	// verifyRatePerMinute caps verification per organization; every run reads the customer's tenant.
	verifyRatePerMinute = 5

	// createRatePerMinute and createRateBurst bound creates per organization; every create mints a KMS key.
	createRatePerMinute = 1
	createRateBurst     = 3

	// createDailyCap bounds creates per organization per day, tombstones included.
	createDailyCap    = 5
	createDailyWindow = 24 * time.Hour

	// verifyMaxPages caps the confirmation reads at one page each.
	verifyMaxPages = 1

	// syncRatePerMinute caps manual applications syncs per organization.
	syncRatePerMinute = 1

	// setupMethodRatePerMinute caps method switches per organization. A switch
	// reads the org's public discovery document and mints at most one key per
	// connection, so it allows an admin comparing both checklists.
	setupMethodRatePerMinute = 20

	// listApplicationsLimit bounds one snapshot listing.
	listApplicationsLimit = 2000

	// maxClientSecretLength bounds an admin-entered client secret. Okta issues
	// 40 to 64 character secrets; 512 leaves headroom for format changes.
	maxClientSecretLength = 512
)

// oktaClientIDPattern matches Okta application client ids.
var oktaClientIDPattern = regexp.MustCompile(`^0oa[A-Za-z0-9]{17,}$`)

// oktaObjectIDPattern bounds the admin-entered agent and app ids.
var oktaObjectIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ApplicationSyncTrigger runs the applications snapshot coordinator promptly.
type ApplicationSyncTrigger interface {
	TriggerApplicationSync(ctx context.Context) error
}

// Discoverer fetches an issuer's authorization server metadata.
type Discoverer func(ctx context.Context, issuerURL string) (wellknown.DiscoveredIssuerMetadata, error)

// issuerDiscoveryCaller names identity provider connection setup in issuer
// discovery telemetry.
const issuerDiscoveryCaller wellknown.IssuerDiscoveryCaller = "identity_provider_connections"

// NewDiscoverer resolves issuer metadata through Guardian's outbound policy.
func NewDiscoverer(logger *slog.Logger, policy *guardian.Policy) Discoverer {
	return func(ctx context.Context, issuerURL string) (wellknown.DiscoveredIssuerMetadata, error) {
		discovered, err := wellknown.IssuerDiscoverer{
			Caller: issuerDiscoveryCaller,
			Mode:   wellknown.MergedIssuerDiscoveryMode,
			Client: nil,
			Policy: policy,
			Logger: logger,
		}.Discover(ctx, issuerURL)
		if err != nil {
			return wellknown.DiscoveredIssuerMetadata{}, fmt.Errorf("discover issuer metadata: %w", err)
		}
		return discovered.Discovered(), nil
	}
}

type Service struct {
	tracer        trace.Tracer
	logger        *slog.Logger
	db            *pgxpool.Pool
	auth          *auth.Auth
	authz         *authz.Engine
	audit         *audit.Logger
	provisioner   *Provisioner
	oktaClients   okta.ClientFactory
	secrets       *clientsecrets.Secrets
	discover      Discoverer
	verifyLimiter *ratelimit.Limiter
	createLimiter *ratelimit.Limiter
	syncLimiter   *ratelimit.Limiter

	setupMethodLimiter *ratelimit.Limiter
	syncTrigger        ApplicationSyncTrigger
	createSlots        chan struct{}
	metrics            *serviceMetrics
}

var (
	_ gen.Service = (*Service)(nil)
	_ gen.Auther  = (*Service)(nil)
)

// Share admission across service instances using the same pool. Weak keys and
// cleanup avoid retaining closed pools (notably short-lived test instances).
var createAdmissions sync.Map // weak.Pointer[pgxpool.Pool] -> chan struct{}

func createAdmission(db *pgxpool.Pool) chan struct{} {
	key := weak.Make(db)
	// Each admitted saga holds a lock connection and needs another connection
	// to make progress. A one-connection pool cannot safely run a create.
	slots := make(chan struct{}, db.Config().MaxConns/2)
	actual, loaded := createAdmissions.LoadOrStore(key, slots)
	if !loaded {
		runtime.AddCleanup(db, func(key weak.Pointer[pgxpool.Pool]) {
			createAdmissions.Delete(key)
		}, key)
	}
	admission, ok := actual.(chan struct{})
	if !ok {
		panic("unexpected create admission type")
	}
	return admission
}

// NewService wires the connection management API. A nil provisioner reports the feature unavailable.
func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	provisioner *Provisioner,
	oktaClients okta.ClientFactory,
	secrets *clientsecrets.Secrets,
	discover Discoverer,
	limitStore ratelimit.Store,
	syncTrigger ApplicationSyncTrigger,
) *Service {
	logger = logger.With(attr.SlogComponent("identityproviderconnections.api"))
	return &Service{
		tracer:      tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/identityproviderconnections"),
		logger:      logger,
		db:          db,
		auth:        auth.New(logger, db, sessions, authzEngine),
		authz:       authzEngine,
		audit:       auditLogger,
		provisioner: provisioner,
		oktaClients: oktaClients,
		secrets:     secrets,
		discover:    discover,
		verifyLimiter: ratelimit.New(limitStore, "identity-provider-connection-verify",
			ratelimit.PerMinute(verifyRatePerMinute),
			ratelimit.WithMetrics(meterProvider)),
		createLimiter: ratelimit.New(limitStore, "identity-provider-connection-create",
			ratelimit.PerMinute(createRatePerMinute).WithBurst(createRateBurst),
			ratelimit.WithMetrics(meterProvider)),
		syncLimiter: ratelimit.New(limitStore, "identity-provider-connection-sync-applications",
			ratelimit.PerMinute(syncRatePerMinute),
			ratelimit.WithMetrics(meterProvider)),
		setupMethodLimiter: ratelimit.New(limitStore, "identity-provider-connection-set-setup-method",
			ratelimit.PerMinute(setupMethodRatePerMinute),
			ratelimit.WithMetrics(meterProvider)),
		syncTrigger: syncTrigger,
		createSlots: createAdmission(db),
		metrics:     newServiceMetrics(logger, meterProvider),
	}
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

// authorize runs RBAC; a mutation additionally refuses support sessions and non-principal API keys.
func (s *Service) authorize(ctx context.Context, permission func(authz.OrgRef) authz.Check, mutation bool) (*contextvalues.AuthContext, *slog.Logger, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, s.logger, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID), attr.SlogUserID(authCtx.UserID))
	if err := s.authz.Require(ctx, permission(authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)))); err != nil {
		return nil, logger, err
	}
	if mutation {
		if mode, byKey := contextvalues.APIKeyAuthorization(ctx); byKey && mode != contextvalues.APIKeyAuthorizationModePrincipal {
			return nil, logger, oops.E(oops.CodeForbidden, nil, "identity provider connections cannot be changed with an API key").LogError(ctx, logger)
		}
		if contextvalues.IsSupportSession(ctx) {
			return nil, logger, oops.E(oops.CodeForbidden, nil, "identity provider connections cannot be changed from a support session").LogError(ctx, logger)
		}
	}
	if s.provisioner == nil {
		return nil, logger, oops.E(oops.CodeUnavailable, nil, "identity provider connections are not configured on this deployment").LogError(ctx, logger)
	}
	return authCtx, logger, nil
}

func (s *Service) load(ctx context.Context, logger *slog.Logger, organizationID string, id uuid.NullUUID) (*connectionRows, error) {
	row, err := repo.New(s.db).GetOktaIdentityProviderConnection(ctx, repo.GetOktaIdentityProviderConnectionParams{
		OrganizationID: organizationID,
		ID:             id,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "connection not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "load connection").LogError(ctx, logger)
	}
	return s.withManagedClient(ctx, logger, s.db, row.IdentityProviderConnection, row.OktaIdentityProviderConnection)
}

// view renders the connection with what Speakeasy's records say about the
// agent steps. Callers have already committed and the checklist is advisory,
// so a failed read leaves those steps unchecked instead of failing the call.
func (s *Service) view(ctx context.Context, logger *slog.Logger, dbtx repo.DBTX, rows connectionRows) *gen.OktaIdentityProviderConnection {
	return buildConnectionView(rows, observeAgent(ctx, logger, dbtx, rows))
}

func observeAgent(ctx context.Context, logger *slog.Logger, dbtx repo.DBTX, rows connectionRows) AgentObservation {
	agent := AgentObservation{App: nil, ConnectionRecorded: false}
	// Revoke deletes the snapshot and the recorded resource connections.
	if rows.Connection.Status == StatusRevoked {
		return agent
	}
	orgID, id := rows.Connection.OrganizationID, rows.Connection.ID

	recorded, err := oktaresourceconnections.ExistForConnection(ctx, dbtx, orgID, id)
	if err != nil {
		logger.WarnContext(ctx, "resource connections unreadable, leaving step unchecked", attr.SlogError(err))
	}
	agent.ConnectionRecorded = recorded

	appID := rows.Okta.AgentAppID.String
	if appID == "" || !rows.Okta.ApplicationsSyncedAt.Valid {
		return agent
	}
	state, err := oktaapplications.GetAppState(ctx, dbtx, orgID, id, appID)
	switch {
	case err != nil:
		logger.WarnContext(ctx, "agent app state unreadable, leaving steps unchecked", attr.SlogError(err))
	case state == nil:
		agent.App = &AgentAppSignal{Found: false, Active: false, Assigned: false}
	default:
		agent.App = &AgentAppSignal{Found: true, Active: state.Active, Assigned: state.Assigned}
	}
	return agent
}

// withManagedClient reads on dbtx so a caller holding a transaction never waits on a second pool connection.
func (s *Service) withManagedClient(ctx context.Context, logger *slog.Logger, dbtx repo.DBTX, connection repo.IdentityProviderConnection, oktaRow repo.OktaIdentityProviderConnection) (*connectionRows, error) {
	managed, err := s.provisioner.GetManagedClientTx(ctx, dbtx, connection.OrganizationID, connection.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load connection credential").LogError(ctx, logger)
	}
	return &connectionRows{Connection: connection, Okta: oktaRow, Managed: managed}, nil
}

// withRevokedManagedClient tolerates managed rows the organization removed after revocation.
func (s *Service) withRevokedManagedClient(ctx context.Context, logger *slog.Logger, dbtx repo.DBTX, connection repo.IdentityProviderConnection, oktaRow repo.OktaIdentityProviderConnection) (*connectionRows, error) {
	managed, err := s.provisioner.GetManagedClientTx(ctx, dbtx, connection.OrganizationID, connection.ID)
	switch {
	case errors.Is(err, ErrNotProvisioned):
		managed = nil
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "load connection credential").LogError(ctx, logger)
	}
	return &connectionRows{Connection: connection, Okta: oktaRow, Managed: managed}, nil
}

func (s *Service) lock(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, organizationID string, id uuid.UUID) (*connectionRows, error) {
	row, err := repo.New(dbtx).LockOktaIdentityProviderConnection(ctx, repo.LockOktaIdentityProviderConnectionParams{
		ID:             id,
		OrganizationID: organizationID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "connection not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lock connection").LogError(ctx, logger)
	}
	return s.withManagedClient(ctx, logger, dbtx, row.IdentityProviderConnection, row.OktaIdentityProviderConnection)
}

func parseConnectionID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeBadRequest, err, "invalid connection id")
	}
	return id, nil
}

func (s *Service) auditEvent(authCtx *contextvalues.AuthContext, id uuid.UUID, before, after *audit.IdentityProviderConnectionSnapshot) audit.LogIdentityProviderConnectionEvent {
	return audit.LogIdentityProviderConnectionEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		ConnectionURN:    urn.NewIdentityProviderConnection(id),
		Provider:         ProviderOkta,
		SnapshotBefore:   before,
		SnapshotAfter:    after,
	}
}

// allow applies a limiter; an unreachable store fails open since the limiters protect capacity, not authorization.
func (s *Service) allow(ctx context.Context, logger *slog.Logger, limiter *ratelimit.Limiter, key, message string) error {
	res, err := limiter.Allow(ctx, key)
	switch {
	case err != nil:
		logger.WarnContext(ctx, "connection rate limiter unavailable, allowing", attr.SlogError(err))
	case !res.Allowed:
		return oops.E(oops.CodeRateLimitExceeded, nil, "%s", message)
	}
	return nil
}

func (s *Service) Create(ctx context.Context, payload *gen.CreatePayload) (*gen.OktaIdentityProviderConnection, error) {
	authCtx, logger, err := s.authorize(ctx, authz.OrgRef.Admin, true)
	if err != nil {
		return nil, err
	}
	listingMode := conv.PtrValOr(payload.ListingMode, ListingModeCustomApp)
	if listingMode != ListingModeCustomApp && listingMode != ListingModeOIN {
		return nil, oops.E(oops.CodeBadRequest, nil, "listing_mode must be custom_app or oin")
	}
	orgURL, err := NormalizeOktaOrgURL(payload.OrgURL)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error())
	}

	// Admit without waiting and before borrowing the lock connection. Different
	// organizations must not fill the pool with locks and starve the saga writes.
	select {
	case s.createSlots <- struct{}{}:
		defer func() { <-s.createSlots }()
	default:
		return nil, oops.E(oops.CodeUnavailable, nil, "connection creation is busy or the database pool is too small; try again shortly")
	}

	// Serialize the entire create saga, including recovery, durable limits,
	// external KMS provisioning and subtype attachment, across all instances.
	createLock, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin create serialization").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return createLock.Rollback(context.WithoutCancel(ctx)) })
	// Do not queue holding pool connections: provisioning needs its own database
	// transactions and could otherwise be starved by waiting duplicate requests.
	locked, err := repo.New(createLock).LockIdentityProviderConnectionCreate(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize connection creation").LogError(ctx, logger)
	}
	if !locked {
		return nil, oops.E(oops.CodeConflict, nil, "connection creation is already in progress")
	}

	if err := s.allow(ctx, logger, s.createLimiter, authCtx.ActiveOrganizationID, "create rate limit exceeded, try again shortly"); err != nil {
		return nil, err
	}
	q := repo.New(s.db)
	recent, err := q.CountIdentityProviderConnectionsCreatedSince(ctx, repo.CountIdentityProviderConnectionsCreatedSinceParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		Provider:       ProviderOkta,
		Since:          conv.ToPGTimestamptz(time.Now().Add(-createDailyWindow)),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count recent connections").LogError(ctx, logger)
	}
	if recent >= createDailyCap {
		return nil, oops.E(oops.CodeRateLimitExceeded, nil, "too many connections created in the last 24 hours")
	}

	if err := s.requireNoLiveConnection(ctx, logger, q, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	authMethod := listingAuthMethod(listingMode)
	metadata, err := s.discoverOktaIssuer(ctx, logger, orgURL, authMethod)
	if err != nil {
		s.metrics.recordCreate(ctx, ProviderOkta, createOutcomeDiscoveryFailed)
		return nil, err
	}

	connection, issuerID, err := s.createConnectionRows(ctx, logger, authCtx.ActiveOrganizationID, orgURL, metadata)
	if err != nil {
		return nil, err
	}
	logger = logger.With(attr.SlogIdentityProviderConnectionID(connection.ID.String()))

	managed, err := s.provisioner.ProvisionClient(ctx, ProvisionClientParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ConnectionID:   connection.ID,
		Provider:       ProviderOkta,
		IssuerID:       issuerID,
		AuthMethod:     authMethod,
	})
	if err != nil {
		s.abandonConnection(ctx, logger, authCtx.ActiveOrganizationID, connection.ID, conv.ToNullUUID(issuerID))
		s.metrics.recordCreate(ctx, ProviderOkta, createOutcomeProvisionFailed)
		switch {
		case errors.Is(err, ErrSigningCredentialUnusable):
			return nil, oops.E(oops.CodeUnavailable, err, "the signing credential for identity provider connections is unavailable").LogError(ctx, logger)
		case errors.Is(err, ErrAuthMethodMismatch):
			return nil, oops.E(oops.CodeConflict, err, "the connection was provisioned for a different setup method; revoke it and start again").LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "provision connection credential").LogError(ctx, logger)
	}

	rows, err := s.attachOktaRows(ctx, logger, authCtx, connection, managed, orgURL, listingMode)
	if err != nil {
		s.abandonConnection(ctx, logger, authCtx.ActiveOrganizationID, connection.ID, conv.ToNullUUID(issuerID))
		s.metrics.recordCreate(ctx, ProviderOkta, createOutcomeProvisionFailed)
		return nil, err
	}

	s.metrics.recordCreate(ctx, ProviderOkta, createOutcomeCreated)
	return s.view(ctx, logger, s.db, *rows), nil
}

// requireNoLiveConnection conflicts on a live connection; a parent whose create never wrote its Okta details is abandoned instead.
func (s *Service) requireNoLiveConnection(ctx context.Context, logger *slog.Logger, q *repo.Queries, organizationID string) error {
	live, err := q.GetLiveOktaIdentityProviderConnectionForOrganization(ctx, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "check for existing connection").LogError(ctx, logger)
	case live.OktaIdentityProviderConnectionID.Valid:
		s.metrics.recordCreate(ctx, ProviderOkta, createOutcomeConflict)
		return oops.E(oops.CodeConflict, nil, "the organization already has an Okta connection; revoke it first")
	}
	logger.WarnContext(ctx, "abandoning connection left behind by an incomplete create", attr.SlogIdentityProviderConnectionID(live.IdentityProviderConnection.ID.String()))
	s.abandonConnection(ctx, logger, organizationID, live.IdentityProviderConnection.ID, uuid.NullUUID{UUID: uuid.Nil, Valid: false})
	return nil
}

// discoverOktaIssuer probes the org URL and hard-fails on anything that would
// let the discovered document steer a signed assertion somewhere else.
func (s *Service) discoverOktaIssuer(ctx context.Context, logger *slog.Logger, orgURL string, authMethod remotesessions.TokenEndpointAuthMethod) (wellknown.DiscoveredIssuerMetadata, error) {
	probeCtx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()

	var none wellknown.DiscoveredIssuerMetadata
	metadata, err := s.discover(probeCtx, orgURL)
	if err != nil {
		return none, oops.E(oops.CodeFailedPrecondition, err, "could not discover the Okta org's authorization server metadata").LogError(ctx, logger)
	}
	if metadata.Issuer != orgURL {
		return none, oops.E(oops.CodeFailedPrecondition, nil, "the discovered issuer does not match the org url").LogError(ctx, logger)
	}
	tokenEndpoint, err := url.Parse(metadata.TokenEndpoint)
	if err != nil || tokenEndpoint.Scheme != "https" || tokenEndpoint.Host == "" {
		return none, oops.E(oops.CodeFailedPrecondition, err, "the discovered token endpoint is not an https URL").LogError(ctx, logger)
	}
	if strings.ToLower(tokenEndpoint.Host) != strings.TrimPrefix(orgURL, "https://") {
		return none, oops.E(oops.CodeFailedPrecondition, nil, "the discovered token endpoint is not on the org url host").LogError(ctx, logger)
	}
	if !slices.Contains(metadata.TokenEndpointAuthMethodsSupported, string(authMethod)) {
		return none, oops.E(oops.CodeFailedPrecondition, nil, "the Okta org's authorization server does not advertise %s client authentication", authMethod).LogWarn(ctx, logger)
	}
	return metadata, nil
}

// listingAuthMethod maps a listing mode to its client authentication: an Okta
// Integration Network install only issues a client secret.
func listingAuthMethod(listingMode string) remotesessions.TokenEndpointAuthMethod {
	if listingMode == ListingModeOIN {
		return remotesessions.TokenEndpointAuthMethodBasic
	}
	return remotesessions.TokenEndpointAuthMethodPrivateKeyJWT
}

// validateClientSecret validates and trims an admin-entered secret; messages
// never echo the value. A nil secret is "".
func validateClientSecret(secret *string) (string, error) {
	if secret == nil {
		return "", nil
	}
	trimmed := strings.TrimSpace(*secret)
	switch {
	case trimmed == "":
		return "", oops.E(oops.CodeBadRequest, nil, "client_secret must not be empty")
	case len(trimmed) > maxClientSecretLength:
		return "", oops.E(oops.CodeBadRequest, nil, "client_secret is longer than %d characters", maxClientSecretLength)
	case strings.ContainsFunc(trimmed, unicode.IsSpace):
		return "", oops.E(oops.CodeBadRequest, nil, "client_secret must not contain whitespace")
	}
	return trimmed, nil
}

func connectionIssuerSlug(connectionID uuid.UUID) string {
	return "okta-connection-" + connectionID.String()
}

// createConnectionRows commits the pending connection and its organization issuer for the out-of-transaction provisioner.
func (s *Service) createConnectionRows(ctx context.Context, logger *slog.Logger, organizationID, orgURL string, metadata wellknown.DiscoveredIssuerMetadata) (repo.IdentityProviderConnection, uuid.UUID, error) {
	var none repo.IdentityProviderConnection
	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return none, uuid.Nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	connection, err := repo.New(dbtx).CreateIdentityProviderConnection(ctx, repo.CreateIdentityProviderConnectionParams{
		OrganizationID: organizationID,
		Provider:       ProviderOkta,
	})
	if err != nil {
		if isUniqueViolation(err) {
			s.metrics.recordCreate(ctx, ProviderOkta, createOutcomeConflict)
			return none, uuid.Nil, oops.E(oops.CodeConflict, err, "the organization already has an Okta connection; revoke it first")
		}
		return none, uuid.Nil, oops.E(oops.CodeUnexpected, err, "create connection").LogError(ctx, logger)
	}

	now := time.Now().UTC()
	issuer, err := remotesessionsrepo.New(dbtx).CreateRemoteSessionIssuer(ctx, remotesessionsrepo.CreateRemoteSessionIssuerParams{
		ProjectID:                           uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		OrganizationID:                      conv.ToPGText(organizationID),
		Slug:                                connectionIssuerSlug(connection.ID),
		Issuer:                              orgURL,
		Name:                                conv.ToPGText("Okta (" + strings.TrimPrefix(orgURL, "https://") + ")"),
		LogoAssetID:                         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ClientSetupDocumentationUrl:         pgtype.Text{String: "", Valid: false},
		AuthorizationEndpoint:               conv.ToPGTextEmpty(metadata.AuthorizationEndpoint),
		TokenEndpoint:                       conv.ToPGText(metadata.TokenEndpoint),
		RevocationEndpoint:                  pgtype.Text{String: "", Valid: false},
		RegistrationEndpoint:                conv.ToPGTextEmpty(metadata.RegistrationEndpoint),
		JwksUri:                             pgtype.Text{String: "", Valid: false},
		ServiceDocumentation:                pgtype.Text{String: "", Valid: false},
		OpPolicyUri:                         pgtype.Text{String: "", Valid: false},
		OpTosUri:                            pgtype.Text{String: "", Valid: false},
		ScopesSupported:                     orEmpty(metadata.ScopesSupported),
		GrantTypesSupported:                 orEmpty(metadata.GrantTypesSupported),
		AuthorizationGrantProfilesSupported: orEmpty(metadata.AuthorizationGrantProfilesSupported),
		ResponseTypesSupported:              orEmpty(metadata.ResponseTypesSupported),
		TokenEndpointAuthMethodsSupported:   orEmpty(metadata.TokenEndpointAuthMethodsSupported),
		CodeChallengeMethodsSupported:       orEmpty(metadata.CodeChallengeMethodsSupported),
		ClientIDMetadataDocumentSupported:   metadata.ClientIDMetadataDocumentSupported,
		UserinfoEndpoint:                    conv.ToPGTextEmpty(metadata.UserinfoEndpoint),
		IntrospectionEndpoint:               conv.ToPGTextEmpty(metadata.IntrospectionEndpoint),
		IntrospectionEndpointAuthMethodsSupported:  orEmpty(metadata.IntrospectionEndpointAuthMethodsSupported),
		IDTokenSigningAlgValuesSupported:           orEmpty(metadata.IDTokenSigningAlgValuesSupported),
		ClaimsSupported:                            orEmpty(metadata.ClaimsSupported),
		BackchannelLogoutSupported:                 pgtype.Bool{Bool: metadata.BackchannelLogoutSupported, Valid: true},
		AuthorizationResponseIssParameterSupported: pgtype.Bool{Bool: metadata.AuthorizationResponseIssParameterSupported, Valid: true},
		ScopeOverride:                              nil,
		OmitScopeFallback:                          pgtype.Bool{Bool: false, Valid: false},
		ResourceIndicatorSupported:                 pgtype.Bool{Bool: false, Valid: false},
		Metadata:                                   metadata.Metadata,
		MetadataFetchedAt:                          conv.ToPGTimestamptz(now),
		MetadataLastError:                          metadata.UnreadableMessage,
		MetadataLastErrorUrl:                       metadata.UnreadableURL,
		Oidc:                                       false,
		Passthrough:                                false,
		TunneledMcpServerID:                        uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	if err != nil {
		return none, uuid.Nil, oops.E(oops.CodeUnexpected, err, "create connection issuer").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return none, uuid.Nil, oops.E(oops.CodeUnexpected, err, "commit connection").LogError(ctx, logger)
	}
	return connection, issuer.ID, nil
}

// attachOktaRows records the Okta details once the credential exists and audits the creation.
func (s *Service) attachOktaRows(ctx context.Context, logger *slog.Logger, authCtx *contextvalues.AuthContext, connection repo.IdentityProviderConnection, managed *ManagedClient, orgURL, listingMode string) (*connectionRows, error) {
	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	oktaRow, err := repo.New(dbtx).CreateOktaIdentityProviderConnection(ctx, repo.CreateOktaIdentityProviderConnectionParams{
		IdentityProviderConnectionID: connection.ID,
		OrganizationID:               authCtx.ActiveOrganizationID,
		OrgUrl:                       orgURL,
		IssuerUrl:                    orgURL,
		RemoteSessionIssuerID:        managed.IssuerID,
		RemoteSessionClientID:        managed.ClientRowID,
		ListingMode:                  listingMode,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create okta connection details").LogError(ctx, logger)
	}

	rows := &connectionRows{Connection: connection, Okta: oktaRow, Managed: managed}
	if err := s.audit.LogIdentityProviderConnectionCreate(ctx, dbtx, s.auditEvent(authCtx, connection.ID, nil, snapshot(*rows))); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log connection creation").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit okta connection details").LogError(ctx, logger)
	}
	return rows, nil
}

// abandonConnection withdraws any minted keys, then tombstones the managed
// client, its set, the connection, and its issuer in one transaction so no
// live client is left on a deleted issuer. Best-effort: the caller is already
// returning an error, and the next create retries a leftover.
func (s *Service) abandonConnection(ctx context.Context, logger *slog.Logger, organizationID string, connectionID uuid.UUID, issuerID uuid.NullUUID) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keyCleanupTimeout)
	defer cancel()

	managed, err := s.provisioner.GetManagedClient(cleanupCtx, organizationID, connectionID)
	switch {
	case errors.Is(err, ErrNotProvisioned):
		managed = nil
	case err != nil:
		logger.ErrorContext(ctx, "failed to load credential of abandoned connection; revoke it by hand", attr.SlogError(err))
		return
	default:
		s.oktaClients.Forget(managed.ClientRowID)
		if _, err := s.provisioner.RevokeClient(cleanupCtx, organizationID, connectionID); err != nil {
			logger.ErrorContext(ctx, "failed to revoke credential of abandoned connection; revoke it by hand", attr.SlogError(err))
			return
		}
		issuerID = conv.ToNullUUID(managed.IssuerID)
	}

	dbtx, err := s.db.Begin(cleanupCtx)
	if err != nil {
		logger.ErrorContext(ctx, "failed to begin cleanup of abandoned connection", attr.SlogError(err))
		return
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(cleanupCtx) })

	q := repo.New(dbtx)
	rq := remotesessionsrepo.New(dbtx)
	// The managed client's associations go with it, so their writer scope is
	// taken before the first row lock.
	var associations upstreamclients.ClientAssociationScope
	var bindingServers remotesessions.ClientBindingServers
	if managed != nil {
		bindingServers, err = remotesessions.ReadClientBindingServers(cleanupCtx, dbtx, organizationID, managed.ClientRowID)
		if err != nil {
			logger.ErrorContext(ctx, "failed to read servers on abandoned connection client's issuers", attr.SlogError(err))
			return
		}
		associations, err = upstreamclients.LockClientAssociationScope(cleanupCtx, dbtx, organizationID, managed.ClientRowID, bindingServers.Projects(organizationID))
		if err != nil {
			logger.ErrorContext(ctx, "failed to lock writer scope of abandoned connection client", attr.SlogError(err))
			return
		}
	}
	if !issuerID.Valid {
		found, err := q.GetConnectionIssuerBySlug(cleanupCtx, repo.GetConnectionIssuerBySlugParams{
			OrganizationID: conv.ToPGText(organizationID),
			Slug:           connectionIssuerSlug(connectionID),
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			logger.ErrorContext(ctx, "failed to find issuer of abandoned connection", attr.SlogError(err))
			return
		default:
			issuerID = conv.ToNullUUID(found)
		}
	}
	if issuerID.Valid {
		if err := rq.LockRemoteSessionIssuerForClientBinding(cleanupCtx, issuerID.UUID); err != nil {
			logger.ErrorContext(ctx, "failed to lock issuer of abandoned connection", attr.SlogError(err))
			return
		}
	}
	if managed != nil {
		if _, err := rq.DeleteOrganizationRemoteSessionClient(cleanupCtx, remotesessionsrepo.DeleteOrganizationRemoteSessionClientParams{
			ID:             managed.ClientRowID,
			OrganizationID: conv.ToPGText(organizationID),
		}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			logger.ErrorContext(ctx, "failed to tombstone client of abandoned connection", attr.SlogError(err))
			return
		}
		if err := rq.RetirePrincipalAttachmentsForDeletedRegistration(cleanupCtx, remotesessionsrepo.RetirePrincipalAttachmentsForDeletedRegistrationParams{ID: managed.ClientRowID, OrganizationID: conv.ToPGText(organizationID), ProjectID: conv.NilableToNullUUID(uuid.Nil)}); err != nil {
			logger.ErrorContext(ctx, "failed to retire attachments of abandoned connection client", attr.SlogError(err))
			return
		}
		if err := associations.PruneInLockedTransaction(cleanupCtx, dbtx); err != nil {
			logger.ErrorContext(ctx, "failed to prune associations of abandoned connection client", attr.SlogError(err))
			return
		}
		if err := rq.RetireOffersForDeletedRegistration(cleanupCtx, remotesessionsrepo.RetireOffersForDeletedRegistrationParams{ID: managed.ClientRowID, OrganizationID: conv.ToPGText(organizationID), ProjectID: conv.NilableToNullUUID(uuid.Nil)}); err != nil {
			logger.ErrorContext(ctx, "failed to retire offers of abandoned connection client", attr.SlogError(err))
			return
		}
		if err := bindingServers.Derive(cleanupCtx, dbtx); err != nil {
			logger.ErrorContext(ctx, "failed to derive outbound issuer of abandoned connection client's servers", attr.SlogError(err))
			return
		}
		if managed.JSONWebKeySetID.Valid {
			if _, err := jwksrepo.New(dbtx).SoftDeleteJsonWebKeySet(cleanupCtx, jwksrepo.SoftDeleteJsonWebKeySetParams{
				ID:             managed.JSONWebKeySetID.UUID,
				OrganizationID: organizationID,
			}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				logger.ErrorContext(ctx, "failed to tombstone key set of abandoned connection", attr.SlogError(err))
				return
			}
		}
	}
	if _, err := q.SoftDeleteIdentityProviderConnection(cleanupCtx, repo.SoftDeleteIdentityProviderConnectionParams{
		ID:             connectionID,
		OrganizationID: organizationID,
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		logger.ErrorContext(ctx, "failed to tombstone abandoned connection", attr.SlogError(err))
		return
	}
	if issuerID.Valid {
		if _, err := rq.DeleteOrganizationRemoteSessionIssuer(cleanupCtx, remotesessionsrepo.DeleteOrganizationRemoteSessionIssuerParams{
			ID:             issuerID.UUID,
			OrganizationID: conv.ToPGText(organizationID),
		}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			logger.ErrorContext(ctx, "failed to tombstone abandoned connection issuer", attr.SlogError(err))
			return
		}
	}
	if err := dbtx.Commit(cleanupCtx); err != nil {
		logger.ErrorContext(ctx, "failed to commit cleanup of abandoned connection", attr.SlogError(err))
	}
}

func (s *Service) SubmitClientID(ctx context.Context, payload *gen.SubmitClientIDPayload) (*gen.OktaIdentityProviderConnection, error) {
	authCtx, logger, err := s.authorize(ctx, authz.OrgRef.Admin, true)
	if err != nil {
		return nil, err
	}
	id, err := parseConnectionID(payload.ID)
	if err != nil {
		return nil, err
	}
	clientID := strings.TrimSpace(payload.ClientID)
	if !oktaClientIDPattern.MatchString(clientID) {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_id must be an Okta application client id (0oa followed by at least 17 alphanumerics)")
	}
	logger = logger.With(attr.SlogIdentityProviderConnectionID(id.String()))

	secret, err := validateClientSecret(payload.ClientSecret)
	if err != nil {
		return nil, err
	}

	if err := s.allow(ctx, logger, s.verifyLimiter, authCtx.ActiveOrganizationID, "verify rate limit exceeded, try again shortly"); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	q := repo.New(dbtx)

	before, err := s.lock(ctx, logger, dbtx, authCtx.ActiveOrganizationID, id)
	if err != nil {
		return nil, err
	}
	if before.clientIDSubmitted() {
		return nil, oops.E(oops.CodeConflict, nil, "the client id was already submitted; revoke the connection to change it")
	}
	if before.Connection.Status != StatusPending {
		return nil, oops.E(oops.CodeConflict, nil, "the client id can only be submitted while the connection is pending")
	}

	managed, err := s.provisioner.SetClientID(ctx, dbtx, SetClientIDParams{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ConnectionID:     id,
		Provider:         ProviderOkta,
		ClientID:         clientID,
		ClientSecret:     secret,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
	})
	switch {
	case errors.Is(err, ErrClientSecretRequired):
		return nil, oops.E(oops.CodeBadRequest, err, "client_secret is required for connections installed from the Okta Integration Network")
	case errors.Is(err, ErrClientSecretNotAccepted):
		return nil, oops.E(oops.CodeBadRequest, err, "client_secret is only accepted for connections installed from the Okta Integration Network")
	case errors.Is(err, ErrClientIDAlreadySet):
		return nil, oops.E(oops.CodeConflict, err, "the client id was already submitted; revoke the connection to change it")
	case errors.Is(err, ErrClientIDInUse):
		return nil, oops.E(oops.CodeConflict, err, "this client id is already registered against the Okta org")
	case errors.Is(err, ErrNotProvisioned):
		return nil, oops.E(oops.CodeFailedPrecondition, err, "the connection has no credential to bind the client id to")
	case orgencryption.IsKeyProblem(err):
		return nil, oops.E(oops.CodeUnavailable, err, "the organization's encryption key is unavailable, so the client secret could not be stored; try again shortly").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "record client id").LogError(ctx, logger)
	}

	// The factory memoizes per client row; drop the placeholder configuration.
	s.oktaClients.Forget(managed.ClientRowID)
	current := connectionRows{Connection: before.Connection, Okta: before.Okta, Managed: managed}
	credentials, finishCredentials := s.verificationCredentials(ctx, logger, dbtx, current)
	defer finishCredentials()
	outcome, err := s.runVerification(ctx, logger, credentials, current)
	if err != nil {
		// The client id is only persisted once Okta answered for it.
		if rollbackErr := dbtx.Rollback(ctx); rollbackErr != nil {
			logger.ErrorContext(ctx, "failed to roll back rejected client id submission", attr.SlogError(rollbackErr))
		}
		s.recordFailure(ctx, logger, authCtx, before, err, true)
		return nil, s.mapVerificationError(ctx, logger, err, managed.AuthMethod)
	}

	after, err := s.persistVerification(ctx, logger, q, current, outcome)
	if err != nil {
		s.oktaClients.Forget(managed.ClientRowID)
		return nil, err
	}
	if err := s.audit.LogIdentityProviderConnectionSubmitClientID(ctx, dbtx, s.auditEvent(authCtx, id, snapshot(*before), snapshot(*after))); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log client id submission").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit client id submission").LogError(ctx, logger)
	}
	if managed.AuthMethod == remotesessions.TokenEndpointAuthMethodBasic {
		// The method is settled; a key set parked by an earlier switch is now dead weight.
		if _, err := s.provisioner.RetireParkedKeySets(ctx, authCtx.ActiveOrganizationID, id); err != nil {
			logger.ErrorContext(ctx, "failed to retire parked key set; revoke it by hand", attr.SlogError(err))
		}
	}
	s.metrics.recordVerify(ctx, ProviderOkta, outcome.Status)
	return s.view(ctx, logger, s.db, *after), nil
}

// ReplaceClientSecret keeps the previous secret and status when Okta rejects
// the new one, so a mistyped secret never breaks a working connection.
func (s *Service) ReplaceClientSecret(ctx context.Context, payload *gen.ReplaceClientSecretPayload) (*gen.OktaIdentityProviderConnection, error) {
	authCtx, logger, err := s.authorize(ctx, authz.OrgRef.Admin, true)
	if err != nil {
		return nil, err
	}
	id, err := parseConnectionID(payload.ID)
	if err != nil {
		return nil, err
	}
	logger = logger.With(attr.SlogIdentityProviderConnectionID(id.String()))

	secret, err := validateClientSecret(&payload.ClientSecret)
	if err != nil {
		return nil, err
	}

	if err := s.allow(ctx, logger, s.verifyLimiter, authCtx.ActiveOrganizationID, "verify rate limit exceeded, try again shortly"); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	q := repo.New(dbtx)

	before, err := s.lock(ctx, logger, dbtx, authCtx.ActiveOrganizationID, id)
	if err != nil {
		return nil, err
	}
	if before.authMethod() != remotesessions.TokenEndpointAuthMethodBasic {
		return nil, oops.E(oops.CodeBadRequest, nil, "only connections installed from the Okta Integration Network use a client secret")
	}
	if !before.clientIDSubmitted() || before.Connection.Status == StatusPending {
		return nil, oops.E(oops.CodeConflict, nil, "submit the client id and client secret before replacing the secret")
	}

	managed, err := s.provisioner.ReplaceClientSecret(ctx, dbtx, ReplaceClientSecretParams{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ConnectionID:     id,
		Provider:         ProviderOkta,
		ClientSecret:     secret,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
	})
	switch {
	case errors.Is(err, ErrClientSecretNotAccepted):
		return nil, oops.E(oops.CodeBadRequest, err, "only connections installed from the Okta Integration Network use a client secret")
	case errors.Is(err, ErrNotProvisioned):
		return nil, oops.E(oops.CodeFailedPrecondition, err, "the connection has no credential to replace")
	case orgencryption.IsKeyProblem(err):
		return nil, oops.E(oops.CodeUnavailable, err, "the organization's encryption key is unavailable, so the client secret could not be stored; try again shortly").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "replace client secret").LogError(ctx, logger)
	}

	s.oktaClients.Forget(managed.ClientRowID)
	current := connectionRows{Connection: before.Connection, Okta: before.Okta, Managed: managed}
	credentials, finishCredentials := s.verificationCredentials(ctx, logger, dbtx, current)
	defer finishCredentials()
	outcome, err := s.runVerification(ctx, logger, credentials, current)
	if err != nil {
		if rollbackErr := dbtx.Rollback(ctx); rollbackErr != nil {
			logger.ErrorContext(ctx, "failed to roll back rejected client secret replacement", attr.SlogError(rollbackErr))
		}
		s.oktaClients.Forget(managed.ClientRowID)
		return nil, s.mapVerificationError(ctx, logger, err, managed.AuthMethod)
	}

	after, err := s.persistVerification(ctx, logger, q, current, outcome)
	if err != nil {
		s.oktaClients.Forget(managed.ClientRowID)
		return nil, err
	}
	if err := s.audit.LogIdentityProviderConnectionReplaceClientSecret(ctx, dbtx, s.auditEvent(authCtx, id, snapshot(*before), snapshot(*after))); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log client secret replacement").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		s.oktaClients.Forget(managed.ClientRowID)
		return nil, oops.E(oops.CodeUnexpected, err, "commit client secret replacement").LogError(ctx, logger)
	}
	s.metrics.recordVerify(ctx, ProviderOkta, outcome.Status)
	return s.view(ctx, logger, s.db, *after), nil
}

func (s *Service) SetSetupMethod(ctx context.Context, payload *gen.SetSetupMethodPayload) (*gen.OktaIdentityProviderConnection, error) {
	authCtx, logger, err := s.authorize(ctx, authz.OrgRef.Admin, true)
	if err != nil {
		return nil, err
	}
	id, err := parseConnectionID(payload.ID)
	if err != nil {
		return nil, err
	}
	logger = logger.With(attr.SlogIdentityProviderConnectionID(id.String()))
	listingMode := payload.ListingMode
	if listingMode != ListingModeCustomApp && listingMode != ListingModeOIN {
		return nil, oops.E(oops.CodeBadRequest, nil, "listing_mode must be custom_app or oin")
	}
	authMethod := listingAuthMethod(listingMode)

	if err := s.allow(ctx, logger, s.setupMethodLimiter, authCtx.ActiveOrganizationID, "setup method changes are rate limited, try again shortly"); err != nil {
		return nil, err
	}

	before, err := s.load(ctx, logger, authCtx.ActiveOrganizationID, conv.ToNullUUID(id))
	if err != nil {
		return nil, err
	}
	if before.clientIDSubmitted() || before.Connection.Status != StatusPending {
		return nil, oops.E(oops.CodeConflict, nil, "the setup method can only change before the client ID is submitted")
	}
	if before.Okta.ListingMode == listingMode && before.authMethod() == authMethod {
		return s.view(ctx, logger, s.db, *before), nil
	}
	if _, err := s.discoverOktaIssuer(ctx, logger, before.Okta.OrgUrl, authMethod); err != nil {
		return nil, err
	}

	managed, err := s.provisioner.SwitchAuthMethod(ctx, SwitchAuthMethodParams{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ConnectionID:     id,
		Provider:         ProviderOkta,
		AuthMethod:       authMethod,
		ListingMode:      listingMode,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		Record: func(ctx context.Context, dbtx pgx.Tx, client *ManagedClient) error {
			after := *before
			after.Okta.ListingMode = listingMode
			after.Managed = client
			if err := s.audit.LogIdentityProviderConnectionSetSetupMethod(ctx, dbtx, s.auditEvent(authCtx, id, snapshot(*before), snapshot(after))); err != nil {
				return fmt.Errorf("log setup method change: %w", err)
			}
			return nil
		},
	})
	switch {
	case errors.Is(err, ErrAuthMethodMismatch):
		return nil, oops.E(oops.CodeConflict, err, "the setup method changed concurrently; reload and try again")
	case errors.Is(err, ErrClientIDAlreadySet):
		return nil, oops.E(oops.CodeConflict, err, "the setup method can only change before the client ID is submitted")
	case errors.Is(err, ErrConnectionNotFound), errors.Is(err, ErrNotProvisioned):
		return nil, oops.E(oops.CodeNotFound, err, "connection not found")
	case errors.Is(err, ErrSigningCredentialUnusable):
		return nil, oops.E(oops.CodeUnavailable, err, "the signing credential for identity provider connections is unavailable").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "switch setup method").LogError(ctx, logger)
	}
	s.oktaClients.Forget(managed.ClientRowID)

	after, err := s.load(ctx, logger, authCtx.ActiveOrganizationID, conv.ToNullUUID(id))
	if err != nil {
		return nil, err
	}
	return s.view(ctx, logger, s.db, *after), nil
}

func (s *Service) Verify(ctx context.Context, payload *gen.VerifyPayload) (*gen.OktaIdentityProviderConnection, error) {
	authCtx, logger, err := s.authorize(ctx, authz.OrgRef.Admin, true)
	if err != nil {
		return nil, err
	}
	id, err := parseConnectionID(payload.ID)
	if err != nil {
		return nil, err
	}
	logger = logger.With(attr.SlogIdentityProviderConnectionID(id.String()))

	if err := s.allow(ctx, logger, s.verifyLimiter, authCtx.ActiveOrganizationID, "verify rate limit exceeded, try again shortly"); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	q := repo.New(dbtx)

	before, err := s.lock(ctx, logger, dbtx, authCtx.ActiveOrganizationID, id)
	if err != nil {
		return nil, err
	}
	if !before.clientIDSubmitted() {
		return nil, oops.E(oops.CodeFailedPrecondition, nil, "submit the Okta client id before verifying")
	}

	credentials, finishCredentials := s.verificationCredentials(ctx, logger, dbtx, *before)
	defer finishCredentials()
	outcome, err := s.runVerification(ctx, logger, credentials, *before)
	if err != nil {
		if rollbackErr := dbtx.Rollback(ctx); rollbackErr != nil {
			logger.ErrorContext(ctx, "failed to release connection lock after verification failure", attr.SlogError(rollbackErr))
		}
		s.recordFailure(ctx, logger, authCtx, before, err, false)
		return nil, s.mapVerificationError(ctx, logger, err, before.authMethod())
	}

	after, err := s.persistVerification(ctx, logger, q, *before, outcome)
	if err != nil {
		return nil, err
	}
	if err := s.audit.LogIdentityProviderConnectionVerify(ctx, dbtx, s.auditEvent(authCtx, id, snapshot(*before), snapshot(*after))); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log connection verification").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit connection verification").LogError(ctx, logger)
	}
	s.metrics.recordVerify(ctx, ProviderOkta, outcome.Status)
	return s.view(ctx, logger, s.db, *after), nil
}

// verificationCredentials uses the caller's transaction, including an uncommitted
// replacement. Binding evidence must survive a later rollback (for example, a
// failed permission probe). Release that transaction before persisting the pin
// independently, never while holding its connection lock. The pin write matches
// the observed client ID, so rolled-back initial submissions cannot pin a
// placeholder or a later, different client.
func (s *Service) verificationCredentials(ctx context.Context, logger *slog.Logger, tx pgx.Tx, rows connectionRows) (okta.CredentialProvider, func()) {
	if rows.authMethod() != remotesessions.TokenEndpointAuthMethodBasic {
		return nil, func() {}
	}
	observed := &atomic.Bool{}
	provider := oktacredentials.Provider{DB: nil, Tx: tx, Secrets: s.secrets, ConnectionID: rows.Connection.ID, ObservedDPoP: observed}
	return provider, func() {
		if !observed.Load() {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanupCtx)
		if err := repo.New(s.db).PinOktaDPoP(cleanupCtx, repo.PinOktaDPoPParams{ClientID: rows.Managed.ClientID, IdentityProviderConnectionID: rows.Connection.ID, OrganizationID: rows.Connection.OrganizationID}); err != nil {
			logger.ErrorContext(cleanupCtx, "failed to preserve okta token binding observation", attr.SlogError(err))
		}
	}
}

// runVerification verifies the connection's current credential; any failure forgets the memoized client.
func (s *Service) runVerification(ctx context.Context, logger *slog.Logger, credentials okta.CredentialProvider, rows connectionRows) (*verificationOutcome, error) {
	// A client-secret connection once seen DPoP-bound must stay bound.
	dpopPinned := rows.Managed.AuthMethod == remotesessions.TokenEndpointAuthMethodBasic && rows.Okta.DpopRequired
	client, err := s.oktaClients.Client(okta.Config{
		OrgURL:                 rows.Okta.OrgUrl,
		ClientID:               rows.Managed.ClientID,
		AudienceFormat:         string(remotesessions.TokenEndpointAuthAudienceTokenEndpoint),
		RemoteSessionClientID:  rows.Managed.ClientRowID,
		OrganizationID:         rows.Connection.OrganizationID,
		AuthMethod:             rows.Managed.AuthMethod,
		JSONWebKeySetID:        rows.Managed.JSONWebKeySetID.UUID,
		ClientSecretGeneration: rows.Managed.ClientSecretGeneration,
		Credentials:            credentials,
		RequireDPoP:            dpopPinned,
		MaxPages:               verifyMaxPages,
	})
	if err != nil {
		s.oktaClients.Forget(rows.Managed.ClientRowID)
		return nil, fmt.Errorf("build okta client: %w", err)
	}

	verifyCtx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	outcome, err := verifyConnection(verifyCtx, client, rows.Managed.AuthMethod, dpopPinned)
	if err != nil {
		s.oktaClients.Forget(rows.Managed.ClientRowID)
		logger.WarnContext(ctx, "okta connection verification failed", attr.SlogError(err))
		return nil, err
	}
	return outcome, nil
}

// recordFailure stores the typed failure outside the rolled-back attempt and
// audits it, in one transaction. The write is a compare-and-swap on the row
// the attempt locked: a concurrent run that committed in between wins. A
// rejected credential degrades a verified connection.
func (s *Service) recordFailure(ctx context.Context, logger *slog.Logger, authCtx *contextvalues.AuthContext, rows *connectionRows, cause error, submittedClientID bool) {
	// A key outage says nothing about Okta or the credential, and clears on
	// its own: the connection's state and last error are left as they were.
	if errors.Is(cause, okta.ErrClientSecretKeyUnavailable) {
		s.metrics.recordVerify(ctx, ProviderOkta, verifyOutcomeKeyUnavailable)
		return
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keyCleanupTimeout)
	defer cancel()

	status := rows.Connection.Status
	outcome := verifyOutcomeUnreachable
	if errors.Is(cause, ErrCredentialRejected) {
		outcome = verifyOutcomeCredentialRejected
		if status != StatusPending {
			status = StatusDegraded
		}
	}
	s.metrics.recordVerify(ctx, ProviderOkta, outcome)

	dbtx, err := s.db.Begin(writeCtx)
	if err != nil {
		logger.ErrorContext(ctx, "failed to begin recording connection verification failure", attr.SlogError(err))
		return
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(writeCtx) })

	connection, err := repo.New(dbtx).RecordIdentityProviderConnectionVerificationFailure(writeCtx, repo.RecordIdentityProviderConnectionVerificationFailureParams{
		Status:            status,
		LastError:         conv.ToPGText(failureLastError(cause, rows.authMethod())),
		ID:                rows.Connection.ID,
		OrganizationID:    rows.Connection.OrganizationID,
		ExpectedUpdatedAt: rows.Connection.UpdatedAt,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.InfoContext(ctx, "connection changed since the failed verification started; failure not recorded")
		return
	case err != nil:
		logger.ErrorContext(ctx, "failed to record connection verification failure", attr.SlogError(err))
		return
	}
	after := connectionRows{Connection: connection, Okta: rows.Okta, Managed: rows.Managed}
	logFailure := s.audit.LogIdentityProviderConnectionVerify
	if submittedClientID {
		logFailure = s.audit.LogIdentityProviderConnectionSubmitClientID
	}
	if err := logFailure(writeCtx, dbtx, s.auditEvent(authCtx, rows.Connection.ID, snapshot(*rows), snapshot(after))); err != nil {
		logger.ErrorContext(ctx, "failed to audit connection verification failure", attr.SlogError(err))
		return
	}
	if err := dbtx.Commit(writeCtx); err != nil {
		logger.ErrorContext(ctx, "failed to commit connection verification failure", attr.SlogError(err))
	}
}

func (s *Service) mapVerificationError(ctx context.Context, logger *slog.Logger, err error, method remotesessions.TokenEndpointAuthMethod) error {
	if errors.Is(err, ErrCredentialRejected) {
		if method == remotesessions.TokenEndpointAuthMethodBasic {
			return oops.E(oops.CodeFailedPrecondition, err, "Okta rejected the connection credential; check the client id and client secret from the Speakeasy integration in Okta")
		}
		return oops.E(oops.CodeFailedPrecondition, err, "Okta rejected the connection credential; check the client id and that the app fetches keys from the connection's JWKS URL")
	}
	if errors.Is(err, okta.ErrClientSecretUndecryptable) {
		return oops.E(oops.CodeUnexpected, err, "the stored client secret could not be read; replace it").LogError(ctx, logger)
	}
	if errors.Is(err, okta.ErrClientSecretKeyUnavailable) {
		return oops.E(oops.CodeUnavailable, err, "the organization's encryption key is unavailable, so the connection could not be verified; try again shortly").LogError(ctx, logger)
	}
	return oops.E(oops.CodeUnavailable, err, "Okta could not be reached to verify the connection").LogError(ctx, logger)
}

// persistVerification records the outcome; last_verified_at only advances on a verified outcome.
func (s *Service) persistVerification(ctx context.Context, logger *slog.Logger, q *repo.Queries, rows connectionRows, outcome *verificationOutcome) (*connectionRows, error) {
	lastVerifiedAt := rows.Connection.LastVerifiedAt
	if outcome.Status == StatusVerified {
		lastVerifiedAt = conv.ToPGTimestamptz(outcome.VerifiedAt)
	}
	connection, err := q.UpdateIdentityProviderConnectionVerification(ctx, repo.UpdateIdentityProviderConnectionVerificationParams{
		Status:         outcome.Status,
		LastVerifiedAt: lastVerifiedAt,
		LastError:      conv.ToPGTextEmpty(outcome.lastError()),
		ID:             rows.Connection.ID,
		OrganizationID: rows.Connection.OrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "record verification").LogError(ctx, logger)
	}
	// A client-secret connection's DPoP pin is sticky; private_key_jwt always requires DPoP binding.
	dpopRequired := outcome.DPoPBound
	if rows.authMethod() == remotesessions.TokenEndpointAuthMethodBasic {
		dpopRequired = rows.Okta.DpopRequired || outcome.DPoPBound
	}
	oktaRow, err := q.UpdateOktaIdentityProviderConnectionVerification(ctx, repo.UpdateOktaIdentityProviderConnectionVerificationParams{
		OwnershipClaimed:             outcome.CredentialProven,
		DpopRequired:                 dpopRequired,
		PreserveDpop:                 rows.authMethod() == remotesessions.TokenEndpointAuthMethodBasic,
		GrantedScopes:                outcome.Granted,
		IdentityProviderConnectionID: rows.Connection.ID,
		OrganizationID:               rows.Connection.OrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "record verification details").LogError(ctx, logger)
	}
	return &connectionRows{Connection: connection, Okta: oktaRow, Managed: rows.Managed}, nil
}

func (s *Service) Get(ctx context.Context, payload *gen.GetPayload) (*gen.GetIdentityProviderConnectionResult, error) {
	authCtx, logger, err := s.authorize(ctx, authz.OrgRef.Read, false)
	if err != nil {
		return nil, err
	}
	id := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if payload.ID != nil {
		parsed, err := parseConnectionID(*payload.ID)
		if err != nil {
			return nil, err
		}
		id = conv.ToNullUUID(parsed)
	}
	rows, err := s.load(ctx, logger, authCtx.ActiveOrganizationID, id)
	switch {
	case err != nil && !id.Valid && isOopsCode(err, oops.CodeNotFound):
		return &gen.GetIdentityProviderConnectionResult{Connection: nil}, nil
	case err != nil:
		return nil, err
	}
	return &gen.GetIdentityProviderConnectionResult{Connection: s.view(ctx, logger, s.db, *rows)}, nil
}

func (s *Service) RecordAgent(ctx context.Context, payload *gen.RecordAgentPayload) (*gen.OktaIdentityProviderConnection, error) {
	authCtx, logger, err := s.authorize(ctx, authz.OrgRef.Admin, true)
	if err != nil {
		return nil, err
	}
	id, err := parseConnectionID(payload.ID)
	if err != nil {
		return nil, err
	}
	agentID := strings.TrimSpace(conv.PtrValOr(payload.AgentID, ""))
	agentAppID := strings.TrimSpace(conv.PtrValOr(payload.AgentAppID, ""))
	if agentID != "" && !oktaObjectIDPattern.MatchString(agentID) {
		return nil, oops.E(oops.CodeBadRequest, nil, "agent_id must be an Okta object id")
	}
	if agentAppID != "" && !oktaObjectIDPattern.MatchString(agentAppID) {
		return nil, oops.E(oops.CodeBadRequest, nil, "agent_app_id must be an Okta object id")
	}
	logger = logger.With(attr.SlogIdentityProviderConnectionID(id.String()))

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	q := repo.New(dbtx)

	before, err := s.lock(ctx, logger, dbtx, authCtx.ActiveOrganizationID, id)
	if err != nil {
		return nil, err
	}
	if agentID != "" && before.Managed != nil && before.Managed.ClientID == agentID {
		return nil, oops.E(oops.CodeBadRequest, nil, "agent_id is the connection's service app client ID; enter the AI agent's wlp... ID")
	}
	if before.Okta.AgentID.String == agentID && before.Okta.AgentAppID.String == agentAppID {
		return s.view(ctx, logger, dbtx, *before), nil
	}
	oktaRow, err := q.UpdateOktaIdentityProviderConnectionAgent(ctx, repo.UpdateOktaIdentityProviderConnectionAgentParams{
		AgentID:                      conv.ToPGTextEmpty(agentID),
		AgentAppID:                   conv.ToPGTextEmpty(agentAppID),
		IdentityProviderConnectionID: id,
		OrganizationID:               authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "record agent").LogError(ctx, logger)
	}
	// Resource confirmations belong to the recorded agent, not its replacement.
	if err := oktaresourceconnections.DeleteForConnection(ctx, dbtx, authCtx.ActiveOrganizationID, id); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "delete resource connections").LogError(ctx, logger)
	}
	after := connectionRows{Connection: before.Connection, Okta: oktaRow, Managed: before.Managed}
	if err := s.audit.LogIdentityProviderConnectionRecordAgent(ctx, dbtx, s.auditEvent(authCtx, id, snapshot(*before), snapshot(after))); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log agent record").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit agent record").LogError(ctx, logger)
	}
	return s.view(ctx, logger, s.db, after), nil
}

func (s *Service) Revoke(ctx context.Context, payload *gen.RevokePayload) (*gen.OktaIdentityProviderConnection, error) {
	authCtx, logger, err := s.authorize(ctx, authz.OrgRef.Admin, true)
	if err != nil {
		return nil, err
	}
	id, err := parseConnectionID(payload.ID)
	if err != nil {
		return nil, err
	}
	logger = logger.With(attr.SlogIdentityProviderConnectionID(id.String()))

	existing, err := s.loadRevocable(ctx, logger, s.db, authCtx.ActiveOrganizationID, id)
	if err != nil {
		return nil, err
	}

	// Key material goes first: a tombstone without it would strand live keys
	// behind a connection nothing can reach, whereas revoked keys under a
	// still-visible connection are repaired by a retry.
	if _, err := s.provisioner.RevokeClient(ctx, authCtx.ActiveOrganizationID, id); err != nil && !errors.Is(err, ErrNotProvisioned) {
		return nil, oops.E(oops.CodeUnexpected, err, "revoke connection credential").LogError(ctx, logger)
	}
	s.oktaClients.Forget(existing.OktaIdentityProviderConnection.RemoteSessionClientID)

	if existing.IdentityProviderConnection.Deleted {
		return s.revokedView(ctx, logger, s.db, existing)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	q := repo.New(dbtx)

	before, err := s.lock(ctx, logger, dbtx, authCtx.ActiveOrganizationID, id)
	if err != nil {
		if !isOopsCode(err, oops.CodeNotFound) {
			return nil, err
		}
		// A concurrent revoke won the lock; report its outcome.
		raced, err := s.loadRevocable(ctx, logger, dbtx, authCtx.ActiveOrganizationID, id)
		if err != nil {
			return nil, err
		}
		return s.revokedView(ctx, logger, dbtx, raced)
	}
	// Cleared under the lock so a secret replaced after the early revoke cannot outlive the tombstone.
	if before.authMethod() == remotesessions.TokenEndpointAuthMethodBasic {
		if err := s.provisioner.ClearClientSecret(ctx, dbtx, authCtx.ActiveOrganizationID, id); err != nil && !errors.Is(err, ErrNotProvisioned) {
			return nil, oops.E(oops.CodeUnexpected, err, "revoke connection credential").LogError(ctx, logger)
		}
	}
	connection, err := q.RevokeIdentityProviderConnection(ctx, repo.RevokeIdentityProviderConnectionParams{
		ID:             id,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "revoke connection").LogError(ctx, logger)
	}
	oktaRow, err := q.SoftDeleteOktaIdentityProviderConnection(ctx, repo.SoftDeleteOktaIdentityProviderConnectionParams{
		IdentityProviderConnectionID: id,
		OrganizationID:               authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "tombstone okta connection details").LogError(ctx, logger)
	}
	// Resource connections reference snapshot rows, so they go first.
	if err := oktaresourceconnections.DeleteForConnection(ctx, dbtx, authCtx.ActiveOrganizationID, id); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "delete resource connections").LogError(ctx, logger)
	}
	if err := oktaapplications.DeleteConnectionSnapshot(ctx, dbtx, authCtx.ActiveOrganizationID, id); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "delete applications snapshot").LogError(ctx, logger)
	}
	after := connectionRows{Connection: connection, Okta: oktaRow, Managed: before.Managed}
	if err := s.audit.LogIdentityProviderConnectionRevoke(ctx, dbtx, s.auditEvent(authCtx, id, snapshot(*before), snapshot(after))); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log connection revocation").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit connection revocation").LogError(ctx, logger)
	}
	// A setup-method switch can mint a key between the early revocation and the
	// tombstone; none can start after it, so a second pass catches that key.
	if _, err := s.provisioner.RevokeClient(ctx, authCtx.ActiveOrganizationID, id); err != nil && !errors.Is(err, ErrNotProvisioned) {
		logger.ErrorContext(ctx, "failed to revoke credential after tombstoning the connection; revoke it by hand", attr.SlogError(err))
	}
	s.oktaClients.Forget(existing.OktaIdentityProviderConnection.RemoteSessionClientID)

	// The managed client lookup reflects the revoked key set.
	rows, err := s.withRevokedManagedClient(ctx, logger, s.db, connection, oktaRow)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, logger, s.db, *rows), nil
}

// loadRevocable reads through the tombstone; only a revoked tombstone is visible.
func (s *Service) loadRevocable(ctx context.Context, logger *slog.Logger, dbtx repo.DBTX, organizationID string, id uuid.UUID) (*repo.GetOktaIdentityProviderConnectionIncludingDeletedRow, error) {
	existing, err := repo.New(dbtx).GetOktaIdentityProviderConnectionIncludingDeleted(ctx, repo.GetOktaIdentityProviderConnectionIncludingDeletedParams{
		ID:             id,
		OrganizationID: organizationID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "connection not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "load connection").LogError(ctx, logger)
	}
	if existing.IdentityProviderConnection.Deleted && existing.IdentityProviderConnection.Status != StatusRevoked {
		return nil, oops.E(oops.CodeNotFound, nil, "connection not found")
	}
	return &existing, nil
}

func (s *Service) revokedView(ctx context.Context, logger *slog.Logger, dbtx repo.DBTX, existing *repo.GetOktaIdentityProviderConnectionIncludingDeletedRow) (*gen.OktaIdentityProviderConnection, error) {
	rows, err := s.withRevokedManagedClient(ctx, logger, dbtx, existing.IdentityProviderConnection, existing.OktaIdentityProviderConnection)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, logger, dbtx, *rows), nil
}

func orEmpty(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func isOopsCode(err error, code oops.Code) bool {
	var oopsErr *oops.ShareableError
	return errors.As(err, &oopsErr) && oopsErr.Code == code
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation
}
