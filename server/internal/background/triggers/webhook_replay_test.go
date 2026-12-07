package triggers_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/cache"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

type recordingTemporalClient struct {
	client.Client

	mu        sync.Mutex
	started   map[string]struct{}
	callCount int
	tasks     []triggers.Task
	nextErr   error
}

func newRecordingTemporalClient() *recordingTemporalClient {
	return &recordingTemporalClient{
		Client:    nil,
		mu:        sync.Mutex{},
		started:   map[string]struct{}{},
		callCount: 0,
		tasks:     nil,
		nextErr:   nil,
	}
}

func (c *recordingTemporalClient) ExecuteWorkflow(_ context.Context, options client.StartWorkflowOptions, _ any, args ...any) (client.WorkflowRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.nextErr != nil {
		err := c.nextErr
		c.nextErr = nil
		return nil, err
	}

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
	if len(args) > 0 {
		if input, ok := args[0].(triggers.TriggerDispatchWorkflowInput); ok {
			c.tasks = append(c.tasks, input.Task)
		}
	}
	return nil, nil
}

func (c *recordingTemporalClient) failNext(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextErr = err
}

// forgetStarted drops the recorded workflow ids, as Temporal does once
// workflow history passes its retention period.
func (c *recordingTemporalClient) forgetStarted() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.started = map[string]struct{}{}
}

func (c *recordingTemporalClient) dispatches() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.callCount
}

type recordingTTLStore struct {
	cache.Cache

	mu       sync.Mutex
	ttls     []time.Duration
	setFails int
}

func newRecordingTTLStore() *recordingTTLStore {
	return &recordingTTLStore{
		Cache:    testenv.NewMemoryCache(),
		mu:       sync.Mutex{},
		ttls:     nil,
		setFails: 0,
	}
}

// failSets makes the next n Set calls return an error.
func (s *recordingTTLStore) failSets(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setFails = n
}

func (s *recordingTTLStore) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	s.mu.Lock()
	if s.setFails > 0 {
		s.setFails--
		s.mu.Unlock()
		return errors.New("cache unavailable")
	}
	s.ttls = append(s.ttls, ttl)
	s.mu.Unlock()
	return s.Cache.Set(ctx, key, value, ttl) //nolint:wrapcheck // decorator passes the cache result through
}

func (s *recordingTTLStore) recordedTTLs() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]time.Duration, len(s.ttls))
	copy(out, s.ttls)
	return out
}

type staticWebhookEnvLoader struct {
	values map[string]string
}

func (l staticWebhookEnvLoader) Load(context.Context, uuid.UUID, toolconfig.SlugOrID) (map[string]string, error) {
	return l.values, nil
}

type webhookReplayFixture struct {
	app           *triggers.App
	temporal      *recordingTemporalClient
	store         *recordingTTLStore
	logs          *bytes.Buffer
	projectID     uuid.UUID
	environmentID uuid.UUID
	assistantID   uuid.UUID
}

func newWebhookReplayFixtureWithCache(t *testing.T, cacheImpl cache.Cache) webhookReplayFixture {
	t.Helper()

	idFixture := newIdentityFixture(t)

	baseURL, err := url.Parse("https://example.com")
	require.NoError(t, err)

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	temporalClient := newRecordingTemporalClient()
	temporalEnv := tenv.NewEnvironment(temporalClient, "test", "test")

	var store *recordingTTLStore
	if recorded, ok := cacheImpl.(*recordingTTLStore); ok {
		store = recorded
	}

	app := triggers.NewApp(
		logger,
		idFixture.db,
		temporalEnv,
		staticWebhookEnvLoader{values: map[string]string{
			"GITHUB_WEBHOOK_SECRET": "github-secret",
			"LINEAR_SIGNING_SECRET": "linear-secret",
			"SLACK_SIGNING_SECRET":  "slack-secret",
		}},
		triggers.NewTriggerDeliveryLogger(func(context.Context, triggers.TriggerDeliveryLog) {}),
		nil,
		baseURL,
		baseURL,
		nil,
		nil,
		cacheImpl,
		testIdentityService,
	)

	return webhookReplayFixture{
		app:           app,
		temporal:      temporalClient,
		store:         store,
		logs:          &logBuf,
		projectID:     idFixture.projectID,
		environmentID: idFixture.environmentID,
		assistantID:   idFixture.assistantID,
	}
}

func newWebhookReplayFixture(t *testing.T) webhookReplayFixture {
	t.Helper()
	return newWebhookReplayFixtureWithCache(t, newRecordingTTLStore())
}

func (f webhookReplayFixture) createWebhookTrigger(t *testing.T, slug string, config map[string]any) triggerrepo.TriggerInstance {
	t.Helper()

	instance, err := f.app.Create(t.Context(), triggers.CreateParams{
		OrganizationID: "org-trigger-test",
		ProjectID:      f.projectID,
		DefinitionSlug: slug,
		Name:           slug + "-trigger",
		EnvironmentID:  uuid.NullUUID{UUID: f.environmentID, Valid: true},
		AuthClientID:   uuid.NullUUID{},
		TargetKind:     triggers.TargetKindAssistant,
		TargetRef:      f.assistantID.String(),
		TargetDisplay:  "Replay assistant",
		Config:         config,
		Status:         triggers.StatusActive,
	})
	require.NoError(t, err)
	return instance
}

func signGitHubHeaders(body []byte, secret, event, delivery string) http.Header {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	headers.Set("X-GitHub-Event", event)
	if delivery != "" {
		headers.Set("X-GitHub-Delivery", delivery)
	}
	return headers
}

func signLinearHeaders(body []byte, secret, delivery string) http.Header {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("Linear-Signature", hex.EncodeToString(mac.Sum(nil)))
	if delivery != "" {
		headers.Set("Linear-Delivery", delivery)
	}
	return headers
}

func TestGitHubWebhookDeduplicatesAcrossDifferentDeliveryHeaders(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	body := []byte(`{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`)

	first, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotNil(t, first.Task)
	require.Equal(t, 1, f.temporal.dispatches())

	second, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-2"))
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Nil(t, second.Task)
	require.Equal(t, 1, f.temporal.dispatches())
	require.Contains(t, f.logs.String(), "level=INFO")

	ttls := f.store.recordedTTLs()
	require.NotEmpty(t, ttls)
	require.GreaterOrEqual(t, ttls[0], 30*24*time.Hour)
}

func TestGitHubWebhookChangedEventHeaderDoesNotDispatchAgain(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	prBody := []byte(`{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`)

	first, err := f.app.ProcessWebhook(t.Context(), instance.ID, prBody, signGitHubHeaders(prBody, "github-secret", "pull_request", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, first.Task)
	require.Equal(t, 1, f.temporal.dispatches())

	// Replay the same signed PR body with a different event header.
	_, err = f.app.ProcessWebhook(t.Context(), instance.ID, prBody, signGitHubHeaders(prBody, "github-secret", "issues", "del-2"))
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.Equal(t, 1, f.temporal.dispatches())

	// Replay a repo-level signed body with a different repo-level event header.
	starBody := []byte(`{"action":"created","starred_at":"2026-01-01T00:00:00Z","repository":{"full_name":"octocat/Hello-World"}}`)
	starFirst, err := f.app.ProcessWebhook(t.Context(), instance.ID, starBody, signGitHubHeaders(starBody, "github-secret", "star", "del-3"))
	require.NoError(t, err)
	require.NotNil(t, starFirst.Task)
	require.Equal(t, 2, f.temporal.dispatches())

	starReplay, err := f.app.ProcessWebhook(t.Context(), instance.ID, starBody, signGitHubHeaders(starBody, "github-secret", "watch", "del-4"))
	require.NoError(t, err)
	require.Nil(t, starReplay.Task)
	require.Equal(t, 2, f.temporal.dispatches())
}

func TestLinearWebhookRefusesMissingTimestamp(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugLinear, nil)

	body := []byte(`{"type":"Issue","action":"create","data":{"id":"issue-1"}}`)
	_, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signLinearHeaders(body, "linear-secret", "del-1"))
	require.ErrorIs(t, err, triggers.ErrAuthFailed)
	require.Equal(t, 0, f.temporal.dispatches())
}

func TestLinearWebhookRefusesStaleTimestamp(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugLinear, nil)

	stale := time.Now().Add(-10 * time.Minute).UnixMilli()
	body := fmt.Appendf(nil, `{"type":"Issue","action":"update","data":{"id":"issue-1"},"webhookTimestamp":%d}`, stale)
	_, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signLinearHeaders(body, "linear-secret", "del-1"))
	require.ErrorIs(t, err, triggers.ErrAuthFailed)
	require.Equal(t, 0, f.temporal.dispatches())
}

func TestLinearWebhookDeduplicatesAcrossDifferentDeliveryHeaders(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugLinear, nil)

	fresh := time.Now().UnixMilli()
	body := fmt.Appendf(nil, `{"type":"Issue","action":"create","data":{"id":"issue-1"},"webhookTimestamp":%d}`, fresh)

	first, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signLinearHeaders(body, "linear-secret", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotNil(t, first.Task)
	require.Equal(t, 1, f.temporal.dispatches())

	second, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signLinearHeaders(body, "linear-secret", "del-2"))
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Nil(t, second.Task)
	require.Equal(t, 1, f.temporal.dispatches())
	require.Contains(t, f.logs.String(), "level=INFO")
}

func TestGitHubWebhookDeduplicationScopedPerInstance(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	firstInstance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)
	secondInstance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	body := []byte(`{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`)

	first, err := f.app.ProcessWebhook(t.Context(), firstInstance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, first.Task)

	second, err := f.app.ProcessWebhook(t.Context(), secondInstance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, second.Task)
	require.Equal(t, 2, f.temporal.dispatches())
}

func TestGitHubWebhookFormURLEncodedReplayDeduplicates(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	jsonPayload := `{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`
	body := []byte("payload=" + url.QueryEscape(jsonPayload))

	headersA := signGitHubHeaders(body, "github-secret", "pull_request", "del-form-1")
	headersA.Set("Content-Type", "application/x-www-form-urlencoded")

	headersB := signGitHubHeaders(body, "github-secret", "pull_request", "del-form-2")
	headersB.Set("Content-Type", "application/x-www-form-urlencoded")

	first, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, headersA)
	require.NoError(t, err)
	require.NotNil(t, first.Task)

	second, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, headersB)
	require.NoError(t, err)
	require.Nil(t, second.Task)
	require.Equal(t, 1, f.temporal.dispatches())
}

func TestWebhookTemporalFallbackLogsReplayAtInfoLevel(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixtureWithCache(t, cache.NoopCache)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	body := []byte(`{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`)

	first, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, first.Task)
	require.Equal(t, 1, f.temporal.dispatches())

	second, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-2"))
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Nil(t, second.Task)
	require.Equal(t, 1, f.temporal.dispatches())
	require.Contains(t, f.logs.String(), "level=INFO")
	require.Contains(t, f.logs.String(), "ignoring replayed webhook delivery")
}

func TestWebhookDispatchErrorRecordsNoDeliveryMarker(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	body := []byte(`{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`)

	f.temporal.failNext(errors.New("temporal unavailable"))
	_, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.Error(t, err)
	require.Equal(t, 0, f.temporal.dispatches())
	require.Empty(t, f.store.recordedTTLs())

	retry, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, retry.Task)
	require.Equal(t, 1, f.temporal.dispatches())
}

func TestSlackWebhookReplayWithinWindowDeduplicates(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugSlack, nil)

	body := []byte(`{"type":"event_callback","team_id":"T1","event_id":"Ev-1","event":{"type":"app_mention","channel":"C1","user":"U1","text":"hi","ts":"1700000001.000100"}}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("slack-secret"))
	mac.Write([]byte("v0:" + ts + ":" + string(body)))
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("X-Slack-Request-Timestamp", ts)
	headers.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))

	first, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, headers)
	require.NoError(t, err)
	require.NotNil(t, first.Task)
	require.Equal(t, 1, f.temporal.dispatches())

	second, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, headers)
	require.NoError(t, err)
	require.Nil(t, second.Task)
	require.Equal(t, 1, f.temporal.dispatches())
	require.Contains(t, f.logs.String(), "level=INFO")
}

func TestGitHubWebhookMarkerDeduplicatesAfterWorkflowHistoryExpires(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	body := []byte(`{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`)

	first, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, first.Task)

	f.temporal.forgetStarted()

	second, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-2"))
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Nil(t, second.Task)
	require.Equal(t, 1, f.temporal.dispatches())
}

// GitHub carries no per-invocation id in the signed workflow_dispatch body, so
// two invocations with byte-identical bodies for the same trigger within the
// deduplication window dispatch once.
func TestGitHubWorkflowDispatchIdenticalBodiesDispatchOnce(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	body := []byte(`{"inputs":{"target":"staging"},"ref":"refs/heads/main","workflow":".github/workflows/deploy.yml","repository":{"full_name":"octocat/Hello-World"}}`)

	first, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "workflow_dispatch", "del-1"))
	require.NoError(t, err)
	require.NotNil(t, first.Task)

	second, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "workflow_dispatch", "del-2"))
	require.NoError(t, err)
	require.Nil(t, second.Task)
	require.Equal(t, 1, f.temporal.dispatches())

	changed := []byte(`{"inputs":{"target":"production"},"ref":"refs/heads/main","workflow":".github/workflows/deploy.yml","repository":{"full_name":"octocat/Hello-World"}}`)
	third, err := f.app.ProcessWebhook(t.Context(), instance.ID, changed, signGitHubHeaders(changed, "github-secret", "workflow_dispatch", "del-3"))
	require.NoError(t, err)
	require.NotNil(t, third.Task)
	require.Equal(t, 2, f.temporal.dispatches())
}

func TestGitHubWebhookFailedMarkerWriteIsRepairedOnRedelivery(t *testing.T) {
	t.Parallel()

	f := newWebhookReplayFixture(t)
	instance := f.createWebhookTrigger(t, triggers.DefinitionSlugGithub, nil)

	body := []byte(`{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`)

	f.store.failSets(100)
	_, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.Error(t, err)
	require.Equal(t, 1, f.temporal.dispatches())
	require.Empty(t, f.store.recordedTTLs())

	f.store.failSets(0)
	retry, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-1"))
	require.NoError(t, err)
	require.Nil(t, retry.Task)
	require.Equal(t, 1, f.temporal.dispatches())
	require.Len(t, f.store.recordedTTLs(), 1)

	f.temporal.forgetStarted()
	replay, err := f.app.ProcessWebhook(t.Context(), instance.ID, body, signGitHubHeaders(body, "github-secret", "pull_request", "del-2"))
	require.NoError(t, err)
	require.Nil(t, replay.Task)
	require.Equal(t, 1, f.temporal.dispatches())
}
