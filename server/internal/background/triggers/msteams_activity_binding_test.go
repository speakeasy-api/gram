package triggers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

type msteamsTestEnvLoader struct {
	values map[string]string
}

func (l msteamsTestEnvLoader) Load(_ context.Context, _ uuid.UUID, _ toolconfig.SlugOrID) (map[string]string, error) {
	return l.values, nil
}

type msteamsRecordingTemporalClient struct {
	client.Client

	mu               sync.Mutex
	started          map[string]struct{}
	calls            int
	executeCalls     int
	err              error
	acceptThenErr    bool
	onExecuteStarted chan struct{}
	releaseExecute   chan struct{}
	// hook runs before each start attempt with its zero-based call index and
	// workflow id. A non-nil error is returned without further processing.
	hook func(call int, workflowID string) error
}

func (c *msteamsRecordingTemporalClient) ExecuteWorkflow(_ context.Context, opts client.StartWorkflowOptions, _ any, _ ...any) (client.WorkflowRun, error) {
	c.mu.Lock()
	startedCh := c.onExecuteStarted
	releaseCh := c.releaseExecute
	hook := c.hook
	call := c.executeCalls
	c.executeCalls++
	c.mu.Unlock()

	if startedCh != nil {
		select {
		case startedCh <- struct{}{}:
		default:
		}
	}
	if releaseCh != nil {
		<-releaseCh
	}
	if hook != nil {
		if err := hook(call, opts.ID); err != nil {
			return nil, err
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.acceptThenErr {
		if _, exists := c.started[opts.ID]; !exists {
			c.started[opts.ID] = struct{}{}
			c.calls++
		}
		return nil, c.err
	}
	if c.err != nil {
		return nil, c.err
	}
	if _, exists := c.started[opts.ID]; exists {
		return nil, &serviceerror.WorkflowExecutionAlreadyStarted{Message: "already started"}
	}
	c.started[opts.ID] = struct{}{}
	c.calls++
	return nil, nil
}

func (c *msteamsRecordingTemporalClient) dispatches() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// accept records workflowID as started, as when Temporal accepts a start
// whose response never reaches the caller.
func (c *msteamsRecordingTemporalClient) accept(workflowID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.started[workflowID]; !exists {
		c.started[workflowID] = struct{}{}
		c.calls++
	}
}

func (c *msteamsRecordingTemporalClient) startAttempts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.executeCalls
}

func (c *msteamsRecordingTemporalClient) workflowIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := make([]string, 0, len(c.started))
	for id := range c.started {
		ids = append(ids, id)
	}
	return ids
}

func (c *msteamsRecordingTemporalClient) setErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

func (c *msteamsRecordingTemporalClient) setAcceptThenErr(acceptThenErr bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.acceptThenErr = acceptThenErr
	c.err = err
}

type msteamsMemoryCacheEntry struct {
	raw []byte
	exp time.Time
}

type msteamsMemoryCache struct {
	cache.Cache

	mu      sync.Mutex
	items   map[string]msteamsMemoryCacheEntry
	lastTTL time.Duration
	getErr  error
	setErr  error
	now     func() time.Time
}

var _ cache.Cache = (*msteamsMemoryCache)(nil)

func newMSTeamsMemoryCache(now func() time.Time) *msteamsMemoryCache {
	return &msteamsMemoryCache{
		Cache: cache.NoopCache,
		items: map[string]msteamsMemoryCacheEntry{},
		now:   now,
	}
}

func (c *msteamsMemoryCache) Get(_ context.Context, key string, value any) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.getErr != nil {
		return c.getErr
	}
	entry, ok := c.items[key]
	if !ok || !c.now().Before(entry.exp) {
		delete(c.items, key)
		return redisCache.ErrCacheMiss
	}
	if err := json.Unmarshal(entry.raw, value); err != nil {
		return fmt.Errorf("unmarshal memory cache value: %w", err)
	}
	return nil
}

func (c *msteamsMemoryCache) Set(_ context.Context, key string, value any, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.setErr != nil {
		return c.setErr
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal memory cache value: %w", err)
	}
	c.lastTTL = ttl
	c.items[key] = msteamsMemoryCacheEntry{raw: raw, exp: c.now().Add(ttl)}
	return nil
}

func (c *msteamsMemoryCache) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.items, key)
	return nil
}

type msteamsQuotaLimiter struct {
	mu     sync.Mutex
	limit  int
	counts map[string]int
	err    error
}

var _ msteamsPeekableLimiter = (*msteamsQuotaLimiter)(nil)

func newMSTeamsQuotaLimiter(limit int) *msteamsQuotaLimiter {
	return &msteamsQuotaLimiter{
		limit:  limit,
		counts: map[string]int{},
	}
}

func (l *msteamsQuotaLimiter) Peek(_ context.Context, key string) (ratelimit.Result, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.err != nil {
		return ratelimit.Result{}, l.err
	}
	rem := max(l.limit-l.counts[key], 0)
	return ratelimit.Result{Allowed: rem > 0, Remaining: rem, RetryAfter: 0}, nil
}

func (l *msteamsQuotaLimiter) Allow(_ context.Context, key string) (ratelimit.Result, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.err != nil {
		return ratelimit.Result{}, l.err
	}
	if l.counts[key] >= l.limit {
		return ratelimit.Result{Allowed: false, Remaining: 0, RetryAfter: time.Minute}, nil
	}
	l.counts[key]++
	return ratelimit.Result{Allowed: true, Remaining: l.limit - l.counts[key], RetryAfter: 0}, nil
}

func (l *msteamsQuotaLimiter) setLimit(limit int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = limit
}

type msteamsTestRig struct {
	app            *App
	instance       triggerrepo.TriggerInstance
	def            Definition
	cfg            Config
	temporalClient *msteamsRecordingTemporalClient
	cache          *msteamsMemoryCache
	convLimiter    *msteamsQuotaLimiter
	instLimiter    *msteamsQuotaLimiter
	logBuf         *bytes.Buffer
	deliveryMu     sync.Mutex
	deliveries     []TriggerDeliveryLog
	now            time.Time
}

func (r *msteamsTestRig) deliveryStatuses() []DeliveryStatus {
	r.deliveryMu.Lock()
	defer r.deliveryMu.Unlock()
	statuses := make([]DeliveryStatus, 0, len(r.deliveries))
	for _, entry := range r.deliveries {
		if raw, ok := entry.Attributes[attr.TriggerDeliveryStatusKey].(string); ok {
			statuses = append(statuses, DeliveryStatus(raw))
		}
	}
	return statuses
}

func newMSTeamsTestRig(t *testing.T, convLimit, instLimit int) *msteamsTestRig {
	t.Helper()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	temporalClient := &msteamsRecordingTemporalClient{started: map[string]struct{}{}}
	temporalEnv := tenv.NewEnvironment(temporalClient, "test", "test")
	serverURL, err := url.Parse("https://example.invalid")
	require.NoError(t, err)

	rig := &msteamsTestRig{
		temporalClient: temporalClient,
		convLimiter:    newMSTeamsQuotaLimiter(convLimit),
		instLimiter:    newMSTeamsQuotaLimiter(instLimit),
		logBuf:         &logBuf,
		now:            time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	}
	clock := func() time.Time { return rig.now }
	rig.cache = newMSTeamsMemoryCache(clock)

	envID := uuid.New()
	app := NewApp(
		logger,
		nil,
		temporalEnv,
		msteamsTestEnvLoader{values: map[string]string{msteamsAppIDEnv: "app-1"}},
		NewTriggerDeliveryLogger(func(_ context.Context, entry TriggerDeliveryLog) {
			rig.deliveryMu.Lock()
			rig.deliveries = append(rig.deliveries, entry)
			rig.deliveryMu.Unlock()
		}),
		nil,
		serverURL,
		nil,
		nil,
		nil,
		rig.cache,
		nil,
	)
	app.msteamsGuard.convLimiter = rig.convLimiter
	app.msteamsGuard.instanceLimiter = rig.instLimiter
	app.SetMSTeamsClock(clock)

	def, ok := GetDefinition(DefinitionSlugMSTeams)
	require.True(t, ok)
	cfg, err := def.DecodeConfig(map[string]any{})
	require.NoError(t, err)

	rig.app = app
	rig.def = def
	rig.cfg = cfg
	rig.instance = triggerrepo.TriggerInstance{
		ID:             uuid.New(),
		OrganizationID: "org-test",
		ProjectID:      uuid.New(),
		DefinitionSlug: DefinitionSlugMSTeams,
		Name:           "teams-test",
		EnvironmentID:  uuid.NullUUID{UUID: envID, Valid: true},
		TargetKind:     TargetKindNoop,
		TargetRef:      "noop",
		TargetDisplay:  "Noop",
		ConfigJson:     []byte(`{}`),
		Status:         StatusActive,
	}
	return rig
}

func TestMSTeamsIngestRejectsInvalidSavedConfig(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	rig.instance.ConfigJson = []byte(`{"filter":"[1].exists(a, [1].exists(b, [1].exists(c, event.text == \"tenant-literal\")))"}`)
	body := fmt.Appendf(nil, `{"type":"message","id":"act-1","timestamp":%q,"from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, rig.now.Format(time.RFC3339Nano))

	_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, nil, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.ErrorIs(t, err, errSavedTriggerConfigInvalid)
	require.NotContains(t, err.Error(), "tenant-literal")

	require.Zero(t, rig.temporalClient.dispatches())
	require.Equal(t, []DeliveryStatus{DeliveryStatusFailed}, rig.deliveryStatuses())
	require.Equal(t, "invalid trigger config", rig.deliveries[0].Attributes[attr.ReasonKey])
	require.NotContains(t, rig.deliveries[0].Attributes, attr.ErrorMessageKey)

	rig.instance.ConfigJson = []byte(`{}`)
	res, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, nil, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestDeduplicatesChangedActivityID(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	ts := rig.now.Format(time.RFC3339Nano)

	body1 := fmt.Appendf(nil, `{"type":"message","id":"act-1","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, ts)
	body2 := fmt.Appendf(nil, `{"type":"message","id":"act-2","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, ts)

	res1, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body1, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res1)
	require.NotNil(t, res1.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
	require.Greater(t, rig.cache.lastTTL, msteamsActivityMaxAge)

	res2, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body2, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res2)
	require.Nil(t, res2.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
	require.Contains(t, rig.logBuf.String(), "level=INFO")
	require.Contains(t, rig.logBuf.String(), "ignoring replayed msteams activity")
}

func TestMSTeamsIngestDeduplicatesCanonicalVariations(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	tsZ := rig.now.UTC().Format("2006-01-02T15:04:05Z")
	tsOffset := rig.now.In(time.FixedZone("UTC+1", 3600)).Format("2006-01-02T15:04:05.000-07:00")

	body1 := fmt.Appendf(nil, `{"type":"message","id":"act-1","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, tsZ)
	body2 := fmt.Appendf(nil, `{"type":"message","id":"act-2","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello","extra":"ignored"}`, tsOffset)

	res1, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body1, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res1.Task)

	res2, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body2, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res2.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestDeduplicatesOnCanonicalContent(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	ts := rig.now.Format(time.RFC3339Nano)

	body1 := fmt.Appendf(nil, `{"type":"message","id":"act-same","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"first"}`, ts)
	body2 := fmt.Appendf(nil, `{"type":"message","id":"act-same","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"second"}`, ts)
	body3 := fmt.Appendf(nil, `{"type":"message","id":"act-new","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"second"}`, ts)

	res1, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body1, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res1.Task)

	// Distinct timestamped content is a distinct activity regardless of the
	// activity id it carries, and passes through rate admission.
	res2, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body2, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res2.Task)
	require.Equal(t, 2, rig.temporalClient.dispatches())

	// The same content under another activity id is a replay.
	res3, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body3, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res3.Task)
	require.Equal(t, 2, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestDeduplicatesReusedActivityIDWithoutTimestamp(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	body1 := []byte(`{"type":"conversationUpdate","id":"act-life","serviceUrl":"https://smba.trafficmanager.net/teams/","conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"membersAdded":[{"id":"29:user-1"}]}`)
	body2 := []byte(`{"type":"conversationUpdate","id":"act-life","serviceUrl":"https://smba.trafficmanager.net/teams/","conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"membersAdded":[{"id":"29:user-2"}]}`)

	res1, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body1, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res1.Task)

	// Without a timestamp the workflow id derives from the activity id, so a
	// different body under the same id reaches the existing workflow.
	res2, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body2, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res2.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
	require.Equal(t, []DeliveryStatus{DeliveryStatusSent, DeliveryStatusSkipped}, rig.deliveryStatuses())

	// The skipped body is not marked dispatched, so it dispatches when it
	// arrives under its own activity id.
	body3 := []byte(`{"type":"conversationUpdate","id":"act-life-2","serviceUrl":"https://smba.trafficmanager.net/teams/","conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"membersAdded":[{"id":"29:user-2"}]}`)
	res3, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body3, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res3.Task)
	require.Equal(t, 2, rig.temporalClient.dispatches())
}

func TestMSTeamsWorkflowKeySeparatesActivityIDsFromBodyDigests(t *testing.T) {
	t.Parallel()

	const shared = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	idKey, idBodyKeyed := msteamsWorkflowKey(shared, "sha256:other", false)
	bodyKey, bodyKeyed := msteamsWorkflowKey("act-1", shared, true)
	require.NotEqual(t, idKey, bodyKey)
	require.False(t, idBodyKeyed)
	require.True(t, bodyKeyed)

	idlessKey, idlessBodyKeyed := msteamsWorkflowKey("", shared, false)
	require.Equal(t, bodyKey, idlessKey)
	require.True(t, idlessBodyKeyed)
}

func TestMSTeamsIngestIDLessActivityRecoversMarkerAfterLostStartResponse(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 2, 120)
	body := []byte(`{"type":"conversationUpdate","serviceUrl":"https://smba.trafficmanager.net/teams/","conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"membersAdded":[{"id":"29:user-1"}]}`)

	rig.temporalClient.setAcceptThenErr(true, errors.New("connection reset"))
	_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.Error(t, err)

	// The retry finds the body-keyed workflow and records the marker.
	rig.temporalClient.setAcceptThenErr(false, nil)
	res, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res.Task)

	// With the conversation budget spent, a further replay is acknowledged
	// from the marker without another start attempt.
	attempts := rig.temporalClient.startAttempts()
	res, err = rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res.Task)
	require.Equal(t, attempts, rig.temporalClient.startAttempts())
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestDedupeScopedPerTriggerInstance(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	ts := rig.now.Format(time.RFC3339Nano)
	body := fmt.Appendf(nil, `{"type":"message","id":"act-1","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, ts)

	otherInstance := rig.instance
	otherInstance.ID = uuid.New()

	res1, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res1.Task)

	res2, err := rig.app.ingestWebhook(t.Context(), otherInstance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res2.Task)
	require.Equal(t, 2, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestAcceptsMissingTimestampAndDeduplicates(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)

	// Lifecycle activities such as conversationUpdate may omit timestamp.
	body1 := []byte(`{"type":"conversationUpdate","id":"act-life-1","serviceUrl":"https://smba.trafficmanager.net/teams/","conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"membersAdded":[{"id":"29:user-1"}]}`)
	body2 := []byte(`{"type":"conversationUpdate","id":"act-life-2","serviceUrl":"https://smba.trafficmanager.net/teams/","conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"membersAdded":[{"id":"29:user-1"}]}`)

	res1, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body1, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res1.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())

	// A replay differing only in activity id is deduplicated even without a timestamp.
	res2, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body2, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res2.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsParseTimestampBoundariesAndExtremeDates(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name         string
		raw          string
		hasTimestamp bool
		fresh        bool
		wantErr      bool
	}{
		{name: "empty timestamp", raw: "", hasTimestamp: false, fresh: true, wantErr: false},
		{name: "malformed timestamp", raw: "not-a-timestamp", hasTimestamp: false, fresh: false, wantErr: true},
		{name: "exact lower bound", raw: now.Add(-msteamsActivityMaxAge).Format(time.RFC3339Nano), hasTimestamp: true, fresh: true, wantErr: false},
		{name: "exact upper bound", raw: now.Add(msteamsActivityMaxAge).Format(time.RFC3339Nano), hasTimestamp: true, fresh: true, wantErr: false},
		{name: "past lower bound", raw: now.Add(-msteamsActivityMaxAge - time.Nanosecond).Format(time.RFC3339Nano), hasTimestamp: true, fresh: false, wantErr: false},
		{name: "past upper bound", raw: now.Add(msteamsActivityMaxAge + time.Nanosecond).Format(time.RFC3339Nano), hasTimestamp: true, fresh: false, wantErr: false},
		{name: "far future saturates duration", raw: "9999-12-31T23:59:59Z", hasTimestamp: true, fresh: false, wantErr: false},
		{name: "far past saturates duration", raw: "0001-01-01T00:00:00Z", hasTimestamp: true, fresh: false, wantErr: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, hasTS, fresh, err := parseMSTeamsTimestamp(tc.raw, now)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.hasTimestamp, hasTS)
			require.Equal(t, tc.fresh, fresh)
		})
	}
}

func TestMSTeamsIngestIgnoresStaleAndExtremeFutureTimestamps(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ts   string
	}{
		{name: "stale past", ts: "2026-12-04T11:54:59Z"},
		{name: "future beyond window", ts: "2026-12-04T12:05:01Z"},
		{name: "far future saturating duration", ts: "9999-12-31T23:59:59Z"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rig := newMSTeamsTestRig(t, 30, 120)
			body := fmt.Appendf(nil, `{"type":"message","id":"act-stale","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"stale message"}`, tc.ts)

			res, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Nil(t, res.Task)
			require.Equal(t, 0, rig.temporalClient.dispatches())
			require.Contains(t, rig.logBuf.String(), "level=INFO")
			require.Contains(t, rig.logBuf.String(), "ignoring stale msteams activity")
		})
	}
}

func TestMSTeamsIngestRejectsMalformedTimestamp(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	body := []byte(`{"type":"message","id":"act-bad-ts","timestamp":"not-a-timestamp","serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"bad timestamp"}`)

	_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.ErrorIs(t, err, ErrBadRequest)
	require.Equal(t, 0, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestRateLimitsPerConversationWithRetryableErrorAndSkippedOnlyRecord(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 2, 120)
	ts := rig.now.Format(time.RFC3339Nano)

	send := func(id, convID, text string) (*WebhookIngressResult, error) {
		body := fmt.Appendf(nil, `{"type":"message","id":%q,"timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":%q,"tenantId":"tenant-1"},"text":%q}`, id, ts, convID, text)
		return rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	}

	// Two dispatches in conv-1 succeed, sharing one channel bucket across thread suffixes.
	res1, err := send("act-1", "19:chan-1@thread.tacv2;messageid=100", "msg-1")
	require.NoError(t, err)
	require.NotNil(t, res1.Task)

	res2, err := send("act-2", "19:chan-1@thread.tacv2;messageid=200", "msg-2")
	require.NoError(t, err)
	require.NotNil(t, res2.Task)

	// Third dispatch in the same channel hits the per-conversation limit,
	// returns a retryable rate-limit error without dispatching, and records
	// only DeliveryStatusSkipped (no sent record).
	_, err = send("act-3", "19:chan-1@thread.tacv2;messageid=300", "msg-3")
	require.ErrorIs(t, err, ErrRateLimited)
	require.Equal(t, 2, rig.temporalClient.dispatches())
	require.Contains(t, rig.logBuf.String(), "rate-limiting msteams activity")
	require.Equal(t, []DeliveryStatus{DeliveryStatusSent, DeliveryStatusSent, DeliveryStatusSkipped}, rig.deliveryStatuses())

	// A different conversation keeps its own budget.
	res4, err := send("act-4", "19:chan-2@thread.tacv2;messageid=100", "msg-4")
	require.NoError(t, err)
	require.NotNil(t, res4.Task)
	require.Equal(t, 3, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestPreservesConversationQuotaWhenInstanceLimitDenies(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 1, 0)
	ts := rig.now.Format(time.RFC3339Nano)
	body := fmt.Appendf(nil, `{"type":"message","id":"act-quota","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-idle","tenantId":"tenant-1"},"text":"hello"}`, ts)

	// Instance capacity is exhausted; conversation quota is not spent.
	_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.ErrorIs(t, err, ErrRateLimited)
	require.Equal(t, 0, rig.temporalClient.dispatches())
	require.Equal(t, []DeliveryStatus{DeliveryStatusSkipped}, rig.deliveryStatuses())

	// Restoring instance capacity without refilling conversation lets the activity dispatch.
	rig.instLimiter.setLimit(10)
	res2, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res2.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestOverlappingDeliveriesShareOneWorkflow(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	ts := rig.now.Format(time.RFC3339Nano)
	body := fmt.Appendf(nil, `{"type":"message","id":"act-overlap","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"overlap"}`, ts)

	rig.temporalClient.onExecuteStarted = make(chan struct{}, 2)
	rig.temporalClient.releaseExecute = make(chan struct{})

	type outcome struct {
		res *WebhookIngressResult
		err error
	}
	outcomes := make(chan outcome, 2)
	for range 2 {
		go func() {
			res, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
			outcomes <- outcome{res: res, err: err}
		}()
	}

	// Both deliveries reach Temporal under the same workflow id before either
	// is acknowledged.
	<-rig.temporalClient.onExecuteStarted
	<-rig.temporalClient.onExecuteStarted
	close(rig.temporalClient.releaseExecute)

	tasks := 0
	for range 2 {
		out := <-outcomes
		require.NoError(t, out.err)
		require.NotNil(t, out.res)
		if out.res.Task != nil {
			tasks++
		}
	}
	require.Equal(t, 1, tasks)
	require.Equal(t, 1, rig.temporalClient.dispatches())
	require.Len(t, rig.temporalClient.workflowIDs(), 1)
	require.ElementsMatch(t, []DeliveryStatus{DeliveryStatusSent, DeliveryStatusSkipped}, rig.deliveryStatuses())
}

func TestMSTeamsIngestRetryAfterTemporalFailureDispatchesOnce(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	ts := rig.now.Format(time.RFC3339Nano)
	body := fmt.Appendf(nil, `{"type":"message","id":"act-retry","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"retry"}`, ts)

	rig.temporalClient.setErr(errors.New("temporal unavailable"))
	_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.Error(t, err)
	require.Equal(t, 0, rig.temporalClient.dispatches())

	rig.temporalClient.setErr(nil)
	res, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())

	res, err = rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestUnconfirmedStartKeepsWorkflowIdentityAcrossDedupeWindow(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	ts := rig.now.Format(time.RFC3339Nano)
	body1 := fmt.Appendf(nil, `{"type":"message","id":"act-crash","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"unconfirmed"}`, ts)
	body2 := fmt.Appendf(nil, `{"type":"message","id":"act-crash-redelivery","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"unconfirmed"}`, ts)

	// Temporal accepts the start and the handler never records the outcome, as
	// when the process exits while waiting on the start response.
	accepted := make(chan struct{})
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	rig.temporalClient.hook = func(call int, workflowID string) error {
		if call != 0 {
			return nil
		}
		rig.temporalClient.accept(workflowID)
		close(accepted)
		<-hang
		return errors.New("process exited")
	}
	go func() {
		_, _ = rig.app.ingestWebhook(context.WithoutCancel(t.Context()), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body1, http.Header{})
	}()
	<-accepted
	require.Len(t, rig.temporalClient.workflowIDs(), 1)

	// An equivalent redelivery under a different activity id, inside the
	// freshness window, reuses the recorded workflow id.
	rig.now = rig.now.Add(4 * time.Minute)
	res, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body2, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Len(t, rig.temporalClient.workflowIDs(), 1)
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestLateFailureDoesNotRegressConfirmedDispatch(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	ts := rig.now.Format(time.RFC3339Nano)
	body := fmt.Appendf(nil, `{"type":"message","id":"act-late","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"late"}`, ts)

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	rig.temporalClient.hook = func(call int, _ string) error {
		if call != 0 {
			return nil
		}
		close(firstStarted)
		<-releaseFirst
		return errors.New("connection reset")
	}

	firstErr := make(chan error, 1)
	go func() {
		_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
		firstErr <- err
	}()
	<-firstStarted

	// A connector retry completes and records the dispatch while the first
	// attempt waits on Temporal.
	rig.now = rig.now.Add(31 * time.Second)
	res, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())

	close(releaseFirst)
	require.Error(t, <-firstErr)

	// The late failure leaves the confirmed dispatch in place: a further replay
	// is acknowledged without another Temporal start attempt.
	attempts := rig.temporalClient.startAttempts()
	res, err = rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res.Task)
	require.Equal(t, attempts, rig.temporalClient.startAttempts())
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestRateLimitedRetryReturnsRetryableError(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 1, 120)
	ts := rig.now.Format(time.RFC3339Nano)
	body := fmt.Appendf(nil, `{"type":"message","id":"act-quota-retry","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"quota retry"}`, ts)

	// The first attempt spends the only conversation token, then Temporal
	// rejects the start before accepting it.
	rig.temporalClient.setErr(errors.New("temporal unavailable"))
	_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.Error(t, err)

	// The connector retry finds the bucket empty and receives a retryable
	// rate-limit error rather than an acknowledgement.
	rig.temporalClient.setErr(nil)
	_, err = rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.ErrorIs(t, err, ErrRateLimited)
	require.Equal(t, 0, rig.temporalClient.dispatches())

	// Once the bucket refills, the retry dispatches.
	rig.convLimiter.setLimit(2)
	res, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
}

func TestMSTeamsIngestUncertainTemporalStartPreservesWorkflowIdentityAcrossActivityIDs(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 30, 120)
	ts := rig.now.Format(time.RFC3339Nano)
	body1 := fmt.Appendf(nil, `{"type":"message","id":"act-orig","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"uncertain"}`, ts)
	body2 := fmt.Appendf(nil, `{"type":"message","id":"act-redelivery","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"uncertain"}`, ts)

	// Temporal accepts the workflow start but the response fails with a transport error.
	rig.temporalClient.setAcceptThenErr(true, errors.New("connection reset"))
	_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body1, http.Header{})
	require.Error(t, err)
	require.Len(t, rig.temporalClient.workflowIDs(), 1)

	// Equivalent redelivery under a different activity id derives the same
	// workflow id, finds it started, and is acknowledged as a duplicate.
	rig.temporalClient.setAcceptThenErr(false, nil)
	res2, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body2, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res2.Task)
	require.Len(t, rig.temporalClient.workflowIDs(), 1)
	require.Equal(t, 1, rig.temporalClient.dispatches())

	// Subsequent replay of either id is acknowledged without dispatching.
	res3, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body1, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res3.Task)
	require.Len(t, rig.temporalClient.workflowIDs(), 1)
}

func TestMSTeamsIngestFailsClosedOnCacheAndLimiterErrors(t *testing.T) {
	t.Parallel()

	t.Run("cache read error", func(t *testing.T) {
		t.Parallel()

		rig := newMSTeamsTestRig(t, 30, 120)
		rig.cache.getErr = errors.New("redis down")
		ts := rig.now.Format(time.RFC3339Nano)
		body := fmt.Appendf(nil, `{"type":"message","id":"act-1","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, ts)

		_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
		require.Error(t, err)
		require.Equal(t, 0, rig.temporalClient.dispatches())
	})

	t.Run("limiter error", func(t *testing.T) {
		t.Parallel()

		rig := newMSTeamsTestRig(t, 30, 120)
		rig.convLimiter.err = errors.New("redis down")
		ts := rig.now.Format(time.RFC3339Nano)
		body := fmt.Appendf(nil, `{"type":"message","id":"act-1","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, ts)

		_, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, body, http.Header{})
		require.Error(t, err)
		require.Equal(t, 0, rig.temporalClient.dispatches())
	})
}

func TestMSTeamsIngestFilteredActivityDoesNotConsumeRateLimit(t *testing.T) {
	t.Parallel()

	rig := newMSTeamsTestRig(t, 1, 120)
	rig.instance.ConfigJson = []byte(`{"event_types":["message"]}`)
	ts := rig.now.Format(time.RFC3339Nano)

	// Reaction is filtered out and does not consume the conversation rate limit.
	reaction := fmt.Appendf(nil, `{"type":"messageReaction","id":"act-react","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"reactionsAdded":[{"type":"like"}]}`, ts)
	res1, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, reaction, http.Header{})
	require.NoError(t, err)
	require.Nil(t, res1.Task)
	require.Equal(t, 0, rig.temporalClient.dispatches())

	// Subsequent matching message retains the full conversation budget.
	msg := fmt.Appendf(nil, `{"type":"message","id":"act-msg","timestamp":%q,"serviceUrl":"https://smba.trafficmanager.net/teams/","from":{"id":"29:user-1"},"conversation":{"id":"19:conv-1","tenantId":"tenant-1"},"text":"hello"}`, ts)
	res2, err := rig.app.ingestWebhook(t.Context(), rig.instance, rig.def, rig.cfg, map[string]string{msteamsAppIDEnv: "app-1"}, msg, http.Header{})
	require.NoError(t, err)
	require.NotNil(t, res2.Task)
	require.Equal(t, 1, rig.temporalClient.dispatches())
}
