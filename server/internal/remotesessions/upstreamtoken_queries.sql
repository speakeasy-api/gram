-- Every write of a stored upstream OAuth token: both copies of each value
-- (the *_encrypted column under the platform key, the *_org_encrypted column
-- under the organization's key). Package upstreamtokens calls these queries
-- and owns the sealing rules, and its tests check that every write here is
-- fenced on the organization's transition generation. Statements elsewhere
-- may only erase a value, by setting both of its copies to NULL.
--
-- The fence compares the transition's organization with the row's own
-- organization_id. A row without one (a session under a global client) finds
-- no transition row and reads generation 0, the only generation such a row is
-- sealed under.
--
-- A platform-key copy of '' stores no value: rows written before
-- remote_sessions.access_token_encrypted became nullable can hold it. The
-- waiting, sealed and count queries compare platform-key copies with <> '',
-- which also excludes NULL, so such a copy is never waiting, unreadable,
-- unattributed or counted. Clearing platform-key copies still removes it.

-- name: SetRemoteSessionTokens :one
-- Stores the access token, and the refresh token when replace_refresh_token
-- is set, as the copies sealed under the decided transition generation. A
-- refresh token that is not replaced keeps both stored copies as they are.
-- Run it in the transaction of the statement that created or changed the
-- session, which owns updated_at; this statement changes nothing else. No
-- rows means the session is gone, belongs to another organization, or the
-- transition moved since the decision; the caller tells them apart by reading
-- the transition again.
UPDATE remote_sessions AS s
SET
    access_token_encrypted = sqlc.narg('access_platform_copy')::text,
    access_token_org_encrypted = sqlc.narg('access_org_copy')::text,
    refresh_token_encrypted = CASE
        WHEN @replace_refresh_token::boolean THEN sqlc.narg('refresh_platform_copy')::text
        ELSE s.refresh_token_encrypted END,
    refresh_token_org_encrypted = CASE
        WHEN @replace_refresh_token::boolean THEN sqlc.narg('refresh_org_copy')::text
        ELSE s.refresh_token_org_encrypted END
WHERE s.id = @id
  AND s.organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND s.deleted IS FALSE
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation
RETURNING *;

-- name: ListRemoteSessionAccessTokensWaiting :many
-- Access tokens of the organization with a platform-key copy and no
-- organization-key copy, soft-deleted sessions included, paged by id.
SELECT s.id, s.access_token_encrypted::text AS platform_copy
FROM remote_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.access_token_encrypted <> ''
  AND s.access_token_org_encrypted IS NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: SealRemoteSessionAccessTokenWaiting :execrows
-- Adds the organization-key copy of an access token the backfill sealed. It
-- lands only while the row still holds the platform-key copy that was read
-- and no organization-key copy. Nothing else about the session changes, so
-- updated_at, the refresh compare-and-swap version, stays put.
UPDATE remote_sessions AS s
SET access_token_org_encrypted = @org_copy
WHERE s.id = @id
  AND s.organization_id = @organization_id::text
  AND s.access_token_encrypted = @platform_copy
  AND s.access_token_org_encrypted IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation;

-- name: ListRemoteSessionAccessTokensSealed :many
-- Access tokens of the organization that hold both copies, soft-deleted
-- sessions included, paged by id, for verification.
SELECT s.id, s.access_token_encrypted::text AS platform_copy, s.access_token_org_encrypted::text AS org_copy
FROM remote_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.access_token_encrypted <> ''
  AND s.access_token_org_encrypted IS NOT NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: CountRemoteSessionAccessTokenCopies :one
-- The organization's access token counts for the backfill and finalize. A
-- waiting token recorded as unreadable counts as unreadable only while the
-- recorded hash still matches the stored platform-key copy. Unattributed
-- counts sessions without organization_id whose client belongs to the
-- organization, directly or through its project: the organization-scoped
-- queries never reach them.
-- value_count and last_written_at cover every row of the organization storing
-- a value under either key, soft-deleted rows included, as
-- ListOrganizationsWith* reports them.
SELECT
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.access_token_encrypted <> ''
          AND s.access_token_org_encrypted IS NULL
          AND u.id IS NULL
    )::bigint AS waiting,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.access_token_encrypted <> ''
          AND s.access_token_org_encrypted IS NULL
          AND u.id IS NOT NULL
    )::bigint AS unreadable,
    COUNT(*) FILTER (
        WHERE s.organization_id IS NULL
          AND (s.access_token_encrypted <> '' OR s.access_token_org_encrypted IS NOT NULL)
    )::bigint AS unattributed,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.access_token_encrypted <> ''
    )::bigint AS platform_copies,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.access_token_encrypted <> '' OR s.access_token_org_encrypted IS NOT NULL)
    )::bigint AS value_count,
    MAX(s.updated_at) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.access_token_encrypted <> '' OR s.access_token_org_encrypted IS NOT NULL)
    )::timestamptz AS last_written_at
FROM remote_sessions AS s
LEFT JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
LEFT JOIN projects AS p ON p.id = c.project_id
LEFT JOIN organization_encryption_unreadable_values AS u
  ON u.organization_id = s.organization_id
  AND u.use_case = 'oauth-session-tokens'
  AND u.source_column = 'remote_sessions.access_token_encrypted'
  AND u.row_id = s.id::text
  AND u.platform_ciphertext_sha256 = sha256(convert_to(s.access_token_encrypted, 'UTF8'))
WHERE s.organization_id = @organization_id::text
   OR (s.organization_id IS NULL AND COALESCE(p.organization_id, c.organization_id) = @organization_id::text);

-- name: ClearRemoteSessionAccessTokenPlatformCopies :one
-- Destroys up to limit platform-key copies of the organization's access
-- tokens after finalize. The organization-key copy stays.
-- Returns how many cleared copies stood alone and how many stood beside an
-- organization-key copy. The outer statement rechecks that the platform-key
-- copy is still set, so a row a concurrent clear already emptied is neither
-- updated nor counted. A copy of '' stores no value: it is cleared too, but
-- counted apart as empty. The picked rows are locked before they are
-- classified, so a row a concurrent writer changes is classified as the
-- version this statement clears.
WITH cleared AS (
    UPDATE remote_sessions AS s
    SET access_token_encrypted = NULL
    FROM (
        SELECT target.id, target.access_token_encrypted = '' AS was_empty
        FROM remote_sessions AS target
        WHERE target.organization_id = @organization_id::text
          AND target.access_token_encrypted IS NOT NULL
        ORDER BY target.id
        LIMIT @limit_value
        FOR UPDATE
      ) AS picked
    WHERE s.id = picked.id
      AND s.organization_id = @organization_id::text
      AND s.access_token_encrypted IS NOT NULL
      AND COALESCE((
        SELECT t.generation FROM organization_encryption_transitions AS t
        WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
        FOR KEY SHARE
      ), 0) = @decided_generation
    RETURNING (s.access_token_org_encrypted IS NULL) AS platform_only, picked.was_empty
)
SELECT
    COUNT(*) FILTER (WHERE cleared.platform_only AND NOT cleared.was_empty)::bigint AS platform_only,
    COUNT(*) FILTER (WHERE NOT cleared.platform_only AND NOT cleared.was_empty)::bigint AS beside_org_copy,
    COUNT(*) FILTER (WHERE cleared.was_empty)::bigint AS empty
FROM cleared;

-- name: ListRemoteSessionRefreshTokensWaiting :many
-- Refresh tokens of the organization with a platform-key copy and no
-- organization-key copy, soft-deleted sessions included, paged by id.
SELECT s.id, s.refresh_token_encrypted::text AS platform_copy
FROM remote_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.refresh_token_encrypted <> ''
  AND s.refresh_token_org_encrypted IS NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: SealRemoteSessionRefreshTokenWaiting :execrows
-- Adds the organization-key copy of a refresh token the backfill sealed,
-- under the same rules as SealRemoteSessionAccessTokenWaiting.
UPDATE remote_sessions AS s
SET refresh_token_org_encrypted = @org_copy
WHERE s.id = @id
  AND s.organization_id = @organization_id::text
  AND s.refresh_token_encrypted = @platform_copy
  AND s.refresh_token_org_encrypted IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation;

-- name: ListRemoteSessionRefreshTokensSealed :many
-- Refresh tokens of the organization that hold both copies, soft-deleted
-- sessions included, paged by id, for verification.
SELECT s.id, s.refresh_token_encrypted::text AS platform_copy, s.refresh_token_org_encrypted::text AS org_copy
FROM remote_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.refresh_token_encrypted <> ''
  AND s.refresh_token_org_encrypted IS NOT NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: CountRemoteSessionRefreshTokenCopies :one
-- The organization's refresh token counts, under the same rules as
-- CountRemoteSessionAccessTokenCopies.
-- value_count and last_written_at cover every row of the organization storing
-- a value under either key, soft-deleted rows included, as
-- ListOrganizationsWith* reports them.
SELECT
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.refresh_token_encrypted <> ''
          AND s.refresh_token_org_encrypted IS NULL
          AND u.id IS NULL
    )::bigint AS waiting,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.refresh_token_encrypted <> ''
          AND s.refresh_token_org_encrypted IS NULL
          AND u.id IS NOT NULL
    )::bigint AS unreadable,
    COUNT(*) FILTER (
        WHERE s.organization_id IS NULL
          AND (s.refresh_token_encrypted <> '' OR s.refresh_token_org_encrypted IS NOT NULL)
    )::bigint AS unattributed,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.refresh_token_encrypted <> ''
    )::bigint AS platform_copies,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.refresh_token_encrypted <> '' OR s.refresh_token_org_encrypted IS NOT NULL)
    )::bigint AS value_count,
    MAX(s.updated_at) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.refresh_token_encrypted <> '' OR s.refresh_token_org_encrypted IS NOT NULL)
    )::timestamptz AS last_written_at
FROM remote_sessions AS s
LEFT JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
LEFT JOIN projects AS p ON p.id = c.project_id
LEFT JOIN organization_encryption_unreadable_values AS u
  ON u.organization_id = s.organization_id
  AND u.use_case = 'oauth-session-tokens'
  AND u.source_column = 'remote_sessions.refresh_token_encrypted'
  AND u.row_id = s.id::text
  AND u.platform_ciphertext_sha256 = sha256(convert_to(s.refresh_token_encrypted, 'UTF8'))
WHERE s.organization_id = @organization_id::text
   OR (s.organization_id IS NULL AND COALESCE(p.organization_id, c.organization_id) = @organization_id::text);

-- name: ClearRemoteSessionRefreshTokenPlatformCopies :one
-- Destroys up to limit platform-key copies of the organization's refresh
-- tokens after finalize. The organization-key copy stays.
-- Returns how many cleared copies stood alone and how many stood beside an
-- organization-key copy. The outer statement rechecks that the platform-key
-- copy is still set, so a row a concurrent clear already emptied is neither
-- updated nor counted. A copy of '' stores no value: it is cleared too, but
-- counted apart as empty. The picked rows are locked before they are
-- classified, so a row a concurrent writer changes is classified as the
-- version this statement clears.
WITH cleared AS (
    UPDATE remote_sessions AS s
    SET refresh_token_encrypted = NULL
    FROM (
        SELECT target.id, target.refresh_token_encrypted = '' AS was_empty
        FROM remote_sessions AS target
        WHERE target.organization_id = @organization_id::text
          AND target.refresh_token_encrypted IS NOT NULL
        ORDER BY target.id
        LIMIT @limit_value
        FOR UPDATE
      ) AS picked
    WHERE s.id = picked.id
      AND s.organization_id = @organization_id::text
      AND s.refresh_token_encrypted IS NOT NULL
      AND COALESCE((
        SELECT t.generation FROM organization_encryption_transitions AS t
        WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
        FOR KEY SHARE
      ), 0) = @decided_generation
    RETURNING (s.refresh_token_org_encrypted IS NULL) AS platform_only, picked.was_empty
)
SELECT
    COUNT(*) FILTER (WHERE cleared.platform_only AND NOT cleared.was_empty)::bigint AS platform_only,
    COUNT(*) FILTER (WHERE NOT cleared.platform_only AND NOT cleared.was_empty)::bigint AS beside_org_copy,
    COUNT(*) FILTER (WHERE cleared.was_empty)::bigint AS empty
FROM cleared;

-- name: SetEMACredentialAccessToken :one
-- Stores an EMA credential's access token as the copies sealed under the
-- decided transition generation. Run it in the transaction of the statement
-- that published the slot, which owns updated_at, the slot's
-- compare-and-swap version; this statement changes nothing else. No rows means
-- the slot is gone, belongs to another organization, or the transition moved
-- since the decision.
UPDATE remote_session_ema_credentials AS c
SET
    access_token_encrypted = sqlc.narg('platform_copy')::text,
    access_token_org_encrypted = sqlc.narg('org_copy')::text
WHERE c.id = @id
  AND c.organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND c.deleted IS FALSE
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = c.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation
RETURNING c.id, c.organization_id, c.updated_at, c.access_token_encrypted, c.access_token_org_encrypted;

-- name: ListEMACredentialAccessTokensWaiting :many
-- EMA access tokens of the organization with a platform-key copy and no
-- organization-key copy, retired slots included, paged by id.
SELECT c.id, c.access_token_encrypted::text AS platform_copy
FROM remote_session_ema_credentials AS c
WHERE c.organization_id = @organization_id::text
  AND c.access_token_encrypted <> ''
  AND c.access_token_org_encrypted IS NULL
  AND (sqlc.narg('after')::uuid IS NULL OR c.id > sqlc.narg('after')::uuid)
ORDER BY c.id
LIMIT @limit_value;

-- name: SealEMACredentialAccessTokenWaiting :execrows
-- Adds the organization-key copy of an EMA access token the backfill sealed.
-- It lands only while the row still holds the platform-key copy that was read
-- and no organization-key copy, and changes nothing else about the slot.
UPDATE remote_session_ema_credentials AS c
SET access_token_org_encrypted = @org_copy
WHERE c.id = @id
  AND c.organization_id = @organization_id::text
  AND c.access_token_encrypted = @platform_copy
  AND c.access_token_org_encrypted IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = c.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation;

-- name: ListEMACredentialAccessTokensSealed :many
-- EMA access tokens of the organization that hold both copies, paged by id,
-- for verification.
SELECT c.id, c.access_token_encrypted::text AS platform_copy, c.access_token_org_encrypted::text AS org_copy
FROM remote_session_ema_credentials AS c
WHERE c.organization_id = @organization_id::text
  AND c.access_token_encrypted <> ''
  AND c.access_token_org_encrypted IS NOT NULL
  AND (sqlc.narg('after')::uuid IS NULL OR c.id > sqlc.narg('after')::uuid)
ORDER BY c.id
LIMIT @limit_value;

-- name: CountEMACredentialAccessTokenCopies :one
-- The organization's EMA access token counts. A slot's organization_id and
-- project_id are NULL together (remote_session_ema_credentials_project_ref_check),
-- so a slot without an organization belongs to none and is never
-- unattributed: it stays on the platform key.
-- value_count and last_written_at cover every row of the organization storing
-- a value under either key, soft-deleted rows included, as
-- ListOrganizationsWith* reports them.
SELECT
    COUNT(*) FILTER (
        WHERE c.access_token_encrypted <> ''
          AND c.access_token_org_encrypted IS NULL
          AND u.id IS NULL
    )::bigint AS waiting,
    COUNT(*) FILTER (
        WHERE c.access_token_encrypted <> ''
          AND c.access_token_org_encrypted IS NULL
          AND u.id IS NOT NULL
    )::bigint AS unreadable,
    0::bigint AS unattributed,
    COUNT(*) FILTER (WHERE c.access_token_encrypted <> '')::bigint AS platform_copies,
    COUNT(*) FILTER (
        WHERE c.organization_id = @organization_id::text
          AND (c.access_token_encrypted <> '' OR c.access_token_org_encrypted IS NOT NULL)
    )::bigint AS value_count,
    MAX(c.updated_at) FILTER (
        WHERE c.organization_id = @organization_id::text
          AND (c.access_token_encrypted <> '' OR c.access_token_org_encrypted IS NOT NULL)
    )::timestamptz AS last_written_at
FROM remote_session_ema_credentials AS c
LEFT JOIN organization_encryption_unreadable_values AS u
  ON u.organization_id = c.organization_id
  AND u.use_case = 'oauth-session-tokens'
  AND u.source_column = 'remote_session_ema_credentials.access_token_encrypted'
  AND u.row_id = c.id::text
  AND u.platform_ciphertext_sha256 = sha256(convert_to(c.access_token_encrypted, 'UTF8'))
WHERE c.organization_id = @organization_id::text;

-- name: ClearEMACredentialAccessTokenPlatformCopies :one
-- Destroys up to limit platform-key copies of the organization's EMA access
-- tokens after finalize. The organization-key copy stays.
-- Returns how many cleared copies stood alone and how many stood beside an
-- organization-key copy. The outer statement rechecks that the platform-key
-- copy is still set, so a row a concurrent clear already emptied is neither
-- updated nor counted. A copy of '' stores no value: it is cleared too, but
-- counted apart as empty. The picked rows are locked before they are
-- classified, so a row a concurrent writer changes is classified as the
-- version this statement clears.
WITH cleared AS (
    UPDATE remote_session_ema_credentials AS c
    SET access_token_encrypted = NULL
    FROM (
        SELECT target.id, target.access_token_encrypted = '' AS was_empty
        FROM remote_session_ema_credentials AS target
        WHERE target.organization_id = @organization_id::text
          AND target.access_token_encrypted IS NOT NULL
        ORDER BY target.id
        LIMIT @limit_value
        FOR UPDATE
      ) AS picked
    WHERE c.id = picked.id
      AND c.organization_id = @organization_id::text
      AND c.access_token_encrypted IS NOT NULL
      AND COALESCE((
        SELECT t.generation FROM organization_encryption_transitions AS t
        WHERE t.organization_id = c.organization_id AND t.use_case = 'oauth-session-tokens'
        FOR KEY SHARE
      ), 0) = @decided_generation
    RETURNING (c.access_token_org_encrypted IS NULL) AS platform_only, picked.was_empty
)
SELECT
    COUNT(*) FILTER (WHERE cleared.platform_only AND NOT cleared.was_empty)::bigint AS platform_only,
    COUNT(*) FILTER (WHERE NOT cleared.platform_only AND NOT cleared.was_empty)::bigint AS beside_org_copy,
    COUNT(*) FILTER (WHERE cleared.was_empty)::bigint AS empty
FROM cleared;

-- name: SetTrustedIssuerSessionTokens :one
-- Stores, keeps or erases each value of a trusted issuer session as the
-- copies sealed under the decided transition generation. A value whose
-- replace flag is false keeps both stored copies as they are. Run it in the
-- transaction of the statement that changed the session, which owns
-- updated_at; this statement changes nothing else. No rows means the session
-- is gone, belongs to another organization, or the transition moved since the
-- decision.
UPDATE trusted_issuer_sessions AS s
SET
    identity_assertion_encrypted = CASE
        WHEN @replace_identity_assertion::boolean THEN sqlc.narg('identity_assertion_platform_copy')::text
        ELSE s.identity_assertion_encrypted END,
    identity_assertion_org_encrypted = CASE
        WHEN @replace_identity_assertion::boolean THEN sqlc.narg('identity_assertion_org_copy')::text
        ELSE s.identity_assertion_org_encrypted END,
    refresh_token_encrypted = CASE
        WHEN @replace_refresh_token::boolean THEN sqlc.narg('refresh_token_platform_copy')::text
        ELSE s.refresh_token_encrypted END,
    refresh_token_org_encrypted = CASE
        WHEN @replace_refresh_token::boolean THEN sqlc.narg('refresh_token_org_copy')::text
        ELSE s.refresh_token_org_encrypted END,
    upstream_subject_encrypted = CASE
        WHEN @replace_upstream_subject::boolean THEN sqlc.narg('upstream_subject_platform_copy')::text
        ELSE s.upstream_subject_encrypted END,
    upstream_subject_org_encrypted = CASE
        WHEN @replace_upstream_subject::boolean THEN sqlc.narg('upstream_subject_org_copy')::text
        ELSE s.upstream_subject_org_encrypted END,
    nonce_encrypted = CASE
        WHEN @replace_nonce::boolean THEN sqlc.narg('nonce_platform_copy')::text
        ELSE s.nonce_encrypted END,
    nonce_org_encrypted = CASE
        WHEN @replace_nonce::boolean THEN sqlc.narg('nonce_org_copy')::text
        ELSE s.nonce_org_encrypted END
WHERE s.id = @id
  AND s.organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND s.deleted IS FALSE
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation
RETURNING *;

-- name: ListTrustedIssuerSessionIdentityAssertionsWaiting :many
-- Trusted issuer session identity assertions of the organization with a platform-key copy
-- and no organization-key copy, soft-deleted sessions included, paged by id.
SELECT s.id, s.identity_assertion_encrypted::text AS platform_copy
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.identity_assertion_encrypted <> ''
  AND s.identity_assertion_org_encrypted IS NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: SealTrustedIssuerSessionIdentityAssertionWaiting :execrows
-- Adds the organization-key copy of a value the backfill sealed. It lands only
-- while the row still holds the platform-key copy that was read and no
-- organization-key copy, and changes nothing else about the session.
UPDATE trusted_issuer_sessions AS s
SET identity_assertion_org_encrypted = @org_copy
WHERE s.id = @id
  AND s.organization_id = @organization_id::text
  AND s.identity_assertion_encrypted = @platform_copy
  AND s.identity_assertion_org_encrypted IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation;

-- name: ListTrustedIssuerSessionIdentityAssertionsSealed :many
-- Trusted issuer session identity assertions of the organization that hold both copies,
-- paged by id, for verification.
SELECT s.id, s.identity_assertion_encrypted::text AS platform_copy, s.identity_assertion_org_encrypted::text AS org_copy
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.identity_assertion_encrypted <> ''
  AND s.identity_assertion_org_encrypted IS NOT NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: CountTrustedIssuerSessionIdentityAssertionCopies :one
-- The organization's counts for the value. Unattributed counts sessions
-- without organization_id whose trusted client belongs to the organization:
-- the organization-scoped queries never reach them.
-- value_count and last_written_at cover every row of the organization storing
-- a value under either key, soft-deleted rows included, as
-- ListOrganizationsWith* reports them.
SELECT
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.identity_assertion_encrypted <> ''
          AND s.identity_assertion_org_encrypted IS NULL
          AND u.id IS NULL
    )::bigint AS waiting,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.identity_assertion_encrypted <> ''
          AND s.identity_assertion_org_encrypted IS NULL
          AND u.id IS NOT NULL
    )::bigint AS unreadable,
    COUNT(*) FILTER (
        WHERE s.organization_id IS NULL
          AND (s.identity_assertion_encrypted <> '' OR s.identity_assertion_org_encrypted IS NOT NULL)
    )::bigint AS unattributed,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.identity_assertion_encrypted <> ''
    )::bigint AS platform_copies,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.identity_assertion_encrypted <> '' OR s.identity_assertion_org_encrypted IS NOT NULL)
    )::bigint AS value_count,
    MAX(s.updated_at) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.identity_assertion_encrypted <> '' OR s.identity_assertion_org_encrypted IS NOT NULL)
    )::timestamptz AS last_written_at
FROM trusted_issuer_sessions AS s
LEFT JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
LEFT JOIN organization_encryption_unreadable_values AS u
  ON u.organization_id = s.organization_id
  AND u.use_case = 'oauth-session-tokens'
  AND u.source_column = 'trusted_issuer_sessions.identity_assertion_encrypted'
  AND u.row_id = s.id::text
  AND u.platform_ciphertext_sha256 = sha256(convert_to(s.identity_assertion_encrypted, 'UTF8'))
WHERE s.organization_id = @organization_id::text
   OR (s.organization_id IS NULL AND c.organization_id = @organization_id::text);

-- name: ClearTrustedIssuerSessionIdentityAssertionPlatformCopies :one
-- Destroys up to limit platform-key copies of the value after finalize. The
-- organization-key copy stays.
-- Returns how many cleared copies stood alone and how many stood beside an
-- organization-key copy. The outer statement rechecks that the platform-key
-- copy is still set, so a row a concurrent clear already emptied is neither
-- updated nor counted. A copy of '' stores no value: it is cleared too, but
-- counted apart as empty. The picked rows are locked before they are
-- classified, so a row a concurrent writer changes is classified as the
-- version this statement clears.
WITH cleared AS (
    UPDATE trusted_issuer_sessions AS s
    SET identity_assertion_encrypted = NULL
    FROM (
        SELECT target.id, target.identity_assertion_encrypted = '' AS was_empty
        FROM trusted_issuer_sessions AS target
        WHERE target.organization_id = @organization_id::text
          AND target.identity_assertion_encrypted IS NOT NULL
        ORDER BY target.id
        LIMIT @limit_value
        FOR UPDATE
      ) AS picked
    WHERE s.id = picked.id
      AND s.organization_id = @organization_id::text
      AND s.identity_assertion_encrypted IS NOT NULL
      AND COALESCE((
        SELECT t.generation FROM organization_encryption_transitions AS t
        WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
        FOR KEY SHARE
      ), 0) = @decided_generation
    RETURNING (s.identity_assertion_org_encrypted IS NULL) AS platform_only, picked.was_empty
)
SELECT
    COUNT(*) FILTER (WHERE cleared.platform_only AND NOT cleared.was_empty)::bigint AS platform_only,
    COUNT(*) FILTER (WHERE NOT cleared.platform_only AND NOT cleared.was_empty)::bigint AS beside_org_copy,
    COUNT(*) FILTER (WHERE cleared.was_empty)::bigint AS empty
FROM cleared;

-- name: ListTrustedIssuerSessionRefreshTokensWaiting :many
-- Trusted issuer session refresh tokens of the organization with a platform-key copy
-- and no organization-key copy, soft-deleted sessions included, paged by id.
SELECT s.id, s.refresh_token_encrypted::text AS platform_copy
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.refresh_token_encrypted <> ''
  AND s.refresh_token_org_encrypted IS NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: SealTrustedIssuerSessionRefreshTokenWaiting :execrows
-- Adds the organization-key copy of a value the backfill sealed. It lands only
-- while the row still holds the platform-key copy that was read and no
-- organization-key copy, and changes nothing else about the session.
UPDATE trusted_issuer_sessions AS s
SET refresh_token_org_encrypted = @org_copy
WHERE s.id = @id
  AND s.organization_id = @organization_id::text
  AND s.refresh_token_encrypted = @platform_copy
  AND s.refresh_token_org_encrypted IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation;

-- name: ListTrustedIssuerSessionRefreshTokensSealed :many
-- Trusted issuer session refresh tokens of the organization that hold both copies,
-- paged by id, for verification.
SELECT s.id, s.refresh_token_encrypted::text AS platform_copy, s.refresh_token_org_encrypted::text AS org_copy
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.refresh_token_encrypted <> ''
  AND s.refresh_token_org_encrypted IS NOT NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: CountTrustedIssuerSessionRefreshTokenCopies :one
-- The organization's counts for the value. Unattributed counts sessions
-- without organization_id whose trusted client belongs to the organization:
-- the organization-scoped queries never reach them.
-- value_count and last_written_at cover every row of the organization storing
-- a value under either key, soft-deleted rows included, as
-- ListOrganizationsWith* reports them.
SELECT
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.refresh_token_encrypted <> ''
          AND s.refresh_token_org_encrypted IS NULL
          AND u.id IS NULL
    )::bigint AS waiting,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.refresh_token_encrypted <> ''
          AND s.refresh_token_org_encrypted IS NULL
          AND u.id IS NOT NULL
    )::bigint AS unreadable,
    COUNT(*) FILTER (
        WHERE s.organization_id IS NULL
          AND (s.refresh_token_encrypted <> '' OR s.refresh_token_org_encrypted IS NOT NULL)
    )::bigint AS unattributed,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.refresh_token_encrypted <> ''
    )::bigint AS platform_copies,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.refresh_token_encrypted <> '' OR s.refresh_token_org_encrypted IS NOT NULL)
    )::bigint AS value_count,
    MAX(s.updated_at) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.refresh_token_encrypted <> '' OR s.refresh_token_org_encrypted IS NOT NULL)
    )::timestamptz AS last_written_at
FROM trusted_issuer_sessions AS s
LEFT JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
LEFT JOIN organization_encryption_unreadable_values AS u
  ON u.organization_id = s.organization_id
  AND u.use_case = 'oauth-session-tokens'
  AND u.source_column = 'trusted_issuer_sessions.refresh_token_encrypted'
  AND u.row_id = s.id::text
  AND u.platform_ciphertext_sha256 = sha256(convert_to(s.refresh_token_encrypted, 'UTF8'))
WHERE s.organization_id = @organization_id::text
   OR (s.organization_id IS NULL AND c.organization_id = @organization_id::text);

-- name: ClearTrustedIssuerSessionRefreshTokenPlatformCopies :one
-- Destroys up to limit platform-key copies of the value after finalize. The
-- organization-key copy stays.
-- Returns how many cleared copies stood alone and how many stood beside an
-- organization-key copy. The outer statement rechecks that the platform-key
-- copy is still set, so a row a concurrent clear already emptied is neither
-- updated nor counted. A copy of '' stores no value: it is cleared too, but
-- counted apart as empty. The picked rows are locked before they are
-- classified, so a row a concurrent writer changes is classified as the
-- version this statement clears.
WITH cleared AS (
    UPDATE trusted_issuer_sessions AS s
    SET refresh_token_encrypted = NULL
    FROM (
        SELECT target.id, target.refresh_token_encrypted = '' AS was_empty
        FROM trusted_issuer_sessions AS target
        WHERE target.organization_id = @organization_id::text
          AND target.refresh_token_encrypted IS NOT NULL
        ORDER BY target.id
        LIMIT @limit_value
        FOR UPDATE
      ) AS picked
    WHERE s.id = picked.id
      AND s.organization_id = @organization_id::text
      AND s.refresh_token_encrypted IS NOT NULL
      AND COALESCE((
        SELECT t.generation FROM organization_encryption_transitions AS t
        WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
        FOR KEY SHARE
      ), 0) = @decided_generation
    RETURNING (s.refresh_token_org_encrypted IS NULL) AS platform_only, picked.was_empty
)
SELECT
    COUNT(*) FILTER (WHERE cleared.platform_only AND NOT cleared.was_empty)::bigint AS platform_only,
    COUNT(*) FILTER (WHERE NOT cleared.platform_only AND NOT cleared.was_empty)::bigint AS beside_org_copy,
    COUNT(*) FILTER (WHERE cleared.was_empty)::bigint AS empty
FROM cleared;

-- name: ListTrustedIssuerSessionUpstreamSubjectsWaiting :many
-- Trusted issuer session upstream subjects of the organization with a platform-key copy
-- and no organization-key copy, soft-deleted sessions included, paged by id.
SELECT s.id, s.upstream_subject_encrypted::text AS platform_copy
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.upstream_subject_encrypted <> ''
  AND s.upstream_subject_org_encrypted IS NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: SealTrustedIssuerSessionUpstreamSubjectWaiting :execrows
-- Adds the organization-key copy of a value the backfill sealed. It lands only
-- while the row still holds the platform-key copy that was read and no
-- organization-key copy, and changes nothing else about the session.
UPDATE trusted_issuer_sessions AS s
SET upstream_subject_org_encrypted = @org_copy
WHERE s.id = @id
  AND s.organization_id = @organization_id::text
  AND s.upstream_subject_encrypted = @platform_copy
  AND s.upstream_subject_org_encrypted IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation;

-- name: ListTrustedIssuerSessionUpstreamSubjectsSealed :many
-- Trusted issuer session upstream subjects of the organization that hold both copies,
-- paged by id, for verification.
SELECT s.id, s.upstream_subject_encrypted::text AS platform_copy, s.upstream_subject_org_encrypted::text AS org_copy
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.upstream_subject_encrypted <> ''
  AND s.upstream_subject_org_encrypted IS NOT NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: CountTrustedIssuerSessionUpstreamSubjectCopies :one
-- The organization's counts for the value. Unattributed counts sessions
-- without organization_id whose trusted client belongs to the organization:
-- the organization-scoped queries never reach them.
-- value_count and last_written_at cover every row of the organization storing
-- a value under either key, soft-deleted rows included, as
-- ListOrganizationsWith* reports them.
SELECT
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.upstream_subject_encrypted <> ''
          AND s.upstream_subject_org_encrypted IS NULL
          AND u.id IS NULL
    )::bigint AS waiting,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.upstream_subject_encrypted <> ''
          AND s.upstream_subject_org_encrypted IS NULL
          AND u.id IS NOT NULL
    )::bigint AS unreadable,
    COUNT(*) FILTER (
        WHERE s.organization_id IS NULL
          AND (s.upstream_subject_encrypted <> '' OR s.upstream_subject_org_encrypted IS NOT NULL)
    )::bigint AS unattributed,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.upstream_subject_encrypted <> ''
    )::bigint AS platform_copies,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.upstream_subject_encrypted <> '' OR s.upstream_subject_org_encrypted IS NOT NULL)
    )::bigint AS value_count,
    MAX(s.updated_at) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.upstream_subject_encrypted <> '' OR s.upstream_subject_org_encrypted IS NOT NULL)
    )::timestamptz AS last_written_at
FROM trusted_issuer_sessions AS s
LEFT JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
LEFT JOIN organization_encryption_unreadable_values AS u
  ON u.organization_id = s.organization_id
  AND u.use_case = 'oauth-session-tokens'
  AND u.source_column = 'trusted_issuer_sessions.upstream_subject_encrypted'
  AND u.row_id = s.id::text
  AND u.platform_ciphertext_sha256 = sha256(convert_to(s.upstream_subject_encrypted, 'UTF8'))
WHERE s.organization_id = @organization_id::text
   OR (s.organization_id IS NULL AND c.organization_id = @organization_id::text);

-- name: ClearTrustedIssuerSessionUpstreamSubjectPlatformCopies :one
-- Destroys up to limit platform-key copies of the value after finalize. The
-- organization-key copy stays.
-- Returns how many cleared copies stood alone and how many stood beside an
-- organization-key copy. The outer statement rechecks that the platform-key
-- copy is still set, so a row a concurrent clear already emptied is neither
-- updated nor counted. A copy of '' stores no value: it is cleared too, but
-- counted apart as empty. The picked rows are locked before they are
-- classified, so a row a concurrent writer changes is classified as the
-- version this statement clears.
WITH cleared AS (
    UPDATE trusted_issuer_sessions AS s
    SET upstream_subject_encrypted = NULL
    FROM (
        SELECT target.id, target.upstream_subject_encrypted = '' AS was_empty
        FROM trusted_issuer_sessions AS target
        WHERE target.organization_id = @organization_id::text
          AND target.upstream_subject_encrypted IS NOT NULL
        ORDER BY target.id
        LIMIT @limit_value
        FOR UPDATE
      ) AS picked
    WHERE s.id = picked.id
      AND s.organization_id = @organization_id::text
      AND s.upstream_subject_encrypted IS NOT NULL
      AND COALESCE((
        SELECT t.generation FROM organization_encryption_transitions AS t
        WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
        FOR KEY SHARE
      ), 0) = @decided_generation
    RETURNING (s.upstream_subject_org_encrypted IS NULL) AS platform_only, picked.was_empty
)
SELECT
    COUNT(*) FILTER (WHERE cleared.platform_only AND NOT cleared.was_empty)::bigint AS platform_only,
    COUNT(*) FILTER (WHERE NOT cleared.platform_only AND NOT cleared.was_empty)::bigint AS beside_org_copy,
    COUNT(*) FILTER (WHERE cleared.was_empty)::bigint AS empty
FROM cleared;

-- name: ListTrustedIssuerSessionNoncesWaiting :many
-- Trusted issuer session nonces of the organization with a platform-key copy
-- and no organization-key copy, soft-deleted sessions included, paged by id.
SELECT s.id, s.nonce_encrypted::text AS platform_copy
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.nonce_encrypted <> ''
  AND s.nonce_org_encrypted IS NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: SealTrustedIssuerSessionNonceWaiting :execrows
-- Adds the organization-key copy of a value the backfill sealed. It lands only
-- while the row still holds the platform-key copy that was read and no
-- organization-key copy, and changes nothing else about the session.
UPDATE trusted_issuer_sessions AS s
SET nonce_org_encrypted = @org_copy
WHERE s.id = @id
  AND s.organization_id = @organization_id::text
  AND s.nonce_encrypted = @platform_copy
  AND s.nonce_org_encrypted IS NULL
  AND COALESCE((
    SELECT t.generation FROM organization_encryption_transitions AS t
    WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
    FOR KEY SHARE
  ), 0) = @decided_generation;

-- name: ListTrustedIssuerSessionNoncesSealed :many
-- Trusted issuer session nonces of the organization that hold both copies,
-- paged by id, for verification.
SELECT s.id, s.nonce_encrypted::text AS platform_copy, s.nonce_org_encrypted::text AS org_copy
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.nonce_encrypted <> ''
  AND s.nonce_org_encrypted IS NOT NULL
  AND (sqlc.narg('after')::uuid IS NULL OR s.id > sqlc.narg('after')::uuid)
ORDER BY s.id
LIMIT @limit_value;

-- name: CountTrustedIssuerSessionNonceCopies :one
-- The organization's counts for the value. Unattributed counts sessions
-- without organization_id whose trusted client belongs to the organization:
-- the organization-scoped queries never reach them.
-- value_count and last_written_at cover every row of the organization storing
-- a value under either key, soft-deleted rows included, as
-- ListOrganizationsWith* reports them.
SELECT
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.nonce_encrypted <> ''
          AND s.nonce_org_encrypted IS NULL
          AND u.id IS NULL
    )::bigint AS waiting,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.nonce_encrypted <> ''
          AND s.nonce_org_encrypted IS NULL
          AND u.id IS NOT NULL
    )::bigint AS unreadable,
    COUNT(*) FILTER (
        WHERE s.organization_id IS NULL
          AND (s.nonce_encrypted <> '' OR s.nonce_org_encrypted IS NOT NULL)
    )::bigint AS unattributed,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND s.nonce_encrypted <> ''
    )::bigint AS platform_copies,
    COUNT(*) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.nonce_encrypted <> '' OR s.nonce_org_encrypted IS NOT NULL)
    )::bigint AS value_count,
    MAX(s.updated_at) FILTER (
        WHERE s.organization_id = @organization_id::text
          AND (s.nonce_encrypted <> '' OR s.nonce_org_encrypted IS NOT NULL)
    )::timestamptz AS last_written_at
FROM trusted_issuer_sessions AS s
LEFT JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
LEFT JOIN organization_encryption_unreadable_values AS u
  ON u.organization_id = s.organization_id
  AND u.use_case = 'oauth-session-tokens'
  AND u.source_column = 'trusted_issuer_sessions.nonce_encrypted'
  AND u.row_id = s.id::text
  AND u.platform_ciphertext_sha256 = sha256(convert_to(s.nonce_encrypted, 'UTF8'))
WHERE s.organization_id = @organization_id::text
   OR (s.organization_id IS NULL AND c.organization_id = @organization_id::text);

-- name: ClearTrustedIssuerSessionNoncePlatformCopies :one
-- Destroys up to limit platform-key copies of the value after finalize. The
-- organization-key copy stays.
-- Returns how many cleared copies stood alone and how many stood beside an
-- organization-key copy. The outer statement rechecks that the platform-key
-- copy is still set, so a row a concurrent clear already emptied is neither
-- updated nor counted. A copy of '' stores no value: it is cleared too, but
-- counted apart as empty. The picked rows are locked before they are
-- classified, so a row a concurrent writer changes is classified as the
-- version this statement clears.
WITH cleared AS (
    UPDATE trusted_issuer_sessions AS s
    SET nonce_encrypted = NULL
    FROM (
        SELECT target.id, target.nonce_encrypted = '' AS was_empty
        FROM trusted_issuer_sessions AS target
        WHERE target.organization_id = @organization_id::text
          AND target.nonce_encrypted IS NOT NULL
        ORDER BY target.id
        LIMIT @limit_value
        FOR UPDATE
      ) AS picked
    WHERE s.id = picked.id
      AND s.organization_id = @organization_id::text
      AND s.nonce_encrypted IS NOT NULL
      AND COALESCE((
        SELECT t.generation FROM organization_encryption_transitions AS t
        WHERE t.organization_id = s.organization_id AND t.use_case = 'oauth-session-tokens'
        FOR KEY SHARE
      ), 0) = @decided_generation
    RETURNING (s.nonce_org_encrypted IS NULL) AS platform_only, picked.was_empty
)
SELECT
    COUNT(*) FILTER (WHERE cleared.platform_only AND NOT cleared.was_empty)::bigint AS platform_only,
    COUNT(*) FILTER (WHERE NOT cleared.platform_only AND NOT cleared.was_empty)::bigint AS beside_org_copy,
    COUNT(*) FILTER (WHERE cleared.was_empty)::bigint AS empty
FROM cleared;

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

-- name: ClearRemoteSessionOrganizationFixture :one
-- Test fixture: a session whose organization_id was never backfilled.
UPDATE remote_sessions SET organization_id = NULL WHERE id = @id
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

-- name: ListOrganizationsWithRemoteSessionAccessTokens :many
-- Every organization storing a remote session access token under either key,
-- soft-deleted rows included, with how many and the latest updated_at of the
-- rows storing them. Rows without organization_id are left out.
SELECT
    s.organization_id::text AS organization_id,
    COUNT(*)::bigint AS value_count,
    MAX(s.updated_at)::timestamptz AS last_written_at
FROM remote_sessions AS s
WHERE s.organization_id IS NOT NULL
  AND (s.access_token_encrypted <> '' OR s.access_token_org_encrypted IS NOT NULL)
GROUP BY s.organization_id;

-- name: ListOrganizationsWithRemoteSessionRefreshTokens :many
-- Every organization storing a remote session refresh token under either key,
-- soft-deleted rows included, with how many and the latest updated_at of the
-- rows storing them. Rows without organization_id are left out.
SELECT
    s.organization_id::text AS organization_id,
    COUNT(*)::bigint AS value_count,
    MAX(s.updated_at)::timestamptz AS last_written_at
FROM remote_sessions AS s
WHERE s.organization_id IS NOT NULL
  AND (s.refresh_token_encrypted <> '' OR s.refresh_token_org_encrypted IS NOT NULL)
GROUP BY s.organization_id;

-- name: ListOrganizationsWithEMACredentialAccessTokens :many
-- Every organization storing an EMA access token under either key,
-- soft-deleted rows included, with how many and the latest updated_at of the
-- rows storing them. Rows without organization_id are left out.
SELECT
    c.organization_id::text AS organization_id,
    COUNT(*)::bigint AS value_count,
    MAX(c.updated_at)::timestamptz AS last_written_at
FROM remote_session_ema_credentials AS c
WHERE c.organization_id IS NOT NULL
  AND (c.access_token_encrypted <> '' OR c.access_token_org_encrypted IS NOT NULL)
GROUP BY c.organization_id;

-- name: ListOrganizationsWithTrustedIssuerSessionIdentityAssertions :many
-- Every organization storing a trusted issuer identity assertion under either key,
-- soft-deleted rows included, with how many and the latest updated_at of the
-- rows storing them. Rows without organization_id are left out.
SELECT
    s.organization_id::text AS organization_id,
    COUNT(*)::bigint AS value_count,
    MAX(s.updated_at)::timestamptz AS last_written_at
FROM trusted_issuer_sessions AS s
WHERE s.organization_id IS NOT NULL
  AND (s.identity_assertion_encrypted <> '' OR s.identity_assertion_org_encrypted IS NOT NULL)
GROUP BY s.organization_id;

-- name: ListOrganizationsWithTrustedIssuerSessionRefreshTokens :many
-- Every organization storing a trusted issuer refresh token under either key,
-- soft-deleted rows included, with how many and the latest updated_at of the
-- rows storing them. Rows without organization_id are left out.
SELECT
    s.organization_id::text AS organization_id,
    COUNT(*)::bigint AS value_count,
    MAX(s.updated_at)::timestamptz AS last_written_at
FROM trusted_issuer_sessions AS s
WHERE s.organization_id IS NOT NULL
  AND (s.refresh_token_encrypted <> '' OR s.refresh_token_org_encrypted IS NOT NULL)
GROUP BY s.organization_id;

-- name: ListOrganizationsWithTrustedIssuerSessionUpstreamSubjects :many
-- Every organization storing a trusted issuer upstream subject under either key,
-- soft-deleted rows included, with how many and the latest updated_at of the
-- rows storing them. Rows without organization_id are left out.
SELECT
    s.organization_id::text AS organization_id,
    COUNT(*)::bigint AS value_count,
    MAX(s.updated_at)::timestamptz AS last_written_at
FROM trusted_issuer_sessions AS s
WHERE s.organization_id IS NOT NULL
  AND (s.upstream_subject_encrypted <> '' OR s.upstream_subject_org_encrypted IS NOT NULL)
GROUP BY s.organization_id;

-- name: ListOrganizationsWithTrustedIssuerSessionNonces :many
-- Every organization storing a trusted issuer nonce under either key,
-- soft-deleted rows included, with how many and the latest updated_at of the
-- rows storing them. Rows without organization_id are left out.
SELECT
    s.organization_id::text AS organization_id,
    COUNT(*)::bigint AS value_count,
    MAX(s.updated_at)::timestamptz AS last_written_at
FROM trusted_issuer_sessions AS s
WHERE s.organization_id IS NOT NULL
  AND (s.nonce_encrypted <> '' OR s.nonce_org_encrypted IS NOT NULL)
GROUP BY s.organization_id;
