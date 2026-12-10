-- name: CreateAsset :one
-- Project-tier upsert. A project-scoped row carries both project_id and
-- organization_id; the DO UPDATE re-asserts organization_id so resurrected or
-- re-uploaded rows created before the dual-write get repaired on conflict.
INSERT INTO assets (
    name
  , url
  , project_id
  , organization_id
  , sha256
  , kind
  , content_type
  , content_length
) VALUES (
    @name
  , @url
  , @project_id::uuid
  , @organization_id::text
  , @sha256
  , @kind
  , @content_type
  , @content_length
)
ON CONFLICT (project_id, sha256) DO UPDATE SET
    deleted_at = NULL,
    url = @url,
    organization_id = EXCLUDED.organization_id,
    updated_at = clock_timestamp()
RETURNING *;

-- name: CreateOrganizationAsset :one
-- Organization-tier upsert (project_id IS NULL, organization_id set). The ON
-- CONFLICT target repeats the assets_organization_id_sha256_key partial index
-- predicate verbatim: Postgres refuses to infer a partial index from a
-- mismatched predicate, and a conflict against a non-arbiter index would
-- surface as an uncaught 23505 on the second upload of the same bytes.
INSERT INTO assets (
    name
  , url
  , organization_id
  , sha256
  , kind
  , content_type
  , content_length
) VALUES (
    @name
  , @url
  , @organization_id::text
  , @sha256
  , @kind
  , @content_type
  , @content_length
)
ON CONFLICT (organization_id, sha256)
  WHERE project_id IS NULL AND organization_id IS NOT NULL
DO UPDATE SET
    deleted_at = NULL,
    url = @url,
    updated_at = clock_timestamp()
RETURNING *;

-- name: CreatePlatformAsset :one
-- Platform-tier upsert (project_id IS NULL, organization_id IS NULL). The ON
-- CONFLICT target repeats the assets_platform_sha256_key partial index
-- predicate verbatim, for the same arbiter-inference reason as the
-- organization-tier upsert.
INSERT INTO assets (
    name
  , url
  , sha256
  , kind
  , content_type
  , content_length
) VALUES (
    @name
  , @url
  , @sha256
  , @kind
  , @content_type
  , @content_length
)
ON CONFLICT (sha256)
  WHERE project_id IS NULL AND organization_id IS NULL
DO UPDATE SET
    deleted_at = NULL,
    url = @url,
    updated_at = clock_timestamp()
RETURNING *;

-- name: SeedProjectAssetWithoutOrganization :one
-- Test fixture only: simulates a project-tier row created before the
-- organization_id dual-write shipped. Application code must use CreateAsset,
-- which always sets organization_id.
INSERT INTO assets (
    name
  , url
  , project_id
  , sha256
  , kind
  , content_type
  , content_length
) VALUES (
    @name
  , @url
  , @project_id::uuid
  , @sha256
  , @kind
  , @content_type
  , @content_length
)
RETURNING *;

-- name: GetProjectAsset :one
SELECT * FROM assets WHERE project_id = @project_id::uuid AND id = @id;

-- Dedupe lookups skip soft-deleted rows so uploads of previously deleted
-- bytes fall through to the Create* upserts, which resurrect the row by
-- clearing deleted_at. Returning a deleted row here would short-circuit
-- before that resurrection and hand back an asset the serve path refuses.
-- name: GetProjectAssetBySHA256 :one
SELECT * FROM assets
WHERE project_id = @project_id::uuid
  AND sha256 = @sha256
  AND deleted IS FALSE;

-- name: GetOrganizationAssetBySHA256 :one
SELECT * FROM assets
WHERE organization_id = @organization_id::text
  AND project_id IS NULL
  AND sha256 = @sha256
  AND deleted IS FALSE;

-- name: GetPlatformAssetBySHA256 :one
SELECT * FROM assets
WHERE project_id IS NULL
  AND organization_id IS NULL
  AND sha256 = @sha256
  AND deleted IS FALSE;

-- name: ListProjectAssetsByContentMAC :many
-- Keyed dedupe lookup for chat attachments. content_macs lists the content's
-- keyed hash under every pepper version, current first; rows come back in
-- that order, so a match under the current pepper is tried first.
SELECT * FROM assets
WHERE project_id = @project_id::uuid
  AND content_mac = ANY(@content_macs::text[])
  AND deleted IS FALSE
ORDER BY array_position(@content_macs::text[], content_mac), created_at;

-- name: CreateChatAttachmentAsset :one
-- Project-tier upsert for chat attachments. They store a keyed content_mac in
-- place of sha256, so the stored row cannot confirm guessed content. A NULL
-- content_mac (no pepper configured) never conflicts, so each upload gets its
-- own row. On conflict a live row keeps its url, so a concurrent upload of
-- the same bytes cannot orphan the object it already references; the caller
-- deletes its own upload when the returned url differs. The ON CONFLICT
-- target repeats the assets_project_id_content_mac_key predicate verbatim.
INSERT INTO assets (
    name
  , url
  , project_id
  , organization_id
  , content_mac
  , kind
  , content_type
  , content_length
) VALUES (
    @name
  , @url
  , @project_id::uuid
  , @organization_id::text
  , @content_mac
  , @kind
  , @content_type
  , @content_length
)
ON CONFLICT (project_id, content_mac) WHERE content_mac IS NOT NULL DO UPDATE SET
    deleted_at = NULL,
    url = CASE WHEN assets.deleted THEN EXCLUDED.url ELSE assets.url END,
    organization_id = EXCLUDED.organization_id,
    updated_at = clock_timestamp()
RETURNING *;

-- name: RepairChatAttachmentAssetURL :one
-- Points a live chat attachment whose object is missing at a fresh upload,
-- keeping its id so links already in chats keep working. Matching
-- previous_url makes concurrent repairs race safely: only the first updates
-- the row.
UPDATE assets
SET url = @url
  , updated_at = clock_timestamp()
WHERE project_id = @project_id::uuid
  AND id = @id
  AND url = @previous_url
  AND deleted IS FALSE
RETURNING *;

-- name: GetImageAssetURL :one
SELECT url, content_type, content_length, updated_at FROM assets WHERE id = @id AND kind = 'image';

-- name: GetOpenAPIv3AssetURL :one
SELECT url, content_type, content_length, updated_at
FROM assets
WHERE
  id = @id AND kind = 'openapiv3'
  AND project_id = @project_id::uuid;

-- name: GetFunctionAssetURL :one
SELECT url, content_type, content_length, updated_at
FROM assets
WHERE
  id = @id AND kind = 'functions'
  AND project_id = @project_id::uuid;

-- name: GetChatAttachmentAssetURL :one
-- A disabled organization's attachments are not served, including through
-- signed URLs minted before it was disabled.
SELECT assets.name, assets.url, assets.content_type, assets.content_length, assets.updated_at
FROM assets
JOIN projects p ON p.id = assets.project_id
JOIN organization_metadata om ON om.id = p.organization_id AND om.disabled_at IS NULL
WHERE
  assets.id = @id AND assets.kind = 'chat_attachment'
  AND assets.project_id = @project_id::uuid
  AND assets.deleted = false;

-- name: ListAssets :many
SELECT * FROM assets WHERE project_id = @project_id::uuid;

-- name: GetAssetsByID :many
SELECT id, url, sha256, content_type, content_length
FROM assets
WHERE project_id = @project_id::uuid
  AND id = ANY(@ids::uuid[])
  AND deleted IS FALSE;