-- Every write of a Slack workspace connection's token bundle: both copies
-- (credentials_encrypted under the platform key, credentials_org_encrypted
-- under the organization's key). Nothing else writes those columns; package
-- slackcredentials calls these queries and owns the sealing rules, and its
-- tests check that every write here is fenced on the organization's
-- transition generation for the slack-workspace-tokens use case.

-- name: SetSlackDirectoryCredentials :one
-- Stores a new or refreshed token bundle as the copies sealed under the
-- decided transition generation, for the connection generation the caller
-- holds. No rows means the connection was disconnected or reauthorized, or
-- the transition moved since the decision; the caller tells them apart by
-- reading the transition again.
UPDATE slack_directory_connections AS c
SET
    credentials_encrypted = sqlc.narg('platform_copy'),
    credentials_org_encrypted = sqlc.narg('org_copy'),
    updated_at = clock_timestamp()
WHERE c.organization_id = @organization_id
  AND c.id = @id
  AND c.generation = @generation
  AND c.disconnected_at IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = c.organization_id AND t.use_case = 'slack-workspace-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation
RETURNING *;

-- name: DisconnectSlackDirectoryConnection :one
-- orgencryption:unfenced erasing both copies is correct under any transition state
UPDATE slack_directory_connections SET
credentials_encrypted = NULL, credentials_org_encrypted = NULL, granted_scopes = '{}', generation = @generation,
health = 'disconnected', disconnected_at = clock_timestamp(), updated_at = clock_timestamp(), last_error_code = NULL
WHERE organization_id = @organization_id AND id = @id AND generation = @expected_generation
RETURNING *;

-- name: ListSlackDirectoryCredentialsWaiting :many
-- Token bundles of the organization with a platform-key copy and no
-- organization-key copy, paged by id.
SELECT c.id, c.credentials_encrypted::text AS platform_copy
FROM slack_directory_connections AS c
WHERE c.organization_id = @organization_id
  AND c.credentials_encrypted IS NOT NULL
  AND c.credentials_org_encrypted IS NULL
  AND (sqlc.narg('after')::uuid IS NULL OR c.id > sqlc.narg('after')::uuid)
ORDER BY c.id
LIMIT @limit_value;

-- name: SealSlackDirectoryCredentialsWaiting :execrows
-- Adds the organization-key copy of a token bundle the backfill sealed. It
-- lands only while the row still holds the platform-key copy that was read and
-- no organization-key copy, so a bundle a refresh replaced meanwhile is left
-- for the next pass. The same bundle sealed again is not a change to the
-- connection, so updated_at stays.
UPDATE slack_directory_connections AS c
SET credentials_org_encrypted = @org_copy
WHERE c.id = @id
  AND c.organization_id = @organization_id
  AND c.credentials_encrypted = @platform_copy
  AND c.credentials_org_encrypted IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = c.organization_id AND t.use_case = 'slack-workspace-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation;

-- name: ListSlackDirectoryCredentialsSealed :many
-- Token bundles of the organization that hold both copies, paged by id, for
-- verification.
SELECT c.id, c.credentials_encrypted::text AS platform_copy, c.credentials_org_encrypted::text AS org_copy
FROM slack_directory_connections AS c
WHERE c.organization_id = @organization_id
  AND c.credentials_encrypted IS NOT NULL
  AND c.credentials_org_encrypted IS NOT NULL
  AND (sqlc.narg('after')::uuid IS NULL OR c.id > sqlc.narg('after')::uuid)
ORDER BY c.id
LIMIT @limit_value;

-- name: CountSlackDirectoryCredentialCopies :one
-- The organization's token bundle counts for the backfill and finalize.
-- Waiting bundles recorded as unreadable count as unreadable only while the
-- recorded hash still matches the stored platform-key copy. organization_id is
-- NOT NULL, so nothing is unattributed.
-- value_count and last_written_at cover every row of the organization storing
-- a value under either key, as ListOrganizationsWith* reports them.
SELECT
    COUNT(*) FILTER (
        WHERE c.credentials_encrypted IS NOT NULL
          AND c.credentials_org_encrypted IS NULL
          AND u.id IS NULL
    )::bigint AS waiting,
    COUNT(*) FILTER (
        WHERE c.credentials_encrypted IS NOT NULL
          AND c.credentials_org_encrypted IS NULL
          AND u.id IS NOT NULL
    )::bigint AS unreadable,
    COUNT(*) FILTER (
        WHERE c.credentials_encrypted IS NOT NULL
    )::bigint AS platform_copies,
    COUNT(*) FILTER (
        WHERE (c.credentials_encrypted IS NOT NULL OR c.credentials_org_encrypted IS NOT NULL)
    )::bigint AS value_count,
    MAX(c.updated_at) FILTER (
        WHERE (c.credentials_encrypted IS NOT NULL OR c.credentials_org_encrypted IS NOT NULL)
    )::timestamptz AS last_written_at
FROM slack_directory_connections AS c
LEFT JOIN organization_encryption_unreadable_values AS u
  ON u.organization_id = c.organization_id
  AND u.use_case = 'slack-workspace-tokens'
  AND u.source_column = 'slack_directory_connections.credentials_encrypted'
  AND u.row_id = c.id::text
  AND u.platform_ciphertext_sha256 = sha256(convert_to(c.credentials_encrypted, 'UTF8'))
WHERE c.organization_id = @organization_id;

-- name: ClearSlackDirectoryCredentialPlatformCopies :one
-- Destroys up to limit platform-key copies of the organization's token
-- bundles after finalize. Bundles with an organization-key copy keep it; those
-- recorded as unreadable have none, so their workspaces need reconnecting.
-- Either way this is not a change to the connection, so updated_at stays.
-- Returns how many cleared copies stood alone and how many stood beside an
-- organization-key copy. The outer statement rechecks that the platform-key
-- copy is still set, so a row a concurrent clear already emptied is neither
-- updated nor counted.
WITH cleared AS (
    UPDATE slack_directory_connections AS c
    SET credentials_encrypted = NULL
    WHERE c.id IN (
        SELECT target.id FROM slack_directory_connections AS target
        WHERE target.organization_id = @organization_id
          AND target.credentials_encrypted IS NOT NULL
        ORDER BY target.id
        LIMIT @limit_value
      )
      AND c.organization_id = @organization_id
      AND c.credentials_encrypted IS NOT NULL
      AND COALESCE((
        SELECT t.generation FROM organization_encryption_transitions AS t
        WHERE t.organization_id = c.organization_id AND t.use_case = 'slack-workspace-tokens'
        FOR KEY SHARE
      ), 0) = @decided_generation
    RETURNING (c.credentials_org_encrypted IS NULL) AS platform_only
)
SELECT
    COUNT(*) FILTER (WHERE cleared.platform_only)::bigint AS platform_only,
    COUNT(*) FILTER (WHERE NOT cleared.platform_only)::bigint AS beside_org_copy
FROM cleared;

-- name: SetSlackDirectoryCredentialCopiesFixture :one
-- Test fixture: plants both copies as given, unsealed and unfenced.
-- orgencryption:unfenced test fixture that plants copies directly
UPDATE slack_directory_connections
SET credentials_encrypted = sqlc.narg('platform_copy'), credentials_org_encrypted = sqlc.narg('org_copy')
WHERE id = @id
  AND organization_id = @organization_id
RETURNING *;

-- name: ListOrganizationsWithSlackDirectoryCredentials :many
-- Every organization storing a Slack workspace token bundle under either key,
-- with how many and the latest updated_at of the rows storing them.
SELECT
    c.organization_id::text AS organization_id,
    COUNT(*)::bigint AS value_count,
    MAX(c.updated_at)::timestamptz AS last_written_at
FROM slack_directory_connections AS c
WHERE c.credentials_encrypted IS NOT NULL OR c.credentials_org_encrypted IS NOT NULL
GROUP BY c.organization_id;
