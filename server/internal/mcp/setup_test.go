package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/dev-idp/pkg/devidptest"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz"
	"github.com/speakeasy-api/gram/server/internal/mcpriskscan"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/selectionbackfill"
	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientcredentials"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/toolcallobserver"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	keys_gen "github.com/speakeasy-api/gram/server/gen/keys"
	"github.com/speakeasy-api/gram/server/internal/assistant_platform_mcp_adapter"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authclients"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	deployments_repo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/keys"
	"github.com/speakeasy-api/gram/server/internal/killswitches/mcptoolexecution"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/otel/dialect"
	"github.com/speakeasy-api/gram/server/internal/otelpub"
	"github.com/speakeasy-api/gram/server/internal/platformmcp"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	platformtoolsruntime "github.com/speakeasy-api/gram/server/internal/platformtools/runtime"
	platformskills "github.com/speakeasy-api/gram/server/internal/platformtools/skills"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	tools_repo "github.com/speakeasy-api/gram/server/internal/tools/repo"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true, Temporal: true})
	if err != nil {
		log.Fatalf("Failed to launch test infrastructure: %v", err)
		os.Exit(1)
	}

	infra = res
	mcp.TestInfra = res

	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("Failed to cleanup test infrastructure: %v", err)
		os.Exit(1)
	}

	os.Exit(code)
}

// fixtureAuthnCache binds handcrafted third-party consent states and records
// their browser cookie. Real /authorize flows bypass this cache adapter and
// must forward their Set-Cookie explicitly.
type fixtureAuthnCache struct {
	cache.TypedCacheObject[mcp.AuthnChallengeState]
	browsers *sync.Map // challenge ID to cookie
	origin   string
}

func (c fixtureAuthnCache) Store(ctx context.Context, state mcp.AuthnChallengeState) error {
	if !state.FirstParty && state.Federation == nil && state.Browser == nil && state.Subject != nil {
		cookie, err := mcp.BindConsentBrowser(&state, c.origin)
		if err != nil {
			return fmt.Errorf("bind fixture browser: %w", err)
		}
		c.browsers.Store(state.ID, cookie)
	}
	if err := c.TypedCacheObject.Store(ctx, state); err != nil {
		return fmt.Errorf("store fixture challenge: %w", err)
	}
	return nil
}

type testInstance struct {
	principalCredentials *principalcredential.Issuer
	// assistantTokens mints and authorizes assistant turn credentials.
	assistantTokens     *assistanttokens.Manager
	service             *migratedService
	conn                *pgxpool.Pool
	sessionManager      *sessions.Manager
	serverURL           *url.URL
	siteURL             *url.URL
	logger              *slog.Logger
	tracerProvider      trace.TracerProvider
	cacheAdapter        cache.Cache
	chatSessionsManager *chatsessions.Manager
	authnChallengeCache fixtureAuthnCache
	enc                 *encryption.Client
	authzEngine         *authz.Engine
	audit               *audit.Logger
	tunnelRoutes        *snapshotRouteTable
	// features is the injectable flag provider wired into the service; tests
	// enable flag-gated behavior (e.g. the Platform MCP assistant toolset
	// variant) with SetFlagVariant.
	features *feature.InMemory

	// productFeatures writes organization entitlements such as Code Mode.
	productFeatures  *productfeatures.Client
	efficacySignaler *background.ThrottledSignaler
	// clientCredentials serves self clients from the production minter;
	// tests replace it to control the outbound credential.
	clientCredentials *testClientCredentials
	toolCallRecords   *toolCallRecorder
	// remoteProxyManager builds the service's remote and tunnel proxies; tests
	// that assert tunnel activity metrics install a collector on it.
	remoteProxyManager *remotemcp.ProxyManager

	// aiCatalog is the service's catalog store; tests publish snapshots to it.
	aiCatalog *aivendors.Store
	// slackTransport intercepts outbound Slack API calls made by the built-in
	// assistant-slack toolset in tests.
	slackTransport *testSlackTransport
}

type testSlackTransport struct {
	mu      sync.Mutex
	handler func(*http.Request) (*http.Response, error)
}

func (t *testSlackTransport) set(fn func(*http.Request) (*http.Response, error)) {
	t.mu.Lock()
	t.handler = fn
	t.mu.Unlock()
}

func (t *testSlackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	fn := t.handler
	t.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return nil, fmt.Errorf("unexpected Slack HTTP request (%s %s) with no test handler configured", req.Method, req.URL.String())
}

// migratedService records typed choices for fixtures that explicitly seed a
// server offer but don't exercise credential issuance themselves.
type migratedService struct {
	*mcp.Service
	conn             *pgxpool.Pool
	orgID            string
	authnCache       fixtureAuthnCache
	remoteLoginCache cache.TypedCacheObject[remotesessions.RemoteLoginState]
	// manual leaves associations and choices to the test, for tests of how
	// serving treats a missing or particular choice.
	manual bool
}

// migrate is best effort: a test that breaks the database on purpose to
// exercise a failure path sees the service meet the same broken database.
func (s *migratedService) migrate(ctx context.Context) {
	if s.manual {
		return
	}
	ctx = context.WithoutCancel(ctx)
	_, _ = selectionbackfill.Run(ctx, s.conn, selectionbackfill.Options{OrganizationID: s.orgID, Apply: true, PageSize: 0, TypedOnly: true})
}

func (s *migratedService) ServePublic(w http.ResponseWriter, r *http.Request) error {
	s.migrate(r.Context())
	return s.Service.ServePublic(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) ServeOrganizationGateway(w http.ResponseWriter, r *http.Request) error {
	s.migrate(r.Context())
	return s.Service.ServeOrganizationGateway(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

// carryFixtureBrowser simulates the browser for handcrafted fixtures only.
func (s *migratedService) carryFixtureBrowser(r *http.Request, stateID string) {
	if stateID == "" {
		return
	}
	if value, ok := s.authnCache.browsers.Load(stateID); ok {
		cookie, ok := value.(*http.Cookie)
		if !ok {
			panic("invalid fixture browser cookie")
		}
		if _, err := r.Cookie(cookie.Name); errors.Is(err, http.ErrNoCookie) {
			r.AddCookie(cookie)
		}
	}
}

func (s *migratedService) carryConsentBrowser(r *http.Request) {
	stateID := r.Header.Get("Gram-Consent-State")
	if stateID == "" {
		stateID = r.URL.Query().Get("state")
	}
	if stateID == "" && r.Method == http.MethodPost && r.Body != nil {
		if r.PostForm != nil {
			stateID = r.PostForm.Get("state")
		} else {
			body, err := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if err != nil {
				return
			}
			for field := range strings.SplitSeq(string(body), "&") {
				if value, found := strings.CutPrefix(field, "state="); found {
					stateID, _ = url.QueryUnescape(value)
					break
				}
			}
		}
	}
	s.carryFixtureBrowser(r, stateID)
}

func (s *migratedService) ServeConsent(w http.ResponseWriter, r *http.Request, endpoint *mcp.ResolvedMcpEndpoint) error {
	s.carryConsentBrowser(r)
	s.migrate(r.Context())
	return s.Service.ServeConsent(w, r, endpoint) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) ServeConsentAction(w http.ResponseWriter, r *http.Request, endpoint *mcp.ResolvedMcpEndpoint) error {
	s.carryConsentBrowser(r)
	s.migrate(r.Context())
	return s.Service.ServeConsentAction(w, r, endpoint) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) ServeConsentMCP(w http.ResponseWriter, r *http.Request, endpoint *mcp.ResolvedMcpEndpoint) error {
	s.carryConsentBrowser(r)
	s.migrate(r.Context())
	return s.Service.ServeConsentMCP(w, r, endpoint) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleToken(w http.ResponseWriter, r *http.Request) error {
	s.migrate(r.Context())
	return s.Service.HandleToken(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleConsent(w http.ResponseWriter, r *http.Request) error {
	s.carryConsentBrowser(r)
	s.migrate(r.Context())
	return s.Service.HandleConsent(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleConsentAction(w http.ResponseWriter, r *http.Request) error {
	s.carryConsentBrowser(r)
	return s.Service.HandleConsentAction(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleConsentMCP(w http.ResponseWriter, r *http.Request) error {
	s.carryConsentBrowser(r)
	return s.Service.HandleConsentMCP(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleSharedConsent(w http.ResponseWriter, r *http.Request) error {
	s.carryConsentBrowser(r)
	return s.Service.HandleSharedConsent(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleSharedConsentAction(w http.ResponseWriter, r *http.Request) error {
	s.carryConsentBrowser(r)
	return s.Service.HandleSharedConsentAction(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleSharedConsentMCP(w http.ResponseWriter, r *http.Request) error {
	s.carryConsentBrowser(r)
	return s.Service.HandleSharedConsentMCP(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleRemoteLoginCallback(w http.ResponseWriter, r *http.Request) error {
	remote, err := s.remoteLoginCache.Get(r.Context(), "remoteLogin:"+r.URL.Query().Get("state"))
	if err == nil {
		s.carryFixtureBrowser(r, remote.ParentChallengeID)
	}
	return s.Service.HandleRemoteLoginCallback(w, r) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) ApplyIssuerGate(ctx context.Context, w http.ResponseWriter, authToken, baseURL string, endpoint *mcp.ResolvedMcpEndpoint) (context.Context, map[uuid.UUID]remotesessions.UpstreamToken, *toolfilter.SessionPolicy, error) {
	s.migrate(ctx)
	return s.Service.ApplyIssuerGate(ctx, w, nil, authToken, baseURL, endpoint) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) HandleToolsCall(ctx context.Context, inputs *mcp.McpInputs, toolName string, arguments json.RawMessage) (*mcp.ToolCallResult, error) {
	s.migrate(ctx)
	return s.Service.HandleToolsCall(ctx, inputs, toolName, arguments) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) SweepRemoteSessionRechecks(ctx context.Context) (int, error) {
	s.migrate(ctx)
	return s.Service.SweepRemoteSessionRechecks(ctx) //nolint:wrapcheck // a transparent wrapper returns the service's own error
}

func (s *migratedService) VerifyRemoteGrant(ctx context.Context, grant remotesessions.RemoteGrant) time.Time {
	s.migrate(ctx)
	return s.Service.VerifyRemoteGrant(ctx, grant)
}

func (s *migratedService) VerifyRemoteGrantOn(ctx context.Context, endpoint *mcp.ResolvedMcpEndpoint, grant remotesessions.RemoteGrant) {
	s.migrate(ctx)
	s.Service.VerifyRemoteGrantOn(ctx, endpoint, grant)
}

// testClientCredentials is the challenge manager's client credential source.
// It delegates to the production minter until a test replaces the source.
type testClientCredentials struct {
	mu     sync.Mutex
	source remotesessions.ClientCredentialSource
}

func (c *testClientCredentials) Credential(ctx context.Context, req remotesessions.ClientCredentialRequest) (remotesessions.ClientCredential, error) {
	c.mu.Lock()
	source := c.source
	c.mu.Unlock()

	cred, err := source.Credential(ctx, req)
	if err != nil {
		return cred, fmt.Errorf("test client credential source: %w", err)
	}
	return cred, nil
}

// use replaces the source for the rest of the test.
func (c *testClientCredentials) use(source remotesessions.ClientCredentialSource) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.source = source
}

// toolCallRecorder keeps every tool call record the gateway publishes.
type toolCallRecorder struct {
	mu       sync.Mutex
	records  []*otelv1.InboundLogRecord
	attempts int
	err      error
}

func (r *toolCallRecorder) Publish(_ context.Context, record *otelv1.InboundLogRecord, _ ...gcp.PublishOption) gcp.PublishResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
	if r.err != nil {
		return gcp.NewErrPublishResult(r.err)
	}
	r.records = append(r.records, record)
	return gcp.NewSuccessPublishResult()
}

func (*toolCallRecorder) Stop(context.Context) error { return nil }

func (r *toolCallRecorder) all() []*otelv1.InboundLogRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}

// publishAttempts counts records handed to the publisher, refused ones included.
func (r *toolCallRecorder) publishAttempts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts
}

func (r *toolCallRecorder) failWith(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

// newTestMCPService wires a permissive identity resolver. Tests asserting
// non-member behaviour or specific IDP responses must use
// newTestMCPServiceWithIdentityResolver with their own mock.
func newTestMCPService(t *testing.T) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{hasAccessOK: true})
}

func newTestMCPServiceWithoutTemporal(t *testing.T) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithPoolConfigAndTemporal(
		t,
		testenv.NewLogger(t),
		testenv.NewMeterProvider(t),
		&mockIdentityResolver{hasAccessOK: true},
		mcp.TunnelPublicConfig{
			SessionTTL:         0,
			LiveSessionCap:     0,
			InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
			RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
			MaxRequestLifetime: 0,
		},
		nil,
		nil,
		false,
		mcp.MetaRuntimeConfig{MemberCallTimeout: 0, ValidationTimeout: 0, AutoVerifyWait: 0},
		testenv.NewTracerProvider(t),
		nil, nil, "",
	)
}

// errorLogRecorder is a slog.Handler that keeps the messages of ERROR-level
// records, so a test can assert a code path logs nothing at that level. It
// guards its state so a handler that fans out to goroutines stays safe to
// assert on. Attributes and groups are dropped: the service derives loggers
// with logger.With, and returning the receiver is what keeps those derived
// loggers reporting into the same recorder.
type errorLogRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (r *errorLogRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *errorLogRecorder) Handle(_ context.Context, record slog.Record) error {
	if record.Level < slog.LevelError {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, record.Message)

	return nil
}

func (r *errorLogRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *errorLogRecorder) WithGroup(string) slog.Handler      { return r }

// reset drops everything recorded so far, so a test can ignore whatever its
// fixture setup logged and assert only on the code path under test.
func (r *errorLogRecorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = nil
}

func (r *errorLogRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.msgs)
}

// newTestMCPServiceWithLogger wires the permissive identity resolver over a
// caller-supplied logger, for tests that assert on what the service logs.
// testenv.NewLogger discards records unless the run is verbose, so a test that
// needs to see them has to supply its own.
func newTestMCPServiceWithLogger(t *testing.T, logger *slog.Logger) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithTunnelPublicConfigAndCacheWrapper(t, logger, testenv.NewMeterProvider(t), &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		MaxRequestLifetime: 0,
	}, nil)
}

func newTestMCPServiceWithCacheWrapper(t *testing.T, wrap func(cache.Cache) cache.Cache) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithTunnelPublicConfigAndCacheWrapper(t, testenv.NewLogger(t), testenv.NewMeterProvider(t), &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		MaxRequestLifetime: 0,
	}, wrap)
}

// newTestMCPServiceWithMeterProvider wires the permissive identity resolver
// over the caller's meter provider, for tests that assert on the metrics the
// service records rather than the noop provider the other constructors use.
func newTestMCPServiceWithMeterProvider(t *testing.T, meterProvider metric.MeterProvider) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithTunnelPublicConfigAndCacheWrapper(t, testenv.NewLogger(t), meterProvider, &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		MaxRequestLifetime: 0,
	}, nil)
}

// newTestMCPServiceWithDevIDP launches an in-process dev-idp instance and
// wires the service with a real *identity.Resolver pointing at it. Use this
// for tests exercising HandleAuthorize / HandleIDPCallback that need a real
// BuildAuthorizationURL (redirect_uri shape, oauth21 authorize endpoint)
// rather than the static-return mockIdentityResolver.
func newTestMCPServiceWithDevIDP(t *testing.T) (context.Context, *testInstance, *devidptest.Instance) {
	t.Helper()
	idp := devidptest.Launch(t, devidptest.LaunchOpts{})
	resolver := identity.NewResolver(
		testenv.NewLogger(t),
		testenv.NewTracerProvider(t),
		cache.NoopCache,
		idp.OAuth21URL,
		"devidp-test-client", // non-"client_" prefix routes through idpBaseURL
		nil,                  // idpClient — BuildAuthorizationURL doesn't touch it
		nil, nil, nil, nil, nil, nil,
		cache.SuffixNone,
	)
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, resolver)
	return ctx, ti, idp
}

func newTestMCPServiceWithIdentityResolver(t *testing.T, identityResolver mcp.IdentityResolver) (context.Context, *testInstance) {
	t.Helper()

	return newTestMCPServiceWithTunnelPublicConfig(t, identityResolver, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		MaxRequestLifetime: 0,
	})
}

// newTestMCPServiceWithMeterProviderAndGuardianOptions wires the permissive
// identity resolver over the caller's meter provider plus extra guardian
// policy options — e.g. guardian.WithTLSRootCAs so CIMD document fetches
// trust an httptest.NewTLSServer certificate.
func newTestMCPServiceWithMeterProviderAndGuardianOptions(t *testing.T, meterProvider metric.MeterProvider, guardianOpts ...func(*guardian.Policy)) (context.Context, *testInstance) {
	t.Helper()

	return newTestMCPServiceWithTunnelPublicConfigAndCacheWrapper(t, testenv.NewLogger(t), meterProvider, &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		MaxRequestLifetime: 0,
	}, nil, guardianOpts...)
}

func newTestMCPServiceWithTunnelPublicConfig(t *testing.T, identityResolver mcp.IdentityResolver, tunnelPublicConfig mcp.TunnelPublicConfig, guardianOpts ...func(*guardian.Policy)) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithTunnelPublicConfigAndCacheWrapper(t, testenv.NewLogger(t), testenv.NewMeterProvider(t), identityResolver, tunnelPublicConfig, nil, guardianOpts...)
}

func newTestMCPServiceWithTunnelPublicConfigAndCacheWrapper(
	t *testing.T,
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	identityResolver mcp.IdentityResolver,
	tunnelPublicConfig mcp.TunnelPublicConfig,
	wrapCache func(cache.Cache) cache.Cache,
	guardianOpts ...func(*guardian.Policy),
) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithPoolConfig(t, logger, meterProvider, identityResolver, tunnelPublicConfig, wrapCache, nil, mcp.MetaRuntimeConfig{MemberCallTimeout: 0, ValidationTimeout: 0}, guardianOpts...)
}

// newTestMCPServiceWithValidationTimeout shortens the probe deadline so a hanging upstream fails fast.
func newTestMCPServiceWithValidationTimeout(t *testing.T, meterProvider metric.MeterProvider, validationTimeout time.Duration) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithMetaRuntime(t, meterProvider, mcp.MetaRuntimeConfig{MemberCallTimeout: 0, ValidationTimeout: validationTimeout, AutoVerifyWait: 0, RecheckInterval: recheckTestInterval})
}

func newTestMCPServiceWithMetaRuntime(t *testing.T, meterProvider metric.MeterProvider, metaRuntime mcp.MetaRuntimeConfig) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithPoolConfig(t, testenv.NewLogger(t), meterProvider, &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		MaxRequestLifetime: 0,
	}, nil, nil, metaRuntime)
}

func newTestMCPServiceWithPoolConfig(
	t *testing.T,
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	identityResolver mcp.IdentityResolver,
	tunnelPublicConfig mcp.TunnelPublicConfig,
	wrapCache func(cache.Cache) cache.Cache,
	configurePool func(*pgxpool.Config),
	metaRuntime mcp.MetaRuntimeConfig,
	guardianOpts ...func(*guardian.Policy),
) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithPoolConfigAndTemporal(t, logger, meterProvider, identityResolver, tunnelPublicConfig, wrapCache, configurePool, true, metaRuntime, testenv.NewTracerProvider(t), nil, nil, "", guardianOpts...)
}

// newTestMCPServiceWithPlatformMCPReadTools composes the Platform MCP read
// toolset into the service, for the tests that list or call its tools. The
// other constructors serve that toolset empty: building the Platform MCP
// runtime prepares every tool's JSON schema, and doing it in every fixture was
// most of this package's CPU time. Spans are recorded as in
// newTestMCPServiceWithScanSpans.
func newTestMCPServiceWithPlatformMCPReadTools(t *testing.T) (context.Context, *testInstance, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	ctx, ti := buildTestMCPService(t, testenv.NewLogger(t), testenv.NewMeterProvider(t), &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{}, nil, nil, false, mcp.MetaRuntimeConfig{}, provider, nil, nil, "", true, nil)
	return ctx, ti, recorder
}

func newTestMCPServiceWithPoolConfigAndTemporal(
	t *testing.T,
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	identityResolver mcp.IdentityResolver,
	tunnelPublicConfig mcp.TunnelPublicConfig,
	wrapCache func(cache.Cache) cache.Cache,
	configurePool func(*pgxpool.Config),
	withTemporal bool,
	metaRuntime mcp.MetaRuntimeConfig,
	tracerProvider trace.TracerProvider,
	funcs functions.ToolCaller,
	callerAssertions *mcpauthz.Issuer,
	// serverURLOverride replaces the default http://0.0.0.0 server URL when
	// non-empty, for paths that only accept an https issuer on it.
	serverURLOverride string,
	guardianOpts ...func(*guardian.Policy),
) (context.Context, *testInstance) {
	t.Helper()
	return buildTestMCPService(t, logger, meterProvider, identityResolver, tunnelPublicConfig, wrapCache, configurePool, withTemporal, metaRuntime, tracerProvider, funcs, callerAssertions, serverURLOverride, false, nil, guardianOpts...)
}

func buildTestMCPService(
	t *testing.T,
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	identityResolver mcp.IdentityResolver,
	tunnelPublicConfig mcp.TunnelPublicConfig,
	wrapCache func(cache.Cache) cache.Cache,
	configurePool func(*pgxpool.Config),
	withTemporal bool,
	metaRuntime mcp.MetaRuntimeConfig,
	tracerProvider trace.TracerProvider,
	funcs functions.ToolCaller,
	callerAssertions *mcpauthz.Issuer,
	serverURLOverride string,
	withPlatformMCPReadTools bool,
	refreshRecorder *mcpconnectionattempts.Recorder,
	guardianOpts ...func(*guardian.Policy),
) (context.Context, *testInstance) {
	t.Helper()

	ctx := t.Context()
	if callerAssertions == nil {
		var err error
		callerAssertions, err = sharedCallerIssuer()
		require.NoError(t, err)
	}

	guardianPolicy, err := guardian.NewUnsafePolicy(tracerProvider, []string{}, guardianOpts...)
	require.NoError(t, err)

	conn, err := infra.CloneTestDatabase(t, "mcptest")
	require.NoError(t, err)
	if configurePool != nil {
		config := conn.Config()
		configurePool(config)
		conn, err = pgxpool.NewWithConfig(ctx, config)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
	}

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	billingClient := billing.NewStubClient(logger, tracerProvider)

	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-test"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	fixtureAuth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	rawServerURL := "http://0.0.0.0"
	if serverURLOverride != "" {
		rawServerURL = serverURLOverride
	}
	serverURL, err := url.Parse(rawServerURL)
	require.NoError(t, err)

	siteURL, err := url.Parse("http://0.0.0.0")
	require.NoError(t, err)

	enc := testenv.NewEncryptionClient(t)
	mcpMetadataRepo := mcpmetadata_repo.New(conn)
	env := environments.NewEnvironmentEntries(logger, conn, enc, mcpMetadataRepo)
	// These tests do not exercise analytics. A nonempty fake key starts live
	// PostHog workers that outlive every fixture and accumulate under -count.
	posthog := posthog.New(ctx, logger, "", "", "")
	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)
	mcpCache := cache.Cache(cacheAdapter)
	if wrapCache != nil {
		mcpCache = wrapCache(cacheAdapter)
	}
	billingStub := billing.NewStubClient(logger, tracerProvider)
	devProvisioner := openrouter.NewDevelopment("test-openrouter-key")
	chatClient := openrouter.NewUnifiedClient(logger, guardianPolicy, openrouter.EndpointsFor(partition.US), devProvisioner, nil, nil, nil, nil)
	vectorToolStore := rag.NewToolsetVectorStore(logger, tracerProvider, conn, chatClient)
	chatSessions := chatsessions.NewManager(logger, conn, redisClient, "test-jwt-secret", sessionManager)
	featClient := productfeatures.NewClient(logger, tracerProvider, conn, redisClient)
	logsEnabled := func(_ context.Context, _ string) (bool, error) { return true, nil }
	toolIOLogsEnabled := func(_ context.Context, _ string) (bool, error) { return false, nil }
	sessionCaptureEnabled := func(_ context.Context, _ string) (bool, error) { return true, nil }
	chConn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)

	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient(), authz.EngineOpts{
		AdmitPrincipalCredential:         runtimepolicy.AdmitPrincipalCredential,
		AdmitPrincipalCredentialWithDBTX: runtimepolicy.AdmitPrincipalCredentialWithDBTX,
		AdmitWorkloadSession:             runtimepolicy.AdmitWorkloadSession,
		AdmitWorkloadSessionInTx:         runtimepolicy.AdmitWorkloadSessionInTx,
		DevMode:                          false,
	})

	telemLogger := telemetry.NewLogger(ctx, logger, testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), chConn, logsEnabled, toolIOLogsEnabled, telemetry.NewUserInfoResolver(logger, conn, cacheAdapter), telemetry.NewNoopLogPublisher(testenv.NewLogger(t)))
	features := &feature.InMemory{}
	telemService := telemetry.NewService(
		logger,
		tracerProvider,
		conn,
		chConn,
		chConn,
		sessionManager,
		chatSessions,
		logsEnabled,
		sessionCaptureEnabled,
		posthog,
		authzEngine,
		features,
	)

	var temporalEnv *temporal.Environment
	if withTemporal {
		temporalEnv, _ = infra.NewTemporalEnv(t)
	}

	redisClient, err2 := infra.NewRedisClient(t, 0)
	require.NoError(t, err2)
	chatSessionsManager := chatsessions.NewManager(logger, conn, redisClient, "test-jwt-secret", sessionManager)
	principalCredentials := principalcredential.New(callerAssertions, conn)
	assistantTokens := assistanttokens.New("test-jwt-secret", conn, authzEngine, principalCredentials, cache.NewRedisCacheAdapter(redisClient))
	shadowMCPClient := shadowmcp.NewClient(logger, conn, cacheAdapter, nil)
	auditLogger := audit.NewLogger()
	userSessionSigner := usersessions.NewSigner("test-jwt-secret")
	idTokenKeys, err := remotesessions.NewIDTokenKeyResolver(logger, guardianPolicy, meterProvider, ratelimit.NewRedisStore(redisClient))
	require.NoError(t, err)
	// One prober shared by login and proxy, as in production.
	protectedResources := protectedresource.NewProber(conn, guardianPolicy)
	clientCredentials := &testClientCredentials{}
	remoteChallengeMgr := remotesessions.NewChallengeManager(logger, tracerProvider, meterProvider, conn, enc, guardianPolicy, nil, cacheAdapter, serverURL,
		remotesessions.WithClientCredentialSource(func(m *remotesessions.ChallengeManager) remotesessions.ClientCredentialSource {
			clientCredentials.use(clientcredentials.New(logger, conn, enc, m, cacheAdapter))
			return clientCredentials
		}),
		remotesessions.WithConnectionRecorder(refreshRecorder),
		remotesessions.WithIDTokenVerifier(remotesessions.NewIDTokenVerifier(idTokenKeys)),
		remotesessions.WithProtectedResourceProber(protectedResources),
		remotesessions.WithClientSecrets(clientsecretstest.New(t, conn, enc)),
		remotesessions.WithUpstreamTokens(upstreamtokenstest.New(t, conn, enc)),
	)
	mcpToolExecutionCheckpoint, err := mcptoolexecution.NewCheckpoint(conn, mcptoolexecution.DefaultEvaluationTimeout, meterProvider, logger)
	require.NoError(t, err)
	scanEvaluator := mcpriskscan.NewNoop(tracerProvider, meterProvider, logger)
	remoteProxyManager := remotemcp.NewProxyManager(logger, tracerProvider, meterProvider, conn, guardianPolicy, authzEngine, posthog, telemLogger, billingStub, billingStub, mcpservers.NewToolDispositionCache(logger, conn, cacheAdapter), toolcallobserver.NoopSuccessRecorder{}, toolfilter.NewSessionToolWitnessStore(testenv.NewLogger(t), testenv.NewMemoryCache()), mcpToolExecutionCheckpoint, scanEvaluator, protectedResources)
	efficacySignaler := background.NewThrottledSignaler(
		&background.TemporalSkillEfficacySignaler{TemporalEnv: temporalEnv, Logger: logger},
		background.SkillEfficacySignalCooldown,
		logger.With(attr.SlogComponent("skill-efficacy")),
	)
	t.Cleanup(func() {
		require.NoError(t, efficacySignaler.Shutdown(context.Background()))
	})
	assistantSkillTools := platformtoolsruntime.AssistantSkillTools(logger, conn, platformskills.WithEfficacySignaler(efficacySignaler))
	var platformMCPReadTools []platformtools.ExternalTool
	var platformMCPReadActingContext func(context.Context) (context.Context, error)
	if withPlatformMCPReadTools {
		// Composed the way the server composes it: descriptors admitted to the
		// assistant audience, called directly by the adapter.
		platformMCPAuthorizer := platformmcp.NewLiveOrgAdminAuthorizer(conn, authzEngine)
		platformMCPReadTools = assistant_platform_mcp_adapter.ExternalTools(
			platformmcp.NewRuntimeWithLifecycle(
				logger, nil, nil, platformMCPAuthorizer, "", "test-cursor-key",
				platformmcp.NewPostgresReader(logger, conn).WithAuthorization(authzEngine), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				platformmcp.CatalogDescriptor{},
			).WithAICatalog(aivendorstest.NewStore()).AssistantTools(),
			platformMCPAuthorizer,
		)
		platformMCPReadActingContext = assistant_platform_mcp_adapter.ActingContext(platformMCPAuthorizer)
	}
	slackTransport := &testSlackTransport{}
	slackAppCreds := authclients.NewSlackAppCredentialStore(conn, authzEngine, enc)
	assistantSlackTools := platformtoolsruntime.AssistantSlackTools(&http.Client{Transport: slackTransport}, nil, enc, serverURL, slackAppCreds)
	platformToolsets := platformtools.BuildToolsets(platformtools.ToolsetDependencies{
		AssistantMemoryTools:         nil,
		AssistantSkillTools:          assistantSkillTools,
		AssistantTriggerTools:        nil,
		PlatformMCPReadTools:         platformMCPReadTools,
		PlatformMCPReadActingContext: platformMCPReadActingContext,
		AssistantSlackTools:          assistantSlackTools,
	})
	tunnelRoutes := newSnapshotRouteTable()
	toolCallRecords := &toolCallRecorder{}
	// Named as in production, so the pipeline derives the same source.
	toolCallLogs := otelpub.NewLogger(toolCallRecords, resource.NewSchemaless(semconv.ServiceNameKey.String("gram-server")), dialect.GatewayLogScope)
	aiCatalog := aivendorstest.NewStore()
	entryPoints := ratelimit.NewEntryPoints(redisClient, meterProvider, logger)
	svc, err := mcp.NewService(aiCatalog, logger, tracerProvider, meterProvider, conn, sessionManager, chatSessionsManager, env, posthog, features, serverURL, siteURL, enc, mcpCache, guardianPolicy, funcs, billingStub, billingStub, telemLogger, toolCallLogs, telemService, vectorToolStore, nil, authzEngine, assistantTokens, principalCredentials, shadowMCPClient, auditLogger, assistantSkillTools, featClient.PlatformFeatureCheck, platformToolsets, identityResolver, userSessionSigner, remoteChallengeMgr, scanEvaluator, remoteProxyManager, tunnelRoutes, "", nil, callerAssertions, redisClient, entryPoints.ClientRegistration, entryPoints.Authorize, tunnelPublicConfig, metaRuntime, nil, nil)
	require.NoError(t, err)
	// Identity chaining runs as in production, so gate tests without bindings
	// prove it leaves their behavior unchanged.
	chainer := identitychaining.New(logger, conn, remoteChallengeMgr.UpstreamTokens(), remoteChallengeMgr, remotesessions.NewDelegationService(conn, remoteChallengeMgr), idTokenKeys, cacheAdapter)
	chainer.SetResourceResolver(remoteChallengeMgr.ResolveEMAResource)
	chainer.SetCachedResourceResolver(remoteChallengeMgr.CachedEMAResource)
	svc.SetIdentityChainer(chainer)

	authnCache := fixtureAuthnCache{
		TypedCacheObject: cache.NewTypedObjectCache[mcp.AuthnChallengeState](logger, cacheAdapter, cache.SuffixNone),
		browsers:         &sync.Map{},
		origin:           serverURL.String(),
	}
	remoteLoginCache := cache.NewTypedObjectCache[remotesessions.RemoteLoginState](logger, cacheAdapter, cache.SuffixNone)

	return ctx, &testInstance{
		principalCredentials: principalCredentials,
		assistantTokens:      assistantTokens,
		service:              &migratedService{Service: svc, conn: conn, orgID: fixtureAuth.ActiveOrganizationID, authnCache: authnCache, remoteLoginCache: remoteLoginCache, manual: false},
		conn:                 conn,
		sessionManager:       sessionManager,
		serverURL:            serverURL,
		siteURL:              siteURL,
		logger:               logger,
		tracerProvider:       tracerProvider,
		cacheAdapter:         cacheAdapter,
		chatSessionsManager:  chatSessionsManager,
		authnChallengeCache:  authnCache,
		enc:                  enc,
		authzEngine:          authzEngine,
		audit:                auditLogger,
		tunnelRoutes:         tunnelRoutes,
		features:             features,
		productFeatures:      featClient,
		efficacySignaler:     efficacySignaler,
		clientCredentials:    clientCredentials,
		toolCallRecords:      toolCallRecords,
		remoteProxyManager:   remoteProxyManager,
		aiCatalog:            aiCatalog,
		slackTransport:       slackTransport,
	}
}

func newTestMCPServiceWithScanSpans(t *testing.T, callers ...functions.ToolCaller) (context.Context, *testInstance, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	var caller functions.ToolCaller
	if len(callers) > 0 {
		caller = callers[0]
	}
	ctx, ti := newTestMCPServiceWithPoolConfigAndTemporal(t,
		testenv.NewLogger(t), testenv.NewMeterProvider(t),
		&mockIdentityResolver{hasAccessOK: true},
		mcp.TunnelPublicConfig{
			SessionTTL: 0, LiveSessionCap: 0,
			InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
			RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
			MaxRequestLifetime: 0,
		}, nil, nil, false, mcp.MetaRuntimeConfig{
			MemberCallTimeout: 0, ValidationTimeout: 0, AutoVerifyWait: 0, RecheckInterval: 0,
		}, provider, caller, nil, "")
	return ctx, ti, recorder
}

// createTestAPIKey creates an API key for the test context project
func (ti *testInstance) createTestAPIKey(ctx context.Context, t *testing.T) string {
	t.Helper()
	keysService := keys.NewService(ti.logger, ti.tracerProvider, ti.conn, ti.sessionManager, "local", ti.authzEngine, ti.audit)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	var projectID *string
	if authCtx.ProjectID != nil {
		id := authCtx.ProjectID.String()
		projectID = &id
	}
	key, err := keysService.CreateKey(ctx, &keys_gen.CreateKeyPayload{
		Name:      "test-key-" + uuid.NewString()[:8],
		Scopes:    []string{"consumer"},
		ProjectID: projectID,
	})
	require.NoError(t, err)

	return *key.Key
}

// getSessionToken returns a valid session token for testing.
// The session must already be established via InitAuthContext.
func (ti *testInstance) getSessionToken(ctx context.Context, t *testing.T) string {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok, "auth context must be set before calling getSessionToken")
	require.NotNil(t, authCtx.SessionID, "session ID must be set in auth context")
	return *authCtx.SessionID
}

// addToolWithSecurity creates a deployment, an HTTP tool definition with an apiKey
// security scheme, and a toolset_version linking them. This makes DescribeToolset
// return SecurityVariables so the security check in ServePublic is exercised.
// Returns the env var name used for the apiKey scheme.
func (ti *testInstance) addToolWithSecurity(ctx context.Context, t *testing.T, toolsetID uuid.UUID, projectID uuid.UUID, orgID string) string {
	t.Helper()

	envVarName := "TEST_API_KEY"

	deploymentID, err := deployments_repo.New(ti.conn).InsertDeployment(ctx, deployments_repo.InsertDeploymentParams{
		ProjectID:      projectID,
		OrganizationID: orgID,
		UserID:         "test-user",
		IdempotencyKey: uuid.New().String(),
	})
	require.NoError(t, err)

	err = deployments_repo.New(ti.conn).CreateDeploymentStatus(ctx, deployments_repo.CreateDeploymentStatusParams{
		DeploymentID: deploymentID,
		Status:       "completed",
	})
	require.NoError(t, err)

	toolURN := urn.NewTool(urn.ToolKindHTTP, "test-api", uuid.New().String()[:8])
	err = tools_repo.New(ti.conn).CreateHTTPToolDefinition(ctx, tools_repo.CreateHTTPToolDefinitionParams{
		ProjectID:       projectID,
		DeploymentID:    deploymentID,
		ToolUrn:         toolURN,
		Name:            "test_tool",
		UntruncatedName: pgtype.Text{},
		Summary:         "Test tool",
		Description:     "A test tool with security",
		Tags:            []string{},
		HttpMethod:      "GET",
		Path:            "/test",
		SchemaVersion:   "3.0.0",
		Schema:          []byte(`{}`),
		ServerEnvVar:    "TEST_SERVER_URL",
		Security:        []byte(`[{"test_api_key": []}]`),
		HeaderSettings:  []byte(`{}`),
		QuerySettings:   []byte(`{}`),
		PathSettings:    []byte(`{}`),
		ReadOnlyHint:    pgtype.Bool{},
		DestructiveHint: pgtype.Bool{},
		IdempotentHint:  pgtype.Bool{},
		OpenWorldHint:   pgtype.Bool{},
	})
	require.NoError(t, err)

	_, err = deployments_repo.New(ti.conn).CreateHTTPSecurity(ctx, deployments_repo.CreateHTTPSecurityParams{
		Key:                 "test_api_key",
		DeploymentID:        deploymentID,
		ProjectID:           uuid.NullUUID{UUID: projectID, Valid: true},
		Openapiv3DocumentID: uuid.NullUUID{},
		Type:                pgtype.Text{String: "apiKey", Valid: true},
		Name:                pgtype.Text{String: "X-Api-Key", Valid: true},
		InPlacement:         pgtype.Text{String: "header", Valid: true},
		Scheme:              pgtype.Text{},
		BearerFormat:        pgtype.Text{},
		EnvVariables:        []string{envVarName},
		OauthTypes:          nil,
		OauthFlows:          nil,
	})
	require.NoError(t, err)

	_, err = toolsets_repo.New(ti.conn).CreateToolsetVersion(ctx, toolsets_repo.CreateToolsetVersionParams{
		ToolsetID:     toolsetID,
		Version:       1,
		ToolUrns:      []urn.Tool{toolURN},
		ResourceUrns:  []urn.Resource{},
		PredecessorID: uuid.NullUUID{},
	})
	require.NoError(t, err)

	return envVarName
}

// addToolWithDualSecurity creates a deployment with an HTTP tool that accepts
// EITHER an apiKey OR an oauth2 access token. This exercises the
// anySchemeSatisfied logic where multiple alternative schemes exist.
// Returns the deployment ID so callers can reference it.
func (ti *testInstance) addToolWithDualSecurity(ctx context.Context, t *testing.T, toolsetID uuid.UUID, projectID uuid.UUID, orgID string) uuid.UUID {
	t.Helper()

	deploymentID, err := deployments_repo.New(ti.conn).InsertDeployment(ctx, deployments_repo.InsertDeploymentParams{
		ProjectID:      projectID,
		OrganizationID: orgID,
		UserID:         "test-user",
		IdempotencyKey: uuid.New().String(),
	})
	require.NoError(t, err)

	err = deployments_repo.New(ti.conn).CreateDeploymentStatus(ctx, deployments_repo.CreateDeploymentStatusParams{
		DeploymentID: deploymentID,
		Status:       "completed",
	})
	require.NoError(t, err)

	// Tool security: either "test_api_key" OR "test_oauth" can satisfy.
	toolURN := urn.NewTool(urn.ToolKindHTTP, "dual-sec", uuid.New().String()[:8])
	err = tools_repo.New(ti.conn).CreateHTTPToolDefinition(ctx, tools_repo.CreateHTTPToolDefinitionParams{
		ProjectID:       projectID,
		DeploymentID:    deploymentID,
		ToolUrn:         toolURN,
		Name:            "dual_sec_tool",
		UntruncatedName: pgtype.Text{},
		Summary:         "Dual security tool",
		Description:     "A tool with apiKey and oauth2 security",
		Tags:            []string{},
		HttpMethod:      "GET",
		Path:            "/dual",
		SchemaVersion:   "3.0.0",
		Schema:          []byte(`{}`),
		ServerEnvVar:    "TEST_SERVER_URL",
		Security:        []byte(`[{"test_api_key": []}, {"test_oauth": []}]`),
		HeaderSettings:  []byte(`{}`),
		QuerySettings:   []byte(`{}`),
		PathSettings:    []byte(`{}`),
		ReadOnlyHint:    pgtype.Bool{},
		DestructiveHint: pgtype.Bool{},
		IdempotentHint:  pgtype.Bool{},
		OpenWorldHint:   pgtype.Bool{},
	})
	require.NoError(t, err)

	_, err = deployments_repo.New(ti.conn).CreateHTTPSecurity(ctx, deployments_repo.CreateHTTPSecurityParams{
		Key:                 "test_api_key",
		DeploymentID:        deploymentID,
		ProjectID:           uuid.NullUUID{UUID: projectID, Valid: true},
		Openapiv3DocumentID: uuid.NullUUID{},
		Type:                pgtype.Text{String: "apiKey", Valid: true},
		Name:                pgtype.Text{String: "X-Api-Key", Valid: true},
		InPlacement:         pgtype.Text{String: "header", Valid: true},
		Scheme:              pgtype.Text{},
		BearerFormat:        pgtype.Text{},
		EnvVariables:        []string{"TEST_API_KEY"},
		OauthTypes:          nil,
		OauthFlows:          nil,
	})
	require.NoError(t, err)

	// oauth2: name and in_placement are nullable for this type.
	_, err = deployments_repo.New(ti.conn).CreateHTTPSecurity(ctx, deployments_repo.CreateHTTPSecurityParams{
		Key:                 "test_oauth",
		DeploymentID:        deploymentID,
		ProjectID:           uuid.NullUUID{UUID: projectID, Valid: true},
		Openapiv3DocumentID: uuid.NullUUID{},
		Type:                pgtype.Text{String: "oauth2", Valid: true},
		Name:                pgtype.Text{},
		InPlacement:         pgtype.Text{},
		Scheme:              pgtype.Text{},
		BearerFormat:        pgtype.Text{},
		EnvVariables:        []string{"TEST_OAUTH_ACCESS_TOKEN"},
		OauthTypes:          nil,
		OauthFlows:          nil,
	})
	require.NoError(t, err)

	_, err = toolsets_repo.New(ti.conn).CreateToolsetVersion(ctx, toolsets_repo.CreateToolsetVersionParams{
		ToolsetID:     toolsetID,
		Version:       1,
		ToolUrns:      []urn.Tool{toolURN},
		ResourceUrns:  []urn.Resource{},
		PredecessorID: uuid.NullUUID{},
	})
	require.NoError(t, err)

	return deploymentID
}

// requireTelemetryRowCount polls telemetry_logs until the count for the WHERE
// clause matches; emission is fire-and-forget.
func requireTelemetryRowCount(t *testing.T, where string, want uint64, args ...any) {
	t.Helper()
	chConn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	var count uint64
	require.Eventually(t, func() bool {
		row := chConn.QueryRow(t.Context(), "SELECT count() FROM telemetry_logs WHERE "+where, args...)
		return row.Scan(&count) == nil && count == want
	}, 5*time.Second, 50*time.Millisecond, "telemetry_logs rows for %q: want %d, got %d", where, want, count)
}

func newTestMCPServiceWithCallerAssertions(t *testing.T, issuer *mcpauthz.Issuer) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPServiceWithPoolConfigAndTemporal(t, testenv.NewLogger(t), testenv.NewMeterProvider(t), &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{}, nil, nil, false, mcp.MetaRuntimeConfig{}, testenv.NewTracerProvider(t), nil, issuer, "")
}

// createTestUser stores a user so authentication can resolve its profile, as
// it does for every caller of a private tunneled or meta endpoint.
func createTestUser(t *testing.T, ctx context.Context, ti *testInstance, id string) urn.SessionSubject {
	t.Helper()
	_, err := usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID: id, Email: id + "@example.test", DisplayName: "Test user",
	})
	require.NoError(t, err)
	return urn.NewUserSubject(id)
}

// enableCodeMode grants the test context's organization the Code Mode
// entitlement, which Code Mode requires besides an available runtime.
func enableCodeMode(t *testing.T, ctx context.Context, ti *testInstance) {
	t.Helper()
	setCodeModeEntitlement(t, ctx, ti, true)
}

// setCodeModeEntitlement writes the Code Mode entitlement for the test
// context's organization. Every test shares one mock organization and one
// Redis keyspace, so the cached value is visible to concurrent tests.
func setCodeModeEntitlement(t *testing.T, ctx context.Context, ti *testInstance, enabled bool) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NoError(t, ti.productFeatures.SetFeatureEnabled(ctx, authCtx.ActiveOrganizationID, productfeatures.FeatureCodeMode, enabled))
}
