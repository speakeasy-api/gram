-- name: GetAssistantTokenRevocation :one
SELECT t.deleted AS thread_deleted, a.deleted AS assistant_deleted, a.status AS assistant_status
FROM assistant_threads t
JOIN assistants a ON a.id = t.assistant_id
WHERE t.id = @thread_id
  AND t.assistant_id = @assistant_id
  AND t.project_id = @project_id
  AND a.project_id = @project_id;

-- name: ListKitInferenceSessionBindings :many
-- Resolve provider session attribution only inside the authenticated runtime.
SELECT s.acp_session_id, t.id AS thread_id, t.chat_id
FROM assistant_kit_sessions s
JOIN assistant_runtimes r ON r.id = s.runtime_id AND r.project_id = s.project_id AND r.assistant_id = s.assistant_id
JOIN assistants a ON a.id = r.assistant_id AND a.project_id = r.project_id
JOIN assistant_threads t ON t.id = s.assistant_thread_id AND t.project_id = s.project_id AND t.assistant_id = s.assistant_id
JOIN chats c ON c.id = t.chat_id AND c.project_id = t.project_id
WHERE s.runtime_id = @runtime_id AND s.project_id = @project_id AND s.assistant_id = @assistant_id
  AND r.runtime_version = 3 AND a.runtime_version = 3
  AND NOT r.deleted AND NOT r.ended AND r.state IN ('starting', 'active') AND NOT a.deleted AND a.status = 'active'
  AND NOT t.deleted AND NOT c.deleted
  AND CASE WHEN r.backend = 'ate' THEN
    r.backend_metadata_json->'threads'->(t.id::text)->'configured' = 'true'::jsonb
    AND r.backend_metadata_json->'threads'->(t.id::text)->'workload' = @workload_binding::jsonb
  ELSE r.backend_metadata_json->'workload' = @workload_binding::jsonb END;

-- name: ListKitWorkloadBindings :many
-- The workload subject is unique to one runtime generation, not a guest claim.
SELECT r.id AS runtime_id, r.assistant_id, r.backend_metadata_json,
  (r.runtime_version = 3 AND a.runtime_version = 3
   AND NOT r.deleted AND NOT r.ended AND r.state IN ('starting', 'active')
   AND NOT a.deleted AND a.status = 'active')::boolean AS active
FROM assistant_runtimes r
JOIN assistants a ON a.id = r.assistant_id AND a.project_id = r.project_id
WHERE r.project_id = @project_id AND a.organization_id = @organization_id AND r.backend <> 'ate'
  AND r.backend_metadata_json->'workload'->>'issuer_id' = @issuer_id::text
  AND r.backend_metadata_json->'workload'->>'subject' = @subject::text
UNION ALL
-- ATE owns a distinct workload per thread. Keep stale and ambiguous matches
-- visible to callers so they cannot fall through to ordinary workload access.
SELECT r.id AS runtime_id, r.assistant_id,
  jsonb_build_object('runtime_id', r.id, 'runtime_version', r.runtime_version,
    'project_id', r.project_id, 'assistant_id', r.assistant_id,
    'ate_thread_id', binding.key, 'ate_correlation_id', t.correlation_id,
    'workload', binding.value->'workload')::jsonb AS backend_metadata_json,
  COALESCE(r.runtime_version = 3 AND a.runtime_version = 3
    AND NOT r.deleted AND NOT r.ended AND r.state IN ('starting', 'active')
    AND NOT a.deleted AND a.status = 'active' AND NOT t.deleted
    AND r.backend_metadata_json->>'runtime_id' = r.id::text
    AND r.backend_metadata_json->>'assistant_id' = r.assistant_id::text
    AND r.backend_metadata_json->>'project_id' = r.project_id::text
    AND binding.value->'configured' = 'true'::jsonb
    AND binding.value->>'actor_uid' <> ''
    AND binding.value->>'actor_uid' = @actor_uid::text
    AND @subject::text = 'actor/' || (r.backend_metadata_json->>'atespace') || '/' || (binding.value->>'actor_name'), false)::boolean AS active
FROM assistant_runtimes r
JOIN assistants a ON a.id = r.assistant_id AND a.project_id = r.project_id
CROSS JOIN LATERAL jsonb_each(r.backend_metadata_json->'threads') binding
LEFT JOIN assistant_threads t ON t.id::text = binding.key AND t.assistant_id = r.assistant_id AND t.project_id = r.project_id
WHERE r.project_id = @project_id AND a.organization_id = @organization_id AND r.backend = 'ate'
  AND binding.value->'workload'->>'issuer_id' = @issuer_id::text
  AND binding.value->'workload'->>'subject' = @subject::text;
