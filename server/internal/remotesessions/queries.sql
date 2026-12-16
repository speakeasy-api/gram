-- Remote session issuers — upstream Authorization Server identity records
-- that Speakeasy talks to as an OAuth client.

-- name: CreateRemoteSessionIssuer :one
-- Serves both creation paths: a project-level issuer passes a valid project_id
-- plus its organization_id; an organization-level (cross-project) issuer passes
-- a NULL project_id plus organization_id.
--
-- metadata_fetched_at and the metadata_last_error columns record whether
-- discovery ran for this row: a form-driven create passes nothing, a create
-- that ran discovery passes the fetch time and, when a candidate was
-- unreadable, the error text and its URL.
INSERT INTO remote_session_issuers (
    project_id,
    organization_id,
    slug,
    issuer,
    name,
    logo_asset_id,
    client_setup_documentation_url,
    authorization_endpoint,
    token_endpoint,
    revocation_endpoint,
    registration_endpoint,
    jwks_uri,
    service_documentation,
    op_policy_uri,
    op_tos_uri,
    scopes_supported,
    grant_types_supported,
    authorization_grant_profiles_supported,
    response_types_supported,
    token_endpoint_auth_methods_supported,
    code_challenge_methods_supported,
    client_id_metadata_document_supported,
    userinfo_endpoint,
    introspection_endpoint,
    introspection_endpoint_auth_methods_supported,
    id_token_signing_alg_values_supported,
    claims_supported,
    backchannel_logout_supported,
    authorization_response_iss_parameter_supported,
    scope_override,
    omit_scope_fallback,
    resource_indicator_supported,
    metadata,
    metadata_fetched_at,
    metadata_last_error,
    metadata_last_error_at,
    metadata_last_error_url,
    oidc,
    passthrough,
    tunneled_mcp_server_id
)
VALUES (
    @project_id,
    @organization_id,
    @slug,
    @issuer,
    @name,
    @logo_asset_id,
    @client_setup_documentation_url,
    @authorization_endpoint,
    @token_endpoint,
    @revocation_endpoint,
    @registration_endpoint,
    @jwks_uri,
    @service_documentation,
    @op_policy_uri,
    @op_tos_uri,
    @scopes_supported,
    @grant_types_supported,
    COALESCE(@authorization_grant_profiles_supported::text[], ARRAY[]::text[]),
    @response_types_supported,
    @token_endpoint_auth_methods_supported,
    -- Nullable on purpose: a caller with neither a discovery document nor an
    -- operator-supplied value passes NULL ("not captured"), which must stay
    -- distinct from the empty array ("the issuer advertises no methods").
    @code_challenge_methods_supported,
    @client_id_metadata_document_supported,
    -- Session-enrichment capabilities, nullable like
    -- code_challenge_methods_supported: a caller without a discovery
    -- document passes NULL ("not captured").
    @userinfo_endpoint,
    @introspection_endpoint,
    @introspection_endpoint_auth_methods_supported,
    @id_token_signing_alg_values_supported,
    @claims_supported,
    @backchannel_logout_supported,
    @authorization_response_iss_parameter_supported,
    -- Operator knobs, nullable: NULL is "not set".
    @scope_override,
    @omit_scope_fallback,
    @resource_indicator_supported,
    @metadata,
    @metadata_fetched_at,
    NULLIF(@metadata_last_error::text, ''),
    CASE WHEN @metadata_last_error::text = '' THEN NULL ELSE clock_timestamp() END,
    NULLIF(@metadata_last_error_url::text, ''),
    @oidc,
    @passthrough,
    @tunneled_mcp_server_id
)
RETURNING *;

-- name: CreateLocalFixtureGlobalRemoteSessionIssuer :one
-- The local Platform MCP fixture owns this fixed global issuer identity. The
-- caller first holds LockRemoteSessionIssuerForClientBinding on the fixed ID and
-- validates an existing active row. A previously deleted fixture identity is
-- resurrected so local setup remains recoverable after an administrator delete.
INSERT INTO remote_session_issuers (
    id,
    project_id,
    organization_id,
    slug,
    issuer,
    name,
    authorization_endpoint,
    token_endpoint,
    revocation_endpoint,
    registration_endpoint,
    scopes_supported,
    grant_types_supported,
    authorization_grant_profiles_supported,
    response_types_supported,
    token_endpoint_auth_methods_supported,
    code_challenge_methods_supported,
    client_id_metadata_document_supported,
    oidc,
    passthrough
)
VALUES (
    @id,
    NULL,
    NULL,
    @slug,
    @issuer,
    @name,
    @authorization_endpoint,
    @token_endpoint,
    @revocation_endpoint,
    @registration_endpoint,
    @scopes_supported,
    @grant_types_supported,
    COALESCE(@authorization_grant_profiles_supported::text[], ARRAY[]::text[]),
    @response_types_supported,
    @token_endpoint_auth_methods_supported,
    @code_challenge_methods_supported,
    FALSE,
    FALSE,
    FALSE
)
ON CONFLICT (id) DO UPDATE
SET
    slug = EXCLUDED.slug,
    issuer = EXCLUDED.issuer,
    name = EXCLUDED.name,
    authorization_endpoint = EXCLUDED.authorization_endpoint,
    token_endpoint = EXCLUDED.token_endpoint,
    revocation_endpoint = EXCLUDED.revocation_endpoint,
    registration_endpoint = EXCLUDED.registration_endpoint,
    scopes_supported = EXCLUDED.scopes_supported,
    grant_types_supported = EXCLUDED.grant_types_supported,
    authorization_grant_profiles_supported = EXCLUDED.authorization_grant_profiles_supported,
    response_types_supported = EXCLUDED.response_types_supported,
    token_endpoint_auth_methods_supported = EXCLUDED.token_endpoint_auth_methods_supported,
    code_challenge_methods_supported = EXCLUDED.code_challenge_methods_supported,
    client_id_metadata_document_supported = FALSE,
    -- A resurrected fixture starts over: discovery has not captured these
    -- for the new identity yet.
    userinfo_endpoint = NULL,
    introspection_endpoint = NULL,
    introspection_endpoint_auth_methods_supported = NULL,
    id_token_signing_alg_values_supported = NULL,
    claims_supported = NULL,
    backchannel_logout_supported = NULL,
    authorization_response_iss_parameter_supported = NULL,
    scope_override = NULL,
    omit_scope_fallback = NULL,
    resource_indicator_supported = NULL,
    metadata = NULL,
    metadata_fetched_at = NULL,
    metadata_last_error = NULL,
    metadata_last_error_at = NULL,
    metadata_last_error_url = NULL,
    oidc = FALSE,
    passthrough = FALSE,
    deleted_at = NULL,
    updated_at = clock_timestamp()
WHERE remote_session_issuers.project_id IS NULL
  AND remote_session_issuers.organization_id IS NULL
RETURNING *;

-- name: GetRemoteSessionIssuerByID :one
-- Project-scoped read of the project's own issuers, plus each inherited tier the
-- caller opts in to. Each inherited arm is gated by its own boolean:
-- include_organizational resolves organization-level issuers belonging to the
-- project's org (so projects inherit cross-project issuers), and include_global
-- resolves platform issuers from the shared catalog. Both default off, so a
-- caller widens only by explicitly asking; organization_id is always passed
-- (the arm is off when include_organizational is false regardless of its value).
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND (
    project_id = @project_id
    OR (@include_organizational::boolean AND project_id IS NULL AND organization_id = @organization_id)
    OR (@include_global::boolean AND project_id IS NULL AND organization_id IS NULL)
  )
  AND deleted IS FALSE;

-- name: GetRemoteSessionIssuerByIDForConfigurationCommit :one
-- GetRemoteSessionIssuerByID holding a row lock until the transaction ends,
-- for the atomic dashboard commit in dashboard.go. That handler reads the
-- provider once before the transaction to learn the capabilities it registers
-- against, performs the upstream registration, then re-reads here to confirm
-- the provider still matches what it registered for.
--
-- Only the lock makes that confirmation authoritative. UpdateRemoteSessionIssuer
-- takes no advisory lock, so without FOR UPDATE a concurrent edit can commit
-- between the re-read and the client insert, and the credentials are persisted
-- against configuration that no longer exists -- a client registered at the old
-- registration_endpoint, or a CIMD client created after CIMD support was
-- switched off. Registration has already finished by the time this is taken, so
-- no lock is held across an upstream HTTP call.
--
-- Scoping matches GetRemoteSessionIssuerByID rather than the ProjectOwned
-- variant: the commit may select an inherited organization-level or global
-- provider, and locking only project-owned rows would leave exactly those
-- unprotected.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND (
    project_id = @project_id
    OR (@include_organizational::boolean AND project_id IS NULL AND organization_id = @organization_id)
    OR (@include_global::boolean AND project_id IS NULL AND organization_id IS NULL)
  )
  AND deleted IS FALSE
FOR UPDATE;

-- name: GetRemoteSessionIssuerByIDProjectOwned :one
-- Strictly project-owned read. Unlike GetRemoteSessionIssuerByID this does not
-- resolve inherited organization-level issuers: it backs refreshMetadata, which
-- writes, and the project tier may only write its own rows (an inherited issuer
-- is refreshed through organizationRemoteSessionIssuers.refreshMetadata
-- instead). That matches how UpdateRemoteSessionIssuer scopes its write.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE;

-- name: GetRemoteSessionIssuerByIDForUpdate :one
-- GetRemoteSessionIssuerByIDProjectOwned holding a row lock until the
-- transaction ends. refreshMetadata reads the row twice: once before the
-- transaction, to learn the issuer URL to discover against, and again through
-- this query inside the transaction, to snapshot the state its audit entry
-- claims to be overwriting.
--
-- Only the second read may inform that snapshot. Discovery sits between them
-- and takes up to ten seconds, which is ample room for a concurrent
-- updateIssuer to commit. Snapshotting the first read would then produce an
-- audit entry whose before/after diff attributes that operator's edit to the
-- refresh, and the fields most likely to be edited (name, oidc, passthrough)
-- are exactly the ones refresh never writes.
--
-- The lock is what makes the second read authoritative: without it the same
-- race merely shrinks to the gap between this SELECT and the UPDATE below.
-- Discovery has already finished by the time it is taken, so no lock is ever
-- held across an upstream HTTP call.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE
FOR UPDATE;

-- name: GetRemoteSessionIssuerBySlug :one
-- Slug lookups are strictly project-scoped: the (project_id, slug) unique index
-- makes this deterministic. Organization-level issuers are not slug-addressable
-- (their slugs are not uniqueness-constrained); fetch them by id instead.
SELECT *
FROM remote_session_issuers
WHERE slug = @slug AND project_id = @project_id AND deleted IS FALSE;

-- name: ListRemoteSessionIssuersByProjectID :many
-- Lists the project's own issuers plus each inherited tier the caller opts in
-- to, each arm gated by its own boolean: include_project for the project's own
-- issuers, include_organizational for organization-level issuers inherited from
-- the project's org, include_global for platform issuers from the shared
-- catalog. A caller listing one tier turns the other two off, which is how a
-- tier's page stays its own however large another tier grows. organization_id
-- is always passed (the arm is off when include_organizational is false
-- regardless of its value).
--
-- Slugs are unique per (project_id, slug) and, separately, across the global
-- partition; the organization tier has no slug uniqueness constraint at all. So
-- this listing can legitimately return several rows sharing a slug. Resolution
-- precedence is project > organization > platform; consumers that pick a single
-- issuer by slug must apply it explicitly rather than relying on row order,
-- which is by descending uuidv7 (creation time) and therefore says nothing
-- about tier.
--
-- Two optional filters narrow the listing without touching the keyset cursor,
-- which stays on id alone:
--   - search: a LIKE pattern the caller has already escaped and wrapped in
--     wildcards, matched case-insensitively against name, slug and issuer.
--   - hosts: issuers whose URL host is one of these. The caller expands an
--     upstream host into itself plus its parent domains, so this is how an
--     upstream at mcp.example.com finds the issuer at example.com. The host is
--     lowercased and a trailing :443 or :80 dropped, matching how a browser
--     reports URL.host. An empty or NULL set applies no filter.
SELECT *
FROM remote_session_issuers
WHERE (
    (@include_project::boolean AND project_id = @project_id)
    OR (@include_organizational::boolean AND project_id IS NULL AND organization_id = @organization_id)
    OR (@include_global::boolean AND project_id IS NULL AND organization_id IS NULL)
  )
  AND deleted IS FALSE
  AND (
    sqlc.narg('search')::text IS NULL
    OR name ILIKE sqlc.narg('search')::text
    OR slug ILIKE sqlc.narg('search')::text
    OR issuer ILIKE sqlc.narg('search')::text
  )
  AND (
    COALESCE(cardinality(@hosts::text[]), 0) = 0
    OR regexp_replace(
      lower(substring(issuer FROM '^[A-Za-z][A-Za-z0-9+.-]*://([^/?#]+)')),
      ':(443|80)$',
      ''
    ) = ANY(@hosts::text[])
  )
  AND (sqlc.narg('cursor')::uuid IS NULL OR id < sqlc.narg('cursor')::uuid)
ORDER BY id DESC
LIMIT sqlc.arg('limit_value');

-- name: ListRemoteSessionIssuersByIssuerURL :many
-- Every issuer a project may resolve an upstream authorization server URL onto:
-- its own, plus each inherited tier the caller opts in to, using the same
-- three-arm tenancy predicate as ListRemoteSessionIssuersByProjectID.
--
-- Matching is literal equality against a caller-supplied candidate set rather
-- than a normalizing expression, because the index this rides on
-- (remote_session_issuers_issuer_idx) is on the raw column: any expression
-- around `issuer` would make it unusable and turn this into a sequential scan.
-- The caller canonicalizes the URL in Go and expands it back into the closed set
-- of raw spellings that canonicalize to the same thing, so `= ANY` stays a
-- series of index probes. See matchCandidates for the exact set and for the
-- spellings deliberately left unmatched.
--
-- Returns every candidate rather than picking one: precedence is project >
-- organization > platform and cannot be expressed by row order here, and the
-- caller applies it (plus the oldest-first tie-break within a tier) through
-- resolveIssuerByPrecedence.
--
-- Ordered by created_at, NOT by id. generate_uuidv7 overlays only a
-- millisecond-resolution timestamp onto an otherwise random gen_random_uuid, so
-- two rows written in the same millisecond sort randomly by id: stable for a
-- given set of rows, but not chronological. created_at is clock_timestamp() at
-- microsecond resolution, which makes "oldest" mean what it says. id remains the
-- final tie-break so the order is still total if two rows somehow share a
-- created_at.
SELECT *
FROM remote_session_issuers
WHERE issuer = ANY(@issuers::text[])
  AND (
    project_id = @project_id
    OR (@include_organizational::boolean AND project_id IS NULL AND organization_id = @organization_id)
    OR (@include_global::boolean AND project_id IS NULL AND organization_id IS NULL)
  )
  AND deleted IS FALSE
ORDER BY created_at ASC, id ASC;

-- name: UpdateRemoteSessionIssuer :one
-- Three-state semantics on the nullable endpoint columns: an omitted narg
-- (NULL) keeps the existing value, an explicit empty string clears the
-- column to NULL, any other value sets it. Operators need the clear path
-- to disable DCR or remove stale discovery results on already-saved
-- issuers. slug and issuer are NOT NULL; the handler rejects an explicit
-- empty for those before reaching this query. logo_asset_id gets the same
-- three states through a text parameter cast to uuid in the set arm; the
-- handler validates the uuid before reaching this query so a malformed
-- value cannot surface as a Postgres cast error.
UPDATE remote_session_issuers
SET
    slug = COALESCE(sqlc.narg('slug'), slug),
    issuer = COALESCE(sqlc.narg('issuer'), issuer),
    name = CASE
        WHEN sqlc.narg('name')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('name'), name)
    END,
    logo_asset_id = CASE
        WHEN sqlc.narg('logo_asset_id')::text = '' THEN NULL
        WHEN sqlc.narg('logo_asset_id')::text IS NULL THEN logo_asset_id
        ELSE (sqlc.narg('logo_asset_id')::text)::uuid
    END,
    client_setup_documentation_url = CASE
        WHEN sqlc.narg('client_setup_documentation_url')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('client_setup_documentation_url'), client_setup_documentation_url)
    END,
    -- A new issuer URL resets every discovered column the edit does not restate.
    authorization_endpoint = CASE
        WHEN sqlc.narg('authorization_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('authorization_endpoint')
        ELSE COALESCE(sqlc.narg('authorization_endpoint'), authorization_endpoint)
    END,
    token_endpoint = CASE
        WHEN sqlc.narg('token_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('token_endpoint')
        ELSE COALESCE(sqlc.narg('token_endpoint'), token_endpoint)
    END,
    revocation_endpoint = CASE
        WHEN sqlc.narg('revocation_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('revocation_endpoint')
        ELSE COALESCE(sqlc.narg('revocation_endpoint'), revocation_endpoint)
    END,
    registration_endpoint = CASE
        WHEN sqlc.narg('registration_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('registration_endpoint')
        ELSE COALESCE(sqlc.narg('registration_endpoint'), registration_endpoint)
    END,
    -- Changing the issuer identity or key URL invalidates every value derived
    -- from the old source. Restating either value keeps the cache.
    jwks = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks ELSE NULL END,
    jwks_fetched_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_fetched_at ELSE NULL END,
    jwks_last_error = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_last_error ELSE NULL END,
    jwks_last_error_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_last_error_at ELSE NULL END,
    jwks_cache_expires_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_cache_expires_at ELSE NULL END,
    jwks_etag = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_etag ELSE NULL END,
    jwks_uri = CASE
        WHEN sqlc.narg('jwks_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('jwks_uri')
        ELSE COALESCE(sqlc.narg('jwks_uri'), jwks_uri)
    END,
    service_documentation = CASE
        WHEN sqlc.narg('service_documentation')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('service_documentation')
        ELSE COALESCE(sqlc.narg('service_documentation'), service_documentation)
    END,
    op_policy_uri = CASE
        WHEN sqlc.narg('op_policy_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('op_policy_uri')
        ELSE COALESCE(sqlc.narg('op_policy_uri'), op_policy_uri)
    END,
    op_tos_uri = CASE
        WHEN sqlc.narg('op_tos_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('op_tos_uri')
        ELSE COALESCE(sqlc.narg('op_tos_uri'), op_tos_uri)
    END,
    scopes_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('scopes_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('scopes_supported')::text[], scopes_supported) END,
    grant_types_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('grant_types_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('grant_types_supported')::text[], grant_types_supported) END,
    authorization_grant_profiles_supported = CASE
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN ARRAY[]::text[]
        ELSE COALESCE(sqlc.narg('authorization_grant_profiles_supported')::text[], authorization_grant_profiles_supported)
    END,
    metadata_fetched_at = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_fetched_at END,
    metadata_last_error = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error END,
    metadata_last_error_at = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error_at END,
    metadata_last_error_url = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error_url END,
    -- Keep the local projection source aligned with an explicit operator edit.
    -- A profile edit keeps discovery timestamps; only a fresh fetch replaces this evidence.
    metadata = CASE
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL
        WHEN sqlc.narg('authorization_grant_profiles_supported')::text[] IS NULL OR metadata IS NULL THEN metadata
        ELSE jsonb_set(metadata, '{authorization_grant_profiles_supported}', to_jsonb(sqlc.narg('authorization_grant_profiles_supported')::text[]))
    END,
    response_types_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('response_types_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('response_types_supported')::text[], response_types_supported) END,
    token_endpoint_auth_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('token_endpoint_auth_methods_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('token_endpoint_auth_methods_supported')::text[], token_endpoint_auth_methods_supported) END,
    code_challenge_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('code_challenge_methods_supported')::text[] ELSE COALESCE(sqlc.narg('code_challenge_methods_supported')::text[], code_challenge_methods_supported) END,
    client_id_metadata_document_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('client_id_metadata_document_supported')::boolean, FALSE) ELSE COALESCE(sqlc.narg('client_id_metadata_document_supported')::boolean, client_id_metadata_document_supported) END,
    userinfo_endpoint = CASE
        WHEN sqlc.narg('userinfo_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('userinfo_endpoint')
        ELSE COALESCE(sqlc.narg('userinfo_endpoint'), userinfo_endpoint)
    END,
    introspection_endpoint = CASE
        WHEN sqlc.narg('introspection_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('introspection_endpoint')
        ELSE COALESCE(sqlc.narg('introspection_endpoint'), introspection_endpoint)
    END,
    introspection_endpoint_auth_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('introspection_endpoint_auth_methods_supported')::text[] ELSE COALESCE(sqlc.narg('introspection_endpoint_auth_methods_supported')::text[], introspection_endpoint_auth_methods_supported) END,
    id_token_signing_alg_values_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('id_token_signing_alg_values_supported')::text[] ELSE COALESCE(sqlc.narg('id_token_signing_alg_values_supported')::text[], id_token_signing_alg_values_supported) END,
    claims_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('claims_supported')::text[] ELSE COALESCE(sqlc.narg('claims_supported')::text[], claims_supported) END,
    backchannel_logout_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('backchannel_logout_supported')::boolean ELSE COALESCE(sqlc.narg('backchannel_logout_supported')::boolean, backchannel_logout_supported) END,
    authorization_response_iss_parameter_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('authorization_response_iss_parameter_supported')::boolean ELSE COALESCE(sqlc.narg('authorization_response_iss_parameter_supported')::boolean, authorization_response_iss_parameter_supported) END,
    -- An empty array clears scope_override to NULL; omitted keeps it. resource_indicator_supported is set-only.
    scope_override = CASE
        WHEN sqlc.narg('scope_override')::text[] IS NULL THEN scope_override
        WHEN cardinality(sqlc.narg('scope_override')::text[]) = 0 THEN NULL
        ELSE sqlc.narg('scope_override')::text[]
    END,
    omit_scope_fallback = COALESCE(sqlc.narg('omit_scope_fallback'), omit_scope_fallback),
    resource_indicator_supported = COALESCE(sqlc.narg('resource_indicator_supported'), resource_indicator_supported),
    oidc = COALESCE(sqlc.narg('oidc'), oidc),
    passthrough = COALESCE(sqlc.narg('passthrough'), passthrough),
    tunneled_mcp_server_id = CASE
        WHEN sqlc.narg('tunneled_mcp_server_id')::text = '' THEN NULL
        WHEN sqlc.narg('tunneled_mcp_server_id')::text IS NULL THEN tunneled_mcp_server_id
        ELSE (sqlc.narg('tunneled_mcp_server_id')::text)::uuid
    END,
    updated_at = clock_timestamp()
WHERE id = @id AND project_id = @project_id AND deleted IS FALSE
RETURNING *;

-- name: UpdateRemoteSessionIssuerDiscoveredMetadata :one
-- Write only the columns Speakeasy derives from an upstream RFC 8414 metadata
-- document. refreshMetadata shares this single query across all three issuer
-- tiers, which is what keeps "a refresh never touches Speakeasy's own behavior or
-- display fields" an invariant of the schema rather than of remembering which
-- of UpdateRemoteSessionIssuer's twenty-odd parameters to leave unset: slug,
-- issuer, name, logo_asset_id, client_setup_documentation_url, oidc, and
-- passthrough have no parameter here and cannot be written through it.
--
-- Every parameter is required rather than a three-state narg. A refresh always
-- restates the issuer's full discovered surface, so there is no "leave this
-- one alone" case here: an endpoint the issuer has stopped advertising arrives
-- as an empty string and is cleared to NULL, and a *_supported array it has
-- stopped advertising arrives as an empty array. For the capability arrays
-- that are NOT NULL with an empty-array default, NULL is not a value they can
-- hold anyway; for the nullable capability arrays
-- (code_challenge_methods_supported, introspection_endpoint_auth_methods_supported,
-- id_token_signing_alg_values_supported, claims_supported) and booleans
-- (backchannel_logout_supported, authorization_response_iss_parameter_supported)
-- the empty array or FALSE is itself load-bearing ("captured; the upstream
-- advertises nothing"), and a refresh must never write NULL there — NULL is
-- reserved for rows discovery has not captured yet, and this query is the
-- capture. metadata is the one column a refresh may leave NULL, when the
-- document could not be retained.
--
-- The tracking columns move with every write: metadata_fetched_at is
-- stamped; the last error, its time, and its URL record a candidate this run
-- could not read (the document it did read is still applied) and are cleared
-- when every candidate answered.
--
-- Scoping differs from the tier-specific updates by necessity, since one query
-- serves project-owned, organization-level, and global rows. Rather than the
-- caller's own scope it restates the loaded row's identity: callers pass back
-- the project_id, organization_id, and issuer they just read, having already
-- proven through the tier-specific load that they may write that row.
-- IS NOT DISTINCT FROM matches NULL to NULL, so global rows (both scope
-- columns NULL) need no separate query.
--
-- That identity match is the concurrency control for the write itself, and it
-- holds for callers that take no lock at all. Discovery is a network round trip
-- against a third party and must not run inside the transaction, so the row is
-- necessarily read before the transaction opens and could change underneath us.
-- Two changes matter and both abort the refresh by matching zero rows: a
-- moveIssuer that re-scopes the row, which would otherwise write through an
-- authorization that no longer holds, and an update that repoints issuer, which
-- would otherwise stamp one authorization server's endpoints onto another's URL.
--
-- Edits to the fields refresh does not write (name, oidc, ...) deliberately do
-- not abort: they are none of a refresh's business. Callers that also write an
-- audit entry must still re-read the row under FOR UPDATE inside the
-- transaction and snapshot that value, because such an edit landing during
-- discovery would otherwise be captured in the refresh's before/after diff and
-- attributed to it. See GetRemoteSessionIssuerByIDForUpdate.
UPDATE remote_session_issuers
SET
    authorization_endpoint = CASE WHEN @authorization_endpoint::text = '' THEN NULL ELSE @authorization_endpoint::text END,
    token_endpoint = CASE WHEN @token_endpoint::text = '' THEN NULL ELSE @token_endpoint::text END,
    revocation_endpoint = CASE WHEN @revocation_endpoint::text = '' THEN NULL ELSE @revocation_endpoint::text END,
    registration_endpoint = CASE WHEN @registration_endpoint::text = '' THEN NULL ELSE @registration_endpoint::text END,
    jwks_uri = CASE WHEN @jwks_uri::text = '' THEN NULL ELSE @jwks_uri::text END,
    jwks = NULLIF(@jwks::text, '')::jsonb,
    jwks_fetched_at = sqlc.narg('jwks_fetched_at')::timestamptz,
    jwks_last_error = NULL,
    jwks_last_error_at = NULL,
    jwks_cache_expires_at = sqlc.narg('jwks_cache_expires_at')::timestamptz,
    jwks_etag = NULLIF(@jwks_etag::text, ''),
    service_documentation = CASE WHEN @service_documentation::text = '' THEN NULL ELSE @service_documentation::text END,
    op_policy_uri = CASE WHEN @op_policy_uri::text = '' THEN NULL ELSE @op_policy_uri::text END,
    op_tos_uri = CASE WHEN @op_tos_uri::text = '' THEN NULL ELSE @op_tos_uri::text END,
    scopes_supported = @scopes_supported::text[],
    grant_types_supported = @grant_types_supported::text[],
    authorization_grant_profiles_supported = @authorization_grant_profiles_supported::text[],
    response_types_supported = @response_types_supported::text[],
    token_endpoint_auth_methods_supported = @token_endpoint_auth_methods_supported::text[],
    code_challenge_methods_supported = @code_challenge_methods_supported::text[],
    client_id_metadata_document_supported = @client_id_metadata_document_supported::boolean,
    userinfo_endpoint = CASE WHEN @userinfo_endpoint::text = '' THEN NULL ELSE @userinfo_endpoint::text END,
    introspection_endpoint = CASE WHEN @introspection_endpoint::text = '' THEN NULL ELSE @introspection_endpoint::text END,
    introspection_endpoint_auth_methods_supported = @introspection_endpoint_auth_methods_supported::text[],
    id_token_signing_alg_values_supported = @id_token_signing_alg_values_supported::text[],
    claims_supported = @claims_supported::text[],
    backchannel_logout_supported = @backchannel_logout_supported::boolean,
    authorization_response_iss_parameter_supported = @authorization_response_iss_parameter_supported::boolean,
    metadata = NULLIF(@metadata::text, '')::jsonb,
    -- statement_timestamp() is one instant for the whole statement, so a partial read stamps
    -- metadata_fetched_at and metadata_last_error_at equal: an error is only
    -- an outright failure when it is strictly newer than the last fetch.
    metadata_fetched_at = statement_timestamp(),
    metadata_last_error = NULLIF(@metadata_last_error::text, ''),
    metadata_last_error_at = CASE WHEN @metadata_last_error::text = '' THEN NULL ELSE statement_timestamp() END,
    metadata_last_error_url = NULLIF(@metadata_last_error_url::text, ''),
    updated_at = clock_timestamp()
WHERE id = @id
  AND issuer = @issuer::text
  AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND deleted IS FALSE
RETURNING *;

-- name: DeleteRemoteSessionIssuer :one
WITH deleted_parent AS (
UPDATE remote_session_issuers
SET deleted_at = clock_timestamp()
WHERE remote_session_issuers.id = @id AND remote_session_issuers.project_id = @project_id AND remote_session_issuers.deleted IS FALSE
RETURNING *
), tombstones AS (
 DELETE FROM remote_session_ema_bindings b USING deleted_parent p
 WHERE b.remote_session_issuer_id = p.id AND b.state = 'unlinked'
 AND (p.project_id IS NULL OR b.project_id = p.project_id)
 AND (p.project_id IS NOT NULL OR p.organization_id IS NULL OR b.organization_id = p.organization_id)
)
SELECT * FROM deleted_parent;

-- name: ManagedRemoteSessionClientExistsForIssuer :one
-- Whether any live managed client sits on the issuer; the issuer mutation guards refuse if so.
SELECT EXISTS (
  SELECT 1
  FROM remote_session_clients
  WHERE remote_session_issuer_id = @remote_session_issuer_id
    AND organization_id = @organization_id
    AND identity_provider_connection_id IS NOT NULL
    AND deleted IS FALSE
);

-- name: OktaIdentityProviderConnectionReferencesIssuer :one
-- Whether a live Okta connection in the organization pins the issuer; the
-- issuer mutation guards refuse if so, and the pin lifts when the connection
-- is tombstoned.
SELECT EXISTS (
  SELECT 1
  FROM okta_identity_provider_connections AS o
  JOIN identity_provider_connections AS c
    ON c.id = o.identity_provider_connection_id
   AND c.organization_id = o.organization_id
   AND c.deleted IS FALSE
  WHERE o.remote_session_issuer_id = @remote_session_issuer_id
    AND o.organization_id = @organization_id
    AND o.deleted IS FALSE
);

-- name: CountRemoteSessionClientsByIssuerID :one
-- Every non-deleted client on an issuer, across every tenancy tier. Delete
-- guards use this as the fail-safe: a count that ignored rows the caller cannot
-- see would let a delete strand live clients.
SELECT COUNT(*)
FROM remote_session_clients
WHERE remote_session_issuer_id = @remote_session_issuer_id AND deleted IS FALSE;

-- name: CountSelfRemoteSessionClientsByIssuerID :one
-- Every non-deleted self client on an issuer, across every tenancy tier. The
-- issuer update guard uses this to keep the token endpoint those clients need:
-- like the delete guards, a count limited to the caller's tenant would let an
-- update strand clients the caller cannot see.
SELECT COUNT(*)
FROM remote_session_clients
WHERE remote_session_issuer_id = @remote_session_issuer_id
  AND credential_owner = 'self'
  AND deleted IS FALSE;

-- name: CountTrustedUserSessionIssuersByRemoteSessionIssuerID :one
-- Every active user-session issuer that treats this remote issuer as a trust
-- anchor, across organizations. Delete, move, and migrate guards use this
-- unscoped count so a caller can never strand references it cannot see.
SELECT COUNT(*)
FROM user_session_issuers
WHERE trusted_remote_session_issuer_id = @remote_session_issuer_id::uuid
  AND deleted IS FALSE;

-- name: ListOrganizationTrustedUserSessionIssuersByRemoteSessionIssuerID :many
-- Details for tenant-scoped delete and migrate preflights. The organization
-- predicate ensures corrupt or legacy cross-tenant references cannot disclose
-- another tenant's issuer identifiers; mutation guards use the unscoped count.
SELECT id, slug
FROM user_session_issuers
WHERE trusted_remote_session_issuer_id = @remote_session_issuer_id::uuid
  AND project_id IS NULL
  AND organization_id = @organization_id::text
  AND deleted IS FALSE
ORDER BY id;

-- name: CountTrustedUserSessionIssuersByRemoteSessionClientID :one
-- Every active user-session issuer that uses this client for identity-provider
-- login. Delete enforcement is intentionally unscoped so corrupt legacy data
-- cannot be stranded by deleting a client through a tenant-scoped surface.
SELECT COUNT(*)
FROM user_session_issuers
WHERE trusted_remote_session_client_id = @remote_session_client_id::uuid
  AND deleted IS FALSE;

-- name: CountTrustedUserSessionIssuersForRemoteSessionIssuerClients :one
-- Every active user-session issuer whose trusted sign-in client is an active
-- client of this remote issuer, whatever issuer the trust row names. Unscoped
-- like the other migrate guards so no reference can be stranded.
SELECT COUNT(*)
FROM user_session_issuers AS usi
JOIN remote_session_clients AS c ON c.id = usi.trusted_remote_session_client_id
WHERE c.remote_session_issuer_id = @remote_session_issuer_id::uuid
  AND c.deleted IS FALSE
  AND usi.deleted IS FALSE;

-- name: ListOrganizationTrustedUserSessionIssuersByRemoteSessionClientID :many
-- Tenant-scoped details for the client delete preflight. Mutation enforcement
-- uses the unscoped count above.
SELECT id, slug
FROM user_session_issuers
WHERE trusted_remote_session_client_id = @remote_session_client_id::uuid
  AND project_id IS NULL
  AND organization_id = @organization_id::text
  AND deleted IS FALSE
ORDER BY id;

-- name: CountTenantRemoteSessionClientsByIssuerID :one
-- Non-deleted clients on an issuer that belong to a tenant (a project or an
-- organization) rather than to the global partition. Subtracting this from
-- CountRemoteSessionClientsByIssuerID gives the global client count, which lets
-- the global issuer delete preflight tell a platform admin which of the
-- blocking clients they can actually see and remove. Without the split, delete
-- reports "delete the clients first" about tenant-owned clients that never
-- appear in ListGlobalRemoteSessionClientsByIssuerID.
SELECT COUNT(*)
FROM remote_session_clients
WHERE remote_session_issuer_id = @remote_session_issuer_id
  AND (project_id IS NOT NULL OR organization_id IS NOT NULL)
  AND deleted IS FALSE;

-- Remote session clients — credentials Speakeasy uses when acting as an OAuth
-- client of a remote_session_issuer. Their secret is written only through
-- clientsecrets.Secrets, after the client row exists.

-- name: CreateRemoteSessionClient :one
INSERT INTO remote_session_clients (
    project_id,
    organization_id,
    remote_session_issuer_id,
    client_id,
    client_id_issued_at,
    client_secret_expires_at,
    token_endpoint_auth_method,
    token_endpoint_auth_audience_format,
    scope,
    audience,
    forward_client_name,
    legacy_callback_url,
    json_web_key_set_id,
    identity_provider_connection_id,
    callback_base_url,
    grant_types,
    credential_owner
)
VALUES (
    @project_id,
    @organization_id,
    @remote_session_issuer_id,
    @client_id,
    @client_id_issued_at,
    @client_secret_expires_at,
    @token_endpoint_auth_method,
    @token_endpoint_auth_audience_format,
    sqlc.narg('scope')::text[],
    @audience,
    @forward_client_name,
    @legacy_callback_url,
    sqlc.narg('json_web_key_set_id'),
    sqlc.narg('identity_provider_connection_id'),
    sqlc.narg('callback_base_url'),
    sqlc.narg('grant_types')::text[],
    -- NULL creates a subject client, so callers that predate credential_owner
    -- need not name it. Allowed values are validated in application code.
    COALESCE(sqlc.narg('credential_owner')::text, 'subject')
)
RETURNING *;

-- name: UpdateRemoteSessionClientResourceDisplay :one
-- RFC 9728 display members of the one resource this client was registered
-- for; resource_identifier records which document they were read from.
UPDATE remote_session_clients
SET
    resource_identifier = @resource_identifier,
    resource_name = NULLIF(@resource_name::text, ''),
    resource_documentation = NULLIF(@resource_documentation::text, ''),
    resource_policy_uri = NULLIF(@resource_policy_uri::text, ''),
    resource_tos_uri = NULLIF(@resource_tos_uri::text, ''),
    updated_at = clock_timestamp()
WHERE id = @id
  AND (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND deleted IS FALSE
RETURNING *;

-- name: MarkRemoteSessionClientUpstreamRejected :execrows
-- Records that the issuer's token endpoint answered invalid_client for this
-- client_id. Idempotent: the first rejection's timestamp is kept so the value
-- dates the loss of the registration rather than the latest retry. Keyed on
-- the client_id the rejection was observed for, so a refresh that raced a
-- rotation cannot stamp the replacement. The row is not touched otherwise;
-- the next remote login confirms the rejection against the token endpoint and
-- re-registers when the issuer publishes a registration endpoint.
UPDATE remote_session_clients
SET upstream_rejected_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE id = @id
  AND client_id = @client_id
  AND deleted IS FALSE
  AND upstream_rejected_at IS NULL;

-- name: GetRemoteSessionClientForRotation :one
-- The client row plus the issuer endpoints a re-registration needs: the token
-- endpoint to probe and the registration endpoint to re-register at, both as
-- discovery last refreshed them on the issuer, and the issuer's transport
-- binding, since both of those endpoints are only reachable over the tunnel
-- when one is set, and the issuer's scope inputs for a client that stores no
-- scope. Not locked: the rotation talks to the issuer between this
-- read and its write, and the write compares the client_id it read here so a
-- concurrent rotation is detected rather than blocked. The ID comes from an
-- authorized client selection, not a caller-supplied issuer ID. Restrict the
-- joined issuer to that client's project and inherited organization/global
-- tiers; a stale or invalid binding must not expose another tenant's endpoints.
-- Resolve legacy project clients' organization through projects.
SELECT
    sqlc.embed(c),
    i.issuer                 AS issuer_url,
    i.token_endpoint         AS issuer_token_endpoint,
    i.registration_endpoint  AS issuer_registration_endpoint,
    i.updated_at             AS issuer_updated_at,
    i.project_id             AS issuer_project_id,
    i.organization_id        AS issuer_organization_id,
    i.tunneled_mcp_server_id AS issuer_tunneled_mcp_server_id,
    i.scopes_supported       AS issuer_scopes_supported,
    i.scope_override         AS issuer_scope_override,
    i.omit_scope_fallback    AS issuer_omit_scope_fallback
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @id
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
  AND (
    i.project_id = c.project_id
    OR (i.project_id IS NULL AND i.organization_id IS NULL)
    OR (i.project_id IS NULL AND i.organization_id = CASE
      WHEN c.project_id IS NULL THEN c.organization_id
      ELSE (SELECT p.organization_id FROM projects p WHERE p.id = c.project_id AND p.deleted IS FALSE)
    END)
  );

-- name: ClearRemoteSessionClientUpstreamRejected :execrows
-- The token endpoint authenticated the client (a probe, or a refresh that
-- succeeded), so the rejection that was recorded did not mean the
-- registration was lost. Keyed on the client_id that was authenticated, so a
-- stale result for a replaced client cannot clear a genuine new rejection.
UPDATE remote_session_clients
SET upstream_rejected_at = NULL,
    updated_at = clock_timestamp()
WHERE id = @id
  AND client_id = @client_id
  AND deleted IS FALSE
  AND upstream_rejected_at IS NOT NULL;

-- name: ReplaceRemoteSessionClientRegistration :one
-- Swaps the row onto a freshly registered upstream client in place, so the
-- issuer bindings, MCP server attachments, and key set links that reference
-- the row survive the rotation. The legacy callback flag is dropped because
-- re-registration always sends the canonical redirect URIs, and the upstream
-- rejection marker is cleared because the replacement is known to the issuer.
-- Compare-and-swap on the client_id and updated_at the caller read: a row
-- another rotation or an administrator's edit already moved is left alone and
-- reported as no rows. The expected issuer also proves the advisory lock the
-- caller holds still covers this client. CIMD-mode rows are
-- excluded: their client_id is the metadata document URL and is never
-- registered upstream. Managed rows are excluded: their registration belongs
-- to the identity provider connection.
UPDATE remote_session_clients
SET client_id = @client_id,
    client_id_issued_at = @client_id_issued_at,
    client_secret_expires_at = @client_secret_expires_at,
    token_endpoint_auth_method = @token_endpoint_auth_method,
    -- Grant evidence belongs to the old external registration, not this row ID.
    grant_types = NULL,
    legacy_callback_url = FALSE,
    upstream_rejected_at = NULL,
    updated_at = clock_timestamp()
WHERE id = @id
  AND client_id = @expected_client_id
  AND updated_at = @expected_updated_at
  AND remote_session_issuer_id = @expected_issuer_id
  AND project_id IS NOT DISTINCT FROM sqlc.narg('expected_project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('expected_organization_id')::text
  AND deleted IS FALSE
  AND client_id_metadata_uri IS NULL
  AND identity_provider_connection_id IS NULL
RETURNING *;

-- name: CheckRemoteSessionClientBindingForUserSessionIssuer :one
-- Tenant-scoped binding probe: does this user_session_issuer, in this
-- project, hold a live binding to this remote_session_client? The tenancy
-- predicate is a deliberate superset of
-- ListRemoteSessionClientsForUserSessionIssuer: project clients, org-level
-- clients of the project's org, plus tenantless platform-global clients,
-- which lifecycle actions must reach even though ListClients does not offer
-- them. Used to authorize lifecycle actions on a shared credential from any
-- bound surface without consulting the credential's provenance issuer.
SELECT EXISTS (
  SELECT 1
  FROM remote_session_clients AS c
  JOIN remote_session_issuers AS upstream ON upstream.id = c.remote_session_issuer_id AND NOT upstream.deleted
  JOIN user_session_issuers AS usi ON usi.id = @user_session_issuer_id
  WHERE c.id = @remote_session_client_id
    AND EXISTS (
    SELECT 1
    FROM mcp_server_remote_session_clients AS association
    JOIN mcp_servers AS placement ON placement.id = association.mcp_server_id
      AND placement.project_id = association.project_id AND NOT placement.deleted
    JOIN projects AS placement_project ON placement_project.id = placement.project_id
      AND placement_project.organization_id = association.organization_id AND NOT placement_project.deleted
    WHERE association.remote_session_client_id = c.id AND NOT association.deleted
      AND association.organization_id = @organization_id::text
      AND (placement.project_id = @project_id::uuid)
      AND (
        placement.user_session_issuer_id = usi.id
        OR EXISTS (
          SELECT 1 FROM meta_mcp_server_members AS membership
          JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
            AND gateway.project_id = membership.project_id AND gateway.organization_id = association.organization_id
            AND NOT gateway.deleted
          WHERE membership.mcp_server_id = placement.id AND membership.project_id = placement.project_id
            AND NOT membership.deleted AND gateway.user_session_issuer_id = usi.id
        )
        OR (usi.project_id IS NULL AND usi.organization_id = association.organization_id
          AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = association.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> usi.id
          ) AND NOT EXISTS (
            SELECT 1 FROM organization_features AS flag
            WHERE flag.organization_id = association.organization_id AND NOT flag.deleted
              AND flag.feature_name = 'organization_gateway_disabled'
          ))
      )
  )
    AND (upstream.project_id = @project_id::uuid OR (upstream.project_id IS NULL AND (upstream.organization_id IS NULL OR upstream.organization_id = @organization_id::text)))
    AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
    AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
    AND c.deleted IS FALSE
    AND usi.deleted IS FALSE
)::boolean AS bound;

-- name: LockRemoteSessionClientsForIssuerRetirement :many
-- Lock only registrations of grants minted under this issuer. Callback
-- publication locks the live source issuer before taking this client lock.
SELECT c.id
FROM remote_session_clients c
JOIN user_session_issuers issuer ON issuer.id = @user_session_issuer_id::uuid AND issuer.deleted
WHERE NOT c.deleted
  AND (issuer.project_id = @project_id::uuid OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text))
  AND (
    (c.project_id IS NOT NULL AND EXISTS (SELECT 1 FROM projects p WHERE p.id = c.project_id AND p.organization_id = @organization_id::text
      AND (issuer.project_id IS NULL OR issuer.project_id = p.id)))
    OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text))
  )
  AND EXISTS (
    SELECT 1 FROM remote_sessions s
    WHERE s.remote_session_client_id = c.id AND s.user_session_issuer_id = issuer.id AND NOT s.deleted
  )
ORDER BY c.id
FOR UPDATE OF c;

-- name: LockRemoteSessionClientForSessionWrite :one
-- Serialize callback publication with registration deletion and issuer grant
-- retirement. The callback already locked its live source issuer.
SELECT id FROM remote_session_clients
WHERE id = @id AND deleted IS FALSE
FOR UPDATE;

-- name: LockRegistrationForAttachmentPublication :one
-- Use the same client-first order as registration and issuer retirement.
-- A new attachment or re-consent cannot commit behind a completed delete.
SELECT id FROM remote_session_clients
WHERE id = @id AND deleted IS FALSE
FOR SHARE;

-- name: RetirePrincipalAttachmentsForDeletedIssuer :exec
-- Keep the compatibility parent row; retire only attachments issued on the
-- deleted surface or pinned to a source that can no longer authorize them.
UPDATE principal_remote_session_bindings b
SET revoked_at = clock_timestamp(), updated_at = clock_timestamp()
FROM user_session_issuers issuer
WHERE issuer.id = @user_session_issuer_id::uuid AND issuer.deleted
  AND b.organization_id = @organization_id::text AND b.revoked_at IS NULL
  AND (issuer.project_id = b.project_id OR (issuer.project_id IS NULL AND issuer.organization_id = b.organization_id))
  AND (b.user_session_issuer_id = issuer.id OR EXISTS (
    SELECT 1 FROM remote_sessions s
    WHERE s.id = b.remote_session_id AND s.remote_session_client_id = b.remote_session_client_id
      AND s.user_session_issuer_id = issuer.id
  ));

-- name: RetireOrphanedGrantsForDeletedIssuer :many
-- Only grants with the deleted issuer as persisted source are candidates.
-- A still-live downstream credential for the same subject, with its own
-- currently offered typed choice in this scope, keeps the shared grant live.
-- Attachments on other sources stay untouched. An attachment pinned to this
-- deleted source is no longer eligible under the attachment liveness checks.
UPDATE remote_sessions s
SET deleted_at = stamp.stamped_at,
    upstream_subject = NULL, upstream_email = NULL, upstream_display_name = NULL,
    identity_source = NULL, enrichment = NULL,
    last_validated_at = NULL, validation_status = NULL, validation_reason = NULL,
    ended_reason = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_reason ELSE NULLIF(@ended_reason::text, '') END,
    ended_at = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN stamp.stamped_at END
FROM user_session_issuers issuer, remote_session_clients c, (SELECT clock_timestamp() AS stamped_at) AS stamp
WHERE issuer.id = @user_session_issuer_id::uuid AND issuer.deleted
  AND (issuer.project_id = @project_id::uuid OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text))
  AND s.user_session_issuer_id = issuer.id AND s.deleted IS FALSE
  AND c.id = s.remote_session_client_id AND c.deleted IS FALSE
  AND (
    (c.project_id IS NOT NULL AND EXISTS (SELECT 1 FROM projects p WHERE p.id = c.project_id AND p.organization_id = @organization_id::text
      AND (issuer.project_id IS NULL OR issuer.project_id = p.id)))
    OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text))
  )
  -- Join from the subject's few live sessions; starting from selections scans the whole project per grant.
  AND NOT EXISTS (
    SELECT 1 FROM user_sessions downstream
    JOIN user_session_issuers survivor ON survivor.id = downstream.user_session_issuer_id AND survivor.deleted IS FALSE
    JOIN upstream_client_selections choice ON choice.credential_kind = 'user_session'
      AND choice.credential_id = COALESCE(downstream.credential_id, downstream.id) AND choice.deleted IS FALSE AND NOT choice.no_auth
    JOIN projects p ON p.id = choice.project_id AND p.organization_id = choice.organization_id AND p.deleted IS FALSE
    JOIN mcp_servers server ON server.id = choice.mcp_server_id AND server.project_id = p.id AND server.deleted IS FALSE
    JOIN mcp_server_auth_clients offer ON offer.mcp_server_id = server.id AND offer.project_id = p.id
      AND offer.organization_id = p.organization_id AND offer.auth_client_id = choice.auth_client_id AND offer.deleted IS FALSE
    JOIN mcp_auth_clients auth ON auth.id = offer.auth_client_id AND auth.organization_id = p.organization_id
      AND (auth.project_id IS NULL OR auth.project_id = p.id) AND auth.deleted IS FALSE AND auth.enabled
      AND auth.client_type = 'remote_session' AND auth.remote_session_client_id = s.remote_session_client_id
    JOIN remote_session_issuers provider ON provider.id = c.remote_session_issuer_id AND provider.deleted IS FALSE
      AND (provider.project_id = p.id OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = p.organization_id)))
    WHERE downstream.subject_urn = s.subject_urn AND downstream.deleted IS FALSE AND downstream.refresh_expires_at > now()
      AND (downstream.project_id IS NULL OR downstream.project_id = p.id)
      AND (survivor.project_id = p.id OR (survivor.project_id IS NULL AND survivor.organization_id = p.organization_id))
      AND p.organization_id = @organization_id::text AND (issuer.project_id IS NULL OR p.id = issuer.project_id)
      AND (c.project_id IS NULL OR c.project_id = p.id)
  )
RETURNING s.id, s.remote_session_client_id, s.organization_id, s.access_token_encrypted, s.access_token_org_encrypted, s.refresh_token_encrypted, s.refresh_token_org_encrypted;

-- name: ListServerProjectsOnClientIssuers :many
-- Derive issuer stamps only for servers with an actual registration association
-- or offer, not every server reachable from a compatibility parent row.
SELECT DISTINCT p.organization_id, s.project_id, s.user_session_issuer_id
FROM mcp_servers s
JOIN projects p ON p.id = s.project_id AND NOT p.deleted
WHERE NOT s.deleted AND s.user_session_issuer_id IS NOT NULL
  AND (sqlc.narg('organization_id')::text IS NULL OR p.organization_id = sqlc.narg('organization_id')::text)
  AND (
    EXISTS (
      SELECT 1 FROM mcp_server_remote_session_clients a
      WHERE a.mcp_server_id = s.id AND a.project_id = s.project_id AND a.organization_id = p.organization_id
        AND NOT a.deleted AND a.remote_session_client_id = @remote_session_client_id::uuid
    ) OR EXISTS (
      SELECT 1 FROM mcp_server_auth_clients offer
      JOIN mcp_auth_clients auth ON auth.id = offer.auth_client_id AND auth.organization_id = p.organization_id
      WHERE offer.mcp_server_id = s.id AND offer.project_id = s.project_id AND offer.organization_id = p.organization_id
        AND NOT offer.deleted AND NOT auth.deleted AND auth.remote_session_client_id = @remote_session_client_id::uuid
    )
  )
ORDER BY p.organization_id, s.project_id, s.user_session_issuer_id;

-- name: RetireOffersForDeletedRegistration :exec
-- A manual offer might have no server-registration mirror. Retire that offer
-- too, but never retire sibling offers using another registration.
UPDATE mcp_server_auth_clients offer
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
FROM mcp_auth_clients auth, remote_session_clients c, mcp_servers server, projects p
WHERE c.id = @id::uuid AND c.deleted AND auth.remote_session_client_id = c.id
  AND server.id = offer.mcp_server_id AND server.project_id = offer.project_id AND NOT server.deleted
  AND p.id = offer.project_id AND p.organization_id = offer.organization_id AND NOT p.deleted
  AND auth.id = offer.auth_client_id AND auth.organization_id = offer.organization_id
  AND (sqlc.narg('organization_id')::text IS NULL OR offer.organization_id = sqlc.narg('organization_id')::text)
  AND NOT offer.deleted
  AND (sqlc.narg('project_id')::uuid IS NULL OR c.project_id = sqlc.narg('project_id')::uuid)
  AND (
    (sqlc.narg('organization_id')::text IS NULL AND c.project_id IS NULL AND c.organization_id IS NULL)
    OR (sqlc.narg('organization_id')::text IS NOT NULL AND (
      (c.project_id IS NULL AND c.organization_id = sqlc.narg('organization_id')::text)
      OR EXISTS (SELECT 1 FROM projects owner WHERE owner.id = c.project_id AND owner.organization_id = sqlc.narg('organization_id')::text)
    ))
  );

-- name: RetirePrincipalAttachmentsForDeletedRegistration :exec
-- A true registration deletion retires all pinned attachments. Do not
-- remove the compatibility parents: that would physically delete the rows.
UPDATE principal_remote_session_bindings b
SET revoked_at = clock_timestamp(), updated_at = clock_timestamp()
FROM remote_session_clients c
WHERE c.id = @id::uuid AND c.deleted AND b.remote_session_client_id = c.id AND b.revoked_at IS NULL
  AND (sqlc.narg('organization_id')::text IS NULL OR b.organization_id = sqlc.narg('organization_id')::text)
  AND (sqlc.narg('project_id')::uuid IS NULL OR c.project_id = sqlc.narg('project_id')::uuid)
  AND (
    (sqlc.narg('organization_id')::text IS NULL AND c.project_id IS NULL AND c.organization_id IS NULL)
    OR (sqlc.narg('organization_id')::text IS NOT NULL AND (
      (c.project_id IS NULL AND c.organization_id = sqlc.narg('organization_id')::text)
      OR EXISTS (SELECT 1 FROM projects owner WHERE owner.id = c.project_id AND owner.organization_id = sqlc.narg('organization_id')::text)
    ))
  );

-- name: GetRemoteSessionClientForClientMetadataDocument :one
-- Public CIMD document endpoint lookup. Intentionally NOT project-scoped: the
-- endpoint is unauthenticated and addresses clients by their globally unique
-- primary key, and the served document exposes only the client identity Speakeasy
-- already sends the upstream AS as client_id (CIMD rows never carry a secret).
-- Mirrors GetRemoteSessionClientWithIssuerByID's id-only justification. A NULL
-- client_id_metadata_uri (non-CIMD client) yields no row, so the handler 404s.
SELECT
    c.id,
    c.client_id_metadata_uri,
    c.grant_types,
    COALESCE(c.token_endpoint_auth_method, 'none')::text AS token_endpoint_auth_method,
    CASE WHEN s.id IS NULL THEN false ELSE true END AS has_json_web_key_set,
    c.scope,
    c.callback_base_url
FROM remote_session_clients AS c
LEFT JOIN json_web_key_sets AS s
  ON s.organization_id = c.organization_id
 AND s.id = c.json_web_key_set_id
 AND s.deleted IS FALSE
WHERE c.id = @id
  AND c.client_id_metadata_uri IS NOT NULL
  AND c.deleted IS FALSE;

-- name: GetRemoteSessionClientJsonWebKeySetDocument :one
-- Public client JWKS endpoint lookup. Intentionally NOT project-scoped or
-- entitlement-gated: a counterparty may depend on this unauthenticated URL to
-- verify client assertions after the organization that configured it loses
-- management access. The globally unique client primary key is the public
-- address. A missing/deleted client or missing/deleted attached set yields no
-- row, while an attached set with no keys yields {"keys":[]}.
--
-- Every live key is publishable. Pending keys must be visible before they
-- become active, active keys verify new assertions, and retired keys remain
-- visible for assertions minted before rotation. Revoked keys are always
-- soft-deleted and therefore excluded. Ordering by immutable key id keeps the
-- serialized document and its HTTP ETag stable between lifecycle changes.
-- managed selects the shorter freshness window.
SELECT jsonb_build_object(
    'keys',
    COALESCE(
        jsonb_agg(k.public_jwk ORDER BY k.id) FILTER (WHERE k.id IS NOT NULL),
        '[]'::jsonb
    )
) AS document,
(c.identity_provider_connection_id IS NOT NULL)::boolean AS managed
FROM remote_session_clients AS c
JOIN json_web_key_sets AS s
  ON s.organization_id = c.organization_id
 AND s.id = c.json_web_key_set_id
 AND s.deleted IS FALSE
LEFT JOIN json_web_keys AS k
  ON k.organization_id = s.organization_id
 AND k.json_web_key_set_id = s.id
 AND k.state IN ('pending', 'active', 'retired')
 AND k.deleted IS FALSE
WHERE c.id = @id
  AND c.deleted IS FALSE
GROUP BY c.id, c.identity_provider_connection_id;

-- name: GetLocalFixtureOrganizationRemoteSessionClient :one
-- The local Platform MCP fixture owns at most one organization-scoped public
-- client for its global issuer. Project-owned and global clients are excluded.
SELECT *
FROM remote_session_clients
WHERE organization_id = @organization_id
  AND remote_session_issuer_id = @remote_session_issuer_id
  AND project_id IS NULL
  AND deleted IS FALSE;

-- name: ListVisibleRemoteSessionClientPlacementIssuers :many
-- The caller must first authorize access to the registration.
-- An empty project is only used for organization-scoped rotation auditing.
SELECT DISTINCT usi.id
FROM mcp_server_remote_session_clients AS link
JOIN mcp_servers AS associated ON associated.id = link.mcp_server_id
  AND associated.project_id = link.project_id AND NOT associated.deleted
JOIN projects AS associated_project ON associated_project.id = associated.project_id
  AND associated_project.organization_id = link.organization_id AND NOT associated_project.deleted
JOIN user_session_issuers AS usi ON usi.id = associated.user_session_issuer_id AND NOT usi.deleted
WHERE link.remote_session_client_id = @remote_session_client_id::uuid AND NOT link.deleted
  AND link.organization_id = @organization_id::text
  AND (usi.project_id = associated_project.id OR (usi.project_id IS NULL AND usi.organization_id = associated_project.organization_id))
  AND (@project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR usi.project_id IS NULL OR usi.project_id = @project_id::uuid)
ORDER BY usi.id;

-- name: GetRemoteSessionClientByID :one
SELECT
    sqlc.embed(c),
    i.tunneled_mcp_server_id,
    (
        SELECT COALESCE(array_agg(DISTINCT usi.id ORDER BY usi.id), '{}'::uuid[])
        FROM mcp_server_remote_session_clients AS link
        JOIN mcp_servers AS associated ON associated.id = link.mcp_server_id
          AND associated.project_id = link.project_id AND NOT associated.deleted
        JOIN projects AS associated_project ON associated_project.id = associated.project_id
          AND associated_project.organization_id = link.organization_id AND NOT associated_project.deleted
        JOIN user_session_issuers AS usi ON usi.id = associated.user_session_issuer_id AND NOT usi.deleted
        WHERE link.remote_session_client_id = c.id AND NOT link.deleted
          AND link.organization_id = @organization_id::text
          AND (usi.project_id = associated_project.id OR (usi.project_id IS NULL AND usi.organization_id = associated_project.organization_id))
          AND (usi.project_id IS NULL OR usi.project_id = @project_id::uuid)
    )::uuid[] AS user_session_issuer_ids
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @id
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND c.organization_id = @organization_id))
  AND c.deleted IS FALSE;

-- name: LockRemoteSessionClientTemplate :one
-- Reads the client a new client is created from, holding it against a
-- concurrent secret rotation, re-registration or rejection until the copy
-- commits. FOR SHARE lets other copies and foreign-key checks proceed. Same
-- visibility as GetRemoteSessionClientByID.
SELECT c.*
FROM remote_session_clients AS c
WHERE c.id = @id
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND c.organization_id = @organization_id))
  AND c.deleted IS FALSE
FOR SHARE;

-- name: GetUserSessionIssuerForProject :one
SELECT id, project_id
FROM user_session_issuers
WHERE id = @id
  AND (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND deleted IS FALSE;

-- name: LockLiveUserSessionIssuerForRemoteSessionWrite :one
-- Lock the live source before the registration. FOR SHARE conflicts with
-- issuer retirement's FOR NO KEY UPDATE, so even the first grant cannot
-- publish behind retirement's provenance scan. The waiter rechecks liveness.
SELECT id
FROM user_session_issuers
WHERE id = @id
  AND (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND deleted IS FALSE
FOR SHARE;

-- name: LockOrganizationForRemoteSessionWrite :one
-- Lock the organization row before storing a remote session grant. FOR SHARE
-- conflicts with serving-state updates so a grant cannot commit for an
-- unserved organization.
SELECT id, whitelisted, disabled_at
FROM organization_metadata
WHERE id = @id
FOR SHARE;

-- name: ListRemoteSessionClientsByProjectID :many
SELECT
    sqlc.embed(c),
    (
        SELECT COALESCE(array_agg(DISTINCT usi.id ORDER BY usi.id), '{}'::uuid[])
        FROM mcp_server_remote_session_clients AS link
        JOIN mcp_servers AS associated ON associated.id = link.mcp_server_id
          AND associated.project_id = link.project_id AND NOT associated.deleted
        JOIN projects AS associated_project ON associated_project.id = associated.project_id
          AND associated_project.organization_id = link.organization_id AND NOT associated_project.deleted
        JOIN user_session_issuers AS usi ON usi.id = associated.user_session_issuer_id AND NOT usi.deleted
        WHERE link.remote_session_client_id = c.id AND NOT link.deleted
          AND link.organization_id = @organization_id::text
          AND (usi.project_id = associated_project.id OR (usi.project_id IS NULL AND usi.organization_id = associated_project.organization_id))
          AND (usi.project_id IS NULL OR usi.project_id = @project_id::uuid)
    )::uuid[] AS user_session_issuer_ids
FROM remote_session_clients AS c
WHERE (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND c.organization_id = @organization_id))
  AND c.deleted IS FALSE
  AND (sqlc.narg('remote_session_issuer_id')::uuid IS NULL OR c.remote_session_issuer_id = sqlc.narg('remote_session_issuer_id')::uuid)
  AND (sqlc.narg('cursor')::uuid IS NULL OR c.id < sqlc.narg('cursor')::uuid)
ORDER BY c.id DESC
LIMIT sqlc.arg('limit_value');

-- name: ListRemoteSessionClientsByProjectIDForUserSessionIssuer :many
-- Filters registrations by live direct, gateway-member or organization gateway
-- placements on the given sign-in.
-- Includes both the project's own clients and organization-level clients
-- (project_id NULL) belonging to the project's org.
SELECT
    sqlc.embed(c),
    (
        SELECT COALESCE(array_agg(DISTINCT usi.id ORDER BY usi.id), '{}'::uuid[])
        FROM mcp_server_remote_session_clients AS link
        JOIN mcp_servers AS associated ON associated.id = link.mcp_server_id
          AND associated.project_id = link.project_id AND NOT associated.deleted
        JOIN projects AS associated_project ON associated_project.id = associated.project_id
          AND associated_project.organization_id = link.organization_id AND NOT associated_project.deleted
        JOIN user_session_issuers AS usi ON usi.id = associated.user_session_issuer_id AND NOT usi.deleted
        WHERE link.remote_session_client_id = c.id AND NOT link.deleted
          AND link.organization_id = @organization_id::text
          AND (usi.project_id = associated_project.id OR (usi.project_id IS NULL AND usi.organization_id = associated_project.organization_id))
          AND (usi.project_id IS NULL OR usi.project_id = @project_id::uuid)
    )::uuid[] AS user_session_issuer_ids
FROM remote_session_clients AS c
JOIN remote_session_issuers AS upstream ON upstream.id = c.remote_session_issuer_id AND NOT upstream.deleted
  AND (upstream.project_id = @project_id::uuid OR (upstream.project_id IS NULL AND (upstream.organization_id IS NULL OR upstream.organization_id = @organization_id::text)))
WHERE (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND c.organization_id = @organization_id))
  AND EXISTS (
    SELECT 1
    FROM user_session_issuers AS usi
    JOIN mcp_server_remote_session_clients AS association ON association.remote_session_client_id = c.id
    JOIN mcp_servers AS placement ON placement.id = association.mcp_server_id
      AND placement.project_id = association.project_id AND NOT placement.deleted
    JOIN projects AS placement_project ON placement_project.id = placement.project_id
      AND placement_project.organization_id = association.organization_id AND NOT placement_project.deleted
    WHERE usi.id = @user_session_issuer_id::uuid AND NOT usi.deleted
      AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
      AND NOT association.deleted
      AND association.organization_id = @organization_id::text
      AND (placement.project_id = @project_id::uuid)
      AND (
        placement.user_session_issuer_id = usi.id
        OR EXISTS (
          SELECT 1 FROM meta_mcp_server_members AS membership
          JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
            AND gateway.project_id = membership.project_id AND gateway.organization_id = association.organization_id
            AND NOT gateway.deleted
          WHERE membership.mcp_server_id = placement.id AND membership.project_id = placement.project_id
            AND NOT membership.deleted AND gateway.user_session_issuer_id = usi.id
        )
        OR (usi.project_id IS NULL AND usi.organization_id = association.organization_id
          AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = association.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> usi.id
          ) AND NOT EXISTS (
            SELECT 1 FROM organization_features AS flag
            WHERE flag.organization_id = association.organization_id AND NOT flag.deleted
              AND flag.feature_name = 'organization_gateway_disabled'
          ))
      )
  )
  AND c.deleted IS FALSE
  AND (sqlc.narg('remote_session_issuer_id')::uuid IS NULL OR c.remote_session_issuer_id = sqlc.narg('remote_session_issuer_id')::uuid)
  AND (sqlc.narg('cursor')::uuid IS NULL OR c.id < sqlc.narg('cursor')::uuid)
ORDER BY c.id DESC
LIMIT sqlc.arg('limit_value');

-- name: UpdateRemoteSessionClient :one
-- A corrected client_id also clears the upstream rejection marker: the
-- rejection may have been the old value, and a client whose refreshes succeed
-- again should not stay flagged for re-registration. A corrected client_id is
-- a new registration as far as the issuer is concerned, so it drops the old
-- one's grant evidence and issue time. A replaced secret is written by
-- clientsecrets.Secrets in the same transaction, which clears the marker too.
UPDATE remote_session_clients
SET
    client_id = COALESCE(sqlc.narg('client_id'), client_id),
    client_id_issued_at = CASE
        WHEN sqlc.narg('client_id')::text IS DISTINCT FROM client_id AND sqlc.narg('client_id')::text IS NOT NULL THEN clock_timestamp()
        ELSE client_id_issued_at
    END,
    grant_types = CASE
        WHEN sqlc.narg('client_id')::text IS DISTINCT FROM client_id AND sqlc.narg('client_id')::text IS NOT NULL THEN NULL
        ELSE grant_types
    END,
    display_name = CASE
        WHEN sqlc.narg('display_name')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('display_name'), display_name)
    END,
    upstream_rejected_at = CASE
        WHEN sqlc.narg('client_id')::text IS DISTINCT FROM client_id AND sqlc.narg('client_id')::text IS NOT NULL THEN NULL
        ELSE upstream_rejected_at
    END,
    token_endpoint_auth_method = COALESCE(sqlc.narg('token_endpoint_auth_method'), token_endpoint_auth_method),
    token_endpoint_auth_audience_format = COALESCE(sqlc.narg('token_endpoint_auth_audience_format'), token_endpoint_auth_audience_format),
    scope = COALESCE(sqlc.narg('scope')::text[], scope),
    audience = CASE
        WHEN sqlc.narg('audience')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('audience'), audience)
    END,
    legacy_callback_url = COALESCE(sqlc.narg('legacy_callback_url'), legacy_callback_url),
    forward_client_name = COALESCE(sqlc.narg('forward_client_name'), forward_client_name),
    -- NULL leaves a limit unchanged and 0 removes it.
    session_inactivity_timeout_seconds = CASE
        WHEN sqlc.narg('session_inactivity_timeout_seconds')::integer IS NULL THEN session_inactivity_timeout_seconds
        WHEN sqlc.narg('session_inactivity_timeout_seconds')::integer = 0 THEN NULL
        ELSE sqlc.narg('session_inactivity_timeout_seconds')::integer
    END,
    session_maximum_duration_seconds = CASE
        WHEN sqlc.narg('session_maximum_duration_seconds')::integer IS NULL THEN session_maximum_duration_seconds
        WHEN sqlc.narg('session_maximum_duration_seconds')::integer = 0 THEN NULL
        ELSE sqlc.narg('session_maximum_duration_seconds')::integer
    END,
    updated_at = clock_timestamp()
WHERE id = @id AND project_id = @project_id AND deleted IS FALSE
RETURNING *;

-- name: GetTunneledMcpServerBinding :one
-- Validates an issuer tunnel binding at create/update time: the tunnel must
-- exist, be active, and live in the same project and organization as the issuer.
SELECT t.id, t.project_id, t.name
FROM tunneled_mcp_servers AS t
JOIN projects AS p ON p.id = t.project_id
WHERE t.id = @id
  AND t.project_id = @project_id
  AND p.organization_id = @organization_id
  AND t.status <> 'revoked'
  AND t.deleted IS FALSE
  AND p.deleted IS FALSE;

-- name: GetProjectOwnedRegistrationForDelete :one
-- An ownership precheck before discovering delete writer scope. The live row
-- is rechecked by the project-scoped writer lock before mutation.
SELECT c.id FROM remote_session_clients c
JOIN projects p ON p.id = c.project_id AND p.organization_id = @organization_id::text AND NOT p.deleted
WHERE c.id = @id::uuid AND c.project_id = @project_id::uuid AND NOT c.deleted;

-- Serializes the two halves of the private_key_jwt coupling, which live in
-- different handlers and each read a column the other writes. Under READ
-- COMMITTED both can pass against the same starting row and commit, landing
-- token_endpoint_auth_method = private_key_jwt with a NULL json_web_key_set_id,
-- the row both rules exist to prevent. Every handler evaluating either rule
-- takes this lock first. The key set lock does not cover it: that one guards
-- attach against set deletion, not method against link.
--
-- Lock order is client, then set. DeleteSet takes the set lock and reads
-- clients unlocked, so there is no cycle.
--
-- Tenancy-scoped rather than by id alone, so a caller cannot lock another
-- tenant's client for a transaction before the ownership check rejects them.
-- name: LockRemoteSessionClientForAuthMethodWrite :one
SELECT id
FROM remote_session_clients
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE
FOR UPDATE;

-- The organization-surface counterpart of
-- LockRemoteSessionClientForAuthMethodWrite. Reachability mirrors
-- GetOrganizationRemoteSessionClientByID (the issuer's organization or the
-- client's own), so the lock covers exactly the rows that surface can mutate.
-- FOR UPDATE OF c leaves the issuer row unlocked; only the client is written.
-- name: LockOrganizationRemoteSessionClientForAuthMethodWrite :one
SELECT c.id
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @id
  AND (i.organization_id = @organization_id OR c.organization_id = @organization_id)
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
FOR UPDATE OF c;

-- Holds the key set while a client attaches to it, against DeleteSet's
-- FOR UPDATE on the same row. Without it, attach-sees-live-set racing
-- delete-sees-no-references lets both commit and strands a client on a deleted
-- set; the foreign key misses it because `deleted` is generated. FOR SHARE, not
-- FOR UPDATE, so concurrent attaches to one set still work, mirroring the
-- pairing externalkeys uses a layer down.
--
-- project_id IS NULL matches LockJsonWebKeySetForKeyWrite: sets are
-- organization-tier only.
-- name: LockJsonWebKeySetForClientAttach :one
SELECT json_web_key_sets.id, json_web_key_sets.identity_provider_connection_id
FROM json_web_key_sets
WHERE json_web_key_sets.id = @id
  AND json_web_key_sets.organization_id = @organization_id
  AND json_web_key_sets.project_id IS NULL
  AND NOT is_internal_session_issuer_key_set(json_web_key_sets.organization_id, json_web_key_sets.id)
  AND json_web_key_sets.deleted IS FALSE
FOR SHARE OF json_web_key_sets;

-- Sets or clears a project-tier client's key set; a NULL target is the detach.
-- Unconditional assignment rather than the COALESCE patches
-- UpdateRemoteSessionClient uses, which is why the link has its own methods.
--
-- project_id alone, matching UpdateRemoteSessionClient: an organization-level
-- client is not mutable from the project surface. organization_id is matched
-- too as a backstop, since the composite foreign key is MATCH SIMPLE and skips
-- its check on a NULL one.
-- name: SetRemoteSessionClientJsonWebKeySet :one
UPDATE remote_session_clients
SET
    json_web_key_set_id = sqlc.narg('json_web_key_set_id')::uuid,
    updated_at = clock_timestamp()
WHERE id = @id
  AND project_id = @project_id
  AND organization_id = @organization_id
  AND deleted IS FALSE
RETURNING *;

-- The organization-surface counterpart of SetRemoteSessionClientJsonWebKeySet.
-- See the ORG REACHABILITY note on ListOrganizationRemoteSessionClientsByIssuerID.
--
-- This one requires c.organization_id = @organization_id outright, where the
-- sibling UpdateOrganizationRemoteSessionClient also admits a client reachable
-- only through its issuer's organization. That arm exists for clients whose own
-- organization_id was never backfilled, and those rows cannot hold a set at all:
-- remote_session_clients_json_web_key_set_id_check requires a non-NULL
-- organization_id whenever json_web_key_set_id is set. The handler turns them
-- into an explicit refusal rather than letting the CHECK surface as a 500.
-- name: SetOrganizationRemoteSessionClientJsonWebKeySet :one
UPDATE remote_session_clients AS c
SET
    json_web_key_set_id = sqlc.narg('json_web_key_set_id')::uuid,
    updated_at = clock_timestamp()
FROM remote_session_issuers AS i
WHERE c.id = @id
  AND c.remote_session_issuer_id = i.id
  AND c.organization_id = @organization_id
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
RETURNING c.*;

-- name: CreateRemoteSessionClientCIMD :one
-- Create a client directly in Client ID Metadata Document (CIMD) mode. The
-- createCimd handler generates the row id and the document URL up front, so
-- client_id and client_id_metadata_uri are both set to that URL in a single
-- INSERT (kept equal by the remote_session_clients_client_id_metadata_uri_check
-- constraint). The row carries no secret and token_endpoint_auth_method is none.
INSERT INTO remote_session_clients (
    id,
    project_id,
    organization_id,
    remote_session_issuer_id,
    client_id,
    client_id_metadata_uri,
    client_id_issued_at,
    token_endpoint_auth_method,
    scope,
    audience,
    forward_client_name,
    callback_base_url
)
VALUES (
    @id,
    @project_id,
    @organization_id,
    @remote_session_issuer_id,
    @client_id_metadata_uri,
    @client_id_metadata_uri,
    @client_id_issued_at,
    'none',
    sqlc.narg('scope')::text[],
    @audience,
    @forward_client_name,
    sqlc.narg('callback_base_url')
)
RETURNING *;

-- name: SetDuplicatedCIMDRemoteSessionClientAuthentication :one
-- Gives a duplicated client metadata document client the authentication
-- settings of the client it copies. CreateRemoteSessionClientCIMD always
-- creates a public client, while a document client may sign private_key_jwt
-- assertions with a key set, which its document then publishes. Scoped to the
-- caller's organization like the other organization-surface client writes, and
-- matches only a document client.
UPDATE remote_session_clients
SET
    token_endpoint_auth_method = @token_endpoint_auth_method,
    token_endpoint_auth_audience_format = @token_endpoint_auth_audience_format,
    json_web_key_set_id = sqlc.narg('json_web_key_set_id')::uuid,
    grant_types = sqlc.narg('grant_types')::text[],
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND client_id_metadata_uri IS NOT NULL
  AND deleted IS FALSE
RETURNING *;

-- name: SetDuplicatedRemoteSessionClientSessionLimits :one
-- Gives a duplicated client the session inactivity timeout and maximum
-- duration of the client it copies; both create paths leave them unset.
-- Scoped to the caller's organization like the other organization-surface
-- client writes.
UPDATE remote_session_clients
SET
    session_inactivity_timeout_seconds = sqlc.narg('session_inactivity_timeout_seconds')::integer,
    session_maximum_duration_seconds = sqlc.narg('session_maximum_duration_seconds')::integer,
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
RETURNING *;

-- name: DeleteRemoteSessionClient :one
UPDATE remote_session_clients
SET deleted_at = clock_timestamp()
WHERE id = @id AND project_id = @project_id AND deleted IS FALSE
RETURNING *;

-- name: SoftDeleteRemoteSessionsByClientID :many
-- Returns the stored credentials of every session it tombstones.
UPDATE remote_sessions
SET deleted_at = stamp.stamped_at,
    -- Tombstones keep credentials for upstream revocation but no identity.
    upstream_subject = NULL,
    upstream_email = NULL,
    upstream_display_name = NULL,
    identity_source = NULL,
    enrichment = NULL,
    -- The credential is gone, so nothing it was observed doing survives it.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = CASE WHEN ended_reason IS NOT NULL AND ended_at >= COALESCE(authorized_at, created_at) THEN ended_reason ELSE NULLIF(@ended_reason::text, '') END,
    ended_at = CASE WHEN ended_reason IS NOT NULL AND ended_at >= COALESCE(authorized_at, created_at) THEN ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN stamp.stamped_at END
FROM (SELECT clock_timestamp() AS stamped_at) AS stamp
WHERE remote_session_client_id = @remote_session_client_id AND deleted IS FALSE
RETURNING id, remote_session_client_id, organization_id, access_token_encrypted, access_token_org_encrypted, refresh_token_encrypted, refresh_token_org_encrypted;

-- name: LockLiveRemoteSessionDeadlinesForClient :many
-- Locks every live grant of the client, in id order, and returns what its
-- deadlines are computed from. A limit change and the stored-deadlines
-- backfill run it with the client row already locked, then decide in
-- application code which grants to retire and what to store for the rest
-- (see sessiondeadlines). NOWAIT: when another writer holds any of the
-- grants the statement fails at once, and sessiondeadlines.Lock rolls back to
-- a savepoint, releasing the grants it did take, and tries again. A deadline
-- writer therefore never waits for one grant while holding another, so it
-- cannot deadlock with a flow that locks the same grants in another order.
SELECT id, authorized_at, created_at, last_used_at, session_expires_at, session_idle_expires_at
FROM remote_sessions
WHERE remote_session_client_id = @remote_session_client_id
  AND deleted IS FALSE
ORDER BY id
FOR UPDATE NOWAIT;

-- name: RetireRemoteSessionsByID :many
-- Tombstones the client's listed live grants that a limit change found
-- expired, recording for each the deadline that ended it. The caller holds
-- the client row and the grants. Returns the stored credentials for upstream
-- revocation.
UPDATE remote_sessions AS s
SET deleted_at = clock_timestamp(),
    -- Tombstones keep credentials for upstream revocation but no identity.
    upstream_subject = NULL,
    upstream_email = NULL,
    upstream_display_name = NULL,
    identity_source = NULL,
    enrichment = NULL,
    -- The credential is gone, so nothing it was observed doing survives it.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_reason ELSE NULLIF(@ended_reason::text, '') END,
    ended_at = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN expired.ended_at END
FROM (SELECT unnest(@ids::uuid[]) AS id, unnest(@ended_ats::timestamptz[]) AS ended_at) AS expired
WHERE s.id = expired.id
  AND s.remote_session_client_id = @remote_session_client_id
  AND s.deleted IS FALSE
RETURNING s.id, s.subject_urn, s.remote_session_client_id, s.organization_id, s.access_token_encrypted, s.access_token_org_encrypted, s.refresh_token_encrypted, s.refresh_token_org_encrypted;

-- name: GetRemoteSessionClientLimits :one
-- The client's session limits as this transaction sees them. Callers that
-- store deadlines from them hold the client row lock.
SELECT session_inactivity_timeout_seconds, session_maximum_duration_seconds
FROM remote_session_clients
WHERE id = @id;

-- name: SetRemoteSessionDeadlines :exec
-- Stores one live grant's deadlines, as sessiondeadlines computed them. The
-- caller holds the client row and the grant.
UPDATE remote_sessions
SET session_expires_at = sqlc.narg('session_expires_at')::timestamptz,
    session_idle_expires_at = sqlc.narg('session_idle_expires_at')::timestamptz
WHERE id = @id
  AND remote_session_client_id = @remote_session_client_id
  AND deleted IS FALSE;

-- name: RemoteSessionDeadlineClock :one
-- The database clock the egress checks compare deadlines with.
SELECT clock_timestamp()::timestamptz AS now;

-- name: CountActiveRemoteSessionsByClientID :one
SELECT COUNT(*)
FROM remote_sessions
WHERE remote_session_client_id = @remote_session_client_id AND deleted IS FALSE;

-- name: SoftDeleteRemoteSessionConsentedInOtherOrganization :execrows
-- Before a re-consent, tombstones the subject's live grant for the client when
-- it was consented through a sign-in of another organization, so the
-- re-consent inserts a fresh row recording the new organization instead of
-- updating the old row's provenance in place. The sign-in's organization is
-- its own, or its project's; a deleted sign-in still names it.
UPDATE remote_sessions AS s
SET deleted_at = clock_timestamp(),
    -- The credentials are not revoked upstream: the re-consent replaces this
    -- user's grant at the same upstream, and revoking the old token there can
    -- revoke the new consent too. No identity is kept.
    upstream_subject = NULL,
    upstream_email = NULL,
    upstream_display_name = NULL,
    identity_source = NULL,
    enrichment = NULL,
    -- The credential is gone, so nothing it was observed doing survives it.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    -- Records no reason of its own; drops one left from an earlier authorization.
    ended_reason = CASE WHEN s.ended_at < COALESCE(s.authorized_at, s.created_at) THEN NULL ELSE s.ended_reason END,
    ended_at = CASE WHEN s.ended_at < COALESCE(s.authorized_at, s.created_at) THEN NULL ELSE s.ended_at END
FROM user_session_issuers AS stored
LEFT JOIN projects AS stored_project ON stored_project.id = stored.project_id,
     remote_session_clients AS c
LEFT JOIN projects AS client_project ON client_project.id = c.project_id
WHERE s.subject_urn = @subject_urn
  AND s.remote_session_client_id = @remote_session_client_id
  AND s.deleted IS FALSE
  AND stored.id = s.user_session_issuer_id
  AND COALESCE(stored_project.organization_id, stored.organization_id) IS DISTINCT FROM @organization_id::text
  -- The client must be within the re-consenting organization's reach.
  AND c.id = s.remote_session_client_id
  AND (client_project.organization_id = @organization_id::text OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)));

-- name: GetRemoteSessionClientSessionOrganization :one
-- The organization a session under the client is stored with, resolved as
-- UpsertRemoteSessionGrant resolves it: the client's project's organization
-- first, then the client's own. No rows means a session under the client has
-- no organization and stays on the platform key.
SELECT org.id
FROM remote_session_clients AS client
LEFT JOIN projects AS project ON project.id = client.project_id
JOIN organization_metadata AS org ON org.id = COALESCE(project.organization_id, client.organization_id)
WHERE client.id = @remote_session_client_id;

-- name: UpsertRemoteSessionGrant :one
-- Used by /mcp/remote_login_callback to materialise a fresh authorization for the
-- remote_session for a (subject, client) pair. It stores no tokens: the
-- caller stores them with SetRemoteSessionTokens in the same transaction,
-- which also replaces the tokens of a row this updates. Conflict target matches the
-- partial unique index on (subject_urn, remote_session_client_id) WHERE
-- deleted IS FALSE; on conflict advance the grant generation and replace the
-- grant's metadata. Attachments keep this source row and read its current
-- credentials. Token refresh uses UpdateRefreshedRemoteSessionIfUnchanged and
-- never advances this generation. A
-- soft-deleted row falls outside the partial index, so a re-auth after
-- revocation inserts a fresh active row alongside the tombstone.
-- organization_id is the client's organization, through its project first,
-- never the sign-in's: the issuer only records where the grant was made.
-- Joining organization_metadata leaves it NULL rather than failing the
-- sign-in when a project names an organization with no metadata row.
-- The grant's stored deadlines start at its authorization time, from the
-- client's session limits at that moment; token refresh never moves them.
-- The client row is share-locked so a concurrent limit change either commits
-- first, and its limits are read here, or waits for this grant and then
-- recomputes it.
WITH grant_clock AS (
    SELECT clock_timestamp() AS authorized_at
),
client_limits AS (
    SELECT session_inactivity_timeout_seconds, session_maximum_duration_seconds
    FROM remote_session_clients
    WHERE id = @remote_session_client_id
    FOR SHARE
),
deadlines AS (
    SELECT g.authorized_at,
        g.authorized_at + c.session_maximum_duration_seconds * interval '1 second' AS session_expires_at,
        CASE WHEN c.session_inactivity_timeout_seconds IS NOT NULL THEN
            LEAST(g.authorized_at + GREATEST(c.session_inactivity_timeout_seconds, 3600) * interval '1 second',
                  g.authorized_at + c.session_maximum_duration_seconds * interval '1 second')
        END AS session_idle_expires_at
    FROM grant_clock AS g
    LEFT JOIN client_limits AS c ON TRUE
)
INSERT INTO remote_sessions (
    subject_urn,
    user_session_issuer_id,
    remote_session_client_id,
    organization_id,
    authorized_at,
    session_expires_at,
    session_idle_expires_at,
    access_expires_at,
    authorization_expires_at,
    refresh_expires_at,
    scopes,
    resource,
    auto_refresh,
    upstream_subject,
    upstream_email,
    upstream_display_name,
    identity_source,
    enrichment
)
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
    ),
    (SELECT authorized_at FROM deadlines),
    (SELECT session_expires_at FROM deadlines),
    (SELECT session_idle_expires_at FROM deadlines),
    @access_expires_at,
    @authorization_expires_at,
    @refresh_expires_at,
    @scopes,
    @resource,
    -- auto_refresh is no longer read; new rows get TRUE until it is dropped.
    TRUE,
    @upstream_subject,
    @upstream_email,
    @upstream_display_name,
    @identity_source,
    @enrichment
)
ON CONFLICT (subject_urn, remote_session_client_id) WHERE deleted IS FALSE
DO UPDATE SET
    grant_generation = remote_sessions.grant_generation + 1,
    -- Same client, so the same organization; this fills rows written before
    -- the column existed.
    organization_id = EXCLUDED.organization_id,
    authorized_at = EXCLUDED.authorized_at,
    session_expires_at = EXCLUDED.session_expires_at,
    session_idle_expires_at = EXCLUDED.session_idle_expires_at,
    last_used_at = NULL,
    access_expires_at = EXCLUDED.access_expires_at,
    authorization_expires_at = EXCLUDED.authorization_expires_at,
    refresh_expires_at = EXCLUDED.refresh_expires_at,
    scopes = EXCLUDED.scopes,
    resource = EXCLUDED.resource,
    -- A new grant replaces the identity wholesale and resets observed validity.
    upstream_subject = EXCLUDED.upstream_subject,
    upstream_email = EXCLUDED.upstream_email,
    upstream_display_name = EXCLUDED.upstream_display_name,
    identity_source = EXCLUDED.identity_source,
    enrichment = EXCLUDED.enrichment,
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = NULL,
    ended_at = NULL,
    updated_at = clock_timestamp()
RETURNING *;

-- name: UpsertRemoteSessionFixture :one
-- Test fixture: UpsertRemoteSessionGrant that also stores platform-key token
-- copies, for tests of organizations in platform_key. Production stores
-- tokens through upstreamtokens.Tokens.SetRemoteSession instead.
-- Used by /mcp/remote_login_callback to materialise a fresh authorization for the
-- remote_session for a (subject, client) pair. Conflict target matches the
-- partial unique index on (subject_urn, remote_session_client_id) WHERE
-- deleted IS FALSE; on conflict advance the grant generation and overwrite tokens.
-- Attachments keep this source row and read its current credentials. Token refresh uses
-- UpdateRefreshedRemoteSessionIfUnchanged and never advances this generation. A
-- soft-deleted row falls outside the partial index, so a re-auth after
-- revocation inserts a fresh active row alongside the tombstone.
-- organization_id is the client's organization, through its project first,
-- never the sign-in's: the issuer only records where the grant was made.
-- Joining organization_metadata leaves it NULL rather than failing the
-- sign-in when a project names an organization with no metadata row.
-- The grant's stored deadlines start at its authorization time, from the
-- client's session limits at that moment; token refresh never moves them.
-- The client row is share-locked so a concurrent limit change either commits
-- first, and its limits are read here, or waits for this grant and then
-- recomputes it.
WITH grant_clock AS (
    SELECT clock_timestamp() AS authorized_at
),
client_limits AS (
    SELECT session_inactivity_timeout_seconds, session_maximum_duration_seconds
    FROM remote_session_clients
    WHERE id = @remote_session_client_id
    FOR SHARE
),
deadlines AS (
    SELECT g.authorized_at,
        g.authorized_at + c.session_maximum_duration_seconds * interval '1 second' AS session_expires_at,
        CASE WHEN c.session_inactivity_timeout_seconds IS NOT NULL THEN
            LEAST(g.authorized_at + GREATEST(c.session_inactivity_timeout_seconds, 3600) * interval '1 second',
                  g.authorized_at + c.session_maximum_duration_seconds * interval '1 second')
        END AS session_idle_expires_at
    FROM grant_clock AS g
    LEFT JOIN client_limits AS c ON TRUE
)
INSERT INTO remote_sessions (
    subject_urn,
    user_session_issuer_id,
    remote_session_client_id,
    organization_id,
    authorized_at,
    session_expires_at,
    session_idle_expires_at,
    access_token_encrypted,
    access_expires_at,
    refresh_token_encrypted,
    authorization_expires_at,
    refresh_expires_at,
    scopes,
    resource,
    auto_refresh,
    upstream_subject,
    upstream_email,
    upstream_display_name,
    identity_source,
    enrichment
)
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
    ),
    (SELECT authorized_at FROM deadlines),
    (SELECT session_expires_at FROM deadlines),
    (SELECT session_idle_expires_at FROM deadlines),
    @access_token_encrypted::text,
    @access_expires_at,
    @refresh_token_encrypted,
    @authorization_expires_at,
    @refresh_expires_at,
    @scopes,
    @resource,
    @auto_refresh,
    @upstream_subject,
    @upstream_email,
    @upstream_display_name,
    @identity_source,
    @enrichment
)
ON CONFLICT (subject_urn, remote_session_client_id) WHERE deleted IS FALSE
DO UPDATE SET
    grant_generation = remote_sessions.grant_generation + 1,
    -- Same client, so the same organization; this fills rows written before
    -- the column existed.
    organization_id = EXCLUDED.organization_id,
    authorized_at = EXCLUDED.authorized_at,
    session_expires_at = EXCLUDED.session_expires_at,
    session_idle_expires_at = EXCLUDED.session_idle_expires_at,
    last_used_at = NULL,
    access_token_encrypted = EXCLUDED.access_token_encrypted,
    access_expires_at = EXCLUDED.access_expires_at,
    refresh_token_encrypted = EXCLUDED.refresh_token_encrypted,
    authorization_expires_at = EXCLUDED.authorization_expires_at,
    refresh_expires_at = EXCLUDED.refresh_expires_at,
    scopes = EXCLUDED.scopes,
    resource = EXCLUDED.resource,
    -- A new grant replaces the identity wholesale and resets observed validity.
    upstream_subject = EXCLUDED.upstream_subject,
    upstream_email = EXCLUDED.upstream_email,
    upstream_display_name = EXCLUDED.upstream_display_name,
    identity_source = EXCLUDED.identity_source,
    enrichment = EXCLUDED.enrichment,
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = NULL,
    ended_at = NULL,
    updated_at = clock_timestamp()
RETURNING *;

-- name: UpdateRefreshedRemoteSessionIfUnchanged :one
-- Compare-and-swap write for the refresh path. It stores no tokens: the
-- caller stores them with SetRemoteSessionTokens in the same transaction. Update-only on purpose: an
-- INSERT here would undo a revocation that landed mid-refresh. No rows means
-- another writer won or the session was revoked; both end in a re-auth challenge.
-- Keyed by (subject, client) + CAS only: the session's user_session_issuer_id
-- is provenance, never part of the credential's identity.
-- backfill_resource stamps the refresh's RFC 8707 resource onto legacy NULL rows;
-- COALESCE never overwrites a stored binding and NULLIF keeps an empty backfill NULL.
-- refresh_token_rotated is decided in Go on the plaintexts: ciphertexts differ on
-- every encryption, so they cannot say whether the provider echoed the same token.
UPDATE remote_sessions
SET
    access_expires_at = @access_expires_at,
    authorization_expires_at = @authorization_expires_at,
    -- A refresh that keeps the same refresh token and reports no deadline leaves the known one standing.
    refresh_expires_at = CASE
        WHEN @refresh_token_rotated::boolean THEN @refresh_expires_at
        ELSE COALESCE(@refresh_expires_at, refresh_expires_at) END,
    scopes = @scopes,
    resource = COALESCE(resource, NULLIF(sqlc.narg('backfill_resource')::text, '')),
    -- JWT-derived display identity describes the access token being replaced;
    -- the subject binding stays so a replacement token for another account is
    -- still rejected. Higher ranked sources survive rotation until they restate.
    upstream_email = CASE WHEN identity_source = 'jwt_access_token' THEN NULL ELSE upstream_email END,
    upstream_display_name = CASE WHEN identity_source = 'jwt_access_token' THEN NULL ELSE upstream_display_name END,
    identity_source = CASE WHEN identity_source = 'jwt_access_token' THEN NULL ELSE identity_source END,
    -- A refreshed token has not been presented anywhere yet, and the stored
    -- introspection answer described the token it replaces; a rotated refresh
    -- token likewise retires the record of having introspected the old one.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    enrichment = CASE
        WHEN @refresh_token_rotated::boolean
        THEN ((((enrichment - 'introspection') - 'jwt_access_token') #- '{interfaces,introspection}') #- '{interfaces,jwt_access_token}') #- '{interfaces,refresh_introspection}'
        ELSE (((enrichment - 'introspection') - 'jwt_access_token') #- '{interfaces,introspection}') #- '{interfaces,jwt_access_token}' END,
    updated_at = clock_timestamp()
WHERE subject_urn = @subject_urn
  AND remote_session_client_id = @remote_session_client_id
  AND deleted IS FALSE
  AND updated_at = @expected_updated_at
RETURNING *;

-- name: UpdateRemoteSessionTokensIfUnchangedFixture :one
-- Test fixture: UpdateRefreshedRemoteSessionIfUnchanged that also stores
-- platform-key token copies, for tests of organizations in platform_key.
-- Compare-and-swap write for the refresh path. Update-only on purpose: an
-- INSERT here would undo a revocation that landed mid-refresh. No rows means
-- another writer won or the session was revoked; both end in a re-auth challenge.
-- Keyed by (subject, client) + CAS only: the session's user_session_issuer_id
-- is provenance, never part of the credential's identity.
-- backfill_resource stamps the refresh's RFC 8707 resource onto legacy NULL rows;
-- COALESCE never overwrites a stored binding and NULLIF keeps an empty backfill NULL.
-- refresh_token_rotated is decided in Go on the plaintexts: ciphertexts differ on
-- every encryption, so they cannot say whether the provider echoed the same token.
UPDATE remote_sessions
SET
    access_token_encrypted = @access_token_encrypted::text,
    access_expires_at = @access_expires_at,
    refresh_token_encrypted = @refresh_token_encrypted,
    authorization_expires_at = @authorization_expires_at,
    -- A refresh that keeps the same refresh token and reports no deadline leaves the known one standing.
    refresh_expires_at = CASE
        WHEN @refresh_token_rotated::boolean THEN @refresh_expires_at
        ELSE COALESCE(@refresh_expires_at, refresh_expires_at) END,
    scopes = @scopes,
    resource = COALESCE(resource, NULLIF(sqlc.narg('backfill_resource')::text, '')),
    -- JWT-derived display identity describes the access token being replaced;
    -- the subject binding stays so a replacement token for another account is
    -- still rejected. Higher ranked sources survive rotation until they restate.
    upstream_email = CASE WHEN identity_source = 'jwt_access_token' THEN NULL ELSE upstream_email END,
    upstream_display_name = CASE WHEN identity_source = 'jwt_access_token' THEN NULL ELSE upstream_display_name END,
    identity_source = CASE WHEN identity_source = 'jwt_access_token' THEN NULL ELSE identity_source END,
    -- A refreshed token has not been presented anywhere yet, and the stored
    -- introspection answer described the token it replaces; a rotated refresh
    -- token likewise retires the record of having introspected the old one.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    enrichment = CASE
        WHEN @refresh_token_rotated::boolean
        THEN ((((enrichment - 'introspection') - 'jwt_access_token') #- '{interfaces,introspection}') #- '{interfaces,jwt_access_token}') #- '{interfaces,refresh_introspection}'
        ELSE (((enrichment - 'introspection') - 'jwt_access_token') #- '{interfaces,introspection}') #- '{interfaces,jwt_access_token}' END,
    updated_at = clock_timestamp()
WHERE subject_urn = @subject_urn
  AND remote_session_client_id = @remote_session_client_id
  AND deleted IS FALSE
  AND updated_at = @expected_updated_at
RETURNING *;

-- name: UpdateRemoteSessionIdentity :one
-- Restates identity after a refresh or an enrichment interface, outside the
-- token CAS and without touching updated_at. Omitted claims keep their stored
-- value (§12.2). The typed columns only move when the stored identity_source
-- is NULL or listed in overwritable_sources, the set of sources the incoming
-- one outranks (identitySourceRank in Go); the predicate reads the row being
-- updated, so a concurrent restatement cannot slip a weaker source past it.
-- The enrichment document is merged either way, so a weaker source still
-- records what it saw under its own key: id_token, token_response and
-- interfaces merge key by key, other members are replaced whole (a null
-- retires a stale answer). A merge over 16384 bytes (maxEnrichmentBytes in
-- Go) keeps only the incoming document when it is a token restatement (it
-- carries id_token or token_response, which the writer already capped) plus
-- the stored interfaces.id_token record, so an exchange's id token rejection
-- outlives the overflow; otherwise it keeps the stored document plus the
-- incoming interfaces and nulls, so an oversized enrichment answer never
-- evicts what the exchange recorded and a stale answer is still retired.
UPDATE remote_sessions
SET
    -- Scope describes this token generation, independent of which source won typed identity.
    scopes = COALESCE(sqlc.narg('scopes')::text[], scopes),
    upstream_subject = CASE WHEN identity_source IS NULL OR identity_source = ANY(@overwritable_sources::text[])
        THEN COALESCE(sqlc.narg('upstream_subject')::text, upstream_subject) ELSE upstream_subject END,
    upstream_email = CASE WHEN identity_source IS NULL OR identity_source = ANY(@overwritable_sources::text[])
        THEN COALESCE(sqlc.narg('upstream_email')::text, upstream_email) ELSE upstream_email END,
    upstream_display_name = CASE WHEN identity_source IS NULL OR identity_source = ANY(@overwritable_sources::text[])
        THEN COALESCE(sqlc.narg('upstream_display_name')::text, upstream_display_name) ELSE upstream_display_name END,
    identity_source = CASE WHEN identity_source IS NULL OR identity_source = ANY(@overwritable_sources::text[])
        THEN COALESCE(sqlc.narg('identity_source')::text, identity_source) ELSE identity_source END,
    enrichment = CASE
        WHEN sqlc.narg('enrichment')::jsonb IS NULL THEN enrichment
        ELSE (
            SELECT CASE
                WHEN octet_length(merged.doc::text) <= 16384 THEN merged.doc
                WHEN sqlc.narg('enrichment')::jsonb ? 'id_token' OR sqlc.narg('enrichment')::jsonb ? 'token_response' THEN
                    sqlc.narg('enrichment')::jsonb
                    || CASE WHEN remote_sessions.enrichment #> '{interfaces,id_token}' IS NOT NULL
                        THEN jsonb_build_object('interfaces', jsonb_build_object('id_token', remote_sessions.enrichment #> '{interfaces,id_token}') || COALESCE(sqlc.narg('enrichment')::jsonb -> 'interfaces', '{}'::jsonb))
                        ELSE '{}'::jsonb END
                ELSE
                    COALESCE(remote_sessions.enrichment, '{}'::jsonb)
                    || COALESCE((SELECT jsonb_object_agg(retired.key, retired.value) FROM jsonb_each(sqlc.narg('enrichment')::jsonb) AS retired WHERE retired.value = 'null'::jsonb), '{}'::jsonb)
                    || CASE WHEN sqlc.narg('enrichment')::jsonb ? 'interfaces'
                        THEN jsonb_build_object('interfaces', COALESCE(remote_sessions.enrichment -> 'interfaces', '{}'::jsonb) || (sqlc.narg('enrichment')::jsonb -> 'interfaces'))
                        ELSE '{}'::jsonb END
                END
            FROM (SELECT
                COALESCE(remote_sessions.enrichment, '{}'::jsonb) || sqlc.narg('enrichment')::jsonb
                || CASE WHEN remote_sessions.enrichment ? 'id_token' AND sqlc.narg('enrichment')::jsonb ? 'id_token'
                    THEN jsonb_build_object('id_token',
                        -- A stored email_verified describes the stored email, so a restated email drops it.
                        CASE WHEN (sqlc.narg('enrichment')::jsonb -> 'id_token') ? 'email'
                                AND (remote_sessions.enrichment -> 'id_token' -> 'email') IS DISTINCT FROM (sqlc.narg('enrichment')::jsonb -> 'id_token' -> 'email')
                            THEN (remote_sessions.enrichment -> 'id_token') - 'email_verified'
                            ELSE remote_sessions.enrichment -> 'id_token' END
                        || (sqlc.narg('enrichment')::jsonb -> 'id_token'))
                    ELSE '{}'::jsonb END
                || CASE WHEN remote_sessions.enrichment ? 'token_response' AND sqlc.narg('enrichment')::jsonb ? 'token_response'
                    THEN jsonb_build_object('token_response', (remote_sessions.enrichment -> 'token_response') || (sqlc.narg('enrichment')::jsonb -> 'token_response'))
                    ELSE '{}'::jsonb END
                || CASE WHEN remote_sessions.enrichment ? 'interfaces' AND sqlc.narg('enrichment')::jsonb ? 'interfaces'
                    THEN jsonb_build_object('interfaces', (remote_sessions.enrichment -> 'interfaces') || (sqlc.narg('enrichment')::jsonb -> 'interfaces'))
                    ELSE '{}'::jsonb END
                AS doc) AS merged
        )
    END
WHERE id = @id
  AND subject_urn = @subject_urn
  AND remote_session_client_id = @remote_session_client_id
  AND deleted IS FALSE
  AND updated_at = @expected_updated_at
RETURNING *;

-- name: GetActiveRemoteSession :one
-- Look up a remote_session that has passed neither of its stored deadlines,
-- session_idle_expires_at and session_expires_at. A NULL deadline does not
-- expire the session. Single-row exact lookup; uniqueness is enforced by the
-- partial unique index on (subject_urn, remote_session_client_id) WHERE
-- deleted IS FALSE.
SELECT s.*
FROM remote_sessions AS s
WHERE s.subject_urn = @subject_urn
  AND s.remote_session_client_id = @remote_session_client_id
  AND s.deleted IS FALSE
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > clock_timestamp())
  AND (s.session_expires_at IS NULL OR s.session_expires_at > clock_timestamp());

-- name: ClearRemoteSessionRefreshTokenAfterInvalidGrant :one
-- A definitive upstream invalid_grant invalidates the refresh grant, not
-- necessarily the current access token. Clear the dead grant so scheduled
-- refresh does not retry it; a known-expired access token will then fail the
-- lazy gate and prompt for re-authentication. An upstream invalid_client
-- clears the grant the same way: a grant issued to a client the issuer no
-- longer recognizes can never be redeemed, and the client row is separately
-- marked for re-registration.
-- Compare-and-swap against the snapshot used for the refresh so a delayed
-- failure cannot clear tokens that a concurrent refresh already rotated.
-- Keyed by id + (subject, client) + CAS only: the session's
-- user_session_issuer_id is provenance, never part of the credential's identity.
UPDATE remote_sessions
SET
  refresh_token_encrypted = NULL,
  refresh_token_org_encrypted = NULL,
  refresh_expires_at = NULL,
  ended_reason = CASE WHEN ended_reason IS NOT NULL AND ended_at >= COALESCE(authorized_at, created_at) THEN ended_reason ELSE NULLIF(@ended_reason::text, '') END,
  ended_at = CASE WHEN ended_reason IS NOT NULL AND ended_at >= COALESCE(authorized_at, created_at) THEN ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN stamp.stamped_at END,
  updated_at = stamp.stamped_at
FROM (SELECT clock_timestamp() AS stamped_at) AS stamp
WHERE id = @id
  AND subject_urn = @subject_urn
  AND remote_session_client_id = @remote_session_client_id
  AND deleted IS FALSE
  AND updated_at = @expected_updated_at
RETURNING remote_sessions.*;

-- name: SetRemoteSessionValidation :execrows
-- Records the last probe verdict for the grant the probe presented; updated_at is the CAS token and is left alone.
-- Bound to the challenge's tenant through the client row. The status is one of the closed set
-- RecordRemoteSessionValidation accepts (valid, rejected_by_member, inactive, unknown). Older observations
-- never overwrite newer ones, an unknown never overwrites a stored valid or inactive, and a member rejection
-- never overwrites an inactive: only a valid, or a reconnect, moves a grant past the provider's own verdict.
UPDATE remote_sessions AS s
SET
    last_validated_at = @last_validated_at,
    validation_status = @validation_status::text,
    validation_reason = sqlc.narg('validation_reason')::text
WHERE s.id = @id
  AND s.subject_urn = @subject_urn
  AND s.remote_session_client_id = @remote_session_client_id
  AND s.deleted IS FALSE
  AND s.updated_at = @expected_updated_at
  AND (s.last_validated_at IS NULL OR s.last_validated_at <= @last_validated_at)
  AND (@validation_status::text <> 'unknown' OR s.validation_status IS DISTINCT FROM 'valid' AND s.validation_status IS DISTINCT FROM 'inactive')
  AND (@validation_status::text <> 'rejected_by_member' OR s.validation_status IS DISTINCT FROM 'inactive')
  AND EXISTS (
    SELECT 1 FROM remote_session_clients AS c
    WHERE c.id = s.remote_session_client_id
      AND c.deleted IS FALSE
      AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  );

-- name: ListRemoteSessionStatusesForSubject :many
-- Bulk lookup for the consent renderer: returns each non-deleted
-- remote_session the subject holds on a client bound to the requesting
-- user_session_issuer, tagged with whether it is still usable. The session's
-- own user_session_issuer_id is provenance only — a credential is one shared
-- upstream grant per (subject, client), so a session created through a
-- sibling issuer bound to the same client reports the same status here.
-- Tenancy comes from the requesting issuer's binding (link row) plus its
-- project, and from the client itself (the requesting project's own clients
-- plus org-level clients of its org, mirroring
-- CheckRemoteSessionClientBindingForUserSessionIssuer) so the tenant boundary
-- holds even if a binding row were ever attached across tenants. Folds the N
-- per-card lookups into one round-trip. The partial
-- unique index on (subject_urn, remote_session_client_id) WHERE deleted IS
-- FALSE plus the binding PK mean at most one row per (subject, client), so
-- the result doubles as a per-client map without DISTINCT. A soft-deleted row
-- is absent here entirely (truly disconnected).
--
-- Scope is the requesting issuer's bound clients; the joins below are what
-- bound the result, so no caller-supplied client id list is needed. The
-- user_session_issuers join constrains the *requesting* issuer, never the
-- grant's provenance issuer, so a live grant minted through a since-deleted
-- issuer still reports here rather than showing "never connected" while
-- GetActiveRemoteSession serves its token.
--
-- The 'active' predicate mirrors validateAndRefresh in tokenservice.go: a
-- session is usable while the upstream authorization remains valid and its
-- access token is unexpired, has no reported expiry, or can be renewed with a
-- refresh token whose idle timeout is still valid. NULL deadlines mean only
-- that the provider did not report that lifetime. A
-- present-but-unusable row is 'expired' rather than dropped, so the consent UI
-- can distinguish "reconnect this expired link" from "never connected" — and
-- so the runtime gate (which rejects the same row as ErrNoValidToken) stops
-- disagreeing with a green "Connected" badge.
--
-- organization_wide widens the client's project tier exactly as
-- ListRemoteSessionClientsForUserSessionIssuer does, and only for an
-- organization-level requesting issuer.
SELECT
  s.remote_session_client_id,
  s.resource,
  s.scopes,
  s.access_expires_at,
  s.authorization_expires_at,
  s.refresh_expires_at,
  s.upstream_subject,
  s.upstream_email,
  s.upstream_display_name,
  s.identity_source,
  s.enrichment,
  s.id,
  s.updated_at,
  s.last_validated_at,
  s.validation_status,
  s.validation_reason,
  s.organization_id,
  s.access_token_encrypted,
  s.access_token_org_encrypted,
  s.refresh_token_encrypted,
  s.refresh_token_org_encrypted,
  s.authorized_at,
  s.created_at,
  s.last_used_at,
  s.ended_reason,
  s.ended_at,
  c.session_inactivity_timeout_seconds,
  c.session_maximum_duration_seconds,
  ((s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
    AND (s.authorization_expires_at IS NULL OR s.authorization_expires_at > now())
    AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > now())
    AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > now())
    AND (s.session_expires_at IS NULL OR s.session_expires_at > now()))::boolean AS can_refresh,
  (CASE
    WHEN (s.authorization_expires_at IS NULL OR s.authorization_expires_at > now())
      AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > now())
      AND (s.session_expires_at IS NULL OR s.session_expires_at > now())
      AND (
        s.access_expires_at IS NULL
        OR s.access_expires_at > now()
        OR ((s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
            AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > now()))
      ) THEN 'active'
    ELSE 'expired'
  END)::text AS status,
  (s.session_idle_expires_at IS NOT NULL AND s.session_idle_expires_at <= now())::boolean AS inactivity_limit_reached,
  (s.session_expires_at IS NOT NULL AND s.session_expires_at <= now())::boolean AS maximum_duration_reached,
  c.upstream_rejected_at,
  upstream.registration_endpoint AS issuer_registration_endpoint,
  c.client_id_metadata_uri,
  c.identity_provider_connection_id,
  c.token_endpoint_auth_method,
  c.credential_owner,
  EXISTS (
    SELECT 1 FROM remote_session_ema_bindings AS b
    WHERE b.remote_session_client_id = c.id AND b.user_session_issuer_id = s.user_session_issuer_id
      AND b.state IS DISTINCT FROM 'unlinked'
  )::boolean AS ema_bound
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN remote_session_issuers AS upstream ON upstream.id = c.remote_session_issuer_id AND NOT upstream.deleted
JOIN user_session_issuers AS usi ON usi.id = @user_session_issuer_id
JOIN user_session_issuers AS minted_by ON minted_by.id = s.user_session_issuer_id
LEFT JOIN projects AS minted_project ON minted_project.id = minted_by.project_id
WHERE s.subject_urn = @subject_urn
  AND COALESCE(minted_project.organization_id, minted_by.organization_id) = @organization_id::text
  AND EXISTS (
    SELECT 1
    FROM mcp_server_remote_session_clients AS association
    JOIN mcp_servers AS placement ON placement.id = association.mcp_server_id
      AND placement.project_id = association.project_id AND NOT placement.deleted
    JOIN projects AS placement_project ON placement_project.id = placement.project_id
      AND placement_project.organization_id = association.organization_id AND NOT placement_project.deleted
    WHERE association.remote_session_client_id = c.id AND NOT association.deleted
      AND association.organization_id = @organization_id::text
      AND (placement.project_id = @project_id::uuid OR (@organization_wide::boolean AND usi.project_id IS NULL))
      AND (
        placement.user_session_issuer_id = usi.id
        OR EXISTS (
          SELECT 1 FROM meta_mcp_server_members AS membership
          JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
            AND gateway.project_id = membership.project_id AND gateway.organization_id = association.organization_id
            AND NOT gateway.deleted
          WHERE membership.mcp_server_id = placement.id AND membership.project_id = placement.project_id
            AND NOT membership.deleted AND gateway.user_session_issuer_id = usi.id
        )
        OR (usi.project_id IS NULL AND usi.organization_id = association.organization_id
          AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = association.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> usi.id
          ) AND NOT EXISTS (
            SELECT 1 FROM organization_features AS flag
            WHERE flag.organization_id = association.organization_id AND NOT flag.deleted
              AND flag.feature_name = 'organization_gateway_disabled'
          ))
      )
  )
  AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (
    c.project_id = @project_id::uuid
    OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text))
    OR (@organization_wide::boolean AND usi.project_id IS NULL AND c.project_id IN (
      SELECT p.id FROM projects AS p WHERE p.organization_id = @organization_id::text AND p.deleted IS FALSE
    ))
  )
  AND c.deleted IS FALSE
  AND usi.deleted IS FALSE
  AND s.deleted IS FALSE;

-- name: ListLatestEndedRemoteSessionsForSubject :many
-- The newest removed grant per client, for the consent page's cards with no
-- live grant. Reads no token column and calls nothing upstream. Tenancy
-- mirrors ListRemoteSessionStatusesForSubject: the grant's minting issuer's
-- organization, and the client's own project tier. deleted IS TRUE is written
-- literally so remote_sessions_subject_client_deleted_at_idx serves it.
SELECT DISTINCT ON (s.remote_session_client_id)
  s.remote_session_client_id,
  s.deleted_at
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id AND c.deleted IS FALSE
JOIN user_session_issuers AS minted_by ON minted_by.id = s.user_session_issuer_id
LEFT JOIN projects AS minted_project ON minted_project.id = minted_by.project_id
WHERE s.subject_urn = @subject_urn
  AND s.remote_session_client_id = ANY(@remote_session_client_ids::uuid[])
  AND s.deleted IS TRUE
  AND COALESCE(minted_project.organization_id, minted_by.organization_id) = @organization_id::text
  AND (
    c.project_id = @project_id::uuid
    OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text))
    OR (@organization_wide::boolean AND c.project_id IN (
      SELECT p.id FROM projects AS p WHERE p.organization_id = @organization_id::text AND p.deleted IS FALSE
    ))
  )
ORDER BY s.remote_session_client_id, s.deleted_at DESC;

-- name: SetRemoteSessionClientLifetimeFixture :exec
-- Test fixture: sets the client's session limits directly and recomputes the
-- stored deadlines of its live grants, as sessiondeadlines.Compute
-- does, without retiring any.
WITH updated AS (
    UPDATE remote_session_clients
    SET session_inactivity_timeout_seconds = @session_inactivity_timeout_seconds,
        session_maximum_duration_seconds = @session_maximum_duration_seconds
    WHERE remote_session_clients.id = @id AND remote_session_clients.project_id = @project_id
    RETURNING id, session_inactivity_timeout_seconds, session_maximum_duration_seconds
)
UPDATE remote_sessions AS s
SET session_expires_at = COALESCE(s.authorized_at, s.created_at) + c.session_maximum_duration_seconds * interval '1 second',
    session_idle_expires_at = CASE
        WHEN c.session_inactivity_timeout_seconds IS NULL THEN NULL
        ELSE LEAST(COALESCE(s.last_used_at, s.authorized_at, s.created_at) + GREATEST(c.session_inactivity_timeout_seconds, 3600) * interval '1 second', COALESCE(s.authorized_at, s.created_at) + c.session_maximum_duration_seconds * interval '1 second')
    END
FROM updated AS c
WHERE s.remote_session_client_id = c.id
  AND s.deleted IS FALSE;

-- name: SetGlobalRemoteSessionClientLifetimeFixture :exec
-- Test fixture: SetRemoteSessionClientLifetimeFixture for a global client.
WITH updated AS (
    UPDATE remote_session_clients
    SET session_inactivity_timeout_seconds = @session_inactivity_timeout_seconds,
        session_maximum_duration_seconds = @session_maximum_duration_seconds
    WHERE remote_session_clients.id = @id AND remote_session_clients.project_id IS NULL AND remote_session_clients.organization_id IS NULL
    RETURNING id, session_inactivity_timeout_seconds, session_maximum_duration_seconds
)
UPDATE remote_sessions AS s
SET session_expires_at = COALESCE(s.authorized_at, s.created_at) + c.session_maximum_duration_seconds * interval '1 second',
    session_idle_expires_at = CASE
        WHEN c.session_inactivity_timeout_seconds IS NULL THEN NULL
        ELSE LEAST(COALESCE(s.last_used_at, s.authorized_at, s.created_at) + GREATEST(c.session_inactivity_timeout_seconds, 3600) * interval '1 second', COALESCE(s.authorized_at, s.created_at) + c.session_maximum_duration_seconds * interval '1 second')
    END
FROM updated AS c
WHERE s.remote_session_client_id = c.id
  AND s.deleted IS FALSE;

-- name: SetRemoteSessionLifetimeFixture :exec
-- Test fixture: sets a grant's authorization and use stamps and stores the
-- deadlines its client's current limits give them, as
-- sessiondeadlines.Compute computes them.
UPDATE remote_sessions AS s
SET authorized_at = sqlc.narg('authorized_at')::timestamptz,
    last_used_at = sqlc.narg('last_used_at')::timestamptz,
    session_expires_at = COALESCE(sqlc.narg('authorized_at')::timestamptz, s.created_at) + c.session_maximum_duration_seconds * interval '1 second',
    session_idle_expires_at = CASE
        WHEN c.session_inactivity_timeout_seconds IS NULL THEN NULL
        ELSE LEAST(COALESCE(sqlc.narg('last_used_at')::timestamptz, sqlc.narg('authorized_at')::timestamptz, s.created_at) + GREATEST(c.session_inactivity_timeout_seconds, 3600) * interval '1 second', COALESCE(sqlc.narg('authorized_at')::timestamptz, s.created_at) + c.session_maximum_duration_seconds * interval '1 second')
    END
FROM remote_session_clients AS c
WHERE s.id = @id
  AND c.id = s.remote_session_client_id
  AND c.project_id = @project_id;

-- name: SetRemoteSessionDeadlinesFixture :exec
-- Test fixture: sets a grant's stored deadlines directly.
UPDATE remote_sessions
SET session_expires_at = sqlc.narg('session_expires_at')::timestamptz,
    session_idle_expires_at = sqlc.narg('session_idle_expires_at')::timestamptz
WHERE id = @id;

-- name: SetRemoteSessionUpdatedAt :exec
-- Sets updated_at on a remote session. Scoped through the owning
-- remote_session_client's project so the write cannot cross tenant boundaries.
-- Used by refresh-sweep tests to make a session due without waiting.
UPDATE remote_sessions s
SET updated_at = @updated_at
FROM remote_session_clients c
WHERE s.id = @id
  AND s.remote_session_client_id = c.id
  AND c.project_id = @project_id;

-- name: SetRemoteSessionEndedFixture :one
-- Test fixture: stamps an ended reason on a session, leaving updated_at alone.
UPDATE remote_sessions s
SET ended_reason = @ended_reason::text, ended_at = @ended_at
FROM remote_session_clients c
WHERE s.id = @id
  AND s.remote_session_client_id = c.id
  AND c.project_id = @project_id
RETURNING s.*;

-- name: GetRemoteSessionByIDIncludingDeleted :one
-- Test helper: reads a session row even when tombstoned, scoped by project.
SELECT s.*
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
WHERE s.id = @id
  AND c.project_id = @project_id;

-- name: SetRemoteSessionAccessExpiresAt :exec
-- Test helper for exercising lazy refresh without waiting for a real token
-- lifetime. Scoped through the owning remote_session_client's project.
UPDATE remote_sessions s
SET access_expires_at = @access_expires_at
FROM remote_session_clients c
WHERE s.id = @id
  AND s.remote_session_client_id = c.id
  AND c.project_id = @project_id;

-- name: GetRemoteSessionClientWithIssuerByID :one
-- Joined client + issuer view scoped to a single client_id. Used by
-- the runtime token resolver to find the upstream token endpoint when
-- refreshing an expired access token. Callers establish that the
-- client belongs to the request's project upstream
-- (ListRemoteSessionClientsForUserSessionIssuer); this lookup itself
-- needs only the id since client ids are globally unique.
SELECT
    c.id                                   AS client_id,
    c.client_id                            AS external_client_id,
    c.organization_id                     AS client_organization_id,
    c.client_secret_encrypted              AS client_secret_encrypted,
    c.client_secret_org_encrypted          AS client_secret_org_encrypted,
    c.token_endpoint_auth_method           AS token_endpoint_auth_method,
    c.token_endpoint_auth_audience_format  AS token_endpoint_auth_audience_format,
    c.json_web_key_set_id                  AS json_web_key_set_id,
    c.scope                                AS client_scope,
    c.audience                             AS client_audience,
    c.legacy_callback_url                  AS legacy_callback_url,
    c.resource_identifier                  AS resource_identifier,
    c.resource_name                        AS resource_name,
    c.resource_documentation               AS resource_documentation,
    c.resource_policy_uri                  AS resource_policy_uri,
    c.resource_tos_uri                     AS resource_tos_uri,
    c.upstream_rejected_at                 AS upstream_rejected_at,
    c.remote_session_issuer_id             AS remote_session_issuer_id,
    i.tunneled_mcp_server_id               AS tunneled_mcp_server_id,
    i.slug                                 AS issuer_slug,
    i.issuer                               AS issuer_url,
    i.metadata                             AS issuer_metadata,
    i.authorization_endpoint               AS authorization_endpoint,
    i.token_endpoint                       AS token_endpoint,
    i.revocation_endpoint                  AS revocation_endpoint,
    i.jwks_uri                             AS jwks_uri,
    i.scopes_supported                     AS scopes_supported,
    i.resource_indicator_supported         AS resource_indicator_supported,
    i.id_token_signing_alg_values_supported AS id_token_signing_alg_values_supported,
    i.userinfo_endpoint                    AS userinfo_endpoint,
    i.introspection_endpoint               AS introspection_endpoint,
    i.introspection_endpoint_auth_methods_supported AS introspection_endpoint_auth_methods_supported,
    i.passthrough                          AS passthrough,
    i.oidc                                 AS oidc,
    i.project_id                           AS issuer_project_id,
    i.organization_id                      AS issuer_organization_id,
    i.metadata_fetched_at                  AS metadata_fetched_at,
    i.metadata_last_error_at               AS metadata_last_error_at,
    i.metadata_last_error_url              AS metadata_last_error_url,
    (
      i.metadata IS NOT NULL AND (
        i.introspection_endpoint_auth_methods_supported IS NULL
        OR i.id_token_signing_alg_values_supported IS NULL
        OR i.claims_supported IS NULL
        OR i.backchannel_logout_supported IS NULL
        OR i.authorization_response_iss_parameter_supported IS NULL
        OR i.code_challenge_methods_supported IS NULL
        OR (jsonb_typeof(COALESCE(NULLIF(i.metadata->'authorization_grant_profiles_supported', 'null'::jsonb), '[]'::jsonb)) IS DISTINCT FROM 'array'
          OR COALESCE(NULLIF(i.metadata->'authorization_grant_profiles_supported', 'null'::jsonb), '[]'::jsonb) IS DISTINCT FROM to_jsonb(i.authorization_grant_profiles_supported)
        )
      )
    )::boolean                             AS metadata_needs_reprojection,
    i.registration_endpoint                AS issuer_registration_endpoint,
    c.client_id_metadata_uri               AS client_id_metadata_uri,
    c.identity_provider_connection_id      AS identity_provider_connection_id,
    c.credential_owner                     AS credential_owner
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @id
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE;

-- name: GetClientCredentialsGrantClient :one
-- A client in one organization with everything its client credentials grant
-- and the cached credential's version depend on. Global clients have no
-- organization and never match, so a client-owned upstream credential is never
-- shared across tenants. active_key_id is the key the client assertion signer
-- uses (same predicate as GetActiveJsonWebKey), so rotating the key set's
-- active key changes it. It is empty when the client has no key set.
SELECT
    c.id                                   AS client_id,
    c.organization_id                      AS organization_id,
    c.client_id                            AS external_client_id,
    c.client_secret_encrypted              AS client_secret_encrypted,
    c.client_secret_org_encrypted          AS client_secret_org_encrypted,
    c.client_secret_generation             AS client_secret_generation,
    c.client_secret_expires_at             AS client_secret_expires_at,
    c.token_endpoint_auth_method           AS token_endpoint_auth_method,
    c.token_endpoint_auth_audience_format  AS token_endpoint_auth_audience_format,
    c.json_web_key_set_id                  AS json_web_key_set_id,
    c.scope                                AS client_scope,
    c.audience                             AS client_audience,
    c.upstream_rejected_at                 AS upstream_rejected_at,
    i.id                                   AS issuer_id,
    i.issuer                               AS issuer_url,
    i.metadata                             AS issuer_metadata,
    i.token_endpoint                       AS token_endpoint,
    i.resource_indicator_supported         AS resource_indicator_supported,
    i.tunneled_mcp_server_id               AS tunneled_mcp_server_id,
    COALESCE(k.kid, '')                    AS active_key_id
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
LEFT JOIN LATERAL (
    SELECT jwk.kid
    FROM json_web_keys AS jwk
    WHERE jwk.json_web_key_set_id = c.json_web_key_set_id
      AND jwk.organization_id = c.organization_id
      AND jwk.state = 'active'
      AND jwk.deleted IS FALSE
) AS k ON TRUE
WHERE c.id = @id
  AND c.organization_id = @organization_id
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
  -- The issuer must be global or belong to the client's project or
  -- organization, as GetRemoteSessionClientForRotation requires, so a client
  -- never authenticates at another tenant's token endpoint.
  AND (
    i.project_id = c.project_id
    OR (i.project_id IS NULL AND i.organization_id IS NULL)
    OR (i.project_id IS NULL AND i.organization_id = c.organization_id)
  );

-- name: SetRemoteSessionRefreshExpiresAtIfUnknown :execrows
-- Fills a refresh deadline the provider omitted at exchange but reported through
-- introspection. Only a NULL deadline is written, updated_at is left alone, and
-- the CAS keeps a deadline observed on an older token pair off a rotated one.
UPDATE remote_sessions AS s
SET refresh_expires_at = @refresh_expires_at
WHERE s.id = @id
  AND s.subject_urn = @subject_urn
  AND s.remote_session_client_id = @remote_session_client_id
  AND s.deleted IS FALSE
  AND s.updated_at = @expected_updated_at
  AND (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
  AND s.refresh_expires_at IS NULL
  AND EXISTS (
    SELECT 1 FROM remote_session_clients AS c
    WHERE c.id = s.remote_session_client_id
      AND c.deleted IS FALSE
      AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND c.organization_id = @organization_id::text))
  );

-- name: ScheduleRemoteSessionRevocationRetries :exec
-- Schedules another revocation of removed grants whose revocation failed in a
-- way a later attempt could fix. Only removed grants are retried: a live one
-- is still in use and is never revoked at its authorization server.
UPDATE remote_sessions
SET revocation_retry_at = clock_timestamp() + make_interval(secs => @delay_seconds::double precision)
WHERE id = ANY(@ids::uuid[]) AND deleted IS TRUE;

-- name: FinishRemoteSessionRevocationRetry :exec
-- Settles one claimed retry: schedules the next attempt when retry is true and
-- ends retrying otherwise. The lease the claim returned must still be the one
-- stored, so a sweep that outlived its lease cannot undo a newer attempt.
UPDATE remote_sessions
SET revocation_retry_at = CASE
        WHEN @retry::boolean THEN clock_timestamp() + make_interval(secs => @delay_seconds::double precision)
    END
WHERE id = @id AND revocation_retry_at = @lease;

-- name: AbandonRemoteSessionRevocationRetries :many
-- The retry sweep spans every organization by design. Stops retrying grants
-- whatever their organization key's state when
--   - they were removed longer ago than the retry window,
--   - their authorization or every token they store has expired, so there is
--     nothing left to revoke (a token with no stored expiry counts as usable),
--   - the subject has connected through the same client again: the provider may
--     have issued the new tokens under the same grant, and revoking the old
--     one could end the new connection.
-- Unbounded so that nothing it should stop is left for the claim that follows.
UPDATE remote_sessions AS s
SET revocation_retry_at = NULL
WHERE s.id IN (
    SELECT r.id
    FROM remote_sessions AS r
    WHERE r.revocation_retry_at IS NOT NULL
      AND (
        r.deleted_at < statement_timestamp() - make_interval(secs => @retry_window_seconds::double precision)
        OR r.authorization_expires_at <= statement_timestamp()
        OR NOT (
            (COALESCE(r.refresh_token_encrypted <> '', FALSE) OR r.refresh_token_org_encrypted IS NOT NULL)
              AND COALESCE(r.refresh_expires_at > statement_timestamp(), TRUE)
            OR (COALESCE(r.access_token_encrypted <> '', FALSE) OR r.access_token_org_encrypted IS NOT NULL)
              AND COALESCE(r.access_expires_at > statement_timestamp(), TRUE)
        )
        OR EXISTS (
            SELECT 1
            FROM remote_sessions AS live
            WHERE live.subject_urn = r.subject_urn
              AND live.remote_session_client_id = r.remote_session_client_id
              AND live.deleted IS FALSE
        )
      )
    FOR UPDATE SKIP LOCKED
)
RETURNING s.id, s.remote_session_client_id, s.organization_id;

-- name: ClaimDueRemoteSessionRevocationRetries :many
-- The retry sweep spans every organization by design. Leases due retries,
-- oldest first, by moving their retry time past the lease so a crashed sweep
-- releases them on its own. Returns the lease, which settling the retry
-- restates. Skips organizations whose encryption is suspended ('suspended' is
-- orgencryption.ConfigStateSuspended): their key cannot open the token until
-- the health check resumes them. Due times compare with statement_timestamp(),
-- which unlike clock_timestamp() can bound the index scan.
UPDATE remote_sessions AS s
SET revocation_retry_at = clock_timestamp() + make_interval(secs => @lease_seconds::double precision)
WHERE s.id IN (
    SELECT r.id
    FROM remote_sessions AS r
    WHERE r.revocation_retry_at IS NOT NULL
      AND r.revocation_retry_at <= statement_timestamp()
      AND r.deleted IS TRUE
      AND NOT EXISTS (
        SELECT 1
        FROM organization_encryption_configs AS c
        WHERE c.organization_id = r.organization_id
          AND c.deleted IS FALSE
          AND c.state = 'suspended'
      )
    ORDER BY r.revocation_retry_at, r.id
    LIMIT @batch_size
    FOR UPDATE OF r SKIP LOCKED
)
RETURNING s.id, s.remote_session_client_id, s.organization_id, s.access_token_encrypted, s.access_token_org_encrypted, s.refresh_token_encrypted, s.refresh_token_org_encrypted, s.refresh_expires_at, s.deleted_at, s.revocation_retry_at;

-- name: RemovedRemoteSessionReconnected :one
-- Whether the subject of a removed grant has connected through the same client
-- again. Checked right before a retry is sent, since a claimed retry can wait
-- behind slow ones long enough for that to happen. The retry sweep spans every
-- organization by design; the id comes from the row it claimed.
SELECT EXISTS (
    SELECT 1
    FROM remote_sessions AS r
    JOIN remote_sessions AS live
      ON live.subject_urn = r.subject_urn
     AND live.remote_session_client_id = r.remote_session_client_id
     AND live.deleted IS FALSE
    WHERE r.id = @id
) AS reconnected;

-- name: GetRemoteSessionClientRevocationTargetByID :one
-- Everything the post-commit RFC 7009 revoke needs to address one upstream:
-- where to POST, and how to authenticate as the client the grant belongs to.
--
-- Deliberately does NOT filter on c.deleted / i.deleted, unlike every other
-- client lookup. Deleting a client or an issuer cascades a soft-delete to its
-- sessions, and telling the upstream about those tokens is exactly when
-- revocation matters most — a predicate on deleted would make the cascade
-- paths silently no-op. Safe because the only callers pass an id belonging to
-- rows they themselves just tombstoned; this is never reachable from a
-- request-supplied identifier.
SELECT
    c.client_id                            AS external_client_id,
    c.organization_id                      AS client_organization_id,
    c.client_secret_encrypted              AS client_secret_encrypted,
    c.client_secret_org_encrypted          AS client_secret_org_encrypted,
    c.token_endpoint_auth_method           AS token_endpoint_auth_method,
    c.token_endpoint_auth_audience_format  AS token_endpoint_auth_audience_format,
    c.json_web_key_set_id                  AS json_web_key_set_id,
    c.remote_session_issuer_id             AS remote_session_issuer_id,
    i.tunneled_mcp_server_id               AS tunneled_mcp_server_id,
    i.slug                                 AS issuer_slug,
    i.issuer                               AS issuer_url,
    i.metadata                             AS issuer_metadata,
    i.token_endpoint                       AS token_endpoint,
    i.revocation_endpoint                  AS revocation_endpoint,
    c.updated_at                           AS client_updated_at,
    i.updated_at                           AS issuer_updated_at
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @id;

-- name: ListRemoteSessionClientsForUserSessionIssuer :many
-- Joined client + issuer view used by the consent renderer and the
-- ChallengeManager. Returns one row per remote_session_client linked to
-- the given user_session_issuer through the join table. Resolves both the
-- project's own clients, organization-level clients belonging to its org,
-- and global catalog clients. Every tier still requires an explicit link to
-- the reachable user_session_issuer and a reachable upstream issuer.
--
-- organization_wide widens the project tier to every live project in the
-- organization, for a caller that belongs to no project: the organization
-- gateway, whose members span projects. It applies only to an
-- organization-level user_session_issuer, so a project's own issuer never
-- reaches another project's clients. A project's remote issuer is admitted
-- only alongside a client of that same project.
SELECT
    c.id                                   AS client_id,
    c.project_id                           AS client_project_id,
    c.client_id                            AS external_client_id,
    c.token_endpoint_auth_method           AS token_endpoint_auth_method,
    c.scope                                AS client_scope,
    c.audience                             AS client_audience,
    c.legacy_callback_url                  AS legacy_callback_url,
    c.forward_client_name                  AS forward_client_name,
    c.callback_base_url                    AS callback_base_url,
    c.resource_identifier                  AS resource_identifier,
    c.resource_name                        AS resource_name,
    c.resource_documentation               AS resource_documentation,
    c.resource_policy_uri                  AS resource_policy_uri,
    c.resource_tos_uri                     AS resource_tos_uri,
    c.client_secret_expires_at             AS client_secret_expires_at,
    c.upstream_rejected_at                 AS upstream_rejected_at,
    c.credential_owner                     AS credential_owner,
    c.remote_session_issuer_id             AS remote_session_issuer_id,
    i.tunneled_mcp_server_id               AS tunneled_mcp_server_id,
    i.slug                                 AS issuer_slug,
    i.name                                 AS issuer_name,
    i.registration_endpoint                AS issuer_registration_endpoint,
    i.logo_asset_id                        AS issuer_logo_asset_id,
    i.service_documentation                AS issuer_service_documentation,
    i.op_policy_uri                        AS issuer_op_policy_uri,
    i.op_tos_uri                           AS issuer_op_tos_uri,
    i.issuer                               AS issuer_url,
    i.authorization_endpoint               AS authorization_endpoint,
    i.token_endpoint                       AS token_endpoint,
    i.scopes_supported                     AS scopes_supported,
    i.scope_override                       AS scope_override,
    i.omit_scope_fallback                  AS omit_scope_fallback,
    i.code_challenge_methods_supported     AS code_challenge_methods_supported,
    i.resource_indicator_supported         AS resource_indicator_supported,
    i.authorization_response_iss_parameter_supported AS authorization_response_iss_parameter_supported,
    i.metadata                             AS issuer_metadata,
    i.passthrough                          AS passthrough,
    i.oidc                                 AS oidc,
    i.project_id                           AS issuer_project_id,
    i.organization_id                      AS issuer_organization_id,
    i.metadata_fetched_at                  AS metadata_fetched_at,
    i.metadata_last_error_at               AS metadata_last_error_at,
    i.metadata_last_error_url              AS metadata_last_error_url,
    (
      i.metadata IS NOT NULL AND (
        i.introspection_endpoint_auth_methods_supported IS NULL
        OR i.id_token_signing_alg_values_supported IS NULL
        OR i.claims_supported IS NULL
        OR i.backchannel_logout_supported IS NULL
        OR i.authorization_response_iss_parameter_supported IS NULL
        OR i.code_challenge_methods_supported IS NULL
        OR (jsonb_typeof(COALESCE(NULLIF(i.metadata->'authorization_grant_profiles_supported', 'null'::jsonb), '[]'::jsonb)) IS DISTINCT FROM 'array'
          OR COALESCE(NULLIF(i.metadata->'authorization_grant_profiles_supported', 'null'::jsonb), '[]'::jsonb) IS DISTINCT FROM to_jsonb(i.authorization_grant_profiles_supported)
        )
      )
    )::boolean                             AS metadata_needs_reprojection
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
JOIN user_session_issuers AS usi ON usi.id = @user_session_issuer_id
WHERE EXISTS (
    SELECT 1
    FROM mcp_server_remote_session_clients AS association
    JOIN mcp_servers AS placement ON placement.id = association.mcp_server_id
      AND placement.project_id = association.project_id AND NOT placement.deleted
    JOIN projects AS placement_project ON placement_project.id = placement.project_id
      AND placement_project.organization_id = association.organization_id AND NOT placement_project.deleted
    WHERE association.remote_session_client_id = c.id AND NOT association.deleted
      AND association.organization_id = sqlc.narg('organization_id')::text
      AND (placement.project_id = sqlc.narg('project_id')::uuid OR (@organization_wide::boolean AND usi.project_id IS NULL))
      AND (
        placement.user_session_issuer_id = usi.id
        OR EXISTS (
          SELECT 1 FROM meta_mcp_server_members AS membership
          JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
            AND gateway.project_id = membership.project_id AND gateway.organization_id = association.organization_id
            AND NOT gateway.deleted
          WHERE membership.mcp_server_id = placement.id AND membership.project_id = placement.project_id
            AND NOT membership.deleted AND gateway.user_session_issuer_id = usi.id
        )
        OR (usi.project_id IS NULL AND usi.organization_id = association.organization_id
          AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = association.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> usi.id
          ) AND NOT EXISTS (
            SELECT 1 FROM organization_features AS flag
            WHERE flag.organization_id = association.organization_id AND NOT flag.deleted
              AND flag.feature_name = 'organization_gateway_disabled'
          ))
      )
  )
  AND (
    c.project_id = sqlc.narg('project_id')::uuid
    OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = sqlc.narg('organization_id')::text))
    OR (@organization_wide::boolean AND usi.project_id IS NULL AND c.project_id IN (
      SELECT p.id FROM projects AS p WHERE p.organization_id = sqlc.narg('organization_id')::text AND p.deleted IS FALSE
    ))
  )
  AND (usi.project_id = sqlc.narg('project_id')::uuid OR (usi.project_id IS NULL AND usi.organization_id = sqlc.narg('organization_id')::text))
  AND (
    i.project_id = sqlc.narg('project_id')::uuid
    OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = sqlc.narg('organization_id')::text))
    OR (@organization_wide::boolean AND usi.project_id IS NULL AND i.project_id = c.project_id)
  )
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
  AND usi.deleted IS FALSE
ORDER BY c.id ASC;

-- name: ListRemoteSessionClientIDsForUserSessionIssuer :many
-- The clients bound to a user session issuer in the tenant, exactly as
-- ListRemoteSessionClientsForUserSessionIssuer admits them: the same tenancy
-- on client, issuer and user session issuer, and all three live. A login
-- decides whether its endpoint's resource belongs to the selected client
-- against this set of siblings, so a client whose issuer is gone must not
-- stand in the way of a live one.
SELECT c.id
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
JOIN user_session_issuers AS usi ON usi.id = @user_session_issuer_id
WHERE EXISTS (
    SELECT 1
    FROM mcp_server_remote_session_clients AS association
    JOIN mcp_servers AS placement ON placement.id = association.mcp_server_id
      AND placement.project_id = association.project_id AND NOT placement.deleted
    JOIN projects AS placement_project ON placement_project.id = placement.project_id
      AND placement_project.organization_id = association.organization_id AND NOT placement_project.deleted
    WHERE association.remote_session_client_id = c.id AND NOT association.deleted
      AND association.organization_id = @organization_id::text
      AND (placement.project_id = @project_id::uuid)
      AND (
        placement.user_session_issuer_id = usi.id
        OR EXISTS (
          SELECT 1 FROM meta_mcp_server_members AS membership
          JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
            AND gateway.project_id = membership.project_id AND gateway.organization_id = association.organization_id
            AND NOT gateway.deleted
          WHERE membership.mcp_server_id = placement.id AND membership.project_id = placement.project_id
            AND NOT membership.deleted AND gateway.user_session_issuer_id = usi.id
        )
        OR (usi.project_id IS NULL AND usi.organization_id = association.organization_id
          AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = association.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> usi.id
          ) AND NOT EXISTS (
            SELECT 1 FROM organization_features AS flag
            WHERE flag.organization_id = association.organization_id AND NOT flag.deleted
              AND flag.feature_name = 'organization_gateway_disabled'
          ))
      )
  )
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (i.project_id = @project_id::uuid OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = @organization_id::text)))
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
  AND usi.deleted IS FALSE
ORDER BY c.id ASC;

-- name: ListRemoteSessionClientIDsForUserSessionIssuers :many
-- Registrations directly associated with servers on each issuer and project.
-- Each pair's project must belong to the organization.
SELECT DISTINCT
    pair.user_session_issuer_id::uuid AS user_session_issuer_id,
    pair.project_id::uuid AS project_id,
    c.id AS client_id
FROM generate_subscripts(@user_session_issuer_ids::uuid[], 1) AS idx
CROSS JOIN LATERAL (
    SELECT (@user_session_issuer_ids::uuid[])[idx] AS user_session_issuer_id, (@project_ids::uuid[])[idx] AS project_id
) AS pair
JOIN projects AS p ON p.id = pair.project_id AND p.organization_id = @organization_id::text AND NOT p.deleted
JOIN user_session_issuers AS usi ON usi.id = pair.user_session_issuer_id AND NOT usi.deleted
JOIN mcp_servers AS server ON server.project_id = p.id AND server.user_session_issuer_id = usi.id AND NOT server.deleted
JOIN mcp_server_remote_session_clients AS link ON link.mcp_server_id = server.id
  AND link.project_id = p.id AND link.organization_id = p.organization_id AND NOT link.deleted
JOIN remote_session_clients AS c ON c.id = link.remote_session_client_id
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE (c.project_id = pair.project_id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND (usi.project_id = pair.project_id OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (i.project_id = pair.project_id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = @organization_id::text)))
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
ORDER BY 1, 2, 3;

-- name: GetRemoteURLForMcpServer :one
-- The upstream URL a remote-backed MCP server proxies to, which is the
-- protected resource its logins are for. No row for a tunneled or hosted server.
SELECT rms.url
FROM mcp_servers AS m
JOIN remote_mcp_servers AS rms ON rms.id = m.remote_mcp_server_id AND rms.project_id = m.project_id AND rms.deleted IS FALSE
WHERE m.id = @mcp_server_id
  AND m.project_id = @project_id
  AND m.deleted IS FALSE;

-- name: ListRemoteServerURLsForOfferedClient :many
-- Direct-login servers that actually offer the binding's registration. The
-- resource document is resolved from the target URL, not another offer's URL.
SELECT rms.url, COALESCE(rpr.metadata->>'resource', '')::text AS document_resource
FROM mcp_servers AS m
JOIN projects AS p ON p.id = m.project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE
JOIN remote_mcp_servers AS rms ON rms.id = m.remote_mcp_server_id AND rms.project_id = m.project_id AND rms.deleted IS FALSE
LEFT JOIN remote_protected_resources AS rpr ON rpr.project_id = m.project_id AND rpr.organization_id = p.organization_id AND rpr.resource_identifier = rms.url AND rpr.deleted IS FALSE
WHERE m.project_id = @project_id
  AND m.user_session_issuer_id = @user_session_issuer_id
  AND (sqlc.narg(mcp_server_id)::uuid IS NULL OR m.id = sqlc.narg(mcp_server_id)::uuid)
  AND m.deleted IS FALSE
  AND m.visibility <> 'disabled'
  AND EXISTS (
    SELECT 1
    FROM mcp_server_auth_clients AS offer
    JOIN mcp_auth_clients AS ac ON ac.id = offer.auth_client_id
      AND ac.organization_id = offer.organization_id
      AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      AND ac.deleted IS FALSE AND ac.enabled AND ac.client_type IN ('remote_session', 'service_account', 'ema')
    WHERE offer.mcp_server_id = m.id AND offer.project_id = m.project_id
      AND offer.organization_id = p.organization_id AND offer.deleted IS FALSE
      AND ac.remote_session_client_id = @remote_session_client_id
  );

-- name: ListRemoteSessionsByProjectID :many
-- A project can reach a session only when both its provenance issuer and its
-- remote client are in scope. An organization-tier issuer can be shared across
-- projects, but a project-tier client remains visible only to its owning
-- project. Organization-tier clients are visible throughout their organization.
-- Global clients (project_id and organization_id both NULL) stay visible from
-- every project because they form a tenantless catalog through which any project
-- may establish a session.
SELECT sqlc.embed(s),
  u.display_name AS subject_display_name,
  u.email AS subject_email
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN user_session_issuers AS usi ON usi.id = s.user_session_issuer_id
LEFT JOIN users AS u ON s.subject_urn = 'user:' || u.id AND u.deleted_at IS NULL
WHERE (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE
  AND (sqlc.narg('subject_urn')::text IS NULL OR s.subject_urn = sqlc.narg('subject_urn')::text)
  AND (sqlc.narg('remote_session_client_id')::uuid IS NULL OR s.remote_session_client_id = sqlc.narg('remote_session_client_id')::uuid)
  AND (sqlc.narg('cursor')::uuid IS NULL OR s.id < sqlc.narg('cursor')::uuid)
ORDER BY s.id DESC
LIMIT sqlc.arg('limit_value');

-- name: CountRemoteSessionSubjectsByClientID :one
-- Distinct people signed in through one client. Scoped like
-- ListRemoteSessionsByProjectID, plus the client's own live, reachable remote
-- issuer, so a count never reveals sessions this project cannot see. Only
-- human user: subjects count; API keys and anonymous callers are not people.
SELECT COUNT(DISTINCT s.subject_urn)::bigint AS subjects
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN remote_session_issuers AS ri ON ri.id = c.remote_session_issuer_id
JOIN user_session_issuers AS usi ON usi.id = s.user_session_issuer_id
WHERE (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND (ri.project_id = @project_id::uuid OR (ri.project_id IS NULL AND (ri.organization_id IS NULL OR ri.organization_id = @organization_id::text)))
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE
  AND ri.deleted IS FALSE
  AND s.subject_urn LIKE 'user:%'
  AND s.remote_session_client_id = @remote_session_client_id::uuid;

-- name: GetRemoteSessionByID :one
-- Both the provenance issuer and remote client must be reachable from the
-- caller's project. This keeps project-tier client credentials confined to
-- their owning project while preserving organization-tier and global clients.
SELECT s.*
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN user_session_issuers AS usi ON usi.id = s.user_session_issuer_id
WHERE s.id = @id
  AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE;

-- name: RevokeRemoteSession :one
-- Revocation uses the same issuer-and-client reachability boundary as reads.
-- The global-client arm is required so every readable session can also be
-- revoked, while project-tier client credentials stay confined to their owner.
UPDATE remote_sessions AS s
SET deleted_at = stamp.stamped_at,
    -- Tombstones keep credentials for upstream revocation but no identity.
    upstream_subject = NULL,
    upstream_email = NULL,
    upstream_display_name = NULL,
    identity_source = NULL,
    enrichment = NULL,
    -- The credential is gone, so nothing it was observed doing survives it.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_reason ELSE NULLIF(@ended_reason::text, '') END,
    ended_at = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN stamp.stamped_at END
FROM remote_session_clients AS c, user_session_issuers AS usi, (SELECT clock_timestamp() AS stamped_at) AS stamp
WHERE s.id = @id
  AND s.remote_session_client_id = c.id
  AND usi.id = s.user_session_issuer_id
  AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE
RETURNING s.*;

-- name: SoftDeleteRemoteSessionsBySubjectAndUserSessionIssuer :many
-- A revoked downstream session may retire a same-subject grant minted on its
-- issuer, or a grant reached by that exact downstream credential's live typed
-- choice. A shared registration or compatibility link is not consent.
-- Agent retries use the original timestamp without re-deciding current offers.
UPDATE remote_sessions AS s
SET deleted_at = COALESCE(s.deleted_at, sqlc.narg('revoked_at')::timestamptz, stamp.stamped_at),
    -- Tombstones keep credentials for upstream revocation but no identity.
    upstream_subject = NULL,
    upstream_email = NULL,
    upstream_display_name = NULL,
    identity_source = NULL,
    enrichment = NULL,
    -- The credential is gone, so nothing it was observed doing survives it.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = CASE WHEN @already_revoked::boolean OR (s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at)) THEN s.ended_reason ELSE NULLIF(@ended_reason::text, '') END,
    ended_at = CASE WHEN @already_revoked::boolean OR (s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at)) THEN s.ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN COALESCE(s.deleted_at, sqlc.narg('revoked_at')::timestamptz, stamp.stamped_at) END
FROM remote_session_clients AS c,
     user_session_issuers AS usi,
     (SELECT clock_timestamp() AS stamped_at) AS stamp
WHERE s.subject_urn = @subject_urn
  AND ((NOT @already_revoked::boolean AND s.deleted IS FALSE)
       OR (@already_revoked::boolean AND s.deleted_at = sqlc.narg('revoked_at')::timestamptz))
  AND c.id = s.remote_session_client_id
  -- No liveness predicate on usi: a revoke must never fail open.
  AND usi.id = @user_session_issuer_id
  AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (
    (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text))
    OR EXISTS (
      SELECT 1 FROM projects AS client_project
      WHERE client_project.id = c.project_id AND client_project.organization_id = @organization_id::text
        AND (client_project.id = @project_id::uuid OR @project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid)
    )
  )
  AND c.deleted IS FALSE
  AND EXISTS (
    SELECT 1 FROM user_session_issuers provenance
    LEFT JOIN projects origin ON origin.id = provenance.project_id
    WHERE provenance.id = s.user_session_issuer_id
      AND (origin.organization_id = @organization_id::text
           OR (provenance.project_id IS NULL AND provenance.organization_id = @organization_id::text))
  )
  AND (
    (@already_revoked::boolean AND EXISTS (
      SELECT 1 FROM user_sessions downstream
      WHERE downstream.id = ANY(@downstream_session_ids::uuid[]) AND downstream.subject_urn = s.subject_urn
        AND downstream.user_session_issuer_id = usi.id AND downstream.deleted_at = sqlc.narg('revoked_at')::timestamptz
    ))
    OR s.user_session_issuer_id = usi.id
    OR EXISTS (
      SELECT 1
      FROM user_sessions downstream
      JOIN upstream_client_selections choice
        ON choice.credential_kind = 'user_session'
       AND choice.credential_id = COALESCE(downstream.credential_id, downstream.id)
       AND choice.organization_id = @organization_id::text
       AND NOT choice.deleted AND NOT choice.no_auth
      JOIN projects p ON p.id = choice.project_id AND p.organization_id = choice.organization_id AND NOT p.deleted
      JOIN mcp_servers server ON server.id = choice.mcp_server_id AND server.project_id = p.id AND NOT server.deleted
      JOIN mcp_server_auth_clients offer ON offer.mcp_server_id = server.id AND offer.project_id = p.id
        AND offer.organization_id = p.organization_id AND offer.auth_client_id = choice.auth_client_id AND NOT offer.deleted
      JOIN mcp_auth_clients auth ON auth.id = offer.auth_client_id AND auth.organization_id = p.organization_id
        AND (auth.project_id IS NULL OR auth.project_id = p.id) AND NOT auth.deleted AND auth.enabled
        AND auth.client_type = 'remote_session' AND auth.remote_session_client_id = s.remote_session_client_id
        AND (c.project_id IS NULL OR c.project_id = p.id)
      JOIN remote_session_issuers provider ON provider.id = c.remote_session_issuer_id AND NOT provider.deleted
        AND (provider.project_id = p.id OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = p.organization_id)))
      WHERE downstream.id = ANY(@downstream_session_ids::uuid[])
        AND downstream.deleted AND downstream.user_session_issuer_id = usi.id AND downstream.subject_urn = s.subject_urn
        AND (downstream.project_id IS NULL OR downstream.project_id = p.id)
        AND (@project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR p.id = @project_id::uuid)
    )
  )
RETURNING s.id, s.remote_session_client_id, s.organization_id, s.access_token_encrypted, s.access_token_org_encrypted, s.refresh_token_encrypted, s.refresh_token_org_encrypted;

-- name: SoftDeleteRemoteSessionBySubjectAndClient :many
-- Untyped disconnect is limited to the subject's grant minted on this exact
-- issuer. Callers controlling a shared grant must use a live typed offer.
UPDATE remote_sessions AS s
SET deleted_at = stamp.stamped_at,
    -- Tombstones keep credentials for upstream revocation but no identity.
    upstream_subject = NULL,
    upstream_email = NULL,
    upstream_display_name = NULL,
    identity_source = NULL,
    enrichment = NULL,
    -- The credential is gone, so nothing it was observed doing survives it.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_reason ELSE NULLIF(@ended_reason::text, '') END,
    ended_at = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN stamp.stamped_at END
FROM remote_session_clients AS c, user_session_issuers AS usi, (SELECT clock_timestamp() AS stamped_at) AS stamp
WHERE s.subject_urn = @subject_urn
  AND s.remote_session_client_id = @remote_session_client_id
  AND c.id = s.remote_session_client_id
  AND usi.id = @user_session_issuer_id
  AND s.user_session_issuer_id = usi.id
  AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND c.deleted IS FALSE
  AND usi.deleted IS FALSE
  AND s.deleted IS FALSE
RETURNING s.id, s.remote_session_client_id, s.organization_id, s.access_token_encrypted, s.access_token_org_encrypted, s.refresh_token_encrypted, s.refresh_token_org_encrypted;

-- Best-effort refresh-grant keepalive. Each hourly workflow chain drains
-- cross-project batches. Claiming stamps an independent attempt clock before
-- any network call, so failed sessions rotate out for 24 hours instead of
-- pinning the oldest batch.
--
-- Automatic refresh is always on: every otherwise eligible session qualifies,
-- whatever its stored auto_refresh preference or organization features.
--
-- A live typed offer reaches the offering server's sign-in and the sign-in
-- recorded on the grant. Each requires a live subject session. The source
-- issuer records consent provenance, so an eligible sibling can keep the
-- grant alive after that source issuer is deleted. The registration and its
-- provider must be in the offering project's or organization's reach.
-- A live agent attachment does not require a browser session.

-- Attachments follow the current grant generation on the same pinned row;
-- never compare the attachment's recorded attach-time generation here. The
-- worker fences the current row and generation before releasing material.
-- name: ClaimDueRemoteSessionRefreshCandidates :many
WITH due AS (
  -- A live typed offer plus a live subject session, or a live attachment
  -- to this exact row, can keep the grant alive.
  -- The source issuer records consent provenance; another live issuer in the
  -- same scope can still present a typed offer.
  SELECT s.id, s.updated_at, elig.organization_id, i.token_endpoint
  FROM remote_sessions AS s
  JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id AND c.deleted IS FALSE
  JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id AND i.deleted IS FALSE
  LEFT JOIN projects AS cp ON cp.id = c.project_id AND cp.deleted IS FALSE
  CROSS JOIN LATERAL (
    -- A project-tier issuer takes its organization from its project; an
    -- organization-tier issuer has no project and carries it on the row.
    SELECT COALESCE(p.organization_id, usi.organization_id) AS organization_id
    FROM (
      SELECT b.user_session_issuer_id, TRUE AS attached, bp.id AS reach_project_id, NULL::uuid AS offered_server_id
      FROM principal_remote_session_bindings AS b
      JOIN projects AS bp ON bp.id = b.project_id AND bp.organization_id = b.organization_id AND bp.deleted IS FALSE
      JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
      JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
      JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
        AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
      JOIN user_session_issuers AS source ON source.id = s.user_session_issuer_id AND source.deleted IS FALSE
      JOIN user_session_issuers AS target ON target.id = b.user_session_issuer_id AND target.deleted IS FALSE
      WHERE b.remote_session_id = s.id
        AND b.remote_session_client_id = c.id
        AND b.organization_id = bp.organization_id
        AND b.revoked_at IS NULL
        AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
        AND a.owner_reassignment_required_at IS NULL
        AND EXISTS (SELECT 1 FROM users lender JOIN organization_user_relationships lm ON lm.user_id = lender.id AND lm.organization_id = a.organization_id AND lm.deleted_at IS NULL WHERE 'user:' || lender.id = s.subject_urn AND lender.deleted_at IS NULL)
        AND b.attached_by_subject_id = s.subject_urn
        AND (target.project_id = bp.id OR (target.project_id IS NULL AND target.organization_id = bp.organization_id))
        AND (source.project_id = bp.id OR (source.project_id IS NULL AND source.organization_id = bp.organization_id))
        AND (c.project_id = bp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = bp.organization_id)))
        AND (i.project_id = bp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = bp.organization_id)))
      UNION
      -- Hosted OAuth is reached only through an exact, unambiguous placement.
      SELECT sign_in.id, FALSE, hosted.project_id, hosted.id
      FROM mcp_server_remote_session_clients AS assignment
      JOIN mcp_servers AS hosted ON hosted.id = assignment.mcp_server_id
        AND hosted.project_id = assignment.project_id AND hosted.toolset_id IS NOT NULL AND NOT hosted.deleted
        AND hosted.visibility IN ('public', 'private') AND c.credential_owner = 'subject'
      JOIN projects AS hp ON hp.id = hosted.project_id AND hp.organization_id = assignment.organization_id AND NOT hp.deleted
      JOIN organization_metadata AS ho ON ho.id = hp.organization_id AND ho.disabled_at IS NULL
      JOIN user_session_issuers AS sign_in ON sign_in.id = s.user_session_issuer_id AND NOT sign_in.deleted
      LEFT JOIN projects AS sp ON sp.id = sign_in.project_id AND NOT sp.deleted
      WHERE assignment.remote_session_client_id = c.id AND NOT assignment.deleted
        AND COALESCE(sp.organization_id, sign_in.organization_id) = hp.organization_id
        AND (c.project_id = hp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = hp.organization_id)))
        AND (i.project_id = hp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = hp.organization_id)))
        AND NOT i.deleted
        AND NOT EXISTS (
          SELECT 1 FROM mcp_server_remote_session_clients AS sibling
          WHERE sibling.mcp_server_id = hosted.id AND sibling.project_id = hosted.project_id
            AND sibling.organization_id = hp.organization_id AND NOT sibling.deleted
            AND sibling.remote_session_client_id <> c.id
        )
        AND (
          sign_in.id = hosted.user_session_issuer_id
          OR (sign_in.project_id IS NULL AND NOT EXISTS (
            SELECT 1 FROM organization_features AS disabled
            WHERE disabled.organization_id = hp.organization_id AND NOT disabled.deleted
              AND disabled.feature_name = 'organization_gateway_disabled'
          ) AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = hp.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> sign_in.id
          ))
          OR EXISTS (
            SELECT 1 FROM meta_mcp_server_members AS membership
            JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
              AND gateway.project_id = membership.project_id AND NOT gateway.deleted
            WHERE membership.mcp_server_id = hosted.id AND membership.project_id = hosted.project_id
              AND NOT membership.deleted AND gateway.user_session_issuer_id = sign_in.id
          )
        )
        AND COALESCE(s.resource, '') = ''
      UNION
      SELECT reached.id, FALSE, offer.project_id, offering.id
      FROM user_session_issuers AS minted_by
      LEFT JOIN projects AS minted_project ON minted_project.id = minted_by.project_id
      JOIN mcp_auth_clients AS ac ON ac.organization_id = COALESCE(minted_project.organization_id, minted_by.organization_id)
        AND ac.remote_session_client_id = c.id AND ac.enabled AND ac.deleted IS FALSE
        AND ac.client_type IN ('remote_session', 'ema')
      JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
        AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      JOIN mcp_servers AS offering ON offering.id = offer.mcp_server_id AND offering.project_id = offer.project_id AND offering.deleted IS FALSE
      JOIN projects AS offering_project ON offering_project.id = offer.project_id
        AND offering_project.organization_id = offer.organization_id AND offering_project.deleted IS FALSE
      JOIN user_session_issuers AS reached ON reached.id IN (offering.user_session_issuer_id, minted_by.id) AND reached.deleted IS FALSE
      LEFT JOIN projects AS reached_project ON reached_project.id = reached.project_id
      WHERE minted_by.id = s.user_session_issuer_id
        AND COALESCE(reached_project.organization_id, reached.organization_id) = ac.organization_id
        AND (c.project_id = offer.project_id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = ac.organization_id)))
        AND (i.project_id = offer.project_id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = ac.organization_id)))
        AND i.deleted IS FALSE
    ) AS reach
    JOIN user_session_issuers AS usi ON usi.id = reach.user_session_issuer_id AND usi.deleted IS FALSE
    LEFT JOIN projects AS p ON p.id = usi.project_id AND p.deleted IS FALSE
    WHERE
      -- The LEFT JOIN does not scope deleted projects on its own.
      (usi.project_id IS NULL OR p.id IS NOT NULL)
      -- The bound issuer must be entitled to the client under the same
      -- tenancy rule the interactive surfaces apply (its project's own
      -- clients, org-level clients of its organization, or clients from the
      -- tenantless global catalog), so a binding row that ever crossed
      -- tenants cannot keep this credential alive for a foreign organization.
      -- An organization-tier issuer can also reach clients
      -- owned by a live project in its organization.
      AND (
        (c.project_id IS NOT NULL AND (c.project_id = usi.project_id OR (usi.project_id IS NULL AND cp.organization_id = usi.organization_id)))
        OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = COALESCE(p.organization_id, usi.organization_id)))
      )
      -- A direct binding does not validate the upstream provider's ownership.
      -- Only the client's own project or an org/global provider available to
      -- this tenant may receive the stored refresh token.
      AND (
        i.project_id = c.project_id
        OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = COALESCE(p.organization_id, usi.organization_id)))
      )
      AND (reach.attached
        -- With the member refresh rollout set, a person who is still a member of
        -- the organization keeps the grant refreshing without a live sign-in,
        -- inside the client's inactivity timeout (enforced by the stored
        -- deadline) or, when the client sets none, the default window since
        -- last use. A grant not used since it was authorized counts as used at the
        -- later of its authorization and the rollout time.
        OR (
          sqlc.narg('member_refresh_rollout_at')::timestamptz IS NOT NULL
          AND s.subject_urn LIKE 'user:%'
          AND (
            s.session_idle_expires_at IS NOT NULL
            OR COALESCE(s.last_used_at, GREATEST(s.authorized_at, sqlc.narg('member_refresh_rollout_at')::timestamptz)) > @member_refresh_idle_cutoff::timestamptz
          )
          AND EXISTS (
            SELECT 1 FROM users AS member_user
            JOIN organization_user_relationships AS member_rel ON member_rel.user_id = member_user.id
              AND member_rel.organization_id = COALESCE(p.organization_id, usi.organization_id)
              AND member_rel.deleted_at IS NULL
            WHERE 'user:' || member_user.id = s.subject_urn AND member_user.deleted_at IS NULL
              -- An administrator's sign-in revocation after the grant was last used
              -- or authorized ends this path until the person uses or re-authorizes it.
              AND NOT EXISTS (
                SELECT 1 FROM sign_in_revocation_cutoffs AS member_cutoff
                WHERE member_cutoff.organization_id = member_rel.organization_id
                  AND member_cutoff.user_id = member_user.id
                  AND member_cutoff.cutoff_at >= COALESCE(s.last_used_at, s.authorized_at, s.created_at)
              )
          )
          AND EXISTS (
            SELECT 1 FROM organization_metadata AS member_org
            WHERE member_org.id = COALESCE(p.organization_id, usi.organization_id) AND member_org.disabled_at IS NULL
          )
        )
        OR EXISTS (
          SELECT 1 FROM user_sessions AS gs
          WHERE gs.user_session_issuer_id = usi.id
            AND gs.subject_urn = s.subject_urn
            AND gs.deleted IS FALSE
            AND gs.refresh_expires_at > @now_ts::timestamptz
      ))
      AND EXISTS (
        SELECT 1 FROM organization_metadata AS o
        WHERE o.id = COALESCE(p.organization_id, usi.organization_id) AND o.disabled_at IS NULL
      )
    -- Reach that qualified before the member rule picks the organization.
    ORDER BY (reach.attached OR EXISTS (SELECT 1 FROM user_sessions AS gs WHERE gs.user_session_issuer_id = usi.id AND gs.subject_urn = s.subject_urn AND gs.deleted IS FALSE AND gs.refresh_expires_at > @now_ts::timestamptz)) DESC, usi.id
    LIMIT 1
  ) AS elig
  WHERE s.deleted IS FALSE
    AND (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
    AND (s.authorization_expires_at IS NULL OR s.authorization_expires_at > @now_ts::timestamptz)
    AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > @now_ts::timestamptz)
    AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > @now_ts::timestamptz)
    AND (s.session_expires_at IS NULL OR s.session_expires_at > @now_ts::timestamptz)
    AND s.updated_at <= @keepalive_cutoff::timestamptz
    AND (
      s.last_refresh_attempt_at IS NULL
      OR s.last_refresh_attempt_at <= @attempt_cutoff::timestamptz
    )

  ORDER BY s.updated_at, s.id
  LIMIT @limit_value
  FOR UPDATE OF s SKIP LOCKED
),
claimed AS (
  UPDATE remote_sessions AS s
  SET last_refresh_attempt_at = @now_ts::timestamptz
  FROM due
  WHERE s.id = due.id
  RETURNING s.id, due.updated_at, due.organization_id, due.token_endpoint
)
SELECT id, organization_id, token_endpoint
FROM claimed
ORDER BY updated_at, id;

-- name: GetDueRemoteSessionRefreshCandidate :one
-- Authoritative re-check immediately before a scheduled refresh: the row was
-- claimed earlier in the pass and may have been refreshed, revoked, or re-linked
-- since. No row means "no longer due" — the activity records a skip.
-- The worker calls it again after blocking setup, just before the provider POST.
SELECT sqlc.embed(s), c.project_id AS client_project_id, eligible.resources,
  -- The earlier of the grant's stored deadlines, past which the grant must
  -- not be presented; NULL when it has neither. When only the member rule
  -- qualifies and the client sets no inactivity timeout, the end of the
  -- default window since last use bounds it too.
  LEAST(s.session_idle_expires_at, s.session_expires_at,
    CASE WHEN NOT eligible.any_legacy_reach AND s.session_idle_expires_at IS NULL
      THEN COALESCE(s.last_used_at, GREATEST(s.authorized_at, sqlc.narg('member_refresh_rollout_at')::timestamptz))
        + (CAST(@now_ts AS timestamptz) - CAST(@member_refresh_idle_cutoff AS timestamptz))
    END)::timestamptz AS lifetime_deadline
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id AND c.deleted IS FALSE
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id AND i.deleted IS FALSE
LEFT JOIN projects AS cp ON cp.id = c.project_id AND cp.deleted IS FALSE
CROSS JOIN LATERAL (
  -- Reach that qualified before the member rule (an attachment or a live
  -- sign-in) chooses the resource whenever it exists, so turning the member
  -- rule on never changes the resource of a grant that already refreshed.
  SELECT (CASE WHEN bool_or(eligible_reach.legacy_reach)
    THEN CASE WHEN count(*) FILTER (WHERE NOT eligible_reach.attached AND eligible_reach.legacy_reach) > 0
      THEN COALESCE(array_agg(DISTINCT COALESCE(r.url, t.resource_identifier))
        FILTER (WHERE NOT eligible_reach.attached AND eligible_reach.legacy_reach AND (r.url IS NOT NULL OR t.resource_identifier IS NOT NULL)), '{}'::text[])
      ELSE COALESCE(array_agg(DISTINCT COALESCE(r.url, t.resource_identifier))
        FILTER (WHERE eligible_reach.attached AND eligible_reach.legacy_reach AND (r.url IS NOT NULL OR t.resource_identifier IS NOT NULL)), '{}'::text[])
      END
    ELSE CASE WHEN count(*) FILTER (WHERE NOT eligible_reach.attached AND TRUE) > 0
      THEN COALESCE(array_agg(DISTINCT COALESCE(r.url, t.resource_identifier))
        FILTER (WHERE NOT eligible_reach.attached AND TRUE AND (r.url IS NOT NULL OR t.resource_identifier IS NOT NULL)), '{}'::text[])
      ELSE COALESCE(array_agg(DISTINCT COALESCE(r.url, t.resource_identifier))
        FILTER (WHERE eligible_reach.attached AND TRUE AND (r.url IS NOT NULL OR t.resource_identifier IS NOT NULL)), '{}'::text[])
      END
    END)::text[] AS resources,
    COALESCE(bool_or(eligible_reach.legacy_reach), FALSE)::boolean AS any_legacy_reach
  FROM (
    SELECT reach.*,
      (reach.attached OR EXISTS (SELECT 1 FROM user_sessions AS gs WHERE gs.user_session_issuer_id = usi.id AND gs.subject_urn = s.subject_urn AND gs.deleted IS FALSE AND gs.refresh_expires_at > @now_ts::timestamptz)) AS legacy_reach
    FROM (
      SELECT b.user_session_issuer_id, TRUE AS attached, bp.id AS reach_project_id, NULL::uuid AS offered_server_id
      FROM principal_remote_session_bindings AS b
      JOIN projects AS bp ON bp.id = b.project_id AND bp.organization_id = b.organization_id AND bp.deleted IS FALSE
      JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
      JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
      JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
        AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
      JOIN user_session_issuers AS source ON source.id = s.user_session_issuer_id AND source.deleted IS FALSE
      JOIN user_session_issuers AS target ON target.id = b.user_session_issuer_id AND target.deleted IS FALSE
      WHERE b.remote_session_id = s.id
        AND b.remote_session_client_id = c.id
        AND b.organization_id = bp.organization_id
        AND b.revoked_at IS NULL
        AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
        AND a.owner_reassignment_required_at IS NULL
        AND EXISTS (SELECT 1 FROM users lender JOIN organization_user_relationships lm ON lm.user_id = lender.id AND lm.organization_id = a.organization_id AND lm.deleted_at IS NULL WHERE 'user:' || lender.id = s.subject_urn AND lender.deleted_at IS NULL)
        AND b.attached_by_subject_id = s.subject_urn
        AND (target.project_id = bp.id OR (target.project_id IS NULL AND target.organization_id = bp.organization_id))
        AND (source.project_id = bp.id OR (source.project_id IS NULL AND source.organization_id = bp.organization_id))
        AND (c.project_id = bp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = bp.organization_id)))
        AND (i.project_id = bp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = bp.organization_id)))
      UNION
      -- Hosted OAuth is reached only through an exact, unambiguous placement.
      SELECT sign_in.id, FALSE, hosted.project_id, hosted.id
      FROM mcp_server_remote_session_clients AS assignment
      JOIN mcp_servers AS hosted ON hosted.id = assignment.mcp_server_id
        AND hosted.project_id = assignment.project_id AND hosted.toolset_id IS NOT NULL AND NOT hosted.deleted
        AND hosted.visibility IN ('public', 'private') AND c.credential_owner = 'subject'
      JOIN projects AS hp ON hp.id = hosted.project_id AND hp.organization_id = assignment.organization_id AND NOT hp.deleted
      JOIN organization_metadata AS ho ON ho.id = hp.organization_id AND ho.disabled_at IS NULL
      JOIN user_session_issuers AS sign_in ON sign_in.id = s.user_session_issuer_id AND NOT sign_in.deleted
      LEFT JOIN projects AS sp ON sp.id = sign_in.project_id AND NOT sp.deleted
      WHERE assignment.remote_session_client_id = c.id AND NOT assignment.deleted
        AND COALESCE(sp.organization_id, sign_in.organization_id) = hp.organization_id
        AND (c.project_id = hp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = hp.organization_id)))
        AND (i.project_id = hp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = hp.organization_id)))
        AND NOT i.deleted
        AND NOT EXISTS (
          SELECT 1 FROM mcp_server_remote_session_clients AS sibling
          WHERE sibling.mcp_server_id = hosted.id AND sibling.project_id = hosted.project_id
            AND sibling.organization_id = hp.organization_id AND NOT sibling.deleted
            AND sibling.remote_session_client_id <> c.id
        )
        AND (
          sign_in.id = hosted.user_session_issuer_id
          OR (sign_in.project_id IS NULL AND NOT EXISTS (
            SELECT 1 FROM organization_features AS disabled
            WHERE disabled.organization_id = hp.organization_id AND NOT disabled.deleted
              AND disabled.feature_name = 'organization_gateway_disabled'
          ) AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = hp.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> sign_in.id
          ))
          OR EXISTS (
            SELECT 1 FROM meta_mcp_server_members AS membership
            JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
              AND gateway.project_id = membership.project_id AND NOT gateway.deleted
            WHERE membership.mcp_server_id = hosted.id AND membership.project_id = hosted.project_id
              AND NOT membership.deleted AND gateway.user_session_issuer_id = sign_in.id
          )
        )
        AND COALESCE(s.resource, '') = ''
      UNION
      SELECT reached.id, FALSE, offer.project_id, offering.id
      FROM user_session_issuers AS minted_by
      LEFT JOIN projects AS minted_project ON minted_project.id = minted_by.project_id
      JOIN mcp_auth_clients AS ac ON ac.organization_id = COALESCE(minted_project.organization_id, minted_by.organization_id)
        AND ac.remote_session_client_id = c.id AND ac.enabled AND ac.deleted IS FALSE
        AND ac.client_type IN ('remote_session', 'ema')
      JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
        AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      JOIN mcp_servers AS offering ON offering.id = offer.mcp_server_id AND offering.project_id = offer.project_id AND offering.deleted IS FALSE
      JOIN projects AS offering_project ON offering_project.id = offer.project_id
        AND offering_project.organization_id = offer.organization_id AND offering_project.deleted IS FALSE
      JOIN user_session_issuers AS reached ON reached.id IN (offering.user_session_issuer_id, minted_by.id) AND reached.deleted IS FALSE
      LEFT JOIN projects AS reached_project ON reached_project.id = reached.project_id
      WHERE minted_by.id = s.user_session_issuer_id
        AND COALESCE(reached_project.organization_id, reached.organization_id) = ac.organization_id
        AND (c.project_id = offer.project_id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = ac.organization_id)))
        AND (i.project_id = offer.project_id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = ac.organization_id)))
        AND i.deleted IS FALSE
    ) AS reach
    JOIN user_session_issuers AS usi ON usi.id = reach.user_session_issuer_id AND usi.deleted IS FALSE
    LEFT JOIN projects AS p ON p.id = usi.project_id AND p.deleted IS FALSE
    WHERE
      -- The LEFT JOIN does not scope deleted projects on its own.
      (usi.project_id IS NULL OR p.id IS NOT NULL)
      AND COALESCE(p.organization_id, usi.organization_id) = @organization_id
      AND (
        (c.project_id IS NOT NULL AND (c.project_id = usi.project_id OR (usi.project_id IS NULL AND cp.organization_id = usi.organization_id)))
        OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = COALESCE(p.organization_id, usi.organization_id)))
      )
      -- A direct binding does not validate the upstream provider's ownership.
      -- Only the client's own project or an org/global provider available to
      -- this tenant may receive the stored refresh token.
      AND (
        i.project_id = c.project_id
        OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = COALESCE(p.organization_id, usi.organization_id)))
      )
      AND (reach.attached
        -- With the member refresh rollout set, a person who is still a member of
        -- the organization keeps the grant refreshing without a live sign-in,
        -- inside the client's inactivity timeout (enforced by the stored
        -- deadline) or, when the client sets none, the default window since
        -- last use. A grant not used since it was authorized counts as used at the
        -- later of its authorization and the rollout time.
        OR (
          sqlc.narg('member_refresh_rollout_at')::timestamptz IS NOT NULL
          AND s.subject_urn LIKE 'user:%'
          AND (
            s.session_idle_expires_at IS NOT NULL
            OR COALESCE(s.last_used_at, GREATEST(s.authorized_at, sqlc.narg('member_refresh_rollout_at')::timestamptz)) > @member_refresh_idle_cutoff::timestamptz
          )
          AND EXISTS (
            SELECT 1 FROM users AS member_user
            JOIN organization_user_relationships AS member_rel ON member_rel.user_id = member_user.id
              AND member_rel.organization_id = COALESCE(p.organization_id, usi.organization_id)
              AND member_rel.deleted_at IS NULL
            WHERE 'user:' || member_user.id = s.subject_urn AND member_user.deleted_at IS NULL
              -- An administrator's sign-in revocation after the grant was last used
              -- or authorized ends this path until the person uses or re-authorizes it.
              AND NOT EXISTS (
                SELECT 1 FROM sign_in_revocation_cutoffs AS member_cutoff
                WHERE member_cutoff.organization_id = member_rel.organization_id
                  AND member_cutoff.user_id = member_user.id
                  AND member_cutoff.cutoff_at >= COALESCE(s.last_used_at, s.authorized_at, s.created_at)
              )
          )
          AND EXISTS (
            SELECT 1 FROM organization_metadata AS member_org
            WHERE member_org.id = COALESCE(p.organization_id, usi.organization_id) AND member_org.disabled_at IS NULL
          )
        )
        OR EXISTS (
          SELECT 1 FROM user_sessions AS gs
          WHERE gs.user_session_issuer_id = usi.id
            AND gs.subject_urn = s.subject_urn
            AND gs.deleted IS FALSE
            AND gs.refresh_expires_at > @now_ts::timestamptz
      ))
      AND EXISTS (
        SELECT 1 FROM organization_metadata AS o
        WHERE o.id = COALESCE(p.organization_id, usi.organization_id) AND o.disabled_at IS NULL
      )
  ) AS eligible_reach
  LEFT JOIN mcp_server_remote_session_clients AS association
    ON eligible_reach.attached AND association.project_id = eligible_reach.reach_project_id
    AND association.organization_id = @organization_id
    AND association.remote_session_client_id = c.id AND association.deleted IS FALSE
  LEFT JOIN mcp_servers AS server ON server.id = COALESCE(eligible_reach.offered_server_id, association.mcp_server_id)
    AND server.project_id = eligible_reach.reach_project_id AND server.deleted IS FALSE
    AND (NOT eligible_reach.attached OR server.user_session_issuer_id = eligible_reach.user_session_issuer_id)
  LEFT JOIN remote_mcp_servers AS r ON r.id = server.remote_mcp_server_id AND r.project_id = server.project_id AND r.deleted IS FALSE
  LEFT JOIN tunneled_mcp_servers AS t ON t.id = server.tunneled_mcp_server_id AND t.project_id = server.project_id AND t.deleted IS FALSE
  HAVING count(*) > 0
) AS eligible
WHERE s.id = @id
  AND s.deleted IS FALSE
  AND (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
  AND (s.authorization_expires_at IS NULL OR s.authorization_expires_at > @now_ts::timestamptz)
  AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > @now_ts::timestamptz)
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > @now_ts::timestamptz)
  AND (s.session_expires_at IS NULL OR s.session_expires_at > @now_ts::timestamptz)
  AND s.updated_at <= @keepalive_cutoff::timestamptz;

-- Idle re-check (AIM-261): grants with no refresh token or expiry are presented to their upstream on a slow cadence, since the refresh sweep never touches them.

-- name: ClaimDueRemoteSessionRecheckCandidates :many
-- Due once the verdict (or, before any, the grant) is older than the interval and no claim lease is live; last_refresh_attempt_at is the lease.
-- Routability is the population: a bound issuer entitled to the client (project client under its own or an org-tier issuer of its org; org client under either), with a live Speakeasy session or an exact attachment for the subject. Reach comes from a live offer or exact attachment.
-- Rejected and inactive grants stay in the population while their offer/session or attachment is live.
-- Every organization the grant is eligible under comes back, so the probe can try each one's endpoints; excluded_hosts skips issuer hosts this pass already found rate limited.
WITH due AS (
  SELECT s.id, s.updated_at, COALESCE(s.last_validated_at, s.created_at) AS due_at, elig.organization_ids, i.issuer AS issuer_url
  FROM remote_sessions AS s
  JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id AND c.deleted IS FALSE
  JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id AND i.deleted IS FALSE
  LEFT JOIN projects AS cp ON cp.id = c.project_id AND cp.deleted IS FALSE
  CROSS JOIN LATERAL (
    -- Reach that qualified before the member rule picks the organizations.
    SELECT COALESCE(
      array_agg(DISTINCT COALESCE(p.organization_id, usi.organization_id)) FILTER (WHERE (reach.attached OR EXISTS (SELECT 1 FROM user_sessions AS gs WHERE gs.user_session_issuer_id = usi.id AND gs.subject_urn = s.subject_urn AND gs.deleted IS FALSE AND gs.refresh_expires_at > @now_ts::timestamptz))),
      array_agg(DISTINCT COALESCE(p.organization_id, usi.organization_id))
    )::text[] AS organization_ids
    FROM (
      SELECT b.user_session_issuer_id, TRUE AS attached, bp.id AS reach_project_id, NULL::uuid AS offered_server_id
      FROM principal_remote_session_bindings AS b
      JOIN projects AS bp ON bp.id = b.project_id AND bp.organization_id = b.organization_id AND bp.deleted IS FALSE
      JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
      JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
      JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
        AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
      JOIN user_session_issuers AS source ON source.id = s.user_session_issuer_id AND source.deleted IS FALSE
      JOIN user_session_issuers AS target ON target.id = b.user_session_issuer_id AND target.deleted IS FALSE
      WHERE b.remote_session_id = s.id
        AND b.remote_session_client_id = c.id
        AND b.organization_id = bp.organization_id
        AND b.revoked_at IS NULL
        AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
        AND a.owner_reassignment_required_at IS NULL
        AND EXISTS (SELECT 1 FROM users lender JOIN organization_user_relationships lm ON lm.user_id = lender.id AND lm.organization_id = a.organization_id AND lm.deleted_at IS NULL WHERE 'user:' || lender.id = s.subject_urn AND lender.deleted_at IS NULL)
        AND b.attached_by_subject_id = s.subject_urn
        AND (target.project_id = bp.id OR (target.project_id IS NULL AND target.organization_id = bp.organization_id))
        AND (source.project_id = bp.id OR (source.project_id IS NULL AND source.organization_id = bp.organization_id))
        AND (c.project_id = bp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = bp.organization_id)))
        AND (i.project_id = bp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = bp.organization_id)))
      UNION
      -- Hosted OAuth is reached only through an exact, unambiguous placement.
      SELECT sign_in.id, FALSE, hosted.project_id, hosted.id
      FROM mcp_server_remote_session_clients AS assignment
      JOIN mcp_servers AS hosted ON hosted.id = assignment.mcp_server_id
        AND hosted.project_id = assignment.project_id AND hosted.toolset_id IS NOT NULL AND NOT hosted.deleted
        AND hosted.visibility IN ('public', 'private') AND c.credential_owner = 'subject'
      JOIN projects AS hp ON hp.id = hosted.project_id AND hp.organization_id = assignment.organization_id AND NOT hp.deleted
      JOIN organization_metadata AS ho ON ho.id = hp.organization_id AND ho.disabled_at IS NULL
      JOIN user_session_issuers AS sign_in ON sign_in.id = s.user_session_issuer_id AND NOT sign_in.deleted
      LEFT JOIN projects AS sp ON sp.id = sign_in.project_id AND NOT sp.deleted
      WHERE assignment.remote_session_client_id = c.id AND NOT assignment.deleted
        AND COALESCE(sp.organization_id, sign_in.organization_id) = hp.organization_id
        AND (c.project_id = hp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = hp.organization_id)))
        AND (i.project_id = hp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = hp.organization_id)))
        AND NOT i.deleted
        AND NOT EXISTS (
          SELECT 1 FROM mcp_server_remote_session_clients AS sibling
          WHERE sibling.mcp_server_id = hosted.id AND sibling.project_id = hosted.project_id
            AND sibling.organization_id = hp.organization_id AND NOT sibling.deleted
            AND sibling.remote_session_client_id <> c.id
        )
        AND (
          sign_in.id = hosted.user_session_issuer_id
          OR (sign_in.project_id IS NULL AND NOT EXISTS (
            SELECT 1 FROM organization_features AS disabled
            WHERE disabled.organization_id = hp.organization_id AND NOT disabled.deleted
              AND disabled.feature_name = 'organization_gateway_disabled'
          ) AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = hp.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> sign_in.id
          ))
          OR EXISTS (
            SELECT 1 FROM meta_mcp_server_members AS membership
            JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
              AND gateway.project_id = membership.project_id AND NOT gateway.deleted
            WHERE membership.mcp_server_id = hosted.id AND membership.project_id = hosted.project_id
              AND NOT membership.deleted AND gateway.user_session_issuer_id = sign_in.id
          )
        )
        AND COALESCE(s.resource, '') = ''
      UNION
      SELECT reached.id, FALSE, offer.project_id, offering.id
      FROM user_session_issuers AS minted_by
      LEFT JOIN projects AS minted_project ON minted_project.id = minted_by.project_id
      JOIN mcp_auth_clients AS ac ON ac.organization_id = COALESCE(minted_project.organization_id, minted_by.organization_id)
        AND ac.remote_session_client_id = c.id AND ac.enabled AND ac.deleted IS FALSE
        AND ac.client_type IN ('remote_session', 'ema')
      JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
        AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      JOIN mcp_servers AS offering ON offering.id = offer.mcp_server_id AND offering.project_id = offer.project_id AND offering.deleted IS FALSE
      JOIN projects AS offering_project ON offering_project.id = offer.project_id
        AND offering_project.organization_id = offer.organization_id AND offering_project.deleted IS FALSE
      JOIN user_session_issuers AS reached ON reached.id IN (offering.user_session_issuer_id, minted_by.id) AND reached.deleted IS FALSE
      LEFT JOIN projects AS reached_project ON reached_project.id = reached.project_id
      WHERE minted_by.id = s.user_session_issuer_id
        AND COALESCE(reached_project.organization_id, reached.organization_id) = ac.organization_id
        AND (c.project_id = offer.project_id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = ac.organization_id)))
        AND (i.project_id = offer.project_id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = ac.organization_id)))
        AND i.deleted IS FALSE
    ) AS reach
    JOIN user_session_issuers AS usi ON usi.id = reach.user_session_issuer_id AND usi.deleted IS FALSE
    LEFT JOIN projects AS p ON p.id = usi.project_id AND p.deleted IS FALSE
    WHERE (usi.project_id IS NULL OR p.id IS NOT NULL)
      AND (
        (c.project_id IS NOT NULL AND (c.project_id = usi.project_id OR (usi.project_id IS NULL AND cp.organization_id = usi.organization_id)))
        OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = COALESCE(p.organization_id, usi.organization_id)))
      )
      AND (reach.attached
        -- With the member refresh rollout set, a person who is still a member of
        -- the organization keeps the grant refreshing without a live sign-in,
        -- inside the client's inactivity timeout (enforced by the stored
        -- deadline) or, when the client sets none, the default window since
        -- last use. A grant not used since it was authorized counts as used at the
        -- later of its authorization and the rollout time.
        OR (
          sqlc.narg('member_refresh_rollout_at')::timestamptz IS NOT NULL
          AND s.subject_urn LIKE 'user:%'
          AND (
            s.session_idle_expires_at IS NOT NULL
            OR COALESCE(s.last_used_at, GREATEST(s.authorized_at, sqlc.narg('member_refresh_rollout_at')::timestamptz)) > @member_refresh_idle_cutoff::timestamptz
          )
          AND EXISTS (
            SELECT 1 FROM users AS member_user
            JOIN organization_user_relationships AS member_rel ON member_rel.user_id = member_user.id
              AND member_rel.organization_id = COALESCE(p.organization_id, usi.organization_id)
              AND member_rel.deleted_at IS NULL
            WHERE 'user:' || member_user.id = s.subject_urn AND member_user.deleted_at IS NULL
              -- An administrator's sign-in revocation after the grant was last used
              -- or authorized ends this path until the person uses or re-authorizes it.
              AND NOT EXISTS (
                SELECT 1 FROM sign_in_revocation_cutoffs AS member_cutoff
                WHERE member_cutoff.organization_id = member_rel.organization_id
                  AND member_cutoff.user_id = member_user.id
                  AND member_cutoff.cutoff_at >= COALESCE(s.last_used_at, s.authorized_at, s.created_at)
              )
          )
          AND EXISTS (
            SELECT 1 FROM organization_metadata AS member_org
            WHERE member_org.id = COALESCE(p.organization_id, usi.organization_id) AND member_org.disabled_at IS NULL
          )
        )
        OR EXISTS (
        SELECT 1 FROM user_sessions AS gs
        WHERE gs.user_session_issuer_id = usi.id
          AND gs.subject_urn = s.subject_urn
          AND gs.deleted IS FALSE
          AND gs.refresh_expires_at > @now_ts::timestamptz
      ))
    HAVING count(*) > 0
  ) AS elig
  WHERE s.deleted IS FALSE
    AND (s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL)
    AND s.refresh_expires_at IS NULL
    AND (s.access_expires_at IS NULL OR s.access_expires_at > @now_ts::timestamptz)
    AND (s.authorization_expires_at IS NULL OR s.authorization_expires_at > @now_ts::timestamptz)
    AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > @now_ts::timestamptz)
    AND (s.session_expires_at IS NULL OR s.session_expires_at > @now_ts::timestamptz)
    AND COALESCE(s.last_validated_at, s.created_at) <= @recheck_cutoff::timestamptz
    AND (s.last_refresh_attempt_at IS NULL OR s.last_refresh_attempt_at <= @attempt_cutoff::timestamptz)
    AND lower(split_part(i.issuer, '/', 3)) <> ALL(COALESCE(@excluded_hosts::text[], '{}'::text[]))
  ORDER BY COALESCE(s.last_validated_at, s.created_at), s.id
  LIMIT @limit_value
  FOR UPDATE OF s SKIP LOCKED
),
claimed AS (
  UPDATE remote_sessions AS s
  SET last_refresh_attempt_at = @now_ts::timestamptz
  FROM due
  WHERE s.id = due.id
  RETURNING s.id, s.last_refresh_attempt_at AS claimed_at, due.due_at, due.organization_ids, due.issuer_url
)
SELECT id, claimed_at, organization_ids, issuer_url
FROM claimed
ORDER BY due_at, id;

-- name: ClearRemoteSessionRecheckLease :execrows
-- Releases a claim the pass could not use (issuer host rate limited) so the row is due again next tick; scoped to the organizations it was claimed under.
UPDATE remote_sessions AS s
SET last_refresh_attempt_at = NULL
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE s.id = @id
  AND s.last_refresh_attempt_at = @claimed_at::timestamptz
  AND s.deleted IS FALSE AND i.deleted IS FALSE
  AND s.refresh_expires_at IS NULL
  AND s.remote_session_client_id = c.id
  AND c.deleted IS FALSE
  AND (s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL)
  AND EXISTS (
    SELECT 1
    FROM (
      SELECT b.user_session_issuer_id, TRUE AS attached, bp.id AS reach_project_id, NULL::uuid AS offered_server_id
      FROM principal_remote_session_bindings AS b
      JOIN projects AS bp ON bp.id = b.project_id AND bp.organization_id = b.organization_id AND bp.deleted IS FALSE
      JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
      JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
      JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
        AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
      JOIN user_session_issuers AS source ON source.id = s.user_session_issuer_id AND source.deleted IS FALSE
      JOIN user_session_issuers AS target ON target.id = b.user_session_issuer_id AND target.deleted IS FALSE
      WHERE b.remote_session_id = s.id
        AND b.remote_session_client_id = c.id
        AND b.organization_id = bp.organization_id
        AND b.revoked_at IS NULL
        AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
        AND a.owner_reassignment_required_at IS NULL
        AND EXISTS (SELECT 1 FROM users lender JOIN organization_user_relationships lm ON lm.user_id = lender.id AND lm.organization_id = a.organization_id AND lm.deleted_at IS NULL WHERE 'user:' || lender.id = s.subject_urn AND lender.deleted_at IS NULL)
        AND b.attached_by_subject_id = s.subject_urn
        AND (target.project_id = bp.id OR (target.project_id IS NULL AND target.organization_id = bp.organization_id))
        AND (source.project_id = bp.id OR (source.project_id IS NULL AND source.organization_id = bp.organization_id))
        AND (c.project_id = bp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = bp.organization_id)))
        AND (i.project_id = bp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = bp.organization_id)))
      UNION
      -- Hosted OAuth is reached only through an exact, unambiguous placement.
      SELECT sign_in.id, FALSE, hosted.project_id, hosted.id
      FROM mcp_server_remote_session_clients AS assignment
      JOIN mcp_servers AS hosted ON hosted.id = assignment.mcp_server_id
        AND hosted.project_id = assignment.project_id AND hosted.toolset_id IS NOT NULL AND NOT hosted.deleted
        AND hosted.visibility IN ('public', 'private') AND c.credential_owner = 'subject'
      JOIN projects AS hp ON hp.id = hosted.project_id AND hp.organization_id = assignment.organization_id AND NOT hp.deleted
      JOIN organization_metadata AS ho ON ho.id = hp.organization_id AND ho.disabled_at IS NULL
      JOIN user_session_issuers AS sign_in ON sign_in.id = s.user_session_issuer_id AND NOT sign_in.deleted
      LEFT JOIN projects AS sp ON sp.id = sign_in.project_id AND NOT sp.deleted
      WHERE assignment.remote_session_client_id = c.id AND NOT assignment.deleted
        AND COALESCE(sp.organization_id, sign_in.organization_id) = hp.organization_id
        AND (c.project_id = hp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = hp.organization_id)))
        AND (i.project_id = hp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = hp.organization_id)))
        AND NOT i.deleted
        AND NOT EXISTS (
          SELECT 1 FROM mcp_server_remote_session_clients AS sibling
          WHERE sibling.mcp_server_id = hosted.id AND sibling.project_id = hosted.project_id
            AND sibling.organization_id = hp.organization_id AND NOT sibling.deleted
            AND sibling.remote_session_client_id <> c.id
        )
        AND (
          sign_in.id = hosted.user_session_issuer_id
          OR (sign_in.project_id IS NULL AND NOT EXISTS (
            SELECT 1 FROM organization_features AS disabled
            WHERE disabled.organization_id = hp.organization_id AND NOT disabled.deleted
              AND disabled.feature_name = 'organization_gateway_disabled'
          ) AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = hp.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> sign_in.id
          ))
          OR EXISTS (
            SELECT 1 FROM meta_mcp_server_members AS membership
            JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
              AND gateway.project_id = membership.project_id AND NOT gateway.deleted
            WHERE membership.mcp_server_id = hosted.id AND membership.project_id = hosted.project_id
              AND NOT membership.deleted AND gateway.user_session_issuer_id = sign_in.id
          )
        )
        AND COALESCE(s.resource, '') = ''
      UNION
      SELECT reached.id, FALSE, offer.project_id, offering.id
      FROM user_session_issuers AS minted_by
      LEFT JOIN projects AS minted_project ON minted_project.id = minted_by.project_id
      JOIN mcp_auth_clients AS ac ON ac.organization_id = COALESCE(minted_project.organization_id, minted_by.organization_id)
        AND ac.remote_session_client_id = c.id AND ac.enabled AND ac.deleted IS FALSE
        AND ac.client_type IN ('remote_session', 'ema')
      JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
        AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      JOIN mcp_servers AS offering ON offering.id = offer.mcp_server_id AND offering.project_id = offer.project_id AND offering.deleted IS FALSE
      JOIN projects AS offering_project ON offering_project.id = offer.project_id
        AND offering_project.organization_id = offer.organization_id AND offering_project.deleted IS FALSE
      JOIN user_session_issuers AS reached ON reached.id IN (offering.user_session_issuer_id, minted_by.id) AND reached.deleted IS FALSE
      LEFT JOIN projects AS reached_project ON reached_project.id = reached.project_id
      WHERE minted_by.id = s.user_session_issuer_id
        AND COALESCE(reached_project.organization_id, reached.organization_id) = ac.organization_id
        AND (c.project_id = offer.project_id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = ac.organization_id)))
        AND (i.project_id = offer.project_id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = ac.organization_id)))
        AND i.deleted IS FALSE
    ) AS reach
    JOIN user_session_issuers AS usi ON usi.id = reach.user_session_issuer_id AND usi.deleted IS FALSE
    LEFT JOIN projects AS p ON p.id = usi.project_id AND p.deleted IS FALSE
    WHERE (usi.project_id IS NULL OR p.id IS NOT NULL)
      AND COALESCE(p.organization_id, usi.organization_id) = ANY(@organization_ids::text[])
      AND (reach.attached
        -- With the member refresh rollout set, a person who is still a member of
        -- the organization keeps the grant refreshing without a live sign-in,
        -- inside the client's inactivity timeout (enforced by the stored
        -- deadline) or, when the client sets none, the default window since
        -- last use. A grant not used since it was authorized counts as used at the
        -- later of its authorization and the rollout time.
        OR (
          sqlc.narg('member_refresh_rollout_at')::timestamptz IS NOT NULL
          AND s.subject_urn LIKE 'user:%'
          AND (
            s.session_idle_expires_at IS NOT NULL
            OR COALESCE(s.last_used_at, GREATEST(s.authorized_at, sqlc.narg('member_refresh_rollout_at')::timestamptz)) > @member_refresh_idle_cutoff::timestamptz
          )
          AND EXISTS (
            SELECT 1 FROM users AS member_user
            JOIN organization_user_relationships AS member_rel ON member_rel.user_id = member_user.id
              AND member_rel.organization_id = COALESCE(p.organization_id, usi.organization_id)
              AND member_rel.deleted_at IS NULL
            WHERE 'user:' || member_user.id = s.subject_urn AND member_user.deleted_at IS NULL
              -- An administrator's sign-in revocation after the grant was last used
              -- or authorized ends this path until the person uses or re-authorizes it.
              AND NOT EXISTS (
                SELECT 1 FROM sign_in_revocation_cutoffs AS member_cutoff
                WHERE member_cutoff.organization_id = member_rel.organization_id
                  AND member_cutoff.user_id = member_user.id
                  AND member_cutoff.cutoff_at >= COALESCE(s.last_used_at, s.authorized_at, s.created_at)
              )
          )
          AND EXISTS (
            SELECT 1 FROM organization_metadata AS member_org
            WHERE member_org.id = COALESCE(p.organization_id, usi.organization_id) AND member_org.disabled_at IS NULL
          )
        )
        OR EXISTS (
        SELECT 1 FROM user_sessions AS gs
        WHERE gs.user_session_issuer_id = usi.id AND gs.subject_urn = s.subject_urn
          AND gs.deleted IS FALSE AND gs.refresh_expires_at > @now_ts::timestamptz
      ))
  );

-- name: GetDueRemoteSessionRecheckCandidate :one
-- Authoritative re-read under the claimed organizations right before the probe; no row means "no longer due".
-- Restates ClaimDueRemoteSessionRecheckCandidates' predicate; TestRecheckSweep_ClaimAndRecheckAgree and TestRecheckSweep_OwnsOnlyUnrenewableRoutableGrants fail if they drift.
SELECT sqlc.embed(s), c.remote_session_issuer_id, i.issuer AS issuer_url
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id AND c.deleted IS FALSE
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id AND i.deleted IS FALSE
LEFT JOIN projects AS cp ON cp.id = c.project_id AND cp.deleted IS FALSE
WHERE s.id = @id
  AND s.deleted IS FALSE
  AND (s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL)
  AND s.refresh_expires_at IS NULL
  AND (s.access_expires_at IS NULL OR s.access_expires_at > @now_ts::timestamptz)
  AND (s.authorization_expires_at IS NULL OR s.authorization_expires_at > @now_ts::timestamptz)
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > @now_ts::timestamptz)
  AND (s.session_expires_at IS NULL OR s.session_expires_at > @now_ts::timestamptz)
  AND COALESCE(s.last_validated_at, s.created_at) <= @recheck_cutoff::timestamptz
  AND EXISTS (
    SELECT 1
    FROM (
      SELECT b.user_session_issuer_id, TRUE AS attached, bp.id AS reach_project_id, NULL::uuid AS offered_server_id
      FROM principal_remote_session_bindings AS b
      JOIN projects AS bp ON bp.id = b.project_id AND bp.organization_id = b.organization_id AND bp.deleted IS FALSE
      JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
      JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
      JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
        AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
      JOIN user_session_issuers AS source ON source.id = s.user_session_issuer_id AND source.deleted IS FALSE
      JOIN user_session_issuers AS target ON target.id = b.user_session_issuer_id AND target.deleted IS FALSE
      WHERE b.remote_session_id = s.id
        AND b.remote_session_client_id = c.id
        AND b.organization_id = bp.organization_id
        AND b.revoked_at IS NULL
        AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
        AND a.owner_reassignment_required_at IS NULL
        AND EXISTS (SELECT 1 FROM users lender JOIN organization_user_relationships lm ON lm.user_id = lender.id AND lm.organization_id = a.organization_id AND lm.deleted_at IS NULL WHERE 'user:' || lender.id = s.subject_urn AND lender.deleted_at IS NULL)
        AND b.attached_by_subject_id = s.subject_urn
        AND (target.project_id = bp.id OR (target.project_id IS NULL AND target.organization_id = bp.organization_id))
        AND (source.project_id = bp.id OR (source.project_id IS NULL AND source.organization_id = bp.organization_id))
        AND (c.project_id = bp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = bp.organization_id)))
        AND (i.project_id = bp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = bp.organization_id)))
      UNION
      -- Hosted OAuth is reached only through an exact, unambiguous placement.
      SELECT sign_in.id, FALSE, hosted.project_id, hosted.id
      FROM mcp_server_remote_session_clients AS assignment
      JOIN mcp_servers AS hosted ON hosted.id = assignment.mcp_server_id
        AND hosted.project_id = assignment.project_id AND hosted.toolset_id IS NOT NULL AND NOT hosted.deleted
        AND hosted.visibility IN ('public', 'private') AND c.credential_owner = 'subject'
      JOIN projects AS hp ON hp.id = hosted.project_id AND hp.organization_id = assignment.organization_id AND NOT hp.deleted
      JOIN organization_metadata AS ho ON ho.id = hp.organization_id AND ho.disabled_at IS NULL
      JOIN user_session_issuers AS sign_in ON sign_in.id = s.user_session_issuer_id AND NOT sign_in.deleted
      LEFT JOIN projects AS sp ON sp.id = sign_in.project_id AND NOT sp.deleted
      WHERE assignment.remote_session_client_id = c.id AND NOT assignment.deleted
        AND COALESCE(sp.organization_id, sign_in.organization_id) = hp.organization_id
        AND (c.project_id = hp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = hp.organization_id)))
        AND (i.project_id = hp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = hp.organization_id)))
        AND NOT i.deleted
        AND NOT EXISTS (
          SELECT 1 FROM mcp_server_remote_session_clients AS sibling
          WHERE sibling.mcp_server_id = hosted.id AND sibling.project_id = hosted.project_id
            AND sibling.organization_id = hp.organization_id AND NOT sibling.deleted
            AND sibling.remote_session_client_id <> c.id
        )
        AND (
          sign_in.id = hosted.user_session_issuer_id
          OR (sign_in.project_id IS NULL AND NOT EXISTS (
            SELECT 1 FROM organization_features AS disabled
            WHERE disabled.organization_id = hp.organization_id AND NOT disabled.deleted
              AND disabled.feature_name = 'organization_gateway_disabled'
          ) AND NOT EXISTS (
            SELECT 1 FROM user_session_issuers AS other
            WHERE other.organization_id = hp.organization_id AND other.project_id IS NULL
              AND NOT other.deleted AND other.id <> sign_in.id
          ))
          OR EXISTS (
            SELECT 1 FROM meta_mcp_server_members AS membership
            JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
              AND gateway.project_id = membership.project_id AND NOT gateway.deleted
            WHERE membership.mcp_server_id = hosted.id AND membership.project_id = hosted.project_id
              AND NOT membership.deleted AND gateway.user_session_issuer_id = sign_in.id
          )
        )
        AND COALESCE(s.resource, '') = ''
      UNION
      SELECT reached.id, FALSE, offer.project_id, offering.id
      FROM user_session_issuers AS minted_by
      LEFT JOIN projects AS minted_project ON minted_project.id = minted_by.project_id
      JOIN mcp_auth_clients AS ac ON ac.organization_id = COALESCE(minted_project.organization_id, minted_by.organization_id)
        AND ac.remote_session_client_id = c.id AND ac.enabled AND ac.deleted IS FALSE
        AND ac.client_type IN ('remote_session', 'ema')
      JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
        AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      JOIN mcp_servers AS offering ON offering.id = offer.mcp_server_id AND offering.project_id = offer.project_id AND offering.deleted IS FALSE
      JOIN projects AS offering_project ON offering_project.id = offer.project_id
        AND offering_project.organization_id = offer.organization_id AND offering_project.deleted IS FALSE
      JOIN user_session_issuers AS reached ON reached.id IN (offering.user_session_issuer_id, minted_by.id) AND reached.deleted IS FALSE
      LEFT JOIN projects AS reached_project ON reached_project.id = reached.project_id
      WHERE minted_by.id = s.user_session_issuer_id
        AND COALESCE(reached_project.organization_id, reached.organization_id) = ac.organization_id
        AND (c.project_id = offer.project_id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = ac.organization_id)))
        AND (i.project_id = offer.project_id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = ac.organization_id)))
        AND i.deleted IS FALSE
    ) AS reach
    JOIN user_session_issuers AS usi ON usi.id = reach.user_session_issuer_id AND usi.deleted IS FALSE
    LEFT JOIN projects AS p ON p.id = usi.project_id AND p.deleted IS FALSE
    WHERE (usi.project_id IS NULL OR p.id IS NOT NULL)
      AND COALESCE(p.organization_id, usi.organization_id) = ANY(@organization_ids::text[])
      AND (
        (c.project_id IS NOT NULL AND (c.project_id = usi.project_id OR (usi.project_id IS NULL AND cp.organization_id = usi.organization_id)))
        OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = COALESCE(p.organization_id, usi.organization_id)))
      )
      AND (reach.attached
        -- With the member refresh rollout set, a person who is still a member of
        -- the organization keeps the grant refreshing without a live sign-in,
        -- inside the client's inactivity timeout (enforced by the stored
        -- deadline) or, when the client sets none, the default window since
        -- last use. A grant not used since it was authorized counts as used at the
        -- later of its authorization and the rollout time.
        OR (
          sqlc.narg('member_refresh_rollout_at')::timestamptz IS NOT NULL
          AND s.subject_urn LIKE 'user:%'
          AND (
            s.session_idle_expires_at IS NOT NULL
            OR COALESCE(s.last_used_at, GREATEST(s.authorized_at, sqlc.narg('member_refresh_rollout_at')::timestamptz)) > @member_refresh_idle_cutoff::timestamptz
          )
          AND EXISTS (
            SELECT 1 FROM users AS member_user
            JOIN organization_user_relationships AS member_rel ON member_rel.user_id = member_user.id
              AND member_rel.organization_id = COALESCE(p.organization_id, usi.organization_id)
              AND member_rel.deleted_at IS NULL
            WHERE 'user:' || member_user.id = s.subject_urn AND member_user.deleted_at IS NULL
              -- An administrator's sign-in revocation after the grant was last used
              -- or authorized ends this path until the person uses or re-authorizes it.
              AND NOT EXISTS (
                SELECT 1 FROM sign_in_revocation_cutoffs AS member_cutoff
                WHERE member_cutoff.organization_id = member_rel.organization_id
                  AND member_cutoff.user_id = member_user.id
                  AND member_cutoff.cutoff_at >= COALESCE(s.last_used_at, s.authorized_at, s.created_at)
              )
          )
          AND EXISTS (
            SELECT 1 FROM organization_metadata AS member_org
            WHERE member_org.id = COALESCE(p.organization_id, usi.organization_id) AND member_org.disabled_at IS NULL
          )
        )
        OR EXISTS (
        SELECT 1 FROM user_sessions AS gs
        WHERE gs.user_session_issuer_id = usi.id
          AND gs.subject_urn = s.subject_urn
          AND gs.deleted IS FALSE
          AND gs.refresh_expires_at > @now_ts::timestamptz
      ))
  );

-- name: GetRemoteSessionRecheckEndpoints :many
-- Resolve concrete endpoints and gateway members for an exact unrenewable grant snapshot.
-- A typed offer reaches its own target; an exact attachment reaches only its
-- project and issuer, and requires an offer or a server association to route.
-- An organization gateway is a candidate too, addressed by its organization's slug, when the bound issuer is the only organization-level issuer its organization owns, which is when the gateway is served. It has no mcp_endpoints row, so its id and project_id are the nil UUID.
-- Ordered reach that qualified before the member rule first, then own issuer, then stored endpoints over the organization gateway, then platform origin over custom domain, then oldest; the caller tries them in turn until one presents the grant.
WITH bound AS (
  SELECT usi.id, reach.reach_project_id AS reach_project_id, reach.attached, reach.offered_server_id, c.id AS client_id, COALESCE(p.organization_id, usi.organization_id) AS organization_id,
    (reach.attached OR EXISTS (SELECT 1 FROM user_sessions AS gs WHERE gs.user_session_issuer_id = usi.id AND gs.subject_urn = s.subject_urn AND gs.deleted IS FALSE AND gs.refresh_expires_at > @now_ts::timestamptz)) AS legacy_reach
  FROM remote_sessions AS s
  JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
  JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id AND i.deleted IS FALSE
  LEFT JOIN projects AS cp ON cp.id = c.project_id AND cp.deleted IS FALSE
  CROSS JOIN LATERAL (
    SELECT b.user_session_issuer_id, TRUE AS attached, bp.id AS reach_project_id, NULL::uuid AS offered_server_id
    FROM principal_remote_session_bindings AS b
    JOIN projects AS bp ON bp.id = b.project_id AND bp.organization_id = b.organization_id AND bp.deleted IS FALSE
    JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
    JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
    JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
      AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
    JOIN user_session_issuers AS source ON source.id = s.user_session_issuer_id AND source.deleted IS FALSE
    JOIN user_session_issuers AS target ON target.id = b.user_session_issuer_id AND target.deleted IS FALSE
    WHERE b.remote_session_id = s.id
      AND b.remote_session_client_id = c.id
      AND b.organization_id = bp.organization_id
      AND b.revoked_at IS NULL
      AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
      AND a.owner_reassignment_required_at IS NULL
      AND EXISTS (SELECT 1 FROM users lender JOIN organization_user_relationships lm ON lm.user_id = lender.id AND lm.organization_id = a.organization_id AND lm.deleted_at IS NULL WHERE 'user:' || lender.id = s.subject_urn AND lender.deleted_at IS NULL)
      AND b.attached_by_subject_id = s.subject_urn
      AND (target.project_id = bp.id OR (target.project_id IS NULL AND target.organization_id = bp.organization_id))
      AND (source.project_id = bp.id OR (source.project_id IS NULL AND source.organization_id = bp.organization_id))
      AND (c.project_id = bp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = bp.organization_id)))
      AND (i.project_id = bp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = bp.organization_id)))
    UNION
    -- Hosted OAuth is reached only through an exact, unambiguous placement.
    SELECT sign_in.id, FALSE, hosted.project_id, hosted.id
    FROM mcp_server_remote_session_clients AS assignment
    JOIN mcp_servers AS hosted ON hosted.id = assignment.mcp_server_id
      AND hosted.project_id = assignment.project_id AND hosted.toolset_id IS NOT NULL AND NOT hosted.deleted
        AND hosted.visibility IN ('public', 'private') AND c.credential_owner = 'subject'
    JOIN projects AS hp ON hp.id = hosted.project_id AND hp.organization_id = assignment.organization_id AND NOT hp.deleted
    JOIN organization_metadata AS ho ON ho.id = hp.organization_id AND ho.disabled_at IS NULL
    JOIN user_session_issuers AS sign_in ON sign_in.id = @user_session_issuer_id::uuid AND NOT sign_in.deleted
    LEFT JOIN projects AS sp ON sp.id = sign_in.project_id AND NOT sp.deleted
    WHERE assignment.remote_session_client_id = c.id AND NOT assignment.deleted
      AND COALESCE(sp.organization_id, sign_in.organization_id) = hp.organization_id
      AND (c.project_id = hp.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = hp.organization_id)))
      AND (i.project_id = hp.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = hp.organization_id)))
      AND NOT i.deleted
      AND NOT EXISTS (
        SELECT 1 FROM mcp_server_remote_session_clients AS sibling
        WHERE sibling.mcp_server_id = hosted.id AND sibling.project_id = hosted.project_id
          AND sibling.organization_id = hp.organization_id AND NOT sibling.deleted
          AND sibling.remote_session_client_id <> c.id
      )
      AND (
        sign_in.id = hosted.user_session_issuer_id
        OR (sign_in.project_id IS NULL AND NOT EXISTS (
          SELECT 1 FROM organization_features AS disabled
          WHERE disabled.organization_id = hp.organization_id AND NOT disabled.deleted
            AND disabled.feature_name = 'organization_gateway_disabled'
        ) AND NOT EXISTS (
          SELECT 1 FROM user_session_issuers AS other
          WHERE other.organization_id = hp.organization_id AND other.project_id IS NULL
            AND NOT other.deleted AND other.id <> sign_in.id
        ))
        OR EXISTS (
          SELECT 1 FROM meta_mcp_server_members AS membership
          JOIN meta_mcp_servers AS gateway ON gateway.id = membership.meta_mcp_server_id
            AND gateway.project_id = membership.project_id AND NOT gateway.deleted
          WHERE membership.mcp_server_id = hosted.id AND membership.project_id = hosted.project_id
            AND NOT membership.deleted AND gateway.user_session_issuer_id = sign_in.id
        )
      )
    UNION
    SELECT reached.id, FALSE, offer.project_id, offering.id
    FROM user_session_issuers AS minted_by
    LEFT JOIN projects AS minted_project ON minted_project.id = minted_by.project_id
    JOIN mcp_auth_clients AS ac ON ac.organization_id = COALESCE(minted_project.organization_id, minted_by.organization_id)
      AND ac.remote_session_client_id = c.id AND ac.enabled AND ac.deleted IS FALSE
        AND ac.client_type IN ('remote_session', 'ema')
    JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
      AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
    JOIN mcp_servers AS offering ON offering.id = offer.mcp_server_id AND offering.project_id = offer.project_id AND offering.deleted IS FALSE
    JOIN projects AS offering_project ON offering_project.id = offer.project_id
      AND offering_project.organization_id = offer.organization_id AND offering_project.deleted IS FALSE
    JOIN user_session_issuers AS reached ON reached.id IN (offering.user_session_issuer_id, minted_by.id) AND reached.deleted IS FALSE
    LEFT JOIN projects AS reached_project ON reached_project.id = reached.project_id
    WHERE minted_by.id = s.user_session_issuer_id
      AND COALESCE(reached_project.organization_id, reached.organization_id) = ac.organization_id
      AND (c.project_id = offer.project_id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = ac.organization_id)))
      AND (i.project_id = offer.project_id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = ac.organization_id)))
      AND i.deleted IS FALSE
  ) AS reach
  JOIN user_session_issuers AS usi ON usi.id = reach.user_session_issuer_id AND usi.deleted IS FALSE
  LEFT JOIN projects AS p ON p.id = usi.project_id AND p.deleted IS FALSE
  WHERE s.id = @id AND s.updated_at = @updated_at::timestamptz
    AND s.grant_generation = @grant_generation::bigint AND s.deleted IS FALSE
    AND (s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL)
    AND s.refresh_expires_at IS NULL
    AND (s.access_expires_at IS NULL OR s.access_expires_at > @now_ts::timestamptz)
    AND (s.authorization_expires_at IS NULL OR s.authorization_expires_at > @now_ts::timestamptz)
    AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > @now_ts::timestamptz)
    AND (s.session_expires_at IS NULL OR s.session_expires_at > @now_ts::timestamptz)
    AND c.deleted IS FALSE
    AND (usi.project_id IS NULL OR p.id IS NOT NULL)
    AND COALESCE(p.organization_id, usi.organization_id) = ANY(@organization_ids::text[])
    AND (
      (c.project_id IS NOT NULL AND (c.project_id = usi.project_id OR (usi.project_id IS NULL AND cp.organization_id = usi.organization_id)))
      OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = COALESCE(p.organization_id, usi.organization_id)))
    )
    AND (reach.attached
        -- With the member refresh rollout set, a person who is still a member of
        -- the organization keeps the grant refreshing without a live sign-in,
        -- inside the client's inactivity timeout (enforced by the stored
        -- deadline) or, when the client sets none, the default window since
        -- last use. A grant not used since it was authorized counts as used at the
        -- later of its authorization and the rollout time.
        OR (
          sqlc.narg('member_refresh_rollout_at')::timestamptz IS NOT NULL
          AND s.subject_urn LIKE 'user:%'
          AND (
            s.session_idle_expires_at IS NOT NULL
            OR COALESCE(s.last_used_at, GREATEST(s.authorized_at, sqlc.narg('member_refresh_rollout_at')::timestamptz)) > @member_refresh_idle_cutoff::timestamptz
          )
          AND EXISTS (
            SELECT 1 FROM users AS member_user
            JOIN organization_user_relationships AS member_rel ON member_rel.user_id = member_user.id
              AND member_rel.organization_id = COALESCE(p.organization_id, usi.organization_id)
              AND member_rel.deleted_at IS NULL
            WHERE 'user:' || member_user.id = s.subject_urn AND member_user.deleted_at IS NULL
              -- An administrator's sign-in revocation after the grant was last used
              -- or authorized ends this path until the person uses or re-authorizes it.
              AND NOT EXISTS (
                SELECT 1 FROM sign_in_revocation_cutoffs AS member_cutoff
                WHERE member_cutoff.organization_id = member_rel.organization_id
                  AND member_cutoff.user_id = member_user.id
                  AND member_cutoff.cutoff_at >= COALESCE(s.last_used_at, s.authorized_at, s.created_at)
              )
          )
          AND EXISTS (
            SELECT 1 FROM organization_metadata AS member_org
            WHERE member_org.id = COALESCE(p.organization_id, usi.organization_id) AND member_org.disabled_at IS NULL
          )
        )
        OR EXISTS (
      SELECT 1 FROM user_sessions AS gs
      WHERE gs.user_session_issuer_id = usi.id
        AND gs.subject_urn = s.subject_urn
        AND gs.deleted IS FALSE
        AND gs.refresh_expires_at > @now_ts::timestamptz
    ))
),
target_servers AS (
  SELECT bound.id, bound.organization_id, bound.reach_project_id, server.id AS server_id, routes.typed_offer, bound.legacy_reach
  FROM bound
  JOIN mcp_servers AS server ON server.project_id = bound.reach_project_id AND server.deleted IS FALSE
    AND server.visibility <> 'disabled' AND (server.remote_mcp_server_id IS NOT NULL OR server.tunneled_mcp_server_id IS NOT NULL)
  CROSS JOIN LATERAL (
    SELECT (server.id = bound.offered_server_id OR EXISTS (
      SELECT 1 FROM mcp_server_auth_clients AS offer
      JOIN mcp_auth_clients AS ac ON ac.id = offer.auth_client_id AND ac.organization_id = offer.organization_id
        AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
        AND ac.enabled AND ac.deleted IS FALSE AND ac.client_type IN ('remote_session', 'ema')
      WHERE offer.mcp_server_id = server.id AND offer.project_id = server.project_id
        AND offer.organization_id = bound.organization_id AND offer.deleted IS FALSE
        AND ac.remote_session_client_id = bound.client_id
    )) IS TRUE AS typed_offer
  ) AS routes
  WHERE server.id = bound.offered_server_id OR (bound.attached AND (routes.typed_offer OR EXISTS (
    SELECT 1 FROM mcp_server_remote_session_clients AS association
    WHERE association.mcp_server_id = server.id AND association.project_id = server.project_id
      AND association.organization_id = bound.organization_id AND association.remote_session_client_id = bound.client_id
      AND association.deleted IS FALSE
  )))
),
candidates AS (
  SELECT e.id, e.project_id, e.slug, e.custom_domain_id, e.mcp_server_id, e.meta_mcp_server_id, ms.user_session_issuer_id, target.organization_id, FALSE AS organization_gateway, target.reach_project_id, target.typed_offer, target.server_id, target.legacy_reach
  FROM target_servers AS target
  JOIN mcp_servers AS ms ON ms.id = target.server_id AND ms.user_session_issuer_id = target.id
  JOIN mcp_endpoints AS e ON e.mcp_server_id = ms.id AND e.deleted IS FALSE AND e.project_id = target.reach_project_id
  UNION
  SELECT e.id, e.project_id, e.slug, e.custom_domain_id, e.mcp_server_id, e.meta_mcp_server_id, mms.user_session_issuer_id, target.organization_id, FALSE, target.reach_project_id, target.typed_offer, target.server_id, target.legacy_reach
  FROM target_servers AS target
  JOIN meta_mcp_server_members AS member ON member.mcp_server_id = target.server_id AND member.project_id = target.reach_project_id AND member.deleted IS FALSE
  JOIN meta_mcp_servers AS mms ON mms.id = member.meta_mcp_server_id AND mms.user_session_issuer_id = target.id AND mms.deleted IS FALSE
  JOIN mcp_endpoints AS e ON e.meta_mcp_server_id = mms.id AND e.deleted IS FALSE AND e.project_id = target.reach_project_id
  UNION
  SELECT '00000000-0000-0000-0000-000000000000'::uuid, '00000000-0000-0000-0000-000000000000'::uuid, om.slug, NULL::uuid, NULL::uuid, NULL::uuid, target.id, target.organization_id, TRUE, target.reach_project_id, target.typed_offer, target.server_id, target.legacy_reach
  FROM target_servers AS target
  JOIN user_session_issuers AS gateway_issuer ON gateway_issuer.id = target.id AND gateway_issuer.project_id IS NULL
  JOIN organization_metadata AS om ON om.id = target.organization_id AND om.disabled_at IS NULL
  WHERE (
    SELECT count(*) FROM user_session_issuers AS sibling
    WHERE sibling.project_id IS NULL
      AND sibling.organization_id = target.organization_id
      AND sibling.deleted IS FALSE
  ) = 1
)
-- Placements reached before the member rule (an attachment or a live sign-in)
-- come first, so a grant that already routes keeps its route; member-only
-- placements follow as a fallback the caller tries only when none of those
-- can present the grant.
SELECT id, project_id, slug, custom_domain_id, mcp_server_id, meta_mcp_server_id, organization_id::text AS organization_id, organization_gateway::boolean AS organization_gateway, reach_project_id::uuid, typed_offer::boolean, server_id::uuid
FROM candidates
GROUP BY id, project_id, slug, custom_domain_id, mcp_server_id, meta_mcp_server_id, user_session_issuer_id, organization_id, organization_gateway, reach_project_id, typed_offer, server_id
ORDER BY bool_or(legacy_reach) DESC, (user_session_issuer_id = (SELECT source.user_session_issuer_id FROM remote_sessions AS source WHERE source.id = @id)) DESC, organization_gateway, custom_domain_id IS NOT NULL, id, server_id;

-- Organization administrator surface (AIS-119) — cross-project visibility into
-- remote_session_issuers, their clients, and sessions for an org. Every query is
-- scoped by organization_id (issuers carry it for both organizational and
-- project-specific rows); client/session queries reach the org through their
-- issuer, the sole cross-tenant guard since these endpoints carry no project
-- header.

-- name: ListOrganizationRemoteSessionIssuers :many
-- Issuers in the org — organizational (include_organizational) and
-- project-specific (include_project_specific) — and platform issuers from the
-- shared catalog (include_global), each tier gated by its own boolean, each row
-- with its associated non-deleted client count and, for project-specific
-- issuers, the owning project name. A caller listing one tier turns the other
-- two off, so a large catalog cannot fill a page meant for the org's own.
--
-- client_count mirrors the ORG REACHABILITY predicate used by the client
-- queries: (i.organization_id = @org OR c.organization_id = @org). For an
-- org-owned issuer the issuer arm is true, so every client on it counts
-- regardless of whether the client row's organization_id was backfilled (an
-- unscoped count for org rows, which is correct — they can only carry that org's
-- clients). For a platform issuer the issuer arm is false, so the client arm
-- restricts the count to the caller's own clients; other tenants' clients and
-- global clients on the shared issuer are excluded. It used to scope on the
-- client arm alone, which undercounts an org issuer's pre-backfill clients.
--
-- See ListRemoteSessionIssuersByProjectID for the slug-precedence caveat that
-- applies to any listing spanning more than one tier.
SELECT
    sqlc.embed(i),
    COALESCE(p.name, '')::text AS project_name,
    (
        SELECT COUNT(*)
        FROM remote_session_clients AS c
        WHERE c.remote_session_issuer_id = i.id
          AND (i.organization_id = @organization_id OR c.organization_id = @organization_id)
          AND c.deleted IS FALSE
    )::bigint AS client_count
FROM remote_session_issuers AS i
LEFT JOIN projects AS p ON p.id = i.project_id
WHERE (
    (@include_organizational::boolean AND i.project_id IS NULL AND i.organization_id = @organization_id)
    OR (@include_project_specific::boolean AND i.project_id IS NOT NULL AND i.organization_id = @organization_id)
    OR (@include_global::boolean AND i.project_id IS NULL AND i.organization_id IS NULL)
  )
  AND i.deleted IS FALSE
  -- An issuer whose only live clients were left behind by tombstoned identity
  -- provider connections is hidden until those clients are deleted; it then
  -- lists again with no clients so the organization can delete it too.
  AND (
    NOT EXISTS (
      SELECT 1
      FROM remote_session_clients AS rc
      JOIN identity_provider_connections AS ipc
        ON ipc.id = rc.identity_provider_connection_id
       AND ipc.organization_id = rc.organization_id
      WHERE rc.remote_session_issuer_id = i.id
        AND rc.deleted IS FALSE
        AND ipc.deleted IS TRUE
    )
    OR EXISTS (
      SELECT 1
      FROM remote_session_clients AS rc
      LEFT JOIN identity_provider_connections AS ipc
        ON ipc.id = rc.identity_provider_connection_id
       AND ipc.organization_id = rc.organization_id
      WHERE rc.remote_session_issuer_id = i.id
        AND (i.organization_id = @organization_id OR rc.organization_id = @organization_id)
        AND rc.deleted IS FALSE
        AND ipc.deleted IS NOT TRUE
    )
  )
  AND (sqlc.narg('cursor')::uuid IS NULL OR i.id < sqlc.narg('cursor')::uuid)
ORDER BY i.id DESC
LIMIT sqlc.arg('limit_value');

-- name: ListOrganizationRemoteSessionIssuersByIssuerURL :many
-- Every issuer an organization administrator can see that already describes a
-- given upstream authorization server: the whole organization partition
-- (organization-level AND project-specific alike) plus the platform catalog.
-- Feeds the org-tier duplicate preflight.
--
-- The organization arm is deliberately the wide one, with no `project_id IS
-- NULL` qualifier, unlike arm two of ListRemoteSessionIssuersByIssuerURL. That
-- narrow arm exists because a project caller must not learn what a sibling
-- project configured; an org administrator already holds org:read over the whole
-- organization, and project-specific duplicates are the most useful thing this
-- can report, being precisely the rows migrateIssuer consolidates. Tenancy still
-- comes from the issuer's OWN organization_id, so a project row predating that
-- column is missed — matching every other org-scoped read, and under-reporting a
-- warning is the safe direction.
--
-- Bounded per tier via ROW_NUMBER rather than by one LIMIT, and that is the
-- whole reason for the window function. A single budget is spent in arrival
-- order, so one project holding many records on a URL would push the
-- organization-level and platform rows past the cut, discarding the two most
-- useful things this can report. Some bound is necessary because tenants control
-- this row count and this runs from a form. The tier expression must keep
-- agreeing with scopeOf in Go, which ranks the result by the same ladder.
--
-- Matching is literal equality against a caller-supplied candidate set, not a
-- normalizing expression: remote_session_issuers_issuer_idx is on the raw
-- column, so wrapping `issuer` in anything turns this into a sequential scan.
-- ORDER BY rides created_at, not id, because generate_uuidv7 carries only
-- millisecond resolution and ties sort randomly.
WITH candidates AS (
    SELECT
        i.id,
        i.slug,
        i.name,
        i.issuer,
        i.project_id,
        i.organization_id,
        COALESCE(p.name, '')::text AS project_name,
        CASE
            WHEN i.project_id IS NOT NULL THEN 2
            WHEN i.organization_id IS NOT NULL THEN 1
            ELSE 0
        END AS tier,
        ROW_NUMBER() OVER (
            PARTITION BY CASE
                WHEN i.project_id IS NOT NULL THEN 2
                WHEN i.organization_id IS NOT NULL THEN 1
                ELSE 0
            END
            ORDER BY i.created_at ASC, i.id ASC
        ) AS tier_rank
    FROM remote_session_issuers AS i
    LEFT JOIN projects AS p ON p.id = i.project_id
    WHERE i.issuer = ANY(@issuers::text[])
      AND (
        i.organization_id = @organization_id
        OR (@include_global::boolean AND i.project_id IS NULL AND i.organization_id IS NULL)
      )
      AND i.deleted IS FALSE
)
SELECT
    id,
    slug,
    name,
    issuer,
    project_id,
    organization_id,
    project_name
FROM candidates
WHERE tier_rank <= @per_tier_limit::int
-- The caller's display order, so its ranking pass is a no-op here rather than
-- load-bearing. tier_rank is the within-tier created_at ordinal.
ORDER BY tier ASC, tier_rank ASC;

-- name: ListGlobalRemoteSessionIssuersByIssuerURL :many
-- Global issuers describing a given upstream authorization server. Feeds the
-- platform-tier duplicate preflight, which warns a platform administrator
-- before they curate a second catalog entry for one authorization server (the
-- global tier is unique on slug, but not on issuer).
--
-- Scoped to the global partition explicitly, matching every other query in that
-- block, rather than reusing ListRemoteSessionIssuersByIssuerURL with a NULL
-- project_id. That would return the same rows today only because `project_id =
-- NULL` is NULL and never TRUE — a tenancy boundary resting on three-valued
-- logic that nothing in the SQL states, which a plausible rewrite to `IS NOT
-- DISTINCT FROM` would silently turn into a listing of every issuer in the
-- database.
--
-- Matching is literal equality against a caller-supplied candidate set for the
-- same index reason as the queries above. Every row here is one tier, so
-- created_at ordering is the whole order.
SELECT *
FROM remote_session_issuers
WHERE issuer = ANY(@issuers::text[])
  AND project_id IS NULL
  AND organization_id IS NULL
  AND deleted IS FALSE
ORDER BY created_at ASC, id ASC
LIMIT sqlc.arg('limit_value');

-- name: GetOrganizationRemoteSessionIssuerByID :one
-- Any issuer in the org by id — organizational or project-specific — and, when
-- the caller opts in with include_global, any platform issuer.
--
-- Callers that go on to MUTATE the issuer must pass include_global = false. A
-- tenant must never edit, move, delete or migrate a platform row. The write
-- queries are independently scoped and would refuse anyway, but opting the
-- pre-read out keeps the refusal a clean 404 instead of a confusing partial
-- success. Callers that report an issuer's blast radius must also pass false
-- unless their counting queries are org-scoped: the delete-preflight helpers
-- count clients and name MCP servers across all tenants.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND (
    organization_id = @organization_id
    OR (@include_global::boolean AND project_id IS NULL AND organization_id IS NULL)
  )
  AND deleted IS FALSE;

-- name: GetOrganizationRemoteSessionIssuerByIDForUpdate :one
-- GetOrganizationRemoteSessionIssuerByID, holding a row lock until the
-- transaction ends. migrateIssuer decides whether a migration is legal by
-- reading the issuer's project_id, organization_id, and endpoint metadata, then
-- acts on that decision later in the same transaction. Without the row lock a
-- concurrent moveIssuer (which rewrites project_id) or updateIssuer (which
-- rewrites the endpoints) could commit in between, and the migration would
-- proceed against a scope or an authorization server it never validated.
--
-- The advisory lock in LockRemoteSessionIssuerForClientBinding does not cover
-- this: those writers never take it. The two locks guard different races, so
-- migrateIssuer takes both.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
FOR UPDATE;

-- name: UpdateOrganizationRemoteSessionIssuer :one
-- Same three-state narg semantics as UpdateRemoteSessionIssuer; scoped to any
-- issuer in the org (organizational or project-specific).
UPDATE remote_session_issuers
SET
    slug = COALESCE(sqlc.narg('slug'), slug),
    issuer = COALESCE(sqlc.narg('issuer'), issuer),
    name = CASE
        WHEN sqlc.narg('name')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('name'), name)
    END,
    logo_asset_id = CASE
        WHEN sqlc.narg('logo_asset_id')::text = '' THEN NULL
        WHEN sqlc.narg('logo_asset_id')::text IS NULL THEN logo_asset_id
        ELSE (sqlc.narg('logo_asset_id')::text)::uuid
    END,
    client_setup_documentation_url = CASE
        WHEN sqlc.narg('client_setup_documentation_url')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('client_setup_documentation_url'), client_setup_documentation_url)
    END,
    -- A new issuer URL resets every discovered column the edit does not restate.
    authorization_endpoint = CASE
        WHEN sqlc.narg('authorization_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('authorization_endpoint')
        ELSE COALESCE(sqlc.narg('authorization_endpoint'), authorization_endpoint)
    END,
    token_endpoint = CASE
        WHEN sqlc.narg('token_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('token_endpoint')
        ELSE COALESCE(sqlc.narg('token_endpoint'), token_endpoint)
    END,
    revocation_endpoint = CASE
        WHEN sqlc.narg('revocation_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('revocation_endpoint')
        ELSE COALESCE(sqlc.narg('revocation_endpoint'), revocation_endpoint)
    END,
    registration_endpoint = CASE
        WHEN sqlc.narg('registration_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('registration_endpoint')
        ELSE COALESCE(sqlc.narg('registration_endpoint'), registration_endpoint)
    END,
    -- A manually changed key URL invalidates every value derived from the old
    -- source. Omitting the field or explicitly restating the same URL keeps the
    -- cache; clearing or replacing it clears the cache atomically.
    jwks = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks ELSE NULL END,
    jwks_fetched_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_fetched_at ELSE NULL END,
    jwks_last_error = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_last_error ELSE NULL END,
    jwks_last_error_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_last_error_at ELSE NULL END,
    jwks_cache_expires_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_cache_expires_at ELSE NULL END,
    jwks_etag = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_etag ELSE NULL END,
    jwks_uri = CASE
        WHEN sqlc.narg('jwks_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('jwks_uri')
        ELSE COALESCE(sqlc.narg('jwks_uri'), jwks_uri)
    END,
    service_documentation = CASE
        WHEN sqlc.narg('service_documentation')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('service_documentation')
        ELSE COALESCE(sqlc.narg('service_documentation'), service_documentation)
    END,
    op_policy_uri = CASE
        WHEN sqlc.narg('op_policy_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('op_policy_uri')
        ELSE COALESCE(sqlc.narg('op_policy_uri'), op_policy_uri)
    END,
    op_tos_uri = CASE
        WHEN sqlc.narg('op_tos_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('op_tos_uri')
        ELSE COALESCE(sqlc.narg('op_tos_uri'), op_tos_uri)
    END,
    scopes_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('scopes_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('scopes_supported')::text[], scopes_supported) END,
    grant_types_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('grant_types_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('grant_types_supported')::text[], grant_types_supported) END,
    authorization_grant_profiles_supported = CASE
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN ARRAY[]::text[]
        ELSE COALESCE(sqlc.narg('authorization_grant_profiles_supported')::text[], authorization_grant_profiles_supported)
    END,
    metadata_fetched_at = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_fetched_at END,
    metadata_last_error = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error END,
    metadata_last_error_at = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error_at END,
    metadata_last_error_url = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error_url END,
    -- Keep the local projection source aligned with an explicit operator edit.
    -- A profile edit keeps discovery timestamps; only a fresh fetch replaces this evidence.
    metadata = CASE
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL
        WHEN sqlc.narg('authorization_grant_profiles_supported')::text[] IS NULL OR metadata IS NULL THEN metadata
        ELSE jsonb_set(metadata, '{authorization_grant_profiles_supported}', to_jsonb(sqlc.narg('authorization_grant_profiles_supported')::text[]))
    END,
    response_types_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('response_types_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('response_types_supported')::text[], response_types_supported) END,
    token_endpoint_auth_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('token_endpoint_auth_methods_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('token_endpoint_auth_methods_supported')::text[], token_endpoint_auth_methods_supported) END,
    code_challenge_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('code_challenge_methods_supported')::text[] ELSE COALESCE(sqlc.narg('code_challenge_methods_supported')::text[], code_challenge_methods_supported) END,
    client_id_metadata_document_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('client_id_metadata_document_supported')::boolean, FALSE) ELSE COALESCE(sqlc.narg('client_id_metadata_document_supported')::boolean, client_id_metadata_document_supported) END,
    userinfo_endpoint = CASE
        WHEN sqlc.narg('userinfo_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('userinfo_endpoint')
        ELSE COALESCE(sqlc.narg('userinfo_endpoint'), userinfo_endpoint)
    END,
    introspection_endpoint = CASE
        WHEN sqlc.narg('introspection_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('introspection_endpoint')
        ELSE COALESCE(sqlc.narg('introspection_endpoint'), introspection_endpoint)
    END,
    introspection_endpoint_auth_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('introspection_endpoint_auth_methods_supported')::text[] ELSE COALESCE(sqlc.narg('introspection_endpoint_auth_methods_supported')::text[], introspection_endpoint_auth_methods_supported) END,
    id_token_signing_alg_values_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('id_token_signing_alg_values_supported')::text[] ELSE COALESCE(sqlc.narg('id_token_signing_alg_values_supported')::text[], id_token_signing_alg_values_supported) END,
    claims_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('claims_supported')::text[] ELSE COALESCE(sqlc.narg('claims_supported')::text[], claims_supported) END,
    backchannel_logout_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('backchannel_logout_supported')::boolean ELSE COALESCE(sqlc.narg('backchannel_logout_supported')::boolean, backchannel_logout_supported) END,
    authorization_response_iss_parameter_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('authorization_response_iss_parameter_supported')::boolean ELSE COALESCE(sqlc.narg('authorization_response_iss_parameter_supported')::boolean, authorization_response_iss_parameter_supported) END,
    -- An empty array clears scope_override to NULL; omitted keeps it. resource_indicator_supported is set-only.
    scope_override = CASE
        WHEN sqlc.narg('scope_override')::text[] IS NULL THEN scope_override
        WHEN cardinality(sqlc.narg('scope_override')::text[]) = 0 THEN NULL
        ELSE sqlc.narg('scope_override')::text[]
    END,
    omit_scope_fallback = COALESCE(sqlc.narg('omit_scope_fallback'), omit_scope_fallback),
    resource_indicator_supported = COALESCE(sqlc.narg('resource_indicator_supported'), resource_indicator_supported),
    oidc = COALESCE(sqlc.narg('oidc'), oidc),
    passthrough = COALESCE(sqlc.narg('passthrough'), passthrough),
    tunneled_mcp_server_id = CASE
        WHEN sqlc.narg('tunneled_mcp_server_id')::text = '' THEN NULL
        WHEN sqlc.narg('tunneled_mcp_server_id')::text IS NULL THEN tunneled_mcp_server_id
        ELSE (sqlc.narg('tunneled_mcp_server_id')::text)::uuid
    END,
    updated_at = clock_timestamp()
WHERE id = @id AND organization_id = @organization_id AND deleted IS FALSE
RETURNING *;

-- name: DeleteOrganizationRemoteSessionIssuer :one
-- Soft-delete any issuer in the org (organizational or project-specific).
WITH deleted_parent AS (
UPDATE remote_session_issuers
SET deleted_at = clock_timestamp()
WHERE remote_session_issuers.id = @id AND remote_session_issuers.organization_id = @organization_id AND remote_session_issuers.deleted IS FALSE
RETURNING *
), tombstones AS (
 DELETE FROM remote_session_ema_bindings b USING deleted_parent p
 WHERE b.remote_session_issuer_id = p.id AND b.state = 'unlinked'
 AND (p.project_id IS NULL OR b.project_id = p.project_id)
 AND (p.project_id IS NOT NULL OR p.organization_id IS NULL OR b.organization_id = p.organization_id)
)
SELECT * FROM deleted_parent;

-- name: SetOrganizationRemoteSessionIssuerProject :one
-- Re-scope an issuer by setting (project-specific) or clearing (organizational)
-- its project_id. A NULL narg clears to organization-level; a value moves it
-- into that project. Scoped to any issuer in the org. May raise a unique
-- violation on (project_id, slug) when moving into a project that already has an
-- issuer with the same slug.
UPDATE remote_session_issuers
SET project_id = sqlc.narg('project_id')::uuid,
    updated_at = clock_timestamp()
WHERE id = @id AND organization_id = @organization_id AND deleted IS FALSE
RETURNING *;

-- name: ListOrganizationRemoteSessionClientsByIssuerID :many
-- Clients registered with an issuer, with the servers that offer each
-- registration and its active remote sessions. The issuer attachment IDs are
-- retained for consumers of the legacy attachment contract, not reachability.
--
-- ORG REACHABILITY (this predicate is repeated across every org-admin client
-- and session query; change them together):
--
--   (i.organization_id = @organization_id::text OR c.organization_id = @organization_id::text)
--
-- Reaching the org through the ISSUER alone was sufficient while every issuer a
-- tenant could attach to carried an organization_id. Platform issuers do not —
-- their organization_id is NULL by definition — so an issuer-only predicate
-- makes every tenant client on a platform issuer unreachable: not listable,
-- fetchable, patchable, deletable, and its sessions neither viewable nor
-- revocable. That is write-only state, so the client's own organization_id is
-- accepted as an alternative path to the same org.
--
-- The arm is additive on purpose. Every row reachable before is still reachable
-- on the issuer arm regardless of whether organization_id was ever backfilled
-- on older client rows, so this cannot silently narrow a result or undercount.
--
-- One operation retires the issuer arm rather than adding to it: migrating a
-- tenant client onto a platform issuer moves it under an issuer whose
-- organization_id is NULL, leaving c.organization_id as the sole path back to
-- the org for that row. Every tenant client writer populates that column, and
-- the historical rows that predate it were backfilled, so the fallback is not
-- load-bearing there. Any future writer that moves a client between tenancy
-- tiers depends on the same thing being true.
-- Global clients (project_id and organization_id both NULL) match neither arm
-- and stay correctly invisible to tenants; they are platform-admin owned.
SELECT
    sqlc.embed(c),
    (
        SELECT COALESCE(array_agg(DISTINCT usi.id ORDER BY usi.id), '{}'::uuid[])
        FROM mcp_server_remote_session_clients AS link
        JOIN mcp_servers AS associated ON associated.id = link.mcp_server_id
          AND associated.project_id = link.project_id AND NOT associated.deleted
        JOIN projects AS associated_project ON associated_project.id = associated.project_id
          AND associated_project.organization_id = link.organization_id AND NOT associated_project.deleted
        JOIN user_session_issuers AS usi ON usi.id = associated.user_session_issuer_id AND NOT usi.deleted
        WHERE link.remote_session_client_id = c.id AND NOT link.deleted
          AND link.organization_id = @organization_id::text
          AND (usi.project_id = associated_project.id OR (usi.project_id IS NULL AND usi.organization_id = associated_project.organization_id))
    )::uuid[] AS user_session_issuer_ids,
    (
        SELECT COUNT(DISTINCT m.id)
        FROM mcp_auth_clients AS ac
        JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id
          AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
        JOIN mcp_servers AS m ON m.id = offer.mcp_server_id
          AND m.project_id = offer.project_id AND m.deleted IS FALSE
        JOIN projects AS p ON p.id = m.project_id
          AND p.organization_id = offer.organization_id AND p.deleted IS FALSE
        WHERE ac.remote_session_client_id = c.id
          AND ac.organization_id = @organization_id::text
          AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
          AND ac.enabled AND ac.deleted IS FALSE
    )::bigint AS mcp_server_count,
    (
        SELECT COUNT(*)
        FROM remote_sessions AS s
        WHERE s.remote_session_client_id = c.id
          AND s.deleted IS FALSE
    )::bigint AS active_session_count
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.remote_session_issuer_id = @remote_session_issuer_id
  AND (i.organization_id = @organization_id::text OR c.organization_id = @organization_id::text)
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
  -- Clients left behind by a tombstoned identity provider connection are
  -- hidden; they stay reachable by id so the organization can delete them.
  AND NOT EXISTS (
    SELECT 1
    FROM identity_provider_connections AS ipc
    WHERE ipc.id = c.identity_provider_connection_id
      AND ipc.organization_id = c.organization_id
      AND ipc.deleted IS TRUE
  )
  AND (sqlc.narg('cursor')::uuid IS NULL OR c.id < sqlc.narg('cursor')::uuid)
ORDER BY c.id DESC
LIMIT sqlc.arg('limit_value');

-- name: GetOrganizationRemoteSessionRegistration :one
-- Apply the same registration tenancy as the legacy detail view without
-- reading the issuer attachment IDs that only that view exposes.
SELECT c.id
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @id
  AND (i.organization_id = @organization_id OR c.organization_id = @organization_id)
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE;

-- name: GetOrganizationRemoteSessionClientByID :one
-- A client in the org by id. See the ORG REACHABILITY note on
-- ListOrganizationRemoteSessionClientsByIssuerID for why the org is reached
-- through either the issuer or the client.
SELECT
    sqlc.embed(c),
    (
        SELECT COALESCE(array_agg(DISTINCT usi.id ORDER BY usi.id), '{}'::uuid[])
        FROM mcp_server_remote_session_clients AS link
        JOIN mcp_servers AS associated ON associated.id = link.mcp_server_id
          AND associated.project_id = link.project_id AND NOT associated.deleted
        JOIN projects AS associated_project ON associated_project.id = associated.project_id
          AND associated_project.organization_id = link.organization_id AND NOT associated_project.deleted
        JOIN user_session_issuers AS usi ON usi.id = associated.user_session_issuer_id AND NOT usi.deleted
        WHERE link.remote_session_client_id = c.id AND NOT link.deleted
          AND link.organization_id = sqlc.narg('organization_id')::text
          AND (usi.project_id = associated_project.id OR (usi.project_id IS NULL AND usi.organization_id = associated_project.organization_id))
    )::uuid[] AS user_session_issuer_ids
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @id
  AND (i.organization_id = sqlc.narg('organization_id')::text OR c.organization_id = sqlc.narg('organization_id')::text)
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE;

-- name: RotateLocalFixtureOrganizationRemoteSessionClient :one
UPDATE remote_session_clients
SET
    client_id = @client_id,
    client_id_issued_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND remote_session_issuer_id = @remote_session_issuer_id
  AND deleted IS FALSE
RETURNING *;

-- name: UpdateOrganizationRemoteSessionClient :one
-- Patch a client's fields. A replaced secret is written by
-- clientsecrets.Secrets in the same transaction. See the ORG REACHABILITY
-- note on
-- ListOrganizationRemoteSessionClientsByIssuerID. Note this mutates the CLIENT,
-- which the tenant owns, never the platform issuer it points at. A corrected
-- client_id resets the registration state as UpdateRemoteSessionClient does.
UPDATE remote_session_clients AS c
SET
    client_id = COALESCE(sqlc.narg('client_id'), c.client_id),
    client_id_issued_at = CASE
        WHEN sqlc.narg('client_id')::text IS DISTINCT FROM c.client_id AND sqlc.narg('client_id')::text IS NOT NULL THEN clock_timestamp()
        ELSE c.client_id_issued_at
    END,
    grant_types = CASE
        WHEN sqlc.narg('client_id')::text IS DISTINCT FROM c.client_id AND sqlc.narg('client_id')::text IS NOT NULL THEN NULL
        ELSE c.grant_types
    END,
    display_name = CASE
        WHEN sqlc.narg('display_name')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('display_name'), c.display_name)
    END,
    upstream_rejected_at = CASE
        WHEN sqlc.narg('client_id')::text IS DISTINCT FROM c.client_id AND sqlc.narg('client_id')::text IS NOT NULL THEN NULL
        ELSE c.upstream_rejected_at
    END,
    token_endpoint_auth_method = COALESCE(sqlc.narg('token_endpoint_auth_method'), c.token_endpoint_auth_method),
    token_endpoint_auth_audience_format = COALESCE(sqlc.narg('token_endpoint_auth_audience_format'), c.token_endpoint_auth_audience_format),
    scope = COALESCE(sqlc.narg('scope')::text[], c.scope),
    audience = CASE
        WHEN sqlc.narg('audience')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('audience'), c.audience)
    END,
    legacy_callback_url = COALESCE(sqlc.narg('legacy_callback_url'), c.legacy_callback_url),
    forward_client_name = COALESCE(sqlc.narg('forward_client_name'), c.forward_client_name),
    -- NULL leaves a limit unchanged and 0 removes it.
    session_inactivity_timeout_seconds = CASE
        WHEN sqlc.narg('session_inactivity_timeout_seconds')::integer IS NULL THEN c.session_inactivity_timeout_seconds
        WHEN sqlc.narg('session_inactivity_timeout_seconds')::integer = 0 THEN NULL
        ELSE sqlc.narg('session_inactivity_timeout_seconds')::integer
    END,
    session_maximum_duration_seconds = CASE
        WHEN sqlc.narg('session_maximum_duration_seconds')::integer IS NULL THEN c.session_maximum_duration_seconds
        WHEN sqlc.narg('session_maximum_duration_seconds')::integer = 0 THEN NULL
        ELSE sqlc.narg('session_maximum_duration_seconds')::integer
    END,
    updated_at = clock_timestamp()
FROM remote_session_issuers AS i
WHERE c.id = @id
  AND c.remote_session_issuer_id = i.id
  AND (i.organization_id = @organization_id OR c.organization_id = @organization_id)
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
RETURNING c.*;

-- name: DeleteOrganizationRemoteSessionClient :one
-- Soft-delete a client; the handler cascades the client's remote_sessions via
-- SoftDeleteRemoteSessionsByClientID. See the ORG REACHABILITY note on
-- ListOrganizationRemoteSessionClientsByIssuerID. Note this deletes the CLIENT,
-- which the tenant owns, never the platform issuer it points at.
UPDATE remote_session_clients AS c
SET deleted_at = clock_timestamp()
FROM remote_session_issuers AS i
WHERE c.id = @id
  AND c.remote_session_issuer_id = i.id
  AND (i.organization_id = @organization_id OR c.organization_id = @organization_id)
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
  AND NOT EXISTS (
    SELECT 1
    FROM user_session_issuers AS usi
    WHERE usi.trusted_remote_session_client_id = c.id
      AND usi.deleted IS FALSE
  )
RETURNING c.*;

-- name: ListOrganizationMcpServersUsingRegistration :many
-- Inventory describes live typed offers. Delete previews additionally include
-- disabled offers and concrete server associations that deletion could prune.
-- Neither derives server usage from a shared downstream sign-in issuer.
WITH affected AS (
    SELECT offer.mcp_server_id, offer.project_id
    FROM mcp_auth_clients AS ac
    JOIN remote_session_clients AS c ON c.id = ac.remote_session_client_id AND c.deleted IS FALSE
    JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id
      AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
    WHERE ac.organization_id = @organization_id::text AND ac.deleted IS FALSE
      AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      AND (ac.enabled OR @include_delete_impact::boolean)
      AND (sqlc.narg('client_id')::uuid IS NULL OR c.id = sqlc.narg('client_id'))
      AND (sqlc.narg('issuer_id')::uuid IS NULL OR c.remote_session_issuer_id = sqlc.narg('issuer_id'))
    UNION
    SELECT a.mcp_server_id, a.project_id
    FROM mcp_server_remote_session_clients AS a
    JOIN remote_session_clients AS c ON c.id = a.remote_session_client_id AND c.deleted IS FALSE
    WHERE @include_delete_impact::boolean AND a.organization_id = @organization_id::text
      AND a.deleted IS FALSE
      AND (sqlc.narg('client_id')::uuid IS NULL OR c.id = sqlc.narg('client_id'))
      AND (sqlc.narg('issuer_id')::uuid IS NULL OR c.remote_session_issuer_id = sqlc.narg('issuer_id'))
)
SELECT m.id, m.project_id, p.slug AS project_slug, m.name, m.slug,
       COALESCE(rms.url, '')::text AS url
FROM affected
JOIN mcp_servers AS m ON m.id = affected.mcp_server_id
  AND m.project_id = affected.project_id AND m.deleted IS FALSE
JOIN projects AS p ON p.id = m.project_id
  AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
LEFT JOIN remote_mcp_servers AS rms ON rms.id = m.remote_mcp_server_id
  AND rms.project_id = m.project_id AND rms.deleted IS FALSE
ORDER BY m.id DESC;

-- name: GetUserSessionIssuerOrganizationID :one
-- The organization a sign-in belongs to. A deleted sign-in still names the
-- organization a grant was consented in.
SELECT COALESCE(p.organization_id, usi.organization_id, '')::text AS organization_id
FROM user_session_issuers AS usi
LEFT JOIN projects AS p ON p.id = usi.project_id
WHERE usi.id = @id;

-- name: ListOrganizationMcpServersForClients :many
-- Lists the servers for a set of clients in one round trip,
-- each row tagged with the client it is attached through, so a consent page
-- or a login decides every bound client's resource from one load. Same
-- remote-only rule for associated registrations, held to the caller's
-- organization so the client ids cannot read another tenant's servers.
--
-- A server that offers a client through a live, enabled auth client is
-- attached to it as well,
-- whether or not a user session issuer links the two. The offer is judged as
-- the consent screen judges it: the auth client is the organization's and,
-- when it belongs to a project, the server's own. offered marks those rows,
-- which sort first for each client. url is the server's remote URL, for display.
-- resource is what the row contributes to the client's derived resource: an
-- offered tunneled server names its own resource identifier, because serving
-- routes the chosen client by that client's issuer, so the identifier cannot
-- unqualify a sibling's grant, and a provider that requires a resource needs it
-- on the login.
SELECT DISTINCT
    attached.client_id,
    m.id,
    m.project_id,
    p.slug AS project_slug,
    m.name,
    m.slug,
    COALESCE(rms.url, '')::text AS url,
    (CASE WHEN attached.offered THEN COALESCE(rms.url, tms.resource_identifier, '') ELSE COALESCE(rms.url, '') END)::text AS resource,
    attached.offered
FROM (
    SELECT link.remote_session_client_id AS client_id,
           linked.id AS mcp_server_id,
           FALSE AS offered
    FROM mcp_server_remote_session_clients AS link
    JOIN mcp_servers AS linked ON linked.id = link.mcp_server_id AND linked.project_id = link.project_id
    WHERE link.remote_session_client_id = ANY(@remote_session_client_ids::uuid[])
      AND link.organization_id = @organization_id::text AND NOT link.deleted
    UNION ALL
    SELECT ac.remote_session_client_id AS client_id,
           offering.id AS mcp_server_id,
           TRUE AS offered
    FROM mcp_auth_clients AS ac
    JOIN mcp_server_auth_clients AS offer
      ON offer.auth_client_id = ac.id
     AND offer.organization_id = ac.organization_id
     AND offer.deleted IS FALSE
    JOIN mcp_servers AS offering
      ON offering.id = offer.mcp_server_id
     AND offering.project_id = offer.project_id
    JOIN projects AS offering_project
      ON offering_project.id = offer.project_id
     AND offering_project.organization_id = offer.organization_id
     AND offering_project.deleted IS FALSE
    WHERE ac.organization_id = @organization_id::text
      AND ac.remote_session_client_id = ANY(@remote_session_client_ids::uuid[])
      AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      AND ac.enabled
      AND ac.deleted IS FALSE
) AS attached
JOIN mcp_servers AS m ON m.id = attached.mcp_server_id
JOIN projects AS p ON p.id = m.project_id
LEFT JOIN remote_mcp_servers AS rms ON rms.id = m.remote_mcp_server_id AND rms.project_id = m.project_id AND rms.deleted IS FALSE
LEFT JOIN tunneled_mcp_servers AS tms ON tms.id = m.tunneled_mcp_server_id AND tms.project_id = m.project_id AND tms.deleted IS FALSE
WHERE p.organization_id = @organization_id::text
  AND m.deleted IS FALSE
ORDER BY attached.client_id ASC, attached.offered DESC, m.id DESC;

-- name: ListOrganizationMcpServersAssociatedWithClients :many
-- ListOrganizationMcpServersForClients from each client's own server
-- associations instead of the servers on the user session issuers it is bound
-- to: a client serves the servers it is associated with, whichever issuer
-- fronts them. Same row shape and remote-only URL rule, held to the caller's
-- organization. Servers in deleted projects are left out.
SELECT DISTINCT
    a.remote_session_client_id AS client_id,
    m.id,
    m.project_id,
    p.slug AS project_slug,
    m.name,
    m.slug,
    COALESCE(rms.url, '')::text AS url
FROM mcp_server_remote_session_clients AS a
JOIN mcp_servers AS m ON m.id = a.mcp_server_id AND m.project_id = a.project_id AND m.deleted IS FALSE
JOIN projects AS p ON p.id = m.project_id AND p.deleted IS FALSE
LEFT JOIN remote_mcp_servers AS rms ON rms.id = m.remote_mcp_server_id AND rms.project_id = m.project_id AND rms.deleted IS FALSE
WHERE a.remote_session_client_id = ANY(@remote_session_client_ids::uuid[])
  AND a.organization_id = @organization_id::text
  AND a.deleted IS FALSE
ORDER BY a.remote_session_client_id ASC, m.id DESC;

-- name: GetRemoteSessionClientTenantOrganizationID :one
-- The organization a client belongs to: its own for an organization client,
-- its project's for a project client (deleted or not, so the flag still
-- resolves for that organization), and '' for a platform client.
SELECT COALESCE(c.organization_id, p.organization_id, '')::text AS organization_id
FROM remote_session_clients AS c
LEFT JOIN projects AS p ON p.id = c.project_id
WHERE c.id = @id
  AND c.deleted IS FALSE;

-- name: ListOrganizationMcpServerNamesForIssuer :many
-- A tenant-owned issuer's registrations identify the servers configured to use it.
SELECT DISTINCT m.id, m.name, COALESCE(rms.url, '')::text AS url
FROM mcp_server_remote_session_clients AS association
JOIN remote_session_clients AS c ON c.id = association.remote_session_client_id AND NOT c.deleted
JOIN mcp_servers AS m ON m.id = association.mcp_server_id AND m.project_id = association.project_id AND NOT m.deleted
JOIN projects AS project ON project.id = m.project_id AND project.organization_id = association.organization_id AND NOT project.deleted
LEFT JOIN remote_mcp_servers AS rms ON rms.id = m.remote_mcp_server_id AND rms.project_id = m.project_id AND NOT rms.deleted
WHERE c.remote_session_issuer_id = @remote_session_issuer_id AND NOT association.deleted;

-- name: LockRemoteSessionIssuerForClientBinding :exec
-- Serialize registration and trusted-issuer mutations against deletion and
-- scope changes on the same upstream issuer. Callers taking more than one lock
-- must take them in ascending issuer ID order.
SELECT pg_advisory_xact_lock(hashtextextended((@remote_session_issuer_id::uuid)::text, 0));

-- name: LockRemoteSessionIssuerForClientBindingSession :exec
-- Session-scoped counterpart used by registration rotation. Rotation must keep
-- the issuer's endpoint and tunnel snapshot stable across upstream HTTP calls,
-- but must not hold a database transaction open while making those calls. The
-- caller owns one dedicated pooled connection until it invokes the matching
-- unlock query.
SELECT pg_advisory_lock(hashtextextended((@remote_session_issuer_id::uuid)::text, 0));

-- name: UnlockRemoteSessionIssuerForClientBindingSession :one
SELECT pg_advisory_unlock(hashtextextended((@remote_session_issuer_id::uuid)::text, 0));

-- name: GetTrustedRemoteSessionIssuerForOrganization :one
-- A trusted issuer must be either global or organization-owned by the caller.
-- Project-specific issuers are deliberately excluded, including projects in
-- the same organization.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND project_id IS NULL
  AND (organization_id = @organization_id::text OR organization_id IS NULL)
  AND deleted IS FALSE;

-- name: LockTrustedRemoteSessionIssuerForOrganization :one
-- Repeats the issuer-only eligibility predicate after the caller has taken the
-- issuer advisory lock. The row lock prevents a capability or lifecycle write
-- from invalidating the reference before its transaction commits.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND project_id IS NULL
  AND (organization_id = @organization_id::text OR organization_id IS NULL)
  AND deleted IS FALSE
FOR SHARE;

-- name: GetTrustedRemoteSessionClientForOrganization :one
-- The exact live issuer/client pair eligible for organization identity-provider
-- login. Clients must be organization-owned by the caller; project, global,
-- and identity-provider-connection managed clients are deliberately excluded.
-- The issuer may be organization-owned or global, but the client must belong
-- to that exact issuer.
SELECT sqlc.embed(c), sqlc.embed(i)
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @client_id::uuid
  AND c.remote_session_issuer_id = @issuer_id::uuid
  AND c.project_id IS NULL
  AND c.organization_id = @organization_id::text
  AND c.deleted IS FALSE
  AND c.identity_provider_connection_id IS NULL
  AND i.id = @issuer_id::uuid
  AND i.project_id IS NULL
  AND (i.organization_id = @organization_id::text OR i.organization_id IS NULL)
  AND i.deleted IS FALSE;

-- name: LockTrustedRemoteSessionClientForOrganization :one
-- Callers first run the unlocked query above, then take the issuer advisory
-- lock, then run this query. Repeating the exact eligibility predicate closes
-- delete and re-scope races without allowing cross-tenant row locks.
SELECT sqlc.embed(c), sqlc.embed(i)
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE c.id = @client_id::uuid
  AND c.remote_session_issuer_id = @issuer_id::uuid
  AND c.project_id IS NULL
  AND c.organization_id = @organization_id::text
  AND c.deleted IS FALSE
  AND c.identity_provider_connection_id IS NULL
  AND i.id = @issuer_id::uuid
  AND i.project_id IS NULL
  AND (i.organization_id = @organization_id::text OR i.organization_id IS NULL)
  AND i.deleted IS FALSE
FOR SHARE OF c, i;

-- name: ListTrustedRemoteSessionClientsByIssuerID :many
-- Every live client actively used with this issuer for identity-provider login.
-- Issuer capability writers validate these rows before committing so an
-- existing trusted-login pair cannot be invalidated after it was linked.
-- Deliberately not tenant-scoped: issuer ids are globally unique, and changing
-- a global issuer must validate trusted clients in every organization.
SELECT c.*
FROM remote_session_clients AS c
WHERE c.remote_session_issuer_id = @remote_session_issuer_id
  AND c.deleted IS FALSE
  AND EXISTS (
    SELECT 1
    FROM user_session_issuers AS usi
    WHERE usi.trusted_remote_session_issuer_id = @remote_session_issuer_id
      AND usi.trusted_remote_session_client_id = c.id
      AND usi.deleted IS FALSE
  )
ORDER BY c.id;

-- name: CreateTestTrustedIssuerJWKSCache :one
-- Test fixture for conditional issuer-key cache writes.
INSERT INTO remote_session_issuers (organization_id, slug, issuer, jwks_uri)
VALUES (sqlc.narg('organization_id')::text, @slug, @issuer, @jwks_uri)
RETURNING id;

-- name: CreateTestTrustedIssuerOrganization :exec
INSERT INTO organization_metadata (id, name, slug)
VALUES (@id, @name, @slug);

-- name: UpdateTestTrustedIssuerConfiguration :exec
UPDATE remote_session_issuers
SET issuer = @issuer, jwks_uri = @jwks_uri, updated_at = clock_timestamp()
WHERE id = @id;

-- name: GetTrustedIssuerJWKSCache :one
-- Only administrator-configurable organization and global issuers can back
-- ID-JAG verification. The row id is selected through a trusted link first.
SELECT jwks, jwks_uri, jwks_fetched_at, jwks_cache_expires_at, jwks_etag,
       jwks_last_error, jwks_last_error_at, xmin::text AS revision
FROM remote_session_issuers
WHERE id = @id
  AND (organization_id = @organization_id::text OR organization_id IS NULL)
  AND project_id IS NULL
  AND issuer = @issuer::text
  AND jwks_uri = @jwks_uri::text
  AND deleted IS FALSE;

-- name: UpdateTrustedIssuerJWKSCache :execrows
-- A rotated URI or changed cache state must not be overwritten by the
-- result of an older fetch. project_id IS NULL keeps this write on the
-- organization/global trusted-issuer tiers.
UPDATE remote_session_issuers
SET jwks = @jwks::jsonb,
    jwks_fetched_at = @fetched_at::timestamptz,
    jwks_cache_expires_at = @cache_expires_at::timestamptz,
    jwks_etag = NULLIF(@etag::text, ''),
    jwks_last_error = NULLIF(@last_error::text, ''),
    jwks_last_error_at = @last_error_at::timestamptz,
    updated_at = clock_timestamp()
WHERE id = @id
  AND (organization_id = @organization_id::text OR organization_id IS NULL)
  AND project_id IS NULL
  AND issuer = @issuer::text
  AND jwks_uri = @jwks_uri
  AND deleted IS FALSE
  AND xmin::text = @prior_revision::text
  AND jwks IS NOT DISTINCT FROM @prior_jwks::jsonb
  AND jwks_fetched_at IS NOT DISTINCT FROM @prior_fetched_at::timestamptz
  AND jwks_cache_expires_at IS NOT DISTINCT FROM @prior_cache_expires_at::timestamptz;

-- name: MarkTrustedIssuerJWKSConsultFailure :execrows
UPDATE remote_session_issuers
SET jwks_last_error = @reason::text,
    jwks_last_error_at = @consulted_at::timestamptz,
    updated_at = clock_timestamp()
WHERE id = @id
  AND (organization_id = @organization_id::text OR organization_id IS NULL)
  AND project_id IS NULL
  AND issuer = @issuer::text
  AND jwks_uri = @jwks_uri
  AND deleted IS FALSE
  AND xmin::text = @prior_revision::text
  AND jwks IS NOT DISTINCT FROM @prior_jwks::jsonb
  AND jwks_fetched_at IS NOT DISTINCT FROM @prior_fetched_at::timestamptz
  AND jwks_cache_expires_at IS NOT DISTINCT FROM @prior_cache_expires_at::timestamptz;

-- name: ListConflictingClientBindingsForIssuerMigration :many
-- Find source and target registrations configured on the same tenant sign-in.
SELECT DISTINCT
    usi.id AS user_session_issuer_id,
    m.name AS mcp_server_name,
    COALESCE(rms.url, '')::text AS mcp_server_url
FROM mcp_server_remote_session_clients AS source
JOIN remote_session_clients AS source_client ON source_client.id = source.remote_session_client_id AND NOT source_client.deleted
JOIN mcp_servers AS m ON m.id = source.mcp_server_id AND m.project_id = source.project_id AND NOT m.deleted
JOIN projects AS project ON project.id = source.project_id AND project.organization_id = source.organization_id AND NOT project.deleted
JOIN user_session_issuers AS usi ON usi.id = m.user_session_issuer_id AND NOT usi.deleted
JOIN mcp_servers AS target_server ON target_server.user_session_issuer_id = usi.id AND NOT target_server.deleted
JOIN mcp_server_remote_session_clients AS target ON target.mcp_server_id = target_server.id
  AND target.project_id = target_server.project_id AND target.organization_id = source.organization_id AND NOT target.deleted
JOIN projects AS target_project ON target_project.id = target.project_id AND target_project.organization_id = target.organization_id AND NOT target_project.deleted
JOIN remote_session_clients AS target_client ON target_client.id = target.remote_session_client_id AND NOT target_client.deleted
LEFT JOIN remote_mcp_servers AS rms ON rms.id = m.remote_mcp_server_id AND rms.project_id = m.project_id AND NOT rms.deleted
WHERE source_client.remote_session_issuer_id = @source_issuer_id
  AND NOT source.deleted AND target_client.remote_session_issuer_id = @target_issuer_id
  AND (usi.project_id = project.id OR (usi.project_id IS NULL AND usi.organization_id = project.organization_id));

-- name: UpdateRemoteSessionClientsToRemoteSessionIssuer :execrows
-- Move every active client off the source issuer and onto the target. This is
-- the whole of an issuer migration: remote_session_clients is the only table
-- with a foreign key to remote_session_issuers, and remote_sessions reference
-- the client rather than the issuer, so the clients' sessions, tokens, and
-- user_session_issuer bindings all travel with the re-pointed rows and no user
-- re-authenticates.
--
-- Soft-deleted clients stay on the source issuer: they resolve nowhere, and
-- dragging tombstones onto the target would corrupt the returned migrated count.
-- Callers establish ownership of both issuers and hold the advisory locks from
-- LockRemoteSessionIssuerForClientBinding. Returns the number of clients moved.
--
-- Tenancy columns are left alone. When the target is a platform issuer this
-- retires the issuer arm of the ORG REACHABILITY predicate for the moved rows,
-- leaving the client's own organization_id as the sole path back to its
-- organization. Every writer that creates a tenant client populates that column,
-- so this is safe; it does mean a row that somehow lacked one would go
-- unreachable to its organization while its OAuth kept working.
UPDATE remote_session_clients
SET remote_session_issuer_id = @target_issuer_id,
    updated_at = clock_timestamp()
WHERE remote_session_issuer_id = @source_issuer_id
  AND deleted IS FALSE;

-- name: DescribeBoundClientUse :many
-- For each client bound to one user session issuer, who signs in through it on
-- behalf of a commit that configures one MCP server.
--
-- associated_with_mcp_server: the configured server is associated with the
-- client.
--
-- detached_from_mcp_server: an explicit detach of the client from the configured
-- server is on record, as a soft-deleted association. Automatic cleanup deletes
-- rows outright, so it never reads as one.
--
-- other_mcp_server_ids: other live MCP servers of the organization associated
-- with the client that reach it through this issuer, as their own issuer, as
-- the issuer of a gateway they are a member of, or as the organization's only
-- organization-level issuer.
--
-- association_provider_ids: the distinct live providers of the configured
-- server's live client associations, the same on every row.
--
-- Organization-wide, because an organization-owned client bound to an
-- organization-level issuer serves servers in every project.
SELECT
  requested.client_id::uuid AS remote_session_client_id,
  EXISTS (
    SELECT 1
    FROM mcp_server_remote_session_clients AS own
    WHERE own.mcp_server_id = @mcp_server_id::uuid
      AND own.remote_session_client_id = requested.client_id
      AND own.organization_id = @organization_id::text
      AND own.deleted IS FALSE
  )::boolean AS associated_with_mcp_server,
  EXISTS (
    SELECT 1
    FROM mcp_server_remote_session_clients AS detached
    WHERE detached.mcp_server_id = @mcp_server_id::uuid
      AND detached.remote_session_client_id = requested.client_id
      AND detached.organization_id = @organization_id::text
      AND detached.deleted IS TRUE
  )::boolean AS detached_from_mcp_server,
  ARRAY(
    SELECT a.mcp_server_id
    FROM mcp_server_remote_session_clients AS a
    JOIN mcp_servers AS s
      ON s.id = a.mcp_server_id
     AND s.project_id = a.project_id
     AND s.deleted IS FALSE
    JOIN projects AS p
      ON p.id = a.project_id
     AND p.organization_id = a.organization_id
     AND p.deleted IS FALSE
    WHERE a.organization_id = @organization_id::text
      AND a.remote_session_client_id = requested.client_id
      AND a.mcp_server_id <> @mcp_server_id::uuid
      AND a.deleted IS FALSE
      AND (
        s.user_session_issuer_id = @user_session_issuer_id::uuid
        OR EXISTS (
          SELECT 1
          FROM meta_mcp_servers AS gateway
          JOIN meta_mcp_server_members AS member
            ON member.meta_mcp_server_id = gateway.id
           AND member.project_id = gateway.project_id
           AND member.deleted IS FALSE
          WHERE gateway.user_session_issuer_id = @user_session_issuer_id::uuid
            AND gateway.organization_id = a.organization_id
            AND gateway.deleted IS FALSE
            AND member.mcp_server_id = s.id
        )
        OR EXISTS (
          SELECT 1
          FROM user_session_issuers AS organization_issuer
          WHERE organization_issuer.id = @user_session_issuer_id::uuid
            AND organization_issuer.project_id IS NULL
            AND organization_issuer.organization_id = a.organization_id
            AND organization_issuer.deleted IS FALSE
            AND (
              SELECT count(*)
              FROM user_session_issuers AS sibling
              WHERE sibling.organization_id = organization_issuer.organization_id
                AND sibling.project_id IS NULL
                AND sibling.deleted IS FALSE
            ) = 1
        )
      )
    ORDER BY a.mcp_server_id
  )::uuid[] AS other_mcp_server_ids,
  ARRAY(
      SELECT DISTINCT c.remote_session_issuer_id
      FROM mcp_server_remote_session_clients AS a
      JOIN remote_session_clients AS c
        ON c.id = a.remote_session_client_id
       AND c.deleted IS FALSE
       AND (c.project_id = a.project_id
            OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = a.organization_id)))
      JOIN remote_session_issuers AS provider
        ON provider.id = c.remote_session_issuer_id
       AND provider.deleted IS FALSE
       AND (provider.project_id = a.project_id
            OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = a.organization_id)))
      WHERE a.mcp_server_id = @mcp_server_id::uuid
        AND a.organization_id = @organization_id::text
        AND a.deleted IS FALSE
  )::uuid[] AS association_provider_ids
FROM unnest(@remote_session_client_ids::uuid[]) AS requested(client_id);

-- name: DescribeUserSessionIssuerConsumers :one
-- Who else consumes one user session issuer's bindings besides the MCP server a
-- commit configures, across the organization's projects.
--
-- sole_consumer: no other live server or gateway uses the issuer, so a client
-- bound to it can only be meant for the configured server.
--
-- reads_bindings: another live consumer signs in through the issuer's bindings
-- without an association to show for it: a gateway, or a server that is not
-- directly Remote MCP-backed. A client may be in use by one even though no
-- association says so.
SELECT
  (NOT EXISTS (
    SELECT 1
    FROM mcp_servers AS s
    JOIN projects AS p ON p.id = s.project_id
    WHERE s.user_session_issuer_id = @user_session_issuer_id::uuid
      AND s.id <> @mcp_server_id::uuid
      AND p.organization_id = @organization_id::text
      AND p.deleted IS FALSE
      AND s.deleted IS FALSE
  ) AND NOT EXISTS (
    SELECT 1
    FROM meta_mcp_servers AS g
    JOIN projects AS p ON p.id = g.project_id
    WHERE g.user_session_issuer_id = @user_session_issuer_id::uuid
      AND g.organization_id = @organization_id::text
      AND p.deleted IS FALSE
      AND g.deleted IS FALSE
  ))::boolean AS sole_consumer,
  (EXISTS (
    SELECT 1
    FROM mcp_servers AS s
    JOIN projects AS p ON p.id = s.project_id
    WHERE s.user_session_issuer_id = @user_session_issuer_id::uuid
      AND s.id <> @mcp_server_id::uuid
      AND s.remote_mcp_server_id IS NULL
      AND p.organization_id = @organization_id::text
      AND p.deleted IS FALSE
      AND s.deleted IS FALSE
  ) OR EXISTS (
    SELECT 1
    FROM meta_mcp_servers AS g
    JOIN projects AS p ON p.id = g.project_id
    WHERE g.user_session_issuer_id = @user_session_issuer_id::uuid
      AND g.organization_id = @organization_id::text
      AND p.deleted IS FALSE
      AND g.deleted IS FALSE
  ))::boolean AS reads_bindings;

-- name: ListGatewaysFrontingMCPServer :many
-- The live gateways one MCP server is a member of, each with the live user
-- session issuer its consent signs in through. Ordered so callers lock the
-- issuers deterministically.
SELECT gateway.id AS meta_mcp_server_id, gateway_issuer.id AS user_session_issuer_id
FROM meta_mcp_server_members AS member
JOIN meta_mcp_servers AS gateway
  ON gateway.id = member.meta_mcp_server_id
 AND gateway.project_id = member.project_id
 AND gateway.deleted IS FALSE
JOIN projects AS project
  ON project.id = gateway.project_id
 AND project.organization_id = @organization_id::text
 AND project.deleted IS FALSE
JOIN user_session_issuers AS gateway_issuer
  ON gateway_issuer.id = gateway.user_session_issuer_id
 AND gateway_issuer.deleted IS FALSE
 AND (gateway_issuer.project_id = gateway.project_id
      OR (gateway_issuer.project_id IS NULL AND gateway_issuer.organization_id = project.organization_id))
WHERE member.mcp_server_id = @mcp_server_id::uuid
  AND member.project_id = @project_id::uuid
  AND member.deleted IS FALSE
ORDER BY gateway_issuer.id, gateway.id;

-- name: ListOnlyOrganizationUserSessionIssuer :many
-- The organization's organization-level user session issuer when it has exactly
-- one, which is the issuer the organization gateway signs in through. No row
-- when it has none or several.
SELECT issuer.id
FROM user_session_issuers AS issuer
WHERE issuer.project_id IS NULL
  AND issuer.organization_id = @organization_id::text
  AND issuer.deleted IS FALSE
  AND (
    SELECT count(*)
    FROM user_session_issuers AS sibling
    WHERE sibling.organization_id = issuer.organization_id
      AND sibling.project_id IS NULL
      AND sibling.deleted IS FALSE
  ) = 1;

-- name: ListProxiedMCPServersUsingClientAtAnotherAddress :many
-- The other live proxied MCP servers of the organization associated with a
-- client whose upstream address is not the given one. A person holds one grant
-- per client, and that grant records one resource, so only one of these servers
-- can use it at a time. A tunneled server has no fixed address, so it always
-- counts as another address. Trailing slashes are ignored, as token routing
-- ignores them.
SELECT other.id
FROM mcp_server_remote_session_clients AS association
JOIN mcp_servers AS other
  ON other.id = association.mcp_server_id
 AND other.project_id = association.project_id
 AND other.deleted IS FALSE
LEFT JOIN remote_mcp_servers AS remote
  ON remote.id = other.remote_mcp_server_id
 AND remote.project_id = other.project_id
 AND remote.deleted IS FALSE
WHERE association.organization_id = @organization_id::text
  AND association.remote_session_client_id = @remote_session_client_id::uuid
  AND association.mcp_server_id <> @mcp_server_id::uuid
  AND association.deleted IS FALSE
  AND (other.remote_mcp_server_id IS NOT NULL OR other.tunneled_mcp_server_id IS NOT NULL)
  AND (remote.url IS NULL OR rtrim(remote.url, '/') <> rtrim(@upstream_url::text, '/'))
ORDER BY other.id;

-- name: ListGatewayMembersCaptureWouldAddAtAnotherAddress :many
-- The other live proxied members of gateways on a user session issuer that
-- reconcile would associate with a client newly bound there, because the issuer
-- then holds a client of their derived provider, and whose upstream address is
-- not the given one. A recorded association or explicit detach for the pair
-- stops that capture. Trailing slashes are ignored, as token routing ignores them.
SELECT DISTINCT member_server.id
FROM meta_mcp_servers AS gateway
JOIN meta_mcp_server_members AS member
  ON member.meta_mcp_server_id = gateway.id
 AND member.project_id = gateway.project_id
 AND member.deleted IS FALSE
JOIN mcp_servers AS member_server
  ON member_server.id = member.mcp_server_id
 AND member_server.project_id = member.project_id
 AND member_server.deleted IS FALSE
 AND (member_server.remote_mcp_server_id IS NOT NULL OR member_server.tunneled_mcp_server_id IS NOT NULL)
LEFT JOIN remote_mcp_servers AS remote
  ON remote.id = member_server.remote_mcp_server_id
 AND remote.project_id = member_server.project_id
 AND remote.deleted IS FALSE
WHERE gateway.user_session_issuer_id = @user_session_issuer_id::uuid
  AND gateway.organization_id = @organization_id::text
  AND gateway.deleted IS FALSE
  AND member_server.id <> @mcp_server_id::uuid
  AND member_server.remote_session_issuer_id = @remote_session_issuer_id::uuid
  AND (remote.url IS NULL OR rtrim(remote.url, '/') <> rtrim(@upstream_url::text, '/'))
  AND NOT EXISTS (
    SELECT 1
    FROM mcp_server_remote_session_clients AS recorded
    WHERE recorded.mcp_server_id = member_server.id
      AND recorded.remote_session_client_id = @remote_session_client_id::uuid
  )
ORDER BY member_server.id;

-- name: UserSessionIssuerHasConsumersWithoutAssociations :one
-- Whether anything signs in through a user session issuer's bindings without an
-- association to show for it, besides one gateway member giving up a client: a
-- server on the issuer itself, which can fall back to an unclaimed client, or a
-- hosted member of a gateway on the issuer, which serves from every client the
-- issuer binds.
SELECT (
  EXISTS (
    SELECT 1
    FROM mcp_servers AS direct
    JOIN projects AS project
      ON project.id = direct.project_id
     AND project.organization_id = @organization_id::text
     AND project.deleted IS FALSE
    WHERE direct.user_session_issuer_id = @user_session_issuer_id::uuid
      AND direct.deleted IS FALSE
  ) OR EXISTS (
    SELECT 1
    FROM meta_mcp_servers AS gateway
    JOIN meta_mcp_server_members AS member
      ON member.meta_mcp_server_id = gateway.id
     AND member.project_id = gateway.project_id
     AND member.deleted IS FALSE
    JOIN mcp_servers AS hosted
      ON hosted.id = member.mcp_server_id
     AND hosted.project_id = member.project_id
     AND hosted.deleted IS FALSE
     AND hosted.remote_mcp_server_id IS NULL
     AND hosted.tunneled_mcp_server_id IS NULL
    WHERE gateway.user_session_issuer_id = @user_session_issuer_id::uuid
      AND gateway.organization_id = @organization_id::text
      AND gateway.deleted IS FALSE
      AND hosted.id <> @mcp_server_id::uuid
  )
)::boolean AS has_consumers;

-- name: HasLivePrincipalRemoteSessionBindingsForClientBinding :one
-- Report whether any unrevoked agent attachment goes through a client's binding
-- to a user session issuer, which deleting that binding would cascade-delete.
-- Organization-wide: an organization admin can change an organization-owned
-- client's binding to an organization-level issuer, and attachments through it
-- can live in any project.
SELECT EXISTS (
  SELECT 1
  FROM principal_remote_session_bindings AS b
  JOIN projects AS bp ON bp.id = b.project_id AND bp.organization_id = b.organization_id AND bp.deleted IS FALSE
  JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
    AND a.deleted IS FALSE AND a.revoked_at IS NULL
  WHERE b.organization_id = @organization_id
    AND b.remote_session_client_id = @remote_session_client_id
    AND b.user_session_issuer_id = @user_session_issuer_id
    AND b.revoked_at IS NULL
);

-- name: ListOrganizationRemoteSessionsByClientID :many
-- Sessions minted against a client. See the ORG REACHABILITY note on
-- ListOrganizationRemoteSessionClientsByIssuerID.
SELECT sqlc.embed(s),
  u.display_name AS subject_display_name,
  u.email AS subject_email
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
LEFT JOIN users AS u ON s.subject_urn = 'user:' || u.id AND u.deleted_at IS NULL
LEFT JOIN agents a ON s.subject_urn = 'agent:' || a.id::text AND a.organization_id = @organization_id AND a.deleted IS FALSE
WHERE s.remote_session_client_id = @remote_session_client_id
  AND (i.organization_id = @organization_id OR c.organization_id = @organization_id)
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
  AND (sqlc.narg('cursor')::uuid IS NULL OR s.id < sqlc.narg('cursor')::uuid)

  AND (@search::text = '' OR strpos(lower(s.subject_urn::text || ' ' || COALESCE(u.display_name, '') || ' ' || COALESCE(u.email, '') || ' ' || COALESCE(a.name, '')), lower(@search)) > 0)
  AND CASE @status::text WHEN 'active' THEN (LEAST(s.authorization_expires_at, CASE WHEN (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) THEN s.refresh_expires_at ELSE s.access_expires_at END) IS NULL OR LEAST(s.authorization_expires_at, CASE WHEN (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) THEN s.refresh_expires_at ELSE s.access_expires_at END) > now()) WHEN 'expired' THEN LEAST(s.authorization_expires_at, CASE WHEN (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) THEN s.refresh_expires_at ELSE s.access_expires_at END) <= now() ELSE TRUE END
  AND (sqlc.narg('created_after')::timestamptz IS NULL OR s.created_at >= sqlc.narg('created_after'))
  AND (sqlc.narg('created_before')::timestamptz IS NULL OR s.created_at < sqlc.narg('created_before'))
  AND (sqlc.narg('cursor_id')::uuid IS NULL OR CASE WHEN @sort::text IN ('oldest','expiry') THEN
  (CASE @sort::text WHEN 'last_used' THEN COALESCE(s.last_used_at, '0001-01-01'::timestamptz) WHEN 'expiry' THEN COALESCE(LEAST(s.authorization_expires_at, CASE WHEN (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) THEN s.refresh_expires_at ELSE s.access_expires_at END), '9999-12-31'::timestamptz) ELSE s.created_at END, s.id) > (sqlc.narg('cursor_time')::timestamptz, sqlc.narg('cursor_id')::uuid)
  ELSE (CASE @sort::text WHEN 'last_used' THEN COALESCE(s.last_used_at, '0001-01-01'::timestamptz) WHEN 'expiry' THEN COALESCE(LEAST(s.authorization_expires_at, CASE WHEN (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) THEN s.refresh_expires_at ELSE s.access_expires_at END), '9999-12-31'::timestamptz) ELSE s.created_at END, s.id) < (sqlc.narg('cursor_time')::timestamptz, sqlc.narg('cursor_id')::uuid) END)
ORDER BY
 CASE WHEN @sort::text IN ('oldest','expiry') THEN CASE @sort::text WHEN 'last_used' THEN COALESCE(s.last_used_at, '0001-01-01'::timestamptz) WHEN 'expiry' THEN COALESCE(LEAST(s.authorization_expires_at, CASE WHEN (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) THEN s.refresh_expires_at ELSE s.access_expires_at END), '9999-12-31'::timestamptz) ELSE s.created_at END END ASC,
 CASE WHEN @sort::text NOT IN ('oldest','expiry','id') THEN CASE @sort::text WHEN 'last_used' THEN COALESCE(s.last_used_at, '0001-01-01'::timestamptz) WHEN 'expiry' THEN COALESCE(LEAST(s.authorization_expires_at, CASE WHEN (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) THEN s.refresh_expires_at ELSE s.access_expires_at END), '9999-12-31'::timestamptz) ELSE s.created_at END END DESC,
 CASE WHEN @sort::text IN ('oldest','expiry') THEN s.id END ASC,
 CASE WHEN @sort::text NOT IN ('oldest','expiry') THEN s.id END DESC
LIMIT sqlc.arg('limit_value');

-- name: RevokeOrganizationRemoteSession :one
-- Soft-delete a single session. Returns the owning client's project_id so the
-- handler can attribute the audit event to the right project (NULL for
-- organization-level clients). See the ORG REACHABILITY note on
-- ListOrganizationRemoteSessionClientsByIssuerID.
UPDATE remote_sessions AS s
SET deleted_at = stamp.stamped_at,
    -- Tombstones keep credentials for upstream revocation but no identity.
    upstream_subject = NULL,
    upstream_email = NULL,
    upstream_display_name = NULL,
    identity_source = NULL,
    enrichment = NULL,
    -- The credential is gone, so nothing it was observed doing survives it.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_reason ELSE NULLIF(@ended_reason::text, '') END,
    ended_at = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN stamp.stamped_at END
FROM remote_session_clients AS c, remote_session_issuers AS i, (SELECT clock_timestamp() AS stamped_at) AS stamp
WHERE s.id = @id
  AND s.remote_session_client_id = c.id
  AND c.remote_session_issuer_id = i.id
  AND (i.organization_id = @organization_id OR c.organization_id = @organization_id)
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
RETURNING s.*, c.project_id AS client_project_id;

-- name: GetOrganizationRemoteSessionByID :one
-- Load a single active session by id. Returns the full embedded session row
-- (including the encrypted refresh token, which the org-admin refresh handler
-- needs but the API view never exposes), the owning client's project_id for
-- audit attribution, and the resolved subject identity for the returned view.
-- See the ORG REACHABILITY note on
-- ListOrganizationRemoteSessionClientsByIssuerID.
SELECT sqlc.embed(s),
  c.project_id AS client_project_id,
  u.display_name AS subject_display_name,
  u.email AS subject_email
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
LEFT JOIN users AS u ON s.subject_urn = 'user:' || u.id AND u.deleted_at IS NULL
WHERE s.id = @id
  AND (i.organization_id = @organization_id OR c.organization_id = @organization_id)
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE;

-- Global remote-session admin surface — issuers and clients shared across every
-- organization (project_id NULL AND organization_id NULL). Curated by Speakeasy
-- platform admins. Every query is scoped strictly to that global partition; the
-- create paths reuse CreateRemoteSessionIssuer / CreateRemoteSessionClient with
-- NULL project_id and NULL organization_id.

-- name: ListGlobalRemoteSessionIssuers :many
-- Platform issuers for the platform-admin catalog, each with the two client
-- counts that decide whether it can be deleted.
--
-- GLOBAL VS TENANT CLIENT COUNTS (mirrored by
-- GetGlobalRemoteSessionIssuerWithClientCountsByID; change them together):
--
-- global_client_count covers the clients a platform admin owns and can remove
-- themselves. tenant_client_count covers the clients organizations registered
-- against the shared issuer, which a platform admin can neither see nor delete.
-- The split matches the conflict DeleteGlobalIssuer raises, so the catalog can
-- explain a blocked delete up front instead of only after the 409. A single
-- total would report blockers without saying whose they are.
SELECT
    sqlc.embed(i),
    (
        SELECT COUNT(*)
        FROM remote_session_clients AS c
        WHERE c.remote_session_issuer_id = i.id
          AND c.project_id IS NULL
          AND c.organization_id IS NULL
          AND c.deleted IS FALSE
    )::bigint AS global_client_count,
    (
        SELECT COUNT(*)
        FROM remote_session_clients AS c
        WHERE c.remote_session_issuer_id = i.id
          AND (c.project_id IS NOT NULL OR c.organization_id IS NOT NULL)
          AND c.deleted IS FALSE
    )::bigint AS tenant_client_count,
    (
        SELECT COUNT(*)
        FROM user_session_issuers AS u
        WHERE u.trusted_remote_session_issuer_id = i.id
          AND u.deleted IS FALSE
    )::bigint AS trusted_user_session_issuer_count
FROM remote_session_issuers AS i
WHERE i.project_id IS NULL
  AND i.organization_id IS NULL
  AND i.deleted IS FALSE
  AND (sqlc.narg('cursor')::uuid IS NULL OR i.id < sqlc.narg('cursor')::uuid)
ORDER BY i.id DESC
LIMIT sqlc.arg('limit_value');

-- name: GetGlobalRemoteSessionIssuerByID :one
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND project_id IS NULL
  AND organization_id IS NULL
  AND deleted IS FALSE;

-- name: GetGlobalRemoteSessionIssuerWithClientCountsByID :one
-- A single platform issuer with the same two counts
-- ListGlobalRemoteSessionIssuers returns; see the GLOBAL VS TENANT CLIENT
-- COUNTS note there. Serves the platform-admin detail read, which needs the
-- counts to describe a delete before it is attempted. The plain
-- GetGlobalRemoteSessionIssuerByID stays for the update/delete pre-reads, which
-- only establish that the id names a platform issuer.
SELECT
    sqlc.embed(i),
    (
        SELECT COUNT(*)
        FROM remote_session_clients AS c
        WHERE c.remote_session_issuer_id = i.id
          AND c.project_id IS NULL
          AND c.organization_id IS NULL
          AND c.deleted IS FALSE
    )::bigint AS global_client_count,
    (
        SELECT COUNT(*)
        FROM remote_session_clients AS c
        WHERE c.remote_session_issuer_id = i.id
          AND (c.project_id IS NOT NULL OR c.organization_id IS NOT NULL)
          AND c.deleted IS FALSE
    )::bigint AS tenant_client_count,
    (
        SELECT COUNT(*)
        FROM user_session_issuers AS u
        WHERE u.trusted_remote_session_issuer_id = i.id
          AND u.deleted IS FALSE
    )::bigint AS trusted_user_session_issuer_count
FROM remote_session_issuers AS i
WHERE i.id = @id
  AND i.project_id IS NULL
  AND i.organization_id IS NULL
  AND i.deleted IS FALSE;

-- name: GetGlobalRemoteSessionIssuerByIDForUpdate :one
-- Locks the issuer row so DeleteGlobalIssuer's count-then-delete and
-- CreateGlobalClient's exists-then-insert serialize instead of racing.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND project_id IS NULL
  AND organization_id IS NULL
  AND deleted IS FALSE
FOR UPDATE;

-- name: UpdateGlobalRemoteSessionIssuer :one
-- Same three-state narg semantics as UpdateRemoteSessionIssuer; scoped to the
-- global partition (project_id NULL, organization_id NULL).
UPDATE remote_session_issuers
SET
    slug = COALESCE(sqlc.narg('slug'), slug),
    issuer = COALESCE(sqlc.narg('issuer'), issuer),
    name = CASE
        WHEN sqlc.narg('name')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('name'), name)
    END,
    logo_asset_id = CASE
        WHEN sqlc.narg('logo_asset_id')::text = '' THEN NULL
        WHEN sqlc.narg('logo_asset_id')::text IS NULL THEN logo_asset_id
        ELSE (sqlc.narg('logo_asset_id')::text)::uuid
    END,
    client_setup_documentation_url = CASE
        WHEN sqlc.narg('client_setup_documentation_url')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('client_setup_documentation_url'), client_setup_documentation_url)
    END,
    -- A new issuer URL resets every discovered column the edit does not restate.
    authorization_endpoint = CASE
        WHEN sqlc.narg('authorization_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('authorization_endpoint')
        ELSE COALESCE(sqlc.narg('authorization_endpoint'), authorization_endpoint)
    END,
    token_endpoint = CASE
        WHEN sqlc.narg('token_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('token_endpoint')
        ELSE COALESCE(sqlc.narg('token_endpoint'), token_endpoint)
    END,
    revocation_endpoint = CASE
        WHEN sqlc.narg('revocation_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('revocation_endpoint')
        ELSE COALESCE(sqlc.narg('revocation_endpoint'), revocation_endpoint)
    END,
    registration_endpoint = CASE
        WHEN sqlc.narg('registration_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('registration_endpoint')
        ELSE COALESCE(sqlc.narg('registration_endpoint'), registration_endpoint)
    END,
    -- A manually changed key URL invalidates every value derived from the old
    -- source. Omitting the field or explicitly restating the same URL keeps the
    -- cache; clearing or replacing it clears the cache atomically.
    jwks = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks ELSE NULL END,
    jwks_fetched_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_fetched_at ELSE NULL END,
    jwks_last_error = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_last_error ELSE NULL END,
    jwks_last_error_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_last_error_at ELSE NULL END,
    jwks_cache_expires_at = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_cache_expires_at ELSE NULL END,
    jwks_etag = CASE WHEN (sqlc.narg('issuer')::text IS NULL OR sqlc.narg('issuer')::text = issuer) AND (sqlc.narg('jwks_uri')::text IS NULL OR (sqlc.narg('jwks_uri')::text <> '' AND sqlc.narg('jwks_uri')::text IS NOT DISTINCT FROM jwks_uri)) THEN jwks_etag ELSE NULL END,
    jwks_uri = CASE
        WHEN sqlc.narg('jwks_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('jwks_uri')
        ELSE COALESCE(sqlc.narg('jwks_uri'), jwks_uri)
    END,
    service_documentation = CASE
        WHEN sqlc.narg('service_documentation')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('service_documentation')
        ELSE COALESCE(sqlc.narg('service_documentation'), service_documentation)
    END,
    op_policy_uri = CASE
        WHEN sqlc.narg('op_policy_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('op_policy_uri')
        ELSE COALESCE(sqlc.narg('op_policy_uri'), op_policy_uri)
    END,
    op_tos_uri = CASE
        WHEN sqlc.narg('op_tos_uri')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('op_tos_uri')
        ELSE COALESCE(sqlc.narg('op_tos_uri'), op_tos_uri)
    END,
    scopes_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('scopes_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('scopes_supported')::text[], scopes_supported) END,
    grant_types_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('grant_types_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('grant_types_supported')::text[], grant_types_supported) END,
    authorization_grant_profiles_supported = CASE
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN ARRAY[]::text[]
        ELSE COALESCE(sqlc.narg('authorization_grant_profiles_supported')::text[], authorization_grant_profiles_supported)
    END,
    metadata_fetched_at = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_fetched_at END,
    metadata_last_error = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error END,
    metadata_last_error_at = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error_at END,
    metadata_last_error_url = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL ELSE metadata_last_error_url END,
    -- Keep the local projection source aligned with an explicit operator edit.
    -- A profile edit keeps discovery timestamps; only a fresh fetch replaces this evidence.
    metadata = CASE
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN NULL
        WHEN sqlc.narg('authorization_grant_profiles_supported')::text[] IS NULL OR metadata IS NULL THEN metadata
        ELSE jsonb_set(metadata, '{authorization_grant_profiles_supported}', to_jsonb(sqlc.narg('authorization_grant_profiles_supported')::text[]))
    END,
    response_types_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('response_types_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('response_types_supported')::text[], response_types_supported) END,
    token_endpoint_auth_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('token_endpoint_auth_methods_supported')::text[], ARRAY[]::text[]) ELSE COALESCE(sqlc.narg('token_endpoint_auth_methods_supported')::text[], token_endpoint_auth_methods_supported) END,
    code_challenge_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('code_challenge_methods_supported')::text[] ELSE COALESCE(sqlc.narg('code_challenge_methods_supported')::text[], code_challenge_methods_supported) END,
    client_id_metadata_document_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN COALESCE(sqlc.narg('client_id_metadata_document_supported')::boolean, FALSE) ELSE COALESCE(sqlc.narg('client_id_metadata_document_supported')::boolean, client_id_metadata_document_supported) END,
    userinfo_endpoint = CASE
        WHEN sqlc.narg('userinfo_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('userinfo_endpoint')
        ELSE COALESCE(sqlc.narg('userinfo_endpoint'), userinfo_endpoint)
    END,
    introspection_endpoint = CASE
        WHEN sqlc.narg('introspection_endpoint')::text = '' THEN NULL
        WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('introspection_endpoint')
        ELSE COALESCE(sqlc.narg('introspection_endpoint'), introspection_endpoint)
    END,
    introspection_endpoint_auth_methods_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('introspection_endpoint_auth_methods_supported')::text[] ELSE COALESCE(sqlc.narg('introspection_endpoint_auth_methods_supported')::text[], introspection_endpoint_auth_methods_supported) END,
    id_token_signing_alg_values_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('id_token_signing_alg_values_supported')::text[] ELSE COALESCE(sqlc.narg('id_token_signing_alg_values_supported')::text[], id_token_signing_alg_values_supported) END,
    claims_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('claims_supported')::text[] ELSE COALESCE(sqlc.narg('claims_supported')::text[], claims_supported) END,
    backchannel_logout_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('backchannel_logout_supported')::boolean ELSE COALESCE(sqlc.narg('backchannel_logout_supported')::boolean, backchannel_logout_supported) END,
    authorization_response_iss_parameter_supported = CASE WHEN sqlc.narg('issuer')::text IS NOT NULL AND sqlc.narg('issuer')::text <> issuer THEN sqlc.narg('authorization_response_iss_parameter_supported')::boolean ELSE COALESCE(sqlc.narg('authorization_response_iss_parameter_supported')::boolean, authorization_response_iss_parameter_supported) END,
    -- An empty array clears scope_override to NULL; omitted keeps it. resource_indicator_supported is set-only.
    scope_override = CASE
        WHEN sqlc.narg('scope_override')::text[] IS NULL THEN scope_override
        WHEN cardinality(sqlc.narg('scope_override')::text[]) = 0 THEN NULL
        ELSE sqlc.narg('scope_override')::text[]
    END,
    omit_scope_fallback = COALESCE(sqlc.narg('omit_scope_fallback'), omit_scope_fallback),
    resource_indicator_supported = COALESCE(sqlc.narg('resource_indicator_supported'), resource_indicator_supported),
    oidc = COALESCE(sqlc.narg('oidc'), oidc),
    passthrough = COALESCE(sqlc.narg('passthrough'), passthrough),
    updated_at = clock_timestamp()
WHERE id = @id AND project_id IS NULL AND organization_id IS NULL AND deleted IS FALSE
RETURNING *;

-- name: DeleteGlobalRemoteSessionIssuer :one
WITH deleted_parent AS (
UPDATE remote_session_issuers
SET deleted_at = clock_timestamp()
WHERE remote_session_issuers.id = @id AND remote_session_issuers.project_id IS NULL AND remote_session_issuers.organization_id IS NULL AND remote_session_issuers.deleted IS FALSE
RETURNING *
), tombstones AS (
 DELETE FROM remote_session_ema_bindings b USING deleted_parent p
 WHERE b.remote_session_issuer_id = p.id AND b.state = 'unlinked'
 AND (p.project_id IS NULL OR b.project_id = p.project_id)
 AND (p.project_id IS NOT NULL OR p.organization_id IS NULL OR b.organization_id = p.organization_id)
)
SELECT * FROM deleted_parent;

-- name: ListGlobalRemoteSessionClientsByIssuerID :many
-- Global clients registered with a global issuer. Global clients carry no
-- user_session_issuer attachments, so the view is built without the join-table
-- array.
SELECT *
FROM remote_session_clients
WHERE remote_session_issuer_id = @remote_session_issuer_id
  AND project_id IS NULL
  AND organization_id IS NULL
  AND deleted IS FALSE
  AND (sqlc.narg('cursor')::uuid IS NULL OR id < sqlc.narg('cursor')::uuid)
ORDER BY id DESC
LIMIT sqlc.arg('limit_value');

-- name: GetGlobalRemoteSessionClientByID :one
SELECT *
FROM remote_session_clients
WHERE id = @id
  AND project_id IS NULL
  AND organization_id IS NULL
  AND deleted IS FALSE;

-- name: UpdateGlobalRemoteSessionClient :one
-- Patch a global client's non-issuer fields. A replaced secret is written by
-- clientsecrets.Secrets in the same transaction.
UPDATE remote_session_clients
SET
    token_endpoint_auth_method = COALESCE(sqlc.narg('token_endpoint_auth_method'), token_endpoint_auth_method),
    token_endpoint_auth_audience_format = COALESCE(sqlc.narg('token_endpoint_auth_audience_format'), token_endpoint_auth_audience_format),
    scope = COALESCE(sqlc.narg('scope')::text[], scope),
    audience = CASE
        WHEN sqlc.narg('audience')::text = '' THEN NULL
        ELSE COALESCE(sqlc.narg('audience'), audience)
    END,
    legacy_callback_url = COALESCE(sqlc.narg('legacy_callback_url'), legacy_callback_url),
    updated_at = clock_timestamp()
WHERE id = @id AND project_id IS NULL AND organization_id IS NULL AND deleted IS FALSE
RETURNING *;

-- name: DeleteGlobalRemoteSessionClient :one
UPDATE remote_session_clients
SET deleted_at = clock_timestamp()
WHERE id = @id AND project_id IS NULL AND organization_id IS NULL AND deleted IS FALSE
RETURNING *;

-- TENANT PARTITION (used by platform-admin issuer migration):
--
--   (project_id IS NOT NULL OR organization_id IS NOT NULL)
--
-- Selects every issuer some organization owns, project-specific or
-- organization-level, across all tenants, and excludes the global partition
-- where both columns are NULL. The disjunction rather than a plain
-- `organization_id IS NOT NULL` is deliberate: project-specific issuers written
-- before organization_id existed on this table carry a NULL there, and those
-- legacy rows are exactly the duplicates convergence exists to clean up.

-- name: GetTenantRemoteSessionIssuerByID :one
-- Any organization's issuer by id, unscoped by tenant. Only the platform-admin
-- migration surface may use this: every tenant-facing read must stay scoped to
-- the caller's own organization or project.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND (project_id IS NOT NULL OR organization_id IS NOT NULL)
  AND deleted IS FALSE;

-- name: GetTenantRemoteSessionIssuerByIDForUpdate :one
-- GetTenantRemoteSessionIssuerByID holding a row lock until the transaction
-- ends. The platform migration reads the source's scope and endpoint metadata to
-- decide whether the migration is legal, then acts on that decision later in the
-- same transaction; without the lock a concurrent moveIssuer (which rewrites
-- project_id) or updateIssuer (which rewrites the endpoints) could commit in
-- between and the migration would proceed against a scope or an authorization
-- server it never validated. Callers must already hold the advisory locks from
-- LockRemoteSessionIssuerForClientBinding, which order these row locks so two
-- concurrent migrations of the same pair cannot deadlock.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND (project_id IS NOT NULL OR organization_id IS NOT NULL)
  AND deleted IS FALSE
FOR UPDATE;

-- name: GetProjectOrganizationID :one
-- The organization owning a project. Resolves the affected organization when a
-- legacy project-scoped issuer carries no organization_id of its own, so a
-- platform-admin migration of such a row can still name the tenant it touched.
SELECT organization_id
FROM projects
WHERE id = @id AND deleted IS FALSE;

-- name: DeleteTenantRemoteSessionIssuer :one
-- Soft-delete any organization's issuer, unscoped by tenant. Platform-admin
-- migration only: it tombstones the emptied source after its clients have been
-- re-pointed. The org-scoped DeleteOrganizationRemoteSessionIssuer stays the
-- only delete a tenant-facing handler may call.
WITH deleted_parent AS (
UPDATE remote_session_issuers
SET deleted_at = clock_timestamp()
WHERE remote_session_issuers.id = @id
  AND (remote_session_issuers.project_id IS NOT NULL OR remote_session_issuers.organization_id IS NOT NULL)
  AND remote_session_issuers.deleted IS FALSE
RETURNING *
), tombstones AS (
 DELETE FROM remote_session_ema_bindings b USING deleted_parent p
 WHERE b.remote_session_issuer_id = p.id AND b.state = 'unlinked'
 AND (p.project_id IS NULL OR b.project_id = p.project_id)
 AND (p.project_id IS NOT NULL OR p.organization_id IS NULL OR b.organization_id = p.organization_id)
)
SELECT * FROM deleted_parent;

-- name: ListTenantRemoteSessionIssuersByIssuerURL :many
-- Tenant issuers that describe the same upstream authorization server as a
-- platform issuer, so a platform admin can see which organizations could
-- converge onto the shared catalog entry. Each row carries the owning
-- organization and the client count that would move.
--
-- Matching is literal equality against a caller-supplied candidate set rather
-- than a normalizing expression, for the same reason as
-- ListRemoteSessionIssuersByIssuerURL: remote_session_issuers_issuer_idx is on
-- the raw column, so any expression around `issuer` makes it unusable. The
-- caller canonicalizes in Go and expands the result back into the closed set of
-- raw spellings via matchCandidates, keeping `= ANY` a series of index probes.
--
-- The owning organization is taken from the issuer, falling back to its
-- project's. A project-scoped issuer written before organization_id existed on
-- this table carries NULL there, and those legacy duplicates are exactly what
-- convergence exists to clean up, so reporting them as belonging to nobody would
-- hide the owner of the rows most likely to be migrated.
--
-- organization_metadata is joined LEFT and its name coalesced. There is no
-- organizations table, and the metadata row is populated by WorkOS sync, so an
-- inner join would silently drop candidates whose organization has not synced.
-- projects is joined LEFT for the same reason.
--
-- Ordered by descending id with an id cursor, matching every other
-- platform-admin listing. ListRemoteSessionIssuersByIssuerURL orders by
-- created_at instead because it feeds a precedence resolution that needs
-- "oldest within a tier" to mean what it says; this listing only has to
-- enumerate, so it takes the paginable ordering rather than the chronological
-- one.
SELECT
    sqlc.embed(i),
    COALESCE(i.organization_id, p.organization_id, '')::text AS owner_organization_id,
    COALESCE(om.name, '')::text AS organization_name,
    (
        SELECT COUNT(*)
        FROM remote_session_clients AS c
        WHERE c.remote_session_issuer_id = i.id
          AND c.deleted IS FALSE
    )::bigint AS client_count
FROM remote_session_issuers AS i
LEFT JOIN projects AS p ON p.id = i.project_id
LEFT JOIN organization_metadata AS om ON om.id = COALESCE(i.organization_id, p.organization_id)
WHERE i.issuer = ANY(@issuers::text[])
  AND (i.project_id IS NOT NULL OR i.organization_id IS NOT NULL)
  AND i.deleted IS FALSE
  AND (sqlc.narg('cursor')::uuid IS NULL OR i.id < sqlc.narg('cursor')::uuid)
ORDER BY i.id DESC
LIMIT sqlc.arg('limit_value');

-- name: TouchRemoteSessionLastUsed :exec
-- Records that this grant's upstream token was attached to an outbound
-- request. Distinct from last_refresh_attempt_at, which records keepalive work
-- rather than traffic. Coalesced by the cutoff for the same reason as the
-- user_sessions stamp: most executions must match no rows.
-- Only the exact grant the token came from, while it is still inside its
-- stored inactivity and maximum deadlines, is stamped, so a send after
-- either deadline, or after a reconnect replaced the grant, cannot reopen
-- it. Scoped by the exact row and its tenant-owned client; this table carries
-- no project_id. The client is read, never locked.
-- A stamp also moves the stored inactivity deadline forward by the time since
-- the last use, from the grant's own stored deadline, never past the stored
-- maximum, and leaves it NULL when none is stored. The stored deadline is the
-- last use plus the timeout as sessiondeadlines.Compute set it, with the same
-- base (last use, else start of the grant, else creation) and one-hour floor,
-- so moving it by the same distance as the base keeps it consistent with the
-- client's limits. A stamp that waits for a limit change holding the grant
-- re-reads the row when that change commits, so it moves the newly stored
-- deadline.
UPDATE remote_sessions AS s
SET last_used_at = @now_ts::timestamptz,
    session_idle_expires_at = CASE
        WHEN s.session_idle_expires_at IS NULL THEN NULL
        ELSE LEAST((s.session_idle_expires_at - COALESCE(s.last_used_at, s.authorized_at, s.created_at)) + @now_ts::timestamptz, s.session_expires_at)
    END
FROM remote_session_clients AS c
WHERE c.id = s.remote_session_client_id
  AND s.id = @id
  AND s.remote_session_client_id = @remote_session_client_id
  AND s.grant_generation = @grant_generation
  AND s.deleted IS FALSE
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > @now_ts::timestamptz)
  AND (s.session_expires_at IS NULL OR s.session_expires_at > @now_ts::timestamptz)
  AND (s.last_used_at IS NULL OR s.last_used_at <= @used_cutoff::timestamptz);

-- name: SetRemoteSessionLockTimeout :one
-- Sets lock_timeout for the rest of the transaction (or until the enclosing
-- savepoint is rolled back). A use stamp uses it to bound its wait for a
-- grant row; sessiondeadlines.Lock to bound one attempt by its budget.
SELECT set_config('lock_timeout', @timeout::text, true);

-- name: GetRemoteSessionLockTimeout :one
SELECT current_setting('lock_timeout')::text AS timeout;

-- name: GetRemoteSessionIssuerForMetadataRefresh :one
-- Tier-agnostic read for the on-use refresh, scoped by the listed identity so a moved row matches nothing.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND issuer = @issuer::text
  AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND deleted IS FALSE;

-- name: LockRemoteSessionIssuerForMetadataRefresh :one
-- Row lock for the refresh's audit snapshot, taken after discovery so it never spans an upstream call.
SELECT *
FROM remote_session_issuers
WHERE id = @id
  AND issuer = @issuer::text
  AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND deleted IS FALSE
FOR UPDATE;

-- name: ReprojectRemoteSessionIssuerMetadataCapabilities :one
-- Restates advertised grant profiles and fills capability columns that are still NULL from the stored document; a value an operator or a fetch already set stands, and metadata and the tracking columns stay as they are. The columns written are exactly the ones metadata_needs_reprojection tests: userinfo_endpoint and introspection_endpoint are left to the fetch, since NULL there is a value (the issuer advertises none) rather than a gap.
UPDATE remote_session_issuers
SET
    authorization_grant_profiles_supported = @authorization_grant_profiles_supported::text[],
    code_challenge_methods_supported = COALESCE(code_challenge_methods_supported, @code_challenge_methods_supported::text[]),
    introspection_endpoint_auth_methods_supported = COALESCE(introspection_endpoint_auth_methods_supported, @introspection_endpoint_auth_methods_supported::text[]),
    id_token_signing_alg_values_supported = COALESCE(id_token_signing_alg_values_supported, @id_token_signing_alg_values_supported::text[]),
    claims_supported = COALESCE(claims_supported, @claims_supported::text[]),
    backchannel_logout_supported = COALESCE(backchannel_logout_supported, @backchannel_logout_supported::boolean),
    authorization_response_iss_parameter_supported = COALESCE(authorization_response_iss_parameter_supported, @authorization_response_iss_parameter_supported::boolean),
    updated_at = clock_timestamp()
WHERE id = @id
  AND issuer = @issuer::text
  AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND deleted IS FALSE
RETURNING *;

-- name: RecordRemoteSessionIssuerMetadataRefreshFailure :execrows
-- Records a failed refresh only if the row is as the refresh read it: any newer write, fetch or failure, wins. A URL marks the failure transient.
UPDATE remote_session_issuers
SET
    metadata_last_error = @metadata_last_error::text,
    metadata_last_error_at = clock_timestamp(),
    metadata_last_error_url = NULLIF(@metadata_last_error_url::text, ''),
    updated_at = clock_timestamp()
WHERE id = @id
  AND issuer = @issuer::text
  AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND metadata_fetched_at IS NOT DISTINCT FROM sqlc.narg('observed_metadata_fetched_at')::timestamptz
  AND updated_at = @observed_updated_at::timestamptz
  AND deleted IS FALSE;

-- name: RecordRemoteSessionIssuerMetadataReprojectionFailure :execrows
-- Records that the stored document could not be re-projected, under the same compare as a refresh failure. A pending upstream error keeps its timestamp and retry URL, so a local decode failure never turns a transient upstream failure into a definitive one. Otherwise this becomes a new definitive failure and clears any stale retry URL, which keeps a poison document from being re-projected on every use.
UPDATE remote_session_issuers
SET
    metadata_last_error = @metadata_last_error::text,
    metadata_last_error_at = CASE
        WHEN metadata_last_error_at IS NOT NULL AND (metadata_fetched_at IS NULL OR metadata_last_error_at > metadata_fetched_at) THEN metadata_last_error_at
        ELSE statement_timestamp()
    END,
    metadata_last_error_url = CASE
        WHEN metadata_last_error_at IS NOT NULL AND (metadata_fetched_at IS NULL OR metadata_last_error_at > metadata_fetched_at) THEN metadata_last_error_url
        ELSE NULL
    END,
    updated_at = clock_timestamp()
WHERE id = @id
  AND issuer = @issuer::text
  AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND metadata_fetched_at IS NOT DISTINCT FROM sqlc.narg('observed_metadata_fetched_at')::timestamptz
  AND updated_at = @observed_updated_at::timestamptz
  AND deleted IS FALSE;

-- name: SetRemoteSessionIssuerMetadataTracking :exec
-- Test fixture: sets the tracking columns and stored document directly.
UPDATE remote_session_issuers
SET
    metadata = NULLIF(@metadata::text, '')::jsonb,
    metadata_fetched_at = sqlc.narg('metadata_fetched_at')::timestamptz,
    metadata_last_error = NULLIF(@metadata_last_error::text, ''),
    metadata_last_error_at = sqlc.narg('metadata_last_error_at')::timestamptz,
    metadata_last_error_url = NULLIF(@metadata_last_error_url::text, ''),
    updated_at = clock_timestamp()
WHERE id = @id
  AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND deleted IS FALSE;

-- name: ForceRemoteSessionClientRegistrationFixture :execrows
-- Test fixture: stamps the lifecycle columns a rotation reads, so a test can
-- stage a client whose issuer has rejected it or whose secret has expired.
UPDATE remote_session_clients
SET client_secret_expires_at = sqlc.narg('client_secret_expires_at'),
    upstream_rejected_at = sqlc.narg('upstream_rejected_at'),
    updated_at = clock_timestamp()
WHERE id = @id
  AND deleted IS FALSE;

-- name: ForceRemoteSessionIssuerRegistrationEndpointFixture :execrows
-- Test fixture: sets the registration endpoint on a client's issuer, which is
-- where a rotation re-registers the client. NULL stages an issuer that
-- publishes none.
UPDATE remote_session_issuers AS i
SET registration_endpoint = sqlc.narg('registration_endpoint'),
    updated_at = clock_timestamp()
FROM remote_session_clients AS c
WHERE c.id = @client_id
  AND i.id = c.remote_session_issuer_id;

-- name: SoftDeleteRemoteSessionClientFixture :execrows
-- Test fixture: plants a tombstoned client for management-link rejection tests
-- without coupling those tests to a second service's authorization path.
UPDATE remote_session_clients
SET deleted_at = clock_timestamp()
WHERE id = @id
  AND deleted IS FALSE;

-- name: SoftDeleteRemoteSessionIssuerFixture :execrows
-- Test fixture: plants a tombstoned issuer for management-link rejection tests
-- without coupling those tests to a second service's authorization path.
UPDATE remote_session_issuers
SET deleted_at = clock_timestamp()
WHERE id = @id
  AND deleted IS FALSE;

-- name: SetOrganizationRemoteSessionClientCredentialsFixture :exec
-- Test fixture: change an organization-level login client during a browser
-- flow. A planted secret counts a new revision, as every secret writer does.
UPDATE remote_session_clients
SET client_id = coalesce(sqlc.narg('client_id')::text, client_id),
    client_secret_encrypted = coalesce(sqlc.narg('client_secret_encrypted')::text, client_secret_encrypted),
    client_secret_org_encrypted = CASE WHEN sqlc.narg('client_secret_encrypted')::text IS NULL THEN client_secret_org_encrypted ELSE NULL END,
    client_secret_generation = client_secret_generation + CASE WHEN sqlc.narg('client_secret_encrypted')::text IS NULL THEN 0 ELSE 1 END
WHERE id = @id AND organization_id = @organization_id AND project_id IS NULL;

-- name: SetOrganizationRemoteSessionClientCallbackBaseURLFixture :exec
-- Test fixture: record a callback origin on an organization-level login client.
UPDATE remote_session_clients
SET callback_base_url = @callback_base_url
WHERE id = @id AND organization_id = @organization_id AND project_id IS NULL;

-- name: SoftDeleteOrganizationRemoteSessionClientFixture :exec
UPDATE remote_session_clients SET deleted_at = clock_timestamp()
WHERE id = @id AND organization_id = @organization_id AND project_id IS NULL;

-- name: GetPrincipalRemoteSessionBinding :one
-- Read current credentials from the attached row, never a replacement after deletion.
-- A grant past its registration's inactivity or maximum-duration limit is not
-- returned, as in GetActiveRemoteSession.
SELECT s.*
FROM principal_remote_session_bindings AS b
JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
  AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
  AND a.owner_reassignment_required_at IS NULL
JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
  AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
JOIN remote_sessions AS s ON s.id = b.remote_session_id
  AND EXISTS (SELECT 1 FROM users lender JOIN organization_user_relationships lm ON lm.user_id = lender.id AND lm.organization_id = a.organization_id AND lm.deleted_at IS NULL WHERE 'user:' || lender.id = s.subject_urn AND lender.deleted_at IS NULL)
  AND b.attached_by_subject_id = s.subject_urn
  AND s.remote_session_client_id = b.remote_session_client_id
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN user_session_issuers AS usi ON usi.id = b.user_session_issuer_id
JOIN user_session_issuers AS provenance ON provenance.id = s.user_session_issuer_id
JOIN projects AS p ON p.id = b.project_id AND p.organization_id = b.organization_id AND p.deleted IS FALSE
JOIN remote_session_issuers AS issuer ON issuer.id = c.remote_session_issuer_id
WHERE b.project_id = @project_id::uuid
  AND b.organization_id = @organization_id::text
  AND b.principal_id = @principal_id::uuid
  AND b.user_session_issuer_id = @user_session_issuer_id::uuid
  AND b.remote_session_client_id = @remote_session_client_id::uuid
  AND b.revoked_at IS NULL
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE
  AND usi.deleted IS FALSE
  AND provenance.deleted IS FALSE
  AND issuer.deleted IS FALSE
  AND (issuer.project_id = p.id OR (issuer.project_id IS NULL AND (issuer.organization_id IS NULL OR issuer.organization_id = p.organization_id)))
  AND (provenance.project_id = @project_id::uuid OR (provenance.project_id IS NULL AND provenance.organization_id = @organization_id::text))
  AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > clock_timestamp())
  AND (s.session_expires_at IS NULL OR s.session_expires_at > clock_timestamp());

-- name: ListEligiblePrincipalRemoteSessionBindings :many
-- Read current credentials from the attached row, never a replacement after deletion.
-- A grant past its registration's inactivity or maximum-duration limit is not
-- returned, as in GetActiveRemoteSession.
SELECT s.*
FROM principal_remote_session_bindings AS b
JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
  AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
  AND a.owner_reassignment_required_at IS NULL
JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
  AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
JOIN remote_sessions AS s ON s.id = b.remote_session_id
  AND EXISTS (SELECT 1 FROM users lender JOIN organization_user_relationships lm ON lm.user_id = lender.id AND lm.organization_id = a.organization_id AND lm.deleted_at IS NULL WHERE 'user:' || lender.id = s.subject_urn AND lender.deleted_at IS NULL)
  AND b.attached_by_subject_id = s.subject_urn
  AND s.remote_session_client_id = b.remote_session_client_id
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN user_session_issuers AS usi ON usi.id = b.user_session_issuer_id
JOIN user_session_issuers AS provenance ON provenance.id = s.user_session_issuer_id
JOIN projects AS p ON p.id = b.project_id AND p.organization_id = b.organization_id AND p.deleted IS FALSE
JOIN remote_session_issuers AS issuer ON issuer.id = c.remote_session_issuer_id
WHERE b.project_id = @project_id::uuid
  AND b.organization_id = @organization_id::text
  AND b.principal_id = @principal_id::uuid
  AND b.user_session_issuer_id = @user_session_issuer_id::uuid
  AND b.revoked_at IS NULL
  AND s.deleted IS FALSE
  AND c.deleted IS FALSE
  AND usi.deleted IS FALSE
  AND provenance.deleted IS FALSE
  AND issuer.deleted IS FALSE
  AND (issuer.project_id = p.id OR (issuer.project_id IS NULL AND (issuer.organization_id IS NULL OR issuer.organization_id = p.organization_id)))
  AND (provenance.project_id = @project_id::uuid OR (provenance.project_id IS NULL AND provenance.organization_id = @organization_id::text))
  AND (usi.project_id = @project_id::uuid OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > clock_timestamp())
  AND (s.session_expires_at IS NULL OR s.session_expires_at > clock_timestamp());

-- name: ListPrincipalRemoteSessionCandidates :many
SELECT sqlc.embed(s), u.display_name AS subject_display_name, u.email AS subject_email
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
JOIN user_session_issuers AS usi ON usi.id = @user_session_issuer_id::uuid
JOIN user_session_issuers AS source ON source.id = s.user_session_issuer_id
JOIN projects AS p ON p.id = @project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE
LEFT JOIN users AS u ON s.subject_urn = 'user:' || u.id AND u.deleted_at IS NULL
-- The sign-in a connection came from is provenance, not registration authority.
WHERE (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
  AND (usi.project_id = p.id OR (usi.project_id IS NULL AND usi.organization_id = p.organization_id))
  AND (source.project_id = p.id OR (source.project_id IS NULL AND source.organization_id = p.organization_id))
  AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id = p.organization_id OR i.organization_id IS NULL)))
  AND c.deleted IS FALSE AND i.deleted IS FALSE AND usi.deleted IS FALSE AND source.deleted IS FALSE
  AND s.deleted IS FALSE AND s.subject_urn = @subject_urn
  -- Only a grant the runtime would still resolve is offered: past either
  -- registration lifetime limit it needs a reconnect, not an attachment.
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > clock_timestamp())
  AND (s.session_expires_at IS NULL OR s.session_expires_at > clock_timestamp())
  AND (sqlc.narg('cursor')::uuid IS NULL OR s.id < sqlc.narg('cursor')::uuid)
  AND (sqlc.narg('client_filter')::uuid IS NULL OR s.remote_session_client_id = sqlc.narg('client_filter')::uuid)
ORDER BY s.id DESC
LIMIT sqlc.narg('limit_value')::int;

-- name: LockPrincipalAttachmentIssuer :one
-- Serialize creation/refresh with an issuer rekey or deletion before taking
-- any registration or grant locks.
SELECT usi.id
FROM user_session_issuers AS usi
JOIN projects AS p ON p.id = @project_id::uuid AND p.organization_id = @organization_id::text AND NOT p.deleted
WHERE usi.id = @user_session_issuer_id::uuid AND NOT usi.deleted
  AND (usi.project_id = p.id OR (usi.project_id IS NULL AND usi.organization_id = p.organization_id))
FOR SHARE OF usi;

-- name: AttachPrincipalRemoteSessionBinding :one
-- Lock the exact grant to serialize insertion with session revoke/reconnect.
INSERT INTO principal_remote_session_bindings
(project_id, organization_id, principal_id, user_session_issuer_id, remote_session_client_id, remote_session_id, grant_generation, attached_by_subject_id)
SELECT p.id, p.organization_id, @principal_id, usi.id, c.id, s.id, s.grant_generation, @subject_urn
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
JOIN user_session_issuers AS usi ON usi.id = @user_session_issuer_id::uuid
JOIN user_session_issuers AS source ON source.id = s.user_session_issuer_id
JOIN projects AS p ON p.id = @project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE
-- The sign-in a connection came from is provenance, not registration authority.
WHERE (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
  AND (usi.project_id = p.id OR (usi.project_id IS NULL AND usi.organization_id = p.organization_id))
  AND (source.project_id = p.id OR (source.project_id IS NULL AND source.organization_id = p.organization_id))
  AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id = p.organization_id OR i.organization_id IS NULL)))
  AND c.deleted IS FALSE AND i.deleted IS FALSE AND usi.deleted IS FALSE AND source.deleted IS FALSE
  AND s.deleted IS FALSE AND s.subject_urn = @subject_urn
  AND s.id = @remote_session_id
  -- Never attach a grant the runtime would refuse for its registration's
  -- lifetime limits; existing attachments are left to the runtime checks.
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > clock_timestamp())
  AND (s.session_expires_at IS NULL OR s.session_expires_at > clock_timestamp())
  AND EXISTS (SELECT 1 FROM agents AS a WHERE a.id = @principal_id AND a.organization_id = p.organization_id AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL AND a.owner_reassignment_required_at IS NULL)
FOR UPDATE OF s
ON CONFLICT (project_id, principal_id, user_session_issuer_id, remote_session_client_id) WHERE revoked_at IS NULL
DO UPDATE SET grant_generation = EXCLUDED.grant_generation, updated_at = clock_timestamp()
WHERE principal_remote_session_bindings.remote_session_id = EXCLUDED.remote_session_id
  AND principal_remote_session_bindings.project_id = EXCLUDED.project_id
  AND principal_remote_session_bindings.organization_id = EXCLUDED.organization_id
  AND principal_remote_session_bindings.attached_by_subject_id = EXCLUDED.attached_by_subject_id
RETURNING id, principal_id, user_session_issuer_id, remote_session_client_id, remote_session_id, grant_generation;

-- name: ListPrincipalRemoteSessionBindings :many
-- Keep unavailable bindings discoverable for explicit detach, but return no
-- source identity. The handler adds a canonical view only for an eligible
-- source row that remains eligible for this exact attachment.
SELECT b.id, b.principal_id, b.user_session_issuer_id, b.remote_session_client_id, b.remote_session_id, b.grant_generation, u.display_name AS subject_display_name, u.email AS subject_email
FROM principal_remote_session_bindings AS b
JOIN remote_sessions AS s ON s.id = b.remote_session_id AND s.remote_session_client_id = b.remote_session_client_id
LEFT JOIN users AS u ON s.subject_urn = 'user:' || u.id AND u.deleted_at IS NULL
JOIN projects AS p ON p.id = b.project_id AND p.organization_id = b.organization_id AND p.deleted IS FALSE
JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
WHERE b.project_id = @project_id AND b.organization_id = @organization_id
  AND b.principal_id = @principal_id AND b.user_session_issuer_id = @user_session_issuer_id
  AND b.attached_by_subject_id = s.subject_urn
  AND b.revoked_at IS NULL
ORDER BY b.id;

-- name: DetachPrincipalRemoteSessionBinding :one
UPDATE principal_remote_session_bindings AS b
SET revoked_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE b.project_id = @project_id AND b.organization_id = @organization_id
  AND b.principal_id = @principal_id AND b.user_session_issuer_id = @user_session_issuer_id
  AND b.id = @id AND b.revoked_at IS NULL
RETURNING b.remote_session_id, b.remote_session_client_id, b.grant_generation,
  -- The account the connection signed in as, for the detach audit entry.
  COALESCE((
    SELECT COALESCE(s.upstream_email, s.upstream_display_name)
    FROM remote_sessions AS s
    WHERE s.id = b.remote_session_id
  ), '')::text AS upstream_account;

-- name: LockPrincipalRemoteSessionBindings :many
-- Serialize attachment revocation with agent-session admission. The caller
-- keeps these locks through session insertion; token checks stay authoritative.
SELECT id
FROM principal_remote_session_bindings
WHERE project_id = @project_id AND organization_id = @organization_id
  AND principal_id = @principal_id AND user_session_issuer_id = @user_session_issuer_id
  AND revoked_at IS NULL
ORDER BY id
FOR UPDATE;

-- name: EnsureEMABinding :exec
INSERT INTO remote_session_ema_bindings (project_id, organization_id, user_session_issuer_id, remote_session_issuer_id, resource, state, grant_source)
SELECT @project_id, @organization_id, @user_session_issuer_id, @remote_session_issuer_id, @resource, 'configuration_required', 'unknown'
WHERE EXISTS (SELECT 1 FROM projects p WHERE p.id = @project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE FOR SHARE)
AND EXISTS (SELECT 1 FROM user_session_issuers u WHERE u.id = @user_session_issuer_id AND u.deleted IS FALSE AND (u.project_id = @project_id OR (u.project_id IS NULL AND u.organization_id = @organization_id)))
AND EXISTS (SELECT 1 FROM remote_session_issuers i WHERE i.id = @remote_session_issuer_id AND i.deleted IS FALSE AND (i.project_id = @project_id OR (i.project_id IS NULL AND (i.organization_id = @organization_id OR i.organization_id IS NULL))))
ON CONFLICT (project_id, user_session_issuer_id, remote_session_issuer_id, resource) DO NOTHING;

-- name: GetEMABinding :one
SELECT * FROM remote_session_ema_bindings
WHERE project_id = @project_id AND organization_id = @organization_id
AND user_session_issuer_id = @user_session_issuer_id AND remote_session_issuer_id = @remote_session_issuer_id AND resource = @resource;

-- name: LockEMABinding :one
SELECT * FROM remote_session_ema_bindings
WHERE project_id = @project_id AND organization_id = @organization_id
AND user_session_issuer_id = @user_session_issuer_id AND remote_session_issuer_id = @remote_session_issuer_id AND resource = @resource FOR UPDATE;

-- name: SetEMABinding :one
UPDATE remote_session_ema_bindings b SET remote_session_client_id = CASE WHEN @state::text = 'unlinked' THEN NULL ELSE sqlc.narg('remote_session_client_id')::uuid END,
 generation = @generation, state = @state, grant_source = @grant_source, requested_scopes = @requested_scopes,
 claim_id = sqlc.narg('claim_id'), claimed_at = sqlc.narg('claimed_at'), updated_at = clock_timestamp()
WHERE b.id = @id AND b.project_id = @project_id AND b.organization_id = @organization_id AND b.generation = @expected_generation
-- Status updates may retain an incarnation; mechanism/provenance transitions may not.
AND (
 @generation::bigint = b.generation + 1
 OR (@generation::bigint = b.generation
     AND (b.state IS NOT DISTINCT FROM 'unlinked') = (@state::text = 'unlinked')
     AND b.remote_session_client_id IS NOT DISTINCT FROM CASE WHEN @state::text = 'unlinked' THEN NULL ELSE sqlc.narg('remote_session_client_id')::uuid END
     AND b.grant_source IS NOT DISTINCT FROM @grant_source)
)
AND (@state::text = 'unlinked' OR (
 EXISTS (SELECT 1 FROM projects p WHERE p.id = b.project_id AND p.organization_id = b.organization_id AND p.deleted IS FALSE FOR SHARE)
 AND EXISTS (SELECT 1 FROM user_session_issuers u WHERE u.id = b.user_session_issuer_id AND u.deleted IS FALSE AND (u.project_id = b.project_id OR (u.project_id IS NULL AND u.organization_id = b.organization_id)))
 AND EXISTS (SELECT 1 FROM remote_session_issuers i WHERE i.id = b.remote_session_issuer_id AND i.deleted IS FALSE AND (i.project_id = b.project_id OR (i.project_id IS NULL AND (i.organization_id = b.organization_id OR i.organization_id IS NULL))))
 AND (sqlc.narg('remote_session_client_id')::uuid IS NULL OR EXISTS (SELECT 1 FROM remote_session_clients c WHERE c.id = sqlc.narg('remote_session_client_id') AND c.remote_session_issuer_id = b.remote_session_issuer_id AND c.deleted IS FALSE AND (c.project_id = b.project_id OR (c.project_id IS NULL AND (c.organization_id = b.organization_id OR c.organization_id IS NULL)))))
))
RETURNING b.*;

-- Global clients are platform-owned: tenant preparation must not mutate their
-- credentials or grant evidence. Keep this lock scoped like SetEMAClientGrants.
-- name: LockEMAClient :one
SELECT * FROM remote_session_clients WHERE remote_session_clients.id = @id AND remote_session_clients.deleted IS FALSE
AND ((remote_session_clients.project_id = @project_id AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = remote_session_clients.project_id
    AND p.organization_id = sqlc.narg('organization_id') AND p.deleted IS FALSE FOR SHARE
)) OR (remote_session_clients.project_id IS NULL AND remote_session_clients.organization_id = sqlc.narg('organization_id'))) FOR UPDATE;

-- name: LockEMAIssuer :one
SELECT * FROM remote_session_issuers WHERE remote_session_issuers.id = @id AND remote_session_issuers.deleted IS FALSE
AND ((remote_session_issuers.project_id = @project_id AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = remote_session_issuers.project_id
    AND p.organization_id = sqlc.narg('organization_id') AND p.deleted IS FALSE FOR SHARE
)) OR (remote_session_issuers.project_id IS NULL AND (remote_session_issuers.organization_id = sqlc.narg('organization_id') OR remote_session_issuers.organization_id IS NULL))) FOR UPDATE;

-- name: SetEMAClientGrants :one
UPDATE remote_session_clients SET grant_types = sqlc.narg('grant_types')::text[], updated_at = clock_timestamp()
WHERE remote_session_clients.id = @id AND remote_session_clients.deleted IS FALSE
AND ((remote_session_clients.project_id = @project_id AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = remote_session_clients.project_id
    AND p.organization_id = sqlc.narg('organization_id') AND p.deleted IS FALSE FOR SHARE
)) OR (remote_session_clients.project_id IS NULL AND remote_session_clients.organization_id = sqlc.narg('organization_id'))) RETURNING *;

-- name: CountActiveEMABindingsForClient :one
SELECT count(*) FROM remote_session_ema_bindings WHERE remote_session_client_id = @client_id AND state IS DISTINCT FROM 'unlinked'
AND (@organization_id::text = '' OR organization_id = @organization_id) AND (@project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR project_id = @project_id);

-- name: CountActiveEMABindingsForClientUserIssuer :one
SELECT count(*) FROM remote_session_ema_bindings
WHERE remote_session_client_id = @client_id AND user_session_issuer_id = @user_session_issuer_id
AND state IS DISTINCT FROM 'unlinked' AND organization_id = @organization_id
AND (@project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR project_id = @project_id);

-- name: CountActiveEMABindingsForIssuer :one
SELECT count(*) FROM remote_session_ema_bindings WHERE remote_session_issuer_id = @issuer_id AND state IS DISTINCT FROM 'unlinked'
AND (@organization_id::text = '' OR organization_id = @organization_id) AND (@project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR project_id = @project_id);

-- name: CountActiveEMABindingsForUserIssuer :one
SELECT count(*) FROM remote_session_ema_bindings WHERE user_session_issuer_id = @issuer_id AND state IS DISTINCT FROM 'unlinked'
AND (@organization_id::text = '' OR organization_id = @organization_id) AND (@project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR project_id = @project_id);

-- name: LockEMAUserIssuer :one
SELECT user_session_issuers.id FROM user_session_issuers WHERE user_session_issuers.id = @id AND user_session_issuers.deleted IS FALSE
AND ((user_session_issuers.project_id = @project_id AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = user_session_issuers.project_id
    AND p.organization_id = sqlc.narg('organization_id') AND p.deleted IS FALSE FOR SHARE
)) OR (user_session_issuers.project_id IS NULL AND user_session_issuers.organization_id = sqlc.narg('organization_id'))) FOR UPDATE;

-- Lifecycle mutations target an exact ownership tier, not inherited objects.
-- A NULL organization on a legacy project-owned row is resolved via projects.
-- name: LockEMAClientForLifecycle :one
SELECT id FROM remote_session_clients c WHERE c.id = @id AND c.deleted IS FALSE
AND ((c.project_id = @project_id::uuid AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = c.project_id
    AND p.organization_id = @organization_id::text AND p.deleted IS FALSE FOR SHARE
)) OR (@project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid AND c.project_id IS NULL
    AND (c.organization_id = @organization_id::text OR (@organization_id::text = '' AND c.organization_id IS NULL))))
FOR UPDATE;

-- name: LockEMAIssuerForLifecycle :one
SELECT id FROM remote_session_issuers i WHERE i.id = @id AND i.deleted IS FALSE
AND ((i.project_id = @project_id::uuid AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = i.project_id
    AND p.organization_id = @organization_id::text AND p.deleted IS FALSE FOR SHARE
)) OR (@project_id::uuid = '00000000-0000-0000-0000-000000000000'::uuid AND i.project_id IS NULL
    AND (i.organization_id = @organization_id::text OR (@organization_id::text = '' AND i.organization_id IS NULL))))
FOR UPDATE;

-- Internal lifecycle callers may start from a legacy row without organization_id.
-- name: GetEMAProjectOrganization :one
SELECT organization_id FROM projects WHERE id = @project_id AND deleted IS FALSE FOR SHARE;

-- name: LockProjectUserIssuerForDetach :one
SELECT id FROM user_session_issuers u WHERE u.id = @id AND u.deleted IS FALSE
AND (u.project_id = @project_id::uuid OR (u.project_id IS NULL AND u.organization_id = @organization_id::text)) AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = @project_id::uuid
    AND p.organization_id = @organization_id::text AND p.deleted IS FALSE FOR SHARE
) FOR UPDATE;

-- name: LockPreparationSubmission :exec
-- Session-scoped: caller must unlock on the same reserved connection.
SELECT pg_advisory_lock(hashtextextended(@binding_key::text, 0));

-- name: UnlockPreparationSubmission :exec
SELECT pg_advisory_unlock(hashtextextended(@binding_key::text, 0));

-- name: LockOrganizationUserIssuerForDetach :one
SELECT u.id FROM user_session_issuers u WHERE u.id = @id AND u.deleted IS FALSE
AND ((u.project_id IS NULL AND u.organization_id = @organization_id::text) OR EXISTS (
    SELECT 1 FROM projects p WHERE p.id = u.project_id
    AND p.organization_id = @organization_id::text AND p.deleted IS FALSE FOR SHARE
)) FOR UPDATE;

-- name: LockOrganizationMCPServerForDetach :one
SELECT s.id FROM mcp_servers s WHERE s.id = @id AND s.deleted IS FALSE
AND s.project_id = @project_id AND s.user_session_issuer_id = @user_session_issuer_id
AND EXISTS (SELECT 1 FROM projects p WHERE p.id = s.project_id
    AND p.organization_id = @organization_id::text AND p.deleted IS FALSE FOR SHARE)
FOR UPDATE;

-- name: LockEMAProject :one
SELECT id FROM projects WHERE id = @project_id AND organization_id = @organization_id AND deleted IS FALSE FOR SHARE;

-- name: LockRotationIssuerSnapshot :one
-- Lock only the exact pre-HTTP issuer identity and tenant. The client is locked
-- next; publication rechecks both versions while these locks are held.
SELECT id FROM remote_session_issuers
WHERE id = @id AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
AND deleted IS FALSE FOR UPDATE;

-- name: ReadEMAProject :one
SELECT id FROM projects WHERE id = @project_id AND organization_id = @organization_id AND deleted IS FALSE;

-- name: ReadEMAUserIssuer :one
SELECT user_session_issuers.id FROM user_session_issuers WHERE user_session_issuers.id = @id AND user_session_issuers.deleted IS FALSE
AND ((user_session_issuers.project_id = @project_id AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = user_session_issuers.project_id
    AND p.organization_id = sqlc.narg('organization_id') AND p.deleted IS FALSE
)) OR (user_session_issuers.project_id IS NULL AND user_session_issuers.organization_id = sqlc.narg('organization_id')));

-- name: ReadEMAIssuer :one
SELECT * FROM remote_session_issuers WHERE remote_session_issuers.id = @id AND remote_session_issuers.deleted IS FALSE
AND ((remote_session_issuers.project_id = @project_id AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = remote_session_issuers.project_id
    AND p.organization_id = sqlc.narg('organization_id') AND p.deleted IS FALSE
)) OR (remote_session_issuers.project_id IS NULL AND (remote_session_issuers.organization_id = sqlc.narg('organization_id') OR remote_session_issuers.organization_id IS NULL)));

-- name: ReadEMAClient :one
SELECT * FROM remote_session_clients WHERE remote_session_clients.id = @id AND remote_session_clients.deleted IS FALSE
AND ((remote_session_clients.project_id = @project_id AND EXISTS (
    SELECT 1 FROM projects p WHERE p.id = remote_session_clients.project_id
    AND p.organization_id = sqlc.narg('organization_id') AND p.deleted IS FALSE
)) OR (remote_session_clients.project_id IS NULL AND remote_session_clients.organization_id = sqlc.narg('organization_id')));

-- name: ReadEMAJsonWebKeySet :one
SELECT json_web_key_sets.id
FROM json_web_key_sets
WHERE json_web_key_sets.id = @id
  AND json_web_key_sets.organization_id = @organization_id
  AND json_web_key_sets.project_id IS NULL
  AND NOT is_internal_session_issuer_key_set(json_web_key_sets.organization_id, json_web_key_sets.id)
  AND json_web_key_sets.deleted IS FALSE;
-- Trusted delegation credentials are organization-scoped, never project-scoped.
-- name: GetTrustedDelegationCredential :one
SELECT s.* FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.remote_session_client_id = @client_id::uuid
  AND s.subject_urn = @subject_urn::text AND s.project_id IS NULL AND s.deleted IS FALSE
  AND EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = @organization_id::text AND o.disabled_at IS NULL
      AND c.id = @client_id::uuid AND c.remote_session_issuer_id = @issuer_id::uuid
      AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = @subject_urn::text AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  );

-- name: UpsertTrustedDelegationCredential :one
-- Expected generation is zero for absence. Prepare explicit fields, then
-- re-read and prepare again after a CAS miss. It stores no tokens: the caller
-- stores, keeps or erases each value with SetTrustedIssuerSessionTokens in the
-- same transaction.
-- Refresh completion also advances generation, preventing stale preservation.
INSERT INTO trusted_issuer_sessions AS s (
  organization_id, remote_session_client_id, subject_urn,
  identity_assertion_expires_at, refresh_expires_at, credential_config_hash, observation_status, observed_at, credential_obtained_at, last_refresh_succeeded_at, retry_after, offline_access_refused_at, offline_access_request_config_hash
)
SELECT @organization_id::text, @client_id::uuid, @subject_urn::text,
  sqlc.narg(identity_assertion_expires_at), sqlc.narg(refresh_expires_at), sqlc.narg(credential_config_hash), sqlc.narg(observation_status), sqlc.narg(observed_at), sqlc.narg(credential_obtained_at), sqlc.narg(last_refresh_succeeded_at), sqlc.narg(retry_after), sqlc.narg(offline_access_refused_at), sqlc.narg(offline_access_request_config_hash)
WHERE EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = @organization_id::text AND o.disabled_at IS NULL
      AND c.id = @client_id::uuid AND c.remote_session_issuer_id = @issuer_id::uuid
      AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = @subject_urn::text AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  )
  AND (@expected_generation::bigint = 0 OR EXISTS (
    SELECT 1 FROM trusted_issuer_sessions AS current
    WHERE current.organization_id = @organization_id::text
      AND current.remote_session_client_id = @client_id::uuid
      AND current.subject_urn = @subject_urn::text AND current.project_id IS NULL
      AND current.deleted IS FALSE AND COALESCE(current.credential_generation, 1) = @expected_generation::bigint))
ON CONFLICT (remote_session_client_id, subject_urn) WHERE deleted IS FALSE
DO UPDATE SET
  identity_assertion_expires_at = EXCLUDED.identity_assertion_expires_at,
  refresh_expires_at = EXCLUDED.refresh_expires_at,
  credential_config_hash = EXCLUDED.credential_config_hash,
  observation_status = EXCLUDED.observation_status,
  observed_at = EXCLUDED.observed_at,
  credential_obtained_at = EXCLUDED.credential_obtained_at,
  last_refresh_succeeded_at = EXCLUDED.last_refresh_succeeded_at,
  retry_after = EXCLUDED.retry_after,
  offline_access_refused_at = EXCLUDED.offline_access_refused_at,
  offline_access_request_config_hash = EXCLUDED.offline_access_request_config_hash,
  credential_generation = COALESCE(s.credential_generation, 1) + 1,
  refresh_claim_id = NULL, updated_at = clock_timestamp()
WHERE s.organization_id = @organization_id::text AND s.project_id IS NULL
  AND COALESCE(s.credential_generation, 1) = @expected_generation::bigint
RETURNING s.*;

-- name: UpsertTrustedDelegationCredentialFixture :one
-- Test fixture: UpsertTrustedDelegationCredential that also stores platform-key
-- copies, for tests of organizations in platform_key.
-- Expected generation is zero for absence. Prepare explicit fields, including
-- preserved refresh tokens, then re-read and prepare again after a CAS miss.
-- Refresh completion also advances generation, preventing stale preservation.
INSERT INTO trusted_issuer_sessions AS s (
  organization_id, remote_session_client_id, subject_urn,
  identity_assertion_encrypted, identity_assertion_expires_at, refresh_token_encrypted, refresh_expires_at, upstream_subject_encrypted, nonce_encrypted, credential_config_hash, observation_status, observed_at, credential_obtained_at, last_refresh_succeeded_at, retry_after, offline_access_refused_at, offline_access_request_config_hash
)
SELECT @organization_id::text, @client_id::uuid, @subject_urn::text,
  sqlc.narg(identity_assertion_encrypted), sqlc.narg(identity_assertion_expires_at), sqlc.narg(refresh_token_encrypted), sqlc.narg(refresh_expires_at), sqlc.narg(upstream_subject_encrypted), sqlc.narg(nonce_encrypted), sqlc.narg(credential_config_hash), sqlc.narg(observation_status), sqlc.narg(observed_at), sqlc.narg(credential_obtained_at), sqlc.narg(last_refresh_succeeded_at), sqlc.narg(retry_after), sqlc.narg(offline_access_refused_at), sqlc.narg(offline_access_request_config_hash)
WHERE EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = @organization_id::text AND o.disabled_at IS NULL
      AND c.id = @client_id::uuid AND c.remote_session_issuer_id = @issuer_id::uuid
      AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = @subject_urn::text AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  )
  AND (@expected_generation::bigint = 0 OR EXISTS (
    SELECT 1 FROM trusted_issuer_sessions AS current
    WHERE current.organization_id = @organization_id::text
      AND current.remote_session_client_id = @client_id::uuid
      AND current.subject_urn = @subject_urn::text AND current.project_id IS NULL
      AND current.deleted IS FALSE AND COALESCE(current.credential_generation, 1) = @expected_generation::bigint))
ON CONFLICT (remote_session_client_id, subject_urn) WHERE deleted IS FALSE
DO UPDATE SET
  identity_assertion_encrypted = EXCLUDED.identity_assertion_encrypted,
  identity_assertion_expires_at = EXCLUDED.identity_assertion_expires_at,
  refresh_token_encrypted = EXCLUDED.refresh_token_encrypted,
  refresh_expires_at = EXCLUDED.refresh_expires_at,
  upstream_subject_encrypted = EXCLUDED.upstream_subject_encrypted,
  nonce_encrypted = EXCLUDED.nonce_encrypted,
  credential_config_hash = EXCLUDED.credential_config_hash,
  observation_status = EXCLUDED.observation_status,
  observed_at = EXCLUDED.observed_at,
  credential_obtained_at = EXCLUDED.credential_obtained_at,
  last_refresh_succeeded_at = EXCLUDED.last_refresh_succeeded_at,
  retry_after = EXCLUDED.retry_after,
  offline_access_refused_at = EXCLUDED.offline_access_refused_at,
  offline_access_request_config_hash = EXCLUDED.offline_access_request_config_hash,
  credential_generation = COALESCE(s.credential_generation, 1) + 1,
  refresh_claim_id = NULL, updated_at = clock_timestamp()
WHERE s.organization_id = @organization_id::text AND s.project_id IS NULL
  AND COALESCE(s.credential_generation, 1) = @expected_generation::bigint
RETURNING s.*;

-- name: ClaimTrustedDelegationRefresh :one
-- No lease expiry or timeout authorizes another POST for this generation.
UPDATE trusted_issuer_sessions AS s
SET refresh_claim_id = @refresh_claim_id::uuid,
    credential_generation = COALESCE(s.credential_generation, 1) + 1,
    updated_at = clock_timestamp()
WHERE s.organization_id = @organization_id::text
  AND s.remote_session_client_id = @client_id::uuid
  AND s.subject_urn = @subject_urn::text AND s.project_id IS NULL AND s.deleted IS FALSE
  AND COALESCE(s.credential_generation, 1) = @expected_generation::bigint AND s.refresh_claim_id IS NULL
  AND (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
  AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > clock_timestamp())
  AND (s.retry_after IS NULL OR s.retry_after <= clock_timestamp())
  AND EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = @organization_id::text AND o.disabled_at IS NULL
      AND c.id = @client_id::uuid AND c.remote_session_issuer_id = @issuer_id::uuid
      AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = @subject_urn::text AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  )
RETURNING s.*;

-- name: MarkTrustedDelegationRefreshAttempt :execrows
-- Claim ownership is not evidence of an outbound request. Stamp only after
-- credential decryption succeeds, immediately before the provider POST.
UPDATE trusted_issuer_sessions AS s
SET last_refresh_attempt_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE s.organization_id = @organization_id::text
  AND s.remote_session_client_id = @client_id::uuid
  AND s.subject_urn = @subject_urn::text AND s.project_id IS NULL AND s.deleted IS FALSE
  AND COALESCE(s.credential_generation, 1) = @expected_generation::bigint
  AND s.refresh_claim_id = @refresh_claim_id::uuid
  AND EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = @organization_id::text AND o.disabled_at IS NULL
      AND c.id = @client_id::uuid AND c.remote_session_issuer_id = @issuer_id::uuid
      AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = @subject_urn::text AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  );

-- name: ReleaseTrustedDelegationRefresh :execrows
-- No provider request started. Release only this claim, even after trust or
-- membership removal; never restore credentials from a stale snapshot.
UPDATE trusted_issuer_sessions AS s
SET refresh_claim_id = NULL,
    credential_generation = COALESCE(s.credential_generation, 1) + 1,
    updated_at = clock_timestamp()
WHERE s.organization_id = @organization_id::text
  AND s.remote_session_client_id = @client_id::uuid
  AND s.subject_urn = @subject_urn::text AND s.project_id IS NULL
  AND COALESCE(s.credential_generation, 1) = @expected_generation::bigint
  AND s.refresh_claim_id = @refresh_claim_id::uuid
  AND EXISTS (SELECT 1 FROM remote_session_clients AS c
    WHERE c.id = s.remote_session_client_id AND c.organization_id = s.organization_id
      AND c.project_id IS NULL AND c.remote_session_issuer_id = @issuer_id::uuid);

-- name: CompleteTrustedDelegationRefresh :one
-- Retain the claim for ambiguous outcomes; only definitive completion releases
-- it. Explicit fields allow rotation without inventing an assertion. It stores
-- no tokens: the caller stores, keeps or erases each value with
-- SetTrustedIssuerSessionTokens in the same transaction.
UPDATE trusted_issuer_sessions AS s SET
  identity_assertion_expires_at = sqlc.narg(identity_assertion_expires_at),
  refresh_expires_at = sqlc.narg(refresh_expires_at),
  credential_config_hash = sqlc.narg(credential_config_hash),
  observation_status = sqlc.narg(observation_status),
  observed_at = sqlc.narg(observed_at),
  credential_obtained_at = sqlc.narg(credential_obtained_at),
  last_refresh_succeeded_at = sqlc.narg(last_refresh_succeeded_at),
  retry_after = sqlc.narg(retry_after),
  offline_access_refused_at = sqlc.narg(offline_access_refused_at),
  offline_access_request_config_hash = sqlc.narg(offline_access_request_config_hash),
  credential_generation = COALESCE(s.credential_generation, 1) + 1,
  refresh_claim_id = sqlc.narg(next_refresh_claim_id)::uuid, updated_at = clock_timestamp()
WHERE s.organization_id = @organization_id::text
  AND s.remote_session_client_id = @client_id::uuid
  AND s.subject_urn = @subject_urn::text AND s.project_id IS NULL AND s.deleted IS FALSE
  AND COALESCE(s.credential_generation, 1) = @expected_generation::bigint
  AND s.refresh_claim_id = @refresh_claim_id::uuid
  AND EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = @organization_id::text AND o.disabled_at IS NULL
      AND c.id = @client_id::uuid AND c.remote_session_issuer_id = @issuer_id::uuid
      AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = @subject_urn::text AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  )
RETURNING s.*;

-- name: ClearExpiredTrustedDelegationAssertion :execrows
UPDATE trusted_issuer_sessions AS s
SET identity_assertion_encrypted = NULL, identity_assertion_org_encrypted = NULL, identity_assertion_expires_at = NULL,
    updated_at = clock_timestamp()
WHERE s.organization_id = @organization_id::text
  AND s.remote_session_client_id = @client_id::uuid
  AND s.subject_urn = @subject_urn::text AND s.project_id IS NULL AND s.deleted IS FALSE
  AND EXISTS (SELECT 1 FROM remote_session_clients AS c
    WHERE c.id = s.remote_session_client_id AND c.organization_id = s.organization_id
      AND c.project_id IS NULL AND c.remote_session_issuer_id = @issuer_id::uuid)
  AND (s.identity_assertion_encrypted IS NOT NULL OR s.identity_assertion_org_encrypted IS NOT NULL)
  AND (s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= clock_timestamp());

-- name: RevokeTrustedDelegationCredential :execrows
-- Works after trust removal; revocation never reads secrets.
UPDATE trusted_issuer_sessions AS s SET
  identity_assertion_encrypted = NULL,
  identity_assertion_org_encrypted = NULL,
  identity_assertion_expires_at = NULL,
  refresh_token_encrypted = NULL,
  refresh_token_org_encrypted = NULL,
  refresh_expires_at = NULL,
  upstream_subject_encrypted = NULL,
  upstream_subject_org_encrypted = NULL,
  nonce_encrypted = NULL,
  nonce_org_encrypted = NULL,
  credential_config_hash = NULL,
  credential_obtained_at = NULL,
  last_refresh_succeeded_at = NULL,
  retry_after = NULL,
  offline_access_refused_at = NULL,
  offline_access_request_config_hash = NULL,
  observation_status = 'reauthentication_required', observed_at = clock_timestamp(),
  credential_generation = COALESCE(s.credential_generation, 1) + 1,
  refresh_claim_id = NULL, updated_at = clock_timestamp()
WHERE s.organization_id = @organization_id::text
  AND s.remote_session_client_id = @client_id::uuid
  AND s.subject_urn = @subject_urn::text AND s.project_id IS NULL AND s.deleted IS FALSE
  AND EXISTS (SELECT 1 FROM remote_session_clients AS c
    WHERE c.id = s.remote_session_client_id AND c.organization_id = s.organization_id
      AND c.project_id IS NULL AND c.remote_session_issuer_id = @issuer_id::uuid);

-- name: CleanupTrustedDelegationCredentialsBatch :one
-- Tenant-scoped erasure, including a NULL tenant for detached orphan rows.
-- Include inactive rows and use bounded
-- row locking. Orphans are deleted even without ciphertext: subject_urn is personal
-- data. Live expired credentials are erased without releasing refresh claims.
-- Every expiry comparison uses statement_timestamp(), so the rows picked and
-- every column erased agree on one cutoff and both copies of a value go together.
WITH cleanup_budget AS (
  SELECT @batch_size::int AS batch_size
), expired_ids AS MATERIALIZED (
  -- Bound each indexed scan before combining it with lifecycle cleanup.
  (SELECT s.id FROM trusted_issuer_sessions AS s
   WHERE s.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::text
     AND (s.identity_assertion_encrypted IS NOT NULL OR s.identity_assertion_org_encrypted IS NOT NULL)
     AND (s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= statement_timestamp())
   ORDER BY s.identity_assertion_expires_at NULLS FIRST, s.id LIMIT (SELECT batch_size FROM cleanup_budget))
  UNION
  (SELECT s.id FROM trusted_issuer_sessions AS s
   WHERE s.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::text
     AND (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) AND s.refresh_expires_at <= statement_timestamp()
   ORDER BY s.refresh_expires_at, s.id LIMIT (SELECT batch_size FROM cleanup_budget))
  UNION
  (SELECT s.id FROM trusted_issuer_sessions AS s
   WHERE s.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::text
     AND (s.identity_assertion_encrypted IS NULL AND s.identity_assertion_org_encrypted IS NULL) AND (s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL)
     AND ((s.upstream_subject_encrypted IS NOT NULL OR s.upstream_subject_org_encrypted IS NOT NULL) OR (s.nonce_encrypted IS NOT NULL OR s.nonce_org_encrypted IS NOT NULL))
   ORDER BY s.id LIMIT (SELECT batch_size FROM cleanup_budget))
), expired_candidates AS MATERIALIZED (
  SELECT s.id, (s.project_id IS NOT NULL OR s.deleted OR NOT EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = s.organization_id AND o.disabled_at IS NULL
      AND c.id = s.remote_session_client_id AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = s.subject_urn AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  )) AS orphaned
  FROM trusted_issuer_sessions AS s
  JOIN expired_ids AS e ON e.id = s.id
  ORDER BY s.id LIMIT (SELECT batch_size FROM cleanup_budget)
  FOR UPDATE OF s SKIP LOCKED
), remaining_budget AS (
  SELECT ((SELECT batch_size FROM cleanup_budget) - count(*))::bigint AS remaining FROM expired_candidates
), lifecycle_candidates AS MATERIALIZED (
  -- Do not rescan active lifecycles while a full expiration batch is available.
  SELECT s.id, true AS orphaned
  FROM trusted_issuer_sessions AS s
  WHERE s.organization_id IS NOT DISTINCT FROM sqlc.narg(organization_id)::text
    AND (s.project_id IS NOT NULL OR s.deleted OR NOT EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = s.organization_id AND o.disabled_at IS NULL
      AND c.id = s.remote_session_client_id AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = s.subject_urn AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  ))
    AND NOT EXISTS (SELECT 1 FROM expired_candidates AS e WHERE e.id = s.id)
  ORDER BY s.id
  LIMIT (SELECT remaining FROM remaining_budget)
  FOR UPDATE OF s SKIP LOCKED
), candidates AS (
  SELECT id, orphaned FROM expired_candidates
  UNION ALL
  SELECT id, orphaned FROM lifecycle_candidates
), erased AS (
  DELETE FROM trusted_issuer_sessions AS s USING candidates AS c
  WHERE s.id = c.id AND c.orphaned
  RETURNING s.id
), expired AS (
UPDATE trusted_issuer_sessions AS s SET
  identity_assertion_encrypted = CASE WHEN c.orphaned OR s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= statement_timestamp() THEN NULL ELSE s.identity_assertion_encrypted END,
  identity_assertion_org_encrypted = CASE WHEN c.orphaned OR s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= statement_timestamp() THEN NULL ELSE s.identity_assertion_org_encrypted END,
  identity_assertion_expires_at = CASE WHEN c.orphaned OR s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= statement_timestamp() THEN NULL ELSE s.identity_assertion_expires_at END,
  refresh_token_encrypted = CASE WHEN c.orphaned OR s.refresh_expires_at <= statement_timestamp() THEN NULL ELSE s.refresh_token_encrypted END,
  refresh_token_org_encrypted = CASE WHEN c.orphaned OR s.refresh_expires_at <= statement_timestamp() THEN NULL ELSE s.refresh_token_org_encrypted END,
  refresh_expires_at = CASE WHEN c.orphaned OR s.refresh_expires_at <= statement_timestamp() THEN NULL ELSE s.refresh_expires_at END,
  upstream_subject_encrypted = CASE WHEN c.orphaned OR (((s.identity_assertion_encrypted IS NULL AND s.identity_assertion_org_encrypted IS NULL) OR s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= statement_timestamp()) AND ((s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL) OR s.refresh_expires_at <= statement_timestamp())) THEN NULL ELSE s.upstream_subject_encrypted END,
  upstream_subject_org_encrypted = CASE WHEN c.orphaned OR (((s.identity_assertion_encrypted IS NULL AND s.identity_assertion_org_encrypted IS NULL) OR s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= statement_timestamp()) AND ((s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL) OR s.refresh_expires_at <= statement_timestamp())) THEN NULL ELSE s.upstream_subject_org_encrypted END,
  nonce_encrypted = CASE WHEN c.orphaned OR (((s.identity_assertion_encrypted IS NULL AND s.identity_assertion_org_encrypted IS NULL) OR s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= statement_timestamp()) AND ((s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL) OR s.refresh_expires_at <= statement_timestamp())) THEN NULL ELSE s.nonce_encrypted END,
  nonce_org_encrypted = CASE WHEN c.orphaned OR (((s.identity_assertion_encrypted IS NULL AND s.identity_assertion_org_encrypted IS NULL) OR s.identity_assertion_expires_at IS NULL OR s.identity_assertion_expires_at <= statement_timestamp()) AND ((s.refresh_token_encrypted IS NULL AND s.refresh_token_org_encrypted IS NULL) OR s.refresh_expires_at <= statement_timestamp())) THEN NULL ELSE s.nonce_org_encrypted END,
  refresh_claim_id = CASE WHEN c.orphaned THEN NULL ELSE s.refresh_claim_id END,
  credential_generation = CASE WHEN c.orphaned OR s.refresh_expires_at <= statement_timestamp() THEN COALESCE(s.credential_generation, 1) + 1 ELSE s.credential_generation END,
  updated_at = clock_timestamp()
FROM candidates AS c WHERE s.id = c.id AND NOT c.orphaned
RETURNING s.id
)
SELECT ((SELECT count(*) FROM erased) + (SELECT count(*) FROM expired))::bigint AS affected_rows;

-- name: CountTrustedDelegationObservations :many
-- Status reads never exercise or disclose credentials. Ignore prior configs.
SELECT CASE
    WHEN s.observation_status IN ('durable_credential_present', 'assertion_only') THEN
      CASE WHEN (s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
          AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > clock_timestamp())
        THEN 'durable_credential_present'
        WHEN (s.identity_assertion_encrypted IS NOT NULL OR s.identity_assertion_org_encrypted IS NOT NULL) AND s.identity_assertion_expires_at > clock_timestamp()
        THEN 'assertion_only'
        ELSE 'reauthentication_required' END
    ELSE coalesce(s.observation_status, 'unknown')
  END::text AS observation_status, count(*)::bigint AS observation_count,
  max(s.observed_at)::timestamptz AS last_observed_at,
  max(s.credential_obtained_at)::timestamptz AS last_credential_obtained_at,
  max(s.last_refresh_succeeded_at)::timestamptz AS last_refresh_succeeded_at
FROM trusted_issuer_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.remote_session_client_id = @client_id::uuid AND s.project_id IS NULL
  AND s.deleted IS FALSE AND s.credential_config_hash = @config_hash::text
  AND s.observed_at >= @observed_since::timestamptz
  AND EXISTS (
    SELECT 1 FROM organization_metadata AS o
    JOIN remote_session_clients AS c ON c.organization_id = o.id
    JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
    WHERE o.id = s.organization_id AND o.disabled_at IS NULL
      AND c.id = s.remote_session_client_id AND c.project_id IS NULL AND c.deleted IS FALSE
      AND i.project_id IS NULL AND (i.organization_id = o.id OR i.organization_id IS NULL)
      AND i.deleted IS FALSE
      AND EXISTS (SELECT 1 FROM user_session_issuers AS usi
        WHERE usi.organization_id = o.id AND usi.project_id IS NULL AND usi.deleted IS FALSE
          AND usi.trusted_remote_session_client_id = c.id
          AND usi.trusted_remote_session_issuer_id = i.id)
      AND EXISTS (SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = s.subject_urn AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE)
  )
GROUP BY 1;


-- name: SetRemoteSessionIssuerOrganizationFixture :execrows
-- Test-only fixture for a platform issuer subsequently owned by a tenant.
UPDATE remote_session_issuers SET organization_id = @organization_id
WHERE id = @id AND project_id IS NULL
  AND (organization_id IS NULL OR organization_id = @organization_id);

-- name: InsertTrustedDelegationObservationFixture :exec
-- Test-only observation with deliberately invalid ciphertext: status must never decrypt it.
INSERT INTO trusted_issuer_sessions (
    organization_id, remote_session_client_id, subject_urn, credential_config_hash,
    observation_status, observed_at, credential_obtained_at, last_refresh_succeeded_at,
    refresh_token_encrypted
) VALUES (
    @organization_id, @client_id, @subject_urn, @config_hash,
    'durable_credential_present', @observed_at, @obtained_at, @refreshed_at,
    'must-not-decrypt'
);

-- name: SetTrustedDelegationStateFixture :execrows
-- Test-only fixture for delegation states that take real time to reach.
UPDATE trusted_issuer_sessions SET
  observation_status = COALESCE(sqlc.narg(observation_status), observation_status),
  refresh_claim_id = COALESCE(sqlc.narg(refresh_claim_id)::uuid, refresh_claim_id),
  retry_after = COALESCE(sqlc.narg(retry_after)::timestamptz, retry_after),
  observed_at = COALESCE(sqlc.narg(observed_at)::timestamptz, observed_at),
  updated_at = COALESCE(sqlc.narg(updated_at)::timestamptz, updated_at)
WHERE organization_id = @organization_id::text
  AND remote_session_client_id = @client_id::uuid
  AND deleted IS FALSE;

-- name: ListTrustedDelegationCleanupOrganizations :many
-- Read-only enumeration for the privileged maintenance activity.
SELECT DISTINCT organization_id FROM trusted_issuer_sessions
ORDER BY organization_id NULLS FIRST;

-- A failed completion must not leave a submitted registration retryable. This
-- status-only CAS neither attaches credentials nor revives a replaced binding.
-- name: MarkEMAClaimIndeterminate :execrows
UPDATE remote_session_ema_bindings
SET state = 'indeterminate', updated_at = clock_timestamp()
WHERE id = @id AND project_id = @project_id AND organization_id = @organization_id
  AND generation = @generation AND claim_id = sqlc.narg('claim_id')
  AND state = 'in_progress';

-- name: ListEMAChainingBindings :many
-- Ready bindings whose exact resource names the resolved authorization resource.
-- RFC 8707 resource identity preserves trailing slashes; callers must not trim.
-- Unlinked tombstones and unfinished preparations never select or conflict.
-- A tunneled upstream passes its own derived issuer: its resource identifier is
-- operator supplied, so only a binding for that issuer may serve it. A caller
-- that chose a client passes it, so only that client's bindings select or
-- conflict. Two rows are enough to prove the selection ambiguous.
SELECT * FROM remote_session_ema_bindings
WHERE project_id = @project_id AND organization_id = @organization_id
  AND user_session_issuer_id = @user_session_issuer_id
  AND resource = @upstream_resource::text
  AND (sqlc.narg('remote_session_issuer_id')::uuid IS NULL OR remote_session_issuer_id = sqlc.narg('remote_session_issuer_id')::uuid)
  AND (sqlc.narg('remote_session_client_id')::uuid IS NULL OR remote_session_client_id = sqlc.narg('remote_session_client_id')::uuid)
  AND state = 'ready' AND remote_session_client_id IS NOT NULL
ORDER BY id
LIMIT 2;

-- name: ListEMABindingsForUpstream :many
-- Live bindings, in any state, naming one upstream under the same issuer
-- selection as ListEMAChainingBindings: a direct upstream passes no issuer and
-- reads every issuer's bindings, a tunneled upstream passes its own.
SELECT * FROM remote_session_ema_bindings
WHERE project_id = @project_id AND organization_id = @organization_id
  AND user_session_issuer_id = @user_session_issuer_id
  AND (sqlc.narg('remote_session_issuer_id')::uuid IS NULL OR remote_session_issuer_id = sqlc.narg('remote_session_issuer_id')::uuid)
  AND resource = @upstream_resource::text
  AND state IS DISTINCT FROM 'unlinked'
ORDER BY id;

-- name: GetEMAChainingUserIssuer :one
-- Identity chaining requires an organization-level user session issuer with a
-- trusted upstream registration; project-level issuers cannot hold one.
SELECT trusted_remote_session_issuer_id, trusted_remote_session_client_id
FROM user_session_issuers
WHERE id = @id AND organization_id = @organization_id AND project_id IS NULL
  AND deleted IS FALSE
  AND trusted_remote_session_issuer_id IS NOT NULL
  AND trusted_remote_session_client_id IS NOT NULL;

-- name: AuthorizeEMADelegation :one
-- Current authority to use a human's retained delegation for one endpoint:
-- its organization-level user session issuer still trusts exactly this
-- registration, the project is live in the enabled organization, and the
-- human is a live member of it.
SELECT EXISTS (
  SELECT 1 FROM user_session_issuers AS usi
  JOIN organization_metadata AS o ON o.id = usi.organization_id
  JOIN projects AS p ON p.organization_id = o.id
  WHERE usi.id = @user_session_issuer_id AND usi.organization_id = @organization_id
    AND usi.project_id IS NULL AND usi.deleted IS FALSE
    AND usi.trusted_remote_session_issuer_id = @trusted_issuer_id
    AND usi.trusted_remote_session_client_id = @trusted_client_id
    AND o.disabled_at IS NULL
    AND p.id = @project_id AND p.deleted IS FALSE
    AND EXISTS (
      SELECT 1 FROM users AS u
      JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
      WHERE u.id = @user_id AND u.deleted_at IS NULL AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE
    )
) AS authorized;

-- name: GetEMACredentialForUse :one
-- Reads the live slot for one chained identity and whether its provenance
-- still matches the request's current binding and delegation. Callers open
-- the access token only when usable is true, and retire the slot when
-- it is false. A credential published before the human's latest sign-in is
-- unusable, so signing in again replaces a token the upstream revoked.
-- NULL provenance left by a parent delete reads as unusable, never as NULL.
SELECT c.id, c.updated_at, c.organization_id, c.access_token_encrypted, c.access_token_org_encrypted, c.access_expires_at, c.granted_scopes,
  COALESCE(
    c.ema_provider = 'external'
    AND c.remote_session_issuer_id = @remote_session_issuer_id::uuid
    AND c.client_selection = 'binding'
    AND c.remote_session_ema_binding_id = @binding_id::uuid
    AND c.ema_binding_generation = @binding_generation::bigint
    AND c.requested_scopes = @requested_scopes::text[]
    AND (c.access_token_encrypted IS NOT NULL OR c.access_token_org_encrypted IS NOT NULL)
    AND c.access_expires_at > @usable_after::timestamptz
    AND EXISTS (
      SELECT 1 FROM remote_session_ema_bindings AS b
      WHERE b.id = c.remote_session_ema_binding_id AND b.generation = c.ema_binding_generation
        AND b.project_id = c.project_id AND b.organization_id = c.organization_id
        AND b.user_session_issuer_id = c.user_session_issuer_id
        AND b.remote_session_issuer_id = c.remote_session_issuer_id
        AND b.remote_session_client_id = c.remote_session_client_id
        AND b.resource = c.resource AND b.state = 'ready'
    )
    AND EXISTS (
      SELECT 1 FROM trusted_issuer_sessions AS s
      WHERE s.id = c.trusted_issuer_session_id AND s.deleted IS FALSE
        AND s.organization_id = c.organization_id AND s.project_id IS NULL
        AND s.subject_urn = c.subject_urn
        AND s.observation_status IS DISTINCT FROM 'reauthentication_required'
        AND s.observation_status IS DISTINCT FROM 'configuration_failure'
        AND s.remote_session_client_id = @trusted_client_id::uuid
        AND c.updated_at >= COALESCE(s.credential_obtained_at, '-infinity'::timestamptz)
    ),
    FALSE
  )::boolean AS usable
FROM remote_session_ema_credentials AS c
WHERE c.organization_id = @organization_id::text AND c.project_id = @project_id
  AND c.user_session_issuer_id = @user_session_issuer_id
  AND c.remote_session_client_id = @remote_session_client_id AND c.resource = @resource
  AND c.subject_urn = @subject_urn AND c.deleted IS FALSE
  AND c.ema_provider = 'external';

-- name: UpsertEMACredential :one
-- Stores no token: the caller stores it with SetEMACredentialAccessToken in the
-- same transaction, which also replaces the token of a slot this updates.
-- Publishes a chained credential only while the binding generation, the
-- human's latest sign-in, and the delegation and endpoint authority it was
-- acquired under still hold, so a sign-in, revocation, unlink, rebind or
-- deletion during the exchange cannot install a usable stale credential. A
-- routine refresh of the delegation does not invalidate the result. No row
-- means the result must be discarded.
INSERT INTO remote_session_ema_credentials AS c (
  organization_id, project_id, user_session_issuer_id, remote_session_issuer_id, remote_session_client_id,
  resource, subject_urn, client_selection, remote_session_ema_binding_id, ema_binding_generation,
  trusted_issuer_session_id, ema_provider, requested_scopes, granted_scopes, access_expires_at,
  downstream_refresh_token_observed, last_used_at
)
SELECT @organization_id::text, @project_id::uuid, @user_session_issuer_id::uuid, @remote_session_issuer_id::uuid, @remote_session_client_id::uuid,
  @resource::text, @subject_urn::text, 'binding', @binding_id::uuid, @binding_generation::bigint,
  @trusted_issuer_session_id::uuid, 'external', @requested_scopes::text[], @granted_scopes::text[], @access_expires_at::timestamptz,
  @downstream_refresh_token_observed::boolean, clock_timestamp()
WHERE EXISTS (
    SELECT 1 FROM remote_session_ema_bindings AS b
    WHERE b.id = @binding_id::uuid AND b.generation = @binding_generation::bigint
      AND b.project_id = @project_id::uuid AND b.organization_id = @organization_id::text
      AND b.user_session_issuer_id = @user_session_issuer_id::uuid
      AND b.remote_session_issuer_id = @remote_session_issuer_id::uuid
      AND b.remote_session_client_id = @remote_session_client_id::uuid
      AND b.resource = @resource::text AND b.state = 'ready'
  )
  -- The resource client and its issuer must still be live and reachable from
  -- the project.
  AND EXISTS (
    SELECT 1 FROM remote_session_clients AS rc
    JOIN remote_session_issuers AS ri ON ri.id = rc.remote_session_issuer_id AND ri.deleted IS FALSE
      AND (ri.project_id = @project_id::uuid OR (ri.project_id IS NULL AND (ri.organization_id = @organization_id::text OR ri.organization_id IS NULL)))
    WHERE rc.id = @remote_session_client_id::uuid AND rc.remote_session_issuer_id = @remote_session_issuer_id::uuid AND rc.deleted IS FALSE
      AND (rc.project_id = @project_id::uuid OR (rc.project_id IS NULL AND rc.organization_id = @organization_id::text))
  )
  AND EXISTS (
    SELECT 1 FROM trusted_issuer_sessions AS s
    JOIN user_session_issuers AS usi ON usi.trusted_remote_session_client_id = s.remote_session_client_id
    -- The trusted registration must still be a live, organization-owned client
    -- of the live issuer the user session issuer trusts.
    JOIN remote_session_clients AS tc ON tc.id = usi.trusted_remote_session_client_id
      AND tc.remote_session_issuer_id = usi.trusted_remote_session_issuer_id
      AND tc.project_id IS NULL AND tc.organization_id = @organization_id::text AND tc.deleted IS FALSE
    JOIN remote_session_issuers AS ti ON ti.id = tc.remote_session_issuer_id
      AND ti.project_id IS NULL AND (ti.organization_id = @organization_id::text OR ti.organization_id IS NULL) AND ti.deleted IS FALSE
    WHERE s.id = @trusted_issuer_session_id::uuid AND s.deleted IS FALSE
      AND s.credential_obtained_at IS NOT DISTINCT FROM sqlc.narg('trusted_credential_obtained_at')::timestamptz
      AND s.observation_status IS DISTINCT FROM 'reauthentication_required'
      AND s.observation_status IS DISTINCT FROM 'configuration_failure'
      AND s.organization_id = @organization_id::text AND s.project_id IS NULL
      AND s.subject_urn = @subject_urn::text
      AND usi.id = @user_session_issuer_id::uuid AND usi.organization_id = @organization_id::text
      AND usi.project_id IS NULL AND usi.deleted IS FALSE
  )
  AND EXISTS (
    SELECT 1 FROM projects AS p
    JOIN organization_metadata AS o ON o.id = p.organization_id
    WHERE p.id = @project_id::uuid AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
      AND o.disabled_at IS NULL
      AND EXISTS (
        SELECT 1 FROM users AS u
        JOIN organization_user_relationships AS m ON m.user_id = u.id AND m.organization_id = o.id
        WHERE 'user:' || u.id = @subject_urn::text AND u.deleted_at IS NULL
          AND u.workos_deleted_at IS NULL AND m.deleted IS FALSE
      )
  )
ON CONFLICT (project_id, user_session_issuer_id, remote_session_client_id, resource, subject_urn)
  WHERE deleted IS FALSE AND ema_provider = 'external'
DO UPDATE SET
  ema_provider = 'external',
  internal_session_issuer_id = NULL,
  internal_session_issuer_updated_at = NULL,
  internal_session_issuer_key_id = NULL,
  sign_in_id = NULL,
  user_session_id = NULL,
  organization_id = EXCLUDED.organization_id,
  remote_session_issuer_id = EXCLUDED.remote_session_issuer_id,
  client_selection = EXCLUDED.client_selection,
  remote_session_ema_binding_id = EXCLUDED.remote_session_ema_binding_id,
  ema_binding_generation = EXCLUDED.ema_binding_generation,
  trusted_issuer_session_id = EXCLUDED.trusted_issuer_session_id,
  requested_scopes = EXCLUDED.requested_scopes,
  granted_scopes = EXCLUDED.granted_scopes,
  access_expires_at = EXCLUDED.access_expires_at,
  downstream_refresh_token_observed = EXCLUDED.downstream_refresh_token_observed,
  last_used_at = EXCLUDED.last_used_at,
  updated_at = clock_timestamp()
RETURNING id, updated_at;

-- name: RetireEMACredential :execrows
-- Soft deletes one credential slot and erases its ciphertext in the same write.
-- expected_updated_at is the version the caller judged unusable, so a
-- concurrent publish into the same slot is never erased; it then retires
-- nothing and reports zero rows.
UPDATE remote_session_ema_credentials
SET access_token_encrypted = NULL, access_token_org_encrypted = NULL, deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE id = @id AND organization_id = @organization_id AND project_id = @project_id AND deleted IS FALSE
  AND updated_at = @expected_updated_at;

-- name: TouchEMACredentialLastUsed :exec
-- Best-effort use stamp, throttled like remote sessions so a hot credential
-- does not write on every proxied call.
UPDATE remote_session_ema_credentials
SET last_used_at = @now_ts
WHERE id = @id AND project_id = @project_id AND deleted IS FALSE
  AND (last_used_at IS NULL OR last_used_at < @used_cutoff);

-- name: PurgeSpeakeasyEMACredentials :exec
-- Issuer containment is organization-scoped and covers every project. The
-- provider discriminator excludes external-provider credentials. Retired
-- rows may still contain ciphertext and must be erased as well.
UPDATE remote_session_ema_credentials
SET access_token_encrypted = NULL, access_token_org_encrypted = NULL,
    deleted_at = COALESCE(deleted_at, clock_timestamp()),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id::text
  AND ema_provider = 'speakeasy'
  AND (deleted IS FALSE OR (access_token_encrypted IS NOT NULL OR access_token_org_encrypted IS NOT NULL));

-- name: CreateEMAIssuerPurgeCredentialFixture :one
-- TEST FIXTURE ONLY. Retained credentials with independent provider and
-- retirement states exercise containment without unrelated OAuth setup.
INSERT INTO remote_session_ema_credentials (
  organization_id, project_id, resource, subject_urn, client_selection,
  ema_provider, access_token_encrypted, access_expires_at, deleted_at
)
VALUES (
  @organization_id, @project_id, 'https://resource.example.test', @subject_urn,
  'implicit', @ema_provider::text, 'encrypted-fixture', clock_timestamp() + interval '1 hour',
  CASE WHEN @retired::boolean THEN clock_timestamp() ELSE NULL END
)
RETURNING id;

-- name: ListEMAIssuerPurgeCredentialsFixture :many
-- TEST FIXTURE ONLY. Read provider and erased payloads after containment.
SELECT ema_provider, deleted, access_token_encrypted
FROM remote_session_ema_credentials
WHERE project_id = @project_id
ORDER BY id;

-- name: SoftDeleteTrustedIssuerSessionFixture :execrows
-- TEST FIXTURE ONLY. Soft deletes a retained delegation without erasing its
-- secrets, the parent state a chained credential must treat as unusable.
UPDATE trusted_issuer_sessions SET deleted_at = clock_timestamp()
WHERE id = @id AND organization_id = @organization_id::text AND deleted IS FALSE;

-- name: PlantTrustedIssuerSessionFixture :one
-- TEST FIXTURE ONLY. A live delegation through one client, without the
-- credentials a real sign-in stores.
INSERT INTO trusted_issuer_sessions (organization_id, remote_session_client_id, subject_urn)
VALUES (@organization_id::text, @remote_session_client_id::uuid, @subject_urn::text)
RETURNING id;

-- name: PlantSpeakeasyEMACredentialFixture :one
-- TEST FIXTURE ONLY. A live Speakeasy slot for a provider switch, without the
-- issuer, sign-in and grant rows a real Speakeasy publish references.
INSERT INTO remote_session_ema_credentials (
  organization_id, project_id, user_session_issuer_id, remote_session_issuer_id, remote_session_client_id,
  resource, subject_urn, client_selection, remote_session_ema_binding_id, ema_binding_generation,
  ema_provider, access_token_encrypted, access_expires_at
)
VALUES (
  @organization_id, @project_id, @user_session_issuer_id, @remote_session_issuer_id, @remote_session_client_id,
  @resource, @subject_urn, 'binding', @binding_id, @binding_generation,
  'speakeasy', 'encrypted-fixture', clock_timestamp() + interval '1 hour'
)
RETURNING id;

-- name: PlantEMACredentialFixture :one
-- TEST FIXTURE ONLY. A cached credential slot for either provider, live or
-- retired, without the rows a real publish references. It names the target's
-- binding at its current generation unless binding_generation overrides it.
INSERT INTO remote_session_ema_credentials (
  organization_id, project_id, user_session_issuer_id, remote_session_issuer_id, remote_session_client_id,
  resource, subject_urn, client_selection, remote_session_ema_binding_id, ema_binding_generation,
  ema_provider, internal_session_issuer_id, trusted_issuer_session_id,
  access_token_encrypted, access_expires_at, updated_at, deleted_at
)
VALUES (
  @organization_id, @project_id, @user_session_issuer_id, @remote_session_issuer_id, @remote_session_client_id,
  @resource, @subject_urn, 'binding',
  (SELECT b.id FROM remote_session_ema_bindings b
   WHERE b.organization_id = @organization_id AND b.project_id = @project_id
     AND b.user_session_issuer_id = @user_session_issuer_id AND b.remote_session_issuer_id = @remote_session_issuer_id
     AND b.resource = @resource),
  COALESCE(sqlc.narg('binding_generation')::bigint, (SELECT b.generation FROM remote_session_ema_bindings b
   WHERE b.organization_id = @organization_id AND b.project_id = @project_id
     AND b.user_session_issuer_id = @user_session_issuer_id AND b.remote_session_issuer_id = @remote_session_issuer_id
     AND b.resource = @resource)),
  @ema_provider::text, sqlc.narg('internal_session_issuer_id')::uuid,
  sqlc.narg('trusted_issuer_session_id')::uuid,
  CASE WHEN @retired::boolean THEN NULL ELSE 'encrypted-fixture' END,
  clock_timestamp() + interval '1 hour', @updated_at::timestamptz,
  CASE WHEN @retired::boolean THEN clock_timestamp() ELSE NULL END
)
RETURNING id;

-- name: SetRemoteSessionIssuerURLFixture :execrows
-- TEST FIXTURE ONLY. Respells a project issuer's stored URL.
UPDATE remote_session_issuers SET issuer = @issuer
WHERE id = @id AND project_id = @project_id::uuid;

-- name: ListEMACredentialsFixture :many
-- TEST FIXTURE ONLY. Every credential slot in a project, live and retired.
SELECT id, deleted, access_token_encrypted, access_token_org_encrypted, ema_binding_generation, subject_urn, updated_at
FROM remote_session_ema_credentials
WHERE project_id = @project_id
ORDER BY created_at, id;

-- name: GetEMAChainingConfirmedAudience :one
-- The ID-JAG audience an administrator confirmed for one upstream on the
-- organization's live Okta connection to the trusted identity provider. Okta
-- mints only for the resource app's Issuer URL, which can differ from the
-- downstream authorization server's issuer. Confirmed resources are stored
-- without a trailing slash.
SELECT r.audience
FROM okta_resource_connections AS r
JOIN identity_provider_connections AS c
  ON c.id = r.identity_provider_connection_id AND c.organization_id = r.organization_id
 AND c.provider = 'okta' AND c.deleted IS FALSE
JOIN okta_identity_provider_connections AS o
  ON o.identity_provider_connection_id = c.id AND o.organization_id = c.organization_id
 AND o.deleted IS FALSE
WHERE r.organization_id = @organization_id
  AND o.remote_session_issuer_id = @trusted_issuer_id
  AND r.remote_session_issuer_id = @remote_session_issuer_id
  AND r.resource = rtrim(@resource::text, '/');

-- name: GetReachableRemoteSessionClient :one
-- One live client and its live issuer, when both are within the project's or
-- its organization's reach, with the columns of
-- ListRemoteSessionClientsForUserSessionIssuer. Unlike that query it requires
-- no link to a user session issuer: the auth client resolver has already
-- checked the client against the server, which authorizes it instead.
SELECT
    c.id                                   AS client_id,
    c.project_id                           AS client_project_id,
    c.client_id                            AS external_client_id,
    c.token_endpoint_auth_method           AS token_endpoint_auth_method,
    c.scope                                AS client_scope,
    c.audience                             AS client_audience,
    c.legacy_callback_url                  AS legacy_callback_url,
    c.forward_client_name                  AS forward_client_name,
    c.callback_base_url                    AS callback_base_url,
    c.resource_identifier                  AS resource_identifier,
    c.resource_name                        AS resource_name,
    c.resource_documentation               AS resource_documentation,
    c.resource_policy_uri                  AS resource_policy_uri,
    c.resource_tos_uri                     AS resource_tos_uri,
    c.client_secret_expires_at             AS client_secret_expires_at,
    c.upstream_rejected_at                 AS upstream_rejected_at,
    c.credential_owner                     AS credential_owner,
    c.remote_session_issuer_id             AS remote_session_issuer_id,
    i.tunneled_mcp_server_id               AS tunneled_mcp_server_id,
    i.slug                                 AS issuer_slug,
    i.name                                 AS issuer_name,
    i.registration_endpoint                AS issuer_registration_endpoint,
    i.logo_asset_id                        AS issuer_logo_asset_id,
    i.service_documentation                AS issuer_service_documentation,
    i.op_policy_uri                        AS issuer_op_policy_uri,
    i.op_tos_uri                           AS issuer_op_tos_uri,
    i.issuer                               AS issuer_url,
    i.authorization_endpoint               AS authorization_endpoint,
    i.token_endpoint                       AS token_endpoint,
    i.scopes_supported                     AS scopes_supported,
    i.scope_override                       AS scope_override,
    i.omit_scope_fallback                  AS omit_scope_fallback,
    i.code_challenge_methods_supported     AS code_challenge_methods_supported,
    i.resource_indicator_supported         AS resource_indicator_supported,
    i.authorization_response_iss_parameter_supported AS authorization_response_iss_parameter_supported,
    i.metadata                             AS issuer_metadata,
    i.passthrough                          AS passthrough,
    i.oidc                                 AS oidc,
    i.project_id                           AS issuer_project_id,
    i.organization_id                      AS issuer_organization_id,
    i.metadata_fetched_at                  AS metadata_fetched_at,
    i.metadata_last_error_at               AS metadata_last_error_at,
    i.metadata_last_error_url              AS metadata_last_error_url,
    (
      i.metadata IS NOT NULL AND (
        i.introspection_endpoint_auth_methods_supported IS NULL
        OR i.id_token_signing_alg_values_supported IS NULL
        OR i.claims_supported IS NULL
        OR i.backchannel_logout_supported IS NULL
        OR i.authorization_response_iss_parameter_supported IS NULL
        OR i.code_challenge_methods_supported IS NULL
        OR (jsonb_typeof(COALESCE(NULLIF(i.metadata->'authorization_grant_profiles_supported', 'null'::jsonb), '[]'::jsonb)) IS DISTINCT FROM 'array'
          OR COALESCE(NULLIF(i.metadata->'authorization_grant_profiles_supported', 'null'::jsonb), '[]'::jsonb) IS DISTINCT FROM to_jsonb(i.authorization_grant_profiles_supported)
        )
      )
    )::boolean                             AS metadata_needs_reprojection
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
JOIN projects AS p ON p.id = @project_id::uuid AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
WHERE c.id = @remote_session_client_id
  AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
  AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = p.organization_id)))
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE;

-- name: GetReachableRemoteSessionClientMaximumDuration :one
-- The maximum duration of one live client within the project's or its
-- organization's reach, as GetReachableRemoteSessionClient decides it. A
-- platform-global registration, which has no owner, is within reach.
SELECT c.session_maximum_duration_seconds
FROM remote_session_clients AS c
JOIN projects AS p ON p.id = @project_id::uuid AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
WHERE c.id = @remote_session_client_id
  AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
  AND c.deleted IS FALSE;

-- name: ListReachableRemoteSessionClients :many
-- GetReachableRemoteSessionClient for several clients at once; clients out of
-- reach are left out.
SELECT
    c.id                                   AS client_id,
    c.project_id                           AS client_project_id,
    c.client_id                            AS external_client_id,
    c.token_endpoint_auth_method           AS token_endpoint_auth_method,
    c.scope                                AS client_scope,
    c.audience                             AS client_audience,
    c.legacy_callback_url                  AS legacy_callback_url,
    c.forward_client_name                  AS forward_client_name,
    c.callback_base_url                    AS callback_base_url,
    c.resource_identifier                  AS resource_identifier,
    c.resource_name                        AS resource_name,
    c.resource_documentation               AS resource_documentation,
    c.resource_policy_uri                  AS resource_policy_uri,
    c.resource_tos_uri                     AS resource_tos_uri,
    c.client_secret_expires_at             AS client_secret_expires_at,
    c.upstream_rejected_at                 AS upstream_rejected_at,
    c.credential_owner                     AS credential_owner,
    c.remote_session_issuer_id             AS remote_session_issuer_id,
    i.tunneled_mcp_server_id               AS tunneled_mcp_server_id,
    i.slug                                 AS issuer_slug,
    i.name                                 AS issuer_name,
    i.registration_endpoint                AS issuer_registration_endpoint,
    i.logo_asset_id                        AS issuer_logo_asset_id,
    i.service_documentation                AS issuer_service_documentation,
    i.op_policy_uri                        AS issuer_op_policy_uri,
    i.op_tos_uri                           AS issuer_op_tos_uri,
    i.issuer                               AS issuer_url,
    i.authorization_endpoint               AS authorization_endpoint,
    i.token_endpoint                       AS token_endpoint,
    i.scopes_supported                     AS scopes_supported,
    i.scope_override                       AS scope_override,
    i.omit_scope_fallback                  AS omit_scope_fallback,
    i.code_challenge_methods_supported     AS code_challenge_methods_supported,
    i.resource_indicator_supported         AS resource_indicator_supported,
    i.authorization_response_iss_parameter_supported AS authorization_response_iss_parameter_supported,
    i.metadata                             AS issuer_metadata,
    i.passthrough                          AS passthrough,
    i.oidc                                 AS oidc,
    i.project_id                           AS issuer_project_id,
    i.organization_id                      AS issuer_organization_id,
    i.metadata_fetched_at                  AS metadata_fetched_at,
    i.metadata_last_error_at               AS metadata_last_error_at,
    i.metadata_last_error_url              AS metadata_last_error_url,
    (
      i.metadata IS NOT NULL AND (
        i.introspection_endpoint_auth_methods_supported IS NULL
        OR i.id_token_signing_alg_values_supported IS NULL
        OR i.claims_supported IS NULL
        OR i.backchannel_logout_supported IS NULL
        OR i.authorization_response_iss_parameter_supported IS NULL
        OR i.code_challenge_methods_supported IS NULL
        OR (jsonb_typeof(COALESCE(NULLIF(i.metadata->'authorization_grant_profiles_supported', 'null'::jsonb), '[]'::jsonb)) IS DISTINCT FROM 'array'
          OR COALESCE(NULLIF(i.metadata->'authorization_grant_profiles_supported', 'null'::jsonb), '[]'::jsonb) IS DISTINCT FROM to_jsonb(i.authorization_grant_profiles_supported)
        )
      )
    )::boolean                             AS metadata_needs_reprojection
FROM remote_session_clients AS c
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
JOIN projects AS p ON p.id = @project_id::uuid AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
WHERE c.id = ANY(@remote_session_client_ids::uuid[])
  AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
  AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = p.organization_id)))
  AND c.deleted IS FALSE
  AND i.deleted IS FALSE
ORDER BY c.id;

-- name: GetTenantUserRemoteSessionForClient :one
-- GetTenantUserRemoteSession without the user session issuer link, for the
-- auth client resolver, which authorizes the client against the server
-- instead. The client's reach pins a project registration to its project; the
-- consent must have come through a live sign-in of the server's organization,
-- so an organization or global registration never crosses organizations.
SELECT s.* FROM remote_sessions s
JOIN remote_session_clients c ON c.id = s.remote_session_client_id AND NOT c.deleted
JOIN remote_session_issuers i ON i.id = c.remote_session_issuer_id AND NOT i.deleted
-- A deleted sign-in still names the organization the consent was made in.
JOIN user_session_issuers u ON u.id = s.user_session_issuer_id
LEFT JOIN projects up ON up.id = u.project_id
JOIN projects p ON p.id = @project_id AND p.organization_id = @organization_id AND NOT p.deleted
JOIN organization_metadata org ON org.id = p.organization_id AND org.disabled_at IS NULL
JOIN users person ON s.subject_urn = 'user:' || person.id AND person.deleted_at IS NULL AND person.workos_deleted_at IS NULL
JOIN organization_user_relationships membership ON membership.organization_id = p.organization_id AND membership.user_id = person.id AND NOT membership.deleted AND membership.deleted_at IS NULL
WHERE s.subject_urn = @subject_urn AND s.remote_session_client_id = @remote_session_client_id AND NOT s.deleted
 AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
 AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = p.organization_id)))
 AND (up.organization_id = p.organization_id OR (u.project_id IS NULL AND u.organization_id = p.organization_id))
 AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > clock_timestamp())
 AND (s.session_expires_at IS NULL OR s.session_expires_at > clock_timestamp());

-- name: GetActiveRemoteSessionInTenant :one
-- GetActiveRemoteSession for the auth client resolver, which takes no user
-- session issuer link. The client's reach pins a project registration to its
-- project; the consent must have come through a live sign-in of the server's
-- organization, so an organization or global registration never crosses
-- organizations.
SELECT s.* FROM remote_sessions s
JOIN remote_session_clients c ON c.id = s.remote_session_client_id AND NOT c.deleted
JOIN remote_session_issuers i ON i.id = c.remote_session_issuer_id AND NOT i.deleted
-- A deleted sign-in still names the organization the consent was made in.
JOIN user_session_issuers u ON u.id = s.user_session_issuer_id
LEFT JOIN projects up ON up.id = u.project_id
JOIN projects p ON p.id = @project_id AND p.organization_id = @organization_id AND NOT p.deleted
WHERE s.subject_urn = @subject_urn AND s.remote_session_client_id = @remote_session_client_id AND NOT s.deleted
 AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
 AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = p.organization_id)))
 AND (up.organization_id = p.organization_id OR (u.project_id IS NULL AND u.organization_id = p.organization_id))
 AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > clock_timestamp())
 AND (s.session_expires_at IS NULL OR s.session_expires_at > clock_timestamp());

-- name: ListRemoteSessionStatusesInTenant :many
-- ListRemoteSessionStatusesForSubject for the auth client resolver, over the
-- registrations it may serve instead of the user session issuer's links. A
-- session reports only where GetActiveRemoteSessionInTenant would serve it:
-- the client's reach pins a project registration to its project, and the
-- consent must have come through a sign-in of the server's organization.
SELECT
  s.remote_session_client_id,
  s.resource,
  s.scopes,
  s.access_expires_at,
  s.authorization_expires_at,
  s.refresh_expires_at,
  s.upstream_subject,
  s.upstream_email,
  s.upstream_display_name,
  s.identity_source,
  s.enrichment,
  s.id,
  s.updated_at,
  s.last_validated_at,
  s.validation_status,
  s.validation_reason,
  s.organization_id,
  s.access_token_encrypted,
  s.access_token_org_encrypted,
  s.refresh_token_encrypted,
  s.refresh_token_org_encrypted,
  s.authorized_at,
  s.created_at,
  s.last_used_at,
  s.ended_reason,
  s.ended_at,
  c.session_inactivity_timeout_seconds,
  c.session_maximum_duration_seconds,
  ((s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
    AND (s.authorization_expires_at IS NULL OR s.authorization_expires_at > now())
    AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > now())
    AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > now())
    AND (s.session_expires_at IS NULL OR s.session_expires_at > now()))::boolean AS can_refresh,
  (CASE
    WHEN (s.authorization_expires_at IS NULL OR s.authorization_expires_at > now())
      AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > now())
      AND (s.session_expires_at IS NULL OR s.session_expires_at > now())
      AND (
        s.access_expires_at IS NULL
        OR s.access_expires_at > now()
        OR ((s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL)
            AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > now()))
      ) THEN 'active'
    ELSE 'expired'
  END)::text AS status,
  (s.session_idle_expires_at IS NOT NULL AND s.session_idle_expires_at <= now())::boolean AS inactivity_limit_reached,
  (s.session_expires_at IS NOT NULL AND s.session_expires_at <= now())::boolean AS maximum_duration_reached,
  c.upstream_rejected_at,
  i.registration_endpoint AS issuer_registration_endpoint,
  c.client_id_metadata_uri,
  c.identity_provider_connection_id,
  c.token_endpoint_auth_method,
  c.credential_owner,
  EXISTS (
    SELECT 1 FROM remote_session_ema_bindings AS b
    WHERE b.remote_session_client_id = c.id AND b.user_session_issuer_id = s.user_session_issuer_id
      AND b.state IS DISTINCT FROM 'unlinked'
  )::boolean AS ema_bound
FROM remote_sessions s
JOIN remote_session_clients c ON c.id = s.remote_session_client_id AND NOT c.deleted
JOIN remote_session_issuers i ON i.id = c.remote_session_issuer_id AND NOT i.deleted
-- A deleted sign-in still names the organization the consent was made in.
JOIN user_session_issuers u ON u.id = s.user_session_issuer_id
LEFT JOIN projects up ON up.id = u.project_id
JOIN projects p ON p.id = @project_id AND p.organization_id = @organization_id AND NOT p.deleted
WHERE s.subject_urn = @subject_urn AND s.remote_session_client_id = ANY(@remote_session_client_ids::uuid[]) AND NOT s.deleted
 AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
 AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = p.organization_id)))
 AND (up.organization_id = p.organization_id OR (u.project_id IS NULL AND u.organization_id = p.organization_id));

-- name: SoftDeleteRemoteSessionBySubjectAndClientInTenant :many
-- SoftDeleteRemoteSessionBySubjectAndClient for a registration a server offers
-- through an auth client, which no user session issuer need link. The caller
-- has checked that offer; the write stays within the tenant as
-- GetActiveRemoteSessionInTenant reads: the client's reach pins a project
-- registration to its project, and the consent must have come through a
-- sign-in of the server's organization. Returns the stored credentials it
-- tombstones, for upstream revocation.
UPDATE remote_sessions AS s
SET deleted_at = stamp.stamped_at,
    -- Tombstones keep credentials for upstream revocation but no identity.
    upstream_subject = NULL,
    upstream_email = NULL,
    upstream_display_name = NULL,
    identity_source = NULL,
    enrichment = NULL,
    -- The credential is gone, so nothing it was observed doing survives it.
    last_validated_at = NULL,
    validation_status = NULL,
    validation_reason = NULL,
    ended_reason = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_reason ELSE NULLIF(@ended_reason::text, '') END,
    ended_at = CASE WHEN s.ended_reason IS NOT NULL AND s.ended_at >= COALESCE(s.authorized_at, s.created_at) THEN s.ended_at WHEN NULLIF(@ended_reason::text, '') IS NOT NULL THEN stamp.stamped_at END
FROM remote_session_clients AS c,
     remote_session_issuers AS i,
     -- A deleted sign-in still names the organization the consent was made in.
     user_session_issuers AS u
     LEFT JOIN projects AS up ON up.id = u.project_id,
     projects AS p,
     (SELECT clock_timestamp() AS stamped_at) AS stamp
WHERE s.subject_urn = @subject_urn
  AND s.remote_session_client_id = @remote_session_client_id
  AND c.id = s.remote_session_client_id
  AND i.id = c.remote_session_issuer_id
  AND i.deleted IS FALSE
  AND u.id = s.user_session_issuer_id
  AND p.id = @project_id::uuid
  AND p.organization_id = @organization_id::text
  AND p.deleted IS FALSE
  AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
  AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = p.organization_id)))
  AND (up.organization_id = p.organization_id OR (u.project_id IS NULL AND u.organization_id = p.organization_id))
  AND c.deleted IS FALSE
  AND s.deleted IS FALSE
RETURNING s.id, s.remote_session_client_id, s.organization_id, s.access_token_encrypted, s.access_token_org_encrypted, s.refresh_token_encrypted, s.refresh_token_org_encrypted;

-- name: GetTenantUserRemoteSession :one
-- A user's own session, only when its consent originated in this tenant and
-- user-session issuer and the user is still an active member.
SELECT s.* FROM remote_sessions s
JOIN remote_session_clients c ON c.id = s.remote_session_client_id AND NOT c.deleted
JOIN remote_session_issuers i ON i.id = c.remote_session_issuer_id AND NOT i.deleted
JOIN user_session_issuers u ON u.id = s.user_session_issuer_id AND NOT u.deleted
JOIN projects p ON p.id = @project_id AND p.organization_id = @organization_id AND NOT p.deleted
JOIN organization_metadata org ON org.id = p.organization_id AND org.disabled_at IS NULL
JOIN users person ON s.subject_urn = 'user:' || person.id AND person.deleted_at IS NULL AND person.workos_deleted_at IS NULL
JOIN organization_user_relationships membership ON membership.organization_id = p.organization_id AND membership.user_id = person.id AND NOT membership.deleted AND membership.deleted_at IS NULL
WHERE s.subject_urn = @subject_urn AND s.remote_session_client_id = @remote_session_client_id
 AND s.user_session_issuer_id = @user_session_issuer_id AND NOT s.deleted
 AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
 AND (i.project_id = p.id OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = p.organization_id)))
 AND (u.project_id = p.id OR (u.project_id IS NULL AND u.organization_id = p.organization_id))
 AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > clock_timestamp())
 AND (s.session_expires_at IS NULL OR s.session_expires_at > clock_timestamp());

-- name: ListOrganizationMCPServersForUserSessionIssuer :many
-- Live MCP servers on one user session issuer in every project of the
-- organization, for the binding-change impact preview.
SELECT s.id, s.project_id, s.name, s.slug, s.toolset_id, s.remote_mcp_server_id, p.name AS project_name
FROM mcp_servers AS s
JOIN projects AS p ON p.id = s.project_id
WHERE s.user_session_issuer_id = @user_session_issuer_id
  AND p.organization_id = @organization_id
  AND p.deleted IS FALSE
  AND s.deleted IS FALSE
ORDER BY p.name, s.id;

-- name: ListOrganizationClientsForUserSessionIssuer :many
-- Registrations on servers configured to sign in with this issuer.
SELECT DISTINCT c.id, c.project_id, c.remote_session_issuer_id, c.credential_owner, i.deleted AS provider_deleted
FROM mcp_server_remote_session_clients AS association
JOIN mcp_servers AS server ON server.id = association.mcp_server_id
  AND server.project_id = association.project_id AND NOT server.deleted
JOIN projects AS project ON project.id = server.project_id
  AND project.organization_id = association.organization_id AND NOT project.deleted
JOIN remote_session_clients AS c ON c.id = association.remote_session_client_id AND NOT c.deleted
JOIN remote_session_issuers AS i ON i.id = c.remote_session_issuer_id
WHERE server.user_session_issuer_id = @user_session_issuer_id::uuid
  AND association.organization_id = @organization_id::text AND NOT association.deleted
ORDER BY c.id;

-- name: ListOrganizationGatewaysForUserSessionIssuer :many
-- Live gateways on one user session issuer in every project of the
-- organization, for the binding-change impact preview.
SELECT g.id, g.project_id, g.name, p.name AS project_name
FROM meta_mcp_servers AS g
JOIN projects AS p ON p.id = g.project_id
WHERE g.user_session_issuer_id = @user_session_issuer_id
  AND g.organization_id = @organization_id
  AND p.organization_id = @organization_id
  AND p.deleted IS FALSE
  AND g.deleted IS FALSE
ORDER BY p.name, g.id;

-- name: ListEMAProviders :many
-- The organization's EMA provider order for one vendor issuer. A row whose
-- provider was deleted or disabled is flagged, not dropped, so a policy left
-- with only those never reads as no policy.
SELECT p.id, p.remote_session_issuer_id, p.internal_session_issuer_id, p.position,
  (
    (p.remote_session_issuer_id IS NOT NULL AND (r.id IS NULL OR r.deleted IS TRUE))
    OR (p.internal_session_issuer_id IS NOT NULL AND (i.id IS NULL OR i.deleted IS TRUE))
  )::boolean AS provider_deleted,
  (p.internal_session_issuer_id IS NOT NULL AND i.disabled_at IS NOT NULL)::boolean AS provider_disabled
FROM remote_session_ema_providers AS p
LEFT JOIN remote_session_issuers AS r
  ON r.organization_id = p.organization_id
 AND r.id = p.remote_session_issuer_id
LEFT JOIN internal_session_issuers AS i
  ON i.organization_id = p.organization_id
 AND i.id = p.internal_session_issuer_id
WHERE p.organization_id = @organization_id
  AND p.vendor_issuer = @vendor_issuer
  AND p.deleted IS FALSE
ORDER BY p.position;

-- name: ListEMAExternalProviderCandidates :many
-- External EMA providers the organization can name: live organization-level
-- remote session issuers that a live organization user session issuer trusts,
-- since identity chaining exchanges at the endpoint's trusted issuer.
SELECT DISTINCT r.id, r.created_at
FROM remote_session_issuers AS r
JOIN user_session_issuers AS u
  ON u.organization_id = r.organization_id
 AND u.trusted_remote_session_issuer_id = r.id
 AND u.project_id IS NULL
 AND u.deleted IS FALSE
WHERE r.organization_id = @organization_id
  AND r.project_id IS NULL
  AND r.deleted IS FALSE
ORDER BY r.created_at, r.id;

-- name: GetEMAInternalSessionIssuer :one
-- The organization's live internal session issuer, and whether it is off.
SELECT id, (disabled_at IS NOT NULL)::boolean AS disabled
FROM internal_session_issuers
WHERE organization_id = @organization_id AND deleted IS FALSE;

-- name: LockEMAProviders :exec
-- Serializes EMA provider order changes for one organization.
SELECT pg_advisory_xact_lock(hashtextextended('remote_session_ema_providers:' || @organization_id::text, 0));

-- name: LockEMAProvidersShared :exec
-- Held while publishing a chained credential, so an order change cannot
-- commit between the eligibility check and the write.
SELECT pg_advisory_xact_lock_shared(hashtextextended('remote_session_ema_providers:' || @organization_id::text, 0));

-- name: SetEMAProvidersLockTimeout :exec
-- Bounds how long a replace waits on another in the same organization.
SET LOCAL lock_timeout = '5s';

-- name: DeleteEMAProviders :execrows
-- Retires the organization's EMA provider order for one vendor issuer.
UPDATE remote_session_ema_providers
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND vendor_issuer = @vendor_issuer
  AND deleted IS FALSE;

-- name: InsertEMAProvider :exec
INSERT INTO remote_session_ema_providers (
  organization_id, vendor_issuer, remote_session_issuer_id, internal_session_issuer_id, position
) VALUES (
  @organization_id, @vendor_issuer, @remote_session_issuer_id, @internal_session_issuer_id, @position
);

-- name: LockEMABindingForPublish :one
-- Holds the binding's ready generation through credential publication, so an
-- unlink or rebind holding the row commits first and fails this check, or
-- waits until the credential is published.
SELECT id FROM remote_session_ema_bindings
WHERE id = @id AND organization_id = @organization_id AND project_id = @project_id
  AND generation = @generation AND state = 'ready'
FOR SHARE;

-- name: GetSpeakeasyEMAGrant :one
-- Only the exact authenticated MCP grant may supply sign-in provenance.
SELECT s.id, s.sign_in_id
FROM user_sessions AS s
JOIN user_session_issuers AS i ON i.id = s.user_session_issuer_id
JOIN projects AS p ON p.id = @project_id::uuid AND p.organization_id = s.organization_id AND p.deleted IS FALSE
WHERE s.sign_in_id IS NOT NULL AND s.jti = @jti AND s.organization_id = @organization_id
  AND s.user_session_issuer_id = @user_session_issuer_id
  AND (s.project_id IS NULL OR s.project_id = p.id)
  AND s.subject_urn = @subject_urn AND s.deleted IS FALSE
  AND s.refresh_expires_at > clock_timestamp()
  AND i.organization_id = s.organization_id AND i.project_id IS NULL AND i.deleted IS FALSE;

-- name: LockSpeakeasyEMASignIn :one
-- Matches the sign-in-first lock order of revocation and grant creation.
SELECT id FROM sign_ins
WHERE id = @id AND organization_id = @organization_id
FOR SHARE;

-- name: LockSpeakeasyEMAIssuer :one
SELECT id FROM internal_session_issuers
WHERE id = @id AND organization_id = @organization_id AND deleted IS FALSE
FOR SHARE;

-- name: LockSpeakeasyEMAKeySet :one
-- Publication shares the key-set lock that containment and rotation take
-- exclusively. Acquire it before the issuer row to preserve lifecycle order.
SELECT s.id
FROM internal_session_issuers i
JOIN json_web_key_sets s
  ON s.id = i.json_web_key_set_id AND s.organization_id = i.organization_id
WHERE i.id = @id AND i.organization_id = @organization_id
  AND i.deleted IS FALSE AND s.deleted IS FALSE AND s.project_id IS NULL
FOR SHARE OF s;

-- name: GetSpeakeasyEMACredentialForUse :one
SELECT c.id, c.updated_at, c.organization_id, c.access_token_encrypted, c.access_token_org_encrypted, c.access_expires_at, c.granted_scopes,
  COALESCE(
    c.ema_provider = 'speakeasy'
    AND c.remote_session_issuer_id = @remote_session_issuer_id::uuid
    AND c.client_selection = 'binding'
    AND c.remote_session_ema_binding_id = @binding_id::uuid
    AND c.ema_binding_generation = @binding_generation::bigint
    AND c.requested_scopes = @requested_scopes::text[]
    AND c.internal_session_issuer_id = @internal_session_issuer_id::uuid
    AND c.internal_session_issuer_updated_at = @internal_session_issuer_updated_at::timestamptz
    AND c.internal_session_issuer_key_id = @internal_session_issuer_key_id::uuid
    AND c.sign_in_id = @sign_in_id::uuid
    AND c.user_session_id = @user_session_id::uuid
    AND (c.access_token_encrypted IS NOT NULL OR c.access_token_org_encrypted IS NOT NULL)
    AND c.access_expires_at > @usable_after::timestamptz
    AND EXISTS (
      SELECT 1 FROM remote_session_ema_bindings b
      WHERE b.id = c.remote_session_ema_binding_id AND b.generation = c.ema_binding_generation
        AND b.project_id = c.project_id AND b.organization_id = c.organization_id
        AND b.user_session_issuer_id = c.user_session_issuer_id
        AND b.remote_session_issuer_id = c.remote_session_issuer_id
        AND b.remote_session_client_id = c.remote_session_client_id
        AND b.resource = c.resource AND b.state = 'ready'
    ), FALSE)::boolean AS usable
FROM remote_session_ema_credentials c
WHERE c.organization_id = @organization_id::text AND c.project_id = @project_id
  AND c.user_session_issuer_id = @user_session_issuer_id
  AND c.remote_session_client_id = @remote_session_client_id AND c.resource = @resource
  AND c.subject_urn = @subject_urn AND c.user_session_id = @user_session_id::uuid
  AND c.deleted IS FALSE AND c.ema_provider = 'speakeasy';

-- name: GetSpeakeasyConsentEMACredentialForUse :one
-- A consent credential has no MCP grant yet and belongs to the sign-in whose
-- consent page minted it. Its provenance predicate matches
-- GetSpeakeasyEMACredentialForUse, so adoption and reuse judge it alike.
SELECT c.id, c.updated_at, c.organization_id, c.access_token_encrypted, c.access_token_org_encrypted, c.access_expires_at, c.granted_scopes,
  COALESCE(
    c.ema_provider = 'speakeasy'
    AND c.remote_session_issuer_id = @remote_session_issuer_id::uuid
    AND c.client_selection = 'binding'
    AND c.remote_session_ema_binding_id = @binding_id::uuid
    AND c.ema_binding_generation = @binding_generation::bigint
    AND c.requested_scopes = @requested_scopes::text[]
    AND c.internal_session_issuer_id = @internal_session_issuer_id::uuid
    AND c.internal_session_issuer_updated_at = @internal_session_issuer_updated_at::timestamptz
    AND c.internal_session_issuer_key_id = @internal_session_issuer_key_id::uuid
    AND c.sign_in_id = @sign_in_id::uuid
    AND c.user_session_id IS NULL
    AND (c.access_token_encrypted IS NOT NULL OR c.access_token_org_encrypted IS NOT NULL)
    AND c.access_expires_at > @usable_after::timestamptz
    AND EXISTS (
      SELECT 1 FROM remote_session_ema_bindings b
      WHERE b.id = c.remote_session_ema_binding_id AND b.generation = c.ema_binding_generation
        AND b.project_id = c.project_id AND b.organization_id = c.organization_id
        AND b.user_session_issuer_id = c.user_session_issuer_id
        AND b.remote_session_issuer_id = c.remote_session_issuer_id
        AND b.remote_session_client_id = c.remote_session_client_id
        AND b.resource = c.resource AND b.state = 'ready'
    ), FALSE)::boolean AS usable
FROM remote_session_ema_credentials c
WHERE c.organization_id = @organization_id::text AND c.project_id = @project_id
  AND c.user_session_issuer_id = @user_session_issuer_id
  AND c.remote_session_client_id = @remote_session_client_id AND c.resource = @resource
  AND c.subject_urn = @subject_urn AND c.user_session_id IS NULL AND c.sign_in_id = @sign_in_id::uuid
  AND c.deleted IS FALSE AND c.ema_provider = 'speakeasy'
ORDER BY c.updated_at DESC, c.id DESC
LIMIT 1;

-- name: UpsertSpeakeasyEMACredential :one
-- Stores no token: the caller stores it with SetEMACredentialAccessToken in the
-- same transaction, which also replaces the token of a slot this updates.
-- The caller locks the binding, sign-in and issuer and checks the exact
-- grant before this statement. Client changes during redemption still fence
-- publication. Each authenticated MCP grant keeps its own slot; a consent
-- credential has no grant yet and a NULL user_session_id.
INSERT INTO remote_session_ema_credentials AS c (
  organization_id, project_id, user_session_issuer_id, remote_session_issuer_id, remote_session_client_id,
  resource, subject_urn, client_selection, remote_session_ema_binding_id, ema_binding_generation,
  ema_provider, internal_session_issuer_id, internal_session_issuer_updated_at, internal_session_issuer_key_id,
  sign_in_id, user_session_id, requested_scopes, granted_scopes,
  access_expires_at, downstream_refresh_token_observed, last_used_at
)
SELECT @organization_id::text, @project_id::uuid, @user_session_issuer_id::uuid, @remote_session_issuer_id::uuid, @remote_session_client_id::uuid,
  @resource::text, @subject_urn::text, 'binding', @binding_id::uuid, @binding_generation::bigint,
  'speakeasy', @internal_session_issuer_id::uuid, @internal_session_issuer_updated_at::timestamptz, @internal_session_issuer_key_id::uuid,
  @sign_in_id::uuid, sqlc.narg('user_session_id')::uuid, @requested_scopes::text[], @granted_scopes::text[],
  @access_expires_at::timestamptz, @downstream_refresh_token_observed::boolean, clock_timestamp()
WHERE EXISTS (
  SELECT 1 FROM remote_session_ema_bindings b
  JOIN remote_session_clients rc ON rc.id = b.remote_session_client_id AND rc.deleted IS FALSE
  JOIN remote_session_issuers ri ON ri.id = rc.remote_session_issuer_id AND ri.deleted IS FALSE
  WHERE b.id = @binding_id::uuid AND b.generation = @binding_generation::bigint
    AND b.organization_id = @organization_id::text AND b.project_id = @project_id::uuid
    AND b.user_session_issuer_id = @user_session_issuer_id::uuid
    AND b.remote_session_issuer_id = @remote_session_issuer_id::uuid
    AND b.remote_session_client_id = @remote_session_client_id::uuid
    AND b.resource = @resource::text AND b.state = 'ready'
    AND (rc.project_id = b.project_id OR (rc.project_id IS NULL AND rc.organization_id = b.organization_id))
    AND (ri.project_id = b.project_id OR (ri.project_id IS NULL AND (ri.organization_id = b.organization_id OR ri.organization_id IS NULL)))
)
ON CONFLICT (project_id, user_session_issuer_id, remote_session_client_id, resource, subject_urn, user_session_id)
  WHERE deleted IS FALSE AND ema_provider = 'speakeasy'
DO UPDATE SET
  organization_id = EXCLUDED.organization_id,
  remote_session_issuer_id = EXCLUDED.remote_session_issuer_id,
  client_selection = EXCLUDED.client_selection,
  remote_session_ema_binding_id = EXCLUDED.remote_session_ema_binding_id,
  ema_binding_generation = EXCLUDED.ema_binding_generation,
  trusted_issuer_session_id = NULL,
  ema_provider = EXCLUDED.ema_provider,
  internal_session_issuer_id = EXCLUDED.internal_session_issuer_id,
  internal_session_issuer_updated_at = EXCLUDED.internal_session_issuer_updated_at,
  internal_session_issuer_key_id = EXCLUDED.internal_session_issuer_key_id,
  sign_in_id = EXCLUDED.sign_in_id,
  user_session_id = EXCLUDED.user_session_id,
  requested_scopes = EXCLUDED.requested_scopes,
  granted_scopes = EXCLUDED.granted_scopes,
  access_expires_at = EXCLUDED.access_expires_at,
  downstream_refresh_token_observed = EXCLUDED.downstream_refresh_token_observed,
  last_used_at = EXCLUDED.last_used_at,
  updated_at = clock_timestamp()
RETURNING id, updated_at;

-- name: AdoptSpeakeasyConsentEMACredential :execrows
-- Binds a consent credential to a grant backed by the same sign-in. The caller
-- holds the publish locks and read the row as usable under them; this only
-- guards against a concurrent adoption or retirement. updated_at is left
-- unchanged: it records when the vendor issued the token.
UPDATE remote_session_ema_credentials
SET user_session_id = @user_session_id::uuid
WHERE id = @id::uuid AND organization_id = @organization_id::text AND project_id = @project_id::uuid
  AND sign_in_id = @sign_in_id::uuid AND user_session_id IS NULL
  AND ema_provider = 'speakeasy' AND deleted IS FALSE;

-- name: GetSpeakeasyEMAIssuerVersion :one
-- Used through the publishing transaction, never via a second pool connection.
SELECT i.updated_at, k.id AS key_id
FROM internal_session_issuers i
JOIN json_web_keys k ON k.json_web_key_set_id = i.json_web_key_set_id
  AND k.organization_id = i.organization_id AND k.state = 'active' AND k.deleted IS FALSE
JOIN organization_metadata o ON o.id = i.organization_id AND o.disabled_at IS NULL
WHERE i.id = @id AND i.organization_id = @organization_id
  AND i.deleted IS FALSE AND i.disabled_at IS NULL;

-- name: GetSpeakeasyEMAStoredGrant :one
-- Status has no authenticated MCP JTI. Each grant has its own slot, so follow the
-- most recently published credential whose grant is still live;
-- GetSpeakeasyEMAGrant and the sign-in judge still validate its live authority.
SELECT s.jti FROM remote_session_ema_credentials c
JOIN user_sessions s ON s.id = c.user_session_id AND s.organization_id = c.organization_id
WHERE c.organization_id = @organization_id AND c.project_id = @project_id
  AND c.user_session_issuer_id = @user_session_issuer_id
  AND c.remote_session_issuer_id = @remote_session_issuer_id AND c.remote_session_client_id = @remote_session_client_id
  AND c.resource = @resource AND c.subject_urn = @subject_urn
  AND c.user_session_id IS NOT NULL
  AND c.ema_provider = 'speakeasy' AND c.deleted IS FALSE
  AND s.deleted IS FALSE AND s.refresh_expires_at > clock_timestamp()
ORDER BY c.updated_at DESC, c.id DESC
LIMIT 1;

-- name: ListEMABindingAcceptance :many
-- Status only: when the vendor last accepted an assertion for one binding
-- target, per provider, attributed as ListEMAVendorAcceptance does. Only
-- credentials that still hold an access token count, so retiring or purging
-- one is never read as an acceptance; the evidence goes when they do. Only
-- credentials of the binding's current generation and client, in a live
-- project, count: unlink and rebind retire older ones lazily.
SELECT c.ema_provider,
  rc.remote_session_issuer_id AS external_issuer_id,
  c.internal_session_issuer_id,
  MAX(c.updated_at)::timestamptz AS last_accepted_at
FROM remote_session_ema_credentials c
JOIN projects p ON p.id = c.project_id AND p.organization_id = c.organization_id AND p.deleted IS FALSE
JOIN remote_session_ema_bindings b ON b.id = c.remote_session_ema_binding_id
  AND b.organization_id = c.organization_id AND b.project_id = c.project_id
  AND b.generation = c.ema_binding_generation AND b.remote_session_client_id = c.remote_session_client_id
  AND b.state IS DISTINCT FROM 'unlinked'
LEFT JOIN trusted_issuer_sessions t ON t.id = c.trusted_issuer_session_id AND t.organization_id = c.organization_id
  AND t.deleted IS FALSE
LEFT JOIN remote_session_clients rc ON rc.id = t.remote_session_client_id AND rc.deleted IS FALSE
WHERE c.organization_id = @organization_id::text AND c.project_id = @project_id::uuid
  AND c.user_session_issuer_id = @user_session_issuer_id::uuid
  AND c.remote_session_issuer_id = @remote_session_issuer_id::uuid
  AND c.resource = @resource::text
  AND c.deleted IS FALSE AND (c.access_token_encrypted IS NOT NULL OR c.access_token_org_encrypted IS NOT NULL)
GROUP BY c.ema_provider, rc.remote_session_issuer_id, c.internal_session_issuer_id;

-- name: ListEMABindingAcceptanceForOrganization :many
-- ListEMABindingAcceptance for every binding target in the organization, for
-- the services view.
SELECT c.project_id, c.user_session_issuer_id, c.remote_session_issuer_id, c.resource, c.ema_provider,
  rc.remote_session_issuer_id AS external_issuer_id,
  c.internal_session_issuer_id,
  MAX(c.updated_at)::timestamptz AS last_accepted_at
FROM remote_session_ema_credentials c
JOIN projects p ON p.id = c.project_id AND p.organization_id = c.organization_id AND p.deleted IS FALSE
JOIN remote_session_ema_bindings b ON b.id = c.remote_session_ema_binding_id
  AND b.organization_id = c.organization_id AND b.project_id = c.project_id
  AND b.generation = c.ema_binding_generation AND b.remote_session_client_id = c.remote_session_client_id
  AND b.state IS DISTINCT FROM 'unlinked'
LEFT JOIN trusted_issuer_sessions t ON t.id = c.trusted_issuer_session_id AND t.organization_id = c.organization_id
  AND t.deleted IS FALSE
LEFT JOIN remote_session_clients rc ON rc.id = t.remote_session_client_id AND rc.deleted IS FALSE
WHERE c.organization_id = @organization_id::text
  AND c.deleted IS FALSE AND (c.access_token_encrypted IS NOT NULL OR c.access_token_org_encrypted IS NOT NULL)
GROUP BY c.project_id, c.user_session_issuer_id, c.remote_session_issuer_id, c.resource, c.ema_provider,
  rc.remote_session_issuer_id, c.internal_session_issuer_id;

-- name: ListEMAServiceServers :many
-- Status only: every identity chaining binding in the organization with the
-- vendor issuer record it names and each live MCP server it serves, for the
-- organization's services view. A server is matched exactly by its URL or by
-- the resource its cached protected resource document names, as RFC 8707 and
-- RFC 9728 resources compare. A binding whose
-- server was removed keeps its vendor listed with no server. Issuer records
-- come first those setEMAProviders accepts (the organization's own, then the
-- platform catalog), then organization-level, then oldest, so the name and
-- record a vendor shows are stable. sign_in_issuer_id is the external issuer the binding's
-- user session issuer, the server's sign-in, trusts, read as identity
-- chaining reads it; NULL means Speakeasy's own sign-in.
SELECT i.id AS remote_session_issuer_id, i.issuer, COALESCE(i.name, '')::text AS name,
  (i.project_id IS NULL)::boolean AS issuer_is_organization_level,
  COALESCE(i.organization_id = @organization_id::text OR (i.organization_id IS NULL AND i.project_id IS NULL), FALSE)::boolean AS issuer_settable,
  COALESCE(b.state, '')::text AS state,
  b.project_id, b.user_session_issuer_id, b.resource,
  m.id AS mcp_server_id, m.toolset_id AS mcp_server_toolset_id,
  COALESCE(m.name, '')::text AS mcp_server_name, COALESCE(m.slug, '')::text AS mcp_server_slug,
  p.slug AS project_slug, p.name AS project_name,
  u.trusted_remote_session_issuer_id AS sign_in_issuer_id,
  COALESCE(si.name, '')::text AS sign_in_issuer_name
FROM remote_session_ema_bindings b
JOIN projects p ON p.id = b.project_id AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
JOIN remote_session_issuers i ON i.id = b.remote_session_issuer_id AND i.deleted IS FALSE
  AND (i.project_id = b.project_id OR (i.project_id IS NULL AND (i.organization_id = b.organization_id OR i.organization_id IS NULL)))
LEFT JOIN remote_mcp_servers r ON r.project_id = b.project_id AND r.deleted IS FALSE
  AND (
    r.url = b.resource
    OR EXISTS (
      SELECT 1 FROM remote_protected_resources rpr
      WHERE rpr.project_id = r.project_id AND rpr.resource_identifier = r.url AND rpr.deleted IS FALSE
        AND rpr.metadata->>'resource' = b.resource
    )
  )
LEFT JOIN mcp_servers m ON m.remote_mcp_server_id = r.id AND m.project_id = b.project_id
  AND m.user_session_issuer_id = b.user_session_issuer_id AND m.deleted IS FALSE
LEFT JOIN user_session_issuers u ON u.id = b.user_session_issuer_id
  AND u.organization_id = @organization_id::text AND u.project_id IS NULL AND u.deleted IS FALSE
  AND u.trusted_remote_session_issuer_id IS NOT NULL AND u.trusted_remote_session_client_id IS NOT NULL
LEFT JOIN remote_session_issuers si ON si.id = u.trusted_remote_session_issuer_id AND si.deleted IS FALSE
  AND (si.organization_id = @organization_id::text OR (si.organization_id IS NULL AND si.project_id IS NULL))
WHERE b.organization_id = @organization_id::text
ORDER BY COALESCE(i.organization_id = @organization_id::text OR (i.organization_id IS NULL AND i.project_id IS NULL), FALSE) DESC,
  COALESCE(i.organization_id = @organization_id::text, FALSE) DESC, (i.project_id IS NULL) DESC, i.created_at, i.id, p.name, m.id;

-- name: ListEMAProviderVendors :many
-- Vendors with a saved provider order, whether or not a binding names them.
SELECT DISTINCT vendor_issuer
FROM remote_session_ema_providers
WHERE organization_id = @organization_id::text AND deleted IS FALSE
ORDER BY vendor_issuer;

-- name: GetEMAVendorIssuerRecord :one
-- Any issuer record the organization can name for a vendor, so its saved order
-- can be changed after its last binding is gone: the organization's own
-- records (including legacy project-owned ones with no organization_id,
-- resolved through their project), then the platform catalog. A record with
-- no organization and a project belongs to that project's organization, never
-- the platform. Records setEMAProviders accepts come first, the organization's
-- own before the catalog, then organization-level.
SELECT i.id, COALESCE(i.name, '')::text AS name,
  COALESCE(i.organization_id = @organization_id::text OR (i.organization_id IS NULL AND i.project_id IS NULL), FALSE)::boolean AS settable
FROM remote_session_issuers i
LEFT JOIN projects p ON p.id = i.project_id
WHERE i.issuer = ANY(@issuers::text[]) AND i.deleted IS FALSE
  AND (
    i.organization_id = @organization_id::text
    OR (i.organization_id IS NULL AND i.project_id IS NULL)
    OR (i.organization_id IS NULL AND p.organization_id = @organization_id::text AND p.deleted IS FALSE)
  )
ORDER BY COALESCE(i.organization_id = @organization_id::text OR (i.organization_id IS NULL AND i.project_id IS NULL), FALSE) DESC,
  COALESCE(i.organization_id = @organization_id::text, FALSE) DESC, (i.project_id IS NULL) DESC, i.created_at, i.id
LIMIT 1;

-- name: ListEMAVendorAcceptance :many
-- Status only: when each vendor last accepted an assertion from each provider
-- across the organization. External acceptances are attributed to the issuer
-- whose sign-in vouched, through a live trusted issuer session and its live
-- client, and Speakeasy ones to the internal session issuer that signed. Only
-- credentials that still hold an access token count: retirement and
-- containment purges bump updated_at without an exchange, so a retired
-- credential's acceptance disappears with it until an accepted_at column
-- records exchanges on their own.
SELECT i.issuer, c.ema_provider,
  rc.remote_session_issuer_id AS external_issuer_id,
  c.internal_session_issuer_id,
  MAX(c.updated_at)::timestamptz AS last_accepted_at
FROM remote_session_ema_credentials c
JOIN projects p ON p.id = c.project_id AND p.organization_id = c.organization_id AND p.deleted IS FALSE
JOIN remote_session_ema_bindings b ON b.id = c.remote_session_ema_binding_id
  AND b.organization_id = c.organization_id AND b.project_id = c.project_id
  AND b.generation = c.ema_binding_generation AND b.remote_session_client_id = c.remote_session_client_id
  AND b.state IS DISTINCT FROM 'unlinked'
JOIN remote_session_issuers i ON i.id = c.remote_session_issuer_id AND i.deleted IS FALSE
  AND (i.project_id = c.project_id OR (i.project_id IS NULL AND (i.organization_id = c.organization_id OR i.organization_id IS NULL)))
LEFT JOIN trusted_issuer_sessions t ON t.id = c.trusted_issuer_session_id AND t.organization_id = c.organization_id
  AND t.deleted IS FALSE
LEFT JOIN remote_session_clients rc ON rc.id = t.remote_session_client_id AND rc.deleted IS FALSE
WHERE c.organization_id = @organization_id::text
  AND c.deleted IS FALSE AND (c.access_token_encrypted IS NOT NULL OR c.access_token_org_encrypted IS NOT NULL)
GROUP BY i.issuer, c.ema_provider, rc.remote_session_issuer_id, c.internal_session_issuer_id;

-- name: ListEMAVendorIssuerCandidates :many
-- Status only: every live issuer record a credential in the organization can
-- name, so callers can pick the spellings that normalize to one vendor.
SELECT i.id, i.issuer
FROM remote_session_issuers i
WHERE i.deleted IS FALSE
  AND (i.organization_id = @organization_id::text
    OR (i.organization_id IS NULL AND i.project_id IS NULL)
    OR (i.organization_id IS NULL AND i.project_id IN (SELECT p.id FROM projects p WHERE p.organization_id = @organization_id::text AND p.deleted IS FALSE)));

-- name: ListEMAVendorAcceptanceForIssuers :many
-- ListEMAVendorAcceptance restricted to credentials naming one of the given
-- issuer records, for one vendor's views. It returns each record's current
-- issuer so callers can recheck it against the vendor.
SELECT i.issuer, c.ema_provider,
  rc.remote_session_issuer_id AS external_issuer_id,
  c.internal_session_issuer_id,
  MAX(c.updated_at)::timestamptz AS last_accepted_at
FROM remote_session_ema_credentials c
JOIN projects p ON p.id = c.project_id AND p.organization_id = c.organization_id AND p.deleted IS FALSE
JOIN remote_session_ema_bindings b ON b.id = c.remote_session_ema_binding_id
  AND b.organization_id = c.organization_id AND b.project_id = c.project_id
  AND b.generation = c.ema_binding_generation AND b.remote_session_client_id = c.remote_session_client_id
  AND b.state IS DISTINCT FROM 'unlinked'
JOIN remote_session_issuers i ON i.id = c.remote_session_issuer_id AND i.deleted IS FALSE
  AND (i.project_id = c.project_id OR (i.project_id IS NULL AND (i.organization_id = c.organization_id OR i.organization_id IS NULL)))
LEFT JOIN trusted_issuer_sessions t ON t.id = c.trusted_issuer_session_id AND t.organization_id = c.organization_id
  AND t.deleted IS FALSE
LEFT JOIN remote_session_clients rc ON rc.id = t.remote_session_client_id AND rc.deleted IS FALSE
WHERE c.organization_id = @organization_id::text
  AND c.remote_session_issuer_id = ANY(@remote_session_issuer_ids::uuid[])
  AND c.deleted IS FALSE AND (c.access_token_encrypted IS NOT NULL OR c.access_token_org_encrypted IS NOT NULL)
GROUP BY i.issuer, c.ema_provider, rc.remote_session_issuer_id, c.internal_session_issuer_id;

-- name: RetireLegacyEMACredentialSlot :exec
-- Only while remote_session_ema_credentials_subject_key still exists: it allows
-- one live row per subject, so a new grant's slot replaces the old one as before.
UPDATE remote_session_ema_credentials
SET access_token_encrypted = NULL, access_token_org_encrypted = NULL, deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id::text AND project_id = @project_id::uuid
  AND user_session_issuer_id = @user_session_issuer_id::uuid
  AND remote_session_client_id = @remote_session_client_id::uuid
  AND resource = @resource::text AND subject_urn = @subject_urn::text
  AND deleted IS FALSE;

-- name: RetireSpeakeasyConsentEMACredentials :exec
-- NULL grants never conflict in the per-grant key, so a sign-in's earlier
-- consent credentials are retired before it publishes a new one.
UPDATE remote_session_ema_credentials
SET access_token_encrypted = NULL, access_token_org_encrypted = NULL, deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id::text AND project_id = @project_id::uuid
  AND user_session_issuer_id = @user_session_issuer_id::uuid
  AND remote_session_client_id = @remote_session_client_id::uuid
  AND resource = @resource::text AND subject_urn = @subject_urn::text
  AND sign_in_id = @sign_in_id::uuid
  AND ema_provider = 'speakeasy' AND user_session_id IS NULL
  AND deleted IS FALSE;

-- name: RetireSpeakeasySignInConsentEMACredentials :execrows
-- Erases every credential a sign-in's consent pages minted for one user
-- session issuer that no grant adopted, when the user denies consent.
UPDATE remote_session_ema_credentials
SET access_token_encrypted = NULL, access_token_org_encrypted = NULL, deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id::text
  AND user_session_issuer_id = @user_session_issuer_id::uuid
  AND subject_urn = @subject_urn::text AND sign_in_id = @sign_in_id::uuid
  AND ema_provider = 'speakeasy' AND user_session_id IS NULL
  AND deleted IS FALSE;

-- name: ListEMAChainingResourceCandidates :many
-- Diagnostic candidates only: an origin match can retain a configuration error
-- after invalid discovery, but never authorizes an alias or selects a token.
-- A caller that chose a client passes it, so only that client's bindings count.
SELECT resource FROM remote_session_ema_bindings
WHERE project_id = @project_id AND organization_id = @organization_id
  AND user_session_issuer_id = @user_session_issuer_id
  AND (sqlc.narg('remote_session_issuer_id')::uuid IS NULL OR remote_session_issuer_id = sqlc.narg('remote_session_issuer_id')::uuid)
  AND (sqlc.narg('remote_session_client_id')::uuid IS NULL OR remote_session_client_id = sqlc.narg('remote_session_client_id')::uuid)
  AND state = 'ready' AND remote_session_client_id IS NOT NULL;

-- name: LockPrincipalBindingForRefresh :one
SELECT * FROM principal_remote_session_bindings
WHERE id = @id AND principal_id = @principal_id AND project_id = @project_id
  AND organization_id = @organization_id AND user_session_issuer_id = @user_session_issuer_id
  AND attached_by_subject_id = @subject_urn AND revoked_at IS NULL
FOR UPDATE;

-- name: LockRemoteSessionGrantForBindingRefresh :one
SELECT sqlc.embed(s), u.display_name AS subject_display_name, u.email AS subject_email
FROM remote_sessions AS s
JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id AND NOT c.deleted
JOIN remote_session_issuers AS ri ON ri.id = c.remote_session_issuer_id AND NOT ri.deleted
JOIN user_session_issuers AS provenance ON provenance.id = s.user_session_issuer_id AND NOT provenance.deleted
JOIN user_session_issuers AS target ON target.id = @user_session_issuer_id AND NOT target.deleted
JOIN projects AS p ON p.id = @project_id AND p.organization_id = @organization_id AND NOT p.deleted
JOIN users AS u ON s.subject_urn = 'user:' || u.id AND u.deleted_at IS NULL
JOIN organization_user_relationships AS membership ON membership.user_id = u.id AND membership.organization_id = p.organization_id AND membership.deleted_at IS NULL
WHERE s.id = @id AND s.remote_session_client_id = @remote_session_client_id
  AND s.subject_urn = @subject_urn AND s.grant_generation = @grant_generation
  AND NOT s.deleted
  AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = p.organization_id)))
  AND (ri.project_id = p.id OR (ri.project_id IS NULL AND (ri.organization_id IS NULL OR ri.organization_id = p.organization_id)))
  AND (provenance.project_id = p.id OR (provenance.project_id IS NULL AND provenance.organization_id = p.organization_id))
  AND (target.project_id = p.id OR (target.project_id IS NULL AND target.organization_id = p.organization_id))
  AND (s.authorization_expires_at IS NULL OR s.authorization_expires_at > now())
  AND (s.access_expires_at IS NULL OR s.access_expires_at > now() OR ((s.refresh_token_encrypted IS NOT NULL OR s.refresh_token_org_encrypted IS NOT NULL) AND (s.refresh_expires_at IS NULL OR s.refresh_expires_at > now())))
  AND (s.session_idle_expires_at IS NULL OR s.session_idle_expires_at > now())
  AND (s.session_expires_at IS NULL OR s.session_expires_at > now())
FOR UPDATE OF s;

-- name: GetHostedRemoteLoginPlacement :one
-- Find the single live registration authorized by this hosted server. This
-- does not consult the registrations linked to the downstream issuer. For a
-- gateway, its issuer and member authorization are checked separately.
SELECT link.id
FROM mcp_server_remote_session_clients AS link
JOIN mcp_servers AS server ON server.id = link.mcp_server_id AND server.project_id = link.project_id
JOIN projects AS project ON project.id = link.project_id AND project.organization_id = link.organization_id
JOIN organization_metadata AS org ON org.id = project.organization_id AND org.disabled_at IS NULL
JOIN remote_session_clients AS client ON client.id = link.remote_session_client_id
JOIN remote_session_issuers AS upstream ON upstream.id = client.remote_session_issuer_id
JOIN user_session_issuers AS issuer ON issuer.id = @user_session_issuer_id::uuid
WHERE link.mcp_server_id = @mcp_server_id::uuid AND link.project_id = @project_id::uuid AND link.organization_id = @organization_id::text
  AND link.remote_session_client_id = @remote_session_client_id::uuid AND NOT link.deleted
  AND NOT server.deleted AND NOT project.deleted AND server.toolset_id IS NOT NULL
  AND server.visibility IN ('public', 'private')
  AND (NOT @direct_server::boolean OR server.user_session_issuer_id = issuer.id)
  AND NOT issuer.deleted AND (issuer.project_id = project.id OR (issuer.project_id IS NULL AND issuer.organization_id = project.organization_id))
  AND NOT client.deleted AND client.credential_owner = 'subject'
  AND (client.project_id = project.id OR (client.project_id IS NULL AND (client.organization_id IS NULL OR client.organization_id = project.organization_id)))
  AND upstream.id = @remote_session_issuer_id::uuid AND NOT upstream.deleted AND (upstream.project_id = project.id OR (upstream.project_id IS NULL AND (upstream.organization_id IS NULL OR upstream.organization_id = project.organization_id)))
  AND NOT EXISTS (
    SELECT 1 FROM mcp_server_remote_session_clients AS other
    WHERE other.mcp_server_id = link.mcp_server_id AND NOT other.deleted AND other.id <> link.id
  );

-- name: LockHostedRemoteLoginPlacement :one
-- Lock the association confirmed under the server lock, refusing a tombstone
-- from a concurrent registration cleanup path that did not lock the server.
SELECT id
FROM mcp_server_remote_session_clients
WHERE id = @id::uuid AND deleted IS FALSE
FOR SHARE;

-- name: LockHostedRemoteLoginUpstreamIssuer :one
-- Keep a live upstream issuer stable through the hosted grant write. Take
-- this before the registration row, in upstream issuer migration order.
SELECT id
FROM remote_session_issuers
WHERE id = @id::uuid AND deleted IS FALSE
FOR SHARE;

-- name: LockTypedRemoteLoginServer :one
-- Match typed-auth writers: project and server before issuer, registration,
-- auth client and association rows. Materializing the project locks it first.
WITH live_project AS MATERIALIZED (
  SELECT id FROM projects
  WHERE id = @project_id::uuid
    AND organization_id = @organization_id::text AND deleted IS FALSE
  FOR SHARE
)
SELECT m.id
FROM mcp_servers AS m
JOIN live_project AS p ON p.id = m.project_id
WHERE m.id = @mcp_server_id::uuid AND m.deleted IS FALSE
FOR SHARE OF m;

-- name: LockTypedRemoteLoginAuthorization :one
-- Keep the exact typed association enabled and live until the callback grant
-- commits. FOR SHARE conflicts with disable, detach and soft-delete updates.
SELECT c.id
FROM mcp_auth_clients AS c
JOIN mcp_server_auth_clients AS link
  ON link.auth_client_id = c.id
 AND link.organization_id = c.organization_id
JOIN mcp_servers AS m
  ON m.id = link.mcp_server_id AND m.project_id = link.project_id
JOIN projects AS p ON p.id = m.project_id
JOIN remote_session_clients AS r ON r.id = c.remote_session_client_id
WHERE c.id = @auth_client_id::uuid
  AND c.organization_id = @organization_id::text
  AND (c.project_id IS NULL OR c.project_id = @project_id::uuid)
  AND c.remote_session_client_id = @remote_session_client_id::uuid
  AND c.client_type IN ('remote_session', 'ema')
  AND r.deleted IS FALSE
  AND c.enabled AND c.deleted IS FALSE
  AND link.mcp_server_id = @mcp_server_id::uuid
  AND link.project_id = @project_id::uuid AND link.deleted IS FALSE
  AND m.deleted IS FALSE
  AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
FOR SHARE OF c, link, m, p, r;

-- name: GetBindingAgentName :one
-- The name of the agent a connection is attached to, for its audit entry.
SELECT name
FROM agents
WHERE id = @id
  AND organization_id = @organization_id;

-- name: HasActiveEMABindingForRefresh :one
-- Resolve tenant ownership from the persisted session's identity issuer, not
-- from a remote client that may be shared globally.
SELECT EXISTS (
  SELECT 1
  FROM remote_session_ema_bindings AS b
  JOIN projects AS p ON p.id = b.project_id AND p.organization_id = b.organization_id
  JOIN user_session_issuers AS u ON u.id = b.user_session_issuer_id
    AND (u.project_id = p.id OR (u.project_id IS NULL AND u.organization_id = p.organization_id))
  WHERE b.remote_session_client_id = @remote_session_client_id
    AND b.user_session_issuer_id = @user_session_issuer_id
    AND b.state IS DISTINCT FROM 'unlinked'
)::boolean;

-- name: CreateRemoteSessionClientFixture :one
-- Test fixture: CreateRemoteSessionClient that also plants a platform-key
-- secret copy as given, bypassing clientsecrets.Secrets.
INSERT INTO remote_session_clients (
    project_id,
    organization_id,
    remote_session_issuer_id,
    client_id,
    client_secret_encrypted,
    client_id_issued_at,
    client_secret_expires_at,
    token_endpoint_auth_method,
    token_endpoint_auth_audience_format,
    scope,
    audience,
    forward_client_name,
    legacy_callback_url,
    json_web_key_set_id,
    identity_provider_connection_id,
    callback_base_url,
    grant_types,
    credential_owner
)
VALUES (
    @project_id,
    @organization_id,
    @remote_session_issuer_id,
    @client_id,
    @client_secret_encrypted,
    @client_id_issued_at,
    @client_secret_expires_at,
    @token_endpoint_auth_method,
    @token_endpoint_auth_audience_format,
    sqlc.narg('scope')::text[],
    @audience,
    @forward_client_name,
    @legacy_callback_url,
    sqlc.narg('json_web_key_set_id'),
    sqlc.narg('identity_provider_connection_id'),
    sqlc.narg('callback_base_url'),
    sqlc.narg('grant_types')::text[],
    -- NULL creates a subject client, so callers that predate credential_owner
    -- need not name it. Allowed values are validated in application code.
    COALESCE(sqlc.narg('credential_owner')::text, 'subject')
)
RETURNING *;

-- name: ListIdentityOfferClients :many
-- The target server's enabled OAuth offers, independent of its downstream issuer.
SELECT c.*
FROM remote_session_clients AS c
JOIN remote_session_issuers AS provider
  ON provider.id = c.remote_session_issuer_id
 AND NOT provider.deleted
 AND (provider.project_id = @project_id::uuid
      OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = @organization_id::text)))
WHERE NOT c.deleted
  AND (c.project_id = @project_id::uuid
       OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND EXISTS (
      SELECT 1
      FROM mcp_server_auth_clients AS offer
      JOIN mcp_servers AS s ON s.id = offer.mcp_server_id AND s.project_id = offer.project_id AND NOT s.deleted
      JOIN projects AS p ON p.id = s.project_id AND p.organization_id = offer.organization_id AND NOT p.deleted
      JOIN mcp_auth_clients AS ac ON ac.id = offer.auth_client_id AND ac.organization_id = offer.organization_id
        AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
      WHERE offer.mcp_server_id = @mcp_server_id::uuid
        AND offer.project_id = @project_id::uuid AND offer.organization_id = @organization_id::text
        AND NOT offer.deleted AND NOT ac.deleted AND ac.enabled
        AND ac.client_type IN ('remote_session', 'service_account') AND ac.remote_session_client_id = c.id
  )
ORDER BY c.id;

-- name: ListOtherIdentityOfferServers :many
-- Explicit replacement may move these offers only with confirmation and write
-- authorization. The caller refuses targets outside its locked project.
SELECT DISTINCT offer.mcp_server_id
FROM mcp_server_auth_clients AS offer
JOIN mcp_servers AS s ON s.id = offer.mcp_server_id AND s.project_id = offer.project_id AND NOT s.deleted
JOIN projects AS p ON p.id = s.project_id AND p.organization_id = offer.organization_id AND NOT p.deleted
JOIN mcp_auth_clients AS ac ON ac.id = offer.auth_client_id AND ac.organization_id = offer.organization_id
  AND (ac.project_id IS NULL OR ac.project_id = offer.project_id)
WHERE offer.organization_id = @organization_id::text AND offer.mcp_server_id <> @mcp_server_id::uuid
  AND NOT offer.deleted AND NOT ac.deleted AND ac.enabled
  AND ac.client_type IN ('remote_session', 'service_account') AND ac.remote_session_client_id = @remote_session_client_id::uuid
ORDER BY offer.mcp_server_id;

-- name: ListIdentityReplacementTargets :many
-- The affected servers in the caller's project. Callers still check read grants.
SELECT s.id, s.toolset_id, s.name, s.slug, p.name AS project_name
FROM mcp_servers AS s
JOIN projects AS p ON p.id = s.project_id AND NOT p.deleted
WHERE p.organization_id = @organization_id::text AND s.project_id = @project_id::uuid
  AND s.id = ANY(@server_ids::uuid[]) AND NOT s.deleted
ORDER BY s.id;
