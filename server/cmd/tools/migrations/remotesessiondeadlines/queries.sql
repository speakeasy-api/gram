-- name: CountDeadlines :one
-- Classifies the live grants of live clients by whether their stored
-- deadlines match the ones the client's current limits set, computed exactly
-- as sessiondeadlines.Compute computes them, with the
-- one-hour inactivity floor the computed checks enforce. Names nothing.
WITH grants AS (
    SELECT
        (c.session_inactivity_timeout_seconds IS NOT NULL OR c.session_maximum_duration_seconds IS NOT NULL) AS limited,
        (
            s.session_expires_at IS NOT DISTINCT FROM COALESCE(s.authorized_at, s.created_at) + c.session_maximum_duration_seconds * interval '1 second'
            AND s.session_idle_expires_at IS NOT DISTINCT FROM CASE
                WHEN c.session_inactivity_timeout_seconds IS NULL THEN NULL
                ELSE LEAST(COALESCE(s.last_used_at, s.authorized_at, s.created_at) + GREATEST(c.session_inactivity_timeout_seconds, 3600) * interval '1 second', COALESCE(s.authorized_at, s.created_at) + c.session_maximum_duration_seconds * interval '1 second')
            END
        ) AS current_deadlines,
        s.authorized_at IS NULL AS legacy
    FROM remote_sessions AS s
    JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
    WHERE s.deleted IS FALSE
      AND c.deleted IS FALSE
)
SELECT
    (SELECT COUNT(*) FROM remote_session_clients
     WHERE deleted IS FALSE
       AND (session_inactivity_timeout_seconds IS NOT NULL OR session_maximum_duration_seconds IS NOT NULL))::bigint AS limited_clients,
    COUNT(*) FILTER (WHERE limited AND current_deadlines)::bigint AS limited_current,
    COUNT(*) FILTER (WHERE limited AND NOT current_deadlines)::bigint AS limited_pending,
    COUNT(*) FILTER (WHERE limited AND NOT current_deadlines AND legacy)::bigint AS limited_pending_legacy,
    COUNT(*) FILTER (WHERE NOT limited AND current_deadlines)::bigint AS unlimited,
    COUNT(*) FILTER (WHERE NOT limited AND NOT current_deadlines)::bigint AS unlimited_with_deadlines
FROM grants;

-- name: ListClientsToReconcile :many
-- One page of live clients, in id order after after_id, whose grants the
-- backfill reconciles: every client with an inactivity timeout or a maximum,
-- and every client without one that still has a live grant storing a
-- deadline (left by a writer that cleared the client's last limit without
-- recomputing).
SELECT c.id
FROM remote_session_clients AS c
WHERE c.deleted IS FALSE
  AND c.id > @after_id
  AND (
    c.session_inactivity_timeout_seconds IS NOT NULL
    OR c.session_maximum_duration_seconds IS NOT NULL
    OR EXISTS (
      SELECT 1
      FROM remote_sessions AS s
      WHERE s.remote_session_client_id = c.id
        AND s.deleted IS FALSE
        AND (s.session_expires_at IS NOT NULL OR s.session_idle_expires_at IS NOT NULL)
    )
  )
ORDER BY c.id
LIMIT @batch_size;

-- name: LockClient :one
-- Takes the client row lock a limit change takes before it recomputes, so the
-- backfill and a concurrent limit change or authorization run one at a time.
-- No row means the client was deleted since it was listed.
SELECT id
FROM remote_session_clients
WHERE id = @id
  AND deleted IS FALSE
FOR UPDATE;
