-- name: ClassifyIssuers :many
-- Reports, for a page of live MCP sign-ins (user_session_issuers rows) in id
-- order, the facts the migration decides on. Pass only_id to read one sign-in
-- instead; apply and revert reread a sign-in this way once it is locked.
-- runner.go turns the facts into a category, so the rules live in one place.
--
-- Lengths are compared as exact intervals: a length a fraction of a second
-- off is a different length, and the whole-hour audit snapshot could not
-- restore it. A length with a month or year part is never a match either:
-- interval equality counts a month as 30 days, but the audit snapshot cannot
-- represent months, so revert could not restore it.
--
-- Audit lookups name the organization so they use
-- audit_logs_organization_subject_action_seq_idx. A sign-in's organization is
-- its own organization_id, or its project's.
SELECT
  i.id,
  COALESCE(i.organization_id, p.organization_id, '')::text AS organization_id,
  (i.project_id IS NOT NULL)::boolean AS project_owned,
  (
    i.session_duration = INTERVAL '14 days'
    AND EXTRACT(YEAR FROM i.session_duration) = 0 AND EXTRACT(MONTH FROM i.session_duration) = 0
  )::boolean AS fourteen_days,
  (
    i.session_duration = INTERVAL '24 hours'
    AND EXTRACT(YEAR FROM i.session_duration) = 0 AND EXTRACT(MONTH FROM i.session_duration) = 0
  )::boolean AS one_day,
  (i.session_inactivity_timeout_seconds IS NOT NULL)::boolean AS has_inactivity_timeout,
  (i.slug ~ '-setup-[0-9a-f]{12}$')::boolean AS setup_shaped_slug,
  -- Created by guided provider setup: the create entry records a 24-hour
  -- project sign-in whose slug then was <provider>-setup-<the last 12
  -- characters of an MCP server id in the project it was created in>. The
  -- current slug and project are not evidence, because sign-ins can be renamed
  -- and moved.
  EXISTS (
    SELECT 1
    FROM audit_logs AS a
    JOIN mcp_servers AS ms
      ON ms.project_id = a.project_id
      AND right(ms.id::text, 12) = right(a.after_snapshot ->> 'Slug', 12)
    WHERE a.organization_id = COALESCE(i.organization_id, p.organization_id)
      AND a.subject_type = 'user_session_issuer'
      AND a.subject_id = i.id::text
      AND a.action = 'user-session-issuer:create'
      AND a.after_snapshot ->> 'Slug' ~ '^[a-z0-9-]+-setup-[0-9a-f]{12}$'
      AND a.after_snapshot ->> 'SessionDurationHours' = '24'
  ) AS created_by_setup,
  -- An administrator changed the length or inactivity timeout at some point.
  -- This migration's own entries, from apply and revert, do not count.
  EXISTS (
    SELECT 1
    FROM audit_logs AS a
    WHERE a.organization_id = COALESCE(i.organization_id, p.organization_id)
      AND a.subject_type = 'user_session_issuer'
      AND a.subject_id = i.id::text
      AND a.action = 'user-session-issuer:update'
      AND a.actor_id <> @migration_actor_id::text
      AND (
        a.before_snapshot -> 'SessionDurationHours' IS DISTINCT FROM a.after_snapshot -> 'SessionDurationHours'
        OR a.before_snapshot -> 'SessionInactivityTimeoutSeconds' IS DISTINCT FROM a.after_snapshot -> 'SessionInactivityTimeoutSeconds'
      )
  ) AS limits_edited,
  -- A live session recorded an inactivity timeout longer than the one the
  -- migration sets, for example before an administrator removed the sign-in's
  -- timeout. Its next refresh takes the shorter of the two, so migrating the
  -- sign-in would shorten that session's window.
  EXISTS (
    SELECT 1
    FROM user_sessions AS s
    WHERE s.user_session_issuer_id = i.id
      AND s.deleted IS FALSE
      AND s.refresh_expires_at > now()
      AND s.session_inactivity_timeout_seconds > @inactivity_seconds::integer
  ) AS live_session_with_longer_timeout
FROM user_session_issuers AS i
LEFT JOIN projects AS p ON p.id = i.project_id
WHERE i.deleted IS FALSE
  AND (sqlc.narg('only_id')::uuid IS NULL OR i.id = sqlc.narg('only_id')::uuid)
  AND i.id > @after_id::uuid
ORDER BY i.id
LIMIT @batch_size::int;

-- name: SessionImpact :many
-- Live, refreshable MCP sessions on the given sign-ins, grouped by the
-- organization that owns each sign-in. The inactivity window of a refreshable
-- session starts when it is issued and restarts when a refresh rotates it into
-- a new row, so a row issued more than inactivity_seconds ago would already
-- have ended under that timeout. The cutoff is elapsed seconds, not calendar
-- days, matching the runtime. Sessions that exist when the migration runs keep
-- their current deadlines; this estimates who would have to sign in again more
-- often. Organization ids are only used to count organizations and are never
-- printed.
WITH cutoff AS (
  SELECT now() - make_interval(secs => @inactivity_seconds::integer) AS issued_at
)
SELECT
  COALESCE(i.organization_id, p.organization_id, '')::text AS organization_id,
  COUNT(*) FILTER (WHERE s.created_at <= cutoff.issued_at)::bigint AS issued_over_7_days_ago,
  COUNT(*) FILTER (WHERE s.created_at > cutoff.issued_at)::bigint AS issued_within_7_days
FROM user_sessions AS s
CROSS JOIN cutoff
JOIN user_session_issuers AS i ON i.id = s.user_session_issuer_id
LEFT JOIN projects AS p ON p.id = i.project_id
WHERE s.user_session_issuer_id = ANY(@issuer_ids::uuid[])
  AND s.deleted IS FALSE
  AND s.refresh_token_hash IS NOT NULL
  -- Dashboard sessions store a placeholder instead of a refresh token. They
  -- end with their 1-hour access token and never refresh.
  AND s.refresh_token_hash NOT LIKE 'dashboard-mint:%'
  AND s.refresh_expires_at > now()
GROUP BY COALESCE(i.organization_id, p.organization_id, '');

-- name: LockIssuer :one
-- Locks one sign-in row for the rest of the transaction. Taken after the
-- owner-binding advisory lock, the order every issuer writer uses.
SELECT *
FROM user_session_issuers
WHERE id = @id::uuid
FOR UPDATE;

-- name: SetIssuerLimits :one
-- Sets a sign-in's maximum and inactivity timeout. NULL inactivity removes the
-- timeout, which only revert uses.
UPDATE user_session_issuers
SET
  session_duration = @session_duration::interval,
  session_inactivity_timeout_seconds = sqlc.narg('session_inactivity_timeout_seconds')::integer,
  updated_at = clock_timestamp()
WHERE id = @id::uuid
RETURNING *;

-- name: ListRevertCandidates :many
-- Sign-ins that still have the values the migration sets and have at least one
-- update entry from it. Revert decides on each after locking it.
SELECT i.id
FROM user_session_issuers AS i
LEFT JOIN projects AS p ON p.id = i.project_id
WHERE i.deleted IS FALSE
  AND i.id > @after_id::uuid
  AND i.session_inactivity_timeout_seconds = @inactivity_seconds::integer
  AND i.session_duration = @session_duration::interval
  AND EXISTS (
    SELECT 1
    FROM audit_logs AS a
    WHERE a.organization_id = COALESCE(i.organization_id, p.organization_id)
      AND a.subject_type = 'user_session_issuer'
      AND a.subject_id = i.id::text
      AND a.action = 'user-session-issuer:update'
      AND a.actor_id = @migration_actor_id::text
  )
ORDER BY i.id
LIMIT @batch_size::int;

-- name: LatestUpdate :one
-- The sign-in's most recent update entry: who wrote it and the length before
-- it. Revert reads it under the sign-in's lock, so the length it restores comes
-- from the entry that is latest when it writes.
SELECT
  a.actor_id,
  COALESCE((a.before_snapshot ->> 'SessionDurationHours')::integer, 0)::integer AS previous_session_duration_hours
FROM audit_logs AS a
WHERE a.organization_id = @organization_id::text
  AND a.subject_type = 'user_session_issuer'
  AND a.subject_id = @subject_id::text
  AND a.action = 'user-session-issuer:update'
ORDER BY a.seq DESC
LIMIT 1;

-- name: GetIssuerFixture :one
-- Test fixture: reads a sign-in by id, deleted or not.
SELECT * FROM user_session_issuers WHERE id = @id::uuid;

-- name: SetIssuerFixture :exec
-- Test fixture: sets a sign-in's slug, limits, redirect hosts and deletion
-- directly, as an admin edit or an earlier deletion would have.
UPDATE user_session_issuers
SET
  project_id = @project_id::uuid,
  slug = @slug::text,
  session_duration = @session_duration::interval,
  session_inactivity_timeout_seconds = sqlc.narg('session_inactivity_timeout_seconds')::integer,
  allowed_redirect_hosts = @allowed_redirect_hosts::text[],
  deleted_at = CASE WHEN @deleted::boolean THEN COALESCE(deleted_at, clock_timestamp()) ELSE NULL END
WHERE id = @id::uuid;

-- name: CountMigrationAuditEntriesFixture :one
-- Test fixture: this migration's customer-visible update entries for one
-- sign-in that record the given change.
SELECT COUNT(*)::bigint
FROM audit_logs
WHERE subject_id = @subject_id::text
  AND action = 'user-session-issuer:update'
  AND actor_id = @actor_id::text
  AND NOT is_internal
  AND before_snapshot ->> 'SessionDurationHours' = @before_hours::text
  AND after_snapshot ->> 'SessionDurationHours' = @after_hours::text
  AND after_snapshot ->> 'SessionInactivityTimeoutSeconds' = @after_inactivity_seconds::text;

-- name: InsertSessionFixture :exec
-- Test fixture: a live MCP session issued at a given time, refreshable or not,
-- with an optional recorded inactivity timeout.
INSERT INTO user_sessions (
  project_id, organization_id, user_session_issuer_id, subject_urn, jti,
  refresh_token_hash, refresh_expires_at, expires_at, session_inactivity_timeout_seconds, created_at
) VALUES (
  @project_id::uuid, sqlc.narg('organization_id')::text, @user_session_issuer_id::uuid, 'user:fixture', @jti::text,
  sqlc.narg('refresh_token_hash')::text, now() + INTERVAL '1 day', now() + INTERVAL '1 hour',
  sqlc.narg('session_inactivity_timeout_seconds')::integer, @created_at::timestamptz
);

-- name: InsertMCPServerFixture :one
-- Test fixture: an MCP server in a project, whose id a guided setup sign-in's
-- slug ends with. A server needs exactly one backend and built-in backends are
-- unique per project, so each fixture names its own placeholder.
INSERT INTO mcp_servers (project_id, slug, name, visibility, builtin_backend)
VALUES (@project_id::uuid, @slug::text, @slug::text, 'private', 'fixture-' || @slug::text)
RETURNING id;
