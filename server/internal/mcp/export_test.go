package mcp

import (
	"context"
	"errors"
	"fmt"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	otellog "go.opentelemetry.io/otel/log"

	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpriskscan"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	"github.com/speakeasy-api/gram/server/internal/urn"
	assertioncore "github.com/speakeasy-api/gram/server/internal/usersessions/assertion"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/idjag"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/privatekeyjwt"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/workload"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
	"github.com/speakeasy-api/gram/server/internal/usersessions/replay"
)

// SetRegistrationBudgetRedis replaces both registration budgets' Redis client for a test.
func (s *Service) SetRegistrationBudgetRedis(t *testing.T, client *redis.Client) {
	t.Helper()
	meter := testenv.NewMeterProvider(t)
	s.registrationLimiter = ratelimit.NewEntryPoints(client, meter, testenv.NewLogger(t)).ClientRegistration
	s.registrationIssuerLimiter = newRegistrationIssuerLimiter(client, meter)
}

// SetAuthorizeRate replaces the authorize limiter with one at rate, keyed as in
// production. Call it before mounting routes, which capture the limiter.
func (s *Service) SetAuthorizeRate(t *testing.T, client *redis.Client, rate ratelimit.Rate) {
	t.Helper()
	s.authorizeLimiter = ratelimit.New(ratelimit.NewRedisStore(client), "authorize_test_"+uuid.NewString(), rate, ratelimit.WithKey(ratelimit.ByResolvedCallerIP))
}

// SetAuthorizeLimiter replaces the authorize limiter. Call it before mounting
// routes, which capture the limiter.
func (s *Service) SetAuthorizeLimiter(l *ratelimit.Limiter) {
	s.authorizeLimiter = l
}

// AuthenticationHostRoutes lists the authentication host's routes as
// "METHOD pattern".
func AuthenticationHostRoutes(t *testing.T, h *AuthenticationHost) []string {
	t.Helper()
	var routes []string
	require.NoError(t, chi.Walk(h.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes = append(routes, method+" "+route)
		return nil
	}))
	return routes
}

// ConnectionCatalogKey exposes where an approved catalog is stored.
func ConnectionCatalogKey(organizationID string, id uuid.UUID) string {
	return connectionCatalogKey(organizationID, id)
}

// InflateConsentInventory makes a completed capture too big to freeze into a catalog.
func (s *Service) InflateConsentInventory(ctx context.Context, endpoint *ResolvedMcpEndpoint, stateID, attempt string) error {
	inventory, found, err := s.getCompletedConsentInventory(ctx, endpoint, stateID, attempt)
	if err != nil {
		return err
	}
	if !found || len(inventory.Tools) == 0 || inventory.Tools[0].Definition == nil {
		return fmt.Errorf("no completed capture for attempt %s", attempt)
	}
	inventory.Tools[0].Definition.Description = strings.Repeat("x", connectionCatalogMaxBytes)
	inventory.Tools[0].DefinitionHash = consentEvidenceHash(inventory.Tools[0].Definition)
	if err := s.consentToolInventoryCache.Store(ctx, inventory); err != nil {
		return fmt.Errorf("store inflated capture: %w", err)
	}
	return nil
}

// DrainConnectionEndings waits for once-only endings in flight.
func (s *Service) DrainConnectionEndings(ctx context.Context) error {
	return s.attemptEndings.drain(ctx)
}

// SetConnectionRecorder replaces the connection attempt recorder.
func (s *Service) SetConnectionRecorder(recorder *mcpconnectionattempts.Recorder) {
	s.connections = recorder
	if s.remoteProxyManager != nil {
		s.remoteProxyManager.Connections = recorder
	}
}

// ConnectionAttempt exposes the state's connection attempt.
func (a AuthnChallengeState) ConnectionAttempt(endpoint *ResolvedMcpEndpoint) mcpconnectionattempts.Attempt {
	return a.connectionAttempt(aivendors.CompiledSnapshot(), endpoint)
}

// SetEnvironmentLoader replaces the environment loader.
func (s *Service) SetEnvironmentLoader(loader toolconfig.EnvironmentLoader) {
	s.env = loader
}

// SetTelemetryLogger replaces the logger that writes tool call log rows.
func (s *Service) SetTelemetryLogger(logger *tm.Logger) {
	s.telemLogger = logger
}

// SetCIMDResolver replaces the client metadata document resolver.
func (s *Service) SetCIMDResolver(resolver *cimd.Resolver) {
	s.cimdResolver = resolver
}

// ErrWorkloadIssuerUntrusted and ErrWorkloadNotAdmitted expose the workload
// admission sentinels, so a test can tell which stage refused an assertion.
var (
	ErrWorkloadIssuerUntrusted = errWorkloadIssuerUntrusted
	ErrWorkloadNotAdmitted     = errWorkloadNotAdmitted
)

// SetWorkloadReplayGuard swaps the workload grant's replay guard, keeping its keys.
func (s *Service) SetWorkloadReplayGuard(guard assertioncore.ReplayGuard) error {
	verifier, err := s.workloadGrant.verifier.WithReplayGuard(guard)
	if err != nil {
		return fmt.Errorf("swap workload replay guard: %w", err)
	}
	grant := *s.workloadGrant
	grant.verifier = verifier
	s.workloadGrant = &grant
	return nil
}

// panicOnceKeyCache panics on its first read.
type panicOnceKeyCache struct {
	jwks.Cache
	armed *atomic.Bool
}

func newPanicOnceKeyCache(cache jwks.Cache) panicOnceKeyCache {
	armed := &atomic.Bool{}
	armed.Store(true)
	return panicOnceKeyCache{Cache: cache, armed: armed}
}

func (c panicOnceKeyCache) Get(ctx context.Context, key string) (jwks.CacheState, error) {
	if c.armed.CompareAndSwap(true, false) {
		panic("key cache read panicked")
	}
	state, err := c.Cache.Get(ctx, key)
	if err != nil {
		return state, fmt.Errorf("read key cache: %w", err)
	}
	return state, nil
}

// PanicNextIDJAGKeyCacheRead rebuilds the ID-JAG validator, wired as
// newIDJAGValidator wires it, so its next key cache read panics.
func (s *Service) PanicNextIDJAGKeyCacheRead(t *testing.T, redisClient *redis.Client) {
	t.Helper()
	issuerCache, err := idjag.NewIssuerKeyCache(s.db)
	require.NoError(t, err)
	cache := newPanicOnceKeyCache(issuerCache)
	store := ratelimit.NewRedisStore(redisClient)
	keyResolver, err := jwks.NewKeyResolver(
		jwks.NewResolver(s.guardianPolicy, testenv.NewMeterProvider(t), s.logger),
		cache,
		ratelimit.New(store, "idjag_jwks_refresh", idJAGKeyRefreshRate),
		ratelimit.New(store, "idjag_jwks_fetch", idJAGKeyFetchRate),
		s.logger,
	)
	require.NoError(t, err)
	keys, err := idjag.NewIssuerVerificationKeys(keyResolver, cache)
	require.NoError(t, err)
	guard, err := replay.NewRedisGuard(redisClient, "idjag_jti", assertioncore.ReplayHoldFor(idjag.MaxLifetime))
	require.NoError(t, err)
	validator, err := idjag.NewValidator(keys, guard, s.idJAGTrust)
	require.NoError(t, err)
	s.idJAGValidator = validator
}

// PanicNextClientAssertionKeyCacheRead rebuilds the client assertion
// verifier, wired as newClientAssertionVerifier wires it, so its next key
// cache read panics.
func (s *Service) PanicNextClientAssertionKeyCacheRead(t *testing.T, redisClient *redis.Client) {
	t.Helper()
	store := ratelimit.NewRedisStore(redisClient)
	keys, err := jwks.NewKeyResolver(
		jwks.NewResolver(s.guardianPolicy, testenv.NewMeterProvider(t), s.logger),
		newPanicOnceKeyCache(jwks.NewMemoryCache()),
		ratelimit.New(store, "client_assertion_jwks_refresh", clientAssertionKeyRefreshRate),
		ratelimit.New(store, "client_assertion_jwks_fetch", clientAssertionKeyFetchRate),
		s.logger,
	)
	require.NoError(t, err)
	guard, err := replay.NewRedisGuard(redisClient, "client_assertion_jti", privatekeyjwt.DefaultMaxReplayHold)
	require.NoError(t, err)
	verifier, err := privatekeyjwt.NewVerifier(keys, guard)
	require.NoError(t, err)
	s.clientAssertionVerifier = verifier
}

// AdmitWorkloadAssertion runs the workload grant's verification stages
// against real rows with the given verifier and an unlimited issuer lookup
// budget.
func AdmitWorkloadAssertion(
	ctx context.Context,
	db *pgxpool.Pool,
	verifier *workload.Verifier,
	endpoint *ResolvedMcpEndpoint,
	audiences []string,
	raw string,
) error {
	grant := &workloadGrant{
		issuers:    newWorkloadIssuerAdmission(workloadIssuerStoreLookup(db), allowAllWorkloadLookups),
		identities: workloadIdentityStoreLookup(db),
		verifier:   verifier,
		deviceKeys: workloadDeviceKeyStoreLookup(db),
	}
	_, err := admitWorkloadAssertion(ctx, grant, endpoint.workloadTenancy(), audiences, raw)
	return err
}

// VerifyRemoteGrant exposes the grant hook to tests.
func (s *Service) VerifyRemoteGrant(ctx context.Context, grant remotesessions.RemoteGrant) time.Time {
	return s.verifyRemoteGrant(ctx, mcpconnectionattempts.FromRequest(nil), grant)
}

// VerifyRemoteGrantOn runs the probe step against an endpoint the test resolved itself.
// It preserves ctx, including its deadline; unlike VerifyRemoteGrant it does not
// start detached work with a fresh callback budget.
func (s *Service) VerifyRemoteGrantOn(ctx context.Context, endpoint *ResolvedMcpEndpoint, grant remotesessions.RemoteGrant) {
	challengeState, err := s.authnChallengeCache.Get(ctx, "authnChallenge:"+grant.ParentChallengeID)
	if err != nil {
		return
	}
	s.probeRemoteGrant(ctx, s.logger, mcpconnectionattempts.FromRequest(nil), endpoint, challengeState, grant)
}

// LoadResolvedMcpEndpointByRef resumes a cached challenge's endpoint.
func (s *Service) LoadResolvedMcpEndpointByRef(ctx context.Context, ref EndpointRef) (*ResolvedMcpEndpoint, error) {
	return s.loadResolvedMcpEndpointByRef(ctx, ref)
}

// RemoteChallengeManager is the manager the service registered its grant hook on.
func (s *Service) RemoteChallengeManager() *remotesessions.ChallengeManager {
	return s.remoteChallengeMgr
}

// FailAIToolBlockedIDsRead makes the "does this organization block anything?"
// read behind the gateway block check fail with err.
func (s *Service) FailAIToolBlockedIDsRead(err error) {
	s.aiToolBlockReads.blockedTargetIDs = func(context.Context, *agentrepo.Queries, string) ([]string, error) {
		return nil, err
	}
}

// StubAIToolBlockedIDsRead makes the blocked-ids read behind the gateway block check return ids.
func (s *Service) StubAIToolBlockedIDsRead(ids []string) {
	s.aiToolBlockReads.blockedTargetIDs = func(context.Context, *agentrepo.Queries, string) ([]string, error) {
		return ids, nil
	}
}

// HookAIToolBlockedIDsRead runs hook during the blocked-ids read behind the
// gateway block check, which then reports that nothing is blocked.
func (s *Service) HookAIToolBlockedIDsRead(hook func()) {
	s.aiToolBlockReads.blockedTargetIDs = func(context.Context, *agentrepo.Queries, string) ([]string, error) {
		hook()
		return nil, nil
	}
}

// CheckAIToolGatewayBlock runs the gateway block check against one catalog snapshot.
func (s *Service) CheckAIToolGatewayBlock(ctx context.Context, snapshot *aivendors.Snapshot, organizationID string, clientID string) error {
	return s.checkAIToolGatewayBlock(ctx, s.logger, snapshot, organizationID, clientID)
}

// SetAICatalog replaces the AI client catalog store only in the test binary.
func (s *Service) SetAICatalog(store *aivendors.Store) {
	s.aiCatalog = store
}

// FailAIToolCatalogRead makes the scan-target catalog read behind the gateway
// block check fail with err, leaving the blocked-ids read intact.
func (s *Service) FailAIToolCatalogRead(err error) {
	s.aiToolBlockReads.catalog = func(context.Context, *agentrepo.Queries, string, *aivendors.Snapshot) (*aitargets.OrganizationList, error) {
		return nil, err
	}
}

// SetRemoteSessionRecheckPacing swaps the sweep's per-host limiter rate and claim batch for a test.
func (s *Service) SetRemoteSessionRecheckPacing(rate ratelimit.Rate, batch int32) {
	r := s.remoteSessionRecheck
	r.batch = batch
	if r.limiterStore != nil {
		r.limiter = ratelimit.New(r.limiterStore, "remote_session_recheck_host", rate)
	}
}

// SetRiskScanEvaluator replaces observation only in the test binary.
func (s *Service) SetRiskScanEvaluator(evaluator *mcpriskscan.Evaluator) {
	s.scanEvaluator = evaluator
}

// SetPosthog replaces the product analytics client only in the test binary.
func (s *Service) SetPosthog(p *posthog.Posthog) {
	s.posthog = p
}

// SetPrepareMandatory replaces the shadow's caller admission, so a test can
// count or delay admissions.
func (s *Service) SetPrepareMandatory(prepare func(context.Context) (authz.MandatoryAuthorization, error)) {
	s.prepareMandatory = prepare
}

// ConnectionRecoveryLink names what a test connection link binds.
type ConnectionRecoveryLink struct {
	OrganizationID string
	UserID         string
	ProjectID      uuid.UUID
	McpServerID    uuid.UUID
	AuthClientID   uuid.UUID
	RegistrationID uuid.UUID
	// UserSessionIssuerID and UpstreamResource are the server's sign-in and
	// upstream; a link that names no sign-in gets one that does not exist.
	UserSessionIssuerID uuid.UUID
	UpstreamResource    string
}

// IssueConnectionRecovery stores a connection link and returns its path.
func (s *Service) IssueConnectionRecovery(ctx context.Context, link ConnectionRecoveryLink) (string, error) {
	token, err := generateOpaqueToken()
	if err != nil {
		return "", err
	}
	signIn := link.UserSessionIssuerID
	if signIn == uuid.Nil {
		signIn = uuid.New()
	}
	err = s.connectionRecoveryCache.Store(ctx, connectionRecovery{
		ID: token, OrganizationID: link.OrganizationID, UserID: link.UserID, ProjectID: link.ProjectID,
		UserSessionIssuerID: signIn, McpServerID: link.McpServerID, McpSlug: "server", ServerName: "Server", UpstreamResource: link.UpstreamResource,
		AuthClientID: link.AuthClientID, RegistrationID: link.RegistrationID, CreatedAt: time.Now(),
	})
	if err != nil {
		return "", fmt.Errorf("store connection link: %w", err)
	}
	return connectionRecoveryPath + token, nil
}

// SetBrowserSession replaces how a browser's session token authenticates.
func (s *Service) SetBrowserSession(authenticate func(context.Context, string) (context.Context, error)) {
	s.browserSession = authenticate
}

type fixedPermitter bool

func (p fixedPermitter) Permitted(context.Context, authClientPermitRequest) (bool, error) {
	return bool(p), nil
}

// FailConsentAgentLookup makes the consent access decision's eligible-agent lookup fail.
func (s *Service) FailConsentAgentLookup(err error) {
	s.consentAgentLookup = func(context.Context, AuthnChallengeState, *ResolvedMcpEndpoint) ([]consentAgentOption, error) {
		return nil, err
	}
}

// SetAuthClientPermitted answers every auth client permission check with allowed.
func (s *Service) SetAuthClientPermitted(allowed bool) {
	s.authClientPermitter = fixedPermitter(allowed)
}

// RemoteLoginState reads a started remote login by its state parameter.
func (s *Service) RemoteLoginState(ctx context.Context, state string) (remotesessions.RemoteLoginState, error) {
	remote, err := s.remoteLoginCache.Get(ctx, "remoteLogin:"+state)
	if err != nil {
		return remote, fmt.Errorf("load remote login: %w", err)
	}
	return remote, nil
}

// VerifyConnectionRecoveryCompletion runs the completion check of a
// connection link's login.
func (s *Service) VerifyConnectionRecoveryCompletion(r *http.Request, remote remotesessions.RemoteLoginState) (bool, error) {
	return s.verifyConnectionRecoveryCompletion(r, remote)
}

// TagTunnelOutage and ErrTunnelNoRoute expose the answer every tunneled path shares.
var (
	TagTunnelOutage  = tagTunnelOutage
	ErrTunnelNoRoute = errTunnelNoRoute
)

// SetDB swaps only the pool the service reads endpoints through, to fail that first read.
func (s *Service) SetDB(db *pgxpool.Pool) {
	s.db = db
}

// ConnectionRouteFailureForOutage is what Code Mode reports for a connection in an outage.
func ConnectionRouteFailureForOutage(slug string, outage error, canConnect bool) (string, string) {
	return connectionRouteFailure(linkedMemberOutage(metaMember{slug: slug}, outage, ""), canConnect)
}

// RemoteSessionUnavailableError exposes the answer for a required connection in an outage.
var RemoteSessionUnavailableError = remoteSessionUnavailableError

// SetAuthzEngine swaps the authorization engine, to make it fail.
func (s *Service) SetAuthzEngine(engine *authz.Engine) {
	s.authz = engine
}

// SetIDPSessionRevoker swaps what ends identity provider sessions, to observe or fail it.
func (s *Service) SetIDPSessionRevoker(revoker sessions.SessionRevoker) {
	s.idpSessions = revoker
}

// SetIdentityResolver swaps the identity provider client, to observe the sign-ins it starts.
func (s *Service) SetIdentityResolver(resolver IdentityResolver) {
	s.identityResolver = resolver
}

// SetChatSessionsManager swaps the store revocation checks read, to take it down.
func (s *Service) SetChatSessionsManager(manager *chatsessions.Manager) {
	s.chatSessionsManager = manager
}

// ConnectionRecoveryRoute and ConnectionRecoveryDonePath expose the link's routes.
const (
	ConnectionRecoveryRoute    = connectionRecoveryRoute
	ConnectionRecoveryDonePath = connectionRecoveryDonePath
	RemoteLoginBindPath        = remoteLoginBindPath
)

// ConnectionSubject exposes whose stored connection a typed auth client
// serves for the caller in ctx.
func ConnectionSubject(ctx context.Context, subject urn.SessionSubject) urn.SessionSubject {
	return connectionSubject(ctx, subject)
}

// ConnectionRecoveryErrorFor runs the gate's connection answer for a direct
// endpoint whose typed auth client resolved to clientID.
func (s *Service) ConnectionRecoveryErrorFor(ctx context.Context, endpoint *ResolvedMcpEndpoint, subject urn.SessionSubject, clientID, registrationID uuid.UUID, clientType string) (error, bool) {
	res := gapResolution("")
	res.outcome = authClientResolved
	res.clientID = clientID
	res.clientType = clientType
	res.serverName = "Linear"
	authentication := &issuerGateAuthentication{
		endpoint: endpoint, protectedResourceURL: "", mcpURL: "", surface: "", subject: subject, refreshableUserSession: false,
		chosenClient: uuid.NullUUID{UUID: registrationID, Valid: true}, chosenNoAuth: false, authClient: &res, authorizerOwner: "",
	}
	return s.connectionRecoveryError(ctx, authentication, nil)
}

type callerRecordingPermitter struct {
	mu    sync.Mutex
	users []string
}

func (p *callerRecordingPermitter) Permitted(ctx context.Context, _ authClientPermitRequest) (bool, error) {
	user := ""
	if authCtx, ok := contextvalues.GetAuthContext(ctx); ok && authCtx != nil {
		user = authCtx.UserID
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.users = append(p.users, user)
	return true, nil
}

// RecordAuthClientPermitCallers allows every auth client and returns the
// users each permission check was judged for, empty for a check made with no
// signed-in caller.
func (s *Service) RecordAuthClientPermitCallers() func() []string {
	permitter := &callerRecordingPermitter{mu: sync.Mutex{}, users: nil}
	s.authClientPermitter = permitter
	return func() []string {
		permitter.mu.Lock()
		defer permitter.mu.Unlock()
		return slices.Clone(permitter.users)
	}
}

// SetAuthClientPermission installs a mutable permit decision in the test binary.
func (s *Service) SetAuthClientPermission(allowed func() bool) {
	s.authClientPermitter = testAuthClientPermission(allowed)
}

type testAuthClientPermission func() bool

func (f testAuthClientPermission) Permitted(context.Context, authClientPermitRequest) (bool, error) {
	return f(), nil
}

// RecordConnectionPopupGrant exercises the callback's parent-state correlation.
func (s *Service) RecordConnectionPopupGrant(ctx context.Context, grant remotesessions.RemoteGrant) error {
	return s.recordConnectionPopupGrant(ctx, grant)
}

// SetIDJAGTrust replaces the trust lookup metadata uses to advertise the ID-JAG grant.
func (s *Service) SetIDJAGTrust(store idjag.Store) {
	s.idJAGTrust = store
}

// StaleNoAuthWarned reports whether the stale choice warning already fired for this subject, server and reason.
func (s *Service) StaleNoAuthWarned(subject string, serverID uuid.UUID, reason string) bool {
	return s.staleNoAuthLog.seen.Contains(subject + "|" + serverID.String() + "|" + reason)
}

// NewExportingConnectionRecorder stores every row; exported shuts it down and returns what the export published.
func NewExportingConnectionRecorder(t *testing.T) (recorder *mcpconnectionattempts.Recorder, exported func() []otellog.Record) {
	t.Helper()
	sink := &verdictExportSink{mu: sync.Mutex{}, records: nil}
	logsOn := func(context.Context, string) (bool, error) { return true, nil }
	recorder = mcpconnectionattempts.NewRecorder(testenv.NewLogger(t), testenv.NewMeterProvider(t), storingConn{}, logsOn, mcpconnectionattempts.WithExport(sink))
	return recorder, func() []otellog.Record {
		require.NoError(t, recorder.Shutdown(t.Context()))
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return slices.Clone(sink.records)
	}
}

// MarkConsentSwitched writes a slug-less switch marker on issuerID, which only shared-server lookups honour.
func (s *Service) MarkConsentSwitched(ctx context.Context, stateID string, issuerID uuid.UUID, clientName string) error {
	if err := s.accountSwitchCache.Store(ctx, accountSwitchMarker{ID: stateID, McpSlug: "", UserSessionIssuerID: issuerID.String(), ClientName: clientName}); err != nil {
		return fmt.Errorf("store switch marker: %w", err)
	}
	return nil
}

// BindConsentBrowser binds state to a new browser, as authorize does, and returns that browser's cookie.
func BindConsentBrowser(state *AuthnChallengeState, origin string) (*http.Cookie, error) {
	return bindConsentBrowser(state, state.mintOriginOr(origin), time.Now())
}

// ConsentBrowserMatches reports whether r comes from the browser state is bound to.
func ConsentBrowserMatches(r *http.Request, state AuthnChallengeState) bool {
	return consentBrowserMatches(r, state, time.Now())
}

// ConsentSwitched reports whether an account switch marked stateID as spent.
func (s *Service) ConsentSwitched(ctx context.Context, stateID string) bool {
	_, err := s.accountSwitchCache.Get(ctx, "authnChallengeSwitched:"+stateID)
	return err == nil
}

// AgentConnectionsOutageError is the consent page's answer when an agent's connection is in an outage.
func AgentConnectionsOutageError(w http.ResponseWriter, err error) error {
	return agentConnectionsOutage(remoteSessionUnavailableError(w, err), err)
}

// DrainCIMDCandidates closes the candidate recorder, which waits for the
// writes it admitted, and replaces it, as a new process would.
func (s *Service) DrainCIMDCandidates(t *testing.T) {
	t.Helper()
	s.cimdCandidates.Close()
	s.cimdCandidates = cimdcandidates.NewRecorder(s.db, testenv.NewMeterProvider(t), s.logger)
}

// evictionHookCache runs a hook before each prefix eviction, so a test can
// act while consent cleans up its tool inventory.
type evictionHookCache struct {
	cache.Cache
	hook func()
}

func (c evictionHookCache) DeleteByPrefix(ctx context.Context, prefix string) error {
	c.hook()
	if err := c.Cache.DeleteByPrefix(ctx, prefix); err != nil {
		return fmt.Errorf("delete by prefix: %w", err)
	}
	return nil
}

// HookConsentInventoryEviction runs hook each time consent evicts its tool
// inventory, before the eviction itself.
func (s *Service) HookConsentInventoryEviction(hook func()) {
	s.consentToolInventoryCache = cache.NewTypedObjectCache[consentToolInventory](s.logger, evictionHookCache{Cache: s.connectionCatalogCache, hook: hook}, cache.SuffixNone)
}

// setRecordingCache records the keys written through it.
type setRecordingCache struct {
	cache.Cache
	mu   *sync.Mutex
	keys *[]string
}

func (c setRecordingCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	c.mu.Lock()
	*c.keys = append(*c.keys, key)
	c.mu.Unlock()
	if err := c.Cache.Set(ctx, key, value, ttl); err != nil {
		return fmt.Errorf("set: %w", err)
	}
	return nil
}

// RecordUserSessionGrantKeys records the cache key of every authorization
// code grant stored from now on, and returns a reader for them.
func (s *Service) RecordUserSessionGrantKeys() func() []string {
	var mu sync.Mutex
	keys := []string{}
	s.userSessionGrantCache = cache.NewTypedObjectCache[UserSessionGrant](s.logger, setRecordingCache{Cache: s.connectionCatalogCache, mu: &mu, keys: &keys}, cache.SuffixNone)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(keys)
	}
}

// UserSessionGrantStored reports whether a grant is still cached at key.
func (s *Service) UserSessionGrantStored(ctx context.Context, key string) (bool, error) {
	var grant UserSessionGrant
	err := s.connectionCatalogCache.Get(ctx, key, &grant)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, redisCache.ErrCacheMiss) {
		return false, nil
	}
	return false, fmt.Errorf("read grant: %w", err)
}

// DisableDirectLookups simulates an exhausted cold verification budget.
func (s *Service) DisableDirectLookups() {
	s.directIssuers.charge = func(context.Context, string) (ratelimit.Result, error) {
		return ratelimit.Result{Allowed: false, Remaining: 0, RetryAfter: time.Second}, nil
	}
}
