package aiintegrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/aiintegrations/repo"
	"github.com/speakeasy-api/gram/server/internal/aiintegrations/timewindowpoller"
	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/geminivault"
)

const (
	ProviderCursor              = "cursor"
	ProviderAnthropicCompliance = "anthropic_compliance"
	ProviderCodexCompliance     = "codex_compliance"
	// ProviderChatGPTCompliance imports ChatGPT conversation content from the
	// OpenAI Compliance Logs Platform. It is a separate provider from
	// codex_compliance because the two address different API scopes: COSTS
	// files are served per API organization (org-…) while conversation logs
	// are served per ChatGPT workspace (UUID), so each config carries the id
	// its scope needs in external_organization_id.
	ProviderChatGPTCompliance = "chatgpt_compliance"
	ProviderGeminiCompliance  = "gemini_compliance"
)

// ErrOrganizationDisabled is returned when a usage poll's organization is
// disabled. The poll is skipped rather than failed, so it neither backs off
// nor auto-pauses and resumes when the organization is re-enabled.
var ErrOrganizationDisabled = errors.New("ai integration organization is disabled")

var (
	codexExternalOrganizationIDPattern = regexp.MustCompile(`^org-[A-Za-z0-9_-]+$`)
	chatgptWorkspaceIDPattern          = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// Sync schedules name the independent polling pipelines a config can run,
// each with its own ai_integration_syncs row (cadence, checkpoint, failure
// state). Every provider has a schedule that shares the provider's name and
// backs config-level reads; the other schedules get their own provider-style
// names. The Admin Analytics usage and cost reports are separate schedules so
// each tracks its own endpoint's finalization watermark and failure state
// independently.
const (
	ScheduleCursor                  = ProviderCursor
	ScheduleAnthropicCompliance     = ProviderAnthropicCompliance
	ScheduleAnthropicAnalyticsUsage = "anthropic_analytics_usage"
	ScheduleAnthropicAnalyticsCost  = "anthropic_analytics_cost"
	ScheduleCodexCompliance         = ProviderCodexCompliance
	ScheduleChatGPTCompliance       = ProviderChatGPTCompliance
	ScheduleGeminiCompliance        = ProviderGeminiCompliance
	// ScheduleCodexCloudSessions imports Codex cloud task transcripts
	// (CODEX_LOG files) — a second schedule on the chatgpt_compliance config,
	// which owns the workspace scope both feeds are served under.
	ScheduleCodexCloudSessions = "codex_cloud_sessions"
)

// Sync kinds record how a schedule checkpoints progress.
const (
	// SyncKindCursor schedules resume from an opaque pagination token
	// (last_cursor_id).
	SyncKindCursor = "cursor"
	// SyncKindTime schedules resume from poll_watermark_at.
	SyncKindTime = "time"
)

// Stream kinds classify what a schedule's stream carries: discrete events or
// aggregated metrics.
const (
	StreamKindEvents  = "events"
	StreamKindMetrics = "metrics"
)

// Stream identifiers are the product-level names for the data each sync
// schedule imports. They are the stable, user-facing handle for a stream
// (shown in the dashboard and returned by listSchedules) and are meant to
// eventually tag the imported data itself. Dotted lowercase, named after the
// product surface the data comes from rather than the provider API used to
// fetch it.
const (
	StreamCursorUsage = "cursor.usage"
	// The claude.chat.* streams all carry Claude Chat (claude.ai web and
	// desktop) data — the Compliance and Admin Analytics APIs report on the
	// Chat surface, not Claude API usage — so they share a chat namespace
	// segment.
	StreamClaudeChatMessage     = "claude.chat.message"
	StreamClaudeChatUsageTokens = "claude.chat.usage.tokens"
	StreamClaudeChatCostUSD     = "claude.chat.cost.usd"
	StreamCodexCostUSD          = "codex.cost.usd"
	// chatgpt.chat.message carries ChatGPT (web/desktop) conversation
	// messages from the Compliance Logs Platform CONVERSATION_MESSAGE feed —
	// discrete activity events like claude.chat.message, not metrics.
	StreamChatGPTChatMessage  = "chatgpt.chat.message"
	StreamGeminiConversations = "gemini.conversations"
	// codex.cloud.chat.message carries Codex cloud task transcripts (web
	// tasks; GitHub code review has no CODEX_LOG presence) from the
	// Compliance Logs Platform CODEX_LOG feed — discrete activity events.
	StreamCodexCloudChatMessage = "codex.cloud.chat.message"
)

// streamInfo names the product-level stream a schedule writes.
type streamInfo struct {
	name string
	kind string
}

// streamForSchedule maps a sync schedule to its stream. The zero value marks
// a schedule with no registered stream (e.g. an unknown legacy schedule);
// callers omit stream metadata in that case.
func streamForSchedule(schedule string) streamInfo {
	switch schedule {
	case ScheduleCursor:
		// Cursor's Admin API serves aggregated per-user usage and spend
		// records (tokens, cost) that land as usage metrics, not discrete
		// activity events like Claude chat messages.
		return streamInfo{name: StreamCursorUsage, kind: StreamKindMetrics}
	case ScheduleAnthropicCompliance:
		return streamInfo{name: StreamClaudeChatMessage, kind: StreamKindEvents}
	case ScheduleAnthropicAnalyticsUsage:
		return streamInfo{name: StreamClaudeChatUsageTokens, kind: StreamKindMetrics}
	case ScheduleAnthropicAnalyticsCost:
		return streamInfo{name: StreamClaudeChatCostUSD, kind: StreamKindMetrics}
	case ScheduleCodexCompliance:
		return streamInfo{name: StreamCodexCostUSD, kind: StreamKindMetrics}
	case ScheduleGeminiCompliance:
		return streamInfo{name: StreamGeminiConversations, kind: StreamKindEvents}
	case ScheduleChatGPTCompliance:
		return streamInfo{name: StreamChatGPTChatMessage, kind: StreamKindEvents}
	case ScheduleCodexCloudSessions:
		return streamInfo{name: StreamCodexCloudChatMessage, kind: StreamKindEvents}
	default:
		return streamInfo{name: "", kind: ""}
	}
}

// syncSchedule pairs a schedule name with its checkpointing kind.
type syncSchedule struct {
	schedule string
	kind     string
}

// providerSyncSchedule returns the schedule that shares its provider's name.
// It backs config-level management API reads and is the schedule legacy
// pre-schedule sync rows are adopted as.
func providerSyncSchedule(provider string) syncSchedule {
	switch provider {
	case ProviderAnthropicCompliance:
		return syncSchedule{schedule: ScheduleAnthropicCompliance, kind: SyncKindCursor}
	case ProviderCodexCompliance:
		return syncSchedule{schedule: ScheduleCodexCompliance, kind: SyncKindTime}
	case ProviderGeminiCompliance:
		return syncSchedule{schedule: ScheduleGeminiCompliance, kind: SyncKindCursor}
	case ProviderChatGPTCompliance:
		return syncSchedule{schedule: ScheduleChatGPTCompliance, kind: SyncKindTime}
	default:
		return syncSchedule{schedule: ScheduleCursor, kind: SyncKindTime}
	}
}

// syncSchedulesFor lists every independent sync schedule a provider's configs
// run. All schedules are peers; one of them shares the provider's name (see
// providerSyncSchedule).
func syncSchedulesFor(provider string) []syncSchedule {
	switch provider {
	case ProviderAnthropicCompliance:
		return []syncSchedule{
			providerSyncSchedule(provider),
			{schedule: ScheduleAnthropicAnalyticsUsage, kind: SyncKindTime},
			{schedule: ScheduleAnthropicAnalyticsCost, kind: SyncKindTime},
		}
	case ProviderCodexCompliance:
		return []syncSchedule{providerSyncSchedule(provider)}
	case ProviderChatGPTCompliance:
		return []syncSchedule{
			providerSyncSchedule(provider),
			{schedule: ScheduleCodexCloudSessions, kind: SyncKindTime},
		}
	default:
		return []syncSchedule{providerSyncSchedule(provider)}
	}
}

const (
	initialUsagePollLookback             = time.Hour * 24
	cursorUsagePollInterval              = time.Hour
	anthropicComplianceUsagePollInterval = 5 * time.Minute
	codexComplianceUsagePollInterval     = 5 * time.Minute
	maxUsagePollErrorMessage             = 4000

	// codexComplianceInitialLookback bounds the first Codex compliance
	// ingest. Unlike Cursor/Anthropic, a long backfill is cheap here — COSTS
	// files are hourly per-user aggregates, a handful of small files per day —
	// and real Codex activity typically predates the key being configured, so
	// a 24h window would miss most of an org's history.
	codexComplianceInitialLookback = 30 * 24 * time.Hour

	// chatgptCompliance mirrors codexCompliance: conversation-message files
	// are small and cheap to backfill, and an org's ChatGPT history predates
	// the key being configured, so the first ingest reaches back 30 days.
	chatgptCompliancePollInterval    = 5 * time.Minute
	chatgptComplianceInitialLookback = 30 * 24 * time.Hour

	// anthropicAnalyticsPollInterval is the delay between Admin Analytics API
	// polls. The analytics export is refreshed roughly every 4 hours, so
	// polling more often only re-reads the same watermark.
	anthropicAnalyticsPollInterval = 4 * time.Hour
	// anthropicAnalyticsInitialLookback bounds the first analytics ingest for
	// a config that has never synced.
	anthropicAnalyticsInitialLookback = 24 * time.Hour

	// syncPositionCarryMaxAge caps how old a resumed sync position can be.
	syncPositionCarryMaxAge = 30 * 24 * time.Hour
)

const (
	InitialUsagePollLookback          = initialUsagePollLookback
	CodexComplianceInitialLookback    = codexComplianceInitialLookback
	AnthropicAnalyticsInitialLookback = anthropicAnalyticsInitialLookback
)

// initialPollLookbackForProvider returns how far back a provider's first poll
// reaches: on config creation the poller falls back to it when no watermark is
// set, and on API key/org changes the watermark is reseeded this far in the
// past.
func initialPollLookbackForProvider(provider string) time.Duration {
	if provider == ProviderCodexCompliance {
		return codexComplianceInitialLookback
	}
	if provider == ProviderChatGPTCompliance || provider == ProviderGeminiCompliance {
		return chatgptComplianceInitialLookback
	}
	return initialUsagePollLookback
}

// pollIntervalForSchedule returns the delay between runs of one independent
// sync schedule. Unknown schedules fall back to the Cursor interval.
func pollIntervalForSchedule(schedule string) time.Duration {
	switch schedule {
	case ScheduleAnthropicCompliance:
		return anthropicComplianceUsagePollInterval
	case ScheduleAnthropicAnalyticsUsage, ScheduleAnthropicAnalyticsCost:
		return anthropicAnalyticsPollInterval
	case ScheduleCodexCompliance:
		return codexComplianceUsagePollInterval
	case ScheduleChatGPTCompliance, ScheduleCodexCloudSessions:
		return chatgptCompliancePollInterval
	default:
		return cursorUsagePollInterval
	}
}

type Store struct {
	logger *slog.Logger
	db     *pgxpool.Pool
	repo   *repo.Queries
	keys   *aiproviderkeys.Keys
}

type Config struct {
	ID                     uuid.UUID
	SyncID                 uuid.UUID
	OrganizationID         string
	Provider               string
	ProjectID              uuid.UUID
	ExternalOrganizationID *string
	// Settings holds non-secret provider settings stored beside the key.
	Settings            ProviderSettings
	BillingMode         string
	APIKey              string
	Enabled             bool
	PollWatermarkAt     time.Time
	PollCheckpoint      timewindowpoller.PollCheckpoint
	NextPollAfter       time.Time
	LastPollError       string
	LastPollFailedAt    time.Time
	LastPollSuccessAt   time.Time
	ConsecutiveFailures int32
	LastCursor          string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type UsagePollCandidate struct {
	SyncID           uuid.UUID
	OrganizationID   string
	OrganizationSlug string
	Provider         string
	Schedule         string
	Kind             string
}

type SyncSchedule struct {
	ID                  uuid.UUID
	Schedule            string
	Kind                string
	NextPollAfter       time.Time
	LastPollError       string
	LastPollFailedAt    time.Time
	LastPollSuccessAt   time.Time
	ConsecutiveFailures int32
	AutoPausedAt        time.Time
	DisabledAt          time.Time
}

type UpsertResult struct {
	Config               Config
	Row                  *repo.AiIntegrationConfig
	CreatedNewGeneration bool
	// ReplacedConfigID is the config a new key replaced, or uuid.Nil.
	ReplacedConfigID uuid.UUID
}

func NewStore(logger *slog.Logger, db *pgxpool.Pool, keys *aiproviderkeys.Keys) *Store {
	return &Store{
		logger: logger.With(attr.SlogComponent("aiintegrations")),
		db:     db,
		repo:   repo.New(db),
		keys:   keys,
	}
}

func normalizeProvider(provider string) (string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return "", oops.E(oops.CodeInvalid, nil, "provider is required")
	}
	switch provider {
	case ProviderCursor, ProviderAnthropicCompliance, ProviderCodexCompliance, ProviderChatGPTCompliance, ProviderGeminiCompliance:
	default:
		return "", oops.E(oops.CodeInvalid, nil, "unsupported ai integration provider: %s", provider)
	}
	return provider, nil
}

func (s *Store) loadForOrgAndProviderRow(ctx context.Context, orgID string, provider string) (Config, *repo.GetConfigByOrgAndProviderRow, error) {
	provider, err := normalizeProvider(provider)
	if err != nil {
		return emptyConfig(orgID, provider), nil, err
	}

	row, err := s.repo.GetConfigByOrgAndProvider(ctx, repo.GetConfigByOrgAndProviderParams{
		OrganizationID: orgID,
		Provider:       provider,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return emptyConfig(orgID, provider), nil, nil
	case err != nil:
		return emptyConfig(orgID, provider), nil, oops.E(oops.CodeUnexpected, err, "failed to load ai integration config")
	}

	cfg, err := s.configFromGetRow(ctx, nil, row)
	if err != nil {
		return emptyConfig(orgID, provider), nil, err
	}
	return cfg, &row, nil
}

func (s *Store) upsertWithTx(ctx context.Context, dbtx repo.DBTX, orgID string, provider string, apiKey string, apiKeySupplied bool, enabled bool, externalOrganizationID *string, settings ProviderSettings, billingMode *string, resetPollWatermarkAt *time.Time, rejections []ScheduleRejection) (UpsertResult, error) {
	provider, err := normalizeProvider(provider)
	if err != nil {
		return UpsertResult{}, err
	}

	if providerRequiresExternalOrganizationID(provider) && externalOrganizationID == nil {
		return UpsertResult{}, oops.E(oops.CodeInvalid, nil, "external_organization_id is required for %s", provider)
	}
	if provider == ProviderCodexCompliance && externalOrganizationID != nil {
		trimmedExternalOrganizationID := strings.TrimSpace(*externalOrganizationID)
		if !codexExternalOrganizationIDPattern.MatchString(trimmedExternalOrganizationID) {
			return UpsertResult{}, oops.E(oops.CodeInvalid, nil, "external_organization_id must be an OpenAI organization ID starting with org- for %s", provider)
		}
		externalOrganizationID = &trimmedExternalOrganizationID
	}
	// The chatgpt_compliance scope id is a ChatGPT workspace UUID, not an
	// org-… id — conversation logs are served per workspace.
	if provider == ProviderChatGPTCompliance && externalOrganizationID != nil {
		trimmedWorkspaceID := strings.TrimSpace(*externalOrganizationID)
		if !chatgptWorkspaceIDPattern.MatchString(trimmedWorkspaceID) {
			return UpsertResult{}, oops.E(oops.CodeInvalid, nil, "external_organization_id must be a ChatGPT workspace UUID for %s", provider)
		}
		externalOrganizationID = &trimmedWorkspaceID
	}

	if provider == ProviderGeminiCompliance {
		if err := validateGeminiConfig(apiKey, settings, externalOrganizationID); err != nil {
			return UpsertResult{}, err
		}
		trimmed := strings.TrimSpace(*externalOrganizationID)
		externalOrganizationID = &trimmed
		// Syncing needs an export scope; hold the connection until one is set.
		enabled = enabled && settings.OrgUnitID != ""
	} else {
		settings = ProviderSettings{DelegatedUser: "", OrgUnitID: "", OrgUnitPath: ""}
	}
	encodedSettings, err := json.Marshal(settings)
	if err != nil {
		return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to encode ai integration settings")
	}

	q := repo.New(dbtx)
	projectID, err := q.GetFirstProjectByOrganization(ctx, orgID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UpsertResult{}, oops.E(oops.CodeInvalid, err, "organization has no project for ai integration attribution")
		}
		return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to resolve ai integration project")
	}

	var row repo.AiIntegrationConfig
	createdNewGeneration := apiKeySupplied
	replacedConfigID := uuid.Nil
	if apiKeySupplied {
		replaced, err := q.SoftDeleteConfig(ctx, repo.SoftDeleteConfigParams{
			OrganizationID: orgID,
			Provider:       provider,
		})
		if err != nil {
			return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to replace ai integration config")
		}
		if len(replaced) > 0 {
			replacedConfigID = replaced[0]
		}
		apiKey = strings.TrimSpace(apiKey)
		if apiKey == "" {
			return UpsertResult{}, oops.E(oops.CodeInvalid, nil, "api_key is required")
		}
		inserted, err := q.InsertConfig(ctx, repo.InsertConfigParams{
			OrganizationID:         orgID,
			Provider:               provider,
			ProjectID:              projectID,
			ExternalOrganizationID: conv.PtrToPGTextEmpty(externalOrganizationID),
			Enabled:                enabled,
			BillingMode:            conv.PtrToPGTextEmpty(billingMode),
			Settings:               encodedSettings,
		})
		if err != nil {
			return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to save ai integration config")
		}
		row, err = s.storeAPIKey(ctx, dbtx, orgID, inserted.ID, []byte(apiKey))
		if err != nil {
			return UpsertResult{}, err
		}
	} else {
		row, err = q.UpdateConfigSettings(ctx, repo.UpdateConfigSettingsParams{
			OrganizationID:         orgID,
			Provider:               provider,
			ProjectID:              projectID,
			ExternalOrganizationID: conv.PtrToPGTextEmpty(externalOrganizationID),
			Enabled:                enabled,
			BillingMode:            conv.PtrToPGTextEmpty(billingMode),
			Settings:               encodedSettings,
		})
		if err != nil {
			return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to save ai integration config")
		}
	}

	providerSched := providerSyncSchedule(provider)
	// Every provider schedule gets its own sync row, due immediately. The
	// initial watermark depends on the schedule's kind: time-kind schedules
	// start at epoch, the never-synced sentinel that has the time-window
	// poller begin with its initial lookback; cursor-kind schedules
	// checkpoint through last_cursor_id, so their watermark starts at now.
	var syncRow repo.EnsureSyncRow
	syncRows := map[string]repo.EnsureSyncRow{}
	for _, sched := range syncSchedulesFor(provider) {
		initialAt := time.Now().UTC()
		if sched.kind == SyncKindTime {
			initialAt = epochTime()
		}
		r, err := q.EnsureSync(ctx, repo.EnsureSyncParams{
			AiIntegrationConfigID: row.ID,
			Schedule:              sched.schedule,
			Kind:                  sched.kind,
			PollWatermarkAt:       conv.ToPGTimestamptz(initialAt),
			NextPollAfter:         conv.ToPGTimestamptz(initialAt),
		})
		if err != nil {
			return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to save ai integration sync")
		}
		syncRows[sched.schedule] = r
		if sched.schedule == providerSched.schedule {
			syncRow = r
		}
	}
	// Saving the integration is the user's "try again" signal: lift any
	// automatic pauses so schedules stopped over a rejected configuration
	// start polling again with a fresh failure budget.
	clearedRow, err := q.ClearSyncSchedulePauses(ctx, repo.ClearSyncSchedulePausesParams{
		AiIntegrationConfigID: row.ID,
		Schedule:              providerSched.schedule,
	})
	if err != nil {
		return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to clear ai integration sync pauses")
	}
	syncRow.NextPollAfter = clearedRow.NextPollAfter
	syncRow.ConsecutiveFailures = clearedRow.ConsecutiveFailures
	if resetPollWatermarkAt != nil {
		syncRow.PollWatermarkAt = conv.ToPGTimestamptz(*resetPollWatermarkAt)
		syncRow.NextPollAfter = conv.ToPGTimestamptz(resetPollWatermarkAt.UTC().Add(pollIntervalForSchedule(providerSched.schedule)))
		syncRow.LastPollError = pgtype.Text{String: "", Valid: false}
		syncRow.LastPollFailedAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
		syncRow.LastPollSuccessAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
		syncRow.ConsecutiveFailures = 0
		syncRow.PollCheckpoint = pgtype.Text{String: "", Valid: false}
		syncRow.LastCursorID = pgtype.Text{String: "", Valid: false}
		// Reset every schedule on the config that has actually synced, not just
		// the provider-named one: all of a provider's feeds key on the same
		// credentials and external scope, so a key or org/workspace change
		// invalidates every sibling watermark too. A sibling left on the old
		// scope's watermark would silently skip the new scope's history —
		// e.g. changing the ChatGPT workspace id would re-backfill
		// conversations but resume the Codex cloud transcript feed from the
		// old workspace's position. Never-synced siblings (epoch watermark)
		// are left untouched: the epoch sentinel drives their first-sync
		// behavior (initial lookback, finality probing) and overwriting it
		// would erase that state.
		for _, sched := range syncSchedulesFor(provider) {
			if sched.schedule != providerSched.schedule {
				existing, ok := syncRows[sched.schedule]
				if !ok || !existing.PollWatermarkAt.Time.After(epochTime()) {
					continue
				}
			}
			if err := q.ResetUsagePollState(ctx, repo.ResetUsagePollStateParams{
				AiIntegrationConfigID: row.ID,
				Schedule:              sched.schedule,
				PollWatermarkAt:       syncRow.PollWatermarkAt,
				NextPollAfter:         conv.ToPGTimestamptz(resetPollWatermarkAt.UTC().Add(pollIntervalForSchedule(sched.schedule))),
			}); err != nil {
				return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to reset ai integration sync watermark")
			}
		}
	}

	// Pause the schedules the provider refused at save time. This runs after
	// the pause clear and watermark reset above, which would wipe it, and
	// inside the same transaction: candidate selection and startUsagePoll
	// both skip an auto-paused schedule, so committing the pause with the
	// config leaves no window where the schedule is due but unmarked. It
	// lands the state AutoPauseAfterRejectedPolls rejections would, minus the
	// polls.
	rejectedAt := time.Now().UTC()
	for _, rejection := range rejections {
		var errStr string
		if rejection.Err != nil {
			errStr = rejection.Err.Error()
		}
		nextPollAfter := conv.ToPGTimestamptz(rejectedAt.Add(pollIntervalForSchedule(rejection.Schedule)))
		affected, err := q.RecordUsagePollFailure(ctx, repo.RecordUsagePollFailureParams{
			AiIntegrationConfigID: row.ID,
			Schedule:              rejection.Schedule,
			NextPollAfter:         nextPollAfter,
			LastPollError:         conv.ToPGTextEmpty(conv.TruncateString(errStr, maxUsagePollErrorMessage)),
			PauseAfter:            1,
		})
		if err != nil {
			return UpsertResult{}, oops.E(oops.CodeUnexpected, err, "failed to record rejected ai integration credentials")
		}
		// EnsureSync just created every schedule this provider runs, so a
		// missing row means the rejection names one it does not.
		if affected == 0 {
			return UpsertResult{}, oops.E(oops.CodeUnexpected, nil, "failed to record rejected ai integration credentials: no %s schedule", rejection.Schedule)
		}
		if rejection.Schedule == providerSched.schedule {
			syncRow.NextPollAfter = nextPollAfter
			syncRow.LastPollError = conv.ToPGTextEmpty(conv.TruncateString(errStr, maxUsagePollErrorMessage))
			syncRow.LastPollFailedAt = conv.ToPGTimestamptz(rejectedAt)
			syncRow.ConsecutiveFailures++
		}
	}

	cfg, err := s.configFromRows(ctx, dbtx, row, syncRow)
	if err != nil {
		return UpsertResult{}, err
	}
	return UpsertResult{
		Config:               cfg,
		Row:                  &row,
		CreatedNewGeneration: createdNewGeneration,
		ReplacedConfigID:     replacedConfigID,
	}, nil
}

// carrySyncPositionsWithTx copies each schedule's position from the config a
// save replaced to the new config, in the save's transaction. Schedules it
// skips keep the position the save gave them. Returns how many it copied.
func (s *Store) carrySyncPositionsWithTx(ctx context.Context, dbtx repo.DBTX, fromConfigID, toConfigID uuid.UUID) (int64, error) {
	carried, err := repo.New(dbtx).CopySyncPositions(ctx, repo.CopySyncPositionsParams{
		FromConfigID:      fromConfigID,
		ToConfigID:        toConfigID,
		OldestWatermarkAt: conv.ToPGTimestamptz(time.Now().UTC().Add(-syncPositionCarryMaxAge)),
	})
	if err != nil {
		return 0, oops.E(oops.CodeUnexpected, err, "failed to resume ai integration sync schedules")
	}
	return carried, nil
}

func providerRequiresExternalOrganizationID(provider string) bool {
	return provider == ProviderAnthropicCompliance || provider == ProviderCodexCompliance || provider == ProviderChatGPTCompliance || provider == ProviderGeminiCompliance
}

func (s *Store) softDeleteWithTx(ctx context.Context, dbtx repo.DBTX, orgID string, provider string) error {
	provider, err := normalizeProvider(provider)
	if err != nil {
		return err
	}
	if _, err := repo.New(dbtx).SoftDeleteConfig(ctx, repo.SoftDeleteConfigParams{
		OrganizationID: orgID,
		Provider:       provider,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to delete ai integration config")
	}
	return nil
}

func (s *Store) ListEnabledConfigsByProvider(ctx context.Context, provider string) ([]Config, error) {
	provider, err := normalizeProvider(provider)
	if err != nil {
		return nil, err
	}

	rows, err := s.repo.ListEnabledConfigsByProvider(ctx, provider)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to list ai integration configs")
	}

	configs := make([]Config, 0, len(rows))
	for _, row := range rows {
		cfg, err := s.configFromListRow(ctx, nil, row)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to decrypt ai integration config",
				attr.SlogError(err),
				attr.SlogOrganizationID(row.OrganizationID),
				attr.SlogProjectID(row.ProjectID.String()),
			)
			continue
		}
		configs = append(configs, cfg)
	}
	return configs, nil
}

func (s *Store) ListUsagePollCandidates(ctx context.Context, pollDueBefore time.Time, limit int32) ([]UsagePollCandidate, error) {
	if limit <= 0 {
		return nil, nil
	}

	if err := s.ensureActiveSyncSchedules(ctx); err != nil {
		return nil, err
	}

	params := repo.ListUsagePollCandidatesParams{
		PollDueBefore: conv.ToPGTimestamptz(pollDueBefore),
		LimitCount:    limit,
	}

	rows, err := s.repo.ListUsagePollCandidates(ctx, params)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to list ai integration usage poll candidates")
	}

	candidates := make([]UsagePollCandidate, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, UsagePollCandidate{
			SyncID:           row.SyncID,
			OrganizationID:   row.OrganizationID,
			OrganizationSlug: row.OrganizationSlug,
			Provider:         row.Provider,
			Schedule:         row.Schedule,
			Kind:             row.Kind,
		})
	}
	return candidates, nil
}

// ensureActiveSyncSchedules asserts that every active config (enabled, not
// deleted, holding an API key) has a sync row for each of its provider's
// schedules, creating missing ones due immediately. Inactive configs are
// deliberately never touched; this is a forward-looking process, not a backfill.
func (s *Store) ensureActiveSyncSchedules(ctx context.Context) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		q := repo.New(tx)
		for _, provider := range []string{ProviderCursor, ProviderAnthropicCompliance, ProviderCodexCompliance, ProviderChatGPTCompliance, ProviderGeminiCompliance} {
			for _, sched := range syncSchedulesFor(provider) {
				// Same initial watermark policy as upsertWithTx: epoch for
				// time-kind schedules, now for cursor-kind ones.
				initialAt := time.Now().UTC()
				if sched.kind == SyncKindTime {
					initialAt = epochTime()
				}
				if err := q.EnsureProviderSyncSchedules(ctx, repo.EnsureProviderSyncSchedulesParams{
					Provider:        provider,
					Schedule:        sched.schedule,
					Kind:            sched.kind,
					PollWatermarkAt: conv.ToPGTimestamptz(initialAt),
					NextPollAfter:   conv.ToPGTimestamptz(initialAt),
				}); err != nil {
					return fmt.Errorf("ensure %s sync schedule: %w", sched.schedule, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to ensure ai integration sync schedules")
	}
	return nil
}

func (s *Store) ListSyncSchedules(ctx context.Context, configID uuid.UUID) ([]SyncSchedule, error) {
	rows, err := s.repo.ListSyncSchedules(ctx, configID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to list ai integration sync schedules")
	}
	schedules := make([]SyncSchedule, 0, len(rows))
	for _, row := range rows {
		schedules = append(schedules, SyncSchedule{
			ID:                  row.ID,
			Schedule:            row.Schedule,
			Kind:                row.Kind,
			NextPollAfter:       row.NextPollAfter.Time,
			LastPollError:       row.LastPollError.String,
			LastPollFailedAt:    row.LastPollFailedAt.Time,
			LastPollSuccessAt:   row.LastPollSuccessAt.Time,
			ConsecutiveFailures: row.ConsecutiveFailures,
			AutoPausedAt:        row.AutoPausedAt.Time,
			DisabledAt:          row.DisabledAt.Time,
		})
	}
	return schedules, nil
}

func syncScheduleFromModel(row repo.AiIntegrationSync) SyncSchedule {
	return SyncSchedule{
		ID:                  row.ID,
		Schedule:            row.Schedule,
		Kind:                row.Kind,
		NextPollAfter:       row.NextPollAfter.Time,
		LastPollError:       row.LastPollError.String,
		LastPollFailedAt:    row.LastPollFailedAt.Time,
		LastPollSuccessAt:   row.LastPollSuccessAt.Time,
		ConsecutiveFailures: row.ConsecutiveFailures,
		AutoPausedAt:        row.AutoPausedAt.Time,
		DisabledAt:          row.DisabledAt.Time,
	}
}

// setSyncScheduleDisabledWithTx records a user's explicit pause (or unpause)
// of one sync schedule. Runs in the caller's transaction so the audit entry
// commits atomically with the flag change.
func (s *Store) setSyncScheduleDisabledWithTx(ctx context.Context, dbtx repo.DBTX, configID uuid.UUID, schedule string, disabled bool) (SyncSchedule, error) {
	row, err := repo.New(dbtx).SetSyncScheduleDisabled(ctx, repo.SetSyncScheduleDisabledParams{
		AiIntegrationConfigID: configID,
		Schedule:              schedule,
		Disabled:              disabled,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return SyncSchedule{}, oops.E(oops.CodeNotFound, err, "ai integration sync schedule not found")
	case err != nil:
		return SyncSchedule{}, oops.E(oops.CodeUnexpected, err, "failed to update ai integration sync schedule")
	}
	return syncScheduleFromModel(row), nil
}

// retrySyncScheduleWithTx makes one schedule due immediately, lifting any
// automatic pause and resetting its failure streak. The scheduler picks it up
// on its next tick.
func (s *Store) retrySyncScheduleWithTx(ctx context.Context, dbtx repo.DBTX, configID uuid.UUID, schedule string) (SyncSchedule, error) {
	row, err := repo.New(dbtx).RetrySyncSchedule(ctx, repo.RetrySyncScheduleParams{
		AiIntegrationConfigID: configID,
		Schedule:              schedule,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return SyncSchedule{}, oops.E(oops.CodeNotFound, err, "ai integration sync schedule not found")
	case err != nil:
		return SyncSchedule{}, oops.E(oops.CodeUnexpected, err, "failed to retry ai integration sync schedule")
	}
	return syncScheduleFromModel(row), nil
}

func (s *Store) GetUsagePollConfigBySyncID(ctx context.Context, syncID uuid.UUID) (Config, string, error) {
	row, err := s.repo.GetUsagePollConfigBySyncID(ctx, syncID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Config{}, "", oops.E(oops.CodeNotFound, err, "ai integration usage poll sync not found")
	case err != nil:
		return Config{}, "", oops.E(oops.CodeUnexpected, err, "failed to load ai integration usage poll sync")
	}
	if row.OrganizationDisabled {
		return Config{}, "", ErrOrganizationDisabled
	}
	cfg, err := s.configFromUsagePollConfigBySyncIDRow(ctx, nil, row)
	if err != nil {
		return Config{}, "", err
	}
	if row.Kind == SyncKindTime {
		normalizeNeverSyncedTimeCheckpoint(&cfg)
	}
	return cfg, row.Schedule, nil
}

func (s *Store) GetProviderUsagePollConfig(ctx context.Context, configID uuid.UUID) (Config, string, error) {
	row, err := s.repo.GetProviderUsagePollConfigByID(ctx, configID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Config{}, "", oops.E(oops.CodeNotFound, err, "ai integration usage poll config not found")
	case err != nil:
		return Config{}, "", oops.E(oops.CodeUnexpected, err, "failed to load ai integration usage poll config")
	}
	if row.OrganizationDisabled {
		return Config{}, "", ErrOrganizationDisabled
	}
	cfg, err := s.configFromProviderUsagePollConfigByIDRow(ctx, nil, row)
	if err != nil {
		return Config{}, "", err
	}
	if row.Kind == SyncKindTime {
		normalizeNeverSyncedTimeCheckpoint(&cfg)
	}
	return cfg, row.Schedule, nil
}

func (s *Store) GetUsagePollConfig(ctx context.Context, configID uuid.UUID, schedule string) (Config, error) {
	row, err := s.repo.GetUsagePollConfigByID(ctx, repo.GetUsagePollConfigByIDParams{
		AiIntegrationConfigID: configID,
		Schedule:              schedule,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Config{}, oops.E(oops.CodeNotFound, err, "ai integration usage poll config not found")
	case err != nil:
		return Config{}, oops.E(oops.CodeUnexpected, err, "failed to load ai integration usage poll config")
	}
	if row.OrganizationDisabled {
		return Config{}, ErrOrganizationDisabled
	}
	cfg, err := s.configFromUsagePollConfigRow(ctx, nil, row)
	if err != nil {
		return Config{}, err
	}
	if schedule != ScheduleAnthropicCompliance {
		normalizeNeverSyncedTimeCheckpoint(&cfg)
	}
	return cfg, nil
}

func (s *Store) RecordUsagePollSuccess(ctx context.Context, syncID uuid.UUID, schedule string, t time.Time, lastCursor string) error {
	if err := s.repo.RecordUsagePollSuccess(ctx, repo.RecordUsagePollSuccessParams{
		SyncID:          syncID,
		PollWatermarkAt: conv.ToPGTimestamptz(t),
		NextPollAfter:   conv.ToPGTimestamptz(t.UTC().Add(pollIntervalForSchedule(schedule))),
		LastCursorID:    conv.ToPGTextEmpty(lastCursor),
	}); err != nil {
		return fmt.Errorf("record ai integration usage poll success: %w", err)
	}
	return nil
}

// RecordGeminiPollSuccess checkpoints the last fully imported time independently
// of the wall clock used to schedule the next Vault export status check. A
// pending export is checked again in minutes; a caught-up sync waits an hour.
func (s *Store) RecordGeminiPollSuccess(ctx context.Context, syncID uuid.UUID, watermark time.Time, lastCursor string, pollTime time.Time, pending bool) error {
	interval := pollIntervalForSchedule(ScheduleGeminiCompliance)
	if pending {
		interval = geminiPendingRecheck
	}
	if err := s.repo.RecordUsagePollSuccess(ctx, repo.RecordUsagePollSuccessParams{
		SyncID:          syncID,
		PollWatermarkAt: conv.ToPGTimestamptz(watermark),
		NextPollAfter:   conv.ToPGTimestamptz(pollTime.UTC().Add(interval)),
		LastCursorID:    conv.ToPGTextEmpty(lastCursor),
	}); err != nil {
		return fmt.Errorf("record Gemini poll success: %w", err)
	}
	return nil
}

// SyncScheduleState is the scheduler state for one sync schedule row.
// WatermarkAt is the exclusive end of the last fully ingested range; its zero
// value means the schedule never completed a window.
type SyncScheduleState struct {
	SyncID              uuid.UUID
	ConfigID            uuid.UUID
	Schedule            string
	WatermarkAt         time.Time
	Checkpoint          timewindowpoller.PollCheckpoint
	NextPollAfter       time.Time
	LastPollError       string
	ConsecutiveFailures int32
}

// EnsureTimeSyncSchedule returns a time-kind schedule's state for a config,
// creating the row (due immediately, no watermark) on first use. It exists
// alongside the eager creation in upsertWithTx so configs that predate a
// schedule pick it up on their next poll.
func (s *Store) EnsureTimeSyncSchedule(ctx context.Context, configID uuid.UUID, schedule string) (SyncScheduleState, error) {
	epoch := epochTime()
	row, err := s.repo.EnsureSync(ctx, repo.EnsureSyncParams{
		AiIntegrationConfigID: configID,
		Schedule:              schedule,
		Kind:                  SyncKindTime,
		PollWatermarkAt:       conv.ToPGTimestamptz(epoch),
		NextPollAfter:         conv.ToPGTimestamptz(epoch),
	})
	if err != nil {
		return SyncScheduleState{}, oops.E(oops.CodeUnexpected, err, "failed to load ai integration sync schedule")
	}

	checkpoint, err := decodeRowPollCheckpoint(row.PollCheckpoint, row.PollWatermarkAt)
	if err != nil {
		return SyncScheduleState{}, oops.E(oops.CodeUnexpected, err, "failed to decode ai integration sync checkpoint")
	}
	// The epoch watermark is the never-synced sentinel for legacy rows; surface
	// it as zero so callers keep a single "no watermark yet" check.
	if !checkpoint.Partial() && !checkpoint.Watermark.After(epoch) {
		checkpoint.Watermark = time.Time{}
	}
	return SyncScheduleState{
		SyncID:              row.ID,
		ConfigID:            row.AiIntegrationConfigID,
		Schedule:            row.Schedule,
		WatermarkAt:         checkpoint.Watermark,
		Checkpoint:          checkpoint,
		NextPollAfter:       row.NextPollAfter.Time,
		LastPollError:       row.LastPollError.String,
		ConsecutiveFailures: row.ConsecutiveFailures,
	}, nil
}

// AdvanceWatermark durably records a schedule checkpoint. Completed checkpoints
// move the time watermark forward; partial checkpoints keep the last completed
// watermark and store the provider's next page token.
func (s *Store) AdvanceWatermark(ctx context.Context, syncID uuid.UUID, checkpoint timewindowpoller.PollCheckpoint) error {
	encoded, err := checkpoint.MarshalText()
	if err != nil {
		return fmt.Errorf("encode ai integration sync checkpoint: %w", err)
	}
	shadowWatermark := checkpoint.Watermark
	if shadowWatermark.IsZero() {
		shadowWatermark = epochTime()
	}
	if err := s.repo.AdvanceWatermark(ctx, repo.AdvanceWatermarkParams{
		PollWatermarkAt: conv.ToPGTimestamptz(shadowWatermark),
		PollCheckpoint:  conv.ToPGText(string(encoded)),
		SyncID:          syncID,
	}); err != nil {
		return fmt.Errorf("advance ai integration sync schedule watermark: %w", err)
	}
	return nil
}

// RecordSchedulePollSuccess reschedules a sync and clears failure state
// without touching the watermark, which advances incrementally mid-sync.
func (s *Store) RecordSchedulePollSuccess(ctx context.Context, configID uuid.UUID, schedule string, t time.Time) error {
	if err := s.repo.RecordPollSuccessKeepWatermark(ctx, repo.RecordPollSuccessKeepWatermarkParams{
		AiIntegrationConfigID: configID,
		Schedule:              schedule,
		NextPollAfter:         conv.ToPGTimestamptz(t.UTC().Add(pollIntervalForSchedule(schedule))),
	}); err != nil {
		return fmt.Errorf("record ai integration sync schedule poll success: %w", err)
	}
	return nil
}

// AutoPauseAfterRejectedPolls is the consecutive-failure count at which a
// schedule whose provider keeps rejecting the configuration (revoked api key,
// missing api access) is automatically paused. Rejections are permanent until
// the user fixes the integration, so a small threshold is enough; saving the
// integration clears the pause and the failure streak.
const AutoPauseAfterRejectedPolls = 3

// pollFailureMaxBackoffDoublings caps the exponential backoff applied to a
// schedule's next poll after consecutive final failures. A schedule that
// fails deterministically every run (e.g. a poisoned compliance log file)
// settles at 2^6 = 64x its base interval — about 5.3h for a 5m schedule —
// instead of retrying at full cadence forever and tripping failure-burst
// monitors. A poll success resets the streak, restoring the normal cadence.
const pollFailureMaxBackoffDoublings = 6

// pollFailureBackoffCeiling bounds the backed-off delay regardless of the
// schedule's base interval. Doubling alone would park long-interval
// schedules for days after a streak a bounded provider outage can produce —
// 2^6 x the 4h analytics interval is over ten days — while a few hours is
// already enough to quiet failure-burst monitors and keeps recovery
// same-day.
const pollFailureBackoffCeiling = 6 * time.Hour

// RecordSchedulePollFailure records a final poll failure on a schedule. A
// positive pauseAfter automatically pauses the schedule once its consecutive
// failure count reaches that threshold; zero never pauses, for failures that
// retrying can plausibly fix. Every recorded failure doubles the delay until
// the next poll, capped at 2^pollFailureMaxBackoffDoublings times the
// schedule's base interval, so chronic failures decay to a slow cadence
// instead of retrying at full speed indefinitely. shareableErr must already be
// safe to show to organization members; this method persists Error() verbatim.
func (s *Store) RecordSchedulePollFailure(ctx context.Context, configID uuid.UUID, schedule string, t time.Time, shareableErr error, pauseAfter int32) error {
	var errStr string
	if shareableErr != nil {
		errStr = shareableErr.Error()
	}

	// The streak before this failure decides the backoff; a lookup failure
	// falls back to the base interval so the failure is still recorded.
	backoffDoublings := 0
	schedules, err := s.ListSyncSchedules(ctx, configID)
	if err != nil {
		s.logger.WarnContext(ctx, "failed to read failure streak for poll backoff", attr.SlogError(err))
	}
	for _, state := range schedules {
		if state.Schedule == schedule {
			backoffDoublings = min(int(state.ConsecutiveFailures), pollFailureMaxBackoffDoublings)
			break
		}
	}
	// The ceiling never cuts below the base cadence: a failure must not make
	// a schedule poll sooner than a success would.
	baseInterval := pollIntervalForSchedule(schedule)
	retryDelay := max(min(baseInterval*time.Duration(1<<backoffDoublings), pollFailureBackoffCeiling), baseInterval)

	// Anchor on the later of the poll's end time and now: a failing run can
	// finish long after its endTime, and an endTime-anchored delay would put
	// the next poll in the past, erasing the early backoff rounds.
	anchor := t.UTC()
	if now := time.Now().UTC(); now.After(anchor) {
		anchor = now
	}

	rows, err := s.repo.RecordUsagePollFailure(ctx, repo.RecordUsagePollFailureParams{
		AiIntegrationConfigID: configID,
		Schedule:              schedule,
		NextPollAfter:         conv.ToPGTimestamptz(anchor.Add(retryDelay)),
		LastPollError:         conv.ToPGTextEmpty(conv.TruncateString(errStr, maxUsagePollErrorMessage)),
		PauseAfter:            pauseAfter,
	})
	if err != nil {
		return fmt.Errorf("record ai integration sync schedule poll failure: %w", err)
	}
	// No row means the config or schedule went away under the poll: the
	// failure has nowhere durable to live, so callers must not call it
	// recorded and drop it.
	if rows == 0 {
		return fmt.Errorf("record ai integration sync schedule poll failure: no %s schedule for config %s", schedule, configID)
	}
	return nil
}

// DeferSchedulePoll skips a schedule for one base interval and records why,
// without counting a failure. It is for polls that were not attempted, such
// as a rollout flag being off: skips must not feed the failure backoff or the
// auto-pause threshold that a real provider rejection uses later.
// shareableErr must already be safe to show to organization members.
func (s *Store) DeferSchedulePoll(ctx context.Context, configID uuid.UUID, schedule string, shareableErr error) error {
	var errStr string
	if shareableErr != nil {
		errStr = shareableErr.Error()
	}
	rows, err := s.repo.DeferSyncSchedule(ctx, repo.DeferSyncScheduleParams{
		AiIntegrationConfigID: configID,
		Schedule:              schedule,
		NextPollAfter:         conv.ToPGTimestamptz(time.Now().UTC().Add(pollIntervalForSchedule(schedule))),
		LastPollError:         conv.ToPGTextEmpty(conv.TruncateString(errStr, maxUsagePollErrorMessage)),
	})
	if err != nil {
		return fmt.Errorf("defer ai integration sync schedule: %w", err)
	}
	if rows == 0 {
		return fmt.Errorf("defer ai integration sync schedule: no %s schedule for config %s", schedule, configID)
	}
	return nil
}

func (s *Store) RecordUsagePollFailure(ctx context.Context, configID uuid.UUID, provider string, t time.Time, shareableErr error) error {
	return s.RecordSchedulePollFailure(ctx, configID, provider, t, shareableErr, 0)
}

// epochTime is the never-synced watermark sentinel for time-kind schedules
// and the "due immediately" next_poll_after for newly created ones.
func epochTime() time.Time {
	return time.Unix(0, 0).UTC()
}

func normalizeNeverSyncedTimeCheckpoint(cfg *Config) {
	if cfg.PollCheckpoint.Partial() || cfg.PollCheckpoint.Watermark.After(epochTime()) {
		return
	}
	cfg.PollCheckpoint.Watermark = time.Time{}
	cfg.PollWatermarkAt = time.Time{}
}

func decodeRowPollCheckpoint(encoded pgtype.Text, legacy pgtype.Timestamptz) (timewindowpoller.PollCheckpoint, error) {
	legacyWatermark := time.Time{}
	if legacy.Valid {
		legacyWatermark = legacy.Time
	}
	if !encoded.Valid {
		checkpoint, err := timewindowpoller.DecodeCheckpoint("", legacyWatermark)
		if err != nil {
			return timewindowpoller.CompletedCheckpoint(time.Time{}), fmt.Errorf("decode legacy poll checkpoint: %w", err)
		}
		return checkpoint, nil
	}
	checkpoint, err := timewindowpoller.DecodeCheckpoint(encoded.String, legacyWatermark)
	if err != nil {
		return timewindowpoller.CompletedCheckpoint(time.Time{}), fmt.Errorf("decode poll checkpoint: %w", err)
	}
	return checkpoint, nil
}

// configFromGetRow builds the config an admin views and edits. A key that
// can't be read, such as one stored under the platform key before these keys
// moved to organization keys, reads as no key: the admin sees it unset and
// can enter a new one. Pollers read keys strictly and fail instead.
func (s *Store) configFromGetRow(ctx context.Context, db repo.DBTX, row repo.GetConfigByOrgAndProviderRow) (Config, error) {
	apiKey, err := s.decryptAPIKey(ctx, db, row.OrganizationID, aiproviderkeys.Stored(row.ApiKeyEncrypted, row.ApiKeyOrgEncrypted))
	if aiproviderkeys.IsUnreadable(err) {
		s.logger.WarnContext(ctx, "ai integration api key is unreadable, showing it as unset",
			attr.SlogError(err),
			attr.SlogOrganizationID(row.OrganizationID),
		)
		apiKey, err = "", nil
	}
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	checkpoint, err := decodeRowPollCheckpoint(row.PollCheckpoint, row.PollWatermarkAt)
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	return Config{
		ID:                     row.ID,
		SyncID:                 row.SyncID,
		OrganizationID:         row.OrganizationID,
		Provider:               row.Provider,
		ProjectID:              row.ProjectID,
		ExternalOrganizationID: conv.FromPGText[string](row.ExternalOrganizationID),
		Settings:               decodeProviderSettings(row.Settings),
		BillingMode:            conv.FromPGTextOrEmpty[string](row.BillingMode),
		APIKey:                 apiKey,
		Enabled:                row.Enabled,
		PollWatermarkAt:        checkpoint.Watermark,
		PollCheckpoint:         checkpoint,
		NextPollAfter:          row.NextPollAfter.Time,
		LastPollError:          row.LastPollError.String,
		LastPollFailedAt:       row.LastPollFailedAt.Time,
		LastPollSuccessAt:      row.LastPollSuccessAt.Time,
		ConsecutiveFailures:    row.ConsecutiveFailures,
		LastCursor:             row.LastCursorID.String,
		CreatedAt:              row.CreatedAt.Time,
		UpdatedAt:              row.UpdatedAt.Time,
	}, nil
}

func (s *Store) configFromListRow(ctx context.Context, db repo.DBTX, row repo.ListEnabledConfigsByProviderRow) (Config, error) {
	apiKey, err := s.decryptAPIKey(ctx, db, row.OrganizationID, aiproviderkeys.Stored(row.ApiKeyEncrypted, row.ApiKeyOrgEncrypted))
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	checkpoint, err := decodeRowPollCheckpoint(row.PollCheckpoint, row.PollWatermarkAt)
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	return Config{
		ID:                     row.ID,
		SyncID:                 row.SyncID,
		OrganizationID:         row.OrganizationID,
		Provider:               row.Provider,
		ProjectID:              row.ProjectID,
		ExternalOrganizationID: conv.FromPGText[string](row.ExternalOrganizationID),
		Settings:               decodeProviderSettings(row.Settings),
		BillingMode:            conv.FromPGTextOrEmpty[string](row.BillingMode),
		APIKey:                 apiKey,
		Enabled:                row.Enabled,
		PollWatermarkAt:        checkpoint.Watermark,
		PollCheckpoint:         checkpoint,
		NextPollAfter:          row.NextPollAfter.Time,
		LastPollError:          row.LastPollError.String,
		LastPollFailedAt:       row.LastPollFailedAt.Time,
		LastPollSuccessAt:      row.LastPollSuccessAt.Time,
		ConsecutiveFailures:    row.ConsecutiveFailures,
		LastCursor:             row.LastCursorID.String,
		CreatedAt:              row.CreatedAt.Time,
		UpdatedAt:              row.UpdatedAt.Time,
	}, nil
}

func (s *Store) configFromUsagePollConfigRow(ctx context.Context, db repo.DBTX, row repo.GetUsagePollConfigByIDRow) (Config, error) {
	apiKey, err := s.decryptAPIKey(ctx, db, row.OrganizationID, aiproviderkeys.Stored(row.ApiKeyEncrypted, row.ApiKeyOrgEncrypted))
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	checkpoint, err := decodeRowPollCheckpoint(row.PollCheckpoint, row.PollWatermarkAt)
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	return Config{
		ID:                     row.ID,
		SyncID:                 row.SyncID,
		OrganizationID:         row.OrganizationID,
		Provider:               row.Provider,
		ProjectID:              row.ProjectID,
		ExternalOrganizationID: conv.FromPGText[string](row.ExternalOrganizationID),
		Settings:               decodeProviderSettings(row.Settings),
		BillingMode:            conv.FromPGTextOrEmpty[string](row.BillingMode),
		APIKey:                 apiKey,
		Enabled:                row.Enabled,
		PollWatermarkAt:        checkpoint.Watermark,
		PollCheckpoint:         checkpoint,
		NextPollAfter:          row.NextPollAfter.Time,
		LastPollError:          row.LastPollError.String,
		LastPollFailedAt:       row.LastPollFailedAt.Time,
		LastPollSuccessAt:      row.LastPollSuccessAt.Time,
		ConsecutiveFailures:    row.ConsecutiveFailures,
		LastCursor:             row.LastCursorID.String,
		CreatedAt:              row.CreatedAt.Time,
		UpdatedAt:              row.UpdatedAt.Time,
	}, nil
}

func (s *Store) configFromUsagePollConfigBySyncIDRow(ctx context.Context, db repo.DBTX, row repo.GetUsagePollConfigBySyncIDRow) (Config, error) {
	apiKey, err := s.decryptAPIKey(ctx, db, row.OrganizationID, aiproviderkeys.Stored(row.ApiKeyEncrypted, row.ApiKeyOrgEncrypted))
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	checkpoint, err := decodeRowPollCheckpoint(row.PollCheckpoint, row.PollWatermarkAt)
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	return Config{
		ID:                     row.ID,
		SyncID:                 row.SyncID,
		OrganizationID:         row.OrganizationID,
		Provider:               row.Provider,
		ProjectID:              row.ProjectID,
		ExternalOrganizationID: conv.FromPGText[string](row.ExternalOrganizationID),
		Settings:               decodeProviderSettings(row.Settings),
		BillingMode:            conv.FromPGTextOrEmpty[string](row.BillingMode),
		APIKey:                 apiKey,
		Enabled:                row.Enabled,
		PollWatermarkAt:        checkpoint.Watermark,
		PollCheckpoint:         checkpoint,
		NextPollAfter:          row.NextPollAfter.Time,
		LastPollError:          row.LastPollError.String,
		LastPollFailedAt:       row.LastPollFailedAt.Time,
		LastPollSuccessAt:      row.LastPollSuccessAt.Time,
		ConsecutiveFailures:    row.ConsecutiveFailures,
		LastCursor:             row.LastCursorID.String,
		CreatedAt:              row.CreatedAt.Time,
		UpdatedAt:              row.UpdatedAt.Time,
	}, nil
}

func (s *Store) configFromProviderUsagePollConfigByIDRow(ctx context.Context, db repo.DBTX, row repo.GetProviderUsagePollConfigByIDRow) (Config, error) {
	apiKey, err := s.decryptAPIKey(ctx, db, row.OrganizationID, aiproviderkeys.Stored(row.ApiKeyEncrypted, row.ApiKeyOrgEncrypted))
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	checkpoint, err := decodeRowPollCheckpoint(row.PollCheckpoint, row.PollWatermarkAt)
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	return Config{
		ID:                     row.ID,
		SyncID:                 row.SyncID,
		OrganizationID:         row.OrganizationID,
		Provider:               row.Provider,
		ProjectID:              row.ProjectID,
		ExternalOrganizationID: conv.FromPGText[string](row.ExternalOrganizationID),
		Settings:               decodeProviderSettings(row.Settings),
		BillingMode:            conv.FromPGTextOrEmpty[string](row.BillingMode),
		APIKey:                 apiKey,
		Enabled:                row.Enabled,
		PollWatermarkAt:        checkpoint.Watermark,
		PollCheckpoint:         checkpoint,
		NextPollAfter:          row.NextPollAfter.Time,
		LastPollError:          row.LastPollError.String,
		LastPollFailedAt:       row.LastPollFailedAt.Time,
		LastPollSuccessAt:      row.LastPollSuccessAt.Time,
		ConsecutiveFailures:    row.ConsecutiveFailures,
		LastCursor:             row.LastCursorID.String,
		CreatedAt:              row.CreatedAt.Time,
		UpdatedAt:              row.UpdatedAt.Time,
	}, nil
}

func (s *Store) configFromRows(ctx context.Context, db repo.DBTX, row repo.AiIntegrationConfig, syncRow repo.EnsureSyncRow) (Config, error) {
	apiKey, err := s.decryptAPIKey(ctx, db, row.OrganizationID, aiproviderkeys.Stored(row.ApiKeyEncrypted, row.ApiKeyOrgEncrypted))
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	checkpoint, err := decodeRowPollCheckpoint(syncRow.PollCheckpoint, syncRow.PollWatermarkAt)
	if err != nil {
		return emptyConfig(row.OrganizationID, row.Provider), err
	}
	return Config{
		ID:                     row.ID,
		SyncID:                 syncRow.ID,
		OrganizationID:         row.OrganizationID,
		Provider:               row.Provider,
		ProjectID:              row.ProjectID,
		ExternalOrganizationID: conv.FromPGText[string](row.ExternalOrganizationID),
		Settings:               decodeProviderSettings(row.Settings),
		BillingMode:            conv.FromPGTextOrEmpty[string](row.BillingMode),
		APIKey:                 apiKey,
		Enabled:                row.Enabled,
		PollWatermarkAt:        checkpoint.Watermark,
		PollCheckpoint:         checkpoint,
		NextPollAfter:          syncRow.NextPollAfter.Time,
		LastPollError:          syncRow.LastPollError.String,
		LastPollFailedAt:       syncRow.LastPollFailedAt.Time,
		LastPollSuccessAt:      syncRow.LastPollSuccessAt.Time,
		ConsecutiveFailures:    syncRow.ConsecutiveFailures,
		LastCursor:             syncRow.LastCursorID.String,
		CreatedAt:              row.CreatedAt.Time,
		UpdatedAt:              row.UpdatedAt.Time,
	}, nil
}

// storeAPIKey seals plaintext under the organization's key and stores it on
// config id, in the caller's transaction. A platform-key copy already on the
// row stays as it was.
func (s *Store) storeAPIKey(ctx context.Context, dbtx repo.DBTX, orgID string, id uuid.UUID, plaintext []byte) (repo.AiIntegrationConfig, error) {
	q := repo.New(dbtx)
	var row repo.AiIntegrationConfig
	err := s.keys.Store(ctx, dbtx, orgID, aiproviderkeys.AIIntegrationConfigs, plaintext, func(ctx context.Context, copies orgencryption.Copies, generation int64) (bool, error) {
		stored, err := q.SetConfigAPIKey(ctx, repo.SetConfigAPIKeyParams{OrgCopy: copies.Org, ID: id, OrganizationID: orgID, DecidedGeneration: generation})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("set ai integration api key: %w", err)
		}
		row = stored
		return true, nil
	})
	if err != nil {
		return repo.AiIntegrationConfig{}, apiKeyError(err, "encrypt ai integration api key")
	}
	return row, nil
}

// decryptAPIKey opens a row's API key. A row whose only copy is an empty
// platform copy has no key. db is the caller's transaction, or nil.
func (s *Store) decryptAPIKey(ctx context.Context, db repo.DBTX, orgID string, stored orgencryption.Copies) (string, error) {
	if !stored.Org.Valid && stored.Platform.String == "" {
		return "", nil
	}
	plaintext, err := s.keys.Open(ctx, db, orgID, aiproviderkeys.AIIntegrationConfigs, stored)
	if err != nil {
		return "", apiKeyError(err, "decrypt ai integration api key")
	}
	return string(plaintext), nil
}

// apiKeyError maps an aiproviderkeys error: a write that matched no row is a
// conflict, and the rest follows aiproviderkeys.Error.
func apiKeyError(err error, msg string) *oops.ShareableError {
	if errors.Is(err, aiproviderkeys.ErrNotStored) {
		return oops.E(oops.CodeConflict, err, "The integration changed while saving. Reload and try again.")
	}
	return aiproviderkeys.Error(err, msg)
}

func emptyConfig(orgID string, provider string) Config {
	return Config{
		ID:                     uuid.Nil,
		SyncID:                 uuid.Nil,
		OrganizationID:         orgID,
		Provider:               provider,
		ProjectID:              uuid.Nil,
		ExternalOrganizationID: nil,
		Settings:               ProviderSettings{DelegatedUser: "", OrgUnitID: "", OrgUnitPath: ""},
		BillingMode:            "",
		APIKey:                 "",
		Enabled:                false,
		PollWatermarkAt:        time.Time{},
		PollCheckpoint:         timewindowpoller.CompletedCheckpoint(time.Time{}),
		NextPollAfter:          time.Time{},
		LastPollError:          "",
		LastPollFailedAt:       time.Time{},
		LastPollSuccessAt:      time.Time{},
		ConsecutiveFailures:    0,
		LastCursor:             "",
		CreatedAt:              time.Time{},
		UpdatedAt:              time.Time{},
	}
}

// ProviderSettings is the non-secret, admin-visible configuration stored in
// ai_integration_configs.settings. Only gemini_compliance uses it today.
type ProviderSettings struct {
	// DelegatedUser is the Workspace admin the Gemini service account acts as.
	DelegatedUser string `json:"delegated_user,omitempty"`
	// OrgUnitID scopes Gemini exports; the root unit covers the organization.
	OrgUnitID string `json:"org_unit_id,omitempty"`
	// OrgUnitPath is the selected unit's path, kept for display.
	OrgUnitPath string `json:"org_unit_path,omitempty"`
}

// decodeProviderSettings reads stored settings. Only this package writes the
// column, after validation, so unreadable JSON decodes as empty settings and
// the provider's own checks report what is missing.
func decodeProviderSettings(raw []byte) ProviderSettings {
	var settings ProviderSettings
	if len(raw) == 0 || json.Unmarshal(raw, &settings) != nil {
		return ProviderSettings{DelegatedUser: "", OrgUnitID: "", OrgUnitPath: ""}
	}
	return settings
}

func validateGeminiConfig(apiKey string, settings ProviderSettings, matterID *string) error {
	if err := geminivault.ParseServiceAccount(apiKey); err != nil {
		return oops.E(oops.CodeInvalid, nil, "api_key must be a valid Google service account JSON key file with an RSA private key of at least 2048 bits and a Google token endpoint")
	}
	if err := geminivault.ValidateDelegatedUser(settings.DelegatedUser); err != nil {
		return oops.E(oops.CodeInvalid, nil, "delegated_user must be the email address of a Google Workspace admin")
	}
	if matterID == nil || !chatgptWorkspaceIDPattern.MatchString(strings.TrimSpace(*matterID)) {
		return oops.E(oops.CodeInvalid, nil, "external_organization_id must be a Google Vault matter UUID")
	}
	if (settings.OrgUnitID == "") != (settings.OrgUnitPath == "") {
		return oops.E(oops.CodeInvalid, nil, "org_unit_id must be one of the units listOrgUnits returns")
	}
	return nil
}
