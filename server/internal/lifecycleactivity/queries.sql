-- name: LatestAPIKeyActivity :one
-- Whole-organization historical use includes revoked/expired keys, all key
-- shapes and soft-deleted projects. A project attribution must still belong to
-- the organization. Key-management list queries deliberately omit these rows.
SELECT max(k.last_accessed_at)::timestamptz AS latest
FROM api_keys k
WHERE k.organization_id = @organization_id
  AND k.last_accessed_at >= @observed_from::timestamptz
  AND k.last_accessed_at < @observed_to::timestamptz
  AND (k.project_id IS NULL OR EXISTS (
    SELECT 1 FROM projects p
    WHERE p.id = k.project_id AND p.organization_id = k.organization_id
  ));

-- name: LatestSignInActivity :one
-- Only creation is organization-local: exchange/provider times can be inherited.
-- Shared sessions have no persisted per-organization provider provenance, even
-- when an earlier local sign-out marker is subsequently enriched. Keep them and
-- missing provider times as deferral evidence. A verified-email presence flag
-- recognizes enriched sign-out markers without selecting or returning the email.
-- Their enrichment time is not persisted: neither creation nor updated_at dates
-- the exchange. Keep overlapping reads incomplete without inventing a timestamp.
WITH observations AS (
  SELECT s.idp_authenticated_at, s.authentication_method, s.created_at,
    (s.verified_email IS NOT NULL AND s.verified_email <> '') AS has_verified_email,
    EXISTS (
      SELECT 1 FROM sign_ins prior
      WHERE prior.user_id = s.user_id
        AND prior.workos_session_id = s.workos_session_id
        AND prior.organization_id <> s.organization_id
    ) AS shared_session
  FROM sign_ins s
  WHERE s.organization_id = @organization_id
    AND s.created_at < @observed_to::timestamptz
    AND s.user_id <> '' AND s.workos_session_id <> ''
)
SELECT
  max(idp_authenticated_at) FILTER (
    WHERE NOT shared_session
      AND idp_authenticated_at >= @observed_from::timestamptz
      AND idp_authenticated_at < @observed_to::timestamptz
  )::timestamptz AS latest,
  max(CASE
    WHEN shared_session AND idp_authenticated_at >= @observed_from::timestamptz
      AND idp_authenticated_at < @observed_to::timestamptz THEN idp_authenticated_at
    WHEN idp_authenticated_at IS NULL AND authentication_method <> ''
      AND created_at >= @observed_from::timestamptz THEN created_at
  END)::timestamptz AS unclassified_latest,
  COALESCE(bool_or(idp_authenticated_at IS NULL
    AND authentication_method = '' AND has_verified_email), false)::boolean AS uncertain_enrichment
FROM observations;

-- name: ListConfigurationActivity :many
-- Reuse the feed's tenant, half-open time, descending sequence cursor and limit.
-- Exclude delegated/system actors before pagination; retain unknown provenance.
-- Only classification fields cross the database boundary, never audit payloads.
SELECT a.seq, a.organization_id, a.actor_id, a.actor_type,
       a.created_at, a.acting_surface, a.is_internal
FROM audit_logs a
WHERE a.organization_id = @organization_id
  AND (sqlc.narg(cursor_seq)::int8 IS NULL OR a.seq < sqlc.narg(cursor_seq)::int8)
  AND a.created_at >= @created_from::timestamptz
  AND a.created_at < @created_to::timestamptz
  AND a.acting_surface IS DISTINCT FROM 'system'
  AND a.actor_type NOT IN ('agent', 'workload', 'system')
  AND NOT (a.actor_type = 'user' AND a.actor_id = 'system')
ORDER BY a.seq DESC
LIMIT 51;

-- name: ListSecurityActivity :many
-- Reuse the feed's tenant, half-open time, descending sequence cursor and limit.
-- Exclude delegated/system actors before pagination; retain unknown provenance.
-- Only classification fields cross the database boundary, never audit payloads.
SELECT a.seq, a.organization_id, a.actor_id, a.actor_type,
       a.created_at, a.acting_surface, a.is_internal
FROM security_audit_logs a
WHERE a.organization_id = @organization_id
  AND (sqlc.narg(cursor_seq)::int8 IS NULL OR a.seq < sqlc.narg(cursor_seq)::int8)
  AND a.created_at >= @created_from::timestamptz
  AND a.created_at < @created_to::timestamptz
  AND a.acting_surface IS DISTINCT FROM 'system'
  AND a.actor_type NOT IN ('agent', 'workload', 'system')
  AND NOT (a.actor_type = 'user' AND a.actor_id = 'system')
ORDER BY a.seq DESC
LIMIT 51;

-- name: SeedLifecycleConfigurationAuditFixture :exec
-- Synthetic bounded evidence rows for lifecycleactivity integration tests.
INSERT INTO audit_logs (
  organization_id, actor_id, actor_type, action, subject_id, subject_type,
  acting_surface, created_at
)
SELECT @organization_id, 'activity-fixture', @actor_type::text, 'withdraw',
       'activity-fixture', 'workload',
       CASE WHEN @actor_type::text = 'user' THEN 'channels' ELSE 'project_assistant' END,
       @created_at::timestamptz
FROM generate_series(1, @row_count::int);

-- name: SeedLifecycleSecurityAuditFixture :exec
-- Synthetic bounded evidence rows for lifecycleactivity integration tests.
INSERT INTO security_audit_logs (
  organization_id, actor_id, actor_type, action, subject_id, subject_type,
  acting_surface, created_at
)
SELECT @organization_id, 'activity-fixture', @actor_type::text, 'withdraw',
       'activity-fixture', 'workload',
       CASE WHEN @actor_type::text = 'user' THEN 'channels' ELSE 'project_assistant' END,
       @created_at::timestamptz
FROM generate_series(1, @row_count::int);

-- name: CheckLifecycleReadFailureFixture :one
-- A zero divisor injects a real PostgreSQL statement failure without changing
-- shared schema or permissions. Used to verify independent pooled reads.
SELECT (1 / @divisor::int)::int AS result;
