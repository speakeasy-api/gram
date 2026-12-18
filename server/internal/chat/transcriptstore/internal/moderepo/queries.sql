-- name: GetMode :one
-- The project's stored mode. No row means plaintext mode.
SELECT mode FROM project_chat_transcript_modes WHERE project_id = @project_id;

-- name: InsertShadow :execrows
-- Puts a plaintext project of the organization in shadow mode. A project that
-- already has a mode keeps it, and a project of another organization matches
-- nothing.
INSERT INTO project_chat_transcript_modes (project_id, organization_id, mode)
SELECT p.id, p.organization_id, 'shadow'
FROM projects p
WHERE p.id = @project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE
ON CONFLICT (project_id) DO NOTHING;

-- name: SeedShadow :exec
-- InsertShadow for projects named by a configuration list, which does not say
-- whose they are.
INSERT INTO project_chat_transcript_modes (project_id, organization_id, mode)
SELECT p.id, p.organization_id, 'shadow'
FROM projects p
WHERE p.id = ANY(@project_ids::uuid[]) AND p.deleted IS FALSE
ON CONFLICT (project_id) DO NOTHING;

-- name: ListProjects :many
-- The organization's projects, each with its stored mode, its messages and how
-- many of them have a current transcript. A transcript in the old format does
-- not count, because encrypted mode refuses it. The counts are index-only.
SELECT p.id, p.name, p.slug,
       coalesce(m.mode, '')::text AS mode,
       m.mode_changed_at,
       messages.total::bigint AS messages,
       (transcripts.total - old_format.total)::bigint AS transcripts
FROM projects p
LEFT JOIN project_chat_transcript_modes m ON m.project_id = p.id
CROSS JOIN LATERAL (
  SELECT count(*) AS total FROM chat_messages c WHERE c.project_id = p.id
) AS messages
CROSS JOIN LATERAL (
  SELECT count(*) AS total FROM chat_message_transcripts t WHERE t.project_id = p.id
) AS transcripts
CROSS JOIN LATERAL (
  SELECT count(*) AS total FROM chat_message_transcripts t WHERE t.project_id = p.id AND t.source_hash IS NOT NULL
) AS old_format
WHERE p.organization_id = @organization_id AND p.deleted IS FALSE
ORDER BY p.name, p.id;
