-- Device integration configs are org-scoped (one row per org and provider),
-- so queries here scope by organization_id rather than project_id, matching
-- the aiintegrations service.

-- name: GetConfigByOrgAndProvider :one
SELECT *
FROM device_integration_configs
WHERE organization_id = @organization_id
  AND provider = @provider
  AND deleted IS FALSE;

-- AcquireConfigUpsertLock serializes upserts for one (org, provider) even
-- when no row exists yet — FOR UPDATE cannot lock an absent row, so two
-- concurrent first-time saves would otherwise race to a unique violation.
-- Transaction-scoped: released automatically at commit/rollback.

-- name: AcquireConfigUpsertLock :exec
SELECT pg_advisory_xact_lock(hashtextextended('device_integration_configs:' || @organization_id::text || ':' || @provider::text, 0));

-- GetConfigByOrgAndProviderForUpdate locks the row for the upsert
-- transaction so two concurrent partial saves serialize: the settings merge
-- reads a snapshot that cannot be replaced under it.

-- name: GetConfigByOrgAndProviderForUpdate :one
SELECT *
FROM device_integration_configs
WHERE organization_id = @organization_id
  AND provider = @provider
  AND deleted IS FALSE
FOR UPDATE;

-- InsertConfig creates the config without credentials. The caller stores
-- them through package devicecredentials in the same transaction, so no
-- committed row is ever without them.

-- name: InsertConfig :one
INSERT INTO device_integration_configs (
    organization_id
  , provider
  , settings
  , enabled
) VALUES (
    @organization_id
  , @provider
  , @settings
  , @enabled
)
RETURNING *;

-- Credential rotation updates the row in place rather than replacing it:
-- mdm_devices hang off the config id, and rotating a secret must not orphan
-- the synced fleet inventory. The rotated credentials themselves are stored
-- through package devicecredentials, after UpdateConfigSettings, in the same
-- transaction.

-- name: UpdateConfigSettings :one
UPDATE device_integration_configs
SET settings = @settings,
    enabled = @enabled,
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND provider = @provider
  AND deleted IS FALSE
RETURNING *;

-- name: SoftDeleteConfig :exec
UPDATE device_integration_configs
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND provider = @provider
  AND deleted IS FALSE;

-- name: EnsureSchedule :one
WITH inserted AS (
  INSERT INTO device_integration_schedules (
      device_integration_config_id
    , schedule
  ) VALUES (
      @device_integration_config_id
    , @schedule
  )
  ON CONFLICT (device_integration_config_id, schedule) DO NOTHING
  RETURNING *
)
SELECT *
FROM inserted
UNION ALL
SELECT *
FROM device_integration_schedules
WHERE device_integration_config_id = @device_integration_config_id
  AND schedule = @schedule
LIMIT 1;

-- EnsureSync seeds the sync row due immediately. Both timestamps come from
-- the database clock: due-ness is compared against clock_timestamp() in
-- ListSyncCandidates, and an app-clock value here would make fresh syncs
-- invisible under app/database clock skew.

-- name: EnsureSync :exec
INSERT INTO device_integration_syncs (
    device_integration_schedule_id
  , poll_watermark_at
  , next_poll_after
) VALUES (
    @device_integration_schedule_id
  , clock_timestamp()
  , clock_timestamp()
)
ON CONFLICT (device_integration_schedule_id) DO NOTHING;

-- name: ListSchedulesWithSync :many
SELECT
    sch.id AS schedule_id
  , sch.schedule
  , sch.disabled_at
  , s.poll_watermark_at
  , s.next_poll_after
  , s.last_poll_success_at
  , s.last_poll_failed_at
  , s.last_poll_error
  , s.consecutive_failures
  , s.auto_paused_at
FROM device_integration_schedules sch
JOIN device_integration_syncs s
  ON s.device_integration_schedule_id = sch.id
WHERE sch.device_integration_config_id = @device_integration_config_id
ORDER BY sch.schedule;

-- name: GetScheduleWithSync :one
SELECT
    sch.id AS schedule_id
  , sch.schedule
  , sch.disabled_at
  , s.poll_watermark_at
  , s.next_poll_after
  , s.last_poll_success_at
  , s.last_poll_failed_at
  , s.last_poll_error
  , s.consecutive_failures
  , s.auto_paused_at
FROM device_integration_schedules sch
JOIN device_integration_syncs s
  ON s.device_integration_schedule_id = sch.id
WHERE sch.device_integration_config_id = @device_integration_config_id
  AND sch.schedule = @schedule;

-- SetScheduleDisabled writes user intent onto the schedule row. Only this
-- query (driven by the user) touches disabled_at; config saves and poller
-- writes never do.

-- name: SetScheduleDisabled :one
UPDATE device_integration_schedules
SET disabled_at = CASE WHEN @disabled::bool THEN clock_timestamp() ELSE NULL END,
    updated_at = clock_timestamp()
WHERE device_integration_config_id = @device_integration_config_id
  AND schedule = @schedule
RETURNING *;

-- ClearAutoPauses lifts machine-initiated pauses across a config's sync rows.
-- Saving the integration is the user's "try again" signal; user-initiated
-- disabled_at on the schedule rows is deliberately untouched.

-- name: ClearAutoPauses :exec
UPDATE device_integration_syncs s
SET auto_paused_at = NULL,
    consecutive_failures = 0,
    updated_at = clock_timestamp()
FROM device_integration_schedules sch
WHERE s.device_integration_schedule_id = sch.id
  AND sch.device_integration_config_id = @device_integration_config_id
  AND s.auto_paused_at IS NOT NULL;

-- ResetSyncStateForConfig gives a config's schedules a clean slate after a
-- credential rotation: stale failure state must not keep rendering "failed"
-- after the admin fixed the credential, and last_push_digest must not
-- short-circuit the first push to a newly pointed-at vendor account. The
-- watermark is deliberately untouched (it is the mark-missing cutoff, and
-- device inventory continuity survives rotation); user disabled_at lives on
-- the schedule rows and is never touched here.

-- name: ResetSyncStateForConfig :exec
UPDATE device_integration_syncs s
SET auto_paused_at = NULL,
    consecutive_failures = 0,
    consecutive_auth_rejections = 0,
    last_poll_error = NULL,
    last_poll_failed_at = NULL,
    last_push_digest = NULL,
    next_poll_after = clock_timestamp(),
    updated_at = clock_timestamp()
FROM device_integration_schedules sch
WHERE s.device_integration_schedule_id = sch.id
  AND sch.device_integration_config_id = @device_integration_config_id;

-- Enabling a connection means "sync now": mark every schedule due without
-- disturbing failure history or the push digest (unlike the full reset a
-- credential rotation performs).
-- name: MarkConfigSyncsDue :exec
UPDATE device_integration_syncs s
SET next_poll_after = clock_timestamp(),
    updated_at = clock_timestamp()
FROM device_integration_schedules sch
WHERE s.device_integration_schedule_id = sch.id
  AND sch.device_integration_config_id = @device_integration_config_id;

-- RetrySchedule makes one schedule due immediately, lifting any automatic
-- pause and clearing its failure state. The stored error is cleared
-- deliberately — the user acknowledged it by retrying, and a failing sync
-- re-records it. A user-disabled schedule stays disabled.

-- name: RetrySchedule :one
UPDATE device_integration_syncs s
SET auto_paused_at = NULL,
    consecutive_failures = 0,
    consecutive_auth_rejections = 0,
    last_poll_error = NULL,
    last_poll_failed_at = NULL,
    next_poll_after = clock_timestamp(),
    updated_at = clock_timestamp()
FROM device_integration_schedules sch
WHERE s.device_integration_schedule_id = sch.id
  AND sch.device_integration_config_id = @device_integration_config_id
  AND sch.schedule = @schedule
RETURNING s.*;

-- Coverage classifies each present (non-missing) device of the org's live
-- configs against agent heartbeats. There are two matching modes, selected by
-- the @device_level parameter (the caller resolves feature.FlagDeviceLevelCoverage):
--
--   device-level  the device's hardware serial against device_agent_device_syncs
--                 (LOWER(serial_number) on both sides), falling back to email
--   user-level    the MDM-reported assigned-user email against device_agent_syncs
--                 (LOWER(email) on both sides) — the pre-DNO-643 behavior
--
-- Buckets, in precedence order:
--
--   missing             the device stopped appearing in MDM inventory
--   agent_active        the agent heartbeat is within the window
--   agent_stale         an agent is known, but it went quiet (drift)
--   agent_other_device  device-level only: the assigned user runs the agent,
--                       just not on this machine
--   no_email            the MDM reported no assigned-user email
--   no_agent            email resolves to an org member with no agent at all
--   unresolved_email    email matches neither an agent user nor an org member
--
-- Two precedence details matter. A serial match outranks no_email: a device
-- with no assigned user in the MDM is still legible when its own agent reports
-- in, which is most of what device-level matching buys. And agent_other_device
-- is deliberately distinct from no_agent — "installed, wrong machine" and
-- "never installed" need different remediation.
--
-- Under user-level matching the heartbeat attests only that the assigned USER
-- runs the agent somewhere, never that this device does.
--
-- A fresh state report (device_agent_state_reports) counts as a sign of life
-- alongside the heartbeat. The kill switch stops a blocked agent build from
-- polling while it keeps reporting, and without this the device would read
-- as agent_stale exactly when it is reporting why.
--
-- policy_state then refines agent_active by what the agent reports it
-- enforces, without renaming the bucket:
--
--   unreported  no report within the window (an agent that predates reporting)
--   halted      the kill switch stopped enforcement on a blocked build
--   attested    the report applies the etag last served to the reporting user
--   outdated    it reports a different etag, or none
--
-- The report that answers for a device follows the bucket's own matching: this
-- machine's report under device-level matching (preferring its assigned user's
-- daemon on a shared machine), otherwise the assigned user's latest from any
-- machine. A machine with its own heartbeat never borrows another machine's
-- report through the email fallback.
-- Nor does any machine take, through that fallback, a report that names a
-- different serial or comes from a different OS family: the user runs the
-- agent on another machine, and its policy state is not this one's.

-- name: GetCoverageCounts :one
-- Counts read the lateral's bucket rather than restating its predicates, so
-- the aggregate and the per-row list in ListManagedDevices cannot disagree.
SELECT
    count(*) FILTER (WHERE cov.coverage_bucket = 'missing') AS missing
  , count(*) FILTER (WHERE cov.coverage_bucket = 'no_email') AS no_email
  , count(*) FILTER (WHERE cov.coverage_bucket = 'agent_active') AS agent_active
  , count(*) FILTER (WHERE cov.coverage_bucket = 'agent_stale') AS agent_stale
  , count(*) FILTER (WHERE cov.coverage_bucket = 'agent_other_device') AS agent_other_device
    -- How many of the agent_active devices are backed by their OWN heartbeat.
    -- agent_active is reachable via the email fallback even in device-level
    -- mode, so without this the caller cannot tell whether "active" means
    -- "this machine reported" for every device or only for some — and would
    -- have to state the strong claim for all of them.
    -- The bucket guard is load-bearing, not decoration. A device retired from
    -- MDM keeps bucket 'missing' while its agent may still be installed and
    -- reporting, so without it this count could EXCEED agent_active and the
    -- caller's equality check would never match again — permanently printing
    -- the weaker claim for an org whose every active device is serial-attested.
  , count(*) FILTER (WHERE cov.coverage_bucket = 'agent_active' AND @device_level::boolean AND GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END) >= @active_cutoff::timestamptz) AS agent_active_device_attested
  , count(*) FILTER (WHERE cov.coverage_bucket = 'no_agent') AS no_agent
  , count(*) FILTER (WHERE cov.coverage_bucket = 'unresolved_email') AS unresolved_email
  , count(*) FILTER (WHERE pol.policy_state = 'attested') AS policy_attested
  , count(*) FILTER (WHERE pol.policy_state = 'outdated') AS policy_outdated
  , count(*) FILTER (WHERE pol.policy_state = 'unreported') AS policy_unreported
  , count(*) FILTER (WHERE pol.policy_state = 'halted') AS enforcement_halted
    -- Present devices only. A device the MDM stopped reporting is no longer
    -- one the organization can cover, so counting it would hold the coverage
    -- percentage down until the device expires; missing reports it apart.
  , count(*) FILTER (WHERE cov.coverage_bucket <> 'missing') AS total
FROM mdm_devices d
JOIN device_integration_configs c
  ON c.id = d.device_integration_config_id
 AND c.deleted IS FALSE
LEFT JOIN device_agent_syncs das
  ON das.organization_id = d.organization_id
 AND LOWER(das.email) = LOWER(d.user_email)
LEFT JOIN device_agent_device_syncs dads
  ON dads.organization_id = d.organization_id
 AND LOWER(dads.serial_number) = LOWER(d.serial_number)
-- The state report that answers for this device; see the header for which.
LEFT JOIN LATERAL (
  SELECT
      r.id
    , r.email
    , r.reported_at
    , r.applied_etag
    , r.applied_at
    , r.enforcement_halted
    , r.current_blocked
    , r.speakeasyd_version
    , r.speakeasy_version
    , r.speakeasy_ui_version
    , r.os
    , r.arch
    , r.tools
    , coalesce(@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number), false) AS by_serial
  FROM device_agent_state_reports r
  WHERE r.organization_id = d.organization_id
    -- report-match:begin
    AND (
      (@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number))
      OR (NOT (@device_level::boolean AND dads.id IS NOT NULL) AND LOWER(r.email) = LOWER(d.user_email)
          -- The email fallback never takes a report that came from another machine:
          -- one naming a different serial, or a different OS family.
          AND (r.serial_number IS NULL OR LOWER(r.serial_number) = LOWER(d.serial_number))
          -- An OS the MDM names but we don't classify matches anything.
          AND (r.os IS NULL OR coalesce(
            CASE
              WHEN LOWER(d.os_name) LIKE 'mac%' OR LOWER(d.os_name) IN ('osx', 'os x') THEN 'darwin'
              WHEN LOWER(d.os_name) LIKE 'windows%' THEN 'windows'
              WHEN LOWER(d.os_name) LIKE '%linux%' THEN 'linux'
              WHEN LOWER(d.os_name) IN ('ios', 'ipados', 'iphone', 'ipad', 'tvos', 'visionos') THEN 'ios'
              WHEN LOWER(d.os_name) LIKE 'android%' THEN 'android'
            END, LOWER(r.os)) = LOWER(r.os)))
    )
  ORDER BY
      coalesce(@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number), false) DESC
    , coalesce(LOWER(r.email) = LOWER(d.user_email), false) DESC
    , r.reported_at DESC
  LIMIT 1
    -- report-match:end
) rpt ON TRUE
LEFT JOIN device_agent_syncs served
  ON served.organization_id = d.organization_id
 AND LOWER(served.email) = LOWER(rpt.email)
-- Positive evidence for the agent_other_device bucket: a fresh heartbeat from
-- this user on a DIFFERENT machine. LIMIT 1 because existence is the whole
-- question.
LEFT JOIN LATERAL (
  SELECT 1 AS found
  FROM device_agent_device_syncs o
  WHERE o.organization_id = d.organization_id
    AND LOWER(o.email) = LOWER(d.user_email)
    AND LOWER(o.serial_number) IS DISTINCT FROM LOWER(d.serial_number)
    AND o.last_seen_at >= @active_cutoff::timestamptz
  LIMIT 1
) other ON TRUE
CROSS JOIN LATERAL (
  SELECT CASE
    WHEN d.missing_since IS NOT NULL THEN 'missing'
    -- Device-level: this machine's own heartbeat or report answers for it, and
    -- outranks everything email-based including no_email — a device the MDM
    -- records with no assigned user is still legible when its own agent
    -- reports in. GREATEST ignores the NULL of whichever signal is absent.
    WHEN @device_level::boolean AND GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END) >= @active_cutoff::timestamptz THEN 'agent_active'
    WHEN @device_level::boolean AND (dads.id IS NOT NULL OR rpt.by_serial) THEN 'agent_stale'
    -- Device-level only, and it requires POSITIVE evidence: the assigned user
    -- has a fresh heartbeat from a different serial-identified machine, so
    -- this one is a real gap. Without that evidence we must NOT land here —
    -- an agent that reports no serial is indistinguishable from one running
    -- on another machine, and guessing "elsewhere" would tell an admin to
    -- reinstall on a device already running the agent.
    WHEN @device_level::boolean AND dads.id IS NULL AND other.found IS NOT NULL THEN 'agent_other_device'
    -- Shared fallback, identical in both modes. This is what keeps the two
    -- consistent: a device with only a user-level heartbeat stays
    -- agent_active (the evidence push says the same thing, at "user"
    -- attestation), so enabling device-level matching can never demote a
    -- covered fleet to 0%. A serial-matched report returned above, so rpt
    -- here is the assigned user's.
    WHEN coalesce(d.user_email, '') = '' THEN 'no_email'
    WHEN GREATEST(das.last_seen_at, rpt.reported_at) >= @active_cutoff::timestamptz THEN 'agent_active'
    WHEN das.id IS NOT NULL OR rpt.id IS NOT NULL THEN 'agent_stale'
    WHEN d.user_id IS NOT NULL THEN 'no_agent'
    ELSE 'unresolved_email'
  END AS coverage_bucket
) cov
CROSS JOIN LATERAL (
  SELECT CASE
    WHEN cov.coverage_bucket <> 'agent_active' THEN NULL
    WHEN rpt.id IS NULL OR rpt.reported_at < @active_cutoff::timestamptz THEN 'unreported'
    WHEN rpt.enforcement_halted THEN 'halted'
    WHEN rpt.applied_etag = served.served_etag THEN 'attested'
    -- Includes a user the server has not served since it began recording
    -- served etags; every poll records one, so that lasts one poll.
    ELSE 'outdated'
  END AS policy_state
) pol
WHERE d.organization_id = @organization_id
  AND (sqlc.narg('provider')::text IS NULL OR c.provider = sqlc.narg('provider')::text);

-- When scoped to one provider, "unmanaged" means no managed device from THAT
-- provider — an agent user covered only by a different MDM still counts.

-- name: CountUnmanagedAgentUsers :one
SELECT count(*)
FROM device_agent_syncs das
WHERE das.organization_id = @organization_id
  AND NOT EXISTS (
    SELECT 1
    FROM mdm_devices d
    JOIN device_integration_configs c
      ON c.id = d.device_integration_config_id
     AND c.deleted IS FALSE
    WHERE d.organization_id = das.organization_id
      AND d.missing_since IS NULL
      AND LOWER(d.user_email) = LOWER(das.email)
      AND (sqlc.narg('provider')::text IS NULL OR c.provider = sqlc.narg('provider')::text)
  )
  -- Under device-level matching the email link is no longer the only way an
  -- agent user can be managed: one of their machines may be in inventory
  -- under a different email, or none at all. Without this escape hatch the
  -- tile would report a user as having no managed device while the coverage
  -- list shows that very device as active.
  -- Written as a top-level NOT EXISTS with the flag INSIDE, not as
  -- NOT (@device_level AND EXISTS (...)). Nesting the sublink under NOT(AND ...)
  -- blocks pull_up_sublinks (it runs before const-folding, so even a literal
  -- true does not help): Postgres falls back to a hashed SubPlan and hoists the
  -- correlation quals into hash keys, leaving the scans with no organization_id
  -- predicate — so it reads EVERY tenant's rows on a user-facing dashboard
  -- call. At top level it plans as an org-scoped anti-join over the serial
  -- indexes, and degenerates to a cheap constant-false scan when the flag is off.
  AND NOT EXISTS (
    SELECT 1
    FROM device_agent_device_syncs dads
    JOIN mdm_devices d2
      ON d2.organization_id = dads.organization_id
     AND LOWER(d2.serial_number) = LOWER(dads.serial_number)
     AND d2.missing_since IS NULL
    JOIN device_integration_configs c2
      ON c2.id = d2.device_integration_config_id
     AND c2.deleted IS FALSE
    WHERE @device_level::boolean
      AND dads.organization_id = @organization_id
      AND LOWER(dads.email) = LOWER(das.email)
      AND (sqlc.narg('provider')::text IS NULL OR c2.provider = sqlc.narg('provider')::text)
  );

-- ListManagedDevices pages the org's device inventory newest-first by id
-- (UUIDv7, so id order is creation order) with an `id <` cursor, computing
-- each device's coverage bucket with the same rules as GetCoverageCounts.
-- The optional bucket filter accepts the bucket names plus 'missing'.

-- name: ListManagedDevices :many
SELECT
    d.*
  , c.provider
    -- Show the heartbeat that classified the row: under device-level matching
    -- a serial match is what makes the device active, so surfacing the user's
    -- timestamp instead would contradict the bucket beside it.
  , (CASE
      WHEN @device_level::boolean AND (dads.id IS NOT NULL OR rpt.by_serial) THEN GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END)
      ELSE GREATEST(das.last_seen_at, rpt.reported_at)
    END)::timestamptz AS agent_last_seen_at
  , cov.coverage_bucket
    -- Empty rather than NULL outside agent_active, and has_report rather than
    -- the report id: both keep the generated row scannable for devices with no
    -- report.
  , coalesce(pol.policy_state, '')::text AS policy_state
  , (rpt.id IS NOT NULL)::boolean AS has_report
  , coalesce(rpt.by_serial, false)::boolean AS report_by_serial
  , rpt.reported_at AS report_reported_at
  , rpt.applied_etag AS report_applied_etag
  , rpt.applied_at AS report_applied_at
  , coalesce(rpt.enforcement_halted, false) AS report_enforcement_halted
  , coalesce(rpt.current_blocked, false) AS report_current_blocked
  , rpt.speakeasyd_version AS report_speakeasyd_version
  , rpt.speakeasy_version AS report_speakeasy_version
  , rpt.speakeasy_ui_version AS report_speakeasy_ui_version
  , rpt.os AS report_os
  , rpt.arch AS report_arch
  , rpt.tools AS report_tools
  , rpt.drift_counting_since AS report_drift_counting_since
  , rpt.auto_update AS report_auto_update
  , rpt.update_channel AS report_update_channel
  , rpt.pinned_target AS report_pinned_target
  , rpt.last_rollback_at AS report_last_rollback_at
  , rpt.last_rollback_from AS report_last_rollback_from
  , rpt.last_rollback_to AS report_last_rollback_to
FROM mdm_devices d
JOIN device_integration_configs c
  ON c.id = d.device_integration_config_id
 AND c.deleted IS FALSE
LEFT JOIN device_agent_syncs das
  ON das.organization_id = d.organization_id
 AND LOWER(das.email) = LOWER(d.user_email)
LEFT JOIN device_agent_device_syncs dads
  ON dads.organization_id = d.organization_id
 AND LOWER(dads.serial_number) = LOWER(d.serial_number)
-- The state report that answers for this device; see the header for which.
LEFT JOIN LATERAL (
  SELECT
      r.id
    , r.email
    , r.reported_at
    , r.applied_etag
    , r.applied_at
    , r.enforcement_halted
    , r.current_blocked
    , r.speakeasyd_version
    , r.speakeasy_version
    , r.speakeasy_ui_version
    , r.os
    , r.arch
    , r.tools
    , r.drift_counting_since
    , r.auto_update
    , r.update_channel
    , r.pinned_target
    , r.last_rollback_at
    , r.last_rollback_from
    , r.last_rollback_to
    , coalesce(@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number), false) AS by_serial
  FROM device_agent_state_reports r
  WHERE r.organization_id = d.organization_id
    -- report-match:begin
    AND (
      (@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number))
      OR (NOT (@device_level::boolean AND dads.id IS NOT NULL) AND LOWER(r.email) = LOWER(d.user_email)
          -- The email fallback never takes a report that came from another machine:
          -- one naming a different serial, or a different OS family.
          AND (r.serial_number IS NULL OR LOWER(r.serial_number) = LOWER(d.serial_number))
          -- An OS the MDM names but we don't classify matches anything.
          AND (r.os IS NULL OR coalesce(
            CASE
              WHEN LOWER(d.os_name) LIKE 'mac%' OR LOWER(d.os_name) IN ('osx', 'os x') THEN 'darwin'
              WHEN LOWER(d.os_name) LIKE 'windows%' THEN 'windows'
              WHEN LOWER(d.os_name) LIKE '%linux%' THEN 'linux'
              WHEN LOWER(d.os_name) IN ('ios', 'ipados', 'iphone', 'ipad', 'tvos', 'visionos') THEN 'ios'
              WHEN LOWER(d.os_name) LIKE 'android%' THEN 'android'
            END, LOWER(r.os)) = LOWER(r.os)))
    )
  ORDER BY
      coalesce(@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number), false) DESC
    , coalesce(LOWER(r.email) = LOWER(d.user_email), false) DESC
    , r.reported_at DESC
  LIMIT 1
    -- report-match:end
) rpt ON TRUE
LEFT JOIN device_agent_syncs served
  ON served.organization_id = d.organization_id
 AND LOWER(served.email) = LOWER(rpt.email)
-- Positive evidence for the agent_other_device bucket: a fresh heartbeat from
-- this user on a DIFFERENT machine. LIMIT 1 because existence is the whole
-- question.
LEFT JOIN LATERAL (
  SELECT 1 AS found
  FROM device_agent_device_syncs o
  WHERE o.organization_id = d.organization_id
    AND LOWER(o.email) = LOWER(d.user_email)
    AND LOWER(o.serial_number) IS DISTINCT FROM LOWER(d.serial_number)
    AND o.last_seen_at >= @active_cutoff::timestamptz
  LIMIT 1
) other ON TRUE
CROSS JOIN LATERAL (
  -- Kept byte-identical to the CASE in GetCoverageCounts, as are the rpt
  -- lateral and the policy_state CASE. Both the projected columns and the
  -- filters below read these aliases, so what is shown and what is filtered
  -- cannot drift apart.
  SELECT CASE
    WHEN d.missing_since IS NOT NULL THEN 'missing'
    -- Device-level: this machine's own heartbeat or report answers for it, and
    -- outranks everything email-based including no_email — a device the MDM
    -- records with no assigned user is still legible when its own agent
    -- reports in. GREATEST ignores the NULL of whichever signal is absent.
    WHEN @device_level::boolean AND GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END) >= @active_cutoff::timestamptz THEN 'agent_active'
    WHEN @device_level::boolean AND (dads.id IS NOT NULL OR rpt.by_serial) THEN 'agent_stale'
    -- Device-level only, and it requires POSITIVE evidence: the assigned user
    -- has a fresh heartbeat from a different serial-identified machine, so
    -- this one is a real gap. Without that evidence we must NOT land here —
    -- an agent that reports no serial is indistinguishable from one running
    -- on another machine, and guessing "elsewhere" would tell an admin to
    -- reinstall on a device already running the agent.
    WHEN @device_level::boolean AND dads.id IS NULL AND other.found IS NOT NULL THEN 'agent_other_device'
    -- Shared fallback, identical in both modes. This is what keeps the two
    -- consistent: a device with only a user-level heartbeat stays
    -- agent_active (the evidence push says the same thing, at "user"
    -- attestation), so enabling device-level matching can never demote a
    -- covered fleet to 0%. A serial-matched report returned above, so rpt
    -- here is the assigned user's.
    WHEN coalesce(d.user_email, '') = '' THEN 'no_email'
    WHEN GREATEST(das.last_seen_at, rpt.reported_at) >= @active_cutoff::timestamptz THEN 'agent_active'
    WHEN das.id IS NOT NULL OR rpt.id IS NOT NULL THEN 'agent_stale'
    WHEN d.user_id IS NOT NULL THEN 'no_agent'
    ELSE 'unresolved_email'
  END AS coverage_bucket
) cov
CROSS JOIN LATERAL (
  SELECT CASE
    WHEN cov.coverage_bucket <> 'agent_active' THEN NULL
    WHEN rpt.id IS NULL OR rpt.reported_at < @active_cutoff::timestamptz THEN 'unreported'
    WHEN rpt.enforcement_halted THEN 'halted'
    WHEN rpt.applied_etag = served.served_etag THEN 'attested'
    -- Includes a user the server has not served since it began recording
    -- served etags; every poll records one, so that lasts one poll.
    ELSE 'outdated'
  END AS policy_state
) pol
WHERE d.organization_id = @organization_id
  AND (sqlc.narg('provider')::text IS NULL OR c.provider = sqlc.narg('provider')::text)
  AND (sqlc.narg('cursor_id')::uuid IS NULL OR d.id < sqlc.narg('cursor_id')::uuid)
  AND (sqlc.narg('bucket')::text IS NULL OR sqlc.narg('bucket')::text = cov.coverage_bucket)
  AND (sqlc.narg('policy_state')::text IS NULL OR sqlc.narg('policy_state')::text = pol.policy_state)
  -- One person's devices. Both legs are needed and neither subsumes the other:
  -- user_id is only set when the MDM's reported email resolved to a member, so
  -- matching on it alone would drop the devices of someone whose MDM email is
  -- a work alias, while matching on email alone would drop a device whose
  -- assigned email the MDM has since changed.
  AND (
    (COALESCE(cardinality(@user_ids::text[]), 0) = 0 AND COALESCE(cardinality(@user_emails::text[]), 0) = 0)
    OR d.user_id = ANY(@user_ids::text[])
    OR LOWER(d.user_email) = ANY(ARRAY(SELECT LOWER(e) FROM unnest(@user_emails::text[]) AS e))
  )
ORDER BY d.id DESC
LIMIT @page_limit;

-- The fleet is every device the organization can see: each MDM device,
-- classified as above, plus each agent machine no MDM inventory holds. It is
-- what the Devices page lists, so an organization that never connects an MDM
-- still sees its agents.
--
-- Agent machines no inventory holds come in two kinds:
--
--   agent_serial  a machine that reports its serial, from its heartbeat or a
--                 state report; matched against inventory on serial, so it
--                 merges into the MDM row whenever one exists
--   agent_user    an agent that reports no serial; dropped when an MDM device
--                 already counts its user through the email fallback
--
-- Both are only ever agent_active or agent_stale, and their policy_state uses
-- the same CASE as an MDM row. ListFleetDevices and GetFleetCoverageCounts
-- share the CTE between fleet:begin and fleet:end byte for byte, and the
-- bucket and policy CASEs inside it match GetCoverageCounts; fleet_sql_test.go
-- holds them to that. Rows are ordered by row_id, a UUIDv7 from whichever
-- table the row comes from, so one cursor pages across both kinds.

-- name: ListFleetDevices :many
WITH
-- fleet:begin
-- Every MDM device, classified exactly as ListManagedDevices classifies it.
-- via_email marks a device whose bucket came from its assigned user's email
-- rather than its own serial, which is what lets agent_user below drop a
-- serial-less agent the MDM row already counts.
mdm AS (
  SELECT
      d.id AS row_id
    , true AS in_inventory
    , c.provider::text AS provider
    , d.external_id::text AS external_id
    , d.serial_number
    , d.hostname
    , d.os_name
    , d.os_version
    , d.user_email
    , d.user_id
    , d.mdm_last_check_in_at
    , (CASE
        WHEN @device_level::boolean AND (dads.id IS NOT NULL OR rpt.by_serial) THEN GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END)
        ELSE GREATEST(das.last_seen_at, rpt.reported_at)
      END)::timestamptz AS agent_last_seen_at
    , cov.coverage_bucket::text AS coverage_bucket
    , pol.policy_state::text AS policy_state
    , (cov.coverage_bucket = 'agent_active' AND @device_level::boolean AND coalesce(GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END) >= @active_cutoff::timestamptz, false))::boolean AS device_attested
    , (cov.coverage_bucket IN ('agent_active', 'agent_stale') AND NOT (@device_level::boolean AND (dads.id IS NOT NULL OR coalesce(rpt.by_serial, false))))::boolean AS via_email
    , d.missing_since
    , d.first_seen_at
    , d.last_seen_at
    -- A missing device whose own agent still reports is not gone: removing it
    -- would only bring the machine back as agent-only.
    , (d.missing_since IS NOT NULL AND NOT coalesce(GREATEST(dads.last_seen_at, serial_rpt.reported_at) >= @active_cutoff::timestamptz, false))::boolean AS removable
    , GREATEST(d.missing_since, dads.last_seen_at, serial_rpt.reported_at)::timestamptz AS stopped_at
    , rpt.id AS report_id
    , coalesce(rpt.by_serial, false)::boolean AS report_by_serial
    , rpt.reported_at AS report_reported_at
    , rpt.applied_etag AS report_applied_etag
    , rpt.applied_at AS report_applied_at
    , rpt.enforcement_halted AS report_enforcement_halted
    , rpt.current_blocked AS report_current_blocked
    , rpt.speakeasyd_version AS report_speakeasyd_version
    , rpt.speakeasy_version AS report_speakeasy_version
    , rpt.speakeasy_ui_version AS report_speakeasy_ui_version
    , rpt.os AS report_os
    , rpt.arch AS report_arch
    , rpt.tools AS report_tools
    , rpt.drift_counting_since AS report_drift_counting_since
    , rpt.auto_update AS report_auto_update
    , rpt.update_channel AS report_update_channel
    , rpt.pinned_target AS report_pinned_target
    , rpt.last_rollback_at AS report_last_rollback_at
    , rpt.last_rollback_from AS report_last_rollback_from
    , rpt.last_rollback_to AS report_last_rollback_to
  FROM mdm_devices d
  JOIN device_integration_configs c
    ON c.id = d.device_integration_config_id
   AND c.deleted IS FALSE
  LEFT JOIN device_agent_syncs das
    ON das.organization_id = d.organization_id
   AND LOWER(das.email) = LOWER(d.user_email)
  LEFT JOIN device_agent_device_syncs dads
    ON dads.organization_id = d.organization_id
   AND LOWER(dads.serial_number) = LOWER(d.serial_number)
  -- The state report that answers for this device; see the header for which.
  LEFT JOIN LATERAL (
    SELECT
        r.id
      , r.email
      , r.reported_at
      , r.applied_etag
      , r.applied_at
      , r.enforcement_halted
      , r.current_blocked
      , r.speakeasyd_version
      , r.speakeasy_version
      , r.speakeasy_ui_version
      , r.os
      , r.arch
      , r.tools
      , r.drift_counting_since
      , r.auto_update
      , r.update_channel
      , r.pinned_target
      , r.last_rollback_at
      , r.last_rollback_from
      , r.last_rollback_to
      , coalesce(@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number), false) AS by_serial
    FROM device_agent_state_reports r
    WHERE r.organization_id = d.organization_id
      -- report-match:begin
      AND (
        (@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number))
        OR (NOT (@device_level::boolean AND dads.id IS NOT NULL) AND LOWER(r.email) = LOWER(d.user_email)
            -- The email fallback never takes a report that came from another machine:
            -- one naming a different serial, or a different OS family.
            AND (r.serial_number IS NULL OR LOWER(r.serial_number) = LOWER(d.serial_number))
            -- An OS the MDM names but we don't classify matches anything.
            AND (r.os IS NULL OR coalesce(
              CASE
                WHEN LOWER(d.os_name) LIKE 'mac%' OR LOWER(d.os_name) IN ('osx', 'os x') THEN 'darwin'
                WHEN LOWER(d.os_name) LIKE 'windows%' THEN 'windows'
                WHEN LOWER(d.os_name) LIKE '%linux%' THEN 'linux'
                WHEN LOWER(d.os_name) IN ('ios', 'ipados', 'iphone', 'ipad', 'tvos', 'visionos') THEN 'ios'
                WHEN LOWER(d.os_name) LIKE 'android%' THEN 'android'
              END, LOWER(r.os)) = LOWER(r.os)))
      )
    ORDER BY
        coalesce(@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number), false) DESC
      , coalesce(LOWER(r.email) = LOWER(d.user_email), false) DESC
      , r.reported_at DESC
    LIMIT 1
      -- report-match:end
  ) rpt ON TRUE
  LEFT JOIN device_agent_syncs served
    ON served.organization_id = d.organization_id
   AND LOWER(served.email) = LOWER(rpt.email)
  -- The latest report from this serial by anyone, in either matching mode.
  LEFT JOIN LATERAL (
    SELECT max(r.reported_at) AS reported_at
    FROM device_agent_state_reports r
    WHERE r.organization_id = d.organization_id
      AND LOWER(r.serial_number) = LOWER(d.serial_number)
  ) serial_rpt ON TRUE
  LEFT JOIN LATERAL (
    SELECT 1 AS found
    FROM device_agent_device_syncs o
    WHERE o.organization_id = d.organization_id
      AND LOWER(o.email) = LOWER(d.user_email)
      AND LOWER(o.serial_number) IS DISTINCT FROM LOWER(d.serial_number)
      AND o.last_seen_at >= @active_cutoff::timestamptz
    LIMIT 1
  ) other ON TRUE
  CROSS JOIN LATERAL (
    -- bucket:begin
    SELECT CASE
      WHEN d.missing_since IS NOT NULL THEN 'missing'
      -- Device-level: this machine's own heartbeat or report answers for it, and
      -- outranks everything email-based including no_email — a device the MDM
      -- records with no assigned user is still legible when its own agent
      -- reports in. GREATEST ignores the NULL of whichever signal is absent.
      WHEN @device_level::boolean AND GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END) >= @active_cutoff::timestamptz THEN 'agent_active'
      WHEN @device_level::boolean AND (dads.id IS NOT NULL OR rpt.by_serial) THEN 'agent_stale'
      -- Device-level only, and it requires POSITIVE evidence: the assigned user
      -- has a fresh heartbeat from a different serial-identified machine, so
      -- this one is a real gap. Without that evidence we must NOT land here —
      -- an agent that reports no serial is indistinguishable from one running
      -- on another machine, and guessing "elsewhere" would tell an admin to
      -- reinstall on a device already running the agent.
      WHEN @device_level::boolean AND dads.id IS NULL AND other.found IS NOT NULL THEN 'agent_other_device'
      -- Shared fallback, identical in both modes. This is what keeps the two
      -- consistent: a device with only a user-level heartbeat stays
      -- agent_active (the evidence push says the same thing, at "user"
      -- attestation), so enabling device-level matching can never demote a
      -- covered fleet to 0%. A serial-matched report returned above, so rpt
      -- here is the assigned user's.
      WHEN coalesce(d.user_email, '') = '' THEN 'no_email'
      WHEN GREATEST(das.last_seen_at, rpt.reported_at) >= @active_cutoff::timestamptz THEN 'agent_active'
      WHEN das.id IS NOT NULL OR rpt.id IS NOT NULL THEN 'agent_stale'
      WHEN d.user_id IS NOT NULL THEN 'no_agent'
      ELSE 'unresolved_email'
    END AS coverage_bucket
    -- bucket:end
  ) cov
  CROSS JOIN LATERAL (
    -- policy:begin
    SELECT CASE
      WHEN cov.coverage_bucket <> 'agent_active' THEN NULL
      WHEN rpt.id IS NULL OR rpt.reported_at < @active_cutoff::timestamptz THEN 'unreported'
      WHEN rpt.enforcement_halted THEN 'halted'
      WHEN rpt.applied_etag = served.served_etag THEN 'attested'
      -- Includes a user the server has not served since it began recording
      -- served etags; every poll records one, so that lasts one poll.
      ELSE 'outdated'
    END AS policy_state
    -- policy:end
  ) pol
  WHERE d.organization_id = @organization_id
)
-- An agent machine that reports its serial, when no MDM inventory holds that
-- serial. It is one row however many people use it: the heartbeat's user
-- answers for it, as the assigned user does on a shared MDM device. Its id is
-- the oldest of its heartbeat and report rows, so it holds still as the other
-- one arrives.
, agent_serial AS (
  SELECT
      LEAST(dads.id, fr.id) AS row_id
    , false AS in_inventory
    , NULL::text AS provider
    , NULL::text AS external_id
    , coalesce(dads.serial_number, rpt.serial_number) AS serial_number
    , coalesce(dads.hostname, rpt.hostname) AS hostname
    , NULL::text AS os_name
    , NULL::text AS os_version
    , coalesce(dads.email, rpt.email) AS user_email
    , mem.id AS user_id
    , NULL::timestamptz AS mdm_last_check_in_at
    , GREATEST(dads.last_seen_at, latest.reported_at)::timestamptz AS agent_last_seen_at
    , cov.coverage_bucket::text AS coverage_bucket
    , pol.policy_state::text AS policy_state
    , (cov.coverage_bucket = 'agent_active')::boolean AS device_attested
    , false AS via_email
    , NULL::timestamptz AS missing_since
    , LEAST(dads.first_seen_at, fr.created_at)::timestamptz AS first_seen_at
    , GREATEST(dads.last_seen_at, latest.reported_at)::timestamptz AS last_seen_at
    , (cov.coverage_bucket = 'agent_stale')::boolean AS removable
    , GREATEST(dads.last_seen_at, latest.reported_at)::timestamptz AS stopped_at
    , rpt.id AS report_id
    , true AS report_by_serial
    , rpt.reported_at AS report_reported_at
    , rpt.applied_etag AS report_applied_etag
    , rpt.applied_at AS report_applied_at
    , rpt.enforcement_halted AS report_enforcement_halted
    , rpt.current_blocked AS report_current_blocked
    , rpt.speakeasyd_version AS report_speakeasyd_version
    , rpt.speakeasy_version AS report_speakeasy_version
    , rpt.speakeasy_ui_version AS report_speakeasy_ui_version
    , rpt.os AS report_os
    , rpt.arch AS report_arch
    , rpt.tools AS report_tools
    , rpt.drift_counting_since AS report_drift_counting_since
    , rpt.auto_update AS report_auto_update
    , rpt.update_channel AS report_update_channel
    , rpt.pinned_target AS report_pinned_target
    , rpt.last_rollback_at AS report_last_rollback_at
    , rpt.last_rollback_from AS report_last_rollback_from
    , rpt.last_rollback_to AS report_last_rollback_to
  FROM (
    SELECT LOWER(s.serial_number) AS serial
    FROM device_agent_device_syncs s
    WHERE s.organization_id = @organization_id
    UNION
    SELECT LOWER(s.serial_number) AS serial
    FROM device_agent_state_reports s
    WHERE s.organization_id = @organization_id
      AND s.serial_number IS NOT NULL
  ) m
  LEFT JOIN device_agent_device_syncs dads
    ON dads.organization_id = @organization_id
   AND LOWER(dads.serial_number) = m.serial
  LEFT JOIN LATERAL (
    SELECT r.id, r.created_at
    FROM device_agent_state_reports r
    WHERE r.organization_id = @organization_id
      AND LOWER(r.serial_number) = m.serial
    ORDER BY r.id
    LIMIT 1
  ) fr ON TRUE
  -- Its latest report from anyone. The preferred report below answers for
  -- policy, but the machine is quiet only once every user on it is.
  LEFT JOIN LATERAL (
    SELECT max(r.reported_at) AS reported_at
    FROM device_agent_state_reports r
    WHERE r.organization_id = @organization_id
      AND LOWER(r.serial_number) = m.serial
  ) latest ON TRUE
  -- Prefers the heartbeat's user's daemon on a shared machine, then the latest.
  LEFT JOIN LATERAL (
    SELECT r.*
    FROM device_agent_state_reports r
    WHERE r.organization_id = @organization_id
      AND LOWER(r.serial_number) = m.serial
    ORDER BY
        coalesce(LOWER(r.email) = LOWER(dads.email), false) DESC
      , r.reported_at DESC
    LIMIT 1
  ) rpt ON TRUE
  LEFT JOIN device_agent_syncs served
    ON served.organization_id = @organization_id
   AND LOWER(served.email) = LOWER(rpt.email)
  LEFT JOIN LATERAL (
    SELECT u.id
    FROM users u
    JOIN organization_user_relationships our
      ON our.user_id = u.id
    WHERE our.organization_id = @organization_id
      AND our.deleted IS FALSE
      AND LOWER(u.email) = LOWER(coalesce(dads.email, rpt.email))
      AND u.deleted_at IS NULL
    ORDER BY u.id
    LIMIT 1
  ) mem ON TRUE
  CROSS JOIN LATERAL (
    SELECT CASE
      WHEN GREATEST(dads.last_seen_at, latest.reported_at) >= @active_cutoff::timestamptz THEN 'agent_active'
      ELSE 'agent_stale'
    END AS coverage_bucket
  ) cov
  CROSS JOIN LATERAL (
    -- policy:begin
    SELECT CASE
      WHEN cov.coverage_bucket <> 'agent_active' THEN NULL
      WHEN rpt.id IS NULL OR rpt.reported_at < @active_cutoff::timestamptz THEN 'unreported'
      WHEN rpt.enforcement_halted THEN 'halted'
      WHEN rpt.applied_etag = served.served_etag THEN 'attested'
      -- Includes a user the server has not served since it began recording
      -- served etags; every poll records one, so that lasts one poll.
      ELSE 'outdated'
    END AS policy_state
    -- policy:end
  ) pol
  -- A missing MDM row still holds its serial, so a retired device keeps one
  -- row rather than reappearing as an agent-only machine.
  WHERE NOT EXISTS (
    SELECT 1
    FROM mdm_devices d
    JOIN device_integration_configs c
      ON c.id = d.device_integration_config_id
     AND c.deleted IS FALSE
    WHERE d.organization_id = @organization_id
      AND LOWER(d.serial_number) = m.serial
  )
)
-- An agent that reports no serial: a report sent without one, or a user's
-- heartbeat with no serial-reporting machine behind it, from agents that
-- predate serial reporting. Dropped when an MDM device already counts that
-- user through the email fallback, so one agent is never two rows.
, agent_user AS (
  SELECT
      LEAST(rpt.id, das.id) AS row_id
    , false AS in_inventory
    , NULL::text AS provider
    , NULL::text AS external_id
    , NULL::text AS serial_number
    , rpt.hostname
    , NULL::text AS os_name
    , NULL::text AS os_version
    , coalesce(das.email, rpt.email) AS user_email
    , mem.id AS user_id
    , NULL::timestamptz AS mdm_last_check_in_at
    , GREATEST(das.last_seen_at, rpt.reported_at)::timestamptz AS agent_last_seen_at
    , cov.coverage_bucket::text AS coverage_bucket
    , pol.policy_state::text AS policy_state
    , false AS device_attested
    , false AS via_email
    , NULL::timestamptz AS missing_since
    , LEAST(das.first_seen_at, rpt.created_at)::timestamptz AS first_seen_at
    , GREATEST(das.last_seen_at, rpt.reported_at)::timestamptz AS last_seen_at
    , (cov.coverage_bucket = 'agent_stale')::boolean AS removable
    , GREATEST(das.last_seen_at, rpt.reported_at)::timestamptz AS stopped_at
    , rpt.id AS report_id
    , false AS report_by_serial
    , rpt.reported_at AS report_reported_at
    , rpt.applied_etag AS report_applied_etag
    , rpt.applied_at AS report_applied_at
    , rpt.enforcement_halted AS report_enforcement_halted
    , rpt.current_blocked AS report_current_blocked
    , rpt.speakeasyd_version AS report_speakeasyd_version
    , rpt.speakeasy_version AS report_speakeasy_version
    , rpt.speakeasy_ui_version AS report_speakeasy_ui_version
    , rpt.os AS report_os
    , rpt.arch AS report_arch
    , rpt.tools AS report_tools
    , rpt.drift_counting_since AS report_drift_counting_since
    , rpt.auto_update AS report_auto_update
    , rpt.update_channel AS report_update_channel
    , rpt.pinned_target AS report_pinned_target
    , rpt.last_rollback_at AS report_last_rollback_at
    , rpt.last_rollback_from AS report_last_rollback_from
    , rpt.last_rollback_to AS report_last_rollback_to
  FROM (
    SELECT LOWER(s.email) AS email
    FROM device_agent_state_reports s
    WHERE s.organization_id = @organization_id
      AND s.serial_number IS NULL
    UNION
    SELECT LOWER(a.email) AS email
    FROM device_agent_syncs a
    WHERE a.organization_id = @organization_id
      AND NOT EXISTS (
        SELECT 1
        FROM device_agent_device_syncs s
        WHERE s.organization_id = @organization_id
          AND LOWER(s.email) = LOWER(a.email)
      )
      AND NOT EXISTS (
        SELECT 1
        FROM device_agent_state_reports s
        WHERE s.organization_id = @organization_id
          AND s.serial_number IS NOT NULL
          AND LOWER(s.email) = LOWER(a.email)
      )
  ) m
  LEFT JOIN device_agent_syncs das
    ON das.organization_id = @organization_id
   AND LOWER(das.email) = m.email
  -- At most one: reports are unique per (serial, email), NULL serials alike.
  LEFT JOIN device_agent_state_reports rpt
    ON rpt.organization_id = @organization_id
   AND rpt.serial_number IS NULL
   AND LOWER(rpt.email) = m.email
  LEFT JOIN device_agent_syncs served
    ON served.organization_id = @organization_id
   AND LOWER(served.email) = m.email
  LEFT JOIN LATERAL (
    SELECT u.id
    FROM users u
    JOIN organization_user_relationships our
      ON our.user_id = u.id
    WHERE our.organization_id = @organization_id
      AND our.deleted IS FALSE
      AND LOWER(u.email) = m.email
      AND u.deleted_at IS NULL
    ORDER BY u.id
    LIMIT 1
  ) mem ON TRUE
  CROSS JOIN LATERAL (
    SELECT CASE
      WHEN GREATEST(das.last_seen_at, rpt.reported_at) >= @active_cutoff::timestamptz THEN 'agent_active'
      ELSE 'agent_stale'
    END AS coverage_bucket
  ) cov
  CROSS JOIN LATERAL (
    -- policy:begin
    SELECT CASE
      WHEN cov.coverage_bucket <> 'agent_active' THEN NULL
      WHEN rpt.id IS NULL OR rpt.reported_at < @active_cutoff::timestamptz THEN 'unreported'
      WHEN rpt.enforcement_halted THEN 'halted'
      WHEN rpt.applied_etag = served.served_etag THEN 'attested'
      -- Includes a user the server has not served since it began recording
      -- served etags; every poll records one, so that lasts one poll.
      ELSE 'outdated'
    END AS policy_state
    -- policy:end
  ) pol
  WHERE NOT EXISTS (
    SELECT 1
    FROM mdm
    WHERE mdm.via_email
      AND LOWER(mdm.user_email) = m.email
  )
)
, fleet AS (
  SELECT * FROM mdm
  UNION ALL
  SELECT * FROM agent_serial
  UNION ALL
  SELECT * FROM agent_user
)
-- fleet:end
-- Empty rather than NULL for the MDM-only text columns and policy_state, and
-- has_report rather than the report id: the union's first arm sets sqlc's
-- types, so a column only the agent arms leave NULL has to be coalesced here.
SELECT
    f.row_id
  , f.in_inventory
  , coalesce(f.provider, '')::text AS provider
  , coalesce(f.external_id, '')::text AS external_id
  , f.serial_number
  , f.hostname
  , f.os_name
  , f.os_version
  , f.user_email
  , f.user_id
  , f.mdm_last_check_in_at
  , f.agent_last_seen_at
  , f.coverage_bucket
  , coalesce(f.policy_state, '')::text AS policy_state
  , f.missing_since
  , f.first_seen_at
  , f.last_seen_at
  , f.removable
  , f.stopped_at
  , (f.report_id IS NOT NULL)::boolean AS has_report
  , f.report_by_serial
  , f.report_reported_at
  , f.report_applied_etag
  , f.report_applied_at
  , coalesce(f.report_enforcement_halted, false)::boolean AS report_enforcement_halted
  , coalesce(f.report_current_blocked, false)::boolean AS report_current_blocked
  , f.report_speakeasyd_version
  , f.report_speakeasy_version
  , f.report_speakeasy_ui_version
  , f.report_os
  , f.report_arch
  , f.report_tools
  , f.report_drift_counting_since
  , f.report_auto_update
  , f.report_update_channel
  , f.report_pinned_target
  , f.report_last_rollback_at
  , f.report_last_rollback_from
  , f.report_last_rollback_to
FROM fleet f
WHERE (sqlc.narg('provider')::text IS NULL OR f.provider = sqlc.narg('provider')::text)
  AND (sqlc.narg('in_inventory')::boolean IS NULL OR f.in_inventory = sqlc.narg('in_inventory')::boolean)
  AND (sqlc.narg('cursor_id')::uuid IS NULL OR f.row_id < sqlc.narg('cursor_id')::uuid)
  AND (sqlc.narg('bucket')::text IS NULL OR sqlc.narg('bucket')::text = f.coverage_bucket)
  AND (sqlc.narg('policy_state')::text IS NULL OR sqlc.narg('policy_state')::text = f.policy_state)
  -- One device, by the row_id its id carries.
  AND (sqlc.narg('row_id')::uuid IS NULL OR f.row_id = sqlc.narg('row_id')::uuid)
  -- Removable devices nothing has been heard from since this time: an MDM
  -- device missing, and its agent quiet, since then, or an agent-only machine
  -- last heard from before it. The device-expiry sweep reads this.
  AND (
    sqlc.narg('stale_before')::timestamptz IS NULL
    OR (f.removable AND f.stopped_at < sqlc.narg('stale_before')::timestamptz)
  )
  -- One person's devices, with both legs for the reason ListManagedDevices
  -- gives.
  AND (
    (COALESCE(cardinality(@user_ids::text[]), 0) = 0 AND COALESCE(cardinality(@user_emails::text[]), 0) = 0)
    OR f.user_id = ANY(@user_ids::text[])
    OR LOWER(f.user_email) = ANY(ARRAY(SELECT LOWER(e) FROM unnest(@user_emails::text[]) AS e))
  )
ORDER BY f.row_id DESC
LIMIT @page_limit;

-- name: GetFleetCoverageCounts :one
WITH
-- fleet:begin
-- Every MDM device, classified exactly as ListManagedDevices classifies it.
-- via_email marks a device whose bucket came from its assigned user's email
-- rather than its own serial, which is what lets agent_user below drop a
-- serial-less agent the MDM row already counts.
mdm AS (
  SELECT
      d.id AS row_id
    , true AS in_inventory
    , c.provider::text AS provider
    , d.external_id::text AS external_id
    , d.serial_number
    , d.hostname
    , d.os_name
    , d.os_version
    , d.user_email
    , d.user_id
    , d.mdm_last_check_in_at
    , (CASE
        WHEN @device_level::boolean AND (dads.id IS NOT NULL OR rpt.by_serial) THEN GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END)
        ELSE GREATEST(das.last_seen_at, rpt.reported_at)
      END)::timestamptz AS agent_last_seen_at
    , cov.coverage_bucket::text AS coverage_bucket
    , pol.policy_state::text AS policy_state
    , (cov.coverage_bucket = 'agent_active' AND @device_level::boolean AND coalesce(GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END) >= @active_cutoff::timestamptz, false))::boolean AS device_attested
    , (cov.coverage_bucket IN ('agent_active', 'agent_stale') AND NOT (@device_level::boolean AND (dads.id IS NOT NULL OR coalesce(rpt.by_serial, false))))::boolean AS via_email
    , d.missing_since
    , d.first_seen_at
    , d.last_seen_at
    -- A missing device whose own agent still reports is not gone: removing it
    -- would only bring the machine back as agent-only.
    , (d.missing_since IS NOT NULL AND NOT coalesce(GREATEST(dads.last_seen_at, serial_rpt.reported_at) >= @active_cutoff::timestamptz, false))::boolean AS removable
    , GREATEST(d.missing_since, dads.last_seen_at, serial_rpt.reported_at)::timestamptz AS stopped_at
    , rpt.id AS report_id
    , coalesce(rpt.by_serial, false)::boolean AS report_by_serial
    , rpt.reported_at AS report_reported_at
    , rpt.applied_etag AS report_applied_etag
    , rpt.applied_at AS report_applied_at
    , rpt.enforcement_halted AS report_enforcement_halted
    , rpt.current_blocked AS report_current_blocked
    , rpt.speakeasyd_version AS report_speakeasyd_version
    , rpt.speakeasy_version AS report_speakeasy_version
    , rpt.speakeasy_ui_version AS report_speakeasy_ui_version
    , rpt.os AS report_os
    , rpt.arch AS report_arch
    , rpt.tools AS report_tools
    , rpt.drift_counting_since AS report_drift_counting_since
    , rpt.auto_update AS report_auto_update
    , rpt.update_channel AS report_update_channel
    , rpt.pinned_target AS report_pinned_target
    , rpt.last_rollback_at AS report_last_rollback_at
    , rpt.last_rollback_from AS report_last_rollback_from
    , rpt.last_rollback_to AS report_last_rollback_to
  FROM mdm_devices d
  JOIN device_integration_configs c
    ON c.id = d.device_integration_config_id
   AND c.deleted IS FALSE
  LEFT JOIN device_agent_syncs das
    ON das.organization_id = d.organization_id
   AND LOWER(das.email) = LOWER(d.user_email)
  LEFT JOIN device_agent_device_syncs dads
    ON dads.organization_id = d.organization_id
   AND LOWER(dads.serial_number) = LOWER(d.serial_number)
  -- The state report that answers for this device; see the header for which.
  LEFT JOIN LATERAL (
    SELECT
        r.id
      , r.email
      , r.reported_at
      , r.applied_etag
      , r.applied_at
      , r.enforcement_halted
      , r.current_blocked
      , r.speakeasyd_version
      , r.speakeasy_version
      , r.speakeasy_ui_version
      , r.os
      , r.arch
      , r.tools
      , r.drift_counting_since
      , r.auto_update
      , r.update_channel
      , r.pinned_target
      , r.last_rollback_at
      , r.last_rollback_from
      , r.last_rollback_to
      , coalesce(@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number), false) AS by_serial
    FROM device_agent_state_reports r
    WHERE r.organization_id = d.organization_id
      -- report-match:begin
      AND (
        (@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number))
        OR (NOT (@device_level::boolean AND dads.id IS NOT NULL) AND LOWER(r.email) = LOWER(d.user_email)
            -- The email fallback never takes a report that came from another machine:
            -- one naming a different serial, or a different OS family.
            AND (r.serial_number IS NULL OR LOWER(r.serial_number) = LOWER(d.serial_number))
            -- An OS the MDM names but we don't classify matches anything.
            AND (r.os IS NULL OR coalesce(
              CASE
                WHEN LOWER(d.os_name) LIKE 'mac%' OR LOWER(d.os_name) IN ('osx', 'os x') THEN 'darwin'
                WHEN LOWER(d.os_name) LIKE 'windows%' THEN 'windows'
                WHEN LOWER(d.os_name) LIKE '%linux%' THEN 'linux'
                WHEN LOWER(d.os_name) IN ('ios', 'ipados', 'iphone', 'ipad', 'tvos', 'visionos') THEN 'ios'
                WHEN LOWER(d.os_name) LIKE 'android%' THEN 'android'
              END, LOWER(r.os)) = LOWER(r.os)))
      )
    ORDER BY
        coalesce(@device_level::boolean AND LOWER(r.serial_number) = LOWER(d.serial_number), false) DESC
      , coalesce(LOWER(r.email) = LOWER(d.user_email), false) DESC
      , r.reported_at DESC
    LIMIT 1
      -- report-match:end
  ) rpt ON TRUE
  LEFT JOIN device_agent_syncs served
    ON served.organization_id = d.organization_id
   AND LOWER(served.email) = LOWER(rpt.email)
  -- The latest report from this serial by anyone, in either matching mode.
  LEFT JOIN LATERAL (
    SELECT max(r.reported_at) AS reported_at
    FROM device_agent_state_reports r
    WHERE r.organization_id = d.organization_id
      AND LOWER(r.serial_number) = LOWER(d.serial_number)
  ) serial_rpt ON TRUE
  LEFT JOIN LATERAL (
    SELECT 1 AS found
    FROM device_agent_device_syncs o
    WHERE o.organization_id = d.organization_id
      AND LOWER(o.email) = LOWER(d.user_email)
      AND LOWER(o.serial_number) IS DISTINCT FROM LOWER(d.serial_number)
      AND o.last_seen_at >= @active_cutoff::timestamptz
    LIMIT 1
  ) other ON TRUE
  CROSS JOIN LATERAL (
    -- bucket:begin
    SELECT CASE
      WHEN d.missing_since IS NOT NULL THEN 'missing'
      -- Device-level: this machine's own heartbeat or report answers for it, and
      -- outranks everything email-based including no_email — a device the MDM
      -- records with no assigned user is still legible when its own agent
      -- reports in. GREATEST ignores the NULL of whichever signal is absent.
      WHEN @device_level::boolean AND GREATEST(dads.last_seen_at, CASE WHEN rpt.by_serial THEN rpt.reported_at END) >= @active_cutoff::timestamptz THEN 'agent_active'
      WHEN @device_level::boolean AND (dads.id IS NOT NULL OR rpt.by_serial) THEN 'agent_stale'
      -- Device-level only, and it requires POSITIVE evidence: the assigned user
      -- has a fresh heartbeat from a different serial-identified machine, so
      -- this one is a real gap. Without that evidence we must NOT land here —
      -- an agent that reports no serial is indistinguishable from one running
      -- on another machine, and guessing "elsewhere" would tell an admin to
      -- reinstall on a device already running the agent.
      WHEN @device_level::boolean AND dads.id IS NULL AND other.found IS NOT NULL THEN 'agent_other_device'
      -- Shared fallback, identical in both modes. This is what keeps the two
      -- consistent: a device with only a user-level heartbeat stays
      -- agent_active (the evidence push says the same thing, at "user"
      -- attestation), so enabling device-level matching can never demote a
      -- covered fleet to 0%. A serial-matched report returned above, so rpt
      -- here is the assigned user's.
      WHEN coalesce(d.user_email, '') = '' THEN 'no_email'
      WHEN GREATEST(das.last_seen_at, rpt.reported_at) >= @active_cutoff::timestamptz THEN 'agent_active'
      WHEN das.id IS NOT NULL OR rpt.id IS NOT NULL THEN 'agent_stale'
      WHEN d.user_id IS NOT NULL THEN 'no_agent'
      ELSE 'unresolved_email'
    END AS coverage_bucket
    -- bucket:end
  ) cov
  CROSS JOIN LATERAL (
    -- policy:begin
    SELECT CASE
      WHEN cov.coverage_bucket <> 'agent_active' THEN NULL
      WHEN rpt.id IS NULL OR rpt.reported_at < @active_cutoff::timestamptz THEN 'unreported'
      WHEN rpt.enforcement_halted THEN 'halted'
      WHEN rpt.applied_etag = served.served_etag THEN 'attested'
      -- Includes a user the server has not served since it began recording
      -- served etags; every poll records one, so that lasts one poll.
      ELSE 'outdated'
    END AS policy_state
    -- policy:end
  ) pol
  WHERE d.organization_id = @organization_id
)
-- An agent machine that reports its serial, when no MDM inventory holds that
-- serial. It is one row however many people use it: the heartbeat's user
-- answers for it, as the assigned user does on a shared MDM device. Its id is
-- the oldest of its heartbeat and report rows, so it holds still as the other
-- one arrives.
, agent_serial AS (
  SELECT
      LEAST(dads.id, fr.id) AS row_id
    , false AS in_inventory
    , NULL::text AS provider
    , NULL::text AS external_id
    , coalesce(dads.serial_number, rpt.serial_number) AS serial_number
    , coalesce(dads.hostname, rpt.hostname) AS hostname
    , NULL::text AS os_name
    , NULL::text AS os_version
    , coalesce(dads.email, rpt.email) AS user_email
    , mem.id AS user_id
    , NULL::timestamptz AS mdm_last_check_in_at
    , GREATEST(dads.last_seen_at, latest.reported_at)::timestamptz AS agent_last_seen_at
    , cov.coverage_bucket::text AS coverage_bucket
    , pol.policy_state::text AS policy_state
    , (cov.coverage_bucket = 'agent_active')::boolean AS device_attested
    , false AS via_email
    , NULL::timestamptz AS missing_since
    , LEAST(dads.first_seen_at, fr.created_at)::timestamptz AS first_seen_at
    , GREATEST(dads.last_seen_at, latest.reported_at)::timestamptz AS last_seen_at
    , (cov.coverage_bucket = 'agent_stale')::boolean AS removable
    , GREATEST(dads.last_seen_at, latest.reported_at)::timestamptz AS stopped_at
    , rpt.id AS report_id
    , true AS report_by_serial
    , rpt.reported_at AS report_reported_at
    , rpt.applied_etag AS report_applied_etag
    , rpt.applied_at AS report_applied_at
    , rpt.enforcement_halted AS report_enforcement_halted
    , rpt.current_blocked AS report_current_blocked
    , rpt.speakeasyd_version AS report_speakeasyd_version
    , rpt.speakeasy_version AS report_speakeasy_version
    , rpt.speakeasy_ui_version AS report_speakeasy_ui_version
    , rpt.os AS report_os
    , rpt.arch AS report_arch
    , rpt.tools AS report_tools
    , rpt.drift_counting_since AS report_drift_counting_since
    , rpt.auto_update AS report_auto_update
    , rpt.update_channel AS report_update_channel
    , rpt.pinned_target AS report_pinned_target
    , rpt.last_rollback_at AS report_last_rollback_at
    , rpt.last_rollback_from AS report_last_rollback_from
    , rpt.last_rollback_to AS report_last_rollback_to
  FROM (
    SELECT LOWER(s.serial_number) AS serial
    FROM device_agent_device_syncs s
    WHERE s.organization_id = @organization_id
    UNION
    SELECT LOWER(s.serial_number) AS serial
    FROM device_agent_state_reports s
    WHERE s.organization_id = @organization_id
      AND s.serial_number IS NOT NULL
  ) m
  LEFT JOIN device_agent_device_syncs dads
    ON dads.organization_id = @organization_id
   AND LOWER(dads.serial_number) = m.serial
  LEFT JOIN LATERAL (
    SELECT r.id, r.created_at
    FROM device_agent_state_reports r
    WHERE r.organization_id = @organization_id
      AND LOWER(r.serial_number) = m.serial
    ORDER BY r.id
    LIMIT 1
  ) fr ON TRUE
  -- Its latest report from anyone. The preferred report below answers for
  -- policy, but the machine is quiet only once every user on it is.
  LEFT JOIN LATERAL (
    SELECT max(r.reported_at) AS reported_at
    FROM device_agent_state_reports r
    WHERE r.organization_id = @organization_id
      AND LOWER(r.serial_number) = m.serial
  ) latest ON TRUE
  -- Prefers the heartbeat's user's daemon on a shared machine, then the latest.
  LEFT JOIN LATERAL (
    SELECT r.*
    FROM device_agent_state_reports r
    WHERE r.organization_id = @organization_id
      AND LOWER(r.serial_number) = m.serial
    ORDER BY
        coalesce(LOWER(r.email) = LOWER(dads.email), false) DESC
      , r.reported_at DESC
    LIMIT 1
  ) rpt ON TRUE
  LEFT JOIN device_agent_syncs served
    ON served.organization_id = @organization_id
   AND LOWER(served.email) = LOWER(rpt.email)
  LEFT JOIN LATERAL (
    SELECT u.id
    FROM users u
    JOIN organization_user_relationships our
      ON our.user_id = u.id
    WHERE our.organization_id = @organization_id
      AND our.deleted IS FALSE
      AND LOWER(u.email) = LOWER(coalesce(dads.email, rpt.email))
      AND u.deleted_at IS NULL
    ORDER BY u.id
    LIMIT 1
  ) mem ON TRUE
  CROSS JOIN LATERAL (
    SELECT CASE
      WHEN GREATEST(dads.last_seen_at, latest.reported_at) >= @active_cutoff::timestamptz THEN 'agent_active'
      ELSE 'agent_stale'
    END AS coverage_bucket
  ) cov
  CROSS JOIN LATERAL (
    -- policy:begin
    SELECT CASE
      WHEN cov.coverage_bucket <> 'agent_active' THEN NULL
      WHEN rpt.id IS NULL OR rpt.reported_at < @active_cutoff::timestamptz THEN 'unreported'
      WHEN rpt.enforcement_halted THEN 'halted'
      WHEN rpt.applied_etag = served.served_etag THEN 'attested'
      -- Includes a user the server has not served since it began recording
      -- served etags; every poll records one, so that lasts one poll.
      ELSE 'outdated'
    END AS policy_state
    -- policy:end
  ) pol
  -- A missing MDM row still holds its serial, so a retired device keeps one
  -- row rather than reappearing as an agent-only machine.
  WHERE NOT EXISTS (
    SELECT 1
    FROM mdm_devices d
    JOIN device_integration_configs c
      ON c.id = d.device_integration_config_id
     AND c.deleted IS FALSE
    WHERE d.organization_id = @organization_id
      AND LOWER(d.serial_number) = m.serial
  )
)
-- An agent that reports no serial: a report sent without one, or a user's
-- heartbeat with no serial-reporting machine behind it, from agents that
-- predate serial reporting. Dropped when an MDM device already counts that
-- user through the email fallback, so one agent is never two rows.
, agent_user AS (
  SELECT
      LEAST(rpt.id, das.id) AS row_id
    , false AS in_inventory
    , NULL::text AS provider
    , NULL::text AS external_id
    , NULL::text AS serial_number
    , rpt.hostname
    , NULL::text AS os_name
    , NULL::text AS os_version
    , coalesce(das.email, rpt.email) AS user_email
    , mem.id AS user_id
    , NULL::timestamptz AS mdm_last_check_in_at
    , GREATEST(das.last_seen_at, rpt.reported_at)::timestamptz AS agent_last_seen_at
    , cov.coverage_bucket::text AS coverage_bucket
    , pol.policy_state::text AS policy_state
    , false AS device_attested
    , false AS via_email
    , NULL::timestamptz AS missing_since
    , LEAST(das.first_seen_at, rpt.created_at)::timestamptz AS first_seen_at
    , GREATEST(das.last_seen_at, rpt.reported_at)::timestamptz AS last_seen_at
    , (cov.coverage_bucket = 'agent_stale')::boolean AS removable
    , GREATEST(das.last_seen_at, rpt.reported_at)::timestamptz AS stopped_at
    , rpt.id AS report_id
    , false AS report_by_serial
    , rpt.reported_at AS report_reported_at
    , rpt.applied_etag AS report_applied_etag
    , rpt.applied_at AS report_applied_at
    , rpt.enforcement_halted AS report_enforcement_halted
    , rpt.current_blocked AS report_current_blocked
    , rpt.speakeasyd_version AS report_speakeasyd_version
    , rpt.speakeasy_version AS report_speakeasy_version
    , rpt.speakeasy_ui_version AS report_speakeasy_ui_version
    , rpt.os AS report_os
    , rpt.arch AS report_arch
    , rpt.tools AS report_tools
    , rpt.drift_counting_since AS report_drift_counting_since
    , rpt.auto_update AS report_auto_update
    , rpt.update_channel AS report_update_channel
    , rpt.pinned_target AS report_pinned_target
    , rpt.last_rollback_at AS report_last_rollback_at
    , rpt.last_rollback_from AS report_last_rollback_from
    , rpt.last_rollback_to AS report_last_rollback_to
  FROM (
    SELECT LOWER(s.email) AS email
    FROM device_agent_state_reports s
    WHERE s.organization_id = @organization_id
      AND s.serial_number IS NULL
    UNION
    SELECT LOWER(a.email) AS email
    FROM device_agent_syncs a
    WHERE a.organization_id = @organization_id
      AND NOT EXISTS (
        SELECT 1
        FROM device_agent_device_syncs s
        WHERE s.organization_id = @organization_id
          AND LOWER(s.email) = LOWER(a.email)
      )
      AND NOT EXISTS (
        SELECT 1
        FROM device_agent_state_reports s
        WHERE s.organization_id = @organization_id
          AND s.serial_number IS NOT NULL
          AND LOWER(s.email) = LOWER(a.email)
      )
  ) m
  LEFT JOIN device_agent_syncs das
    ON das.organization_id = @organization_id
   AND LOWER(das.email) = m.email
  -- At most one: reports are unique per (serial, email), NULL serials alike.
  LEFT JOIN device_agent_state_reports rpt
    ON rpt.organization_id = @organization_id
   AND rpt.serial_number IS NULL
   AND LOWER(rpt.email) = m.email
  LEFT JOIN device_agent_syncs served
    ON served.organization_id = @organization_id
   AND LOWER(served.email) = m.email
  LEFT JOIN LATERAL (
    SELECT u.id
    FROM users u
    JOIN organization_user_relationships our
      ON our.user_id = u.id
    WHERE our.organization_id = @organization_id
      AND our.deleted IS FALSE
      AND LOWER(u.email) = m.email
      AND u.deleted_at IS NULL
    ORDER BY u.id
    LIMIT 1
  ) mem ON TRUE
  CROSS JOIN LATERAL (
    SELECT CASE
      WHEN GREATEST(das.last_seen_at, rpt.reported_at) >= @active_cutoff::timestamptz THEN 'agent_active'
      ELSE 'agent_stale'
    END AS coverage_bucket
  ) cov
  CROSS JOIN LATERAL (
    -- policy:begin
    SELECT CASE
      WHEN cov.coverage_bucket <> 'agent_active' THEN NULL
      WHEN rpt.id IS NULL OR rpt.reported_at < @active_cutoff::timestamptz THEN 'unreported'
      WHEN rpt.enforcement_halted THEN 'halted'
      WHEN rpt.applied_etag = served.served_etag THEN 'attested'
      -- Includes a user the server has not served since it began recording
      -- served etags; every poll records one, so that lasts one poll.
      ELSE 'outdated'
    END AS policy_state
    -- policy:end
  ) pol
  WHERE NOT EXISTS (
    SELECT 1
    FROM mdm
    WHERE mdm.via_email
      AND LOWER(mdm.user_email) = m.email
  )
)
, fleet AS (
  SELECT * FROM mdm
  UNION ALL
  SELECT * FROM agent_serial
  UNION ALL
  SELECT * FROM agent_user
)
-- fleet:end
SELECT
    count(*) FILTER (WHERE f.coverage_bucket = 'missing') AS missing
  , count(*) FILTER (WHERE f.coverage_bucket = 'no_email') AS no_email
  , count(*) FILTER (WHERE f.coverage_bucket = 'agent_active') AS agent_active
  , count(*) FILTER (WHERE f.coverage_bucket = 'agent_stale') AS agent_stale
  , count(*) FILTER (WHERE f.coverage_bucket = 'agent_other_device') AS agent_other_device
  , count(*) FILTER (WHERE f.device_attested) AS agent_active_device_attested
  , count(*) FILTER (WHERE f.coverage_bucket = 'no_agent') AS no_agent
  , count(*) FILTER (WHERE f.coverage_bucket = 'unresolved_email') AS unresolved_email
  , count(*) FILTER (WHERE f.policy_state = 'attested') AS policy_attested
  , count(*) FILTER (WHERE f.policy_state = 'outdated') AS policy_outdated
  , count(*) FILTER (WHERE f.policy_state = 'unreported') AS policy_unreported
  , count(*) FILTER (WHERE f.policy_state = 'halted') AS enforcement_halted
  , count(*) FILTER (WHERE NOT f.in_inventory) AS agent_only
    -- Present devices only, for the reason GetCoverageCounts gives.
  , count(*) FILTER (WHERE f.coverage_bucket <> 'missing') AS total
  , EXISTS (
      SELECT 1
      FROM device_integration_configs c
      WHERE c.organization_id = @organization_id
        AND c.deleted IS FALSE
        AND (sqlc.narg('provider')::text IS NULL OR c.provider = sqlc.narg('provider')::text)
    )::boolean AS mdm_connected
FROM fleet f
WHERE (sqlc.narg('provider')::text IS NULL OR f.provider = sqlc.narg('provider')::text);

-- Scheduling: the Temporal coordinator selects due syncs, and the sync runner
-- records outcomes. Workflow payloads carry only sync ids — the runner loads
-- config and decrypts credentials inside the activity, never in Temporal
-- history.

-- DBNow anchors sync-start cutoffs to the database clock: mdm_devices rows
-- are stamped with clock_timestamp(), so comparing them against an
-- app-server timestamp would mis-mark devices whenever the two clocks skew.

-- name: DBNow :one
SELECT clock_timestamp()::timestamptz AS now;

-- name: ListSyncCandidates :many
SELECT
    s.id AS sync_id
  , c.organization_id
  , om.slug AS organization_slug
  , c.provider
  , sch.schedule
FROM device_integration_syncs s
JOIN device_integration_schedules sch
  ON sch.id = s.device_integration_schedule_id
JOIN device_integration_configs c
  ON c.id = sch.device_integration_config_id
JOIN organization_metadata om
  ON om.id = c.organization_id
WHERE c.enabled IS TRUE
  AND c.deleted IS FALSE
  AND sch.disabled_at IS NULL
  -- A disabled organization's syncs stay due without being selected, so they
  -- run on the first tick after the organization is re-enabled.
  AND om.disabled_at IS NULL
  AND s.auto_paused_at IS NULL
  AND s.next_poll_after <= clock_timestamp()
  AND NOT (s.id = ANY (@exclude_sync_ids::uuid[]))
ORDER BY s.next_poll_after ASC, c.organization_id ASC, sch.schedule ASC
LIMIT @limit_count;

-- name: GetSyncTarget :one
SELECT
    c.id AS config_id
  , c.organization_id
  , c.provider
  , c.credentials_encrypted
  , c.credentials_org_encrypted
  , c.settings
  , c.enabled
  , c.deleted
  , c.updated_at AS config_updated_at
  , sch.schedule
  , sch.disabled_at
  , s.id AS sync_id
  , s.poll_watermark_at
  , s.consecutive_failures
  , s.auto_paused_at
  , s.last_push_digest
  , s.last_poll_success_at
  , (om.disabled_at IS NOT NULL)::boolean AS organization_disabled
FROM device_integration_syncs s
JOIN device_integration_schedules sch
  ON sch.id = s.device_integration_schedule_id
JOIN device_integration_configs c
  ON c.id = sch.device_integration_config_id
JOIN organization_metadata om
  ON om.id = c.organization_id
WHERE s.id = @sync_id;

-- RecordSyncSuccess reschedules a sync and clears its failure state — the
-- error fields clear on success by contract, so scheduleStatus's recency
-- derivation renders recovery as success. last_push_digest only moves when
-- the caller supplies one (evidence pushes); inventory syncs leave it alone.
-- The write is guarded on the config's updated_at as observed when the sync
-- started: a config save (rotation, settings change) invalidates in-flight
-- outcomes so a pre-save sync cannot clobber the post-save clean slate.
-- next_poll_after is computed on the database clock so all scheduler time
-- arithmetic lives in one clock domain.

-- name: RecordSyncSuccess :execrows
UPDATE device_integration_syncs s
SET next_poll_after = clock_timestamp() + make_interval(secs => @next_in_seconds::int),
    poll_watermark_at = COALESCE(sqlc.narg('poll_watermark_at')::timestamptz, s.poll_watermark_at),
    last_poll_success_at = clock_timestamp(),
    last_poll_error = NULL,
    last_poll_failed_at = NULL,
    consecutive_failures = 0,
    consecutive_auth_rejections = 0,
    auto_paused_at = NULL,
    last_push_digest = COALESCE(sqlc.narg('last_push_digest')::text, s.last_push_digest),
    updated_at = clock_timestamp()
FROM device_integration_schedules sch
JOIN device_integration_configs c
  ON c.id = sch.device_integration_config_id
WHERE s.id = @sync_id
  AND sch.id = s.device_integration_schedule_id
  AND c.updated_at = @config_updated_at;

-- RecordSyncFailure reschedules with backoff and, when pause_after is
-- positive and the new streak reaches it, auto-pauses the schedule so
-- candidate selection stops re-enqueueing it. Callers pass zero pause_after
-- for failures that should never pause (e.g. transient network errors).
-- Returns whether this call left the schedule auto-paused: the caller loads a
-- runnable (never-paused) sync, so a non-null auto_paused_at can only mean
-- THIS failure crossed the threshold — a clean auto-pause metric signal. Zero
-- rows (a concurrent config save moved updated_at) returns no row.

-- name: RecordSyncFailure :one
UPDATE device_integration_syncs s
SET next_poll_after = clock_timestamp() + make_interval(secs => @next_in_seconds::int),
    last_poll_error = @last_poll_error,
    last_poll_failed_at = clock_timestamp(),
    consecutive_failures = s.consecutive_failures + 1,
    -- The auth-rejection streak is tracked separately: any non-auth failure
    -- resets it, so only a PURE run of credential rejections can reach the
    -- auto-pause threshold.
    consecutive_auth_rejections = CASE
      WHEN @auth_rejection::bool THEN s.consecutive_auth_rejections + 1
      ELSE 0
    END,
    auto_paused_at = CASE
      WHEN @auth_rejection::bool AND @pause_after::int > 0 AND s.consecutive_auth_rejections + 1 >= @pause_after::int
      THEN clock_timestamp()
      ELSE s.auto_paused_at
    END,
    updated_at = clock_timestamp()
FROM device_integration_schedules sch
JOIN device_integration_configs c
  ON c.id = sch.device_integration_config_id
WHERE s.id = @sync_id
  AND sch.id = s.device_integration_schedule_id
  AND c.updated_at = @config_updated_at
RETURNING (s.auto_paused_at IS NOT NULL)::boolean AS auto_paused;

-- UpsertMdmDevice reconciles one inventory row. A reappearing device clears
-- missing_since; last_seen_at stamps this observation for the mark-missing
-- cutoff. The write is guarded on the config's updated_at as observed when
-- the sync started: a config save (rotation, endpoint change) mid-pull makes
-- the insert a zero-row no-op, so stale-credential inventory never merges
-- into the newly saved config.

-- name: UpsertMdmDevice :one
INSERT INTO mdm_devices (
    device_integration_config_id
  , organization_id
  , external_id
  , serial_number
  , hostname
  , os_name
  , os_version
  , user_email
  , user_id
  , mdm_last_check_in_at
  , raw
)
SELECT
    @device_integration_config_id
  , @organization_id
  , @external_id
  , sqlc.narg('serial_number')::text
  , sqlc.narg('hostname')::text
  , sqlc.narg('os_name')::text
  , sqlc.narg('os_version')::text
  , sqlc.narg('user_email')::text
  , sqlc.narg('user_id')::text
  , sqlc.narg('mdm_last_check_in_at')::timestamptz
  , @raw
WHERE EXISTS (
  SELECT 1
  FROM device_integration_configs c
  WHERE c.id = @device_integration_config_id
    AND c.updated_at = @config_updated_at
)
ON CONFLICT (device_integration_config_id, external_id) DO UPDATE SET
    serial_number = EXCLUDED.serial_number,
    hostname = EXCLUDED.hostname,
    os_name = EXCLUDED.os_name,
    os_version = EXCLUDED.os_version,
    user_email = EXCLUDED.user_email,
    user_id = EXCLUDED.user_id,
    mdm_last_check_in_at = EXCLUDED.mdm_last_check_in_at,
    raw = EXCLUDED.raw,
    last_seen_at = clock_timestamp(),
    missing_since = NULL,
    updated_at = clock_timestamp()
-- xmax is zero on a freshly inserted row and non-zero on one this statement
-- updated, which is the only way to tell a first sighting from a re-sighting:
-- the row count is 1 for both. A guard failure returns no row at all.
RETURNING (xmax = 0) AS inserted;

-- MarkDevicesMissing stamps devices absent from the snapshot that started at
-- @sync_started_at. INVARIANT: only ever called in the same transaction that
-- records the fully completed snapshot (RecordSyncSuccess) — a partial pull
-- must never mark unvisited devices missing.

-- name: MarkDevicesMissing :exec
UPDATE mdm_devices
SET missing_since = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE device_integration_config_id = @device_integration_config_id
  AND missing_since IS NULL
  AND last_seen_at < @sync_started_at;

-- ResolveOrgMemberByEmail maps an MDM-reported email to the org member it
-- belongs to, scoped through the org membership so a same-email user in a
-- different org never links.

-- name: ResolveOrgMemberByEmail :one
SELECT u.id
FROM users u
JOIN organization_user_relationships our
  ON our.user_id = u.id
WHERE our.organization_id = @organization_id
  AND our.deleted IS FALSE
  AND LOWER(u.email) = LOWER(@email)
  AND u.deleted_at IS NULL
ORDER BY u.id
LIMIT 1;

-- ListCoverageSnapshotDevices feeds evidence-sink pushes: every present
-- device across the org's live configs, with the assigned user's agent
-- heartbeat. Ordered by external id so the snapshot digest is deterministic.

-- name: ListCoverageSnapshotDevices :many
-- Prefers the machine's own heartbeat, falling back to its assigned user's.
-- device_attested travels with each row because the answer is per device, not
-- per org: even with device-level matching on, a machine whose agent cannot
-- report a serial is still only user-attested, and pushed evidence must say
-- so rather than let the stronger claim leak across.
SELECT
    d.external_id
  , d.serial_number
  , d.hostname
  , d.user_email
  , (CASE
      WHEN @device_level::boolean AND dads.id IS NOT NULL THEN dads.last_seen_at
      ELSE das.last_seen_at
    END)::timestamptz AS agent_last_seen_at
  , (@device_level::boolean AND dads.id IS NOT NULL) AS device_attested
FROM mdm_devices d
JOIN device_integration_configs c
  ON c.id = d.device_integration_config_id
 AND c.deleted IS FALSE
LEFT JOIN device_agent_syncs das
  ON das.organization_id = d.organization_id
 AND LOWER(das.email) = LOWER(d.user_email)
LEFT JOIN device_agent_device_syncs dads
  ON dads.organization_id = d.organization_id
 AND LOWER(dads.serial_number) = LOWER(d.serial_number)
WHERE d.organization_id = @organization_id
  AND d.missing_since IS NULL
ORDER BY d.external_id ASC, d.id ASC;

-- Removal: an admin removing a device, and the sweep expiring one, both delete
-- a device that stopped reporting. Nothing here removes a device that still
-- reports: an MDM device the MDM still lists would be re-created by its next
-- sync, and an agent that still polls by its next heartbeat.

-- DeleteMissingMdmDevice removes an MDM device the MDM no longer lists. The
-- missing_since guard makes it a no-op when the device reappeared since it was
-- read; missing_before, when set, also requires it to have been missing since
-- before then.

-- name: DeleteMissingMdmDevice :execrows
DELETE FROM mdm_devices
WHERE id = @id
  AND organization_id = @organization_id
  AND missing_since IS NOT NULL
  AND (sqlc.narg('missing_before')::timestamptz IS NULL OR missing_since < sqlc.narg('missing_before')::timestamptz);

-- MdmDeviceExists tells a missing device another removal already took from
-- one the MDM listed again, when DeleteMissingMdmDevice deletes nothing.

-- name: MdmDeviceExists :one
SELECT EXISTS (
  SELECT 1 FROM mdm_devices WHERE id = @id AND organization_id = @organization_id
)::boolean AS found;

-- Device removal deletes evidence row by row, each delete requiring its own
-- row to be quiet in its WHERE clause. Postgres re-checks that clause against
-- the committed version of a row an ingestion write updated while the delete
-- waited, so a heartbeat or report that refreshed is never erased. The
-- Count* queries then read what is left, and the remover rolls back when that
-- still puts the device in the fleet.

-- DeleteQuietSerialEvidence removes the quiet heartbeat and state reports of
-- a machine that reports its serial, unless an MDM inventory holds the serial:
-- that row answers for the machine, and its classification reads them. It
-- returns the emails it removed them for, so their account heartbeats can go
-- too.

-- name: DeleteQuietSerialEvidence :one
WITH listed AS (
  SELECT EXISTS (
    SELECT 1
    FROM mdm_devices d
    JOIN device_integration_configs c
      ON c.id = d.device_integration_config_id
     AND c.deleted IS FALSE
    WHERE d.organization_id = @organization_id
      AND LOWER(d.serial_number) = LOWER(@serial_number::text)
  ) AS found
)
, heartbeats AS (
  DELETE FROM device_agent_device_syncs s
  WHERE s.organization_id = @organization_id
    AND LOWER(s.serial_number) = LOWER(@serial_number::text)
    AND s.last_seen_at < @quiet_since::timestamptz
    AND NOT (SELECT found FROM listed)
  RETURNING LOWER(s.email) AS email
)
, reports AS (
  DELETE FROM device_agent_state_reports r
  WHERE r.organization_id = @organization_id
    AND LOWER(r.serial_number) = LOWER(@serial_number::text)
    AND r.reported_at < @quiet_since::timestamptz
    AND NOT (SELECT found FROM listed)
  RETURNING LOWER(r.email) AS email
)
, removed AS (
  SELECT email FROM heartbeats
  UNION ALL
  SELECT email FROM reports
)
SELECT
    count(*)::bigint AS deleted
  , coalesce(array_agg(DISTINCT email), '{}')::text[] AS emails
FROM removed;

-- DeleteOrphanedAccountHeartbeats removes the quiet account heartbeats of
-- users left with no agent evidence of their own, which would otherwise
-- surface as a serial-less device the moment their last machine went. A
-- present MDM device assigned to the user keeps it: it reads the heartbeat
-- through the email fallback, and already counts the user.

-- name: DeleteOrphanedAccountHeartbeats :execrows
DELETE FROM device_agent_syncs a
WHERE a.organization_id = @organization_id
  AND LOWER(a.email) = ANY(@emails::text[])
  AND a.last_seen_at < @quiet_since::timestamptz
  AND NOT EXISTS (
    SELECT 1
    FROM device_agent_device_syncs s
    WHERE s.organization_id = @organization_id
      AND LOWER(s.email) = LOWER(a.email)
  )
  AND NOT EXISTS (
    SELECT 1
    FROM device_agent_state_reports r
    WHERE r.organization_id = @organization_id
      AND LOWER(r.email) = LOWER(a.email)
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mdm_devices d
    JOIN device_integration_configs c
      ON c.id = d.device_integration_config_id
     AND c.deleted IS FALSE
    WHERE d.organization_id = @organization_id
      AND LOWER(d.user_email) = LOWER(a.email)
      AND d.missing_since IS NULL
  );

-- CountExposedAccountHeartbeats counts the account heartbeats
-- DeleteOrphanedAccountHeartbeats would take but for being fresh. Removing
-- the serial evidence exposes each as a serial-less device, so a fresh one
-- means the user is still polling, quite possibly from this machine.

-- name: CountExposedAccountHeartbeats :one
SELECT count(*)::bigint AS exposed
FROM device_agent_syncs a
WHERE a.organization_id = @organization_id
  AND LOWER(a.email) = ANY(@emails::text[])
  AND NOT EXISTS (
    SELECT 1
    FROM device_agent_device_syncs s
    WHERE s.organization_id = @organization_id
      AND LOWER(s.email) = LOWER(a.email)
  )
  AND NOT EXISTS (
    SELECT 1
    FROM device_agent_state_reports r
    WHERE r.organization_id = @organization_id
      AND LOWER(r.email) = LOWER(a.email)
  )
  AND NOT EXISTS (
    SELECT 1
    FROM mdm_devices d
    JOIN device_integration_configs c
      ON c.id = d.device_integration_config_id
     AND c.deleted IS FALSE
    WHERE d.organization_id = @organization_id
      AND LOWER(d.user_email) = LOWER(a.email)
      AND d.missing_since IS NULL
  );

-- CountSerialEvidence reads what still names a serial: agent rows, which
-- after DeleteQuietSerialEvidence are fresh ones, and MDM inventory rows.

-- name: CountSerialEvidence :one
SELECT
    (
      (SELECT count(*) FROM device_agent_device_syncs s
       WHERE s.organization_id = @organization_id
         AND LOWER(s.serial_number) = LOWER(@serial_number::text))
      + (SELECT count(*) FROM device_agent_state_reports r
         WHERE r.organization_id = @organization_id
           AND LOWER(r.serial_number) = LOWER(@serial_number::text))
    )::bigint AS agent_rows
  , (
      SELECT count(*)
      FROM mdm_devices d
      JOIN device_integration_configs c
        ON c.id = d.device_integration_config_id
       AND c.deleted IS FALSE
      WHERE d.organization_id = @organization_id
        AND LOWER(d.serial_number) = LOWER(@serial_number::text)
    )::bigint AS inventory_rows;

-- DeleteQuietAgentUser removes an agent that reports no serial: its quiet
-- serial-less state report, and its user's quiet account heartbeat when the
-- user has no serial evidence (otherwise the heartbeat is not this device's).

-- name: DeleteQuietAgentUser :one
WITH heartbeats AS (
  DELETE FROM device_agent_syncs a
  WHERE a.organization_id = @organization_id
    AND LOWER(a.email) = LOWER(@email::text)
    AND a.last_seen_at < @quiet_since::timestamptz
    AND NOT EXISTS (
      SELECT 1
      FROM device_agent_device_syncs s
      WHERE s.organization_id = @organization_id
        AND LOWER(s.email) = LOWER(@email::text)
    )
    AND NOT EXISTS (
      SELECT 1
      FROM device_agent_state_reports r
      WHERE r.organization_id = @organization_id
        AND r.serial_number IS NOT NULL
        AND LOWER(r.email) = LOWER(@email::text)
    )
  RETURNING 1
)
, reports AS (
  DELETE FROM device_agent_state_reports r
  WHERE r.organization_id = @organization_id
    AND r.serial_number IS NULL
    AND LOWER(r.email) = LOWER(@email::text)
    AND r.reported_at < @quiet_since::timestamptz
  RETURNING 1
)
SELECT ((SELECT count(*) FROM heartbeats) + (SELECT count(*) FROM reports))::bigint AS deleted;

-- CountUserEvidence reads what still makes up a serial-less device: its
-- state report, or its user's account heartbeat when the user has no serial
-- evidence. After DeleteQuietAgentUser both are fresh ones.

-- name: CountUserEvidence :one
SELECT (
    (SELECT count(*) FROM device_agent_state_reports r
     WHERE r.organization_id = @organization_id
       AND r.serial_number IS NULL
       AND LOWER(r.email) = LOWER(@email::text))
  + (SELECT count(*) FROM device_agent_syncs a
     WHERE a.organization_id = @organization_id
       AND LOWER(a.email) = LOWER(@email::text)
       AND NOT EXISTS (
         SELECT 1
         FROM device_agent_device_syncs s
         WHERE s.organization_id = @organization_id
           AND LOWER(s.email) = LOWER(@email::text)
       )
       AND NOT EXISTS (
         SELECT 1
         FROM device_agent_state_reports r
         WHERE r.organization_id = @organization_id
           AND r.serial_number IS NOT NULL
           AND LOWER(r.email) = LOWER(@email::text)
       ))
)::bigint AS remaining;

-- ListOrganizationsWithStaleDevices narrows the expiry sweep to organizations
-- holding a row older than the cutoff. It over-selects (a machine whose
-- heartbeat is old but whose report is fresh is not stale), and the sweep
-- settles each candidate against the fleet itself.

-- name: ListOrganizationsWithStaleDevices :many
SELECT organization_id FROM mdm_devices WHERE missing_since < @stale_before::timestamptz
UNION
SELECT organization_id FROM device_agent_device_syncs WHERE last_seen_at < @stale_before::timestamptz
UNION
SELECT organization_id FROM device_agent_syncs WHERE last_seen_at < @stale_before::timestamptz
UNION
SELECT organization_id FROM device_agent_state_reports WHERE reported_at < @stale_before::timestamptz
ORDER BY organization_id;
