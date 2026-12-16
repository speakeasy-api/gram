-- Every write of a stored upstream OAuth token: the organization-key copy of
-- each value (the *_org_encrypted column, sealed under the organization's
-- key). Package upstreamtokens calls these queries and owns the sealing rules.
-- Statements elsewhere may only erase a value. oauth-session-tokens is always
-- in org_kms, so no transition moves under a write and none is fenced.

-- name: SetRemoteSessionTokens :one
-- Stores the access token, and the refresh token when replace_refresh_token
-- is set. A refresh token that is not replaced keeps its stored copy as it is.
-- Run it in the transaction of the statement that created or changed the
-- session, which owns updated_at; this statement changes nothing else. No
-- rows means the session is gone or belongs to another organization.
-- orgencryption:unfenced oauth-session-tokens is always in org_kms
UPDATE remote_sessions AS s
SET
    access_token_org_encrypted = sqlc.narg('access_org_copy')::text,
    refresh_token_org_encrypted = CASE
        WHEN @replace_refresh_token::boolean THEN sqlc.narg('refresh_org_copy')::text
        ELSE s.refresh_token_org_encrypted END
WHERE s.id = @id
  AND s.organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND s.deleted IS FALSE
RETURNING *;

-- name: SetEMACredentialAccessToken :one
-- Stores an EMA credential's access token. Run it in the transaction of the
-- statement that published the slot, which owns updated_at, the slot's
-- compare-and-swap version; this statement changes nothing else. No rows means
-- the slot is gone or belongs to another organization.
-- orgencryption:unfenced oauth-session-tokens is always in org_kms
UPDATE remote_session_ema_credentials AS c
SET
    access_token_org_encrypted = sqlc.narg('org_copy')::text
WHERE c.id = @id
  AND c.organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND c.deleted IS FALSE
RETURNING c.id, c.organization_id, c.updated_at, c.access_token_org_encrypted;

-- name: SetTrustedIssuerSessionTokens :one
-- Stores, keeps or erases each value of a trusted issuer session. A value
-- whose replace flag is false keeps its stored copy as it is. Run it in the
-- transaction of the statement that changed the session, which owns
-- updated_at; this statement changes nothing else. No rows means the session
-- is gone or belongs to another organization.
-- orgencryption:unfenced oauth-session-tokens is always in org_kms
UPDATE trusted_issuer_sessions AS s
SET
    identity_assertion_org_encrypted = CASE
        WHEN @replace_identity_assertion::boolean THEN sqlc.narg('identity_assertion_org_copy')::text
        ELSE s.identity_assertion_org_encrypted END,
    refresh_token_org_encrypted = CASE
        WHEN @replace_refresh_token::boolean THEN sqlc.narg('refresh_token_org_copy')::text
        ELSE s.refresh_token_org_encrypted END,
    upstream_subject_org_encrypted = CASE
        WHEN @replace_upstream_subject::boolean THEN sqlc.narg('upstream_subject_org_copy')::text
        ELSE s.upstream_subject_org_encrypted END,
    nonce_org_encrypted = CASE
        WHEN @replace_nonce::boolean THEN sqlc.narg('nonce_org_copy')::text
        ELSE s.nonce_org_encrypted END
WHERE s.id = @id
  AND s.organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND s.deleted IS FALSE
RETURNING *;

-- name: GetRemoteSessionRowFixture :one
-- Test fixture: the session row as stored, soft-deleted or not.
SELECT * FROM remote_sessions WHERE id = @id;

-- name: CreateRemoteSessionFixture :one
-- Test fixture: a live session with no tokens. Its organization_id is its
-- client's organization, as every writer of the table sets it.
INSERT INTO remote_sessions (subject_urn, user_session_issuer_id, remote_session_client_id, organization_id)
VALUES (
    @subject_urn,
    @user_session_issuer_id,
    @remote_session_client_id,
    (
        SELECT org.id
        FROM remote_session_clients AS client
        LEFT JOIN projects AS project ON project.id = client.project_id
        JOIN organization_metadata AS org ON org.id = COALESCE(project.organization_id, client.organization_id)
        WHERE client.id = @remote_session_client_id
    )
)
RETURNING *;

-- name: SoftDeleteRemoteSessionFixture :exec
-- Test fixture: soft-deletes a session, keeping its tokens as revocation does.
UPDATE remote_sessions SET deleted_at = clock_timestamp() WHERE id = @id;

-- name: GetRemoteSessionRevocationRetryAtFixture :one
-- Test fixture: when a session's upstream revocation is next retried.
SELECT revocation_retry_at FROM remote_sessions WHERE id = @id;

-- name: DueRemoteSessionRevocationRetryFixture :exec
-- Test fixture: makes a scheduled upstream revocation retry due now.
UPDATE remote_sessions SET revocation_retry_at = clock_timestamp() - interval '1 second'
WHERE id = @id AND revocation_retry_at IS NOT NULL;

-- name: ClearRemoteSessionRevocationRetryFixture :exec
-- Test fixture: a removed session with no revocation retry pending.
UPDATE remote_sessions SET revocation_retry_at = NULL WHERE id = @id;

-- name: MoveRemoteSessionIssuerRevocationEndpointFixture :exec
-- Test fixture: an issuer edited to name another revocation endpoint.
UPDATE remote_session_issuers SET revocation_endpoint = @revocation_endpoint::text, updated_at = clock_timestamp() WHERE id = @id;

-- name: BackdateRemoteSessionRemovalFixture :exec
-- Test fixture: a session removed the given number of days ago.
UPDATE remote_sessions SET deleted_at = clock_timestamp() - make_interval(days => @days::int) WHERE id = @id;

-- name: ExpireRemoteSessionRefreshTokenFixture :exec
-- Test fixture: a refresh token whose upstream lifetime has ended.
UPDATE remote_sessions SET refresh_expires_at = clock_timestamp() - interval '1 minute' WHERE id = @id;

-- name: ExpireRemoteSessionAccessTokenFixture :exec
-- Test fixture: an access token whose upstream lifetime has ended.
UPDATE remote_sessions SET access_expires_at = clock_timestamp() - interval '1 minute' WHERE id = @id;

-- name: TouchRemoteSessionClientFixture :exec
-- Test fixture: a client edited now.
UPDATE remote_session_clients SET updated_at = clock_timestamp() WHERE id = @id;

-- name: CreateTrustedIssuerSessionFixture :one
-- Test fixture: a live trusted issuer session with no secrets.
INSERT INTO trusted_issuer_sessions (organization_id, remote_session_client_id, subject_urn)
VALUES (@organization_id::text, @remote_session_client_id::uuid, @subject_urn::text)
RETURNING *;

-- name: ListOrganizationKeyTokenColumnsFixture :many
-- Test fixture: every organization-key token column of the oauth-session-tokens
-- tables, as table.column.
SELECT (table_name || '.' || column_name)::text AS org_column
FROM information_schema.columns
WHERE table_schema = current_schema()
  AND table_name IN ('remote_sessions', 'trusted_issuer_sessions', 'remote_session_ema_credentials')
  AND column_name LIKE '%\_org\_encrypted'
ORDER BY 1;
