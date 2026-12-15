package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/workos/workos-go/v6/pkg/usermanagement"

	gen "github.com/speakeasy-api/gram/server/gen/auth"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/pylon"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	userRepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

var (
	infra *testenv.Environment
)

// The organization host configuration of the main test service: the server
// URL, a separate dashboard URL, one extra platform host, and a legacy host.
const testExtraPlatformHost = "ai.example.com"

var (
	testServerURL     = &url.URL{Scheme: "http", Host: "localhost:8080"}
	testSiteURL       = &url.URL{Scheme: "http", Host: "localhost:3000"}
	testLegacyHostURL = &url.URL{Scheme: "https", Host: "app.example.com"}
)

type noopCancelScheduler struct{}

// testOrganizationIssuerHosts are the hosts a new organization's MCP sign-in
// is served on in these tests.
var testOrganizationIssuerHosts = authserver.Hosts{ServerURL: "https://app.example.test", AuthenticationHostBaseURL: "https://id.example.test", PlatformHosts: nil}

func (noopCancelScheduler) ScheduleCancelAssistantsSubscription(ctx context.Context, subscriptionID string) error {
	return nil
}

// recordingGrowthClient records the growth activities a service emits.
type recordingGrowthClient struct {
	mu     sync.Mutex
	events []map[string]any
}

func (c *recordingGrowthClient) CaptureEvent(_ context.Context, _ string, _ string, properties map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, properties)
	return nil
}

func (c *recordingGrowthClient) captured() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]map[string]any(nil), c.events...)
}

type fakeTrialNotifier struct {
	trialStartedErr error
	trialStarted    []string
}

func (f *fakeTrialNotifier) TrialStarted(_ context.Context, organizationID string) error {
	f.trialStarted = append(f.trialStarted, organizationID)
	if f.trialStartedErr != nil {
		return f.trialStartedErr
	}
	return nil
}

func (f *fakeTrialNotifier) AdminAdded(context.Context, string, string) error {
	return nil
}

func (f *fakeTrialNotifier) TrialInactive(context.Context, string) error {
	return nil
}

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true})
	if err != nil {
		log.Fatalf("Failed to launch test infrastructure: %v", err)
		os.Exit(1)
	}

	infra = res

	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("Failed to cleanup test infrastructure: %v", err)
		os.Exit(1)
	}

	os.Exit(code)
}

type testInstance struct {
	service          *auth.Service
	authorizer       *auth.Auth
	conn             *pgxpool.Pool
	sessionManager   *sessions.Manager
	identityResolver *identity.Resolver
	mockAuthServer   *httptest.Server
	authConfigs      auth.AuthConfigurations
	nonceStore       cache.Cache
	trialNotifier    *fakeTrialNotifier
	growthEvents     *recordingGrowthClient

	// workos records WorkOS writes; set only by
	// newTestAuthServiceForOrganizationProvisioning.
	workos *mockWorkOSFetcher

	// redis and cacheSuffix locate this instance's cached sessions.
	redis       *redis.Client
	cacheSuffix cache.Suffix
}

// MockUserInfo represents the user info used by the mock OIDC server
type MockUserInfo struct {
	UserID         string
	Email          string
	ExternalID     string // WorkOS external_id — simulates a backfilled user
	OrganizationID string // WorkOS org ID returned by AuthenticateWithCode
	// WorkOSSessionID, when set, is returned as the access token's sid claim.
	WorkOSSessionID string
	// AuthenticationMethod is returned as WorkOS's authentication_method.
	AuthenticationMethod string
	Admin                bool
	Organizations        []MockOrganizationEntry
	// IDPSessions, when set, backs the WorkOS session list and revoke
	// endpoints.
	IDPSessions *MockIDPSessions
}

// MockIDPSessions is a user's WorkOS sessions. The list endpoint pages two at
// a time so callers must follow pagination.
type MockIDPSessions struct {
	mu      sync.Mutex
	Listed  []string
	revoked []string
	// ListFails makes the list endpoint answer 503.
	ListFails bool
}

func (m *MockIDPSessions) Revoked() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.revoked...)
}

type MockOrganizationEntry struct {
	ID                 string
	Name               string
	Slug               string
	WorkosID           *string
	UserWorkspaceSlugs []string
}

// createMockWorkOSServer creates an httptest.Server that serves the WorkOS
// /user_management/authenticate endpoint. The WorkOS Go SDK sends requests here,
// so this mock allows the sessions.Manager's single code path to work in tests.
func createMockWorkOSServer(userInfo *MockUserInfo) *httptest.Server {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /user_management/authenticate", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Code string `json:"code"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"access_token":    fmt.Sprintf("mock_access_token_%p", userInfo),
			"refresh_token":   "",
			"organization_id": userInfo.OrganizationID,
			"user": map[string]string{
				"id":                  userInfo.UserID,
				"first_name":          userInfo.Email,
				"last_name":           "",
				"email":               userInfo.Email,
				"profile_picture_url": "",
				"external_id":         userInfo.ExternalID,
			},
		}
		if userInfo.WorkOSSessionID != "" {
			claims, _ := json.Marshal(map[string]string{"sid": userInfo.WorkOSSessionID})
			resp["access_token"] = "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
		}
		if userInfo.AuthenticationMethod != "" {
			resp["authentication_method"] = userInfo.AuthenticationMethod
		}
		if request.Code == "impersonation_code" {
			resp["authentication_method"] = "Impersonation"
			resp["impersonator"] = map[string]string{
				"email":  "support@example.com",
				"reason": "Investigating a reported issue",
			}
		}
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("GET /user_management/users/{id}/sessions", func(w http.ResponseWriter, r *http.Request) {
		const pageSize = 2
		var listed []string
		if userInfo.IDPSessions != nil && r.PathValue("id") == userInfo.UserID {
			userInfo.IDPSessions.mu.Lock()
			fails := userInfo.IDPSessions.ListFails
			listed = append(listed, userInfo.IDPSessions.Listed...)
			userInfo.IDPSessions.mu.Unlock()
			if fails {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		start := 0
		if after := r.URL.Query().Get("after"); after != "" {
			start = slices.Index(listed, after) + 1
		}
		end := min(start+pageSize, len(listed))
		data := make([]map[string]string, 0, pageSize)
		for _, id := range listed[start:end] {
			data = append(data, map[string]string{"object": "session", "id": id, "user_id": userInfo.UserID})
		}
		next := ""
		if end < len(listed) {
			next = listed[end-1]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "list_metadata": map[string]string{"before": "", "after": next}})
	})

	mux.HandleFunc("POST /user_management/sessions/revoke", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			SessionID string `json:"session_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if userInfo.IDPSessions != nil {
			userInfo.IDPSessions.mu.Lock()
			userInfo.IDPSessions.revoked = append(userInfo.IDPSessions.revoked, request.SessionID)
			userInfo.IDPSessions.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})

	return httptest.NewServer(mux)
}

func newTestAuthService(t *testing.T, userInfo *MockUserInfo) (context.Context, *testInstance) {
	t.Helper()

	return newTestAuthServiceWithWorkOSClient(t, userInfo, nil)
}

func newTestAuthServiceWithWorkOSClient(t *testing.T, userInfo *MockUserInfo, workosClient identity.WorkOSClient, configure ...func(*auth.AuthConfigurations)) (context.Context, *testInstance) {
	t.Helper()

	ctx := authztest.WithAdminGrants(t.Context())
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)

	conn, err := infra.CloneTestDatabase(t, "authtest")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	mockServer := createMockWorkOSServer(userInfo)
	t.Cleanup(mockServer.Close)

	umClient := usermanagement.NewClient("test-api-key")
	umClient.Endpoint = mockServer.URL
	umClient.HTTPClient = mockServer.Client()
	idpClient := identity.NewWorkOSAdapter(umClient)

	pylon, err := pylon.NewPylon(logger, "")
	require.NoError(t, err)

	posthog := posthog.New(ctx, logger, "test-posthog-key", "test-posthog-host", "")

	billingClient := billing.NewStubClient(logger, tracerProvider)

	authzProvisioner := authz.NewProvisioner(conn)
	cacheSuffix := testenv.NewCacheSuffix(t, cache.Suffix("auth"))
	resolver := identity.NewResolver(logger, tracerProvider, cache.NewRedisCacheAdapter(redisClient), mockServer.URL, "test-client-id", idpClient, workosClient, orgRepo.New(conn), userRepo.New(conn), pylon, posthog, nil, cacheSuffix)
	sessionManager := sessions.NewManager(logger, testenv.NewTracerProvider(t), conn, redisClient, cacheSuffix, idpClient, billingClient, resolver)

	authConfigs := auth.AuthConfigurations{
		IDPBaseURL:        mockServer.URL,
		GramServerURL:     "http://localhost:8080",
		SignInRedirectURL: "http://localhost:3000/dashboard",
		Environment:       "test",
		OrgHosts: orghost.New(orghost.Config{
			ServerURL:                  testServerURL,
			SiteURL:                    testSiteURL,
			PlatformHosts:              map[string]string{testExtraPlatformHost: "https://" + testExtraPlatformHost},
			LegacyDefaultHost:          testLegacyHostURL,
			NewOrganizationDefaultHost: nil,
		}),
	}

	nonceStore := cache.NewRedisCacheAdapter(redisClient)
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient(), authz.EngineOpts{AdmitPrincipalCredential: runtimepolicy.AdmitPrincipalCredential})
	trialNotifier := &fakeTrialNotifier{}
	for _, apply := range configure {
		apply(&authConfigs)
	}
	growthEvents := &recordingGrowthClient{}
	growthEmitter := growthsignals.NewEmitter(logger, growthEvents, growthsignals.NewDatabaseEnricher(conn), nil)
	svc := auth.NewService(logger, tracerProvider, conn, sessionManager, resolver, authConfigs, authzEngine, billingClient, noopCancelScheduler{}, posthog, growthEmitter, nonceStore, authzProvisioner, productfeatures.SeedOrganizationDefaultsTx, productfeatures.SeedNewOrganizationDefaultsTx, usersessions.NewOrganizationIssuerProvisioner(audit.NewLogger(), testOrganizationIssuerHosts), productfeatures.SeedEnterpriseTrialBundleTx, audit.NewLogger(), trialNotifier)
	result := newTestAuthServiceResult(t, svc, conn, sessionManager, resolver, mockServer, authConfigs, nonceStore)
	result.authorizer = auth.New(logger, conn, sessionManager, authzEngine)
	result.trialNotifier = trialNotifier
	result.growthEvents = growthEvents
	result.redis = redisClient
	result.cacheSuffix = cacheSuffix

	return ctx, result
}

func newTestAuthServiceForOrganizationProvisioning(t *testing.T, userInfo *MockUserInfo, configure ...func(*auth.AuthConfigurations)) (context.Context, *testInstance) {
	t.Helper()

	fetcher := &mockWorkOSFetcher{
		members: map[string][]workos.Member{},
		orgs:    map[string]*workos.Organization{},
	}
	ctx, result := newTestAuthServiceWithWorkOSClient(t, userInfo, fetcher, configure...)
	result.workos = fetcher
	require.NoError(t, result.createTestUser(ctx, userInfo))
	require.NoError(t, userRepo.New(result.conn).OverwriteUserWorkosID(ctx, userRepo.OverwriteUserWorkosIDParams{
		ID:       userInfo.UserID,
		WorkosID: conv.ToPGText(userInfo.UserID),
	}))

	return ctx, result
}

func newTestAuthServiceWithAuthz(t *testing.T, userInfo *MockUserInfo) (context.Context, *testInstance) {
	t.Helper()

	ctx := authztest.WithAdminGrants(t.Context())
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)

	conn, err := infra.CloneTestDatabase(t, "authtest")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	mockServer := createMockWorkOSServer(userInfo)
	t.Cleanup(mockServer.Close)

	umClient := usermanagement.NewClient("test-api-key")
	umClient.Endpoint = mockServer.URL
	umClient.HTTPClient = mockServer.Client()
	idpClient := identity.NewWorkOSAdapter(umClient)

	pylon, err := pylon.NewPylon(logger, "")
	require.NoError(t, err)

	posthog := posthog.New(ctx, logger, "test-posthog-key", "test-posthog-host", "")

	billingClient := billing.NewStubClient(logger, tracerProvider)

	authzProvisioner := authz.NewProvisioner(conn)
	cacheSuffix := testenv.NewCacheSuffix(t, cache.Suffix("auth"))
	resolver := identity.NewResolver(logger, tracerProvider, cache.NewRedisCacheAdapter(redisClient), mockServer.URL, "test-client-id", idpClient, nil, orgRepo.New(conn), userRepo.New(conn), pylon, posthog, nil, cacheSuffix)
	sessionManager := sessions.NewManager(logger, testenv.NewTracerProvider(t), conn, redisClient, cacheSuffix, idpClient, billingClient, resolver)

	authConfigs := auth.AuthConfigurations{
		IDPBaseURL:        mockServer.URL,
		GramServerURL:     "http://localhost:8080",
		SignInRedirectURL: "http://localhost:3000/dashboard",
		Environment:       "test",
	}

	nonceStore := cache.NewRedisCacheAdapter(redisClient)
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient(), authz.EngineOpts{AdmitPrincipalCredential: runtimepolicy.AdmitPrincipalCredential})
	trialNotifier := &fakeTrialNotifier{}
	svc := auth.NewService(logger, tracerProvider, conn, sessionManager, resolver, authConfigs, authzEngine, billingClient, noopCancelScheduler{}, posthog, nil, nonceStore, authzProvisioner, productfeatures.SeedOrganizationDefaultsTx, productfeatures.SeedNewOrganizationDefaultsTx, usersessions.NewOrganizationIssuerProvisioner(audit.NewLogger(), testOrganizationIssuerHosts), productfeatures.SeedEnterpriseTrialBundleTx, audit.NewLogger(), trialNotifier)
	result := newTestAuthServiceResult(t, svc, conn, sessionManager, resolver, mockServer, authConfigs, nonceStore)
	result.authorizer = auth.New(logger, conn, sessionManager, authzEngine)
	result.trialNotifier = trialNotifier

	return ctx, result
}

func newTestAuthServiceResult(_ *testing.T, svc *auth.Service, conn *pgxpool.Pool, sessionManager *sessions.Manager, resolver *identity.Resolver, mockServer *httptest.Server, authConfigs auth.AuthConfigurations, nonceStore cache.Cache) *testInstance {
	return &testInstance{
		service:          svc,
		authorizer:       nil,
		conn:             conn,
		sessionManager:   sessionManager,
		identityResolver: resolver,
		mockAuthServer:   mockServer,
		authConfigs:      authConfigs,
		nonceStore:       nonceStore,
		trialNotifier:    nil,
		growthEvents:     nil,
		workos:           nil,
		redis:            nil,
		cacheSuffix:      "",
	}
}

// testNonceBinding is the fixed binding value used in tests to simulate the
// cookie set during Login. Tests must inject this into the context via
// auth.TestNonceBindingContext so that validateAuthNonce can verify it.
const testNonceBinding = "test-nonce-binding"

// seedNonce stores a nonce in Redis so hand-crafted state params pass validation in tests.
// The stored value is the nonce binding (simulating the cookie set during Login).
func (ti *testInstance) seedNonce(ctx context.Context, t *testing.T, nonce string) {
	t.Helper()
	require.NoError(t, ti.nonceStore.Set(ctx, "auth:login_nonce:"+nonce, testNonceBinding, 10*time.Minute))
}

// stateWithNonce builds a base64-encoded state param with the given redirect and a seeded nonce.
// The returned context includes the nonce binding so validateAuthNonce passes.
func (ti *testInstance) stateWithNonce(ctx context.Context, t *testing.T, redirectURL string) (context.Context, string) {
	t.Helper()
	nonce := "test-nonce-" + uuid.NewString()
	ti.seedNonce(ctx, t, nonce)
	state := map[string]string{
		"final_destination_url": redirectURL,
		"nonce":                 nonce,
	}
	stateJSON, err := json.Marshal(state)
	require.NoError(t, err)
	return auth.TestNonceBindingContext(ctx, testNonceBinding), base64.RawURLEncoding.EncodeToString(stateJSON)
}

// stateWithSignupIntent behaves like stateWithNonce and additionally seeds a
// signup intent under the same nonce, simulating a login that came from the
// sign-up page with a company name.
//
// The map key is "OrgName" — the Go field name, not the "org_name" JSON tag.
// The nonce store round-trips values through msgpack (go-redis/cache v9),
// which keys struct fields by their literal Go name unless a `msgpack` tag
// says otherwise; it does not consult `json` tags. Since signupIntent (in
// impl.go) carries no `msgpack` tag, that's the key production's own
// Login->Callback round trip actually uses under the hood.
func (ti *testInstance) stateWithSignupIntent(ctx context.Context, t *testing.T, redirectURL, orgName string) (context.Context, string) {
	t.Helper()

	ctx, stateParam := ti.stateWithNonce(ctx, t, redirectURL)
	nonce := extractNonceFromState(t, stateParam)
	require.NoError(t, ti.nonceStore.Set(ctx, "auth:signup_intent:"+nonce, map[string]string{
		"OrgName": orgName,
	}, 10*time.Minute))
	return ctx, stateParam
}

// callbackWithNonce creates a CallbackPayload with a valid nonce and calls Callback.
// Shorthand for the common pattern in e2e tests.
func (ti *testInstance) callbackWithNonce(ctx context.Context, t *testing.T) (*gen.CallbackResult, error) {
	t.Helper()
	ctx, stateParam := ti.stateWithNonce(ctx, t, "")
	res, err := ti.service.Callback(ctx, &gen.CallbackPayload{
		Code:  new("mock_code"),
		State: &stateParam,
	})
	if err != nil {
		return nil, fmt.Errorf("callback with nonce: %w", err)
	}
	return res, nil
}

// Helper function to create a default mock user info
func defaultMockUserInfo() *MockUserInfo {
	return &MockUserInfo{
		UserID: "test-user-123",
		Email:  "test@example.com",
		Admin:  false,
		Organizations: []MockOrganizationEntry{
			{
				ID:                 "org-123",
				Name:               "Test Organization",
				Slug:               "test-org",
				UserWorkspaceSlugs: []string{"workspace1", "workspace2"},
			},
		},
	}
}

// Helper function to create a speakeasy user mock info
func speakeasyMockUserInfo() *MockUserInfo {
	return &MockUserInfo{
		UserID: "speakeasy-user-123",
		Email:  "test@speakeasy.com",
		Admin:  false,
		Organizations: []MockOrganizationEntry{
			{
				ID:                 "speakeasy-team-123",
				Name:               "Speakeasy Team",
				Slug:               "speakeasy-team",
				UserWorkspaceSlugs: []string{"speakeasy-workspace"},
			},
			{
				ID:                 "other-org-123",
				Name:               "Other Organization",
				Slug:               "other-org",
				UserWorkspaceSlugs: []string{"other-workspace"},
			},
		},
	}
}

// Helper function to create an admin user mock info
func adminMockUserInfo() *MockUserInfo {
	return &MockUserInfo{
		UserID: "admin-user-123",
		Email:  "admin@speakeasyapi.dev",
		Admin:  true,
		Organizations: []MockOrganizationEntry{
			{
				ID:                 "admin-org-123",
				Name:               "Admin Organization",
				Slug:               "admin-org",
				UserWorkspaceSlugs: []string{"admin-workspace"},
			},
		},
	}
}

// createTestUser creates a user record in the database for testing
func (ti *testInstance) createTestUser(ctx context.Context, userInfo *MockUserInfo) error {
	usersQueries := userRepo.New(ti.conn)
	_, err := usersQueries.UpsertUser(ctx, userRepo.UpsertUserParams{
		ID:          userInfo.UserID,
		Email:       userInfo.Email,
		DisplayName: userInfo.Email,
		PhotoUrl:    conv.PtrToPGText(nil),
		Admin:       userInfo.Admin,
	})
	if err != nil {
		return fmt.Errorf("failed to upsert user: %w", err)
	}
	return nil
}

// createTestOrganization creates an organization record and org-user membership in the database for testing.
func (ti *testInstance) createTestOrganization(ctx context.Context, org MockOrganizationEntry, userID string) error {
	orgQueries := orgRepo.New(ti.conn)
	_, err := orgQueries.UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:       org.ID,
		Name:     org.Name,
		Slug:     org.Slug,
		WorkosID: conv.PtrToPGText(org.WorkosID),
	})
	if err != nil {
		return fmt.Errorf("failed to upsert organization metadata: %w", err)
	}
	if userID != "" {
		_, err = orgQueries.UpsertOrganizationUserRelationship(ctx, orgRepo.UpsertOrganizationUserRelationshipParams{
			OrganizationID: org.ID,
			UserID:         conv.ToPGText(userID),
		})
		if err != nil {
			return fmt.Errorf("failed to upsert organization user relationship: %w", err)
		}
	}
	return nil
}

// createTestProject creates a project record in the database for testing and returns its ID.
func (ti *testInstance) createTestProject(ctx context.Context, orgID, name, slug string) (projectsRepo.Project, error) {
	q := projectsRepo.New(ti.conn)
	project, err := q.CreateProject(ctx, projectsRepo.CreateProjectParams{
		OrganizationID: orgID,
		Name:           name,
		Slug:           slug,
	})
	if err != nil {
		return project, fmt.Errorf("failed to create project: %w", err)
	}
	return project, nil
}
