-- mcp_metadata.header_display_names is the deprecated store for header
-- display names, keyed by variable name. Nothing writes it any more; hosted
-- MCP servers still read it for request header aliases.

-- name: ListPendingMetadata :many
-- Metadata rows whose deprecated column holds anything.
SELECT id
FROM mcp_metadata
WHERE header_display_names <> '{}'::jsonb
ORDER BY id;

-- name: LockPendingMetadata :one
-- Locks one metadata row for the rewrite. Returns no row once the column is
-- empty.
SELECT id, project_id, header_display_names
FROM mcp_metadata
WHERE id = @id
  AND header_display_names <> '{}'::jsonb
FOR UPDATE;

-- name: ReadPendingMetadata :one
-- LockPendingMetadata without the lock, for a dry run.
SELECT id, project_id, header_display_names
FROM mcp_metadata
WHERE id = @id
  AND header_display_names <> '{}'::jsonb;

-- name: SetDeprecatedLabels :exec
UPDATE mcp_metadata
SET header_display_names = @header_display_names
WHERE id = @id
  AND project_id = @project_id;
