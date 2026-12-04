package triggers_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/api/enums/v1"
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
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/triggers"
)

func TestWebhookAcknowledgesDeletedSlackTrigger(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created, err := ti.service.CreateTriggerInstance(ctx, newCreatePayload(ti.environmentID, "deleted-slack-webhook"))
	require.NoError(t, err)

	mux := goahttp.NewMuxer()
	triggers.Attach(mux, ti.service)
	deliver := func() *httptest.ResponseRecorder {
		body := strings.NewReader(`{"type":"event_callback","event_id":"Ev-test","event":{"type":"app_mention","channel":"C1","user":"U1","ts":"1.0"}}`)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/triggers/"+created.ID+"/webhook", body)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		return resp
	}

	// A live trigger still requires a Slack signature.
	require.Equal(t, http.StatusUnauthorized, deliver().Code)

	err = ti.service.DeleteTriggerInstance(ctx, &gen.DeleteTriggerInstancePayload{
		ID:               created.ID,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	resp := deliver()
	require.Equal(t, http.StatusOK, resp.Code)
	require.JSONEq(t, `{"ok":true}`, resp.Body.String())
}

type webhookTestTemporalClient struct {
	client.Client

	mu        sync.Mutex
	started   map[string]struct{}
	callCount int
}

func (c *webhookTestTemporalClient) ExecuteWorkflow(_ context.Context, options client.StartWorkflowOptions, _ any, _ ...any) (client.WorkflowRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if options.WorkflowIDReusePolicy == enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE {
		if _, exists := c.started[options.ID]; exists {
			// The SDK returns the existing run without an error unless
			// WorkflowExecutionErrorWhenAlreadyStarted is set.
			if !options.WorkflowExecutionErrorWhenAlreadyStarted {
				return nil, nil
			}
			return nil, serviceerror.NewWorkflowExecutionAlreadyStarted("duplicate workflow", "", "") //nolint:wrapcheck // fake returns the Temporal error type unchanged
		}
	}
	c.started[options.ID] = struct{}{}
	c.callCount++
	return nil, nil
}

func (c *webhookTestTemporalClient) dispatches() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.callCount
}

func newHTTPWebhookTestRig(t *testing.T, envValues map[string]string) (context.Context, *testInstance, goahttp.Muxer, *webhookTestTemporalClient) {
	t.Helper()

	ctx, ti := newTestService(t)
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, ti.conn, redisClient, cache.Suffix("gram-local"), billingClient)
	serverURL, err := url.Parse("https://gram.test.local")
	require.NoError(t, err)

	auditLogger := audit.NewLogger()
	authzEngine := authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	temporalClient := &webhookTestTemporalClient{Client: nil, mu: sync.Mutex{}, started: map[string]struct{}{}, callCount: 0}
	temporalEnv := tenv.NewEnvironment(temporalClient, "test", "test")

	app := bgtriggers.NewApp(
		logger,
		ti.conn,
		temporalEnv,
		stubEnvLoader{values: envValues},
		bgtriggers.NewTriggerDeliveryLogger(func(_ context.Context, _ bgtriggers.TriggerDeliveryLog) {}),
		auditLogger,
		serverURL,
		nil,
		nil,
		nil,
		cache.NewRedisCacheAdapter(redisClient),
		assistantidentity.New("https://platform.example.invalid", auditLogger),
	)
	svc := triggers.NewService(logger, tracerProvider, ti.conn, sessionManager, authzEngine, app, auditLogger)
	ti.service = svc
	ti.app = app

	mux := goahttp.NewMuxer()
	triggers.Attach(mux, svc)
	return ctx, ti, mux, temporalClient
}

func TestWebhookHTTPGitHubReplayAndEventHeaderValidation(t *testing.T) {
	t.Parallel()

	ctx, ti, mux, temporalClient := newHTTPWebhookTestRig(t, map[string]string{
		"GITHUB_WEBHOOK_SECRET": "gh-secret",
	})
	envID := ti.environmentID.String()
	created, err := ti.service.CreateTriggerInstance(ctx, &gen.CreateTriggerInstancePayload{
		DefinitionSlug: bgtriggers.DefinitionSlugGithub,
		Name:           "github-replay-http",
		EnvironmentID:  &envID,
		TargetKind:     bgtriggers.TargetKindNoop,
		TargetRef:      "noop",
		TargetDisplay:  "Noop",
		Config:         map[string]any{},
	})
	require.NoError(t, err)

	body := `{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`
	mac := hmac.New(sha256.New, []byte("gh-secret"))
	mac.Write([]byte(body))
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	post := func(event, delivery string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/triggers/"+created.ID+"/webhook", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hub-Signature-256", sig)
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("X-GitHub-Delivery", delivery)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		return resp
	}

	first := post("pull_request", "del-1")
	require.Equal(t, http.StatusOK, first.Code)
	require.Equal(t, 1, temporalClient.dispatches())

	replay := post("pull_request", "del-2")
	require.Equal(t, http.StatusOK, replay.Code)
	require.Equal(t, 1, temporalClient.dispatches())

	changedEvent := post("issues", "del-3")
	require.Equal(t, http.StatusBadRequest, changedEvent.Code)
	require.Equal(t, 1, temporalClient.dispatches())
}

func TestWebhookHTTPLinearTimestampEnforcement(t *testing.T) {
	t.Parallel()

	ctx, ti, mux, temporalClient := newHTTPWebhookTestRig(t, map[string]string{
		"LINEAR_SIGNING_SECRET": "lin-secret",
	})
	envID := ti.environmentID.String()
	created, err := ti.service.CreateTriggerInstance(ctx, &gen.CreateTriggerInstancePayload{
		DefinitionSlug: bgtriggers.DefinitionSlugLinear,
		Name:           "linear-timestamp-http",
		EnvironmentID:  &envID,
		TargetKind:     bgtriggers.TargetKindNoop,
		TargetRef:      "noop",
		TargetDisplay:  "Noop",
		Config:         map[string]any{},
	})
	require.NoError(t, err)

	post := func(body, delivery string) *httptest.ResponseRecorder {
		mac := hmac.New(sha256.New, []byte("lin-secret"))
		mac.Write([]byte(body))
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/triggers/"+created.ID+"/webhook", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Linear-Signature", hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set("Linear-Delivery", delivery)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		return resp
	}

	missingTS := post(`{"type":"Issue","action":"create","data":{"id":"issue-1"}}`, "del-1")
	require.Equal(t, http.StatusUnauthorized, missingTS.Code)
	require.Equal(t, 0, temporalClient.dispatches())

	staleTS := post(fmt.Sprintf(`{"type":"Issue","action":"create","data":{"id":"issue-1"},"webhookTimestamp":%d}`, time.Now().Add(-10*time.Minute).UnixMilli()), "del-2")
	require.Equal(t, http.StatusUnauthorized, staleTS.Code)
	require.Equal(t, 0, temporalClient.dispatches())

	freshBody := fmt.Sprintf(`{"type":"Issue","action":"create","data":{"id":"issue-1"},"webhookTimestamp":%d}`, time.Now().UnixMilli())
	freshFirst := post(freshBody, "del-3")
	require.Equal(t, http.StatusOK, freshFirst.Code)
	require.Equal(t, 1, temporalClient.dispatches())

	freshReplay := post(freshBody, "del-4")
	require.Equal(t, http.StatusOK, freshReplay.Code)
	require.Equal(t, 1, temporalClient.dispatches())
}
