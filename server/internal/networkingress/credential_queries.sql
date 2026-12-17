-- Every write of a network ingress's provider credentials. New credentials
-- are sealed only under the organization's key (credentials_org_encrypted);
-- the platform-key column (credentials_encrypted) is only ever cleared.
-- Nothing else writes those columns; package ingresscredentials calls these
-- queries and owns the sealing rules, and its tests check that every write
-- here is fenced on the organization's transition generation for the
-- tailscale-oauth-clients use case.

-- name: SetNetworkIngressCredentials :one
-- Stores new or replaced credentials as the copies sealed under the decided
-- transition generation. New credentials are new desired state, so the
-- ingress goes back to pending for the reconciler. No rows means the ingress
-- is gone or the transition moved since the decision; the caller tells the
-- two apart by reading the transition again.
UPDATE network_ingresses AS n
SET
    credentials_encrypted = sqlc.narg('platform_copy'),
    credentials_org_encrypted = sqlc.narg('org_copy'),
    status = 'pending',
    last_error = NULL,
    updated_at = clock_timestamp()
WHERE n.id = @id
  AND n.organization_id = @organization_id
  AND n.deleted IS FALSE
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = n.organization_id AND t.use_case = 'tailscale-oauth-clients'
    FOR KEY SHARE
  ), 0) = @decided_generation
RETURNING *;

-- name: ClearDeletedNetworkIngressResources :execrows
-- AIS-611 calls this only after every persisted provider resource is confirmed
-- absent. Clearing the credentials and the resources is the replacement-create
-- release boundary.
-- orgencryption:unfenced erasing both copies is correct under any transition state
UPDATE network_ingresses
SET
    credentials_encrypted = NULL,
    credentials_org_encrypted = NULL,
    provider_resources = '{}'::jsonb,
    last_error = NULL,
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS TRUE;

-- name: SetNetworkIngressCredentialCopiesFixture :one
-- Test fixture: plants both copies as given, unsealed and unfenced.
-- orgencryption:unfenced test fixture that plants copies directly
UPDATE network_ingresses
SET credentials_encrypted = sqlc.narg('platform_copy'), credentials_org_encrypted = sqlc.narg('org_copy')
WHERE id = @id
  AND organization_id = @organization_id
RETURNING *;
