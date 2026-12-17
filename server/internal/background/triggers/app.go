package triggers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"

	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	slackclient "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	TargetKindAssistant = "assistant"
	TargetKindNoop      = "noop"
	StatusActive        = "active"
	StatusPaused        = "paused"
	// StatusSuspended is terminal: restoration requires a new trigger identity.
	StatusSuspended = "suspended"
	StatusFired     = "fired"
	StatusCancelled = "cancelled"

	DefinitionSlugSlack     = "slack"
	DefinitionSlugMSTeams   = "msteams"
	DefinitionSlugLinear    = "linear"
	DefinitionSlugGithub    = "github"
	DefinitionSlugCron      = "cron"
	DefinitionSlugWake      = "wake"
	DefinitionSlugDashboard = "dashboard"

	// DefinitionSlugSpeakeasySlack routes mentions and direct messages sent to
	// the Speakeasy Slack app to a project's managed assistant. Its instances
	// are system-managed and have no environment: the bot token comes from the
	// organization's Slack workspace connection.
	DefinitionSlugSpeakeasySlack = "speakeasy_slack"
)

var (
	ErrBadRequest = errors.New("trigger bad request")
	ErrAuthFailed = errors.New("trigger webhook authentication failed")

	// ErrRateLimited reports that a webhook delivery exceeded a dispatch rate
	// limit and was not dispatched; the sender may retry it.
	ErrRateLimited = errors.New("trigger webhook rate limit exceeded")

	// ErrTargetUnavailable reports that this deployment cannot run the
	// trigger's target kind, so the trigger is refused rather than stored.
	ErrTargetUnavailable = errors.New("trigger target is not available on this deployment")
)

// errSavedTriggerConfigInvalid reports a webhook delivery whose saved trigger
// config fails validation. It carries no decode diagnostic, which can contain
// tenant-authored filter source.
var errSavedTriggerConfigInvalid = errors.New("saved trigger config is invalid")

type DeliveryStatus string

const (
	DeliveryStatusFailed  DeliveryStatus = "failed"
	DeliveryStatusSent    DeliveryStatus = "sent"
	DeliveryStatusSkipped DeliveryStatus = "skipped"
)

type EnvironmentLoader interface {
	Load(context.Context, uuid.UUID, toolconfig.SlugOrID) (map[string]string, error)
}

// SlackAppAuthClientLoader validates and decrypts a slack_app typed auth client
// referenced by a Slack trigger instance.
type SlackAppAuthClientLoader interface {
	ValidateSlackAppAuthClient(ctx context.Context, organizationID string, projectID uuid.UUID, authClientID uuid.UUID) error
	LoadSlackAppCredentials(ctx context.Context, organizationID string, projectID uuid.UUID, authClientID uuid.UUID) (map[string]string, error)
}

type DeliveryLogger interface {
	LogTriggerDelivery(context.Context, triggerrepo.TriggerInstance, EventEnvelope, DeliveryStatus, string, error)
}

type Dispatcher interface {
	Kind() string
	Dispatch(context.Context, Task) error
}

// TargetAvailabilityReporter is implemented by dispatchers whose target kind
// a deployment can turn off. Create and Update refuse triggers for a target
// kind whose dispatcher reports it unavailable.
type TargetAvailabilityReporter interface {
	TargetAvailable() bool
}

type TriggerDeliveryLog struct {
	Timestamp  time.Time
	Instance   triggerrepo.TriggerInstance
	Attributes map[attr.Key]any
}

type triggerDeliveryLogger struct {
	write func(context.Context, TriggerDeliveryLog)
}

func NewTriggerDeliveryLogger(write func(context.Context, TriggerDeliveryLog)) DeliveryLogger {
	return &triggerDeliveryLogger{write: write}
}

func (l *triggerDeliveryLogger) LogTriggerDelivery(
	ctx context.Context,
	instance triggerrepo.TriggerInstance,
	envelope EventEnvelope,
	status DeliveryStatus,
	reason string,
	err error,
) {
	if l == nil || l.write == nil {
		return
	}

	body := fmt.Sprintf("trigger event %s", status)
	if reason != "" {
		body += ": " + reason
	}

	attributes := map[attr.Key]any{
		attr.TriggerDefinitionSlugKey: instance.DefinitionSlug,
		attr.TriggerInstanceIDKey:     instance.ID.String(),
		attr.TriggerEventIDKey:        envelope.EventID,
		attr.TriggerCorrelationIDKey:  envelope.CorrelationID,
		attr.TriggerDeliveryStatusKey: string(status),
		attr.TriggerTargetKindKey:     instance.TargetKind,
		attr.TriggerTargetRefKey:      instance.TargetRef,
		attr.LogBodyKey:               body,
		attr.LogSeverityKey:           conv.Ternary(status == DeliveryStatusFailed, "ERROR", "INFO"),
	}
	if reason != "" {
		attributes[attr.ReasonKey] = reason
	}
	if instance.EnvironmentID.Valid {
		attributes[attr.EnvironmentIDKey] = instance.EnvironmentID.UUID.String()
	}
	if err != nil {
		attributes[attr.ErrorMessageKey] = err.Error()
	}
	// telemetry.HTTPLogAttributes.RecordTraceContext is off-limits here (import
	// cycle through platformtools), so stamp the trace context directly.
	if spanCtx := trace.SpanContextFromContext(ctx); spanCtx.IsValid() {
		attributes[attr.TraceIDKey] = spanCtx.TraceID().String()
		attributes[attr.SpanIDKey] = spanCtx.SpanID().String()
	}

	l.write(ctx, TriggerDeliveryLog{
		Timestamp:  conv.Default(envelope.ReceivedAt, time.Now().UTC()),
		Attributes: attributes,
		Instance:   instance,
	})
}

type App struct {
	identities     AssistantIdentityLifecycle
	msteamsGuard   *msteamsActivityGuard
	logger         *slog.Logger
	db             *pgxpool.Pool
	repo           *triggerrepo.Queries
	envLoader      EnvironmentLoader
	deliveryLogger DeliveryLogger
	temporalEnv    *tenv.Environment
	serverURL      *url.URL
	siteURL        *url.URL
	// platformHosts are the extra first-party hosts (keys of
	// customdomains.ParsePlatformHosts) that also serve the dashboard.
	platformHosts map[string]string
	dispatchers   map[string]Dispatcher
	audit         *audit.Logger
	slackClient   *slackclient.SlackClient

	// speakeasySlackTokens resolves the Speakeasy Slack app's bot token for
	// speakeasy_slack instances. Nil leaves those instances without Slack
	// access, which only costs the loading indicator and thread backfill.
	speakeasySlackTokens SpeakeasySlackTokens

	// slackAppAuthClients resolves signing secrets and bot tokens for Slack
	// trigger instances bound to a slack_app typed auth client.
	slackAppAuthClients SlackAppAuthClientLoader

	// cache stores webhook delivery deduplication claims across requests.
	cache cache.Cache

	slackBotIdentities cache.TypedCacheObject[slackBotIdentity]
}

// webhookDeliveryDedupeKeyPrefix namespaces webhook delivery deduplication
// entries in the shared cache.
const webhookDeliveryDedupeKeyPrefix = "trigger_webhook_delivery:"

// webhookDeliveryDedupeTTLs holds the deduplication window for webhook
// providers whose signature carries no freshness bound. GitHub signs only the
// body and retains deliveries for redelivery for 30 days; 31 days covers that
// window with headroom. Providers with a signed timestamp (Slack, Linear) or a
// short-lived bearer token (Microsoft Teams) bound the replay window at
// authentication and rely on the dispatch workflow id for deduplication.
var webhookDeliveryDedupeTTLs = map[string]time.Duration{
	DefinitionSlugGithub: 31 * 24 * time.Hour,
}

type skipSentDeliveryLogContextKey struct{}

func withSkipSentDeliveryLog(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipSentDeliveryLogContextKey{}, true)
}

func skipSentDeliveryLog(ctx context.Context) bool {
	skip, _ := ctx.Value(skipSentDeliveryLogContextKey{}).(bool)
	return skip
}

// SetSlackAppAuthClientLoader wires the slack_app typed auth client loader for
// Slack trigger instances that reference an auth client instead of an
// environment.
func (a *App) SetSlackAppAuthClientLoader(loader SlackAppAuthClientLoader) {
	a.slackAppAuthClients = loader
}

// InstanceDBHook runs inside the transaction that mutates a trigger instance,
// after the primary repo write succeeds and before commit. Returning an error
// rolls the entire mutation back.
type InstanceDBHook func(ctx context.Context, dbtx pgx.Tx, instance triggerrepo.TriggerInstance) error

type CreateParams struct {
	OrganizationID string
	ProjectID      uuid.UUID
	DefinitionSlug string
	Name           string
	EnvironmentID  uuid.NullUUID
	AuthClientID   uuid.NullUUID
	TargetKind     string
	TargetRef      string
	TargetDisplay  string
	Config         map[string]any
	Status         string
}

type UpdateParams struct {
	ID             uuid.UUID
	OrganizationID string
	ProjectID      uuid.UUID
	DefinitionSlug string
	Name           string
	EnvironmentID  uuid.NullUUID
	AuthClientID   uuid.NullUUID
	TargetKind     string
	TargetRef      string
	TargetDisplay  string
	Config         map[string]any
	Status         string
	// BeforeUpdate runs inside the update transaction after the trigger row is
	// locked and before UpdateTriggerInstance writes. Returning an error rolls
	// the update back.
	BeforeUpdate func(ctx context.Context, dbtx pgx.Tx, existing triggerrepo.TriggerInstance) error
}

type ProcessScheduledInput struct {
	TriggerInstanceID string
	FiredAt           string
}

func NewApp(
	logger *slog.Logger,
	db *pgxpool.Pool,
	temporalEnv *tenv.Environment,
	envLoader EnvironmentLoader,
	deliveryLogger DeliveryLogger,
	auditLogger *audit.Logger,
	serverURL *url.URL,
	siteURL *url.URL,
	platformHosts map[string]string,
	slackClient *slackclient.SlackClient,
	cacheImpl cache.Cache,
	identities AssistantIdentityLifecycle,
	dispatchers ...Dispatcher,
) *App {
	logger = logger.With(attr.SlogComponent("background_triggers"))

	dispatcherMap := make(map[string]Dispatcher, len(dispatchers))
	for _, dispatcher := range dispatchers {
		dispatcherMap[dispatcher.Kind()] = dispatcher
	}

	return &App{
		identities:     identities,
		msteamsGuard:   newMSTeamsActivityGuard(cacheImpl),
		logger:         logger,
		db:             db,
		repo:           triggerrepo.New(db),
		envLoader:      envLoader,
		deliveryLogger: wrapMSTeamsDeliveryLogger(deliveryLogger),
		temporalEnv:    temporalEnv,
		serverURL:      serverURL,
		siteURL:        siteURL,
		platformHosts:  platformHosts,
		dispatchers:    dispatcherMap,
		audit:          auditLogger,
		slackClient:    slackClient,

		speakeasySlackTokens: nil,
		slackAppAuthClients:  nil,
		cache:                cacheImpl,
		slackBotIdentities:   cache.NewTypedObjectCache[slackBotIdentity](logger.With(attr.SlogCacheNamespace("slack_bot_identity")), cacheImpl, cache.SuffixNone),
	}
}

func (a *App) ListDefinitions() []Definition {
	return List()
}

func (a *App) ListInstances(ctx context.Context, projectID uuid.UUID) ([]triggerrepo.TriggerInstance, error) {
	items, err := a.repo.ListTriggerInstances(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list trigger instances: %w", err)
	}
	return items, nil
}

func (a *App) GetInstance(ctx context.Context, projectID uuid.UUID, id uuid.UUID) (triggerrepo.TriggerInstance, error) {
	item, err := a.repo.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{
		ID:        id,
		ProjectID: projectID,
	})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("get trigger instance: %w", err)
	}
	return item, nil
}

func (a *App) Create(ctx context.Context, params CreateParams, hooks ...InstanceDBHook) (triggerrepo.TriggerInstance, error) {
	if params.DefinitionSlug == DefinitionSlugWake {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: wake triggers must use CreateWakeInstance", ErrBadRequest)
	}
	if err := ValidateTargetKind(params.TargetKind); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: %w", ErrBadRequest, err)
	}
	if err := a.requireTargetAvailable(params.TargetKind); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}
	if params.Config == nil {
		params.Config = map[string]any{}
	}

	definition, config, err := a.validateInstance(ctx, params.OrganizationID, params.ProjectID, nullUUIDToUUID(params.EnvironmentID), nullUUIDToUUID(params.AuthClientID), params.DefinitionSlug, params.Config)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: validate trigger instance: %w", ErrBadRequest, err)
	}
	if definition.Kind == KindDirect {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: %q triggers are system-managed and cannot be created directly", ErrBadRequest, params.DefinitionSlug)
	}
	if err := requireChangedCronInterval(definition, config, ""); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	targetRef, err := canonicalTargetRef(params.TargetKind, params.TargetRef)
	if err != nil {
		return triggerrepo.TriggerInstance{}, err
	}
	params.TargetRef = targetRef

	configJSON, err := marshalConfigJSON(params.Config)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("marshal trigger config: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, triggerAdmissionTimeout)
	defer cancel()
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("begin trigger create transaction: %w", err)
	}
	defer rollbackTriggerAdmission(ctx, tx)

	if err := lockTriggerOrganizationTx(ctx, tx, params.OrganizationID, params.ProjectID); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	if err := requireTriggerCapacity(ctx, tx, params.ProjectID); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	// Share-lock the target before checking it, and hold the lock until
	// commit, so a concurrent assistant delete either wins before the check
	// or sees this trigger when it cleans up.
	if err := a.identities.LockTarget(ctx, tx, params.ProjectID, params.TargetKind, params.TargetRef); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("lock trigger target: %w", err)
	}
	if err := requireAssistantTargetInProject(ctx, tx, params.ProjectID, params.TargetKind, params.TargetRef); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	item, err := triggerrepo.New(tx).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: params.OrganizationID,
		ProjectID:      params.ProjectID,
		DefinitionSlug: params.DefinitionSlug,
		Name:           params.Name,
		EnvironmentID:  params.EnvironmentID,
		AuthClientID:   params.AuthClientID,
		TargetKind:     params.TargetKind,
		TargetRef:      params.TargetRef,
		TargetDisplay:  params.TargetDisplay,
		ConfigJson:     configJSON,
		Status:         params.Status,
	})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("create trigger instance: %w", err)
	}

	if err := a.identities.BindRootTrigger(ctx, tx, item.ProjectID, item.ID); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("bind trigger workload identity: %w", err)
	}

	for _, hook := range hooks {
		if err := hook(ctx, tx, item); err != nil {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("trigger create hook: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("commit trigger create transaction: %w", err)
	}

	if err := a.reconcileSchedule(ctx, item); err != nil {
		cleanupErr := a.compensateCreate(ctx, item)
		return triggerrepo.TriggerInstance{}, errors.Join(err, cleanupErr)
	}

	return item, nil
}

func (a *App) Update(ctx context.Context, params UpdateParams, hooks ...InstanceDBHook) (triggerrepo.TriggerInstance, error) {
	if params.DefinitionSlug == DefinitionSlugWake {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: wake triggers are not updatable", ErrBadRequest)
	}
	if err := ValidateTargetKind(params.TargetKind); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: %w", ErrBadRequest, err)
	}
	if err := a.requireTargetAvailable(params.TargetKind); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}
	if params.Config == nil {
		params.Config = map[string]any{}
	}

	definition, config, err := a.validateInstance(ctx, params.OrganizationID, params.ProjectID, nullUUIDToUUID(params.EnvironmentID), nullUUIDToUUID(params.AuthClientID), params.DefinitionSlug, params.Config)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: validate trigger instance: %w", ErrBadRequest, err)
	}
	if definition.Kind == KindDirect {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: %q triggers are system-managed and cannot be updated directly", ErrBadRequest, params.DefinitionSlug)
	}

	targetRef, err := canonicalTargetRef(params.TargetKind, params.TargetRef)
	if err != nil {
		return triggerrepo.TriggerInstance{}, err
	}
	params.TargetRef = targetRef

	configJSON, err := marshalConfigJSON(params.Config)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("marshal trigger config: %w", err)
	}

	tx, err := a.db.Begin(ctx)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("begin trigger update transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	if err := a.identities.LockTarget(ctx, tx, params.ProjectID, params.TargetKind, params.TargetRef); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("lock trigger target: %w", err)
	}
	if err := requireAssistantTargetInProject(ctx, tx, params.ProjectID, params.TargetKind, params.TargetRef); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}
	existing, err := triggerrepo.New(tx).GetTriggerInstanceByIDForUpdate(ctx, triggerrepo.GetTriggerInstanceByIDForUpdateParams{ID: params.ID, ProjectID: params.ProjectID})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("lock trigger before update: %w", err)
	}
	if existing.Status == StatusSuspended {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: suspended triggers must be recreated", ErrBadRequest)
	}
	if existing.DefinitionSlug != params.DefinitionSlug {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("trigger %s is %q, expected %q", existing.ID.String(), existing.DefinitionSlug, params.DefinitionSlug)
	}
	if err := requireChangedCronInterval(definition, config, storedCronSchedule(existing.ConfigJson)); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}
	// Keep a legacy non-canonical spelling of the same assistant, because
	// Slack thread routes are keyed by the exact stored target_ref.
	if sameAssistantTarget(existing.TargetKind, existing.TargetRef, params.TargetKind, params.TargetRef) {
		params.TargetRef = existing.TargetRef
	}
	if params.BeforeUpdate != nil {
		if err := params.BeforeUpdate(ctx, tx, existing); err != nil {
			return triggerrepo.TriggerInstance{}, err
		}
	}

	item, err := triggerrepo.New(tx).UpdateTriggerInstance(ctx, triggerrepo.UpdateTriggerInstanceParams{
		Name:                conv.ToPGText(params.Name),
		UpdateEnvironmentID: true,
		EnvironmentID:       params.EnvironmentID,
		UpdateAuthClientID:  true,
		AuthClientID:        params.AuthClientID,
		TargetKind:          conv.ToPGText(params.TargetKind),
		TargetRef:           conv.ToPGText(params.TargetRef),
		TargetDisplay:       conv.ToPGText(params.TargetDisplay),
		ConfigJson:          configJSON,
		Status:              conv.ToPGText(params.Status),
		ID:                  params.ID,
		ProjectID:           params.ProjectID,
	})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("update trigger instance: %w", err)
	}

	if existing.TargetKind != item.TargetKind || existing.TargetRef != item.TargetRef {
		if err := a.identities.RetargetRootTrigger(ctx, tx, item.ProjectID, item.ID); err != nil {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("rebind trigger workload identity: %w", err)
		}
	}

	for _, hook := range hooks {
		if err := hook(ctx, tx, item); err != nil {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("trigger update hook: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("commit trigger update transaction: %w", err)
	}

	if err := a.reconcileSchedule(ctx, item); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	return item, nil
}

func (a *App) Delete(ctx context.Context, projectID uuid.UUID, id uuid.UUID, hooks ...InstanceDBHook) error {
	item, err := a.deleteInstance(ctx, projectID, id, hooks...)
	if err != nil {
		return err
	}
	return a.deleteSchedule(ctx, item)
}

// compensateCreate retains binding history even when external scheduling fails.
// A cancelled request must not prevent revocation of the committed identity.
func (a *App) compensateCreate(ctx context.Context, item triggerrepo.TriggerInstance) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := a.deleteInstanceWithPolicy(cleanupCtx, item.ProjectID, item.ID, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("compensate trigger creation: %w", err)
	}
	return nil
}

func (a *App) deleteInstance(ctx context.Context, projectID uuid.UUID, id uuid.UUID, hooks ...InstanceDBHook) (triggerrepo.TriggerInstance, error) {
	return a.deleteInstanceWithPolicy(ctx, projectID, id, false, hooks...)
}

func (a *App) deleteInstanceWithPolicy(ctx context.Context, projectID uuid.UUID, id uuid.UUID, preserveSuspended bool, hooks ...InstanceDBHook) (triggerrepo.TriggerInstance, error) {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("begin trigger delete transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	existing, err := triggerrepo.New(tx).GetTriggerInstanceByIDForUpdate(ctx, triggerrepo.GetTriggerInstanceByIDForUpdateParams{ID: id, ProjectID: projectID})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("lock trigger before deletion: %w", err)
	}
	// Compensation must not erase configuration retained by a concurrent disable.
	if preserveSuspended && existing.Status == StatusSuspended {
		return existing, nil
	}
	if err := a.identities.TombstoneTrigger(ctx, tx, existing.ProjectID, existing.ID); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("withdraw trigger workload identity: %w", err)
	}

	item, err := triggerrepo.New(tx).DeleteTriggerInstance(ctx, triggerrepo.DeleteTriggerInstanceParams{
		ID:        id,
		ProjectID: projectID,
	})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("delete trigger instance: %w", err)
	}

	for _, hook := range hooks {
		if err := hook(ctx, tx, item); err != nil {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("trigger delete hook: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("commit trigger delete transaction: %w", err)
	}

	return item, nil
}

func (a *App) SetStatus(ctx context.Context, projectID uuid.UUID, id uuid.UUID, status string, hooks ...InstanceDBHook) (triggerrepo.TriggerInstance, error) {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("begin trigger set-status transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	existing, err := triggerrepo.New(tx).GetTriggerInstanceByIDForUpdate(ctx, triggerrepo.GetTriggerInstanceByIDForUpdateParams{ID: id, ProjectID: projectID})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("lock trigger before status update: %w", err)
	}
	if existing.Status == StatusSuspended {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: suspended triggers must be recreated", ErrBadRequest)
	}

	item, err := triggerrepo.New(tx).SetTriggerInstanceStatus(ctx, triggerrepo.SetTriggerInstanceStatusParams{
		Status:    status,
		ID:        id,
		ProjectID: projectID,
	})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("set trigger status: %w", err)
	}
	// A wake is one-shot: it moves only from active to fired or cancelled,
	// through its own workflow and CancelWakeInstance. Pausing or resuming one
	// would leave a status its workflow does not track and would move it in or
	// out of the project trigger count without a capacity check.
	if item.DefinitionSlug == DefinitionSlugWake {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: wake triggers cannot be paused or resumed; cancel the wake instead", ErrBadRequest)
	}
	// Resuming would recreate the trigger's schedule for a target that can
	// never run; pausing stays allowed so it can be wound down.
	if status == StatusActive {
		if err := a.requireTargetAvailable(item.TargetKind); err != nil {
			return triggerrepo.TriggerInstance{}, err
		}
		// A legacy row can target an assistant outside its project or one
		// that was deleted. Dispatch would drop its events, so refuse to
		// report it active. This is a plain read, so lock order is unchanged.
		if err := requireAssistantTargetInProject(ctx, tx, item.ProjectID, item.TargetKind, item.TargetRef); err != nil {
			return triggerrepo.TriggerInstance{}, err
		}
	}

	for _, hook := range hooks {
		if err := hook(ctx, tx, item); err != nil {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("trigger set-status hook: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("commit trigger set-status transaction: %w", err)
	}

	rawConfig, err := configJSONToMap(item.ConfigJson)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("decode trigger config: %w", err)
	}
	if _, _, err := a.validateInstance(ctx, item.OrganizationID, item.ProjectID, nullUUIDToUUID(item.EnvironmentID), nullUUIDToUUID(item.AuthClientID), item.DefinitionSlug, rawConfig); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: validate trigger instance: %w", ErrBadRequest, err)
	}
	if err := a.reconcileSchedule(ctx, item); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	return item, nil
}

// CreateWakeInstanceParams configures a one-shot self-wake for an assistant
// thread. CorrelationID must match the originating thread's correlation ID so
// the firing event lands on the same `assistant_threads` row.
type CreateWakeInstanceParams struct {
	OrganizationID string
	ProjectID      uuid.UUID
	Name           string
	AssistantID    uuid.UUID
	TargetDisplay  string
	FireAt         time.Time
	Note           *string
	CorrelationID  string
}

func (a *App) CreateWakeInstance(ctx context.Context, params CreateWakeInstanceParams, hooks ...InstanceDBHook) (triggerrepo.TriggerInstance, error) {
	if params.AssistantID == uuid.Nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: assistant_id is required", ErrBadRequest)
	}
	if err := a.requireTargetAvailable(TargetKindAssistant); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}
	if strings.TrimSpace(params.CorrelationID) == "" {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: correlation_id is required", ErrBadRequest)
	}

	if err := ValidateWakeFireAt(params.FireAt, time.Now().UTC()); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: %w", ErrBadRequest, err)
	}

	ctx, cancel := context.WithTimeout(ctx, triggerAdmissionTimeout)
	defer cancel()
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("begin wake create transaction: %w", err)
	}
	defer rollbackTriggerAdmission(ctx, tx)

	if err := lockTriggerOrganizationTx(ctx, tx, params.OrganizationID, params.ProjectID); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	if err := requireTriggerCapacity(ctx, tx, params.ProjectID); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	assistants := assistantrepo.New(tx)
	if err := assistants.AcquireAssistantAdvisoryLock(ctx, params.AssistantID.String()); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("lock wake assistant authority: %w", err)
	}

	owner, err := assistants.GetAssistant(ctx, assistantrepo.GetAssistantParams{ProjectID: params.ProjectID, AssistantID: params.AssistantID})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("resolve wake owner: %w", err)
	}
	if owner.OrganizationID != params.OrganizationID {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: wake organization mismatch", ErrBadRequest)
	}
	if owner.Status != "active" {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: wake assistant is not active", ErrBadRequest)
	}
	if err := validateWakeRuntimeAuthority(ctx, tx, params); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}
	userID := owner.CreatedByUserID.String
	credential, hasCredential := contextvalues.PrincipalCredentialAuthorization(ctx)
	if auth, ok := contextvalues.GetAuthContext(ctx); ok && auth != nil {
		if auth.ActiveOrganizationID != params.OrganizationID {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: wake requester organization mismatch", ErrBadRequest)
		}
		switch {
		case hasCredential:
			userID = credential.AuthorizerUserID
		case auth.UserID != "":
			userID = auth.UserID
		}
	}

	configMap := map[string]any{
		"fire_at":        params.FireAt.UTC().Format(time.RFC3339Nano),
		"correlation_id": params.CorrelationID,
	}
	// A wake scheduled under a principal credential acts for the credential's
	// authorizing user. One with no authorizing user, such as a workload,
	// records no requester and later runs the same way.
	if !hasCredential || userID != "" {
		if userID == "" {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: wake requester is unavailable", ErrBadRequest)
		}
		configMap["requester_user_id"] = userID
		configMap["identity_version"] = 1
	}
	if params.Note != nil {
		configMap["note"] = *params.Note
	}

	if _, _, err := a.validateInstance(ctx, params.OrganizationID, params.ProjectID, uuid.Nil, uuid.Nil, DefinitionSlugWake, configMap); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: validate wake config: %w", ErrBadRequest, err)
	}

	configJSON, err := marshalConfigJSON(configMap)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("marshal wake config: %w", err)
	}

	item, err := triggerrepo.New(tx).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: params.OrganizationID,
		ProjectID:      params.ProjectID,
		DefinitionSlug: DefinitionSlugWake,
		Name:           params.Name,
		EnvironmentID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		AuthClientID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TargetKind:     TargetKindAssistant,
		TargetRef:      params.AssistantID.String(),
		TargetDisplay:  params.TargetDisplay,
		ConfigJson:     configJSON,
		Status:         StatusActive,
	})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("create wake instance: %w", err)
	}

	for _, hook := range hooks {
		if err := hook(ctx, tx, item); err != nil {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("wake create hook: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("commit wake create transaction: %w", err)
	}

	if err := a.reconcileSchedule(ctx, item); err != nil {
		// Roll back the DB row so the caller can retry cleanly. The audit
		// log entry stays — it records the attempt regardless of outcome.
		cleanupErr := a.compensateCreate(ctx, item)
		return triggerrepo.TriggerInstance{}, errors.Join(fmt.Errorf("start wake workflow: %w", err), cleanupErr)
	}

	return item, nil
}

// CancelWakeInstance flips an active wake to 'cancelled' and cancels its
// pending workflow. Idempotent for already-cancelled or already-fired wakes.
func (a *App) CancelWakeInstance(ctx context.Context, projectID uuid.UUID, instanceID uuid.UUID, hooks ...InstanceDBHook) (triggerrepo.TriggerInstance, error) {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("begin wake cancel transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	triggers := triggerrepo.New(tx)
	existing, err := triggers.GetTriggerInstanceByIDForUpdate(ctx, triggerrepo.GetTriggerInstanceByIDForUpdateParams{
		ID:        instanceID,
		ProjectID: projectID,
	})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("lock wake for cancellation: %w", err)
	}
	if existing.DefinitionSlug != DefinitionSlugWake {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("%w: not a wake trigger", ErrBadRequest)
	}
	if existing.Status != StatusActive {
		if existing.Status == StatusCancelled {
			// Local cancellation may have committed before the remote call failed.
			// Release the row lock and retry only the idempotent remote effect.
			if err := tx.Commit(ctx); err != nil {
				return triggerrepo.TriggerInstance{}, fmt.Errorf("commit repeated wake cancellation: %w", err)
			}
			if err := CancelTriggerWakeWorkflow(ctx, a.temporalEnv, instanceID); err != nil {
				return triggerrepo.TriggerInstance{}, err
			}
		}
		return existing, nil
	}

	item, err := triggers.SetTriggerInstanceStatus(ctx, triggerrepo.SetTriggerInstanceStatusParams{
		Status:    StatusCancelled,
		ID:        instanceID,
		ProjectID: projectID,
	})
	if err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("cancel wake instance: %w", err)
	}

	for _, hook := range hooks {
		if err := hook(ctx, tx, item); err != nil {
			return triggerrepo.TriggerInstance{}, fmt.Errorf("wake cancel hook: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return triggerrepo.TriggerInstance{}, fmt.Errorf("commit wake cancel transaction: %w", err)
	}

	if err := CancelTriggerWakeWorkflow(ctx, a.temporalEnv, instanceID); err != nil {
		return triggerrepo.TriggerInstance{}, err
	}

	return item, nil
}

// cancelDroppedWake moves an active wake whose fire was dropped to
// 'cancelled' and records wake:cancelled by the system, so it neither counts
// as pending work nor reads as fired. A wake that already left 'active' is
// left alone.
func (a *App) cancelDroppedWake(ctx context.Context, id uuid.UUID) error {
	// A scheduled fire has no request behind it.
	ctx = contextvalues.SetActingSurface(ctx, string(audit.SurfaceSystem))

	tx, err := a.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin cancel dropped wake transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	item, err := triggerrepo.New(tx).SetTriggerInstanceStatusByID(ctx, triggerrepo.SetTriggerInstanceStatusByIDParams{
		Status:         StatusCancelled,
		ID:             id,
		ExpectedStatus: StatusActive,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cancel dropped wake: %w", err)
	}

	if a.audit != nil {
		correlationID, fireAt := WakeConfigFields(item.ConfigJson)
		if err := a.audit.LogWakeCancelled(ctx, tx, audit.LogWakeEvent{
			OrganizationID:     item.OrganizationID,
			ProjectID:          item.ProjectID,
			Actor:              urn.NewPrincipal(urn.PrincipalTypeUser, "system"),
			ActorDisplayName:   nil,
			ActorSlug:          nil,
			TriggerInstanceURN: urn.NewTriggerInstance(item.ID),
			Name:               item.Name,
			Correlation:        correlationID,
			FireAt:             fireAt,
		}); err != nil {
			return fmt.Errorf("log wake cancelled: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit cancel dropped wake transaction: %w", err)
	}
	return nil
}

// MarkInstanceFired transitions an active wake instance to 'fired' and
// records a wake:fired audit log. The UPDATE is guarded on status='active' so
// a cancel that won the race is preserved (the workflow returns nil; the
// already-cancelled row keeps its terminal state).
func (a *App) MarkInstanceFired(ctx context.Context, instanceID string) error {
	return a.finalizeWake(ctx, instanceID, StatusFired)
}

// FinalizeFailedWake releases a permanently failed wake without changing a wake
// that already fired or was cancelled. A durably enqueued wake still counts as fired.
func (a *App) FinalizeFailedWake(ctx context.Context, instanceID string) error {
	return a.finalizeWake(ctx, instanceID, StatusCancelled)
}

func (a *App) finalizeWake(ctx context.Context, instanceID string, status string) error {
	id, err := uuid.Parse(instanceID)
	if err != nil {
		return fmt.Errorf("%w: parse trigger instance id: %w", ErrBadRequest, err)
	}

	tx, err := a.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin finalize wake transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	triggers := triggerrepo.New(tx)
	if status == StatusCancelled {
		// Serialize with assistant enqueue before checking for its event. If
		// enqueue wins, this transaction can see its commit; if cleanup wins,
		// the enqueue transaction can no longer lock an active wake.
		if _, err := triggers.LockActiveWake(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return fmt.Errorf("lock wake for finalization: %w", err)
		}

		// A dispatch can commit the assistant event and then fail to signal
		// its coordinator. The event remains claimable without that signal.
		enqueued, err := assistantrepo.New(tx).HasAssistantThreadEventForTrigger(ctx, id)
		if err != nil {
			return fmt.Errorf("check for enqueued wake: %w", err)
		}
		if enqueued {
			status = StatusFired
		}
	}

	item, err := triggers.SetTriggerInstanceStatusByID(ctx, triggerrepo.SetTriggerInstanceStatusByIDParams{
		Status:         status,
		ID:             id,
		ExpectedStatus: StatusActive,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("finalize wake: %w", err)
	}

	if item.DefinitionSlug != DefinitionSlugWake {
		return fmt.Errorf("%w: not a wake trigger", ErrBadRequest)
	}

	if a.audit != nil {
		logEvent := a.audit.LogWakeFired
		if status == StatusCancelled {
			logEvent = a.audit.LogWakeCancelled
		}
		correlationID, fireAt := WakeConfigFields(item.ConfigJson)
		if err := logEvent(ctx, tx, audit.LogWakeEvent{
			OrganizationID:     item.OrganizationID,
			ProjectID:          item.ProjectID,
			Actor:              urn.NewPrincipal(urn.PrincipalTypeUser, "system"),
			ActorDisplayName:   nil,
			ActorSlug:          nil,
			TriggerInstanceURN: urn.NewTriggerInstance(item.ID),
			Name:               item.Name,
			Correlation:        correlationID,
			FireAt:             fireAt,
		}); err != nil {
			return fmt.Errorf("log wake finalization: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit finalize wake transaction: %w", err)
	}
	return nil
}

// CancelAssistantWakes is the cascade hook on assistant deletion: errors per
// instance are folded into the returned error so a partial sweep still
// cancels what it can.
func (a *App) CancelAssistantWakes(ctx context.Context, projectID, assistantID uuid.UUID) error {
	rows, err := a.ListActiveAssistantWakes(ctx, projectID, assistantID)
	if err != nil {
		return err
	}

	var firstErr error
	for _, row := range rows {
		_, err := a.CancelWakeInstance(ctx, projectID, row.ID, func(ctx context.Context, dbtx pgx.Tx, instance triggerrepo.TriggerInstance) error {
			if a.audit == nil {
				return nil
			}
			correlationID, fireAt := WakeConfigFields(instance.ConfigJson)
			return a.audit.LogWakeCancelled(ctx, dbtx, audit.LogWakeEvent{
				OrganizationID:     instance.OrganizationID,
				ProjectID:          instance.ProjectID,
				Actor:              urn.NewPrincipal(urn.PrincipalTypeUser, "system"),
				ActorDisplayName:   nil,
				ActorSlug:          nil,
				TriggerInstanceURN: urn.NewTriggerInstance(instance.ID),
				Name:               instance.Name,
				Correlation:        correlationID,
				FireAt:             fireAt,
			})
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (a *App) ListActiveAssistantWakes(ctx context.Context, projectID uuid.UUID, assistantID uuid.UUID) ([]triggerrepo.TriggerInstance, error) {
	rows, err := a.repo.ListActiveTriggerInstancesByTarget(ctx, triggerrepo.ListActiveTriggerInstancesByTargetParams{
		ProjectID:      projectID,
		DefinitionSlug: DefinitionSlugWake,
		TargetKind:     TargetKindAssistant,
		TargetRef:      assistantID.String(),
	})
	if err != nil {
		return nil, fmt.Errorf("list active wake instances: %w", err)
	}
	return rows, nil
}

func (a *App) ProcessWebhook(ctx context.Context, instanceID uuid.UUID, body []byte, headers http.Header) (*WebhookIngressResult, error) {
	ctx = a.withMSTeamsAuth(ctx)

	instance, err := a.repo.GetTriggerInstanceByIDPublic(ctx, instanceID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Acknowledge deliveries to missing or deleted triggers without processing them.
		a.logger.DebugContext(ctx, "discarding webhook delivery for missing or deleted trigger", attr.SlogTriggerInstanceID(instanceID.String()))
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get trigger instance: %w", err)
	}

	// Checked before the delivery is authenticated or the environment is
	// read, so a disabled organization's webhooks are acknowledged and
	// discarded like those of a deleted trigger. Nothing has proven who sent
	// the delivery yet, so the discard is logged at debug level only.
	disabled, err := a.organizationDisabled(ctx, instance.OrganizationID)
	if err != nil {
		return nil, err
	}
	if disabled {
		a.logger.DebugContext(ctx, "discarding webhook delivery for disabled organization", attr.SlogTriggerInstanceID(instanceID.String()))
		return nil, nil
	}

	definition, ok := GetDefinition(instance.DefinitionSlug)
	if !ok {
		return nil, fmt.Errorf("unknown trigger definition %q", instance.DefinitionSlug)
	}
	if definition.Kind != KindWebhook {
		return nil, fmt.Errorf("trigger definition %q is not webhook-backed", instance.DefinitionSlug)
	}
	if definition.AuthenticateWebhook == nil {
		return nil, fmt.Errorf("trigger definition %q does not implement webhook authentication", instance.DefinitionSlug)
	}
	if definition.HandleWebhook == nil {
		return nil, fmt.Errorf("trigger definition %q does not implement webhook ingress", instance.DefinitionSlug)
	}

	var envMap map[string]string
	switch {
	case instance.AuthClientID.Valid:
		// Auth-client-backed triggers read exclusively from their slack_app
		// auth client and fail closed if it is missing, deleted, disabled, or
		// unreadable — never falling back to a project environment.
		if a.slackAppAuthClients == nil {
			return nil, fmt.Errorf("%w: slack_app auth client loader not configured", ErrAuthFailed)
		}
		envMap, err = a.slackAppAuthClients.LoadSlackAppCredentials(ctx, instance.OrganizationID, instance.ProjectID, instance.AuthClientID.UUID)
		if err != nil {
			// Disabled, deleted, or missing slack_app auth clients fail closed as
			// webhook auth failure (401); transient DB/decryption errors propagate
			// unwrapped so Slack retries on 5xx instead of dropping the delivery.
			if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code == oops.CodeFailedPrecondition {
				return nil, fmt.Errorf("%w: load slack_app auth client: %w", ErrAuthFailed, err)
			}
			return nil, fmt.Errorf("load slack_app auth client: %w", err)
		}
	case instance.EnvironmentID.Valid:
		envMap, err = a.loadEnvironmentMap(ctx, instance.ProjectID, instance.EnvironmentID.UUID)
		if err != nil {
			return nil, fmt.Errorf("load environment: %w", err)
		}
	default:
		envMap = map[string]string{}
	}

	if err := definition.AuthenticateWebhook(ctx, body, headers, envMap, nil); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAuthFailed, err)
	}

	return a.ingestWebhook(ctx, instance, definition, nil, envMap, body, headers)
}

// checkSavedConfig validates the config saved on instance for an authenticated
// webhook delivery. A rejected config records a failed delivery with a fixed
// reason and returns errSavedTriggerConfigInvalid: the decode error can carry
// tenant-authored filter source, so it stays out of the delivery record and
// the request log.
func (a *App) checkSavedConfig(ctx context.Context, instance triggerrepo.TriggerInstance, definition Definition, event EventEnvelope) error {
	rawConfig, err := configJSONToMap(instance.ConfigJson)
	if err != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, event, DeliveryStatusFailed, "decode trigger config", nil)
		return errSavedTriggerConfigInvalid
	}
	if _, err := definition.DecodeConfig(rawConfig); err != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, event, DeliveryStatusFailed, "invalid trigger config", nil)
		return errSavedTriggerConfigInvalid
	}
	return nil
}

// ingestWebhook turns an authenticated webhook delivery into a dispatched task.
// envMap supplies the Slack bot token for Slack definitions.
func (a *App) ingestWebhook(ctx context.Context, instance triggerrepo.TriggerInstance, definition Definition, config Config, envMap map[string]string, body []byte, headers http.Header) (*WebhookIngressResult, error) {
	if instance.DefinitionSlug == DefinitionSlugMSTeams {
		return a.ingestMSTeamsWebhook(ctx, instance, definition, config, body, headers)
	}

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

	result.Event.TriggerInstanceID = instance.ID.String()
	result.Event.DefinitionSlug = instance.DefinitionSlug

	// Scope the dedup event id to this trigger instance now that it's known —
	// vendor-supplied id or content-hash fallback alike. A delivery targets
	// exactly one instance, so two instances must never dedupe each other's
	// deliveries on the dispatch workflow id or the assistant enqueue key and
	// silently drop one.
	result.Event.EventID = scopeWebhookEventID(result.Event.TriggerInstanceID, result.Event.EventID, body)
	if result.Event.CorrelationID == "" {
		result.Event.CorrelationID = result.Event.EventID
	}

	// Runs before the Slack identity lookup, unfurls and Home publication.
	if config == nil {
		if err := a.checkSavedConfig(ctx, instance, definition, *result.Event); err != nil {
			return nil, err
		}
	}

	result.Event.Event = a.withSlackBotIdentity(ctx, instance, envMap, result.Event.Event)

	// Unfurl before ProcessEvent: link previews should render even when no
	// assistant subscribes to link_shared (ProcessEvent would filter the event
	// out and return a nil task).
	a.unfurlSlackGramLinks(ctx, instance, envMap, body, *result.Event)
	// Same reasoning: the Home tab spins until a view is published, whether or
	// not an assistant subscribes to app_home_opened.
	a.publishSlackAppHome(ctx, instance, envMap, body, *result.Event)

	task, err := a.ProcessEvent(withSkipSentDeliveryLog(ctx), instance, *result.Event)
	if err != nil {
		a.clearSlackThreadStatus(ctx, instance, envMap, *result.Event)
		return nil, fmt.Errorf("process event: %w", err)
	}
	if task == nil {
		a.clearSlackThreadStatus(ctx, instance, envMap, *result.Event)
		return result, nil
	}

	seen, err := a.webhookDeliveryDispatched(ctx, instance.DefinitionSlug, task.EventID)
	if err != nil {
		a.clearSlackThreadStatus(ctx, instance, envMap, *result.Event)
		return nil, err
	}
	if seen {
		a.logWebhookReplay(ctx, instance, *result.Event, task.EventID)
		return result, nil
	}

	a.ackSlackThreadStatus(ctx, instance, envMap, *result.Event)

	// The dispatch workflow id is derived from the event id, so Temporal
	// decides which of two concurrent deliveries starts the workflow. The
	// long-lived marker is written only once Temporal confirms that a workflow
	// for this event exists.
	dispatched, err := executeTriggerDispatchWorkflow(ctx, a.temporalEnv, TriggerDispatchWorkflowInput{Task: *task})
	if err != nil {
		a.clearSlackThreadStatus(ctx, instance, envMap, *result.Event)
		return nil, fmt.Errorf("execute trigger dispatch workflow: %w", err)
	}
	if !dispatched {
		a.logWebhookReplay(ctx, instance, *result.Event, task.EventID)
	} else if a.deliveryLogger != nil {
		sentEnvelope := *result.Event
		sentEnvelope.EventID = task.EventID
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, sentEnvelope, DeliveryStatusSent, "trigger event enqueued", nil)
	}

	// A marker write that fails is reported as a retryable error. The next
	// delivery of the same body finds the existing workflow and writes the
	// marker then.
	if err := a.markWebhookDeliveryDispatched(ctx, instance.DefinitionSlug, task.EventID); err != nil {
		return nil, err
	}

	if dispatched {
		result.Task = task
	}
	return result, nil
}

func webhookDeliveryDedupeKey(eventID string) string {
	return webhookDeliveryDedupeKeyPrefix + eventID
}

// webhookDeliveryDispatched reports whether eventID carries a dispatch marker
// for providers listed in webhookDeliveryDedupeTTLs. A cache read failure
// other than a miss is returned so the delivery is refused with a retryable
// error.
func (a *App) webhookDeliveryDispatched(ctx context.Context, definitionSlug string, eventID string) (bool, error) {
	if _, ok := webhookDeliveryDedupeTTLs[definitionSlug]; !ok || a.cache == nil {
		return false, nil
	}
	var marker bool
	err := a.cache.Get(ctx, webhookDeliveryDedupeKey(eventID), &marker)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, redisCache.ErrCacheMiss):
		return false, nil
	default:
		return false, fmt.Errorf("read webhook delivery marker: %w", err)
	}
}

// webhookDeliveryMarkerAttempts bounds the attempts to write a dispatch
// marker before the delivery is refused with a retryable error.
const webhookDeliveryMarkerAttempts = 3

// markWebhookDeliveryDispatched records that a dispatch workflow exists for
// eventID, for the provider's deduplication window.
func (a *App) markWebhookDeliveryDispatched(ctx context.Context, definitionSlug string, eventID string) error {
	ttl, ok := webhookDeliveryDedupeTTLs[definitionSlug]
	if !ok || a.cache == nil {
		return nil
	}
	writeCtx := context.WithoutCancel(ctx)
	var err error
	for range webhookDeliveryMarkerAttempts {
		if err = a.cache.Set(writeCtx, webhookDeliveryDedupeKey(eventID), true, ttl); err == nil {
			return nil
		}
	}
	return fmt.Errorf("record webhook delivery marker: %w", err)
}

func (a *App) logWebhookReplay(ctx context.Context, instance triggerrepo.TriggerInstance, envelope EventEnvelope, eventID string) {
	envelope.EventID = eventID
	if a.logger != nil {
		a.logger.InfoContext(ctx, "ignoring replayed webhook delivery",
			attr.SlogTriggerDefinitionSlug(instance.DefinitionSlug),
			attr.SlogTriggerInstanceID(instance.ID.String()),
			attr.SlogTriggerEventID(eventID),
			attr.SlogTriggerCorrelationID(envelope.CorrelationID),
		)
	}
	if a.deliveryLogger != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusSkipped, "duplicate webhook delivery", nil)
	}
}

// ackSlackThreadStatus shows Slack's native loading indicator on the thread the
// moment a slack-triggered event is dispatched, so the user sees the assistant
// is working while its (cold-starting) runtime spins up. The assistant refines
// the status itself once it's running via the set_thread_status platform tool.
// Only events the assistant always replies to get the indicator: ambient
// events may end in a silent turn (no reply ever posted), which would strand
// the indicator until Slack's two-minute timeout.
// Best-effort: a failure here only costs the indicator.
func (a *App) ackSlackThreadStatus(ctx context.Context, instance triggerrepo.TriggerInstance, env map[string]string, event EventEnvelope) {
	a.setSlackThreadStatus(ctx, instance, env, event, slackThinkingStatus, slackInitialLoadingMessages)
}

// clearSlackThreadStatus removes a stale loading indicator when ingress cannot
// dispatch an event that Slack expects the assistant to answer.
func (a *App) clearSlackThreadStatus(ctx context.Context, instance triggerrepo.TriggerInstance, env map[string]string, event EventEnvelope) {
	a.setSlackThreadStatus(ctx, instance, env, event, "", nil)
}

func (a *App) setSlackThreadStatus(ctx context.Context, instance triggerrepo.TriggerInstance, env map[string]string, event EventEnvelope, status string, loadingMessages []string) {
	if a.slackClient == nil || !isSlackDefinition(instance.DefinitionSlug) {
		return
	}
	if !slackEventExpectsReply(event) {
		return
	}
	channelID, threadTS, ok := slackThreadStatusTarget(event)
	if !ok {
		return
	}
	token := toolconfig.CIEnvFrom(env).Get("SLACK_BOT_TOKEN")
	if token == "" {
		return
	}
	if err := a.slackClient.SetThreadStatus(ctx, token, slackclient.SlackSetThreadStatusInput{
		ChannelID:       channelID,
		ThreadTS:        threadTS,
		Status:          status,
		LoadingMessages: loadingMessages,
	}); err != nil {
		a.logger.WarnContext(ctx, "set slack thread status", attr.SlogError(err))
	}
}

func (a *App) ProcessScheduled(ctx context.Context, input ProcessScheduledInput) (*Task, error) {
	instanceID, err := uuid.Parse(input.TriggerInstanceID)
	if err != nil {
		return nil, fmt.Errorf("parse trigger instance id: %w", err)
	}

	instance, err := a.repo.GetTriggerInstanceByIDPublic(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("get trigger instance: %w", err)
	}

	disabled, err := a.discardForDisabledOrganization(ctx, "trigger_schedule", instance)
	if err != nil {
		return nil, err
	}
	if disabled {
		// A wake that comes due while its organization is disabled never runs
		// and is not re-armed, so it is cancelled here. The workflow's later
		// mark as fired only moves an active wake, so it leaves this one alone.
		if instance.DefinitionSlug == DefinitionSlugWake {
			return nil, a.cancelDroppedWake(ctx, instance.ID)
		}
		return nil, nil
	}

	rawConfig, err := configJSONToMap(instance.ConfigJson)
	if err != nil {
		return nil, fmt.Errorf("decode trigger config: %w", err)
	}

	definition, config, err := a.validateInstance(ctx, instance.OrganizationID, instance.ProjectID, nullUUIDToUUID(instance.EnvironmentID), nullUUIDToUUID(instance.AuthClientID), instance.DefinitionSlug, rawConfig)
	if err != nil {
		return nil, fmt.Errorf("validate trigger instance: %w", err)
	}
	if definition.BuildScheduledEvent == nil {
		return nil, fmt.Errorf("trigger definition %q does not implement scheduled ingress", instance.DefinitionSlug)
	}

	firedAt, err := time.Parse(time.RFC3339Nano, input.FiredAt)
	if err != nil {
		return nil, fmt.Errorf("parse fired_at: %w", err)
	}

	envelope, err := definition.BuildScheduledEvent(instance, config, firedAt)
	if err != nil {
		return nil, fmt.Errorf("build scheduled event: %w", err)
	}

	task, err := a.ProcessEvent(ctx, instance, *envelope)
	if err != nil {
		return nil, fmt.Errorf("process event: %w", err)
	}

	return task, nil
}

// maxAssistantKeyLen mirrors the assistant tables' CHECKs
// (CHAR_LENGTH(correlation_id) <= 300 and CHAR_LENGTH(event_id) <= 300). A key
// over the limit (e.g. a GitHub push to a repo + branch whose names are long)
// would otherwise be accepted and dispatched but rejected at assistant enqueue,
// never reaching the assistant.
const maxAssistantKeyLen = 300

// boundAssistantKey caps an assistant key (the event id or correlation id) at
// maxAssistantKeyLen characters, keeping a readable prefix and replacing the
// overflow with a short content hash so the result stays deterministic (the
// same input always maps to the same dedup key / conversation) and
// collision-free. Truncation is rune-aware so a multibyte character is never
// split into invalid UTF-8 (which a UTF8 database would itself reject).
func boundAssistantKey(id string) string {
	if utf8.RuneCountInString(id) <= maxAssistantKeyLen {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	suffix := ":" + hex.EncodeToString(sum[:8])
	runes := []rune(id)
	return string(runes[:maxAssistantKeyLen-utf8.RuneCountInString(suffix)]) + suffix
}

// discardForDisabledOrganization reports whether an event for instance must be
// dropped because the organization that owns the instance is disabled. Every
// ingress path asks before it validates the instance, reads its environment or
// calls out for it, so a disabled organization's triggers do no work at all.
// surface names the ingress path in the refusal log line.
func (a *App) discardForDisabledOrganization(ctx context.Context, surface string, instance triggerrepo.TriggerInstance) (bool, error) {
	return a.refuseDisabledOrganization(ctx, surface, instance.OrganizationID)
}

// refuseDisabledOrganization reports whether organizationID is disabled, and
// logs the refusal for surface when it is.
func (a *App) refuseDisabledOrganization(ctx context.Context, surface string, organizationID string) (bool, error) {
	disabled, err := a.organizationDisabled(ctx, organizationID)
	if err != nil || !disabled {
		return false, err
	}
	a.logger.WarnContext(ctx, "refused trigger work for disabled organization",
		attr.SlogEvent("organization_disabled_request_refused"),
		attr.SlogReason(surface),
		attr.SlogOrganizationID(organizationID),
	)
	return true, nil
}

// organizationDisabled reads whether organizationID is disabled, on every
// call, so a disable or an enable takes effect on the next event. An
// organization with no metadata row cannot have been disabled.
func (a *App) organizationDisabled(ctx context.Context, organizationID string) (bool, error) {
	disabled, err := orgrepo.New(a.db).IsOrganizationDisabled(ctx, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("check trigger organization: %w", err)
	}
	return disabled, nil
}

// ProcessEvent turns an event for instance into a task, or returns nil when
// the instance is paused, the event is filtered out or nothing routes it. Its
// callers are the ingress paths, each of which has already dropped events for
// a disabled organization.
func (a *App) ProcessEvent(ctx context.Context, instance triggerrepo.TriggerInstance, envelope EventEnvelope) (*Task, error) {
	rawConfig, err := configJSONToMap(instance.ConfigJson)
	if err != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusFailed, "decode trigger config", err)
		return nil, fmt.Errorf("decode trigger config: %w", err)
	}

	_, config, err := a.validateInstance(ctx, instance.OrganizationID, instance.ProjectID, nullUUIDToUUID(instance.EnvironmentID), nullUUIDToUUID(instance.AuthClientID), instance.DefinitionSlug, rawConfig)
	if err != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusFailed, "validate trigger instance", err)
		return nil, fmt.Errorf("validate trigger instance: %w", err)
	}

	if instance.Status != StatusActive {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusSkipped, "trigger is paused", nil)
		return nil, nil
	}

	match, err := config.Filter(ctx, envelope.Event)
	if err != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusFailed, "evaluate filter", err)
		return nil, fmt.Errorf("evaluate filter: %w", err)
	}
	if !match {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusSkipped, "filter did not match", nil)
		return nil, nil
	}

	if err := ValidateTargetKind(instance.TargetKind); err != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusFailed, "trigger target is not supported", err)
		return nil, fmt.Errorf("validate trigger target kind: %w", err)
	}

	routed, skipReason, err := a.routeEvent(ctx, instance, config, envelope)
	if err != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusFailed, "route event", err)
		return nil, fmt.Errorf("route event: %w", err)
	}
	if routed == nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusSkipped, skipReason, nil)
		return nil, nil
	}

	task := &Task{
		TriggerInstanceID: instance.ID.String(),
		DefinitionSlug:    instance.DefinitionSlug,
		TargetKind:        instance.TargetKind,
		TargetRef:         instance.TargetRef,
		TargetDisplay:     instance.TargetDisplay,
		EventID:           boundAssistantKey(routed.eventID),
		CorrelationID:     boundAssistantKey(routed.correlationID),
		EventJSON:         nil,
		RawPayload:        envelope.RawPayload,
		ThreadBackfill:    routed.backfill,
	}
	if envelope.Event != nil {
		eventJSON, err := json.Marshal(envelope.Event)
		if err != nil {
			a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusFailed, "marshal event payload", err)
			return nil, fmt.Errorf("marshal event payload: %w", err)
		}
		if routed.addressed {
			eventJSON, err = setEventJSONField(eventJSON, addressedEventKey, true)
			if err != nil {
				a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusFailed, "mark event addressed", err)
				return nil, fmt.Errorf("mark event addressed: %w", err)
			}
		}
		task.EventJSON = eventJSON
	}

	if !skipSentDeliveryLog(ctx) && a.deliveryLogger != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, envelope, DeliveryStatusSent, "trigger event enqueued", nil)
	}
	return task, nil
}

// IngestDirect handles a synchronous, app-invoked trigger event (e.g. a message
// from the dashboard assistant sidebar) through the same path as webhook and
// schedule ingress: it builds the event from the instance's direct-ingress
// definition, runs ProcessEvent (status/filter/target checks + delivery log),
// and dispatches the resulting task inline. Returns the dispatched task, or nil
// when the instance is paused or the event was filtered out.
func (a *App) IngestDirect(ctx context.Context, instanceID uuid.UUID, payload []byte, receivedAt time.Time) (*Task, error) {
	instance, err := a.repo.GetTriggerInstanceByIDPublic(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("get trigger instance: %w", err)
	}

	disabled, err := a.discardForDisabledOrganization(ctx, "trigger_direct", instance)
	if err != nil || disabled {
		return nil, err
	}

	rawConfig, err := configJSONToMap(instance.ConfigJson)
	if err != nil {
		return nil, fmt.Errorf("decode trigger config: %w", err)
	}

	definition, config, err := a.validateInstance(ctx, instance.OrganizationID, instance.ProjectID, nullUUIDToUUID(instance.EnvironmentID), nullUUIDToUUID(instance.AuthClientID), instance.DefinitionSlug, rawConfig)
	if err != nil {
		return nil, fmt.Errorf("validate trigger instance: %w", err)
	}
	if definition.BuildDirectEvent == nil {
		return nil, fmt.Errorf("trigger definition %q does not implement direct ingress", instance.DefinitionSlug)
	}

	envelope, err := definition.BuildDirectEvent(instance, config, payload, receivedAt)
	if err != nil {
		return nil, fmt.Errorf("build direct event: %w", err)
	}

	task, err := a.ProcessEvent(ctx, instance, *envelope)
	if err != nil {
		return nil, fmt.Errorf("process event: %w", err)
	}
	if task == nil {
		return nil, nil
	}

	// A message dropped because the organization was disabled after the check
	// above is not reported as accepted.
	dispatched, err := a.dispatch(ctx, *task)
	if err != nil || !dispatched {
		return nil, err
	}
	return task, nil
}

func (a *App) RegisterDispatcher(dispatcher Dispatcher) {
	a.dispatchers[dispatcher.Kind()] = dispatcher
}

// canonicalTargetRef returns an assistant target_ref as a canonical UUID
// string, so dispatch, identity binding and cleanup queries that compare the
// stored text all see the same value. Other target kinds are returned as is.
func canonicalTargetRef(targetKind, targetRef string) (string, error) {
	if targetKind != TargetKindAssistant {
		return targetRef, nil
	}

	assistantID, err := uuid.Parse(strings.TrimSpace(targetRef))
	if err != nil || assistantID == uuid.Nil {
		return "", fmt.Errorf("%w: target_ref must be an assistant id", ErrBadRequest)
	}
	return assistantID.String(), nil
}

// SameTarget reports whether a trigger target matches a stored target using the
// same rules as Update persistence: assistant targets compare parsed UUIDs (with
// surrounding space trimmed on the incoming reference), and other target kinds
// compare exact strings.
func SameTarget(storedKind, storedRef, nextKind, nextRef string) bool {
	if storedKind != nextKind {
		return false
	}
	if storedKind == TargetKindAssistant {
		return sameAssistantTarget(storedKind, storedRef, nextKind, strings.TrimSpace(nextRef))
	}
	return storedRef == nextRef
}

// sameAssistantTarget reports whether two assistant targets name the same
// assistant. Each raw target_ref must parse as is, so a stored value that
// dispatch cannot parse is never kept over a valid replacement.
func sameAssistantTarget(kindA, refA, kindB, refB string) bool {
	if kindA != TargetKindAssistant || kindB != TargetKindAssistant {
		return false
	}
	a, errA := uuid.Parse(refA)
	b, errB := uuid.Parse(refB)
	return errA == nil && errB == nil && a == b
}

// requireAssistantTargetInProject refuses an assistant target that is not a
// live assistant in the trigger's own project. Without it a trigger could name
// an assistant from another project or organization and drive it on every
// event. The error does not say whether the assistant exists elsewhere.
// Callers share-lock the target first with LockTarget, so the live row read
// here stays live until commit.
func requireAssistantTargetInProject(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, targetKind, targetRef string) error {
	if targetKind != TargetKindAssistant {
		return nil
	}

	assistantID, err := uuid.Parse(strings.TrimSpace(targetRef))
	if err != nil {
		return fmt.Errorf("%w: target_ref must be an assistant id", ErrBadRequest)
	}

	_, err = assistantrepo.New(tx).GetAssistant(ctx, assistantrepo.GetAssistantParams{ProjectID: projectID, AssistantID: assistantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: target assistant not found in this project", ErrBadRequest)
	}
	if err != nil {
		return fmt.Errorf("resolve trigger target assistant: %w", err)
	}
	return nil
}

// requireTargetAvailable refuses a target kind whose registered dispatcher
// reports it unavailable on this deployment. A kind with no dispatcher in
// this process, or whose dispatcher cannot be turned off, is accepted.
func (a *App) requireTargetAvailable(targetKind string) error {
	dispatcher, ok := a.dispatchers[targetKind]
	if !ok {
		return nil
	}
	reporter, ok := dispatcher.(TargetAvailabilityReporter)
	if !ok || reporter.TargetAvailable() {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrTargetUnavailable, targetKind)
}

// ErrDispatchDropped is a terminal no-work outcome, not a retryable failure.
var ErrDispatchDropped = errors.New("trigger dispatch dropped")

// Dispatch delivers input to its target. A task whose organization is now
// disabled is dropped without an error, so it is not retried.
func (a *App) Dispatch(ctx context.Context, input Task) error {
	_, err := a.dispatch(ctx, input)
	return err
}

// dispatch is Dispatch, also reporting whether the task was delivered rather
// than dropped for a disabled organization.
func (a *App) dispatch(ctx context.Context, input Task) (bool, error) {
	if err := ValidateTargetKind(input.TargetKind); err != nil {
		return false, err
	}

	dispatcher, ok := a.dispatchers[input.TargetKind]
	if !ok {
		return false, fmt.Errorf("trigger dispatcher for target kind %q is not configured", input.TargetKind)
	}

	// A task accepted before its organization was disabled can still be
	// queued, so the organization is checked again before any work is done.
	// The trigger may since have been soft-deleted; its queued events are
	// still delivered.
	instanceID, err := uuid.Parse(input.TriggerInstanceID)
	if err != nil {
		return false, fmt.Errorf("parse trigger instance id: %w", err)
	}
	organizationID, err := a.repo.GetTriggerInstanceOrganizationIncludingDeleted(ctx, instanceID)
	if err != nil {
		return false, fmt.Errorf("get trigger organization: %w", err)
	}
	disabled, err := a.refuseDisabledOrganization(ctx, "trigger_dispatch", organizationID)
	if err != nil || disabled {
		return false, err
	}

	input, err = a.backfillSlackThread(ctx, input)
	if err != nil {
		return false, fmt.Errorf("backfill thread: %w", err)
	}
	if err := dispatcher.Dispatch(ctx, input); err != nil {
		if errors.Is(err, ErrDispatchDropped) {
			a.completeDroppedDispatch(ctx, input)
			return false, nil
		}
		return false, fmt.Errorf("dispatch trigger target: %w", err)
	}
	return true, nil
}

func (a *App) WebhookURL(instance triggerrepo.TriggerInstance) *string {
	definition, ok := GetDefinition(instance.DefinitionSlug)
	if !ok || definition.Kind != KindWebhook {
		return nil
	}

	webhookURL := a.serverURL.JoinPath("/rpc/triggers/", instance.ID.String(), "/webhook")
	return new(webhookURL.String())
}

func (a *App) validateInstance(ctx context.Context, organizationID string, projectID uuid.UUID, environmentID uuid.UUID, authClientID uuid.UUID, definitionSlug string, rawConfig map[string]any) (Definition, Config, error) {
	definition, ok := GetDefinition(definitionSlug)
	if !ok {
		return Definition{}, nil, fmt.Errorf("unknown trigger definition %q", definitionSlug)
	}

	config, err := definition.DecodeConfig(rawConfig)
	if err != nil {
		return Definition{}, nil, fmt.Errorf("decode trigger config: %w", err)
	}

	if environmentID != uuid.Nil && authClientID != uuid.Nil {
		return Definition{}, nil, fmt.Errorf("trigger cannot specify both environment_id and auth_client_id")
	}

	if authClientID != uuid.Nil {
		if definitionSlug != DefinitionSlugSlack {
			return Definition{}, nil, fmt.Errorf("auth_client_id is only supported for %q triggers", DefinitionSlugSlack)
		}
		if a.slackAppAuthClients == nil {
			return Definition{}, nil, fmt.Errorf("slack_app auth clients are not configured")
		}
		if err := a.slackAppAuthClients.ValidateSlackAppAuthClient(ctx, organizationID, projectID, authClientID); err != nil {
			return Definition{}, nil, fmt.Errorf("validate auth_client_id: %w", err)
		}
		return definition, config, nil
	}

	hasRequiredEnv := false
	for _, requirement := range definition.EnvRequirements {
		if requirement.Required {
			hasRequiredEnv = true
			break
		}
	}

	if environmentID == uuid.Nil {
		if hasRequiredEnv {
			if definitionSlug == DefinitionSlugSlack {
				return Definition{}, nil, fmt.Errorf("either auth_client_id or environment_id is required for slack triggers")
			}
			return Definition{}, nil, fmt.Errorf("environment_id is required when the trigger definition has required environment variables")
		}
		return definition, config, nil
	}

	envMap, err := a.loadEnvironmentMap(ctx, projectID, environmentID)
	if err != nil {
		return Definition{}, nil, fmt.Errorf("load environment: %w", err)
	}
	env := toolconfig.CIEnvFrom(envMap)
	for _, requirement := range definition.EnvRequirements {
		if requirement.Required && !env.Has(requirement.Name) {
			return Definition{}, nil, fmt.Errorf("missing required environment variable %q", requirement.Name)
		}
	}

	return definition, config, nil
}

func (a *App) reconcileSchedule(ctx context.Context, instance triggerrepo.TriggerInstance) error {
	definition, ok := GetDefinition(instance.DefinitionSlug)
	if !ok || definition.Kind != KindSchedule {
		return nil
	}
	return a.admitTriggerSchedule(ctx, instance, func(ctx context.Context, current triggerrepo.TriggerInstance) error {
		rawConfig, err := configJSONToMap(current.ConfigJson)
		if err != nil {
			return fmt.Errorf("decode trigger schedule config: %w", err)
		}
		config, err := definition.DecodeConfig(rawConfig)
		if err != nil {
			return fmt.Errorf("decode trigger schedule: %w", err)
		}
		schedule, err := definition.ExtractSchedule(config)
		if err != nil {
			return fmt.Errorf("extract trigger schedule: %w", err)
		}
		if current.DefinitionSlug == DefinitionSlugWake {
			if current.Status != StatusActive {
				return nil
			}
			fireAt, err := time.Parse(time.RFC3339Nano, schedule)
			if err != nil {
				return fmt.Errorf("parse wake schedule: %w", err)
			}
			return ExecuteTriggerWakeWorkflow(ctx, a.temporalEnv, current.ID, fireAt)
		}
		if err := ScheduleTriggerCronWorkflow(ctx, a.temporalEnv, ScheduleTriggerCronWorkflowOptions{
			InstanceID:     current.ID,
			InstanceStatus: current.Status,
			Schedule:       schedule,
		}); err != nil {
			return fmt.Errorf("schedule trigger cron workflow: %w", err)
		}
		return nil
	})
}

func (a *App) deleteSchedule(ctx context.Context, instance triggerrepo.TriggerInstance) error {
	definition, ok := GetDefinition(instance.DefinitionSlug)
	if !ok || definition.Kind != KindSchedule {
		return nil
	}
	if err := DeleteTriggerCronWorkflowSchedule(ctx, a.temporalEnv, instance.ID); err != nil {
		return fmt.Errorf("delete trigger cron workflow schedule: %w", err)
	}
	return nil
}

func (a *App) loadEnvironmentMap(ctx context.Context, projectID uuid.UUID, environmentID uuid.UUID) (map[string]string, error) {
	envMap, err := a.envLoader.Load(ctx, projectID, toolconfig.ID(environmentID))
	if err != nil {
		return nil, fmt.Errorf("load trigger environment entries: %w", err)
	}
	if envMap == nil {
		return map[string]string{}, nil
	}
	return envMap, nil
}

func ValidateTargetKind(targetKind string) error {
	switch targetKind {
	case TargetKindAssistant, TargetKindNoop:
		return nil
	default:
		return fmt.Errorf("unsupported trigger target kind %q", targetKind)
	}
}

func configJSONToMap(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}

	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, fmt.Errorf("unmarshal config json: %w", err)
	}
	if config == nil {
		return map[string]any{}, nil
	}

	return config, nil
}

func marshalConfigJSON(config map[string]any) ([]byte, error) {
	if config == nil {
		config = map[string]any{}
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("marshal config json: %w", err)
	}
	return raw, nil
}

func nullUUIDToUUID(value uuid.NullUUID) uuid.UUID {
	if !value.Valid {
		return uuid.Nil
	}
	return value.UUID
}

// AssistantIdentityLifecycle binds root triggers to assistant workload
// identities inside the trigger's own transaction. Implementations must leave
// triggers that do not target an identity-backed assistant unchanged.
// LockTarget runs before an existing trigger row is locked for an update.
type AssistantIdentityLifecycle interface {
	LockTarget(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, targetKind, targetRef string) error
	BindRootTrigger(ctx context.Context, tx pgx.Tx, projectID, triggerID uuid.UUID) error
	RetargetRootTrigger(ctx context.Context, tx pgx.Tx, projectID, triggerID uuid.UUID) error
	TombstoneTrigger(ctx context.Context, tx pgx.Tx, projectID, triggerID uuid.UUID) error
}
