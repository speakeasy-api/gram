-- name: CreateProject :one
INSERT INTO projects (
    name
  , slug
  , organization_id
) VALUES (
    @name
  , @slug
  , @organization_id
)
RETURNING *;

-- name: UpdateProject :one
UPDATE projects
SET name = @name,
    updated_at = clock_timestamp()
WHERE id = @project_id
  AND deleted IS FALSE
RETURNING *;

-- name: ListProjectsByOrganization :many
SELECT *
FROM projects
WHERE organization_id = @organization_id
  AND deleted IS FALSE
ORDER BY id ASC;

-- name: ListProjectNamesIncludingDeleted :many
-- Every project of an organization, deleted ones included, for labelling
-- records written while they existed. The deleted flag says whether the
-- project still has a page to link to.
SELECT id, name, slug, deleted
FROM projects
WHERE organization_id = @organization_id
ORDER BY deleted ASC, created_at DESC;

-- name: ListProjectsByOrganizationLimited :many
SELECT *
FROM projects
WHERE organization_id = @organization_id
  AND deleted IS FALSE
ORDER BY id ASC
LIMIT @limit_value;

-- name: ListProjectsByOrganizationPage :many
SELECT *
FROM projects
WHERE organization_id = @organization_id
  AND deleted IS FALSE
  AND id > @after_id
ORDER BY id ASC
LIMIT LEAST(GREATEST(@limit_value::integer, 1), 100);

-- GetFirstProject returns any non-deleted project. Used by the hooks
-- local-dev session-cache fallback to pick a target project without
-- needing to know which org owns it. Local-dev only.
-- name: GetFirstProject :one
SELECT *
FROM projects
WHERE deleted IS FALSE
ORDER BY id ASC
LIMIT 1;

-- name: GetProjectBySlug :one
SELECT *
FROM projects
WHERE slug = @slug
  AND organization_id = @organization_id
  AND deleted IS FALSE;

-- name: GetProjectByID :one
SELECT *
FROM projects
WHERE id = @id
  AND deleted IS FALSE;

-- name: GetProjectByIDForUpdate :one
SELECT *
FROM projects
WHERE id = @id
  AND deleted IS FALSE
FOR UPDATE;

-- name: GetProjectByIDAndOrganizationID :one
SELECT *
FROM projects
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE;

-- name: GetProjectByIDAndOrganizationIDForUpdate :one
SELECT *
FROM projects
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
FOR UPDATE;

-- name: GetProjectWithOrganizationMetadata :one
SELECT 
    -- Project fields
    p.id as project_id,
    p.name as project_name,
    p.slug as project_slug,
    
    -- Organization metadata fields
    om.*
    
FROM projects p
INNER JOIN organization_metadata om ON p.organization_id = om.id
WHERE p.deleted IS FALSE
  AND p.id = @id;

-- name: UploadProjectLogo :one
UPDATE projects
SET logo_asset_id = @logo_asset_id,
    updated_at = clock_timestamp()
WHERE id = @project_id
  AND deleted IS FALSE
RETURNING *;

-- name: ListAllowedOriginsByProjectID :many
SELECT *
FROM project_allowed_origins
WHERE project_id = @project_id
  AND deleted IS FALSE
ORDER BY created_at DESC;

-- name: ListApprovedOriginsByProjectID :many
SELECT origin
FROM project_allowed_origins
WHERE project_id = @project_id
  AND status = 'approved'
  AND deleted IS FALSE
ORDER BY created_at DESC;

-- name: UpsertAllowedOrigin :one
INSERT INTO project_allowed_origins (
    project_id
  , origin
  , status
) VALUES (
    @project_id
  , @origin
  , @status
)
ON CONFLICT (project_id, origin) WHERE deleted IS FALSE
DO UPDATE SET
    status = EXCLUDED.status,
    updated_at = clock_timestamp()
RETURNING *;

-- name: DeleteProject :one
UPDATE projects
SET deleted_at = clock_timestamp()
WHERE id = @id
  AND deleted_at IS NULL
RETURNING id;

-- name: LockProjectForEMADeletion :one
SELECT id FROM projects WHERE id = @project_id AND organization_id = @organization_id AND deleted IS FALSE FOR UPDATE;

-- name: CountActiveProjectEMABindings :one
SELECT count(*) FROM remote_session_ema_bindings WHERE project_id = @project_id AND organization_id = @organization_id AND state IS DISTINCT FROM 'unlinked';

-- name: DeleteProjectEMATombstones :exec
DELETE FROM remote_session_ema_bindings WHERE project_id = @project_id AND organization_id = @organization_id AND state = 'unlinked';

-- name: LockOtherActiveProject :one
-- FOR SHARE waits for an in-flight project delete, then rechecks the row, so a
-- concurrently deleted project is not reported as still active.
SELECT id
FROM projects
WHERE organization_id = @organization_id
  AND deleted IS FALSE
  AND id <> @project_id
LIMIT 1
FOR SHARE;

-- name: LockLiveProjectForWorkloadGrant :one
-- FOR SHARE orders a device-agent token exchange against a concurrent project
-- delete: the exchange waits for it, then sees the project gone.
SELECT id
FROM projects
WHERE id = @project_id
  AND organization_id = @organization_id
  AND deleted IS FALSE
FOR SHARE;
