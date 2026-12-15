package auth_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/auth"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgcap"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	userRepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// newOrganizationCreationLimiter builds the production organization creation
// limiter on a test Redis and attaches it to svc.
func newOrganizationCreationLimiter(t *testing.T, svc *auth.Service) *ratelimit.Limiter {
	t.Helper()
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	limiter := ratelimit.NewEntryPoints(redisClient, testenv.NewMeterProvider(t), testenv.NewLogger(t)).OrganizationCreation
	require.NotNil(t, limiter)
	svc.SetOrganizationCreationLimiter(limiter)
	return limiter
}

// fromRandomCaller returns ctx carrying a random documentation-range /64 as
// the resolved caller address, so parallel tests never share a bucket.
func fromRandomCaller(ctx context.Context) context.Context {
	addr := [16]byte{0x20, 0x01, 0x0d, 0xb8}
	_, _ = rand.Read(addr[4:8])
	return requestip.WithContext(ctx, requestip.Result{Addr: netip.AddrFrom16(addr), Source: requestip.SourceHeader})
}

// requireNothingStarted asserts a refused request created nothing: no WorkOS
// organization or membership, no new organization for userID, and no new
// session.
func requireNothingStarted(t *testing.T, ctx context.Context, instance *testInstance, userID string, before provisioningState) {
	t.Helper()
	after := currentProvisioningState(t, ctx, instance, userID)
	require.Equal(t, before, after, "a refused request must not start provisioning or store a session")
}

// provisioningState counts what provisioning and sign-in write.
type provisioningState struct {
	workosOrganizations int
	workosMemberships   int
	organizations       int
	sessions            int
}

func currentProvisioningState(t *testing.T, ctx context.Context, instance *testInstance, userID string) provisioningState {
	t.Helper()
	instance.workos.mu.Lock()
	workosOrganizations, workosMemberships := len(instance.workos.createdOrgs), len(instance.workos.createdMemberships)
	instance.workos.mu.Unlock()

	// Provisioning writes the organization and its first member in one
	// transaction, so a persisted organization always lists for userID.
	organizations, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userID))
	require.NoError(t, err)

	sessionKeys, err := instance.redis.Keys(ctx, sessions.SessionCacheKey("*")+":"+string(instance.cacheSuffix)).Result()
	require.NoError(t, err)

	return provisioningState{
		workosOrganizations: workosOrganizations,
		workosMemberships:   workosMemberships,
		organizations:       len(organizations),
		sessions:            len(sessionKeys),
	}
}

// spendOrganizationCreationBurst takes every token the caller in ctx has.
func spendOrganizationCreationBurst(t *testing.T, ctx context.Context, limiter *ratelimit.Limiter) {
	t.Helper()
	for range ratelimit.OrganizationCreationRate.Burst {
		res, err := limiter.Check(ctx)
		require.NoError(t, err)
		require.True(t, res.Charged)
	}
}

func TestRegisterHTTP_OrganizationCreationLimitedPerCallerAddress(t *testing.T) {
	t.Parallel()

	userInfo := defaultMockUserInfo()
	userInfo.Organizations = []MockOrganizationEntry{}
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
	limiter := newOrganizationCreationLimiter(t, instance.service)

	session := sessions.Session{
		SessionID:            t.Name(),
		UserID:               userInfo.UserID,
		ActiveOrganizationID: "",
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	}
	require.NoError(t, instance.sessionManager.StoreSession(ctx, session))

	mux := goahttp.NewMuxer()
	auth.Attach(mux, instance.service)
	register := func(callerCtx context.Context) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]string{"org_name": "Limited Org"})
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(callerCtx, http.MethodPost, "/rpc/auth.register", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Gram-Session", session.SessionID)
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, req)
		return recorder
	}

	limitedCaller := fromRandomCaller(t.Context())
	spendOrganizationCreationBurst(t, limitedCaller, limiter)

	before := currentProvisioningState(t, ctx, instance, userInfo.UserID)
	refused := register(limitedCaller)
	require.Equal(t, http.StatusTooManyRequests, refused.Code, refused.Body.String())
	retryAfter, err := strconv.Atoi(refused.Result().Header.Get("Retry-After"))
	require.NoError(t, err)
	require.Positive(t, retryAfter)
	refill := ratelimit.OrganizationCreationRate.Interval / time.Duration(ratelimit.OrganizationCreationRate.Tokens)
	require.LessOrEqual(t, retryAfter, int(refill.Seconds()))
	require.Contains(t, refused.Body.String(), ratelimit.OrganizationCreationRefusal)
	requireNothingStarted(t, ctx, instance, userInfo.UserID, before)
	stored, err := instance.sessionManager.GetSession(ctx, session.SessionID)
	require.NoError(t, err)
	require.Empty(t, stored.ActiveOrganizationID, "a refused request creates no organization")

	// Another address has its own bucket, and creates through WorkOS.
	created := register(fromRandomCaller(t.Context()))
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	require.Empty(t, created.Result().Header.Get("Retry-After"))
	after := currentProvisioningState(t, ctx, instance, userInfo.UserID)
	require.Equal(t, before.workosOrganizations+1, after.workosOrganizations)
	require.Equal(t, before.organizations+1, after.organizations)
}

// TestOrganizationCreationLimit_SharedAcrossPaths creates through the Platform
// MCP path, then shows Register from the same address spends the same bucket.
// Refusals for another reason take no token.
func TestOrganizationCreationLimit_SharedAcrossPaths(t *testing.T) {
	t.Parallel()

	mcpUser := platformMCPWorkspaceUser()
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, mcpUser)
	limiter := newOrganizationCreationLimiter(t, instance.service)
	callerCtx := fromRandomCaller(ctx)

	_, _, err := instance.service.ProvisionPlatformMCPWorkspace(callerCtx, mcpUser.UserID, "First Workspace", "Claude Code")
	require.NoError(t, err)

	// The user now holds an organization; that refusal takes no token.
	for range ratelimit.OrganizationCreationRate.Burst {
		_, _, err = instance.service.ProvisionPlatformMCPWorkspace(callerCtx, mcpUser.UserID, "Another Workspace", "Claude Code")
		require.ErrorIs(t, err, orgcap.ErrUserHasOrganization)
	}

	// One token went to the workspace; spend the rest of the burst.
	for range ratelimit.OrganizationCreationRate.Burst - 1 {
		_, err = limiter.Check(callerCtx)
		require.NoError(t, err)
	}

	registerUser := platformMCPWorkspaceUser()
	registerUser.Email = registerUser.UserID + "@example.com"
	require.NoError(t, instance.createTestUser(ctx, registerUser))
	require.NoError(t, userRepo.New(instance.conn).OverwriteUserWorkosID(ctx, userRepo.OverwriteUserWorkosIDParams{
		ID:       registerUser.UserID,
		WorkosID: conv.ToPGText(registerUser.UserID),
	}))
	session := sessions.Session{
		SessionID:            t.Name(),
		UserID:               registerUser.UserID,
		ActiveOrganizationID: "",
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	}
	require.NoError(t, instance.sessionManager.StoreSession(ctx, session))
	registerCtx := contextvalues.SetAuthContext(callerCtx, &contextvalues.AuthContext{
		SessionID:            &session.SessionID,
		UserID:               registerUser.UserID,
		ActiveOrganizationID: "",
		AccountType:          "test",
		Email:                &registerUser.Email,
	})

	before := currentProvisioningState(t, ctx, instance, registerUser.UserID)
	err = instance.service.Register(registerCtx, &gen.RegisterPayload{OrgName: "Register Org"})
	requireNothingStarted(t, ctx, instance, registerUser.UserID, before)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeRateLimitExceeded, shareable.Code)
	require.Equal(t, ratelimit.OrganizationCreationRefusal, shareable.Error())
}

func TestProvisionPlatformMCPWorkspace_OrganizationCreationLimited(t *testing.T) {
	t.Parallel()

	userInfo := platformMCPWorkspaceUser()
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
	limiter := newOrganizationCreationLimiter(t, instance.service)
	callerCtx := fromRandomCaller(ctx)
	spendOrganizationCreationBurst(t, callerCtx, limiter)

	before := currentProvisioningState(t, ctx, instance, userInfo.UserID)
	_, _, err := instance.service.ProvisionPlatformMCPWorkspace(callerCtx, userInfo.UserID, "Limited Workspace", "Claude Code")
	requireNothingStarted(t, ctx, instance, userInfo.UserID, before)
	limited, ok := errors.AsType[*ratelimit.LimitedError](err)
	require.True(t, ok, "got %v", err)
	require.Positive(t, limited.RetryAfter)
}

// TestCallback_SignupOrganizationCreationLimited pins where a refused sign-up
// lands: the same places a self_serve_disabled refusal sends each flow.
func TestCallback_SignupOrganizationCreationLimited(t *testing.T) {
	t.Parallel()

	t.Run("company-name signup returns to the sign-up page with its partner code", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		userInfo.Organizations = []MockOrganizationEntry{}
		// The partner code resolves; the refusal comes after it, before WorkOS.
		resolver := newSignupPromotionCodeResolver(t)
		resolver.On("ResolveGatewayPromotionCode", mock.Anything, "fixture").Return("promo_fixture", nil).Once()
		ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo, partnerSignupConfiguration(t, resolver))
		seedPartnerOffer(t, ctx, instance)
		limiter := newOrganizationCreationLimiter(t, instance.service)

		ctx, stateParam := partnerSignupLogin(t, ctx, instance, "Fixture Company", " FiXtUrE ", "")
		ctx = fromRandomCaller(ctx)
		spendOrganizationCreationBurst(t, ctx, limiter)

		before := currentProvisioningState(t, ctx, instance, userInfo.UserID)
		result, err := instance.service.Callback(ctx, &gen.CallbackPayload{Code: new("mock_code"), State: &stateParam})
		require.NoError(t, err)
		requireNothingStarted(t, ctx, instance, userInfo.UserID, before)
		require.Empty(t, result.SessionToken)
		require.Empty(t, result.SessionCookie)

		location, err := url.Parse(result.Location)
		require.NoError(t, err)
		require.Equal(t, "http://localhost:3000/dashboard/sign-up", location.Scheme+"://"+location.Host+location.Path)
		require.Equal(t, url.Values{
			"signin_error": {"organization_creation_limited"},
			"partner_code": {"fixture"},
			"org_name":     {"Fixture Company"},
		}, location.Query())
	})

	t.Run("assistants signup returns to sign-in with its destination", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		userInfo.Organizations = []MockOrganizationEntry{}
		ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
		limiter := newOrganizationCreationLimiter(t, instance.service)

		ctx, stateParam := instance.stateWithNonce(ctx, t, "/?disposition=assistants")
		ctx = fromRandomCaller(ctx)
		spendOrganizationCreationBurst(t, ctx, limiter)

		before := currentProvisioningState(t, ctx, instance, userInfo.UserID)
		result, err := instance.service.Callback(ctx, &gen.CallbackPayload{Code: new("mock_code"), State: &stateParam})
		require.NoError(t, err)
		requireNothingStarted(t, ctx, instance, userInfo.UserID, before)
		require.Empty(t, result.SessionToken)
		require.Empty(t, result.SessionCookie)
		location, err := url.Parse(result.Location)
		require.NoError(t, err)
		require.Equal(t, "http://localhost:3000/dashboard", location.Scheme+"://"+location.Host+location.Path)
		require.Equal(t, url.Values{
			"signin_error": {"organization_creation_limited"},
			"redirect":     {"/?disposition=assistants"},
		}, location.Query())
	})
}

// registerContext stores an organizationless session for a new user who can be
// provisioned, and returns callerCtx authenticated as that session.
func registerContext(t *testing.T, ctx, callerCtx context.Context, instance *testInstance) context.Context {
	t.Helper()
	user := platformMCPWorkspaceUser()
	user.Email = user.UserID + "@example.com"
	require.NoError(t, instance.createTestUser(ctx, user))
	require.NoError(t, userRepo.New(instance.conn).OverwriteUserWorkosID(ctx, userRepo.OverwriteUserWorkosIDParams{
		ID:       user.UserID,
		WorkosID: conv.ToPGText(user.UserID),
	}))
	session := sessions.Session{
		SessionID:            "register-" + user.UserID,
		UserID:               user.UserID,
		ActiveOrganizationID: "",
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	}
	require.NoError(t, instance.sessionManager.StoreSession(ctx, session))
	return contextvalues.SetAuthContext(callerCtx, &contextvalues.AuthContext{
		SessionID:            &session.SessionID,
		UserID:               user.UserID,
		ActiveOrganizationID: "",
		AccountType:          "test",
		Email:                &user.Email,
	})
}

func TestOrganizationCreationLimit_FailedPartnerLookupsTakeNoToken(t *testing.T) {
	t.Parallel()

	resolver := newSignupPromotionCodeResolver(t)
	resolver.On("ResolveGatewayPromotionCode", mock.Anything, "expired").Return("", errors.New("promotion code expired")).Times(ratelimit.OrganizationCreationRate.Burst + 1)
	userInfo := platformMCPWorkspaceUser()
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo, partnerSignupConfiguration(t, resolver))
	limiter := newOrganizationCreationLimiter(t, instance.service)
	callerCtx := fromRandomCaller(ctx)
	registerCtx := registerContext(t, ctx, callerCtx, instance)

	for range ratelimit.OrganizationCreationRate.Burst + 1 {
		err := instance.service.Register(registerCtx, &gen.RegisterPayload{OrgName: "Partner Org", PartnerCode: new("expired")})
		require.Error(t, err)
		require.NotErrorAs(t, err, new(*ratelimit.LimitedError))
	}

	// The bucket is untouched: the whole burst is still there.
	spendOrganizationCreationBurst(t, callerCtx, limiter)
	_, err := limiter.Check(callerCtx)
	require.ErrorAs(t, err, new(*ratelimit.LimitedError))
}

func TestRegisterHTTP_OrganizationCreationRefusalKeepsTheLimiterErrorID(t *testing.T) {
	t.Parallel()

	userInfo := platformMCPWorkspaceUser()
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	var logs bytes.Buffer
	limiter := ratelimit.NewEntryPoints(redisClient, testenv.NewMeterProvider(t), slog.New(slog.NewJSONHandler(&logs, nil))).OrganizationCreation
	instance.service.SetOrganizationCreationLimiter(limiter)

	callerCtx := fromRandomCaller(t.Context())
	spendOrganizationCreationBurst(t, callerCtx, limiter)
	registerCtx := registerContext(t, ctx, callerCtx, instance)
	authCtx, ok := contextvalues.GetAuthContext(registerCtx)
	require.True(t, ok)

	mux := goahttp.NewMuxer()
	auth.Attach(mux, instance.service)
	body, err := json.Marshal(map[string]string{"org_name": "Limited Org"})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(callerCtx, http.MethodPost, "/rpc/auth.register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Gram-Session", *authCtx.SessionID)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusTooManyRequests, recorder.Code, recorder.Body.String())

	var response struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, ratelimit.OrganizationCreationRefusal, response.Message)
	require.NotEmpty(t, response.ID)

	var refusalIDs []string
	for line := range bytes.Lines(logs.Bytes()) {
		var entry map[string]any
		require.NoError(t, json.Unmarshal(line, &entry))
		if id, ok := entry["error.id"].(string); ok {
			refusalIDs = append(refusalIDs, id)
		}
	}
	require.Equal(t, []string{response.ID}, refusalIDs)
}
