// Package remotesessions implements the management API services that surface
// remote_session_issuer / remote_session_client / remote_session resources —
// Speakeasy-as-OAuth-Client configuration and the upstream sessions Speakeasy is
// holding on a principal's behalf. A single Go package owns three Goa
// services' shared implementation, dependencies, and lifecycle.
package remotesessions

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	adminrsgen "github.com/speakeasy-api/gram/server/gen/admin_remote_sessions"
	adminrssrv "github.com/speakeasy-api/gram/server/gen/http/admin_remote_sessions/server"
	orgclientssrv "github.com/speakeasy-api/gram/server/gen/http/organization_remote_session_clients/server"
	orgissuerssrv "github.com/speakeasy-api/gram/server/gen/http/organization_remote_session_issuers/server"
	orgsessionssrv "github.com/speakeasy-api/gram/server/gen/http/organization_remote_sessions/server"
	clientssrv "github.com/speakeasy-api/gram/server/gen/http/remote_session_clients/server"
	issuerssrv "github.com/speakeasy-api/gram/server/gen/http/remote_session_issuers/server"
	sessionssrv "github.com/speakeasy-api/gram/server/gen/http/remote_sessions/server"
	orgclientsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_clients"
	orgissuersgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_issuers"
	orgsessionsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_sessions"
	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	issuersgen "github.com/speakeasy-api/gram/server/gen/remote_session_issuers"
	sessionsgen "github.com/speakeasy-api/gram/server/gen/remote_sessions"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/oauth/registration"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

type Service struct {
	connectionTester ServerConnectionTester
	tracer           trace.Tracer
	logger           *slog.Logger
	db               *pgxpool.Pool
	auth             *auth.Auth
	sessions         *sessions.Manager
	authz            *authz.Engine
	enc              *encryption.Client
	secrets          *clientsecrets.Secrets
	environments     *environments.EnvironmentEntries
	policy           *guardian.Policy
	tunnels          *tunnelrouting.HTTPClient
	auditLogger      *audit.Logger
	identity         *IdentityCommitter
	refresher        *RefreshService
	revoker          *UpstreamRevoker
	jwksResolver     *jwks.Resolver
	// rotator backs the administrator's rotate action with the same
	// re-registration the authorize path runs automatically.
	rotator *ClientRotator

	// resources reads a server's protected resource live at registration, as
	// the first login will; the replica's shared prober, nil without one.
	resources *protectedresource.Prober

	registrationTelemetry registration.Recorder

	// origins decides the callback origin each client registers and records.
	origins CallbackOrigins

	// Only the JSON Web Key Set attach and detach paths consult this. The rest
	// of remote_session_client management is not entitlement-gated, and must
	// not become so: a set is always backed by a customer-provisioned KMS key,
	// which is what ties this one link to customer_managed_encryption_keys.
	productFeatures   *productfeatures.Client
	bindingAuthorizer func(context.Context, pgx.Tx, uuid.UUID, bool) error
	bindingRefresh    *BindingRefreshAttempts

	// featureFlags gates rollouts; nil reads every flag as off.
	featureFlags feature.Provider

	// speakeasySigningAvailable matches the runtime deployment capability.
	speakeasySigningAvailable bool
	speakeasyReadiness        EMAProviderReadiness

	createDiscoveryBudget time.Duration
	// afterLimitStore, when set by tests, runs after a client limit change stores
	// the new deadlines, before its final check and the commit.
	afterLimitStore func(context.Context)
	// limitLockBudget bounds how long a client limit change keeps retrying
	// grants another transaction holds before it reports them busy.
	limitLockBudget time.Duration
	// limitLockOnBusy, when set by tests, runs each time a limit change finds
	// a grant held.
	limitLockOnBusy func()
}

var (
	_ issuersgen.Service     = (*Service)(nil)
	_ issuersgen.Auther      = (*Service)(nil)
	_ orgissuersgen.Service  = (*Service)(nil)
	_ orgissuersgen.Auther   = (*Service)(nil)
	_ orgclientsgen.Service  = (*Service)(nil)
	_ orgclientsgen.Auther   = (*Service)(nil)
	_ orgsessionsgen.Service = (*Service)(nil)
	_ orgsessionsgen.Auther  = (*Service)(nil)
	_ clientsgen.Service     = (*Service)(nil)
	_ clientsgen.Auther      = (*Service)(nil)
	_ sessionsgen.Service    = (*Service)(nil)
	_ sessionsgen.Auther     = (*Service)(nil)
	_ adminrsgen.Service     = (*Service)(nil)
	_ adminrsgen.Auther      = (*Service)(nil)
)

func NewService(logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider, db *pgxpool.Pool, sessionManager *sessions.Manager, authzEngine *authz.Engine, enc *encryption.Client, secrets *clientsecrets.Secrets, env *environments.EnvironmentEntries, policy *guardian.Policy, tunnels *tunnelrouting.HTTPClient, auditLogger *audit.Logger, serverURL *url.URL, identity *IdentityCommitter, refresher *RefreshService, productFeatures *productfeatures.Client, protectedResources *protectedresource.Prober) *Service {
	logger = logger.With(attr.SlogComponent("remotesessions"))
	revoker := NewUpstreamRevoker(logger, tracerProvider, meterProvider, db, enc, secrets, refresher.tokens, policy, tunnels, refresher.assertions)
	registrationTelemetry := registration.NewMetrics(logger, meterProvider)

	return &Service{
		connectionTester:  nil,
		bindingAuthorizer: nil,
		bindingRefresh:    nil,
		tracer:            tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/remotesessions"),
		logger:            logger,
		db:                db,
		auth:              auth.New(logger, db, sessionManager, authzEngine),
		sessions:          sessionManager,
		authz:             authzEngine,
		enc:               enc,
		secrets:           secrets,
		environments:      env,
		policy:            policy,
		tunnels:           tunnels,
		auditLogger:       auditLogger,
		identity:          identity,
		refresher:         refresher,
		jwksResolver:      jwks.NewResolver(policy, meterProvider, logger),
		revoker:           revoker,
		// The refresher's lease cache single-flights rotations the same way it
		// single-flights refreshes, so the two never race on one client.
		rotator:   NewClientRotator(logger, db, enc, secrets, policy, tunnels, refresher.locks, serverURL, revoker, auditLogger, registrationTelemetry),
		resources: protectedResources,

		registrationTelemetry: registrationTelemetry,
		origins:               DefaultCallbackOrigins(serverURL),

		productFeatures:           productFeatures,
		featureFlags:              nil,
		speakeasySigningAvailable: false,
		speakeasyReadiness:        nil,
		createDiscoveryBudget:     defaultCreateDiscoveryBudget,
		afterLimitStore:           nil,
		limitLockBudget:           defaultLimitLockBudget,
		limitLockOnBusy:           nil,
	}
}

// SetFeatureFlags sets the rollout flag provider. Call it during wiring,
// before the service handles requests.
func (s *Service) SetFeatureFlags(flags feature.Provider) {
	s.featureFlags = flags
}

// SetCallbackOrigins replaces the default origins, which pin every client to
// the server URL. Call it during wiring, before the service handles requests.
func (s *Service) SetCallbackOrigins(origins CallbackOrigins) {
	s.origins = origins
	s.rotator.origins = origins
}

func Attach(mux goahttp.Muxer, service *Service) {
	mw := []func(goa.Endpoint) goa.Endpoint{
		middleware.MapErrors(),
		middleware.TraceMethods(service.tracer),
	}

	issuerEndpoints := issuersgen.NewEndpoints(service)
	for _, m := range mw {
		issuerEndpoints.Use(m)
	}
	issuerssrv.Mount(mux, issuerssrv.New(issuerEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	orgIssuerEndpoints := orgissuersgen.NewEndpoints(service)
	for _, m := range mw {
		orgIssuerEndpoints.Use(m)
	}
	orgissuerssrv.Mount(mux, orgissuerssrv.New(orgIssuerEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	orgClientEndpoints := orgclientsgen.NewEndpoints(service)
	for _, m := range mw {
		orgClientEndpoints.Use(m)
	}
	orgclientssrv.Mount(mux, orgclientssrv.New(orgClientEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	orgSessionEndpoints := orgsessionsgen.NewEndpoints(service)
	for _, m := range mw {
		orgSessionEndpoints.Use(m)
	}
	orgsessionssrv.Mount(mux, orgsessionssrv.New(orgSessionEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	clientEndpoints := clientsgen.NewEndpoints(service)
	for _, m := range mw {
		clientEndpoints.Use(m)
	}
	clientssrv.Mount(mux, clientssrv.New(clientEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	sessionEndpoints := sessionsgen.NewEndpoints(service)
	for _, m := range mw {
		sessionEndpoints.Use(m)
	}
	sessionssrv.Mount(mux, sessionssrv.New(sessionEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	adminEndpoints := adminrsgen.NewEndpoints(service)
	for _, m := range mw {
		adminEndpoints.Use(m)
	}
	adminrssrv.Mount(mux, adminrssrv.New(adminEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	// Upstream Dynamic Client Registration helper. A raw handler (not a Goa
	// method) so the dashboard can register a client against an outbound
	// provider's registration_endpoint without hitting it from the browser
	// (CORS), and so the SSRF gate on the outbound call runs through
	// guardianPolicy. Relocated here from the retired oauth proxy serving path;
	// the path is unchanged so the dashboard's proxyRegisterUpstreamClient
	// surfaces keep working.
	o11y.AttachHandler(mux, "POST", "/oauth/proxy-register", func(w http.ResponseWriter, r *http.Request) {
		oops.ErrHandle(service.logger, service.handleProxyRegister).ServeHTTP(w, r)
	})
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	// These handlers enforce either project-read or human agent-owner access.
	switch ctx.Value(goa.MethodKey) {
	case "listRemoteSessions", "listBindings", "attachBinding", "detachBinding":
		authorizedCtx, err := s.auth.AuthorizeWithHandlerProjectAccess(ctx, key, schema)
		if err != nil {
			return authorizedCtx, fmt.Errorf("authorize remote-session handler access: %w", err)
		}
		return authorizedCtx, nil
	}

	return s.auth.Authorize(ctx, key, schema)
}

// SetSpeakeasySigningAvailable configures the deployment capability used by
// provider views. Organization lifecycle and eligibility remain live checks.
func (s *Service) SetSpeakeasySigningAvailable(available bool) {
	s.speakeasySigningAvailable = available
}

// SetSpeakeasyReadiness installs the runtime's live issuer eligibility check.
func (s *Service) SetSpeakeasyReadiness(check EMAProviderReadiness) {
	s.speakeasyReadiness = check
}

// defaultLimitLockBudget bounds how long a client limit change retries held grants.
const defaultLimitLockBudget = 10 * time.Second
