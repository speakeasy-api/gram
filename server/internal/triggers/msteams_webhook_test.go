package triggers_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/triggers"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/triggers"
)

const msteamsTestIssuer = "https://api.botframework.com"

var msteamsWebhookTestKey = sync.OnceValues(func() (*rsa.PrivateKey, error) {
	return rsa.GenerateKey(rand.Reader, 2048)
})

type msteamsWebhookTemporalClient struct {
	client.Client

	mu      sync.Mutex
	started map[string]struct{}
	calls   int
}

func (c *msteamsWebhookTemporalClient) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, _ any, _ ...any) (client.WorkflowRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.started[opts.ID]; exists {
		return nil, &serviceerror.WorkflowExecutionAlreadyStarted{Message: "already started"}
	}
	c.started[opts.ID] = struct{}{}
	c.calls++
	return nil, nil
}

func (c *msteamsWebhookTemporalClient) dispatches() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type msteamsHTTPTestRig struct {
	ti             *testInstance
	mux            goahttp.Muxer
	triggerID      string
	temporalClient *msteamsWebhookTemporalClient
	signingKey     *rsa.PrivateKey
	logBuf         *bytes.Buffer
}

func newMSTeamsHTTPTestRig(t *testing.T, convRate, instRate ratelimit.Rate) *msteamsHTTPTestRig {
	t.Helper()

	ctx, ti := newTestService(t)
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	tracerProvider := testenv.NewTracerProvider(t)
	meterProvider := testenv.NewMeterProvider(t)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	key, err := msteamsWebhookTestKey()
	require.NoError(t, err)

	jwks, err := json.Marshal(jose.JSONWebKeySet{
		Keys: []jose.JSONWebKey{{
			Key:       key.Public(),
			KeyID:     "teams-test-key",
			Algorithm: "RS256",
			Use:       "sig",
		}},
	})
	require.NoError(t, err)

	oidcMux := http.NewServeMux()
	oidcServer := httptest.NewServer(oidcMux)
	t.Cleanup(oidcServer.Close)
	oidcMux.HandleFunc("/metadata", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"jwks_uri": oidcServer.URL + "/keys"})
	})
	oidcMux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(jwks)
	})

	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, ti.conn, redisClient, cache.Suffix("gram-local"), billingClient)
	serverURL, err := url.Parse("https://gram.test.local")
	require.NoError(t, err)
	auditLogger := audit.NewLogger()
	authzEngine := authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	temporalClient := &msteamsWebhookTemporalClient{started: map[string]struct{}{}}
	temporalEnv := tenv.NewEnvironment(temporalClient, "test", "test")

	app := bgtriggers.NewApp(
		logger,
		ti.conn,
		temporalEnv,
		stubEnvLoader{values: map[string]string{"MSTEAMS_APP_ID": "bot-app-1"}},
		bgtriggers.NewTriggerDeliveryLogger(func(_ context.Context, _ bgtriggers.TriggerDeliveryLog) {}),
		auditLogger,
		serverURL,
		nil,
		nil,
		nil,
		cache.NewRedisCacheAdapter(redisClient),
		assistantidentity.New("https://platform.example.invalid", auditLogger),
	)
	unsafePolicy, err := guardian.NewUnsafePolicy(tracerProvider, nil)
	require.NoError(t, err)
	app.SetMSTeamsOpenIDConfig(oidcServer.URL+"/metadata", msteamsTestIssuer, unsafePolicy.Client())

	store := ratelimit.NewRedisStore(redisClient)
	keyScope := uuid.NewString()
	app.SetMSTeamsRateLimiters(
		ratelimit.New(store, "msteams-conv-"+keyScope, convRate, ratelimit.WithMetrics(meterProvider)),
		ratelimit.New(store, "msteams-inst-"+keyScope, instRate, ratelimit.WithMetrics(meterProvider)),
	)

	svc := triggers.NewService(logger, tracerProvider, ti.conn, sessionManager, authzEngine, app, auditLogger)
	ti.service = svc
	ti.app = app

	mux := goahttp.NewMuxer()
	triggers.Attach(mux, svc)

	envID := ti.environmentID.String()
	created, err := svc.CreateTriggerInstance(ctx, &gen.CreateTriggerInstancePayload{
		DefinitionSlug: bgtriggers.DefinitionSlugMSTeams,
		Name:           "msteams-http-test",
		EnvironmentID:  &envID,
		TargetKind:     bgtriggers.TargetKindNoop,
		TargetRef:      "noop",
		TargetDisplay:  "Noop",
		Config:         map[string]any{},
	})
	require.NoError(t, err)

	return &msteamsHTTPTestRig{
		ti:             ti,
		mux:            mux,
		triggerID:      created.ID,
		temporalClient: temporalClient,
		signingKey:     key,
		logBuf:         &logBuf,
	}
}

func (r *msteamsHTTPTestRig) signToken(t *testing.T, serviceURL string) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss":        msteamsTestIssuer,
		"aud":        "bot-app-1",
		"exp":        time.Now().Add(time.Hour).Unix(),
		"serviceurl": serviceURL,
	})
	token.Header["kid"] = "teams-test-key"
	raw, err := token.SignedString(r.signingKey)
	require.NoError(t, err)
	return raw
}

func (r *msteamsHTTPTestRig) post(t *testing.T, token, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/triggers/"+r.triggerID+"/webhook", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	r.mux.ServeHTTP(resp, req)
	return resp
}

func TestWebhookHTTPMSTeamsActivityBindingAndFreshness(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsHTTPTestRig(t, ratelimit.PerMinute(10), ratelimit.PerMinute(60))
	serviceURL := "https://smba.trafficmanager.net/teams/"
	token := rig.signToken(t, serviceURL)
	freshTS := time.Now().UTC().Format(time.RFC3339Nano)

	// Two activities that differ only in activity id produce one dispatch.
	body1 := fmt.Sprintf(`{"type":"message","id":"act-1","timestamp":%q,"serviceUrl":%q,"from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, freshTS, serviceURL)
	body2 := fmt.Sprintf(`{"type":"message","id":"act-2","timestamp":%q,"serviceUrl":%q,"from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, freshTS, serviceURL)

	resp1 := rig.post(t, token, body1)
	require.Equal(t, http.StatusOK, resp1.Code)
	require.Equal(t, 1, rig.temporalClient.dispatches())

	resp2 := rig.post(t, token, body2)
	require.Equal(t, http.StatusOK, resp2.Code)
	require.Equal(t, 1, rig.temporalClient.dispatches())
	require.Contains(t, rig.logBuf.String(), "ignoring replayed msteams activity")

	// Stale timestamp gets 200 OK, no dispatch, and info log.
	staleTS := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano)
	staleBody := fmt.Sprintf(`{"type":"message","id":"act-stale","timestamp":%q,"serviceUrl":%q,"from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"stale"}`, staleTS, serviceURL)

	staleResp := rig.post(t, token, staleBody)
	require.Equal(t, http.StatusOK, staleResp.Code)
	require.Equal(t, 1, rig.temporalClient.dispatches())
	require.Contains(t, rig.logBuf.String(), "ignoring stale msteams activity")

	// Token whose serviceurl does not match the activity serviceUrl is refused with 401.
	wrongServiceToken := rig.signToken(t, "https://other.trafficmanager.net/teams/")
	mismatchBody := fmt.Sprintf(`{"type":"message","id":"act-mismatch","timestamp":%q,"serviceUrl":%q,"from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"mismatch"}`, freshTS, serviceURL)

	mismatchResp := rig.post(t, wrongServiceToken, mismatchBody)
	require.Equal(t, http.StatusUnauthorized, mismatchResp.Code)
	require.Equal(t, 1, rig.temporalClient.dispatches())

	// Lifecycle activity omitting timestamp passes token checks, dedupe, and rate limit.
	noTS1 := fmt.Sprintf(`{"type":"conversationUpdate","id":"act-nots-1","serviceUrl":%q,"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"membersAdded":[{"id":"29:user-1"}]}`, serviceURL)
	noTS2 := fmt.Sprintf(`{"type":"conversationUpdate","id":"act-nots-2","serviceUrl":%q,"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"membersAdded":[{"id":"29:user-1"}]}`, serviceURL)
	require.Equal(t, http.StatusOK, rig.post(t, token, noTS1).Code)
	require.Equal(t, 2, rig.temporalClient.dispatches())
	require.Equal(t, http.StatusOK, rig.post(t, token, noTS2).Code)
	require.Equal(t, 2, rig.temporalClient.dispatches())

	// Malformed timestamp receives HTTP 400 and no dispatch.
	badTS := fmt.Sprintf(`{"type":"message","id":"act-badts","timestamp":"not-a-timestamp","serviceUrl":%q,"from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"bad"}`, serviceURL)
	require.Equal(t, http.StatusBadRequest, rig.post(t, token, badTS).Code)
	require.Equal(t, 2, rig.temporalClient.dispatches())
}

func TestWebhookHTTPMSTeamsPerConversationRateLimit(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsHTTPTestRig(t, ratelimit.PerMinute(2), ratelimit.PerMinute(120))
	serviceURL := "https://smba.trafficmanager.net/teams/"
	token := rig.signToken(t, serviceURL)
	freshTS := time.Now().UTC().Format(time.RFC3339Nano)

	send := func(id, convID, text string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"type":"message","id":%q,"timestamp":%q,"serviceUrl":%q,"from":{"id":"29:user-1"},"conversation":{"id":%q,"tenantId":"tenant-1"},"text":%q}`, id, freshTS, serviceURL, convID, text)
		return rig.post(t, token, body)
	}

	require.Equal(t, http.StatusOK, send("act-1", "19:conv-a", "one").Code)
	require.Equal(t, http.StatusOK, send("act-2", "19:conv-a", "two").Code)
	// Exceeding the conversation rate limit returns HTTP 429 without
	// dispatching, so the connector retries the delivery later.
	require.Equal(t, http.StatusTooManyRequests, send("act-3", "19:conv-a", "three").Code)
	require.Equal(t, 2, rig.temporalClient.dispatches())
	require.Contains(t, rig.logBuf.String(), "rate-limiting msteams activity")

	// A separate conversation keeps its own budget.
	require.Equal(t, http.StatusOK, send("act-4", "19:conv-b", "other").Code)
	require.Equal(t, 3, rig.temporalClient.dispatches())
}
