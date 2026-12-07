-- One sync schedule per provider shares its name with the config's provider,
-- so config-level reads join on s.schedule = c.provider. The other schedules
-- (e.g. anthropic_analytics) are read by their own queries.

-- name: GetConfigByOrgAndProvider :one
SELECT
    c.*
  , s.id AS sync_id
  , s.poll_watermark_at
  , s.poll_checkpoint
  , s.next_poll_after
  , s.last_poll_error
  , s.last_poll_failed_at
  , s.last_poll_success_at
  , s.consecutive_failures
  , s.last_cursor_id
  , s.created_at AS sync_created_at
  , s.updated_at AS sync_updated_at
FROM ai_integration_configs c
JOIN ai_integration_syncs s
  ON s.ai_integration_config_id = c.id
 AND s.schedule = c.provider
WHERE c.organization_id = @organization_id
  AND c.provider = @provider
  AND c.deleted IS FALSE;

-- name: CountConfigsByOrganization :one
SELECT count(*)
FROM ai_integration_configs
WHERE organization_id = @organization_id
  AND (@include_deleted::bool OR deleted IS FALSE);

-- name: GetFirstProjectByOrganization :one
SELECT id
FROM projects
WHERE organization_id = @organization_id
  AND deleted IS FALSE
ORDER BY created_at ASC, id ASC
LIMIT 1;

-- name: InsertConfig :one
-- The API key is stored by SetConfigAPIKey in the same transaction.
INSERT INTO ai_integration_configs (
    organization_id
  , provider
  , project_id
  , external_organization_id
  , enabled
  , billing_mode
  , settings
) VALUES (
    @organization_id
  , @provider
  , @project_id
  , @external_organization_id
  , @enabled
  , @billing_mode
  -- Callers without provider settings pass nil; the column is NOT NULL.
  , COALESCE(sqlc.narg(settings)::jsonb, '{}'::jsonb)
)
RETURNING *;

-- name: SetConfigAPIKey :one
-- Stores the API key's organization-key copy, sealed under the decided
-- ai-integration-keys generation. AI integration keys are only stored under
-- organization keys: a copy stored under the platform key before stays in
-- api_key_encrypted as it was. No rows means the config is gone or the
-- generation moved; aiproviderkeys tells the two apart.
UPDATE ai_integration_configs AS c
SET api_key_org_encrypted = sqlc.narg('org_copy')
WHERE c.id = @id
  AND c.organization_id = @organization_id
  AND c.deleted IS FALSE
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = c.organization_id AND t.use_case = 'ai-integration-keys'
    FOR KEY SHARE
  ), 0) = @decided_generation
RETURNING *;

-- name: UpdateConfigSettings :one
UPDATE ai_integration_configs
SET project_id = @project_id,
    external_organization_id = @external_organization_id,
    enabled = @enabled,
    billing_mode = @billing_mode,
    -- nil keeps the saved settings.
    settings = COALESCE(sqlc.narg(settings)::jsonb, settings),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND provider = @provider
  AND deleted IS FALSE
RETURNING *;

-- name: EnsureSync :one
WITH inserted AS (
  INSERT INTO ai_integration_syncs (
      ai_integration_config_id
    , schedule
    , kind
    , poll_watermark_at
    , next_poll_after
  ) VALUES (
      @ai_integration_config_id
    , @schedule
    , @kind
    , @poll_watermark_at
    , @next_poll_after
  )
  ON CONFLICT (ai_integration_config_id, schedule) DO UPDATE SET updated_at = ai_integration_syncs.updated_at
  RETURNING *
)
SELECT *
FROM inserted
UNION ALL
SELECT *
FROM ai_integration_syncs
WHERE ai_integration_config_id = @ai_integration_config_id
  AND schedule = @schedule
LIMIT 1;

-- EnsureProviderSyncSchedules inserts one schedule's sync row for every
-- active config of a provider that is missing it, due immediately with the
-- caller's initial watermark (epoch for time-kind schedules, now for
-- cursor-kind ones). Existing rows are untouched.
-- name: EnsureProviderSyncSchedules :exec
-- orgencryption:unfenced writes ai_integration_syncs; it only reads whether a config holds a key.
INSERT INTO ai_integration_syncs (
    ai_integration_config_id
  , schedule
  , kind
  , poll_watermark_at
  , next_poll_after
)
SELECT c.id, @schedule, @kind, @poll_watermark_at, @next_poll_after
FROM ai_integration_configs c
WHERE c.provider = @provider
  AND c.enabled IS TRUE
  AND c.deleted IS FALSE
  -- Only an organization-key copy can be read: a key held only under the
  -- platform key counts as unset.
  AND c.api_key_org_encrypted IS NOT NULL
ON CONFLICT (ai_integration_config_id, schedule) DO NOTHING;

-- SoftDeleteConfig returns the id of the config it deleted. There is at most
-- one, and none when the provider has no active config.
-- name: SoftDeleteConfig :many
UPDATE ai_integration_configs
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND provider = @provider
  AND deleted IS FALSE
RETURNING id;

-- CopySyncPositions resumes a replaced config's schedules on the config that
-- replaced it. It copies only each schedule's position, and only when both
-- configs have the same scope, the schedule made progress, and its watermark
-- is not before oldest_watermark_at.
-- Due times, failures and pauses stay as the save left them.
-- name: CopySyncPositions :execrows
UPDATE ai_integration_syncs AS dst
SET poll_watermark_at = src.poll_watermark_at,
    poll_checkpoint = src.poll_checkpoint,
    last_cursor_id = src.last_cursor_id,
    updated_at = clock_timestamp()
FROM ai_integration_syncs AS src, ai_integration_configs AS prev, ai_integration_configs AS cur
WHERE prev.id = @from_config_id
  AND cur.id = @to_config_id
  AND src.ai_integration_config_id = prev.id
  AND dst.ai_integration_config_id = cur.id
  AND src.schedule = dst.schedule
  AND src.kind = dst.kind
  AND prev.deleted IS TRUE
  AND cur.deleted IS FALSE
  AND prev.organization_id = cur.organization_id
  AND prev.provider = cur.provider
  -- Only within one scope: the same external organization and org unit.
  AND COALESCE(prev.external_organization_id, '') = COALESCE(cur.external_organization_id, '')
  AND COALESCE(prev.settings->>'org_unit_id', '') = COALESCE(cur.settings->>'org_unit_id', '')
  -- A schedule that never got anywhere has nothing to resume.
  AND (src.last_poll_success_at IS NOT NULL OR src.poll_checkpoint IS NOT NULL OR src.last_cursor_id IS NOT NULL)
  AND src.poll_watermark_at >= @oldest_watermark_at;

-- name: ListEnabledConfigsByProvider :many
SELECT
    c.*
  , s.id AS sync_id
  , s.poll_watermark_at
  , s.poll_checkpoint
  , s.next_poll_after
  , s.last_poll_error
  , s.last_poll_failed_at
  , s.last_poll_success_at
  , s.consecutive_failures
  , s.last_cursor_id
  , s.created_at AS sync_created_at
  , s.updated_at AS sync_updated_at
FROM ai_integration_configs c
JOIN ai_integration_syncs s
  ON s.ai_integration_config_id = c.id
 AND s.schedule = c.provider
WHERE c.provider = @provider
  AND c.enabled IS TRUE
  AND c.deleted IS FALSE
  -- Only an organization-key copy can be read: a key held only under the
  -- platform key counts as unset.
  AND c.api_key_org_encrypted IS NOT NULL
ORDER BY c.organization_id, c.provider;

-- name: ResetUsagePollState :exec
UPDATE ai_integration_syncs
SET poll_watermark_at = @poll_watermark_at,
    poll_checkpoint = NULL,
    next_poll_after = @next_poll_after,
    last_poll_error = NULL,
    last_poll_failed_at = NULL,
    last_poll_success_at = NULL,
    consecutive_failures = 0,
    auto_paused_at = NULL,
    last_cursor_id = NULL,
    updated_at = clock_timestamp()
WHERE ai_integration_config_id = @ai_integration_config_id
  AND schedule = @schedule;

-- name: ListUsagePollCandidates :many
SELECT
    s.id AS sync_id
  , c.organization_id
  , om.slug AS organization_slug
  , c.provider
  , s.schedule
  , s.kind
FROM ai_integration_syncs s
JOIN ai_integration_configs c ON c.id = s.ai_integration_config_id
JOIN organization_metadata om ON om.id = c.organization_id
WHERE c.enabled IS TRUE
  AND c.deleted IS FALSE
  -- Only an organization-key copy can be read: a key held only under the
  -- platform key counts as unset.
  AND c.api_key_org_encrypted IS NOT NULL
  AND s.auto_paused_at IS NULL
  AND s.disabled_at IS NULL
  -- A disabled organization's syncs stay due without being selected, so they
  -- run on the first tick after the organization is re-enabled.
  AND om.disabled_at IS NULL
  AND s.next_poll_after <= @poll_due_before
ORDER BY s.next_poll_after ASC, c.organization_id ASC, s.schedule ASC
LIMIT @limit_count;

-- name: GetUsagePollConfigBySyncID :one
SELECT
    c.*
  , s.id AS sync_id
  , s.schedule
  , s.kind
  , s.poll_watermark_at
  , s.poll_checkpoint
  , s.next_poll_after
  , s.last_poll_error
  , s.last_poll_failed_at
  , s.last_poll_success_at
  , s.consecutive_failures
  , s.last_cursor_id
  , s.created_at AS sync_created_at
  , s.updated_at AS sync_updated_at
  , (om.disabled_at IS NOT NULL)::boolean AS organization_disabled
FROM ai_integration_syncs s
JOIN ai_integration_configs c ON c.id = s.ai_integration_config_id
JOIN organization_metadata om ON om.id = c.organization_id
WHERE s.id = @sync_id
  AND c.enabled IS TRUE
  AND c.deleted IS FALSE
  -- Only an organization-key copy can be read: a key held only under the
  -- platform key counts as unset.
  AND c.api_key_org_encrypted IS NOT NULL;

-- name: GetProviderUsagePollConfigByID :one
SELECT
    c.*
  , s.id AS sync_id
  , s.schedule
  , s.kind
  , s.poll_watermark_at
  , s.poll_checkpoint
  , s.next_poll_after
  , s.last_poll_error
  , s.last_poll_failed_at
  , s.last_poll_success_at
  , s.consecutive_failures
  , s.last_cursor_id
  , s.created_at AS sync_created_at
  , s.updated_at AS sync_updated_at
  , (om.disabled_at IS NOT NULL)::boolean AS organization_disabled
FROM ai_integration_configs c
JOIN ai_integration_syncs s
  ON s.ai_integration_config_id = c.id
 AND s.schedule = c.provider
JOIN organization_metadata om ON om.id = c.organization_id
WHERE c.id = @ai_integration_config_id
  AND c.enabled IS TRUE
  AND c.deleted IS FALSE
  -- Only an organization-key copy can be read: a key held only under the
  -- platform key counts as unset.
  AND c.api_key_org_encrypted IS NOT NULL
LIMIT 1;

-- name: GetUsagePollConfigByID :one
SELECT
    c.*
  , s.id AS sync_id
  , s.poll_watermark_at
  , s.poll_checkpoint
  , s.next_poll_after
  , s.last_poll_error
  , s.last_poll_failed_at
  , s.last_poll_success_at
  , s.consecutive_failures
  , s.last_cursor_id
  , s.created_at AS sync_created_at
  , s.updated_at AS sync_updated_at
  , (om.disabled_at IS NOT NULL)::boolean AS organization_disabled
FROM ai_integration_configs c
JOIN ai_integration_syncs s
  ON s.ai_integration_config_id = c.id
 AND s.schedule = @schedule
JOIN organization_metadata om ON om.id = c.organization_id
WHERE c.id = @ai_integration_config_id
  AND c.enabled IS TRUE
  AND c.deleted IS FALSE
  -- Only an organization-key copy can be read: a key held only under the
  -- platform key counts as unset.
  AND c.api_key_org_encrypted IS NOT NULL;

-- name: RecordUsagePollSuccess :exec
UPDATE ai_integration_syncs
SET poll_watermark_at = @poll_watermark_at,
    poll_checkpoint = NULL,
    next_poll_after = @next_poll_after,
    last_poll_error = NULL,
    last_poll_failed_at = NULL,
    last_poll_success_at = clock_timestamp(),
    consecutive_failures = 0,
    auto_paused_at = NULL,
    last_cursor_id = @last_cursor_id,
    updated_at = clock_timestamp()
WHERE id = @sync_id;

-- name: AdvanceUsagePollCursor :exec
UPDATE ai_integration_syncs
SET last_cursor_id = @last_cursor_id,
    updated_at = clock_timestamp()
WHERE ai_integration_config_id = @ai_integration_config_id
  AND schedule = @schedule;

-- RecordUsagePollFailure increments the schedule's consecutive failure count
-- and, when pause_after is positive and the new count reaches it, pauses the
-- schedule so candidate selection stops re-enqueueing it. Callers pass a zero
-- pause_after for failures that should never pause (e.g. transient errors).
-- Returns rows updated, so callers can tell a recorded failure from one that
-- matched no schedule (a config or sync deleted mid-poll).
-- name: RecordUsagePollFailure :execrows
UPDATE ai_integration_syncs
SET next_poll_after = @next_poll_after,
    last_poll_error = @last_poll_error,
    last_poll_failed_at = clock_timestamp(),
    consecutive_failures = consecutive_failures + 1,
    auto_paused_at = CASE
      WHEN @pause_after::int > 0 AND consecutive_failures + 1 >= @pause_after::int
      THEN clock_timestamp()
      ELSE auto_paused_at
    END,
    updated_at = clock_timestamp()
WHERE ai_integration_config_id = @ai_integration_config_id
  AND schedule = @schedule;

-- DeferSyncSchedule pushes a schedule's next poll out and records why, without
-- counting a failure: the failure streak and auto-pause stay as they were.
-- name: DeferSyncSchedule :execrows
UPDATE ai_integration_syncs
SET next_poll_after = @next_poll_after,
    last_poll_error = @last_poll_error,
    last_poll_failed_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE ai_integration_config_id = @ai_integration_config_id
  AND schedule = @schedule;

-- ClearSyncSchedulePauses lifts any automatic pause on all of a config's
-- schedules and resets their failure streaks. Runs whenever the user saves
-- the integration so a fixed configuration starts polling again. Schedules
-- that were failing also become due immediately: failure backoff can leave
-- next_poll_after hours out, and keeping it would leave a just-fixed
-- integration dark until the backed-off time arrives. Healthy schedules
-- keep their cadence.
-- name: ClearSyncSchedulePauses :one
WITH cleared AS (
  UPDATE ai_integration_syncs
  SET next_poll_after = CASE
        WHEN consecutive_failures > 0 OR auto_paused_at IS NOT NULL
        THEN clock_timestamp()
        ELSE next_poll_after
      END,
      auto_paused_at = NULL,
      consecutive_failures = 0,
      updated_at = clock_timestamp()
  WHERE ai_integration_config_id = @ai_integration_config_id
  RETURNING schedule, next_poll_after, consecutive_failures
)
SELECT next_poll_after, consecutive_failures
FROM cleared
WHERE schedule = @schedule;

-- name: AdvanceWatermark :exec
UPDATE ai_integration_syncs
SET poll_watermark_at = @poll_watermark_at,
    poll_checkpoint = @poll_checkpoint,
    updated_at = clock_timestamp()
WHERE id = @sync_id;

-- RecordPollSuccessKeepWatermark reschedules a sync and clears failure state
-- without touching the watermark or cursor. Used by schedules that advance
-- poll_watermark_at incrementally mid-sync (e.g. anthropic_analytics) rather
-- than once at the end of a successful poll.
-- name: RecordPollSuccessKeepWatermark :exec
UPDATE ai_integration_syncs
SET next_poll_after = @next_poll_after,
    last_poll_error = NULL,
    last_poll_failed_at = NULL,
    last_poll_success_at = clock_timestamp(),
    consecutive_failures = 0,
    auto_paused_at = NULL,
    updated_at = clock_timestamp()
WHERE ai_integration_config_id = @ai_integration_config_id
  AND schedule = @schedule;

-- name: ListSyncSchedules :many
SELECT
    id
  , schedule
  , kind
  , next_poll_after
  , last_poll_error
  , last_poll_failed_at
  , last_poll_success_at
  , consecutive_failures
  , auto_paused_at
  , disabled_at
FROM ai_integration_syncs
WHERE ai_integration_config_id = @ai_integration_config_id
ORDER BY schedule;

-- SetSyncScheduleDisabled records a user's explicit pause (or unpause) of one
-- sync schedule. Distinct from auto_paused_at: only the user flips this flag.
-- Transitioning a schedule from disabled to enabled starts a fresh run: it
-- becomes due immediately when it was failing or auto-paused — failure
-- backoff can leave next_poll_after hours out — its failure streak resets so
-- polling resumes at full cadence instead of continuing the old backoff
-- toward the auto-pause threshold, and any automatic pause lifts, since
-- candidate selection would otherwise never re-enqueue the schedule the user
-- just asked to run. An already-enabled or healthy schedule keeps its
-- next_poll_after, streak, and pause state.
-- name: SetSyncScheduleDisabled :one
UPDATE ai_integration_syncs
SET disabled_at = CASE WHEN @disabled::bool THEN clock_timestamp() ELSE NULL END,
    next_poll_after = CASE
      WHEN NOT @disabled::bool
        AND disabled_at IS NOT NULL
        AND (consecutive_failures > 0 OR auto_paused_at IS NOT NULL)
      THEN clock_timestamp()
      ELSE next_poll_after
    END,
    consecutive_failures = CASE
      WHEN NOT @disabled::bool AND disabled_at IS NOT NULL
      THEN 0
      ELSE consecutive_failures
    END,
    auto_paused_at = CASE
      WHEN NOT @disabled::bool AND disabled_at IS NOT NULL
      THEN NULL
      ELSE auto_paused_at
    END,
    updated_at = clock_timestamp()
WHERE ai_integration_config_id = @ai_integration_config_id
  AND schedule = @schedule
RETURNING *;

-- RetrySyncSchedule makes one schedule due immediately, lifting any automatic
-- pause and clearing its failure state so candidate selection re-enqueues it
-- on the next scheduler tick. The stored error is cleared deliberately — the
-- user acknowledged it by retrying, and a failing poll re-records it. A
-- user-disabled schedule stays disabled.
-- name: RetrySyncSchedule :one
UPDATE ai_integration_syncs
SET next_poll_after = clock_timestamp(),
    auto_paused_at = NULL,
    consecutive_failures = 0,
    last_poll_error = NULL,
    last_poll_failed_at = NULL,
    updated_at = clock_timestamp()
WHERE ai_integration_config_id = @ai_integration_config_id
  AND schedule = @schedule
RETURNING *;

-- name: CountSyncRowsForTest :one
SELECT count(*)
FROM ai_integration_syncs
WHERE ai_integration_config_id = @ai_integration_config_id;

-- Inference hooks are push integrations and deliberately have no poll schedules.
-- name: GetAnthropicInferenceConfig :one
SELECT * FROM ai_integration_configs
WHERE organization_id = @organization_id
  AND provider = 'anthropic_inference'
  AND deleted IS FALSE;

-- The random endpoint identifier is the credential lookup key before signature
-- verification; it does not itself authorize ingestion.
-- organization_disabled is returned rather than filtered so the webhook can
-- answer a disabled organization's signed requests with a fail-closed deny
-- instead of the not-found response Anthropic may treat as allow.
-- name: GetAnthropicInferenceConfigByID :one
SELECT sqlc.embed(c), (om.disabled_at IS NOT NULL)::boolean AS organization_disabled
FROM ai_integration_configs c
JOIN projects p ON p.id = c.project_id AND p.organization_id = c.organization_id
JOIN organization_metadata om ON om.id = c.organization_id
WHERE c.id = @id AND c.provider = 'anthropic_inference'
  AND c.deleted IS FALSE AND p.deleted IS FALSE;

-- Serialize organization-level setup, including concurrent first-time requests.
-- name: LockAnthropicInferenceConfig :exec
SELECT pg_advisory_xact_lock(hashtextextended('anthropic_inference:' || @organization_id::text, 0));

-- name: UpdateAnthropicInferenceConfig :one
-- Stores the signing secrets' organization-key copy, sealed under the decided
-- ai-integration-keys generation. A copy stored under the platform key before
-- stays in api_key_encrypted as it was. No rows means the config is gone or
-- the generation moved; aiproviderkeys tells the two apart.
UPDATE ai_integration_configs AS c
SET api_key_org_encrypted = sqlc.narg('org_copy'),
    enabled = @enabled,
    updated_at = clock_timestamp()
WHERE c.id = @id AND c.organization_id = @organization_id
  AND c.project_id = @project_id AND c.provider = 'anthropic_inference'
  AND c.deleted IS FALSE
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = c.organization_id AND t.use_case = 'ai-integration-keys'
    FOR KEY SHARE
  ), 0) = @decided_generation
RETURNING *;

-- name: DeleteAnthropicInferenceConfig :one
UPDATE ai_integration_configs
SET deleted_at = clock_timestamp(), enabled = false
WHERE organization_id = @organization_id AND project_id = @project_id
  AND provider = 'anthropic_inference' AND deleted IS FALSE
RETURNING *;
