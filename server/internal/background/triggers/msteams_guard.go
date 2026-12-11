package triggers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"go.opentelemetry.io/otel/metric"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

const (
	// msteamsActivityMaxAge bounds how far a Microsoft Teams activity timestamp
	// may deviate from the current time (past or future). Five minutes
	// tolerates connector delivery delay and clock skew while bounding replay
	// well below the ~1 hour Bot Framework bearer token lifetime.
	msteamsActivityMaxAge = 5 * time.Minute

	// msteamsDedupeTTL is how long Microsoft Teams dispatch markers are
	// retained. Sixty-five minutes exceeds both the +/-5 minute freshness span
	// and the ~1 hour Bot Framework bearer token lifetime, covering activities
	// that omit a timestamp.
	msteamsDedupeTTL = 65 * time.Minute

	// msteamsDedupeKeyPrefix namespaces Microsoft Teams dispatch markers in the
	// shared cache.
	msteamsDedupeKeyPrefix = "trigger_msteams_activity:"

	// msteamsConversationLimiterName namespaces per-conversation Microsoft Teams
	// dispatch rate-limiter buckets in Redis.
	msteamsConversationLimiterName = "msteams-trigger-conversation"

	// msteamsInstanceLimiterName namespaces per-trigger-instance Microsoft Teams
	// aggregate dispatch rate-limiter buckets in Redis.
	msteamsInstanceLimiterName = "msteams-trigger-instance"

	// msteamsConversationDispatchesPerMinute caps dispatches per minute for a
	// single Microsoft Teams conversation. Thirty per minute accommodates active
	// channel discussions (messages, edits, and reactions) while bounding floods.
	msteamsConversationDispatchesPerMinute = 30

	// msteamsInstanceDispatchesPerMinute caps aggregate dispatches per minute
	// across all conversations on a single Microsoft Teams trigger instance,
	// accommodating several concurrent busy channels while bounding floods that
	// rotate synthetic conversation ids.
	msteamsInstanceDispatchesPerMinute = 120
)

// msteamsDispatchMarker records that Temporal holds a dispatch workflow for
// a canonical Microsoft Teams activity body.
type msteamsDispatchMarker struct {
	// EventID is the trigger EventID the dispatch workflow id derives from.
	EventID string `json:"event_id"`
}

type msteamsLimiter interface {
	Allow(ctx context.Context, key string) (ratelimit.Result, error)
}

type msteamsPeekableLimiter interface {
	msteamsLimiter
	Peek(ctx context.Context, key string) (ratelimit.Result, error)
}

type msteamsActivityGuard struct {
	// cache stores canonical activity body dispatch markers.
	cache cache.Cache

	// convLimiter bounds dispatches per Teams conversation.
	convLimiter msteamsLimiter

	// instanceLimiter bounds aggregate dispatches per Teams trigger instance.
	instanceLimiter msteamsLimiter

	// authenticator overrides the default Bot Framework OIDC verifier when set
	// by tests pointing at a local metadata and JWKS server.
	authenticator *botFrameworkAuthenticator

	// now returns the wall-clock time for freshness checks.
	now func() time.Time
}

type deferMSTeamsSentLogContextKey struct{}

func withDeferMSTeamsSentLog(ctx context.Context) context.Context {
	return context.WithValue(ctx, deferMSTeamsSentLogContextKey{}, true)
}

func deferMSTeamsSentLog(ctx context.Context) bool {
	deferred, _ := ctx.Value(deferMSTeamsSentLogContextKey{}).(bool)
	return deferred
}

type msteamsDeferSentDeliveryLogger struct {
	inner DeliveryLogger
}

func wrapMSTeamsDeliveryLogger(inner DeliveryLogger) DeliveryLogger {
	if inner == nil {
		return nil
	}
	return &msteamsDeferSentDeliveryLogger{inner: inner}
}

func (l *msteamsDeferSentDeliveryLogger) LogTriggerDelivery(
	ctx context.Context,
	instance triggerrepo.TriggerInstance,
	envelope EventEnvelope,
	status DeliveryStatus,
	reason string,
	err error,
) {
	if status == DeliveryStatusSent && deferMSTeamsSentLog(ctx) {
		return
	}
	l.inner.LogTriggerDelivery(ctx, instance, envelope, status, reason, err)
}

func newMSTeamsActivityGuard(cacheImpl cache.Cache) *msteamsActivityGuard {
	return &msteamsActivityGuard{
		cache:           cacheImpl,
		convLimiter:     nil,
		instanceLimiter: nil,
		authenticator:   nil,
		now:             time.Now,
	}
}

func (g *msteamsActivityGuard) currentTime() time.Time {
	if g != nil && g.now != nil {
		return g.now()
	}
	return time.Now()
}

// SetMSTeamsRateLimitStore configures the distributed per-conversation and
// per-instance dispatch rate limiters for Microsoft Teams triggers.
func (a *App) SetMSTeamsRateLimitStore(store ratelimit.Store, meterProvider metric.MeterProvider) {
	if a.msteamsGuard == nil {
		a.msteamsGuard = newMSTeamsActivityGuard(nil)
	}
	if store == nil {
		a.msteamsGuard.convLimiter = nil
		a.msteamsGuard.instanceLimiter = nil
		return
	}
	var opts []ratelimit.Option
	if meterProvider != nil {
		opts = append(opts, ratelimit.WithMetrics(meterProvider))
	}
	a.msteamsGuard.convLimiter = ratelimit.New(
		store,
		msteamsConversationLimiterName,
		ratelimit.PerMinute(msteamsConversationDispatchesPerMinute),
		opts...,
	)
	a.msteamsGuard.instanceLimiter = ratelimit.New(
		store,
		msteamsInstanceLimiterName,
		ratelimit.PerMinute(msteamsInstanceDispatchesPerMinute),
		opts...,
	)
}

// SetMSTeamsRateLimiters installs explicit per-conversation and per-instance
// dispatch rate limiters for Microsoft Teams triggers.
func (a *App) SetMSTeamsRateLimiters(convLimiter, instanceLimiter *ratelimit.Limiter) {
	if a.msteamsGuard == nil {
		a.msteamsGuard = newMSTeamsActivityGuard(nil)
	}
	a.msteamsGuard.convLimiter = convLimiter
	a.msteamsGuard.instanceLimiter = instanceLimiter
}

// SetMSTeamsOpenIDConfig overrides the Bot Framework OpenID metadata URL,
// expected issuer, and HTTP client used to verify Microsoft Teams bearer tokens
// on this App instance.
func (a *App) SetMSTeamsOpenIDConfig(metadataURL, issuer string, httpClient *guardian.HTTPClient) {
	if a.msteamsGuard == nil {
		a.msteamsGuard = newMSTeamsActivityGuard(nil)
	}
	auth := newBotFrameworkAuthenticator(metadataURL, issuer)
	if httpClient != nil {
		auth.clientFn = func() *guardian.HTTPClient { return httpClient }
	}
	if a.msteamsGuard.now != nil {
		auth.now = a.msteamsGuard.now
	}
	a.msteamsGuard.authenticator = auth
}

// SetMSTeamsClock sets the clock used for Microsoft Teams activity freshness
// and token validation checks on this App instance.
func (a *App) SetMSTeamsClock(now func() time.Time) {
	if a.msteamsGuard == nil {
		a.msteamsGuard = newMSTeamsActivityGuard(nil)
	}
	if now == nil {
		now = time.Now
	}
	a.msteamsGuard.now = now
	if a.msteamsGuard.authenticator != nil {
		a.msteamsGuard.authenticator.now = now
	}
}

func (a *App) withMSTeamsAuth(ctx context.Context) context.Context {
	if a.msteamsGuard == nil || a.msteamsGuard.authenticator == nil {
		return ctx
	}
	return withMSTeamsAuthenticator(ctx, a.msteamsGuard.authenticator)
}

func (a *App) ingestMSTeamsWebhook(
	ctx context.Context,
	instance triggerrepo.TriggerInstance,
	definition Definition,
	config Config,
	body []byte,
	headers http.Header,
) (*WebhookIngressResult, error) {
	result, err := definition.HandleWebhook(body, headers, config)
	if err != nil {
		return nil, fmt.Errorf("handle webhook: %w", err)
	}
	if result == nil {
		return nil, nil
	}
	if result.Event == nil {
		return result, nil
	}

	teamsEvent, ok := result.Event.Event.(msteamsTriggerEvent)
	if !ok {
		return nil, fmt.Errorf("expected msteamsTriggerEvent, got %T", result.Event.Event)
	}

	parsedTimestamp, hasTimestamp, fresh, err := parseMSTeamsTimestamp(teamsEvent.Timestamp, a.msteamsGuard.currentTime())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadRequest, err)
	}

	bodyDigest, err := msteamsBodyDigest(teamsEvent, parsedTimestamp, hasTimestamp)
	if err != nil {
		return nil, fmt.Errorf("digest msteams activity: %w", err)
	}

	result.Event.TriggerInstanceID = instance.ID.String()
	result.Event.DefinitionSlug = instance.DefinitionSlug
	workflowKey, bodyKeyed := msteamsWorkflowKey(teamsEvent.ActivityID, bodyDigest, hasTimestamp)
	result.Event.EventID = scopeWebhookEventID(result.Event.TriggerInstanceID, workflowKey, body)
	if result.Event.CorrelationID == "" {
		result.Event.CorrelationID = result.Event.EventID
	}

	if hasTimestamp && !fresh {
		a.logMSTeamsIgnored(ctx, instance, *result.Event, "ignoring stale msteams activity", "stale msteams activity")
		return &WebhookIngressResult{Response: nil, Event: nil, Task: nil}, nil
	}

	markerKey := msteamsBodyKey(instance.ID.String(), bodyDigest)
	dispatched, err := a.msteamsActivityDispatched(ctx, markerKey)
	if err != nil {
		return nil, err
	}
	if dispatched {
		a.logMSTeamsIgnored(ctx, instance, *result.Event, "ignoring replayed msteams activity", "duplicate msteams activity")
		return &WebhookIngressResult{Response: nil, Event: nil, Task: nil}, nil
	}

	if config == nil {
		if err := a.checkSavedConfig(ctx, instance, definition, *result.Event); err != nil {
			return nil, err
		}
	}

	task, err := a.ProcessEvent(withDeferMSTeamsSentLog(ctx), instance, *result.Event)
	if err != nil {
		return nil, fmt.Errorf("process event: %w", err)
	}
	if task == nil {
		return result, nil
	}

	allowed, err := a.allowMSTeamsDispatch(ctx, instance, *result.Event, teamsEvent)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, fmt.Errorf("%w: msteams dispatch rate limit exceeded", ErrRateLimited)
	}

	// Temporal arbitrates between overlapping and redelivered attempts: the
	// workflow id derives from task.EventID, and only the attempt whose start
	// creates the workflow records the delivery as sent.
	started, err := startMSTeamsDispatchWorkflow(ctx, a.temporalEnv, TriggerDispatchWorkflowInput{Task: *task})
	if err != nil {
		return nil, fmt.Errorf("execute trigger dispatch workflow: %w", err)
	}
	// An existing workflow proves this body was dispatched only when the
	// workflow id derives from the body digest. An id derived from the
	// activity id does not, so a reused id with a different body leaves that
	// body unmarked.
	if started || bodyKeyed {
		a.markMSTeamsActivityDispatched(ctx, markerKey, task.EventID)
	}
	if !started {
		a.logMSTeamsIgnored(ctx, instance, *result.Event, "ignoring replayed msteams activity", "duplicate msteams activity")
		return &WebhookIngressResult{Response: nil, Event: nil, Task: nil}, nil
	}

	if a.deliveryLogger != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, *result.Event, DeliveryStatusSent, "trigger event enqueued", nil)
	}

	result.Task = task
	return result, nil
}

// msteamsWorkflowKey selects the identity a Microsoft Teams dispatch workflow
// id derives from and reports whether it is the canonical body digest. A
// timestamped activity uses its canonical body digest, so equivalent
// deliveries under any activity id converge on one workflow. An activity
// without a timestamp uses its activity id when present, because identical
// lifecycle bodies without a timestamp can recur legitimately after the
// dispatch marker expires. The "body:" and "id:" prefixes keep vendor activity
// ids and body digests in disjoint namespaces.
func msteamsWorkflowKey(activityID, bodyDigest string, hasTimestamp bool) (string, bool) {
	if hasTimestamp || activityID == "" {
		return "body:" + bodyDigest, true
	}
	return "id:" + activityID, false
}

// parseMSTeamsTimestamp parses a Bot Framework ISO-8601 activity timestamp and
// reports whether it is present and falls within msteamsActivityMaxAge of now.
// Bot Framework marks timestamp optional on the Activity schema (lifecycle
// activities such as conversationUpdate and installationUpdate may omit it),
// so an empty timestamp returns hasTimestamp=false and skips only the
// freshness window. A non-empty unparseable timestamp returns an error.
func parseMSTeamsTimestamp(raw string, now time.Time) (time.Time, bool, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false, true, nil
	}
	ts, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		return time.Time{}, false, false, fmt.Errorf("invalid msteams activity timestamp: %w", err)
	}
	lower := now.Add(-msteamsActivityMaxAge)
	upper := now.Add(msteamsActivityMaxAge)
	return ts, true, !ts.Before(lower) && !ts.After(upper), nil
}

// msteamsBodyDigest returns a SHA-256 digest over the canonicalized Microsoft
// Teams trigger event with ActivityID cleared, ServiceURL trailing slashes
// stripped, and Timestamp normalized to UTC RFC3339Nano when present. Two
// deliveries that differ only in activity id, JSON formatting, or unparsed
// fields yield the same digest.
func msteamsBodyDigest(event msteamsTriggerEvent, parsedTimestamp time.Time, hasTimestamp bool) (string, error) {
	event.ActivityID = ""
	event.ServiceURL = strings.TrimRight(event.ServiceURL, "/")
	if hasTimestamp {
		event.Timestamp = parsedTimestamp.UTC().Format(time.RFC3339Nano)
	} else {
		event.Timestamp = ""
	}

	canonical, err := json.Marshal(event)
	if err != nil {
		return "", fmt.Errorf("marshal canonical msteams event: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func msteamsBodyKey(instanceID, bodyDigest string) string {
	return msteamsDedupeKeyPrefix + "body:" + instanceID + ":" + bodyDigest
}

// msteamsActivityDispatched reports whether a dispatch marker exists for
// the canonical activity body. Cache read errors fail closed.
func (a *App) msteamsActivityDispatched(ctx context.Context, key string) (bool, error) {
	if a.msteamsGuard == nil || a.msteamsGuard.cache == nil {
		return false, fmt.Errorf("msteams deduplication cache not configured")
	}
	var marker msteamsDispatchMarker
	err := a.msteamsGuard.cache.Get(ctx, key, &marker)
	switch {
	case errors.Is(err, redisCache.ErrCacheMiss):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read msteams deduplication key: %w", err)
	default:
		return true, nil
	}
}

// markMSTeamsActivityDispatched records the dispatch marker after Temporal
// holds the workflow. A write failure is logged: a later equivalent delivery
// reaches Temporal under the same workflow id and is recorded as a duplicate.
func (a *App) markMSTeamsActivityDispatched(ctx context.Context, key, eventID string) {
	writeCtx := context.WithoutCancel(ctx)
	marker := msteamsDispatchMarker{EventID: eventID}
	if err := a.msteamsGuard.cache.Set(writeCtx, key, marker, msteamsDedupeTTL); err != nil && a.logger != nil {
		a.logger.WarnContext(writeCtx, "record msteams dispatch marker", attr.SlogCacheKey(key), attr.SlogError(err))
	}
}

// startMSTeamsDispatchWorkflow starts the trigger dispatch workflow and
// reports whether this call created it. A workflow with the same id, running
// or closed within namespace retention, yields started=false.
func startMSTeamsDispatchWorkflow(ctx context.Context, temporalEnv *tenv.Environment, input TriggerDispatchWorkflowInput) (bool, error) {
	if temporalEnv == nil {
		return false, tenv.ErrNotConfigured
	}
	_, err := temporalEnv.Client().ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                                       triggerDispatchWorkflowID(input.Task.EventID),
		TaskQueue:                                string(temporalEnv.Queue()),
		WorkflowIDReusePolicy:                    enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}, "TriggerDispatchWorkflow", input)
	var alreadyStarted *serviceerror.WorkflowExecutionAlreadyStarted
	switch {
	case errors.As(err, &alreadyStarted):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("start trigger dispatch workflow: %w", err)
	default:
		return true, nil
	}
}

func (a *App) allowMSTeamsDispatch(ctx context.Context, instance triggerrepo.TriggerInstance, envelope EventEnvelope, event msteamsTriggerEvent) (bool, error) {
	if a.msteamsGuard == nil || a.msteamsGuard.convLimiter == nil {
		return false, fmt.Errorf("msteams conversation rate limiter not configured")
	}

	// Check instance capacity before debiting the conversation bucket so an
	// exhausted instance does not consume an idle conversation's quota.
	if peekable, ok := a.msteamsGuard.instanceLimiter.(msteamsPeekableLimiter); ok {
		res, err := peekable.Peek(ctx, instance.ID.String())
		if err != nil {
			return false, fmt.Errorf("peek msteams instance rate limit: %w", err)
		}
		if !res.Allowed {
			a.logMSTeamsIgnored(ctx, instance, envelope, "rate-limiting msteams activity", "trigger instance rate limit exceeded")
			return false, nil
		}
	}

	convKey := msteamsConversationRateKey(instance.ID.String(), event)
	res, err := a.msteamsGuard.convLimiter.Allow(ctx, convKey)
	if err != nil {
		return false, fmt.Errorf("check msteams conversation rate limit: %w", err)
	}
	if !res.Allowed {
		a.logMSTeamsIgnored(ctx, instance, envelope, "rate-limiting msteams activity", "conversation rate limit exceeded")
		return false, nil
	}

	if a.msteamsGuard.instanceLimiter != nil {
		res, err := a.msteamsGuard.instanceLimiter.Allow(ctx, instance.ID.String())
		if err != nil {
			return false, fmt.Errorf("check msteams instance rate limit: %w", err)
		}
		if !res.Allowed {
			a.logMSTeamsIgnored(ctx, instance, envelope, "rate-limiting msteams activity", "trigger instance rate limit exceeded")
			return false, nil
		}
	}

	return true, nil
}

func msteamsConversationRateKey(instanceID string, event msteamsTriggerEvent) string {
	convID := strings.TrimSpace(event.ConversationID)
	if convID != "" {
		// Channel threads append ";messageid=<root>" to the channel id. Key the
		// bucket on the base conversation id so varying the suffix cannot mint
		// unlimited buckets for the same channel.
		if idx := strings.Index(strings.ToLower(convID), ";messageid="); idx > 0 {
			convID = convID[:idx]
		}
		return instanceID + ":" + convID
	}
	if tenantID := strings.TrimSpace(event.TenantID); tenantID != "" {
		return instanceID + ":tenant:" + tenantID
	}
	return instanceID + ":default"
}

func (a *App) logMSTeamsIgnored(ctx context.Context, instance triggerrepo.TriggerInstance, envelope EventEnvelope, message, deliveryReason string) {
	if a.logger != nil {
		a.logger.InfoContext(ctx, message,
			attr.SlogTriggerDefinitionSlug(instance.DefinitionSlug),
			attr.SlogTriggerInstanceID(instance.ID.String()),
			attr.SlogTriggerEventID(envelope.EventID),
			attr.SlogTriggerCorrelationID(envelope.CorrelationID),
		)
	}
	if a.deliveryLogger != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusSkipped, deliveryReason, nil)
	}
}
