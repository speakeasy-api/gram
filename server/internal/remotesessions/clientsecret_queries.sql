-- Every write of a remote session client's secret and its
-- client_secret_generation revision. A client with an organization stores
-- only client_secret_org_encrypted, under the organization's key. A global
-- client (no organization or project) stores only client_secret_encrypted,
-- under the platform key, because one global client serves every
-- organization. Nothing else writes those columns; package clientsecrets
-- calls these queries and owns the sealing rules, and its tests check that
-- every write here is fenced on the organization's transition generation.
--
-- The fence compares the transition's organization with the row's own
-- organization_id. A global client has none, so the subquery finds no row and
-- reads generation 0, the only generation a global client is sealed under.

-- name: SetRemoteSessionClientSecret :one
-- Stores a new or replaced secret and counts a new revision. A replaced secret
-- takes the expiry supplied with it, or none, and clears the upstream
-- rejection marker: the rejection may have been the old secret. No rows means
-- the row is gone.
-- orgencryption:unfenced oauth-client-secrets is always in org_kms, so no transition moves under a write
UPDATE remote_session_clients AS c
SET
    client_secret_encrypted = sqlc.narg('platform_copy'),
    client_secret_org_encrypted = sqlc.narg('org_copy'),
    client_secret_generation = c.client_secret_generation + 1,
    client_secret_expires_at = sqlc.narg('client_secret_expires_at'),
    upstream_rejected_at = NULL,
    updated_at = clock_timestamp()
WHERE c.id = @id
  AND c.organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND c.project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND c.deleted IS FALSE
RETURNING *;

-- name: ClearRemoteSessionClientSecret :one
-- Removes the secret: both copies, so a removed secret cannot come back from
-- the other one, and counts a new revision so anything derived from the old
-- secret stops matching. Like a replaced secret, it clears the upstream
-- rejection marker, which belonged to the removed secret. The registration's
-- expiry is left to the statement that changed the registration.
-- orgencryption:unfenced erasing both copies is correct under any transition state
UPDATE remote_session_clients AS c
SET
    client_secret_encrypted = NULL,
    client_secret_org_encrypted = NULL,
    client_secret_generation = c.client_secret_generation + 1,
    upstream_rejected_at = NULL,
    updated_at = clock_timestamp()
WHERE c.id = @id
  AND c.organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND c.project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND c.deleted IS FALSE
RETURNING *;

-- name: GetRemoteSessionClientRowFixture :one
-- Test fixture: the client row as stored, soft-deleted or not.
SELECT * FROM remote_session_clients WHERE id = @id;
