-- name: CreateUserSessionIssuer :one
INSERT INTO user_session_issuers (
    project_id,
    organization_id,
    slug,
    authn_challenge_mode,
    session_duration,
    client_id_metadata_admission_mode,
    authorization_server_mode,
    use_authentication_host,
    allowed_redirect_hosts,
    session_inactivity_timeout_seconds
)
VALUES (
    @project_id::uuid,
    @organization_id,
    @slug,
    @authn_challenge_mode,
    @session_duration,
    -- Written explicitly rather than left NULL so the resting policy is a
    -- real, readable, operator-changeable value on the row instead of an
    -- absence the application has to interpret. A literal, not a parameter:
    -- the create form carries no admission field, and an operator changes
    -- the mode afterwards through the update endpoint.
    'open',
    COALESCE(sqlc.narg('authorization_server_mode')::text, 'endpoint'),
    COALESCE(sqlc.narg('use_authentication_host')::boolean, false),
    COALESCE(sqlc.narg('allowed_redirect_hosts')::text[], '{}'::text[]),
    -- NULL keeps sessions on the fixed session_duration.
    sqlc.narg('session_inactivity_timeout_seconds')::integer
)
RETURNING *;

-- name: CreateOrganizationUserSessionIssuer :one
INSERT INTO user_session_issuers (
    project_id,
    organization_id,
    slug,
    authn_challenge_mode,
    session_duration,
    client_id_metadata_admission_mode,
    trusted_remote_session_issuer_id,
    trusted_remote_session_client_id,
    allowed_redirect_hosts,
    session_inactivity_timeout_seconds,
    authorization_server_mode,
    use_authentication_host
)
VALUES (
    NULL,
    @organization_id,
    @slug,
    @authn_challenge_mode,
    @session_duration,
    'open',
    sqlc.narg('trusted_remote_session_issuer_id')::uuid,
    sqlc.narg('trusted_remote_session_client_id')::uuid,
    COALESCE(sqlc.narg('allowed_redirect_hosts')::text[], '{}'::text[]),
    sqlc.narg('session_inactivity_timeout_seconds')::integer,
    COALESCE(sqlc.narg('authorization_server_mode')::text, 'endpoint'),
    COALESCE(sqlc.narg('use_authentication_host')::boolean, false)
)
RETURNING *;

-- name: GetUserSessionIssuerByID :one
SELECT *
FROM user_session_issuers
WHERE id = @id
  AND (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND deleted IS FALSE;

-- name: GetSharedUserSessionIssuerByID :one
-- Loads an issuer by id alone for its shared authorization server, served at
-- <origin>/oauth/usi/{id}. That URL carries no project or organization, so
-- the id is the only scope available; callers must confirm the issuer is in
-- 'shared' mode before serving anything for it. The organization is resolved
-- through the owning project for project-level issuers.
SELECT
    sqlc.embed(issuer),
    COALESCE(issuer.organization_id, project.organization_id)::text AS resolved_organization_id
FROM user_session_issuers AS issuer
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @id
  AND issuer.deleted IS FALSE;

-- name: HasWorkloadGrantResourceForIssuer :one
-- Discovery is issuer-scoped and advisory; the token endpoint re-resolves
-- the exact resource and applies its live trust and agent policy. Meta MCP
-- does not carry workload sessions. Private-only and public tunnel servers
-- expose no shared OAuth surface.
SELECT EXISTS (
    SELECT 1
    FROM mcp_servers AS server
    JOIN projects AS project ON project.id = server.project_id
    JOIN mcp_endpoints AS endpoint ON endpoint.mcp_server_id = server.id AND endpoint.project_id = server.project_id
    WHERE server.user_session_issuer_id = @user_session_issuer_id
      AND project.organization_id = @organization_id::text
      AND project.deleted IS FALSE
      AND server.deleted IS FALSE
      AND endpoint.deleted IS FALSE
      AND server.visibility <> 'disabled'
      AND NOT (server.tunneled_mcp_server_id IS NOT NULL AND server.visibility = 'public')
      AND COALESCE(NULLIF(server.network_access_mode, ''), 'public_only') IN ('public_only', 'dual')
) AS available;

-- name: GetProjectUserSessionIssuerByID :one
SELECT *
FROM user_session_issuers
WHERE id = @id
  AND project_id = @project_id::uuid
  AND deleted IS FALSE;

-- name: GetOrganizationUserSessionIssuerByID :one
SELECT *
FROM user_session_issuers
WHERE id = @id
  AND project_id IS NULL
  AND organization_id = @organization_id::text
  AND deleted IS FALSE;

-- name: ListLiveOrganizationUserSessionIssuerIDs :many
-- Live organization-owned issuers, up to limit_value, for callers that only
-- need to know whether there is exactly one.
SELECT id
FROM user_session_issuers
WHERE project_id IS NULL
  AND organization_id = @organization_id::text
  AND deleted IS FALSE
ORDER BY id
LIMIT sqlc.arg('limit_value');

-- name: GetUserSessionIssuerBySlug :one
-- Deliberately NOT widened to the organization tier. Slug uniqueness is
-- indexed per project (user_session_issuers_project_slug_key) and there is no
-- (organization_id, slug) equivalent, so admitting organization-tier rows
-- would make this :one query non-deterministic across duplicate slugs.
-- Organization-tier issuers are addressed by id.
SELECT *
FROM user_session_issuers
WHERE slug = @slug AND project_id = @project_id::uuid AND deleted IS FALSE;

-- name: ListUserSessionIssuersByProjectID :many
SELECT *
FROM user_session_issuers
WHERE (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND deleted IS FALSE
  AND (sqlc.narg('cursor')::uuid IS NULL OR id < sqlc.narg('cursor')::uuid)
ORDER BY id DESC
LIMIT sqlc.arg('limit_value');

-- name: ListOrganizationUserSessionIssuers :many
-- Issuers an organization administers: organization-owned
-- (include_organizational) and project-specific (include_project_specific),
-- each tier gated by its own boolean. A project-specific issuer's tenancy is
-- read through its live project alone, as GetOrganizationManagedUserSessionIssuerByID
-- reads it. project_name is empty for organization-owned issuers.
SELECT
    sqlc.embed(issuer),
    COALESCE(project.name, '')::text AS project_name
FROM user_session_issuers AS issuer
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE (
    (@include_organizational::boolean AND issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (@include_project_specific::boolean AND issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  )
  AND issuer.deleted IS FALSE
  AND (sqlc.narg('cursor')::uuid IS NULL OR issuer.id < sqlc.narg('cursor')::uuid)
ORDER BY issuer.id DESC
LIMIT sqlc.arg('limit_value');

-- name: ListSharedUserSessionIssuersInOrganization :many
-- Every shared-mode issuer an organization owns, at the organization level and
-- in its live projects, for showing which token endpoint an external platform
-- is pointed at. A project-owned issuer's tenancy is read through its project
-- alone, never its own organization_id. A caller selecting a project sees that
-- project's issuers and no other project's. Organization-level issuers first,
-- then by project name and slug, so the list reads the same way every time.
SELECT
    sqlc.embed(user_session_issuers),
    projects.name AS project_name,
    projects.slug AS project_slug
FROM user_session_issuers
LEFT JOIN projects ON projects.id = user_session_issuers.project_id
WHERE (
    (
      user_session_issuers.project_id IS NULL
      AND user_session_issuers.organization_id = @organization_id::text
    )
    OR (
      user_session_issuers.project_id IS NOT NULL
      AND projects.organization_id = @organization_id::text
      AND projects.deleted IS FALSE
      AND (sqlc.narg('project_id')::uuid IS NULL OR user_session_issuers.project_id = sqlc.narg('project_id')::uuid)
    )
  )
  AND user_session_issuers.authorization_server_mode = 'shared'
  AND user_session_issuers.deleted IS FALSE
ORDER BY (user_session_issuers.project_id IS NULL) DESC, projects.name, user_session_issuers.slug, user_session_issuers.id;

-- name: UpdateUserSessionIssuer :one
UPDATE user_session_issuers
SET
    slug = COALESCE(sqlc.narg('slug')::text, slug),
    authn_challenge_mode = COALESCE(sqlc.narg('authn_challenge_mode')::text, authn_challenge_mode),
    session_duration = COALESCE(sqlc.narg('session_duration')::interval, session_duration),
    -- NULL leaves the timeout unchanged and 0 removes it.
    session_inactivity_timeout_seconds = CASE
        WHEN sqlc.narg('session_inactivity_timeout_seconds')::integer IS NULL THEN session_inactivity_timeout_seconds
        WHEN sqlc.narg('session_inactivity_timeout_seconds')::integer = 0 THEN NULL
        ELSE sqlc.narg('session_inactivity_timeout_seconds')::integer
    END,
    -- Omitting the mode keeps the stored value, NULL included. Rows created
    -- before the insert above wrote a mode explicitly stay NULL until a
    -- backfill converges them, and nothing here needs to care: the API
    -- reports the resolved effective mode either way.
    client_id_metadata_admission_mode = COALESCE(sqlc.narg('client_id_metadata_admission_mode')::text, client_id_metadata_admission_mode),
    allowed_redirect_hosts = COALESCE(sqlc.narg('allowed_redirect_hosts')::text[], allowed_redirect_hosts),
    -- Omitting it keeps the stored value, NULL included; NULL resolves to
    -- enabled in application code (dcr.ResolveMode). An explicit 'enabled'
    -- cannot be reset to NULL here, so a future change to what NULL resolves
    -- to would not reach rows an operator set to 'enabled'.
    dynamic_client_registration_admission_mode = COALESCE(sqlc.narg('dynamic_client_registration_admission_mode')::text, dynamic_client_registration_admission_mode),
    updated_at = clock_timestamp()
WHERE id = @id
  AND project_id = @project_id::uuid
  AND deleted IS FALSE
RETURNING *;

-- name: LockUserSessionIssuerRedirectHosts :one
-- Reads an issuer's redirect host policy inside a management write that
-- stores client redirect URIs. FOR SHARE conflicts with the row lock every
-- issuer UPDATE takes, so a policy change either commits before this read or
-- waits for the client write to commit, and the stored URIs always passed the
-- policy in force when they were written. The owner must still be the one the
-- caller was authorized against: an issuer moved to another owner meanwhile
-- yields no row, so the write is refused instead of landing under the new
-- owner.
SELECT allowed_redirect_hosts
FROM user_session_issuers
WHERE id = @id
  AND project_id IS NOT DISTINCT FROM sqlc.narg('project_id')::uuid
  AND organization_id IS NOT DISTINCT FROM sqlc.narg('organization_id')::text
  AND deleted IS FALSE
FOR SHARE;

-- name: LockUserSessionIssuerRedirectHostsForIssuance :one
-- Reads an issuer's redirect host policy in a transaction that issues a
-- sign-in artifact for a callback: the consent approval that precedes an
-- authorization code, and the exchange that redeems one. FOR SHARE conflicts
-- with the row lock every issuer UPDATE takes, so a host removed before this
-- read is seen here, and a removal that starts later waits for the
-- transaction to commit. Taken before any other row lock in the transaction,
-- matching the issuer-first lock order of issuer migrations.
SELECT allowed_redirect_hosts
FROM user_session_issuers
WHERE id = @id
  AND (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND deleted IS FALSE
FOR SHARE;

-- name: UpdateOrganizationUserSessionIssuer :one
UPDATE user_session_issuers
SET
    slug = COALESCE(sqlc.narg('slug')::text, slug),
    authn_challenge_mode = COALESCE(sqlc.narg('authn_challenge_mode')::text, authn_challenge_mode),
    session_duration = COALESCE(sqlc.narg('session_duration')::interval, session_duration),
    -- NULL leaves the timeout unchanged and 0 removes it.
    session_inactivity_timeout_seconds = CASE
        WHEN sqlc.narg('session_inactivity_timeout_seconds')::integer IS NULL THEN session_inactivity_timeout_seconds
        WHEN sqlc.narg('session_inactivity_timeout_seconds')::integer = 0 THEN NULL
        ELSE sqlc.narg('session_inactivity_timeout_seconds')::integer
    END,
    client_id_metadata_admission_mode = COALESCE(sqlc.narg('client_id_metadata_admission_mode')::text, client_id_metadata_admission_mode),
    allowed_redirect_hosts = COALESCE(sqlc.narg('allowed_redirect_hosts')::text[], allowed_redirect_hosts),
    -- Omitting it keeps the stored value, NULL included; NULL resolves to
    -- enabled in application code (dcr.ResolveMode). An explicit 'enabled'
    -- cannot be reset to NULL here, so a future change to what NULL resolves
    -- to would not reach rows an operator set to 'enabled'.
    dynamic_client_registration_admission_mode = COALESCE(sqlc.narg('dynamic_client_registration_admission_mode')::text, dynamic_client_registration_admission_mode),
    trusted_remote_session_issuer_id = CASE
        WHEN sqlc.narg('trusted_remote_session_issuer_id')::text IS NULL THEN trusted_remote_session_issuer_id
        WHEN BTRIM(sqlc.narg('trusted_remote_session_issuer_id')::text) = '' THEN NULL
        ELSE sqlc.narg('trusted_remote_session_issuer_id')::text::uuid
    END,
    trusted_remote_session_client_id = CASE
        WHEN sqlc.narg('trusted_remote_session_client_id')::text IS NULL THEN trusted_remote_session_client_id
        WHEN BTRIM(sqlc.narg('trusted_remote_session_client_id')::text) = '' THEN NULL
        ELSE sqlc.narg('trusted_remote_session_client_id')::text::uuid
    END,
    updated_at = clock_timestamp()
WHERE id = @id
  AND project_id IS NULL
  AND organization_id = @organization_id::text
  AND deleted IS FALSE
RETURNING *;

-- name: LockUserSessionIssuerForOwnerBinding :exec
-- Serialize deletion against writers that attach an existing issuer to a
-- toolset. Row locks continue to serialize the MCP-server attachment paths.
SELECT pg_advisory_xact_lock(hashtextextended((@user_session_issuer_id::uuid)::text, 1));

-- name: LockUserSessionIssuer :one
-- Lock a live issuer row before checking for active owners. Attach flows
-- that reference a pre-existing issuer (meta MCP create/update) hold this
-- same row lock while writing their reference, so acquiring it first
-- guarantees the follow-up ownership statements read a snapshot that
-- includes any reference committed by a concurrent attach.
--
-- FOR NO KEY UPDATE conflicts with upstream callback publication's issuer
-- FOR SHARE. It stays compatible with the KEY SHARE used by CreateUserSession
-- and by foreign-key checks, including when a writer holds a registration.
SELECT id
FROM user_session_issuers
WHERE id = @id
  AND project_id = @project_id::uuid
  AND deleted IS FALSE
FOR NO KEY UPDATE;

-- name: LockOrganizationUserSessionIssuer :one
SELECT *
FROM user_session_issuers
WHERE id = @id
  AND project_id IS NULL
  AND organization_id = @organization_id::text
  AND deleted IS FALSE
FOR NO KEY UPDATE;

-- name: LockLiveUserSessionIssuerForChildWrite :one
-- First lock for a transaction that writes issuer children after locking
-- other rows, such as refresh rotation (old session row, then new session) or
-- agent admission (principal bindings, then session). Issuer migration holds
-- the issuer FOR UPDATE and then locks those same child rows, so a child write
-- that reached the issuer's foreign key only after taking its own row locks
-- would deadlock with it. Taking the key-share lock up front puts both sides
-- in issuer-first order, and the liveness predicate is re-evaluated once the
-- migration commits, so a retired issuer yields no rows. FOR KEY SHARE is the
-- mode the foreign key takes anyway: it does not conflict with the FOR NO KEY
-- UPDATE that issuer deletion holds, which keeps deletion's own cascade the
-- one that sweeps a write that raced it.
SELECT id
FROM user_session_issuers
WHERE id = @id
  AND (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND deleted IS FALSE
FOR KEY SHARE;

-- name: GetOrganizationManagedUserSessionIssuerByID :one
-- Organization administration spans organization-owned issuers and every
-- project-owned issuer whose project belongs to the organization.
SELECT issuer.*
FROM user_session_issuers AS issuer
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @id
  AND issuer.deleted IS FALSE
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  );

-- name: GetOrganizationManagedUserSessionIssuerWithProjectByID :one
-- GetOrganizationManagedUserSessionIssuerByID with the owning project's name,
-- empty for organization-owned issuers, for showing the issuer.
SELECT
    sqlc.embed(issuer),
    COALESCE(project.name, '')::text AS project_name
FROM user_session_issuers AS issuer
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @id
  AND issuer.deleted IS FALSE
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  );

-- name: ListOrganizationUserSessionIssuerRedirectClients :many
-- Read callback registrations for a visible issuer without selecting OAuth credentials.
SELECT client.id, client.client_id, client.project_id, client.client_name, client.redirect_uris,
       (client.client_id_metadata_uri IS NOT NULL)::boolean AS is_cimd
FROM user_session_clients AS client
JOIN user_session_issuers AS issuer ON issuer.id = client.user_session_issuer_id
LEFT JOIN projects AS issuer_project ON issuer_project.id = issuer.project_id
LEFT JOIN projects AS client_project ON client_project.id = client.project_id
WHERE issuer.id = @user_session_issuer_id::uuid
  AND issuer.deleted IS FALSE
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer_project.organization_id = @organization_id::text AND issuer_project.deleted IS FALSE)
  )
  AND client.deleted IS FALSE
  AND cardinality(client.redirect_uris) > 0
  AND (client.organization_id IS NULL OR client.organization_id = @organization_id::text)
  AND (
    client.project_id IS NULL
    OR (
      client_project.organization_id = @organization_id::text
      AND client_project.deleted IS FALSE
      AND (issuer.project_id IS NULL OR issuer.project_id = client.project_id)
    )
  )
ORDER BY client.id;

-- name: ListOrganizationManagedUserSessionIssuerMCPServers :many
-- The live MCP servers and meta MCP servers attached to an issuer, each read
-- through its own live project in the organization. A hosted toolset is listed
-- as its canonical MCP server. Pages by id across both kinds.
SELECT
    attachment.kind,
    attachment.id,
    attachment.name,
    attachment.slug,
    attachment.project_id,
    attachment.project_name
FROM (
    SELECT
        'mcp_server'::text AS kind,
        server.id,
        COALESCE(server.name, server.slug, server.id::text)::text AS name,
        COALESCE(server.slug, '')::text AS slug,
        project.id AS project_id,
        project.name AS project_name
    FROM mcp_servers AS server
    JOIN projects AS project ON project.id = server.project_id
    WHERE server.user_session_issuer_id = @user_session_issuer_id::uuid
      AND server.deleted IS FALSE
      AND project.organization_id = @organization_id::text
      AND project.deleted IS FALSE
    UNION ALL
    SELECT
        'meta_mcp_server'::text,
        meta_server.id,
        meta_server.name,
        ''::text,
        project.id,
        project.name
    FROM meta_mcp_servers AS meta_server
    JOIN projects AS project ON project.id = meta_server.project_id
    WHERE meta_server.user_session_issuer_id = @user_session_issuer_id::uuid
      AND meta_server.deleted IS FALSE
      AND project.organization_id = @organization_id::text
      AND project.deleted IS FALSE
) AS attachment
WHERE sqlc.narg('cursor')::uuid IS NULL OR attachment.id < sqlc.narg('cursor')::uuid
ORDER BY attachment.id DESC
LIMIT sqlc.arg('limit_value');

-- name: ListUserSessionIssuerServerRemoteSessionClients :many
-- The remote session clients associated with each live MCP server that uses
-- an issuer in the organization, with the authorization server each client
-- belongs to. A server uses the issuer when it is attached directly or is a
-- member of a live gateway attached to it.
SELECT
    server.id AS mcp_server_id,
    COALESCE(server.name, server.slug, server.id::text)::text AS mcp_server_name,
    project.id AS project_id,
    project.name AS project_name,
    client.id,
    client.client_id,
    remote_issuer.id AS remote_session_issuer_id,
    COALESCE(remote_issuer.name, remote_issuer.slug)::text AS remote_session_issuer_name,
    remote_issuer.issuer AS remote_session_issuer_url
FROM mcp_servers AS server
JOIN projects AS project ON project.id = server.project_id
JOIN mcp_server_remote_session_clients AS association
    ON association.mcp_server_id = server.id
   AND association.project_id = server.project_id
JOIN remote_session_clients AS client ON client.id = association.remote_session_client_id
JOIN remote_session_issuers AS remote_issuer ON remote_issuer.id = client.remote_session_issuer_id
WHERE (server.user_session_issuer_id = @user_session_issuer_id::uuid
    OR EXISTS (
      SELECT 1
      FROM meta_mcp_server_members AS member
      JOIN meta_mcp_servers AS gateway ON gateway.id = member.meta_mcp_server_id
      WHERE member.mcp_server_id = server.id
        AND member.deleted IS FALSE
        AND gateway.deleted IS FALSE
        AND gateway.organization_id = @organization_id::text
        AND gateway.user_session_issuer_id = @user_session_issuer_id::uuid
    ))
  AND server.deleted IS FALSE
  AND project.organization_id = @organization_id::text
  AND project.deleted IS FALSE
  AND association.deleted IS FALSE
  AND client.deleted IS FALSE
  AND remote_issuer.deleted IS FALSE
ORDER BY server.id, client.id;

-- name: CountOrganizationManagedUserSessionIssuerMCPServers :one
-- How many servers ListOrganizationManagedUserSessionIssuerMCPServers lists,
-- by the same rules.
SELECT (
    (
        SELECT COUNT(*)
        FROM mcp_servers AS server
        JOIN projects AS project ON project.id = server.project_id
        WHERE server.user_session_issuer_id = @user_session_issuer_id::uuid
          AND server.deleted IS FALSE
          AND project.organization_id = @organization_id::text
          AND project.deleted IS FALSE
    ) + (
        SELECT COUNT(*)
        FROM meta_mcp_servers AS meta_server
        JOIN projects AS project ON project.id = meta_server.project_id
        WHERE meta_server.user_session_issuer_id = @user_session_issuer_id::uuid
          AND meta_server.deleted IS FALSE
          AND project.organization_id = @organization_id::text
          AND project.deleted IS FALSE
    )
)::int AS server_count;

-- name: SetOrganizationManagedUserSessionIssuerAuthenticationHost :one
-- Moves an issuer onto or off the authentication host, with the issuer URL
-- its shared authorization server is pinned to there. NULL leaves it
-- unpinned.
UPDATE user_session_issuers AS issuer
SET use_authentication_host = @use_authentication_host,
    pinned_issuer_url = sqlc.narg('pinned_issuer_url'),
    updated_at = clock_timestamp()
WHERE issuer.id = @id
  AND issuer.deleted IS FALSE
  AND (
    issuer.organization_id = @organization_id::text
    OR EXISTS (
      SELECT 1 FROM projects AS project
      WHERE project.id = issuer.project_id
        AND project.organization_id = @organization_id::text
        AND project.deleted IS FALSE
    )
  )
RETURNING issuer.*;

-- name: CountUserSessionIssuerSharedAuthorizationServerRefreshableSessions :one
-- Live interactive sessions a shared authorization server minted, which
-- always records the resource (per-endpoint sessions leave it NULL), that can
-- still refresh. Workload, ID-JAG and dashboard sessions never refresh.
SELECT COUNT(*)::int
FROM user_sessions AS session
WHERE session.user_session_issuer_id = @user_session_issuer_id
  AND session.deleted IS FALSE
  AND session.resource IS NOT NULL
  AND session.subject_urn NOT LIKE 'workload:%'
  AND session.refresh_token_hash IS NOT NULL
  AND session.refresh_token_hash NOT LIKE 'id-jag:%'
  AND session.refresh_token_hash NOT LIKE 'dashboard-mint%'
  AND session.refresh_expires_at > now();

-- name: SetOrganizationManagedUserSessionIssuerAuthorizationServerMode :one
-- Switches an issuer between per-endpoint and shared authorization servers.
-- A pinned issuer URL is kept: it pins nothing outside shared mode.
UPDATE user_session_issuers AS issuer
SET authorization_server_mode = @authorization_server_mode,
    updated_at = clock_timestamp()
WHERE issuer.id = @id
  AND issuer.deleted IS FALSE
  AND (
    issuer.organization_id = @organization_id::text
    OR EXISTS (
      SELECT 1 FROM projects AS project
      WHERE project.id = issuer.project_id
        AND project.organization_id = @organization_id::text
        AND project.deleted IS FALSE
    )
  )
RETURNING issuer.*;

-- name: GetOrganizationManagedUserSessionIssuerByIDForUpdate :one
SELECT issuer.*
FROM user_session_issuers AS issuer
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @id
  AND issuer.deleted IS FALSE
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  )
FOR UPDATE OF issuer;

-- name: NormalizeLegacyProjectUserSessionIssuerOrganization :one
-- Older project-owned issuers may predate organization_id on the issuer row.
-- The owning project remains authoritative for their tenant.
UPDATE user_session_issuers AS issuer
SET organization_id = @organization_id::text,
    updated_at = clock_timestamp()
FROM projects AS project
WHERE issuer.id = @id
  AND issuer.project_id = project.id
  AND issuer.deleted IS FALSE
  AND project.organization_id = @organization_id::text
  AND project.deleted IS FALSE
RETURNING issuer.*;

-- name: CountUserSessionIssuerIncompatibleProjectReferences :one
-- Narrowing to a project is safe only when every project-scoped consumer is
-- already in that project. Compatibility attachment parents are not consumers.
WITH scoped_issuer AS (
  SELECT issuer.id
  FROM user_session_issuers AS issuer
  LEFT JOIN projects AS project ON project.id = issuer.project_id
  WHERE issuer.id = sqlc.arg('user_session_issuer_id')::uuid
    AND issuer.deleted IS FALSE
    AND (
      (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
      OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
    )
)
SELECT COUNT(*)::int
FROM (
  SELECT client.id
  FROM user_session_clients AS client
  JOIN scoped_issuer ON scoped_issuer.id = client.user_session_issuer_id
  WHERE client.user_session_issuer_id = sqlc.arg('user_session_issuer_id')::uuid
    AND client.deleted IS FALSE
    AND client.project_id IS NOT NULL
    AND client.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT session.id
  FROM user_sessions AS session
  JOIN scoped_issuer ON scoped_issuer.id = session.user_session_issuer_id
  WHERE session.user_session_issuer_id = sqlc.arg('user_session_issuer_id')::uuid
    AND session.deleted IS FALSE
    AND session.project_id IS NOT NULL
    AND session.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT consent.id
  FROM user_session_consents AS consent
  JOIN user_session_clients AS client ON client.id = consent.user_session_client_id
  JOIN scoped_issuer ON scoped_issuer.id = client.user_session_issuer_id
  WHERE client.user_session_issuer_id = sqlc.arg('user_session_issuer_id')::uuid
    AND consent.deleted IS FALSE
    AND consent.project_id IS NOT NULL
    AND consent.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT cimd.id
  FROM user_session_issuer_cimd_clients AS cimd
  JOIN scoped_issuer ON scoped_issuer.id = cimd.user_session_issuer_id
  WHERE cimd.user_session_issuer_id = sqlc.arg('user_session_issuer_id')::uuid
    AND cimd.deleted IS FALSE
    AND cimd.project_id IS NOT NULL
    AND cimd.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT server.id
  FROM mcp_servers AS server
  JOIN projects AS project ON project.id = server.project_id
  WHERE server.user_session_issuer_id = @user_session_issuer_id
    AND server.deleted IS FALSE
    AND project.organization_id = @organization_id::text
    AND server.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT meta.id
  FROM meta_mcp_servers AS meta
  WHERE meta.user_session_issuer_id = @user_session_issuer_id
    AND meta.deleted IS FALSE
    AND meta.organization_id = @organization_id::text
    AND meta.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT registration.id
  FROM platform_mcp_catalog_registrations AS registration
  WHERE registration.user_session_issuer_id = @user_session_issuer_id
    AND registration.deleted IS FALSE
    AND registration.organization_id = @organization_id::text
    AND registration.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT binding.id
  FROM principal_remote_session_bindings AS binding
  WHERE binding.user_session_issuer_id = @user_session_issuer_id
    AND binding.organization_id = @organization_id::text
    AND binding.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT binding.id
  FROM remote_session_ema_bindings AS binding
  WHERE binding.user_session_issuer_id = @user_session_issuer_id
    AND binding.organization_id = @organization_id::text
    AND binding.project_id <> @target_project_id::uuid

  UNION ALL

  SELECT session.id
  FROM remote_sessions AS session
  JOIN scoped_issuer ON scoped_issuer.id = session.user_session_issuer_id
  JOIN remote_session_clients AS registration ON registration.id = session.remote_session_client_id AND NOT registration.deleted
  JOIN remote_session_issuers AS provider ON provider.id = registration.remote_session_issuer_id AND NOT provider.deleted
  WHERE NOT session.deleted
    AND (session.organization_id IS NULL OR session.organization_id = @organization_id::text)
    AND (
      (registration.project_id = @target_project_id::uuid OR (registration.project_id IS NULL AND (registration.organization_id IS NULL OR registration.organization_id = @organization_id::text))) IS NOT TRUE
      OR (provider.project_id = @target_project_id::uuid OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = @organization_id::text))) IS NOT TRUE
    )
) AS incompatible;

-- name: SetOrganizationManagedUserSessionIssuerProject :one
UPDATE user_session_issuers AS issuer
SET project_id = sqlc.narg('project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
WHERE issuer.id = @id
  AND issuer.deleted IS FALSE
  AND (
    issuer.organization_id = @organization_id::text
    OR EXISTS (
      SELECT 1 FROM projects AS project
      WHERE project.id = issuer.project_id
        AND project.organization_id = @organization_id::text
        AND project.deleted IS FALSE
    )
  )
RETURNING issuer.*;

-- name: RetierUserSessionClients :execrows
UPDATE user_session_clients AS client
SET project_id = sqlc.narg('project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
WHERE client.user_session_issuer_id = @user_session_issuer_id
  AND EXISTS (
    SELECT 1
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id = @user_session_issuer_id
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: RetierUserSessions :execrows
UPDATE user_sessions AS session
SET project_id = sqlc.narg('project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
WHERE session.user_session_issuer_id = @user_session_issuer_id
  AND EXISTS (
    SELECT 1
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id = @user_session_issuer_id
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: RetierUserSessionConsents :execrows
UPDATE user_session_consents AS consent
SET project_id = sqlc.narg('project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
FROM user_session_clients AS client
WHERE consent.user_session_client_id = client.id
  AND client.user_session_issuer_id = @user_session_issuer_id
  AND EXISTS (
    SELECT 1
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id = @user_session_issuer_id
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: RetierUserSessionIssuerCimdClients :execrows
UPDATE user_session_issuer_cimd_clients AS cimd
SET project_id = sqlc.narg('project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
WHERE cimd.user_session_issuer_id = @user_session_issuer_id
  AND EXISTS (
    SELECT 1
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id = @user_session_issuer_id
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: LockUserSessionIssuerClientsForMigration :exec
-- Locking an issuer row serializes direct child writes through PostgreSQL's
-- foreign-key key-share lock. Consents hang off clients instead, so lock the
-- source clients too before taking an authoritative migration preflight.
SELECT client.id
FROM user_session_clients AS client
WHERE client.user_session_issuer_id = @user_session_issuer_id
FOR UPDATE;

-- name: CountUserSessionIssuerSessionsForMigration :one
SELECT COUNT(*)::int
FROM user_sessions AS session
JOIN user_session_issuers AS issuer ON issuer.id = session.user_session_issuer_id
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @user_session_issuer_id
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  )
  AND session.deleted IS FALSE;

-- name: CountUserSessionIssuerClientsForMigration :one
SELECT COUNT(*)::int
FROM user_session_clients AS client
JOIN user_session_issuers AS issuer ON issuer.id = client.user_session_issuer_id
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @user_session_issuer_id
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  )
  AND client.deleted IS FALSE;

-- name: CountUserSessionIssuerConsentsForMigration :one
SELECT COUNT(*)::int
FROM user_session_consents AS consent
JOIN user_session_clients AS client ON client.id = consent.user_session_client_id
JOIN user_session_issuers AS issuer ON issuer.id = client.user_session_issuer_id
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @user_session_issuer_id
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  )
  AND consent.deleted IS FALSE;

-- name: CountUserSessionIssuerCimdClientsForMigration :one
SELECT COUNT(*)::int
FROM user_session_issuer_cimd_clients AS cimd
JOIN user_session_issuers AS issuer ON issuer.id = cimd.user_session_issuer_id
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @user_session_issuer_id
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  )
  AND cimd.deleted IS FALSE;

-- name: CountUserSessionIssuerRemoteSessionsForMigration :one
SELECT COUNT(*)::int
FROM remote_sessions AS session
JOIN user_session_issuers AS issuer ON issuer.id = session.user_session_issuer_id
LEFT JOIN projects AS project ON project.id = issuer.project_id
WHERE issuer.id = @user_session_issuer_id
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
  )
  AND session.deleted IS FALSE;

-- name: ListUserSessionIssuerDuplicateClients :many
-- Lists each live source client whose client_id the target issuer also holds.
-- A duplicate blocks consolidation unless ListMergeableClientPairs pairs it
-- with the target's row, so that query alone decides which duplicates merge.
SELECT source.id AS source_client_id, source.client_id
FROM user_session_clients AS source
JOIN user_session_clients AS target
  ON target.user_session_issuer_id = @target_issuer_id
 AND target.client_id = source.client_id
 AND target.deleted IS FALSE
WHERE source.user_session_issuer_id = @source_issuer_id
  AND source.deleted IS FALSE
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  )
ORDER BY source.client_id;

-- Merging a source client into the target issuer's client for the same
-- client_id. ListMergeableClientPairs decides which clients merge; the steps
-- after it each take one pair and run in order, each seeing the previous
-- step's writes.

-- name: ListMergeableClientPairs :many
-- Pairs each live source client with the target issuer's live client for the
-- same client_id when both rows describe one client:
--
--   - Both were resolved from the same Client ID Metadata Document. Their
--     sessions and consents move onto the target's row.
--   - Both were registered through dynamic client registration, which mints
--     a random client_id, so a shared one means a single registration was
--     copied onto both issuers. The source copy merges only while nothing
--     uses it: no live session, no live consent, and no assistant binding.
--     Its secret hash differs from the target's only by its bcrypt salt, but
--     that cannot be verified, so a copy something signs in through blocks.
--   - Both are the dashboard's built-in Inspect client, which Speakeasy
--     registers on each issuer under one fixed client_id. No registration
--     path lets anyone else choose that client_id (DCR and operator-created
--     clients get a minted one, and a CIMD client_id is its metadata URL), so
--     both rows are the same first-party public client and the source copy
--     always merges: its sessions and consents move onto the target's row.
--
-- A source client an issuance selection profile pins to the source issuer is
-- left out: the profile's foreign key keeps it on that issuer.
SELECT source.id AS source_client_id, target.id AS target_client_id, source.client_id
FROM user_session_clients AS source
JOIN user_session_clients AS target
  ON target.user_session_issuer_id = @target_issuer_id
 AND target.client_id = source.client_id
 AND target.deleted IS FALSE
WHERE source.user_session_issuer_id = @source_issuer_id
  AND source.deleted IS FALSE
  AND (
    (source.client_id_metadata_uri IS NOT NULL AND target.client_id_metadata_uri IS NOT NULL)
    OR (
      source.client_id = @dashboard_inspect_client_id::text
      AND source.client_id_metadata_uri IS NULL
      AND target.client_id_metadata_uri IS NULL
      AND source.client_secret_hash IS NULL
      AND target.client_secret_hash IS NULL
      AND source.assistant_runtime_id IS NULL
      AND source.assistant_trigger_workload_binding_id IS NULL
      AND target.assistant_runtime_id IS NULL
      AND target.assistant_trigger_workload_binding_id IS NULL
    )
    OR (
      source.client_id_metadata_uri IS NULL
      AND target.client_id_metadata_uri IS NULL
      AND source.assistant_runtime_id IS NULL
      AND source.assistant_trigger_workload_binding_id IS NULL
      AND target.assistant_runtime_id IS NULL
      AND target.assistant_trigger_workload_binding_id IS NULL
      AND NOT EXISTS (
        SELECT 1
        FROM user_sessions AS session
        WHERE session.user_session_client_id = source.id
          AND session.deleted IS FALSE
      )
      AND NOT EXISTS (
        SELECT 1
        FROM user_session_consents AS consent
        WHERE consent.user_session_client_id = source.id
          AND consent.deleted IS FALSE
      )
    )
  )
  AND NOT EXISTS (
    SELECT 1
    FROM issuance_selection_profiles AS profile
    WHERE profile.user_session_issuer_id = source.user_session_issuer_id
      AND profile.user_session_client_id = source.id
      AND profile.deleted IS FALSE
  )
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  )
ORDER BY source.client_id;

-- name: MoveDuplicateConsentResourcesToClient :execrows
-- Where the same subject approved the same upstream set through both clients,
-- approval evidence for resources only the source consent covers moves onto
-- the target consent.
UPDATE user_session_consent_resources AS resource
SET user_session_consent_id = target_consent.id,
    updated_at = clock_timestamp()
FROM user_session_consents AS source_consent
JOIN user_session_consents AS target_consent
  ON target_consent.user_session_client_id = @target_client_id
 AND target_consent.subject_urn = source_consent.subject_urn
 AND target_consent.remote_set_hash = source_consent.remote_set_hash
 AND target_consent.deleted IS FALSE
WHERE source_consent.user_session_client_id = @source_client_id
  AND source_consent.deleted IS FALSE
  AND resource.user_session_consent_id = source_consent.id
  AND resource.deleted IS FALSE
  AND NOT EXISTS (
    SELECT 1
    FROM user_session_consent_resources AS existing
    WHERE existing.user_session_consent_id = target_consent.id
      AND existing.resource = resource.resource
      AND existing.deleted IS FALSE
  );

-- name: RetireDuplicateConsentResources :execrows
-- Evidence still on a source consent the target duplicates covers resources
-- the target consent already holds, so it is retired with the consent.
UPDATE user_session_consent_resources AS resource
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
FROM user_session_consents AS source_consent
JOIN user_session_consents AS target_consent
  ON target_consent.user_session_client_id = @target_client_id
 AND target_consent.subject_urn = source_consent.subject_urn
 AND target_consent.remote_set_hash = source_consent.remote_set_hash
 AND target_consent.deleted IS FALSE
WHERE source_consent.user_session_client_id = @source_client_id
  AND source_consent.deleted IS FALSE
  AND resource.user_session_consent_id = source_consent.id
  AND resource.deleted IS FALSE;

-- name: RetireDuplicateConsents :execrows
-- The target consent is authoritative for a subject and upstream set it
-- already covers.
UPDATE user_session_consents AS source_consent
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE source_consent.user_session_client_id = @source_client_id
  AND source_consent.deleted IS FALSE
  AND EXISTS (
    SELECT 1
    FROM user_session_consents AS target_consent
    WHERE target_consent.user_session_client_id = @target_client_id
      AND target_consent.subject_urn = source_consent.subject_urn
      AND target_consent.remote_set_hash = source_consent.remote_set_hash
      AND target_consent.deleted IS FALSE
  );

-- name: RepointConsentsToClient :execrows
-- Remaining source consents move to the target client with its tenancy.
UPDATE user_session_consents AS consent
SET user_session_client_id = target.id,
    project_id = target.project_id,
    organization_id = target.organization_id,
    updated_at = clock_timestamp()
FROM user_session_clients AS target
WHERE target.id = @target_client_id
  AND target.deleted IS FALSE
  AND consent.user_session_client_id = @source_client_id
  AND consent.deleted IS FALSE;

-- name: RepointSessionsToClient :execrows
-- Sessions keep their refresh tokens; only the client they belong to changes.
-- Their issuer and tenancy move with the rest of the source sessions.
UPDATE user_sessions AS session
SET user_session_client_id = @target_client_id::uuid,
    updated_at = clock_timestamp()
WHERE session.user_session_client_id = @source_client_id::uuid
  AND session.deleted IS FALSE;

-- name: RetireMergedUserSessionClient :execrows
UPDATE user_session_clients AS client
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE client.id = @source_client_id
  AND client.deleted IS FALSE;

-- name: CountUserSessionIssuerPrincipalBindingConflicts :one
-- An agent attached to the same client on both issuers blocks the merge only
-- when the two attachments use different logins: merging would silently swap
-- the agent's credential. On the same login the target's attachment is kept.
SELECT COUNT(*)::int
FROM principal_remote_session_bindings AS source
JOIN principal_remote_session_bindings AS target
  ON target.project_id = source.project_id
 AND target.principal_id = source.principal_id
 AND target.remote_session_client_id = source.remote_session_client_id
 AND target.remote_session_id <> source.remote_session_id
 AND target.user_session_issuer_id = @target_issuer_id
 AND target.revoked_at IS NULL
WHERE source.user_session_issuer_id = @source_issuer_id
  AND source.organization_id = @organization_id::text
  AND source.revoked_at IS NULL
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: CountUserSessionIssuerEMABindingConflicts :one
SELECT COUNT(*)::int
FROM remote_session_ema_bindings AS source
JOIN remote_session_ema_bindings AS target
  ON target.project_id = source.project_id
 AND target.remote_session_issuer_id = source.remote_session_issuer_id
 AND target.resource = source.resource
 AND target.user_session_issuer_id = @target_issuer_id
WHERE source.user_session_issuer_id = @source_issuer_id
  AND source.organization_id = @organization_id::text
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: UpdateUserSessionClientsToIssuer :execrows
UPDATE user_session_clients AS client
SET user_session_issuer_id = @target_issuer_id,
    project_id = sqlc.narg('target_project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
WHERE client.user_session_issuer_id = @source_issuer_id
  AND client.deleted IS FALSE
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: UpdateUserSessionsToIssuer :many
UPDATE user_sessions AS session
SET user_session_issuer_id = @target_issuer_id,
    project_id = sqlc.narg('target_project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
WHERE session.user_session_issuer_id = @source_issuer_id
  AND session.deleted IS FALSE
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  )
RETURNING COALESCE(session.credential_id, session.id)::uuid AS credential_id;

-- name: UpdateUserSessionConsentsToIssuerScope :execrows
UPDATE user_session_consents AS consent
SET project_id = sqlc.narg('target_project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
FROM user_session_clients AS client
WHERE consent.user_session_client_id = client.id
  AND client.user_session_issuer_id = @source_issuer_id
  AND consent.deleted IS FALSE
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: MergeDuplicateUserSessionIssuerCimdClients :execrows
UPDATE user_session_issuer_cimd_clients AS source
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE source.user_session_issuer_id = @source_issuer_id
  AND source.deleted IS FALSE
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  )
  AND EXISTS (
    SELECT 1
    FROM user_session_issuer_cimd_clients AS target
    WHERE target.user_session_issuer_id = @target_issuer_id
      AND target.client_id_metadata_uri = source.client_id_metadata_uri
      AND target.deleted IS FALSE
  );

-- name: UpdateUserSessionIssuerCimdClientsToIssuer :execrows
UPDATE user_session_issuer_cimd_clients AS cimd
SET user_session_issuer_id = @target_issuer_id,
    project_id = sqlc.narg('target_project_id')::uuid,
    organization_id = @organization_id::text,
    updated_at = clock_timestamp()
WHERE cimd.user_session_issuer_id = @source_issuer_id
  AND cimd.deleted IS FALSE
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: UpdateRemoteSessionsToUserSessionIssuer :execrows
UPDATE remote_sessions AS session
SET user_session_issuer_id = @target_issuer_id,
    updated_at = clock_timestamp()
WHERE session.user_session_issuer_id = @source_issuer_id
  AND session.deleted IS FALSE
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: ListPrincipalRemoteSessionBindingRekeys :many
-- The migration transaction has locked both issuers and already moved session
-- provenance. A duplicate attachment to the same login is left for source
-- issuer cleanup. Do not infer rekey eligibility from a junction row.
-- Keep the exact row even if its grant was reauthorized in place. Attachment
-- generation records the attach event; the current session generation is
-- locked here, as the exact session must not be revoked during the rekey.
SELECT binding.id
FROM principal_remote_session_bindings AS binding
JOIN projects AS project ON project.id = binding.project_id AND project.organization_id = binding.organization_id AND NOT project.deleted
JOIN agents AS a ON a.id = binding.principal_id AND a.organization_id = binding.organization_id AND NOT a.deleted
  AND a.revoked_at IS NULL AND a.suspended_at IS NULL AND a.owner_reassignment_required_at IS NULL
JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
JOIN organization_user_relationships AS owner_membership ON owner_membership.user_id = owner.id
  AND owner_membership.organization_id = a.organization_id AND owner_membership.deleted_at IS NULL
JOIN remote_sessions AS session ON session.id = binding.remote_session_id
JOIN users AS lender ON 'user:' || lender.id = session.subject_urn AND lender.deleted_at IS NULL
JOIN organization_user_relationships AS lender_membership ON lender_membership.user_id = lender.id
  AND lender_membership.organization_id = a.organization_id AND lender_membership.deleted_at IS NULL
JOIN remote_session_clients AS client ON client.id = binding.remote_session_client_id
JOIN remote_session_issuers AS upstream ON upstream.id = client.remote_session_issuer_id
JOIN user_session_issuers AS provenance ON provenance.id = session.user_session_issuer_id
JOIN user_session_issuers AS signin ON signin.id = @target_issuer_id::uuid
WHERE binding.user_session_issuer_id = @source_issuer_id
  AND binding.organization_id = @organization_id::text
  AND binding.revoked_at IS NULL
  AND session.id = binding.remote_session_id
  AND session.remote_session_client_id = binding.remote_session_client_id
  AND session.subject_urn = binding.attached_by_subject_id
  AND session.deleted IS FALSE
  AND client.id = binding.remote_session_client_id
  AND client.deleted IS FALSE
  AND (client.project_id = project.id OR (client.project_id IS NULL AND (client.organization_id IS NULL OR client.organization_id = project.organization_id)))
  AND NOT upstream.deleted
  AND (upstream.project_id = project.id OR (upstream.project_id IS NULL AND (upstream.organization_id IS NULL OR upstream.organization_id = project.organization_id)))
  AND NOT signin.deleted
  AND (signin.project_id = project.id OR (signin.project_id IS NULL AND signin.organization_id = project.organization_id))
  AND NOT provenance.deleted
  AND (provenance.project_id = project.id OR (provenance.project_id IS NULL AND provenance.organization_id = project.organization_id))
  AND NOT EXISTS (
    SELECT 1
    FROM principal_remote_session_bindings AS target
    WHERE target.project_id = binding.project_id
      AND target.principal_id = binding.principal_id
      AND target.remote_session_client_id = binding.remote_session_client_id
      AND target.remote_session_id = binding.remote_session_id
      AND target.user_session_issuer_id = @target_issuer_id
      AND target.revoked_at IS NULL
  )
ORDER BY binding.id
FOR UPDATE OF binding, session;

-- name: UpdatePrincipalRemoteSessionBindingsToUserSessionIssuer :execrows
UPDATE principal_remote_session_bindings
SET user_session_issuer_id = @target_issuer_id::uuid,
    updated_at = clock_timestamp()
WHERE user_session_issuer_id = @source_issuer_id::uuid
  AND organization_id = @organization_id::text
  AND id = ANY(@binding_ids::uuid[]);

-- name: RevokeRemainingAttachmentsForRetiredIssuer :exec
-- Rekey already moved eligible attachments. Retire the remaining references
-- to the old sign-in issuer without deleting their FK parents or sessions.
UPDATE principal_remote_session_bindings
SET revoked_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id::text
  AND user_session_issuer_id = @source_issuer_id::uuid
  AND revoked_at IS NULL;

-- name: UpdateRemoteSessionEMABindingsToUserSessionIssuer :execrows
UPDATE remote_session_ema_bindings AS binding
SET user_session_issuer_id = @target_issuer_id,
    generation = generation + 1,
    updated_at = clock_timestamp()
WHERE binding.user_session_issuer_id = @source_issuer_id
  AND binding.organization_id = @organization_id::text
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: UpdateMCPServersToUserSessionIssuer :many
-- Returns each moved server, with its updated_at before the move, so live hosted ones can be audited as their own update.
UPDATE mcp_servers AS server
SET user_session_issuer_id = @target_issuer_id,
    updated_at = clock_timestamp()
FROM projects AS project, mcp_servers AS previous
WHERE server.user_session_issuer_id = @source_issuer_id
  AND previous.id = server.id
  AND previous.project_id = server.project_id
  AND project.id = server.project_id
  AND project.organization_id = @organization_id::text
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS issuer_project ON issuer_project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND issuer_project.organization_id = @organization_id::text AND issuer_project.deleted IS FALSE)
      )
  )
RETURNING server.id, server.project_id, (server.toolset_id IS NOT DISTINCT FROM server.id AND server.deleted IS FALSE)::boolean AS canonical, previous.updated_at AS previous_updated_at;

-- name: ListMCPServersForUserSessionIssuerMigration :many
-- Lock the superset of credential reach and recorded unmapped choices. Only
-- moved consumers and registration/choice impact need typed synchronization.
WITH transferred_registrations AS MATERIALIZED (
    SELECT client.remote_session_client_id AS id
    FROM mcp_servers AS server
    JOIN projects AS project ON project.id = server.project_id AND NOT project.deleted
    JOIN mcp_server_auth_clients AS offer ON offer.mcp_server_id = server.id
      AND offer.project_id = project.id AND offer.organization_id = project.organization_id AND NOT offer.deleted
    JOIN mcp_auth_clients AS client ON client.id = offer.auth_client_id
      AND client.organization_id = offer.organization_id AND NOT client.deleted AND client.enabled
      AND (client.project_id IS NULL OR client.project_id = project.id)
    WHERE server.user_session_issuer_id = @source_issuer_id::uuid AND NOT server.deleted
      AND project.organization_id = @organization_id::text
      AND client.remote_session_client_id IS NOT NULL
    UNION
    SELECT binding.remote_session_client_id AS id
    FROM remote_session_ema_bindings AS binding
    WHERE binding.user_session_issuer_id = @source_issuer_id::uuid
      AND binding.organization_id = @organization_id::text
      AND binding.remote_session_client_id IS NOT NULL
), impacted_servers AS MATERIALIZED (
    SELECT association.mcp_server_id
    FROM mcp_server_remote_session_clients AS association
    WHERE association.organization_id = @organization_id::text
      AND association.remote_session_client_id IN (SELECT id FROM transferred_registrations)
    UNION
    SELECT link.mcp_server_id
    FROM mcp_server_auth_clients AS link
    JOIN mcp_auth_clients AS client ON client.id = link.auth_client_id AND client.organization_id = link.organization_id
    WHERE link.organization_id = @organization_id::text
      AND NOT link.deleted AND NOT client.deleted AND client.enabled
      AND client.client_type IN ('remote_session', 'service_account', 'ema')
      AND client.remote_session_client_id IN (SELECT id FROM transferred_registrations)
), live_credentials AS MATERIALIZED (
    SELECT DISTINCT COALESCE(session.credential_id, session.id) AS id
    FROM user_sessions AS session
    JOIN user_session_issuers AS issuer ON issuer.id = session.user_session_issuer_id
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id = ANY(@issuer_ids::uuid[])
      AND COALESCE(issuer.organization_id, project.organization_id) = @organization_id::text
      AND (session.organization_id IS NULL OR session.organization_id = @organization_id::text)
      AND session.deleted IS FALSE
      AND session.refresh_expires_at > clock_timestamp()
), unmapped_servers AS MATERIALIZED (
    SELECT DISTINCT choice.mcp_server_id
    FROM upstream_client_selections AS choice
    WHERE choice.organization_id = @organization_id::text
      AND choice.credential_kind = 'user_session'
      AND choice.deleted IS FALSE
      AND choice.auth_client_id IS NULL
      AND choice.credential_id IN (SELECT id FROM live_credentials)
)
SELECT server.id, server.project_id,
       (server.user_session_issuer_id IS NOT DISTINCT FROM @source_issuer_id::uuid
        OR EXISTS (
          SELECT 1
          FROM meta_mcp_server_members AS member
          JOIN meta_mcp_servers AS gateway ON gateway.id = member.meta_mcp_server_id
          WHERE member.mcp_server_id = server.id
            AND member.deleted IS FALSE
            AND gateway.deleted IS FALSE
            AND gateway.organization_id = @organization_id::text
            AND gateway.user_session_issuer_id = @source_issuer_id::uuid
        )
        OR server.id IN (SELECT mcp_server_id FROM impacted_servers)
        OR server.id IN (SELECT mcp_server_id FROM unmapped_servers))::boolean AS needs_sync
FROM mcp_servers AS server
JOIN projects AS project ON project.id = server.project_id
WHERE server.deleted IS FALSE
  AND project.deleted IS FALSE
  AND project.organization_id = @organization_id::text
  AND (EXISTS (
    SELECT 1
    FROM user_session_issuers AS issuer
    WHERE issuer.id = ANY(@issuer_ids::uuid[])
      AND issuer.deleted IS FALSE
      AND (
        server.user_session_issuer_id = issuer.id
        OR ((server.remote_mcp_server_id IS NOT NULL OR server.tunneled_mcp_server_id IS NOT NULL)
          AND (issuer.project_id IS NULL OR EXISTS (
            SELECT 1
            FROM meta_mcp_server_members AS member
            JOIN meta_mcp_servers AS gateway ON gateway.id = member.meta_mcp_server_id
            WHERE member.mcp_server_id = server.id
              AND member.deleted IS FALSE
              AND gateway.deleted IS FALSE
              AND gateway.user_session_issuer_id = issuer.id
          )))
      )
  ) OR server.id IN (SELECT mcp_server_id FROM unmapped_servers)
    OR server.id IN (SELECT mcp_server_id FROM impacted_servers))
ORDER BY server.id;

-- name: ListIssuerRetierServers :many
SELECT server.id
FROM mcp_servers AS server
JOIN projects AS project ON project.id = server.project_id AND NOT project.deleted
WHERE project.organization_id = @organization_id::text
  AND project.id = ANY(@project_ids::uuid[])
  AND NOT server.deleted
ORDER BY server.id;

-- name: ListIssuerMigrationOAuthOffers :many
-- Typed OAuth offer history is authoritative; where it does not exist, report
-- direct server associations. Compatibility issuer-client parents never count.
WITH scoped AS (
    SELECT server.id, project.id AS project_id, project.organization_id
    FROM mcp_servers AS server
    JOIN projects AS project ON project.id = server.project_id AND NOT project.deleted
    WHERE server.id = ANY(@server_ids::uuid[]) AND NOT server.deleted
      AND project.organization_id = @organization_id::text
), typed AS (
    SELECT server.id, auth_client.remote_session_client_id,
           NOT offer.deleted AND auth_client.enabled AND NOT auth_client.deleted AS live
    FROM scoped AS server
    JOIN mcp_server_auth_clients AS offer ON offer.mcp_server_id = server.id
      AND offer.project_id = server.project_id AND offer.organization_id = server.organization_id
    JOIN mcp_auth_clients AS auth_client ON auth_client.id = offer.auth_client_id
      AND auth_client.organization_id = server.organization_id
      AND (auth_client.project_id IS NULL OR auth_client.project_id = server.project_id)
    WHERE auth_client.client_type IN ('remote_session', 'service_account', 'ema')
), candidates AS (
    SELECT id, remote_session_client_id FROM typed WHERE live
    UNION ALL
    SELECT server.id, association.remote_session_client_id
    FROM scoped AS server
    JOIN mcp_server_remote_session_clients AS association ON association.mcp_server_id = server.id
      AND association.project_id = server.project_id AND association.organization_id = server.organization_id
      AND NOT association.deleted
    WHERE NOT EXISTS (SELECT 1 FROM typed WHERE typed.id = server.id)
)
SELECT DISTINCT server.id AS mcp_server_id, registration.id AS remote_session_client_id
FROM scoped AS server
JOIN candidates ON candidates.id = server.id
JOIN remote_session_clients AS registration ON registration.id = candidates.remote_session_client_id
  AND NOT registration.deleted
  AND (registration.project_id = server.project_id OR (registration.project_id IS NULL AND (registration.organization_id IS NULL OR registration.organization_id = server.organization_id)))
JOIN remote_session_issuers AS provider ON provider.id = registration.remote_session_issuer_id
  AND NOT provider.deleted
  AND (provider.project_id = server.project_id OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = server.organization_id)))
ORDER BY server.id, registration.id;

-- name: ListUserSessionIssuerMigrationImpactServers :many
-- What a consolidation preview reports about each affected server: where it
-- lives, whether it is hosted, and the authorization servers its upstream
-- advertises.
-- authorization_servers comes from the newest valid protected resource record
-- for the remote server's URL, matched the way ListEMABindingServers matches
-- it; it is NULL when there is no such record, which means unknown rather than
-- an empty list.
SELECT s.id,
       s.project_id,
       p.name AS project_name,
       s.name,
       s.slug,
       s.user_session_issuer_id,
       (s.toolset_id IS NOT NULL)::boolean AS hosted,
       rp.authorization_servers
FROM mcp_servers AS s
JOIN projects AS p
  ON p.id = s.project_id
 AND p.deleted IS FALSE
LEFT JOIN remote_mcp_servers AS r
  ON r.id = s.remote_mcp_server_id
 AND r.project_id = s.project_id
 AND r.deleted IS FALSE
LEFT JOIN LATERAL (
  SELECT protected.authorization_servers
  FROM remote_protected_resources AS protected
  WHERE r.id IS NOT NULL
    AND protected.project_id = s.project_id
    AND protected.organization_id = p.organization_id
    AND protected.deleted IS FALSE
    AND protected.metadata_fetched_at IS NOT NULL
    AND protected.metadata_last_error IS NULL
    AND (protected.resource_identifier = r.url
         OR (rtrim(protected.resource_identifier, '/') <> rtrim(r.url, '/')
             AND rtrim(protected.metadata_url, '/') = rtrim(regexp_replace(r.url, '^(https?://[^/?#]+)(.*)$', '\1/.well-known/oauth-protected-resource\2'), '/')))
  ORDER BY protected.metadata_fetched_at DESC, protected.id
  LIMIT 1
) AS rp ON TRUE
WHERE s.id = ANY(@mcp_server_ids::uuid[])
  AND s.deleted IS FALSE
  AND p.organization_id = @organization_id::text
ORDER BY s.id;

-- name: ListUserSessionIssuerMigrationImpactClients :many
-- The provider of each named client, for labelling a consolidation preview.
SELECT c.id,
       c.client_id,
       provider.id AS provider_id,
       provider.issuer AS provider_issuer
FROM remote_session_clients AS c
LEFT JOIN projects AS client_project
  ON client_project.id = c.project_id
JOIN remote_session_issuers AS provider
  ON provider.id = c.remote_session_issuer_id
WHERE c.id = ANY(@remote_session_client_ids::uuid[])
  AND (client_project.organization_id = @organization_id::text
       OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
ORDER BY c.id;

-- name: GetUserSessionIssuerMigrationSignInReach :one
-- How far the source's sign-ins reach once they move: its live sign-ins with
-- no tool selection, which every server on their issuer accepts, and the live
-- servers already on the target that they will reach for the first time.
SELECT (
         SELECT count(*)
         FROM user_sessions AS session
         WHERE session.user_session_issuer_id = @source_issuer_id::uuid
           AND (session.organization_id IS NULL OR session.organization_id = @organization_id::text)
           AND session.deleted IS FALSE
           AND session.refresh_expires_at > clock_timestamp()
           AND session.tool_selection IS NULL
       )::bigint AS unscoped_session_count,
       (
         SELECT count(*)
         FROM mcp_servers AS server
         JOIN projects AS project
           ON project.id = server.project_id
          AND project.deleted IS FALSE
         WHERE server.user_session_issuer_id = @target_issuer_id::uuid
           AND server.deleted IS FALSE
           AND project.organization_id = @organization_id::text
       )::bigint AS target_server_count;

-- name: SetUserSessionIssuerMigrationPreviewLockTimeout :exec
-- Bounds how long a consolidation preview waits for the locks a consolidation
-- takes. A preview that would queue behind another writer fails fast and asks
-- the caller to retry; five seconds covers ordinary writes on the
-- organization's servers without holding a dashboard request open.
SET LOCAL lock_timeout = '5s';

-- name: UpdateMetaMCPServersToUserSessionIssuer :execrows
UPDATE meta_mcp_servers AS server
SET user_session_issuer_id = @target_issuer_id,
    updated_at = clock_timestamp()
WHERE server.user_session_issuer_id = @source_issuer_id
  AND server.organization_id = @organization_id::text
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: UpdatePlatformMCPRegistrationsToUserSessionIssuer :execrows
-- Keeps a Platform MCP setup record pointing at the issuer its server now
-- signs in through. The target was not created by that setup, so the record
-- no longer owns its issuer.
UPDATE platform_mcp_catalog_registrations AS registration
SET user_session_issuer_id = @target_issuer_id,
    user_session_issuer_owned = FALSE,
    updated_at = clock_timestamp()
WHERE registration.user_session_issuer_id = @source_issuer_id
  AND registration.organization_id = @organization_id::text
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND issuer.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  );

-- name: SoftDeleteMigratedUserSessionIssuer :one
UPDATE user_session_issuers AS issuer
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE issuer.id = @source_issuer_id
  AND issuer.deleted IS FALSE
  AND 2 = (
    SELECT COUNT(*)
    FROM user_session_issuers AS scoped_issuer
    LEFT JOIN projects AS project ON project.id = scoped_issuer.project_id
    WHERE scoped_issuer.id IN (@source_issuer_id, @target_issuer_id)
      AND scoped_issuer.deleted IS FALSE
      AND (
        (scoped_issuer.project_id IS NULL AND scoped_issuer.organization_id = @organization_id::text)
        OR (scoped_issuer.project_id IS NOT NULL AND project.organization_id = @organization_id::text AND project.deleted IS FALSE)
      )
  )
RETURNING issuer.*;

-- name: DeleteUserSessionIssuer :one
-- Recheck active owners in the write so an owner added after the handler's
-- preflight check prevents the issuer from being soft-deleted.
--
-- This endpoint only mutates project-owned issuers. Organization-owned rows
-- have a separate org-admin API and cannot be deleted with project:write.
WITH deleted_parent AS (
UPDATE user_session_issuers AS issuer
SET deleted_at = clock_timestamp()
WHERE issuer.id = @id
  AND issuer.project_id = @project_id::uuid
  AND issuer.deleted IS FALSE
  AND NOT EXISTS (
    SELECT 1
    FROM mcp_servers AS server
    WHERE server.user_session_issuer_id = issuer.id
      AND server.deleted IS FALSE
      AND server.project_id = issuer.project_id

    UNION ALL

    SELECT 1
    FROM meta_mcp_servers AS meta_mcp_server
    WHERE meta_mcp_server.project_id = issuer.project_id
      AND meta_mcp_server.user_session_issuer_id = issuer.id
      AND meta_mcp_server.deleted IS FALSE
  )
RETURNING issuer.*
), tombstones AS (
 DELETE FROM remote_session_ema_bindings b USING deleted_parent p
 WHERE b.user_session_issuer_id = p.id AND b.state = 'unlinked'
 AND (p.project_id IS NULL OR b.project_id = p.project_id)
 AND (p.project_id IS NOT NULL OR p.organization_id IS NULL OR b.organization_id = p.organization_id)
)
SELECT * FROM deleted_parent;

-- name: UserSessionIssuerHasActiveOwner :one
-- An issuer can be referenced by an MCP server or meta MCP server.
-- Only delete it once no active owner remains.
--
-- This project mutation helper deliberately ignores organization-owned rows.
SELECT EXISTS (
    SELECT 1
    FROM user_session_issuers AS issuer
    WHERE issuer.id = sqlc.arg('user_session_issuer_id')::uuid
      AND issuer.project_id = sqlc.arg('project_id')::uuid
      AND issuer.deleted IS FALSE
      AND EXISTS (
        SELECT 1
        FROM mcp_servers AS server
        WHERE server.user_session_issuer_id = issuer.id
          AND server.deleted IS FALSE
          AND server.project_id = issuer.project_id

        UNION ALL

        SELECT 1
        FROM meta_mcp_servers AS meta_mcp_server
        WHERE meta_mcp_server.project_id = issuer.project_id
          AND meta_mcp_server.user_session_issuer_id = issuer.id
          AND meta_mcp_server.deleted IS FALSE
      )
);

-- name: ListOrganizationUserSessionIssuerMCPServers :many
-- MCP servers and gateways that sign in through the issuer.
SELECT listed.id, listed.name, listed.project_id, listed.project_name
FROM (
  SELECT server.id,
         COALESCE(server.name, server.slug, server.id::text)::text AS name,
         project.id AS project_id,
         project.name AS project_name
  FROM user_session_issuers AS issuer
  JOIN mcp_servers AS server ON server.user_session_issuer_id = issuer.id
  JOIN projects AS project ON project.id = server.project_id
  WHERE issuer.id = @user_session_issuer_id
    AND issuer.project_id IS NULL
    AND issuer.organization_id = @organization_id::text
    AND issuer.deleted IS FALSE
    AND server.deleted IS FALSE
    AND project.deleted IS FALSE
    AND project.organization_id = issuer.organization_id

  UNION ALL

  SELECT gateway.id,
         gateway.name::text AS name,
         project.id AS project_id,
         project.name AS project_name
  FROM user_session_issuers AS issuer
  JOIN meta_mcp_servers AS gateway ON gateway.user_session_issuer_id = issuer.id
  JOIN projects AS project ON project.id = gateway.project_id
  WHERE issuer.id = @user_session_issuer_id
    AND issuer.project_id IS NULL
    AND issuer.organization_id = @organization_id::text
    AND issuer.deleted IS FALSE
    AND gateway.deleted IS FALSE
    AND project.deleted IS FALSE
    AND project.organization_id = issuer.organization_id
) AS listed
ORDER BY listed.project_name, listed.name, listed.id;

-- name: ListOrganizationUserSessionIssuerToolsets :many
-- Toolsets on the issuer through their canonical wrapper's issuer.
SELECT listed.id, listed.name, listed.project_id, listed.project_name
FROM (
  SELECT toolset.id, toolset.name, project.id AS project_id, project.name AS project_name
  FROM user_session_issuers AS issuer
  JOIN mcp_servers AS wrapper ON wrapper.user_session_issuer_id = issuer.id AND wrapper.deleted IS FALSE
  JOIN toolsets AS toolset ON toolset.id = wrapper.id AND toolset.id = wrapper.toolset_id AND toolset.project_id = wrapper.project_id
  JOIN projects AS project ON project.id = toolset.project_id
  WHERE issuer.id = @user_session_issuer_id
    AND issuer.project_id IS NULL
    AND issuer.organization_id = @organization_id::text
    AND issuer.deleted IS FALSE
    AND toolset.deleted IS FALSE
    AND project.deleted IS FALSE
    AND project.organization_id = issuer.organization_id
) AS listed
ORDER BY listed.project_name, listed.name, listed.id;

-- name: CountOrganizationUserSessionIssuerClients :one
SELECT COUNT(*)::int
FROM user_session_issuers AS issuer
JOIN user_session_clients AS client ON client.user_session_issuer_id = issuer.id
WHERE issuer.id = @user_session_issuer_id
  AND issuer.project_id IS NULL
  AND issuer.organization_id = @organization_id::text
  AND issuer.deleted IS FALSE
  AND client.deleted IS FALSE;

-- name: CountOrganizationUserSessionIssuerLiveSessions :one
SELECT COUNT(*)::int
FROM user_session_issuers AS issuer
JOIN user_sessions AS session ON session.user_session_issuer_id = issuer.id
WHERE issuer.id = @user_session_issuer_id
  AND issuer.project_id IS NULL
  AND issuer.organization_id = @organization_id::text
  AND issuer.deleted IS FALSE
  AND session.deleted IS FALSE
  AND session.refresh_expires_at > now();

-- name: DeleteOrganizationUserSessionIssuer :one
WITH deleted_parent AS (
UPDATE user_session_issuers AS issuer
SET deleted_at = clock_timestamp()
WHERE issuer.id = @id
  AND issuer.project_id IS NULL
  AND issuer.organization_id = @organization_id::text
  AND issuer.deleted IS FALSE
  AND NOT EXISTS (
    SELECT 1
    FROM mcp_servers AS server
    JOIN projects AS project ON project.id = server.project_id
    WHERE server.user_session_issuer_id = issuer.id
      AND server.deleted IS FALSE
      AND project.deleted IS FALSE
      AND project.organization_id = issuer.organization_id

    UNION ALL

    SELECT 1
    FROM meta_mcp_servers AS gateway
    JOIN projects AS project ON project.id = gateway.project_id
    WHERE gateway.user_session_issuer_id = issuer.id
      AND gateway.deleted IS FALSE
      AND project.deleted IS FALSE
      AND project.organization_id = issuer.organization_id
  )
RETURNING issuer.*
), tombstones AS (
 DELETE FROM remote_session_ema_bindings b USING deleted_parent p
 WHERE b.user_session_issuer_id = p.id AND b.state = 'unlinked'
 AND (p.project_id IS NULL OR b.project_id = p.project_id)
 AND (p.project_id IS NOT NULL OR p.organization_id IS NULL OR b.organization_id = p.organization_id)
)
SELECT * FROM deleted_parent;

-- name: SoftDeleteUserSessionsByIssuerID :many
-- Cascading soft-delete of user_sessions for an issuer being soft-deleted.
-- Returns the affected rows so the handler can emit per-row audit events.
UPDATE user_sessions
SET deleted_at = clock_timestamp()
WHERE user_session_issuer_id = @user_session_issuer_id AND deleted IS FALSE
RETURNING *;

-- name: SoftDeleteUserSessionConsentsByIssuerID :many
-- Cascading soft-delete of user_session_consents for an issuer being
-- soft-deleted. Joins through user_session_clients since consents are
-- per-client. Tenancy is guaranteed because the parent issuer was already
-- verified to belong to the caller, at whichever tier owns it.
WITH revoked AS (
UPDATE user_session_consents AS c
SET deleted_at = clock_timestamp()
FROM user_session_clients AS cli
WHERE c.user_session_client_id = cli.id
  AND cli.user_session_issuer_id = @user_session_issuer_id
  AND c.deleted IS FALSE
RETURNING c.*
), resources AS (
    UPDATE user_session_consent_resources AS r SET deleted_at = clock_timestamp()
    FROM revoked WHERE r.user_session_consent_id = revoked.id AND r.deleted IS FALSE
)
SELECT * FROM revoked;

-- name: LockLiveUserSessionClientForChildWrite :one
-- After locking the issuer, take this lock before any child row that client
-- revocation can update (for example the old session during refresh). SHARE
-- conflicts with the client's soft-delete while allowing concurrent issuance.
SELECT client.id
FROM user_session_clients AS client
JOIN user_session_issuers AS issuer ON issuer.id = client.user_session_issuer_id
WHERE client.id = @user_session_client_id
  AND issuer.id = @user_session_issuer_id
  AND (issuer.project_id = @project_id::uuid OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text))
  AND client.deleted IS FALSE
  AND issuer.deleted IS FALSE
FOR SHARE OF client;

-- name: GetUserSessionClientByID :one
SELECT cli.*
FROM user_session_clients AS cli
JOIN user_session_issuers AS iss ON iss.id = cli.user_session_issuer_id
WHERE cli.id = @id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND cli.deleted IS FALSE;

-- name: GetUserSessionClientByClientID :one
-- Lookup a registered DCR client by its issuer-scoped client_id. Used by the
-- /authorize, /token, and /revoke handlers to resolve the client behind the
-- request. Project scoping is intentionally NOT applied here — the OAuth
-- surface is public and the issuer_id is the authoritative scope.
SELECT cli.*
FROM user_session_clients AS cli
WHERE cli.user_session_issuer_id = @user_session_issuer_id
  AND cli.client_id = @client_id
  AND cli.deleted IS FALSE;

-- name: ListUserSessionClientsByProjectID :many
-- Operator visibility into every client registered against an issuer in the
-- project -- DCR-registered and CIMD-resolved alike -- with optional filter by
-- user_session_issuer_id.
-- Tenancy is scoped through the issuer and spans both tiers: the caller's
-- own project-tier issuers, plus organization-tier issuers (project_id
-- NULL) belonging to the caller's organization.
SELECT cli.*
FROM user_session_clients AS cli
JOIN user_session_issuers AS iss ON iss.id = cli.user_session_issuer_id
WHERE (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND cli.deleted IS FALSE
  AND iss.deleted IS FALSE
  AND (sqlc.narg('user_session_issuer_id')::uuid IS NULL OR cli.user_session_issuer_id = sqlc.narg('user_session_issuer_id')::uuid)
  AND (sqlc.narg('cursor')::uuid IS NULL OR cli.id < sqlc.narg('cursor')::uuid)
ORDER BY cli.id DESC
LIMIT sqlc.arg('limit_value');

-- name: CountActiveUserSessionsByClientIDs :many
-- Active-session tallies for a set of clients, so the clients listing can show
-- how many live sessions each registration holds without a round trip per row.
-- "Active" is defined exactly as the 'active' branch of
-- ListUserSessionsByProjectID defines it: not revoked, and keyed off
-- refresh_expires_at (the authorization deadline) rather than expires_at (the
-- ~1h access-token lifetime), so a live connection that has not refreshed
-- recently still counts.
--
-- Project scoping is intentionally NOT applied: callers pass ids they already
-- resolved through a project-scoped client query, and re-joining issuers here
-- would only repeat that check.
--
-- Clients with no active sessions are absent from the result rather than
-- returning zero; callers treat a missing id as zero.
SELECT s.user_session_client_id AS user_session_client_id, COUNT(*)::int AS active_count
FROM user_sessions AS s
WHERE s.user_session_client_id = ANY(@user_session_client_ids::uuid[])
  AND s.deleted IS FALSE
  AND s.refresh_expires_at > now()
GROUP BY s.user_session_client_id;

-- name: RevokeUserSessionClient :one
UPDATE user_session_clients AS cli
SET deleted_at = clock_timestamp()
FROM user_session_issuers AS iss
WHERE cli.id = @id
  AND iss.id = cli.user_session_issuer_id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND cli.deleted IS FALSE
RETURNING cli.*;

-- name: UpdateUserSessionClientRedirectURIs :one
-- Replaces an operator-managed client's redirect URIs. CIMD rows are
-- excluded: their redirect URIs come from the metadata document and would be
-- overwritten on the next re-read.
UPDATE user_session_clients AS cli
SET redirect_uris = @redirect_uris,
    updated_at = clock_timestamp()
FROM user_session_issuers AS iss
WHERE cli.id = @id
  AND iss.id = cli.user_session_issuer_id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND cli.client_id_metadata_uri IS NULL
  AND cli.deleted IS FALSE
RETURNING cli.*;

-- name: SoftDeleteUserSessionsByClientID :many
-- Cascading soft-delete of user_sessions issued through a client being revoked.
-- Returns the affected rows so the handler can emit per-row audit events.
UPDATE user_sessions
SET deleted_at = clock_timestamp()
WHERE user_session_client_id = @user_session_client_id AND deleted IS FALSE
RETURNING *;

-- name: IssuerAdmitsCimdClientURI :one
-- Admission check for a presented CIMD client_id that missed the AI client
-- catalog. Runs on the unauthenticated /authorize surface, so project
-- scoping is intentionally NOT applied — the issuer_id is the authoritative
-- scope, matching GetUserSessionClientByClientID. Served by the partial
-- unique index on (user_session_issuer_id, client_id_metadata_uri).
--
-- Callers MUST bound the length of @client_id_metadata_uri before reaching
-- this query: the value is attacker-supplied and otherwise unbounded.
SELECT EXISTS (
  SELECT 1
  FROM user_session_issuer_cimd_clients AS cimd
  WHERE cimd.user_session_issuer_id = @user_session_issuer_id
    AND cimd.client_id_metadata_uri = @client_id_metadata_uri
    AND cimd.deleted IS FALSE
);

-- name: CreateUserSessionIssuerCimdClient :one
-- Adds an issuer-specific allowed CIMD document URL. The SELECT source
-- scopes the write to a live project-owned issuer, so a bad or
-- organization-owned issuer id yields no rows (404) rather than allowing a
-- project writer to change organization policy. project_id is taken from the
-- issuer rather than the caller so the child inherits its parent's tenancy.
-- Adding a URL
-- that is already live is idempotent via ON CONFLICT; adding one that was
-- previously soft-deleted inserts a fresh row, since the unique index
-- covers live rows only and the audit trail should show a new grant rather
-- than silently reviving an old one.
--
-- `inserted` distinguishes the two so the caller only records an add event
-- for a real new grant. The DO UPDATE deliberately rewrites updated_at with
-- its own existing value: a genuine touch would misreport a re-add as a
-- modification, but ON CONFLICT still needs an action for RETURNING to
-- yield the row. `xmax = 0` is the standard test for "this row came from
-- the INSERT rather than the UPDATE". organization_id is the one column the
-- branch really writes, and only when the row has none, so re-adding a grant
-- can fill in tenancy without ever moving it.
INSERT INTO user_session_issuer_cimd_clients (project_id, organization_id, user_session_issuer_id, client_id_metadata_uri)
SELECT iss.project_id, iss.organization_id, iss.id, @client_id_metadata_uri
FROM user_session_issuers AS iss
WHERE iss.id = @user_session_issuer_id
  AND iss.project_id = @project_id::uuid
  AND iss.deleted IS FALSE
ON CONFLICT (user_session_issuer_id, client_id_metadata_uri) WHERE deleted IS FALSE
DO UPDATE SET
    organization_id = COALESCE(user_session_issuer_cimd_clients.organization_id, EXCLUDED.organization_id),
    updated_at = user_session_issuer_cimd_clients.updated_at
RETURNING *, (xmax = 0) AS inserted;

-- name: CreateOrganizationUserSessionIssuerCimdClient :one
-- Organization policy is managed only through the session-authenticated,
-- org-admin service. The child copies both ownership columns from its live
-- organization-owned parent. Re-adding a live URL is idempotent and does not
-- emit a second audit event.
INSERT INTO user_session_issuer_cimd_clients (project_id, organization_id, user_session_issuer_id, client_id_metadata_uri)
SELECT iss.project_id, iss.organization_id, iss.id, @client_id_metadata_uri
FROM user_session_issuers AS iss
WHERE iss.id = @user_session_issuer_id
  AND iss.project_id IS NULL
  AND iss.organization_id = @organization_id::text
  AND iss.deleted IS FALSE
ON CONFLICT (user_session_issuer_id, client_id_metadata_uri) WHERE deleted IS FALSE
DO UPDATE SET
    organization_id = COALESCE(user_session_issuer_cimd_clients.organization_id, EXCLUDED.organization_id),
    updated_at = user_session_issuer_cimd_clients.updated_at
RETURNING *, (xmax = 0) AS inserted;

-- name: GetUserSessionIssuerCimdClientByID :one
SELECT cimd.*
FROM user_session_issuer_cimd_clients AS cimd
JOIN user_session_issuers AS iss ON iss.id = cimd.user_session_issuer_id
WHERE cimd.id = @id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND cimd.deleted IS FALSE
  AND iss.deleted IS FALSE;

-- name: GetOrganizationUserSessionIssuerCimdClientByID :one
SELECT cimd.*
FROM user_session_issuer_cimd_clients AS cimd
JOIN user_session_issuers AS iss ON iss.id = cimd.user_session_issuer_id
WHERE cimd.id = @id
  AND iss.project_id IS NULL
  AND iss.organization_id = @organization_id::text
  AND cimd.deleted IS FALSE
  AND iss.deleted IS FALSE;

-- name: ListUserSessionIssuerCimdClientsByIssuerID :many
-- Operator visibility into an issuer's custom CIMD URLs.
-- Tenancy is scoped through the issuer and spans both tiers: the caller's
-- own project-tier issuers, plus organization-tier issuers (project_id
-- NULL) belonging to the caller's organization.
SELECT cimd.*
FROM user_session_issuer_cimd_clients AS cimd
JOIN user_session_issuers AS iss ON iss.id = cimd.user_session_issuer_id
WHERE (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND cimd.user_session_issuer_id = @user_session_issuer_id
  AND cimd.deleted IS FALSE
  AND iss.deleted IS FALSE
  AND (sqlc.narg('cursor')::uuid IS NULL OR cimd.id < sqlc.narg('cursor')::uuid)
ORDER BY cimd.id DESC
LIMIT sqlc.arg('limit_value');

-- name: ListOrganizationUserSessionIssuerCimdClientsByIssuerID :many
SELECT cimd.*
FROM user_session_issuer_cimd_clients AS cimd
JOIN user_session_issuers AS iss ON iss.id = cimd.user_session_issuer_id
WHERE iss.project_id IS NULL
  AND iss.organization_id = @organization_id::text
  AND cimd.user_session_issuer_id = @user_session_issuer_id
  AND cimd.deleted IS FALSE
  AND iss.deleted IS FALSE
  AND (sqlc.narg('cursor')::uuid IS NULL OR cimd.id < sqlc.narg('cursor')::uuid)
ORDER BY cimd.id DESC
LIMIT sqlc.arg('limit_value');

-- name: DeleteUserSessionIssuerCimdClient :one
-- The issuer must still be live. Soft-deleting an issuer leaves its CIMD
-- rows behind (the FK cascade only fires on a hard delete), and those rows
-- are already inert: admission requires a live issuer, and the list query
-- filters them out. Without this predicate the handler would soft-delete a
-- row and then fail looking up its issuer for the audit event, turning an
-- unreachable resource into a 500.
UPDATE user_session_issuer_cimd_clients AS cimd
SET deleted_at = clock_timestamp()
FROM user_session_issuers AS iss
WHERE cimd.id = @id
  AND iss.id = cimd.user_session_issuer_id
  AND iss.project_id = @project_id::uuid
  AND cimd.deleted IS FALSE
  AND iss.deleted IS FALSE
RETURNING cimd.*;

-- name: DeleteOrganizationUserSessionIssuerCimdClient :one
UPDATE user_session_issuer_cimd_clients AS cimd
SET deleted_at = clock_timestamp()
FROM user_session_issuers AS iss
WHERE cimd.id = @id
  AND iss.id = cimd.user_session_issuer_id
  AND iss.project_id IS NULL
  AND iss.organization_id = @organization_id::text
  AND cimd.deleted IS FALSE
  AND iss.deleted IS FALSE
RETURNING cimd.*;

-- name: GetUserSessionConsentByID :one
SELECT c.*, cli.user_session_issuer_id AS user_session_issuer_id
FROM user_session_consents AS c
JOIN user_session_clients AS cli ON cli.id = c.user_session_client_id
JOIN user_session_issuers AS iss ON iss.id = cli.user_session_issuer_id
WHERE c.id = @id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND c.deleted IS FALSE;

-- name: ListUserSessionConsentsByProjectID :many
SELECT c.*, cli.user_session_issuer_id AS user_session_issuer_id
FROM user_session_consents AS c
JOIN user_session_clients AS cli ON cli.id = c.user_session_client_id
JOIN user_session_issuers AS iss ON iss.id = cli.user_session_issuer_id
WHERE (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND c.deleted IS FALSE
  AND cli.deleted IS FALSE
  AND iss.deleted IS FALSE
  AND (sqlc.narg('subject_urn')::text IS NULL OR c.subject_urn = sqlc.narg('subject_urn')::text)
  AND (sqlc.narg('user_session_client_id')::uuid IS NULL OR c.user_session_client_id = sqlc.narg('user_session_client_id')::uuid)
  AND (sqlc.narg('user_session_issuer_id')::uuid IS NULL OR cli.user_session_issuer_id = sqlc.narg('user_session_issuer_id')::uuid)
  AND (sqlc.narg('cursor')::uuid IS NULL OR c.id < sqlc.narg('cursor')::uuid)
ORDER BY c.id DESC
LIMIT sqlc.arg('limit_value');

-- name: RevokeUserSessionConsent :one
UPDATE user_session_consents AS c
SET deleted_at = clock_timestamp()
FROM user_session_clients AS cli, user_session_issuers AS iss
WHERE c.id = @id
  AND cli.id = c.user_session_client_id
  AND iss.id = cli.user_session_issuer_id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND c.deleted IS FALSE
RETURNING c.*, cli.user_session_issuer_id AS user_session_issuer_id;

-- name: GetUserSessionByID :one
-- Tenancy is scoped through the issuer and spans both tiers: the caller's
-- own project-tier issuers, plus organization-tier issuers (project_id
-- NULL) belonging to the caller's organization.
SELECT s.*
FROM user_sessions AS s
JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
WHERE s.id = @id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND s.deleted IS FALSE;

-- name: ListUserSessionsByProjectID :many
-- refresh_token_hash is excluded from the projection so the management API
-- surface cannot accidentally return it.
SELECT s.id, s.user_session_issuer_id, s.user_session_client_id, s.subject_urn, s.jti,
       s.refresh_expires_at, s.expires_at, s.last_used_at,
       s.created_at, s.updated_at, s.deleted_at, s.deleted,
       iss.slug AS issuer_slug,
       c.client_name AS client_name,
       -- A dashboard mint stores no user_session_clients row. The refresh-token
       -- sentinel (sessiontokens.DashboardMintRefreshTokenHashPrefix) is the
       -- only mark, and the view turns it into FirstPartyClientName. Real
       -- refresh hashes are base64url and cannot contain ':', so the prefix
       -- cannot match one of those.
       COALESCE(s.refresh_token_hash LIKE 'dashboard-mint:%', false)::boolean AS dashboard_mint,
       c.client_id_metadata_uri AS client_id_metadata_uri,
       c.token_endpoint_auth_method AS client_token_endpoint_auth_method,
       -- Whether the client stores a secret, never the hash itself: the
       -- credential kind cannot be derived from the declared method alone (a
       -- method predating the column resolves by whether a secret is on the
       -- row), and the management API must not carry the hash.
       (c.client_secret_hash IS NOT NULL)::boolean AS client_has_secret,
       u.display_name AS user_display_name,
       u.email AS user_email,
       u.photo_url AS user_photo_url,
       k.name AS api_key_name
FROM user_sessions AS s
JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
LEFT JOIN user_session_clients AS c ON c.id = s.user_session_client_id
LEFT JOIN users AS u
  ON s.subject_urn::text LIKE 'user:%'
  AND u.id = split_part(s.subject_urn::text, ':', 2)
LEFT JOIN api_keys AS k
  ON k.id = CASE
             WHEN s.subject_urn::text LIKE 'apikey:%'
             THEN split_part(s.subject_urn::text, ':', 2)::uuid
           END
WHERE (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND iss.deleted IS FALSE
  -- "active"/"expired" are keyed off refresh_expires_at (the authorization
  -- deadline), NOT expires_at (the ~1h access-token lifetime). An active MCP
  -- connection only refreshes its access token on demand, so a live session
  -- routinely has a past expires_at while its refresh token is still valid;
  -- keying "active" off expires_at would drop those sessions and make the
  -- Active MCP Connections list flicker between showing them and "No active
  -- sessions" depending on how recently the client last refreshed.
  AND CASE sqlc.narg('status')::text
        WHEN 'active'  THEN (s.deleted IS FALSE AND s.refresh_expires_at > now())
        WHEN 'expired' THEN (s.deleted IS FALSE AND s.refresh_expires_at <= now())
        WHEN 'revoked' THEN (s.deleted IS TRUE)
        WHEN 'all'     THEN TRUE
        ELSE (s.deleted IS FALSE)
      END
  AND (sqlc.narg('subject_urn')::text IS NULL OR s.subject_urn = sqlc.narg('subject_urn')::text)
  AND (sqlc.narg('user_session_issuer_id')::uuid IS NULL OR s.user_session_issuer_id = sqlc.narg('user_session_issuer_id')::uuid)
  AND (sqlc.narg('client_id')::uuid IS NULL OR s.user_session_client_id = sqlc.narg('client_id')::uuid)
  AND (sqlc.narg('id')::uuid IS NULL OR s.id = sqlc.narg('id')::uuid)
  AND (sqlc.narg('cursor')::uuid IS NULL OR s.id < sqlc.narg('cursor')::uuid)
ORDER BY s.id DESC
LIMIT sqlc.arg('limit_value');

-- name: RevokeUserSession :one
-- Tenancy is scoped through the issuer and spans both tiers: the caller's
-- own project-tier issuers, plus organization-tier issuers (project_id
-- NULL) belonging to the caller's organization.
-- Returns the affected row so the handler can push the jti into the
-- revocation cache and emit an audit event.
UPDATE user_sessions AS s
SET deleted_at = clock_timestamp()
FROM user_session_issuers AS iss
WHERE s.id = @id
  AND iss.id = s.user_session_issuer_id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND s.deleted IS FALSE
RETURNING s.*;

-- name: RevokeUserSessionByRefreshTokenHash :one
-- Soft-deletes the session matching the supplied refresh-token hash, scoped
-- to the issuer. Used by the OAuth /revoke endpoint (RFC 7009) on the public
-- MCP surface, where project scoping isn't applicable -- the issuer_id is
-- the authoritative scope. Returns the affected row so the handler can push
-- the jti into the revocation cache.
UPDATE user_sessions
SET deleted_at = clock_timestamp()
WHERE user_session_issuer_id = @user_session_issuer_id
  AND refresh_token_hash = @refresh_token_hash::text
  AND deleted IS FALSE
RETURNING *;

-- name: GetSpentUserSessionByRefreshTokenHash :one
-- A retired session by refresh-token hash for the presenting issuer and client (issuer_id scopes it, not project).
SELECT
  subject_urn,
  COALESCE(deleted_at >= refresh_expires_at, FALSE)::boolean AS expired
FROM user_sessions
WHERE user_session_issuer_id = @user_session_issuer_id
  AND user_session_client_id = @user_session_client_id::uuid
  AND refresh_token_hash = @refresh_token_hash::text
  AND refresh_token_hash IS NOT NULL
  AND deleted IS TRUE
ORDER BY expired DESC
LIMIT 1;

-- name: GetCurrentSessionOfSpentRefreshToken :one
-- The newest session of the credential a spent refresh token belonged to, for the presenting issuer and client; a retired one counts as expired only if retired at its deadline.
SELECT
  live.subject_urn,
  live.sign_in_id,
  live.jti,
  live.deleted,
  (CASE
    WHEN live.deleted THEN COALESCE(live.deleted_at >= live.refresh_expires_at, FALSE)
    ELSE COALESCE(live.refresh_expires_at <= clock_timestamp(), TRUE)
  END)::boolean AS expired
FROM user_sessions AS spent
JOIN user_sessions AS live
  ON live.user_session_issuer_id = spent.user_session_issuer_id
  AND live.user_session_client_id = spent.user_session_client_id
  AND live.subject_urn = spent.subject_urn
  AND COALESCE(live.credential_id, live.id) = COALESCE(spent.credential_id, spent.id)
WHERE spent.user_session_issuer_id = @user_session_issuer_id
  AND spent.user_session_client_id = @user_session_client_id::uuid
  AND spent.refresh_token_hash = @refresh_token_hash::text
  AND spent.refresh_token_hash IS NOT NULL
  AND spent.deleted IS TRUE
ORDER BY live.created_at DESC, live.id DESC
LIMIT 1;

-- name: GetUserSessionPolicyByJTI :one
-- Serve-path lookup for immutable session policy, keyed the same way
-- runtime requests are addressed (issuer + jti). Deliberately narrow: request
-- handling must not haul refresh-token material around. Project scoping is
-- intentionally NOT applied here -- the OAuth surface is public and the
-- issuer_id is the authoritative scope.
-- Actual refresh tokens are stored as a 43-character base64url SHA-256 hash.
-- Access-only sessions instead store NULL or a colon-delimited source marker.
-- Only the derived capability leaves SQL.
SELECT tool_selection, expires_at,
       COALESCE(refresh_token_hash ~ '^[A-Za-z0-9_-]{43}$', false)::boolean AS refreshable,
       COALESCE(credential_id, id)::uuid AS credential_id
FROM user_sessions
WHERE user_session_issuer_id = @user_session_issuer_id
  AND jti = @jti
  AND deleted IS FALSE;

-- name: GetUserSessionPrincipalCredentialByJTI :one
-- Authoritative serve-path lookup for an agent session's immutable credential
-- profile. It intentionally bypasses caches so direct session revocation and
-- expiry remain authoritative on every admission.
SELECT organization_id, subject_urn, authorizer_user_id, delegated_grants, delegated_grants_version, user_session_client_id
FROM user_sessions
WHERE user_session_issuer_id = @user_session_issuer_id
  AND jti = @jti
  AND deleted IS FALSE
  AND expires_at > clock_timestamp();

-- name: GetLatestLiveUserSessionToolSelection :one
-- Reauth prefill: the identified subject's newest live restrictive policy
-- for the same issuer + client + endpoint resource. Filtering by resource in
-- SQL keeps a newer session on a sibling endpoint from shadowing this
-- endpoint's policy. Anonymous subjects never prefill (each authorization
-- mints a fresh random subject).
SELECT tool_selection
FROM user_sessions
WHERE (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND user_session_issuer_id = @user_session_issuer_id
  AND user_session_client_id = @user_session_client_id
  AND subject_urn = @subject_urn
  AND tool_selection ->> 'resource' = @resource::text
  AND deleted IS FALSE
  AND refresh_expires_at > clock_timestamp()
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: GetUserSessionByJTI :one
-- Looks up the session row by jti, scoped to the issuer. Used by the OAuth
-- /revoke endpoint to verify a presented access token belongs to the
-- authenticated client (RFC 7009 §2.1) before pushing the jti into the
-- revocation cache.
SELECT *
FROM user_sessions
WHERE user_session_issuer_id = @user_session_issuer_id
  AND jti = @jti
  AND deleted IS FALSE;

-- name: GetUserSessionByRefreshTokenHash :one
-- Looks up the session row by refresh-token hash, scoped to the issuer.
-- Used by the OAuth /revoke endpoint to verify a presented refresh token
-- belongs to the authenticated client (RFC 7009 §2.1) BEFORE soft-deleting
-- the row — otherwise a malicious client could invalidate another client's
-- refresh token by presenting it to /revoke.
SELECT *
FROM user_sessions
WHERE user_session_issuer_id = @user_session_issuer_id
  AND refresh_token_hash = @refresh_token_hash::text
  AND deleted IS FALSE;

-- The Create* queries below are exercised by tests and by the OAuth surface
-- that lands in milestone #2 (DCR registration, /token exchange, /authorize
-- consent). They have no exposure on the management API.

-- name: CreateUserSessionClient :one
-- Registers a client from an RFC 7591 request.
--
-- The issuer is read under FOR KEY SHARE, the lock the row's foreign key
-- takes anyway, with the liveness predicate inside the locking read. A
-- migration or delete holding a conflicting lock makes this statement wait,
-- and once it commits the row is re-evaluated against its new version: a
-- retired issuer then yields no rows instead of a client that satisfies the
-- foreign key but belongs to a tombstone. The caller's earlier liveness
-- check cannot provide this, since it ran before the wait.
WITH issuer AS (
    SELECT issuer.id, issuer.project_id, issuer.organization_id
    FROM user_session_issuers AS issuer
    WHERE issuer.id = @user_session_issuer_id
      AND issuer.deleted IS FALSE
    FOR KEY SHARE OF issuer
)
INSERT INTO user_session_clients (
    project_id,
    organization_id,
    user_session_issuer_id,
    client_id,
    client_secret_hash,
    client_name,
    redirect_uris,
    client_secret_expires_at,
    token_endpoint_auth_method,
    client_jwks,
    client_jwks_uri
)
SELECT
    issuer.project_id,
    issuer.organization_id,
    issuer.id,
    @client_id,
    @client_secret_hash,
    @client_name,
    @redirect_uris,
    @client_secret_expires_at,
    @token_endpoint_auth_method::text,
    sqlc.narg('client_jwks')::jsonb,
    sqlc.narg('client_jwks_uri')::text
FROM issuer
RETURNING *;

-- name: UpsertUserSessionClientFromCIMD :one
-- Lazy upsert for a client resolved from a Client ID Metadata Document at
-- authorize time. For CIMD rows the document URL IS the client_id, so the
-- conflict target is the same partial unique index that serves DCR lookups.
-- On refresh the mutable metadata (client_name, redirect_uris,
-- token_endpoint_auth_method) and every cache column are replaced wholesale,
-- including the ETag, which is set to NULL when the response carried no usable
-- validator so the next refresh is unconditional rather than replaying a stale
-- one.
--
-- The cache expiry is derived from the database clock rather than the
-- application's, so it can never land before the client_id_metadata_fetched_at
-- written in the same statement.
--
-- Two deliberate behaviors:
--   - A soft-deleted row does not conflict (partial index), so revoking a
--     CIMD client does not stick: the next authorize resolves the document
--     again and inserts a fresh row. CIMD identity lives at the URL, and
--     durable blocking is admission control's job, not revocation's.
--   - The DO UPDATE is guarded so it can never touch a secret-bearing DCR
--     row that happens to share the client_id: rewriting it would trip the
--     client_id_metadata_uri CHECK constraints with an opaque 500. The
--     guard makes such a collision surface as no-rows, which handlers
--     already map to invalid_client.
INSERT INTO user_session_clients (
    project_id,
    organization_id,
    user_session_issuer_id,
    client_id,
    client_secret_hash,
    client_name,
    redirect_uris,
    client_secret_expires_at,
    client_id_metadata_uri,
    client_id_metadata_fetched_at,
    client_id_metadata_cache_expires_at,
    client_id_metadata_etag,
    token_endpoint_auth_method,
    client_jwks,
    client_jwks_uri
)
VALUES (
    (SELECT project_id FROM user_session_issuers WHERE id = @user_session_issuer_id),
    (SELECT organization_id FROM user_session_issuers WHERE id = @user_session_issuer_id),
    @user_session_issuer_id,
    @client_id,
    NULL,
    @client_name,
    @redirect_uris,
    NULL,
    @client_id,
    clock_timestamp(),
    clock_timestamp() + make_interval(secs => @cache_ttl_seconds::double precision),
    sqlc.narg('client_id_metadata_etag'),
    @token_endpoint_auth_method::text,
    sqlc.narg('client_jwks')::jsonb,
    sqlc.narg('client_jwks_uri')::text
)
ON CONFLICT (user_session_issuer_id, client_id) WHERE deleted IS FALSE
DO UPDATE SET
    -- Fill-only: a refresh may populate an organization the row was created
    -- without, but never replaces one it already carries, so the stored value
    -- comes first. Deliberately asymmetric with project_id, which this branch
    -- leaves alone entirely, because a row created before organization
    -- tenancy existed has no other occasion to acquire one. Tracking the
    -- parent instead would move a row's organization while its project_id
    -- stayed put, leaving the two contradicting each other.
    organization_id = COALESCE(user_session_clients.organization_id, EXCLUDED.organization_id),
    client_name = EXCLUDED.client_name,
    redirect_uris = EXCLUDED.redirect_uris,
    client_id_metadata_uri = EXCLUDED.client_id_metadata_uri,
    client_id_metadata_fetched_at = EXCLUDED.client_id_metadata_fetched_at,
    client_id_metadata_cache_expires_at = EXCLUDED.client_id_metadata_cache_expires_at,
    client_id_metadata_etag = EXCLUDED.client_id_metadata_etag,
    token_endpoint_auth_method = EXCLUDED.token_endpoint_auth_method,
    client_jwks = EXCLUDED.client_jwks,
    client_jwks_uri = EXCLUDED.client_jwks_uri,
    updated_at = clock_timestamp()
WHERE user_session_clients.client_secret_hash IS NULL
  -- COALESCE, not a bare comparison: a NULL method (a row that predates the
  -- column) must read as "not committed to private_key_jwt". A NULL here
  -- would make the whole predicate NULL, the write would match nothing, and
  -- every pre-existing client would surface as unknown on its first refresh.
  AND NOT (
    COALESCE(user_session_clients.token_endpoint_auth_method, '') = 'private_key_jwt'
    AND EXCLUDED.token_endpoint_auth_method IS DISTINCT FROM 'private_key_jwt'
  )
RETURNING *;

-- name: UpdateUserSessionClientCIMDCache :one
-- Refreshes the cache bookkeeping on a CIMD-resolved client whose document
-- host answered 304 Not Modified. The stored client_name, redirect_uris, and
-- token_endpoint_auth_method are current by definition of the 304 — the host
-- asserted the document has not changed — so they are deliberately untouched;
-- only the fetch stamp, the expiry, and the validator move.
--
-- The guards mirror UpsertUserSessionClientFromCIMD's. A secret-bearing DCR
-- row, or a row that is not CIMD-resolved at all, is never written, so this
-- statement cannot push a row into violating the client_id_metadata_uri
-- CHECK constraints; such a collision surfaces as no-rows, which handlers
-- already map to invalid_client. Project scoping is intentionally absent for
-- the same reason as GetUserSessionClientByClientID: the OAuth surface is
-- public, and the id comes from a row the caller already resolved through
-- the issuer.
UPDATE user_session_clients
SET client_id_metadata_fetched_at = clock_timestamp(),
    client_id_metadata_cache_expires_at = clock_timestamp() + make_interval(secs => @cache_ttl_seconds::double precision),
    client_id_metadata_etag = sqlc.narg('client_id_metadata_etag'),
    updated_at = clock_timestamp()
WHERE id = @id
  AND client_id_metadata_uri IS NOT NULL
  AND client_secret_hash IS NULL
  AND deleted IS FALSE
RETURNING *;

-- name: PurgeUserSessionClientCIMDCache :one
-- Forces the next authorize to re-read, re-parse, and re-validate a CIMD
-- client's metadata document instead of serving the stored copy.
--
-- This is the purge lever for the cache: a document whose contents must stop
-- being honoured before its TTL lapses — a compromised or mistakenly
-- published redirect_uris set, a validation rule tightened after the row was
-- written — is dealt with by running this and letting the next authorize
-- refetch. The validator is cleared along with the expiry on purpose: leaving
-- it would make the refresh conditional, and a 304 would confirm the very
-- document being purged without the body ever being re-validated.
--
-- Revoking the client purges its cache as a side effect, since the lookup
-- behind every authorize filters on deleted IS FALSE and a miss forces an
-- unconditional fetch. This query exists for the case where the client should
-- keep working and only its stored document is suspect. It backs the
-- refreshUserSessionClientCIMD endpoint and is also run by hand.
--
-- Tenancy-scoped like every management-API mutation in this file, so the
-- generated method cannot touch another tenant's row even if a future caller
-- skips the ownership read. The client's own project_id is NULL for a client
-- registered against an organization-tier issuer, so the predicate has to
-- admit that tier here too or the refresh silently matches no rows.
UPDATE user_session_clients
SET client_id_metadata_cache_expires_at = NULL,
    client_id_metadata_etag = NULL,
    updated_at = clock_timestamp()
WHERE id = @id
  AND (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND client_id_metadata_uri IS NOT NULL
  AND deleted IS FALSE
RETURNING *;

-- name: UpdateUserSessionClientFromCIMD :one
-- Persists a freshly re-read metadata document onto an EXISTING CIMD row,
-- scoped by id so it can never insert. The refresh endpoint targets one row
-- an operator is looking at; persisting through the (issuer, client_id)
-- upsert instead would re-insert — and thereby silently resurrect — a client
-- revoked between the refresh's purge and this write, because the conflict
-- target is a partial unique index that only sees live rows. The guards
-- mirror UpdateUserSessionClientCIMDCache's plus the tenancy scoping every
-- management-API mutation in this file carries; a miss surfaces as no-rows,
-- which the refresh handler maps to not-found.
UPDATE user_session_clients
SET client_name = @client_name,
    redirect_uris = @redirect_uris,
    token_endpoint_auth_method = @token_endpoint_auth_method::text,
    client_jwks = sqlc.narg('client_jwks')::jsonb,
    client_jwks_uri = sqlc.narg('client_jwks_uri')::text,
    client_id_metadata_fetched_at = clock_timestamp(),
    client_id_metadata_cache_expires_at = clock_timestamp() + make_interval(secs => @cache_ttl_seconds::double precision),
    client_id_metadata_etag = sqlc.narg('client_id_metadata_etag'),
    updated_at = clock_timestamp()
WHERE id = @id
  AND (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND client_id_metadata_uri IS NOT NULL
  AND client_secret_hash IS NULL
  -- COALESCE for the same reason as the upsert: a NULL method is a legacy
  -- row, not a committed one, and must stay writable.
  AND NOT (
    COALESCE(token_endpoint_auth_method, '') = 'private_key_jwt'
    AND @token_endpoint_auth_method::text <> 'private_key_jwt'
  )
  AND deleted IS FALSE
RETURNING *;

-- name: SetUserSessionClientCIMDFetchedAt :one
-- Sets client_id_metadata_fetched_at to an explicit timestamp. Every
-- production writer stamps this column from clock_timestamp(), so a caller
-- that needs a row whose last successful read is in the past — the refresh
-- cooldown tests — supplies the aged value here. Guarded to CIMD rows like
-- the other client_id_metadata_* writers; a miss surfaces as no-rows rather
-- than silently stamping a DCR row.
UPDATE user_session_clients
SET client_id_metadata_fetched_at = @fetched_at
WHERE id = @id
  AND client_id_metadata_uri IS NOT NULL
  AND deleted IS FALSE
RETURNING *;

-- name: CreateUserSession :one
-- user_session_client_id binds the session to the DCR client that minted it.
-- The /token refresh path requires the same client to refresh; see
-- HandleToken's refresh_token grant.
--
-- The issuer is read under FOR KEY SHARE with the liveness predicate inside
-- the locking read, so a session minted while a migration or delete holds the
-- issuer waits for it and is then re-evaluated against the committed row: a
-- retired issuer yields no rows rather than a session stranded on a tombstone.
-- Transactions that lock other rows before minting take
-- LockLiveUserSessionIssuerForChildWrite first so this wait never sits behind
-- a lock the migration is queued on.
--
-- A non-null client must still be live and belong to this issuer. FOR SHARE
-- conflicts with a soft-delete, unlike the foreign key's KEY SHARE. If
-- issuance locks first, revocation's subsequent cascade sees the session;
-- if revocation locks first, this read rechecks liveness after the wait.
--
-- The sign-in link is kept only for a sign-in of the same organization
-- and user, read FOR SHARE so a concurrent revocation waits for this insert
-- and then soft-deletes it. A sign-in revoked other than by a single
-- sign-out, or fenced by a revocation cutoff, yields no rows: the grant must
-- not be minted.
WITH issuer AS (
    SELECT issuer.id, issuer.project_id, COALESCE(issuer.organization_id, project.organization_id) AS organization_id
    FROM user_session_issuers AS issuer
    LEFT JOIN projects AS project ON project.id = issuer.project_id
    WHERE issuer.id = @user_session_issuer_id
      AND issuer.deleted IS FALSE
    FOR KEY SHARE OF issuer
),
client AS (
    SELECT client.id
    FROM user_session_clients AS client
    JOIN issuer ON issuer.id = client.user_session_issuer_id
    WHERE client.id = sqlc.narg('user_session_client_id')::uuid
      AND client.deleted IS FALSE
    FOR SHARE OF client
),
sign_in AS (
    SELECT
        si.id,
        si.revoked_at,
        si.revoke_reason,
        EXISTS (
            SELECT 1
            FROM sign_in_revocation_cutoffs AS c
            WHERE c.organization_id = si.organization_id
              AND c.user_id = si.user_id
              AND c.cutoff_at >= LEAST(si.authenticated_at, COALESCE(si.idp_authenticated_at, si.authenticated_at))
        ) AS fenced
    FROM sign_ins AS si
    JOIN issuer ON si.organization_id = issuer.organization_id
    WHERE si.id = sqlc.narg('sign_in_id')
      AND si.user_id = sqlc.narg('sign_in_user_id')
    FOR SHARE OF si
)
INSERT INTO user_sessions (
    project_id,
    organization_id,
    user_session_issuer_id,
    user_session_client_id,
    subject_urn,
    authorizer_user_id,
    delegated_grants,
    delegated_grants_version,
    jti,
    refresh_token_hash,
    refresh_expires_at,
    expires_at,
    session_inactivity_timeout_seconds,
    session_absolute_expires_at,
    tool_selection,
    resource,
    sign_in_id,
    credential_id
)
SELECT
    issuer.project_id,
    issuer.organization_id,
    issuer.id,
    sqlc.narg('user_session_client_id')::uuid,
    @subject_urn,
    @authorizer_user_id,
    @delegated_grants,
    @delegated_grants_version,
    @jti,
    @refresh_token_hash,
    @refresh_expires_at,
    @expires_at,
    sqlc.narg('session_inactivity_timeout_seconds'),
    sqlc.narg('session_absolute_expires_at'),
    @tool_selection,
    sqlc.narg('resource'),
    (SELECT sign_in.id FROM sign_in),
    sqlc.narg('credential_id')
FROM issuer
WHERE (sqlc.narg('user_session_client_id')::uuid IS NULL OR EXISTS (SELECT 1 FROM client))
  AND NOT EXISTS (
    SELECT 1
    FROM sign_in
    WHERE sign_in.fenced
       OR (sign_in.revoked_at IS NOT NULL AND sign_in.revoke_reason IS DISTINCT FROM 'sign_out')
)
RETURNING *;

-- name: CreateUserSessionConsent :one
-- Tenancy is inherited from the client, read under FOR KEY SHARE with the
-- liveness predicate inside the locking read: a consent recorded while a
-- migration moves the client waits for it and then copies the client's
-- committed tenancy, and a revoked client yields no rows.
WITH client AS (
    SELECT client.id, client.project_id, client.organization_id
    FROM user_session_clients AS client
    WHERE client.id = @user_session_client_id
      AND client.deleted IS FALSE
    FOR KEY SHARE OF client
)
INSERT INTO user_session_consents (
    project_id,
    organization_id,
    subject_urn,
    user_session_client_id,
    remote_set_hash
)
SELECT
    client.project_id,
    client.organization_id,
    @subject_urn,
    client.id,
    @remote_set_hash
FROM client
RETURNING *;

-- name: ListUserSessionServerFacets :many
SELECT s.user_session_issuer_id::text AS value, iss.slug AS display_name, COUNT(*)::bigint AS count
FROM user_sessions AS s
JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
WHERE (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND iss.deleted IS FALSE
  AND s.deleted IS FALSE
GROUP BY s.user_session_issuer_id, iss.slug
ORDER BY count DESC, iss.slug ASC;

-- name: ListUserSessionClientFacets :many
SELECT c.id::text AS value, c.client_name AS display_name, COUNT(*)::bigint AS count
FROM user_sessions AS s
JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
JOIN user_session_clients AS c ON c.id = s.user_session_client_id
WHERE (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND iss.deleted IS FALSE
  AND c.deleted IS FALSE
  AND s.deleted IS FALSE
GROUP BY c.id, c.client_name
ORDER BY count DESC, c.client_name ASC;

-- name: ListUserSessionUserFacets :many
SELECT s.subject_urn::text AS value,
       COALESCE(u.display_name, u.email, s.subject_urn::text) AS display_name,
       COUNT(*)::bigint AS count
FROM user_sessions AS s
JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
LEFT JOIN users AS u ON u.id = split_part(s.subject_urn::text, ':', 2)
WHERE (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND iss.deleted IS FALSE
  AND s.deleted IS FALSE
  AND s.subject_urn::text LIKE 'user:%'
GROUP BY s.subject_urn, u.display_name, u.email
ORDER BY count DESC, display_name ASC;

-- name: TouchUserSessionLastUsed :exec
-- Records that this session's access token was presented on an MCP request.
-- Runs on the per-request auth path, so it is deliberately coalesced: the
-- cutoff means a session writes at most one row per cutoff window however many
-- requests it makes, and every other request matches no rows and only probes
-- user_sessions_user_session_issuer_id_jti_idx. Mirrors the claim-cutoff shape
-- used by the remote_sessions keepalive sweep.
UPDATE user_sessions
SET last_used_at = @now_ts::timestamptz
WHERE (project_id = @project_id::uuid OR (project_id IS NULL AND organization_id = @organization_id::text))
  AND user_session_issuer_id = @user_session_issuer_id
  AND jti = @jti
  AND deleted IS FALSE
  AND (last_used_at IS NULL OR last_used_at <= @used_cutoff::timestamptz);

-- name: ListRemoteSessionUpstreamsForSubjects :many
-- The outbound leg of the brokered connections on one page of user_sessions.
-- A user grant keeps its original issuer provenance even after same-tenant
-- re-consent. Show it under that issuer, or under another issuer that reaches
-- its registration through a live typed offer, not a compatibility link.
-- For an agent, only the exact pinned owner session is inventory evidence.
-- The compatibility parent for its FK is not authorization. Reauthorization
-- of that same owner session does not substitute another attached session.
-- Expiry is deliberately not filtered: refreshable grants retain lineage and
-- the existing view computes status without fetching or refreshing tokens.
-- Only the requesting actor is projected, never the attached owner identity.
-- EXISTS prevents duplicate rows for the same actor and upstream grant.
-- The projected user_session_issuer_id is the requesting issuer, which is the
-- key the caller indexes by.
-- Takes the page's pairs as parallel arrays rather than two independent IN
-- lists: filtering on subjects and issuers separately would return the cross
-- product, attributing one subject's upstream session to another subject who
-- happens to share an issuer.
-- Token material is never projected — only expiry metadata and a boolean for
-- whether a refresh grant exists.
-- Scoped by the binding issuer's tenancy, at whichever tier owns it: an
-- upstream established through an organization-level or global client, whose
-- project_id is NULL, still belongs to the tenant whose user_session_issuer
-- the client is bound to. Filtering
-- on the client's project would silently drop those upstreams and report a
-- brokered session as having none. A client that does carry a project must
-- still match, so a row that somehow paired one project's client with another
-- project's issuer stays invisible rather than being read as a shared one.
SELECT rs.id,
       pair.subject_urn::text AS subject_urn,
       usi.id AS user_session_issuer_id,
       rs.remote_session_client_id,
       rc.remote_session_issuer_id,
       ri.slug AS issuer_slug,
       rs.access_expires_at,
       rs.refresh_expires_at,
       -- The registration's session limits end the authorization locally even
       -- while the provider's deadlines are live, so Connections shows the
       -- grant as needing reconnection. The maximum duration is absolute and
       -- always applies; the inactivity deadline moves with use, so it is
       -- projected only once it has passed. Both are the grant's stored
       -- deadlines.
       LEAST(
         rs.authorization_expires_at,
         rs.session_expires_at,
         CASE WHEN rs.session_idle_expires_at <= now() THEN rs.session_idle_expires_at END
       )::timestamptz AS authorization_expires_at,
       -- Cast so sqlc types this as bool rather than interface{}; the token
       -- itself is never projected, only whether a refresh grant exists.
       ((rs.refresh_token_encrypted IS NOT NULL OR rs.refresh_token_org_encrypted IS NOT NULL))::boolean AS has_refresh_token,
       rs.last_used_at,
       rs.scopes
FROM remote_sessions AS rs
JOIN (
       SELECT unnest(@subject_urns::text[]) AS subject_urn,
              unnest(@issuer_ids::uuid[]) AS issuer_id
     ) AS pair
  ON (
    (pair.subject_urn NOT LIKE 'agent:%' AND rs.subject_urn = pair.subject_urn
      AND (rs.user_session_issuer_id = pair.issuer_id OR (
        pair.subject_urn LIKE 'user:%' AND EXISTS (
          SELECT 1 FROM user_session_issuers AS provenance
          LEFT JOIN projects AS source_project ON source_project.id = provenance.project_id
          WHERE provenance.id = rs.user_session_issuer_id
            AND (source_project.organization_id = @organization_id::text
                 OR (provenance.project_id IS NULL AND provenance.organization_id = @organization_id::text))
        ) AND EXISTS (
          SELECT 1 FROM mcp_auth_clients AS ac
          JOIN mcp_server_auth_clients AS offer ON offer.auth_client_id = ac.id
            AND offer.organization_id = ac.organization_id AND offer.deleted IS FALSE
          JOIN projects AS p ON p.id = offer.project_id AND p.organization_id = offer.organization_id AND p.deleted IS FALSE
          JOIN mcp_servers AS ms ON ms.id = offer.mcp_server_id AND ms.project_id = p.id AND ms.deleted IS FALSE
          JOIN remote_session_clients AS registration ON registration.id = ac.remote_session_client_id AND registration.deleted IS FALSE
          JOIN remote_session_issuers AS provider ON provider.id = registration.remote_session_issuer_id AND provider.deleted IS FALSE
          JOIN user_session_issuers AS target ON target.id = pair.issuer_id AND target.deleted IS FALSE
          WHERE ac.remote_session_client_id = rs.remote_session_client_id
            AND ac.organization_id = @organization_id::text AND ac.enabled AND ac.deleted IS FALSE
            AND (ac.project_id IS NULL OR ac.project_id = p.id)
            AND (registration.project_id = p.id OR (registration.project_id IS NULL AND (registration.organization_id IS NULL OR registration.organization_id = p.organization_id)))
            AND (provider.project_id = p.id OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = p.organization_id)))
            AND p.id = ANY(@project_ids::uuid[])
            AND (target.project_id = p.id OR (target.project_id IS NULL AND target.organization_id = p.organization_id))
            AND (
              (sqlc.narg('gateway_id')::uuid IS NULL AND (
                (NOT @gateway_inventory::boolean AND ms.user_session_issuer_id = target.id)
                OR (target.project_id IS NULL AND target.organization_id = p.organization_id)
              ))
              OR EXISTS (
                SELECT 1 FROM meta_mcp_server_members AS member
                JOIN meta_mcp_servers AS gateway ON gateway.id = member.meta_mcp_server_id
                  AND gateway.project_id = member.project_id AND gateway.deleted IS FALSE
                WHERE member.project_id = p.id AND member.mcp_server_id = ms.id AND member.deleted IS FALSE
                  AND gateway.user_session_issuer_id = target.id
                  AND (gateway.id = sqlc.narg('gateway_id')
                       OR (sqlc.narg('gateway_id')::uuid IS NULL AND NOT @gateway_inventory::boolean))
              )
            )
        )
      )))
    OR EXISTS (
      SELECT 1
      FROM principal_remote_session_bindings AS b
      JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
        AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
        AND a.owner_reassignment_required_at IS NULL
      JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
      JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
        AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
      JOIN remote_sessions AS s ON s.id = b.remote_session_id
        AND s.subject_urn = 'user:' || a.owner_user_id
        AND b.attached_by_subject_id = s.subject_urn
        AND s.remote_session_client_id = b.remote_session_client_id
      JOIN remote_session_clients AS c ON c.id = s.remote_session_client_id
      JOIN user_session_issuers AS target ON target.id = b.user_session_issuer_id
      JOIN user_session_issuers AS provenance ON provenance.id = s.user_session_issuer_id
      JOIN projects AS p ON p.id = b.project_id AND p.organization_id = b.organization_id AND p.deleted IS FALSE
      JOIN remote_session_issuers AS issuer ON issuer.id = c.remote_session_issuer_id
      WHERE b.project_id = ANY(@project_ids::uuid[])
        AND b.organization_id = @organization_id::text
        AND 'agent:' || b.principal_id::text = pair.subject_urn
        AND b.user_session_issuer_id = pair.issuer_id
        AND b.remote_session_client_id = rs.remote_session_client_id
        AND b.revoked_at IS NULL
        AND s.deleted IS FALSE
        AND c.deleted IS FALSE
        AND target.deleted IS FALSE
        AND provenance.deleted IS FALSE
        AND issuer.deleted IS FALSE
        AND (issuer.project_id = p.id OR (issuer.project_id IS NULL AND (issuer.organization_id IS NULL OR issuer.organization_id = p.organization_id)))
        AND (provenance.project_id = p.id OR (provenance.project_id IS NULL AND provenance.organization_id = @organization_id::text))
        AND (target.project_id = p.id OR (target.project_id IS NULL AND target.organization_id = @organization_id::text))
        AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
        AND s.id = rs.id
    )
  )
JOIN user_session_issuers AS usi ON usi.id = pair.issuer_id
JOIN remote_session_clients AS rc ON rc.id = rs.remote_session_client_id
JOIN remote_session_issuers AS ri ON ri.id = rc.remote_session_issuer_id
WHERE (usi.project_id = ANY(@project_ids::uuid[]) OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (rc.project_id = ANY(@project_ids::uuid[]) OR (rc.project_id IS NULL AND (rc.organization_id IS NULL OR rc.organization_id = @organization_id)))
  AND rs.deleted IS FALSE
  AND rc.deleted IS FALSE
  AND ri.deleted IS FALSE
  AND (ri.project_id = ANY(@project_ids::uuid[]) OR (ri.project_id IS NULL AND (ri.organization_id IS NULL OR ri.organization_id = @organization_id)))
ORDER BY ri.slug ASC, rs.id ASC;

-- name: ClearUserSessionClientAuthMethod :one
-- TEST FIXTURE ONLY. Never call this from application code: it un-sets the
-- security control the token endpoint branches on. It returns a client row
-- to the shape it had before token_endpoint_auth_method existed, so the
-- legacy NULL derivation and the NULL-safe refresh guards can be exercised.
UPDATE user_session_clients
SET token_endpoint_auth_method = NULL
WHERE id = @id
RETURNING *;

-- name: AdvanceOrganizationUserSessionIssuerVersionFixture :exec
-- Test fixture: invalidate in-flight login configuration without changing its identity.
UPDATE user_session_issuers SET updated_at = updated_at + interval '1 second'
WHERE id = @id AND organization_id = @organization_id AND project_id IS NULL;

-- name: ListWorkloadSessionLabels :many
-- Resolves the workloads behind one page of workload sessions into something
-- an operator can read: the issuer's name and URL, and the agent the workload
-- inherits its authority from.
--
-- Takes the page's workloads as parallel arrays so each issuer stays paired
-- with its own subject. A workload is the pair (issuer, subject); matching the
-- two independently would attribute one issuer's subject to another.
--
-- The issuer is read at the caller's own tiers only, so a project-tier issuer
-- belonging to a sibling project stays unnamed. The assignment and agent are
-- organization-scoped, like the workload principal they describe.
--
-- Liveness is a second lookup rather than the named one above: an issuer this
-- caller may not name can still be live, and deleting an issuer withdraws the
-- authority of every workload it vouched for. Matching ResolveWorkloadAgentAssignment,
-- an assignment under a deleted issuer resolves to no agent, so the row cannot
-- advertise authority the workload has already lost.
SELECT w.workload_issuer_id::uuid AS workload_issuer_id,
       w.subject::text AS subject,
       wi.name AS workload_issuer_name,
       wi.issuer AS workload_issuer_url,
       a.id AS agent_id,
       a.name AS agent_name,
       a.suspended_at AS agent_suspended_at,
       a.revoked_at AS agent_revoked_at
FROM (
       SELECT unnest(@workload_issuer_ids::uuid[]) AS workload_issuer_id,
              unnest(@subjects::text[]) AS subject
     ) AS w
LEFT JOIN workload_issuers AS wi
  ON wi.id = w.workload_issuer_id
  AND wi.organization_id = @organization_id::text
  AND (wi.project_id = ANY(@project_ids::uuid[]) OR wi.project_id IS NULL)
  AND wi.deleted IS FALSE
LEFT JOIN workload_issuers AS live
  ON live.id = w.workload_issuer_id
  AND live.organization_id = @organization_id::text
  AND live.deleted IS FALSE
LEFT JOIN workload_agent_assignments AS wa
  ON wa.organization_id = @organization_id::text
  AND wa.workload_issuer_id = w.workload_issuer_id
  AND wa.subject = w.subject
  AND wa.deleted IS FALSE
  AND live.id IS NOT NULL
LEFT JOIN agents AS a
  ON a.organization_id = wa.organization_id
  AND a.id = wa.agent_id
  AND a.deleted IS FALSE;

-- name: ListWorkloadSessionAdmissions :many
-- The admissions currently letting one page of workloads in, so an operator can
-- see every row they would have to withdraw to keep a workload out. A workload
-- admitted at both tiers reconnects through whichever one is left.
--
-- Tenancy matches WorkloadIdentityIsAdmitted: the caller's own project tier and
-- the organization tier, never a sibling project's. Admissions under a deleted
-- issuer admit nothing, so they are left out.
SELECT wia.workload_issuer_id,
       wia.subject,
       wia.id,
       wia.project_id,
       wia.name
FROM workload_identity_admissions AS wia
JOIN workload_issuers AS wi
  ON wi.organization_id = wia.organization_id
  AND wi.id = wia.workload_issuer_id
  AND wi.deleted IS FALSE
JOIN (
       SELECT unnest(@workload_issuer_ids::uuid[]) AS workload_issuer_id,
              unnest(@subjects::text[]) AS subject
     ) AS w
  ON w.workload_issuer_id = wia.workload_issuer_id
  AND w.subject = wia.subject
WHERE wia.organization_id = @organization_id::text
  AND (wia.project_id = ANY(@project_ids::uuid[]) OR wia.project_id IS NULL)
  AND wia.deleted IS FALSE
ORDER BY wia.project_id NULLS LAST, wia.created_at ASC, wia.id ASC;

-- name: LockSignInForGrant :one
-- Taken before a refresh claims its session row, so grant rotation locks
-- sign-ins before sessions in the same order revocation does.
SELECT
    si.id,
    si.revoked_at,
    si.revoke_reason,
    EXISTS (
        SELECT 1
        FROM sign_in_revocation_cutoffs AS c
        WHERE c.organization_id = si.organization_id
          AND c.user_id = si.user_id
          AND c.cutoff_at >= LEAST(si.authenticated_at, COALESCE(si.idp_authenticated_at, si.authenticated_at))
    ) AS fenced
FROM sign_ins AS si
WHERE si.id = @id
  AND si.organization_id = @organization_id
FOR SHARE OF si;

-- name: ListAssistantWorkloadRuntimeRoots :many
SELECT tb.original_trigger_id AS trigger_id
FROM trigger_workload_bindings tb
JOIN assistant_agent_bindings ab ON ab.id = tb.assistant_binding_id
  AND ab.organization_id = tb.organization_id AND ab.project_id = tb.project_id
  AND ab.generation = tb.assistant_binding_generation
JOIN trigger_instances t ON t.id = tb.trigger_id AND t.project_id = tb.project_id AND t.organization_id = tb.organization_id
WHERE tb.project_id = @project_id AND tb.organization_id = @organization_id
  AND ab.original_assistant_id = @assistant_id AND ab.deleted IS FALSE AND tb.deleted IS FALSE
  AND t.deleted IS FALSE AND t.status = 'active' AND t.definition_slug <> 'wake'
  AND t.target_kind = 'assistant' AND t.target_ref = ab.original_assistant_id::text
ORDER BY tb.original_trigger_id;

-- name: RecordIssuedAuthClientChoices :execrows
-- Persist validated typed picks without inferring from issuer links. Dashboard
-- minting may select the sole offered non-EMA client without an approval page;
-- the resolver still checks permission and readiness before releasing material.
-- An invalid pick never becomes a different choice or a no-auth choice. The
-- registration columns mirror the typed choice for storage compatibility.
WITH session_issuer AS (
    SELECT usi.id, usi.project_id, COALESCE(usi.organization_id, p.organization_id) AS organization_id
    FROM user_session_issuers AS usi
    LEFT JOIN projects AS p ON p.id = usi.project_id
    WHERE usi.id = @user_session_issuer_id AND usi.deleted IS FALSE
),
reachable AS (
    SELECT s.id, s.project_id, si.organization_id, s.remote_mcp_server_id, s.tunneled_mcp_server_id
    FROM mcp_servers AS s
    JOIN projects AS p ON p.id = s.project_id AND p.deleted IS FALSE
    JOIN session_issuer AS si ON si.organization_id = p.organization_id
    WHERE s.deleted IS FALSE
      AND (sqlc.narg('scope_mcp_server_ids')::uuid[] IS NULL
           OR s.id = ANY(sqlc.narg('scope_mcp_server_ids')::uuid[]))
      AND (sqlc.narg('exclude_mcp_server_ids')::uuid[] IS NULL
           OR NOT s.id = ANY(sqlc.narg('exclude_mcp_server_ids')::uuid[]))
      AND (s.remote_mcp_server_id IS NOT NULL OR s.tunneled_mcp_server_id IS NOT NULL)
      AND (s.user_session_issuer_id = si.id OR si.project_id IS NULL OR EXISTS (
        SELECT 1
        FROM meta_mcp_server_members AS m
        JOIN meta_mcp_servers AS g ON g.id = m.meta_mcp_server_id AND g.deleted IS FALSE
        WHERE m.mcp_server_id = s.id AND m.deleted IS FALSE AND g.user_session_issuer_id = si.id
      ))
),
picked AS (
    SELECT unnest(@picked_mcp_server_ids::uuid[]) AS mcp_server_id,
           NULLIF(unnest(@picked_auth_client_ids::uuid[]), '00000000-0000-0000-0000-000000000000'::uuid) AS auth_client_id,
           NULLIF(unnest(@picked_client_ids::uuid[]), '00000000-0000-0000-0000-000000000000'::uuid) AS registration_id,
           unnest(@picked_explicit::boolean[]) AS explicitly_chosen
),
offered AS (
    SELECT r.id AS mcp_server_id, ac.id, ac.attachment_scope, ac.client_type,
           ac.remote_session_client_id, reg.attachment_scope AS registration_scope,
           (reg.id IS NOT NULL AND rsi.id IS NOT NULL) AS registration_live,
           count(*) OVER (PARTITION BY r.id) AS offer_count
    FROM reachable AS r
    JOIN mcp_server_auth_clients AS l ON l.mcp_server_id = r.id
      AND l.project_id = r.project_id AND l.organization_id = r.organization_id AND l.deleted IS FALSE
    JOIN mcp_auth_clients AS ac ON ac.id = l.auth_client_id AND ac.organization_id = r.organization_id
      AND (ac.project_id IS NULL OR ac.project_id = r.project_id) AND ac.deleted IS FALSE AND ac.enabled
    LEFT JOIN remote_session_clients AS reg ON reg.id = ac.remote_session_client_id AND reg.deleted IS FALSE
      AND (reg.project_id = r.project_id
           OR (reg.project_id IS NULL AND (reg.organization_id IS NULL OR reg.organization_id = r.organization_id)))
    LEFT JOIN remote_session_issuers AS rsi ON rsi.id = reg.remote_session_issuer_id AND rsi.deleted IS FALSE
)
INSERT INTO upstream_client_selections (
    project_id, organization_id, credential_kind, credential_id, mcp_server_id,
    remote_session_client_id, client_attachment_scope, no_auth, auth_client_id, auth_client_attachment_scope, source
)
SELECT r.project_id, r.organization_id, 'user_session', @credential_id::uuid, r.id,
       chosen.remote_session_client_id, chosen.registration_scope, chosen.id IS NULL,
       chosen.id, chosen.attachment_scope, 'issuance'
FROM reachable AS r
LEFT JOIN picked AS pick ON pick.mcp_server_id = r.id
LEFT JOIN offered AS chosen ON chosen.mcp_server_id = r.id
  AND (chosen.remote_session_client_id IS NULL OR chosen.registration_live)
  AND (
    (pick.auth_client_id = chosen.id AND pick.registration_id IS NOT DISTINCT FROM chosen.remote_session_client_id
        AND (chosen.client_type <> 'ema' OR pick.explicitly_chosen))
    OR (pick.mcp_server_id IS NULL AND @allow_sole_offer::boolean AND chosen.offer_count = 1 AND chosen.client_type <> 'ema')
  )
WHERE chosen.id IS NOT NULL
   OR ((pick.mcp_server_id IS NULL OR (pick.auth_client_id IS NULL AND pick.registration_id IS NULL))
       AND NOT EXISTS (SELECT 1 FROM offered WHERE offered.mcp_server_id = r.id)
       -- Match GetAuthClientSelection's upstream_auth_pending check. Legacy
       -- setup evidence can prevent no-auth, but never chooses a credential.
       AND NOT (
         NOT EXISTS (
           SELECT 1
           FROM mcp_server_auth_clients AS pend_link
           WHERE pend_link.mcp_server_id = r.id
             AND pend_link.project_id = r.project_id
             AND pend_link.organization_id = r.organization_id
         )
         AND (
           EXISTS (
             SELECT 1
             FROM mcp_server_remote_session_clients AS pend_assoc
             JOIN remote_session_clients AS pend_client
               ON pend_client.id = pend_assoc.remote_session_client_id
              AND pend_client.attachment_scope = pend_assoc.client_attachment_scope
              AND pend_client.deleted IS FALSE
             JOIN remote_session_issuers AS pend_issuer
               ON pend_issuer.id = pend_client.remote_session_issuer_id
              AND pend_issuer.deleted IS FALSE
              AND (pend_issuer.project_id = pend_assoc.project_id
                   OR (pend_issuer.project_id IS NULL AND pend_issuer.organization_id = pend_assoc.organization_id)
                   OR (pend_issuer.project_id IS NULL AND pend_issuer.organization_id IS NULL))
             WHERE pend_assoc.mcp_server_id = r.id
               AND pend_assoc.project_id = r.project_id
               AND pend_assoc.organization_id = r.organization_id
               AND pend_assoc.deleted IS FALSE
           )
           OR EXISTS (
             SELECT 1
             FROM remote_mcp_server_headers AS pend_header
             JOIN remote_mcp_servers AS pend_source
               ON pend_source.id = pend_header.remote_mcp_server_id
              AND pend_source.project_id = r.project_id
              AND pend_source.deleted IS FALSE
             WHERE pend_header.remote_mcp_server_id = r.remote_mcp_server_id
               AND pend_header.deleted IS FALSE
               AND (lower(pend_header.name) = 'authorization' OR pend_header.value_from_request_header IS NOT NULL OR pend_header.is_secret)
           )
           OR EXISTS (
             SELECT 1
             FROM tunneled_mcp_server_headers AS pend_header
             JOIN tunneled_mcp_servers AS pend_source
               ON pend_source.id = pend_header.tunneled_mcp_server_id
              AND pend_source.project_id = r.project_id
              AND pend_source.deleted IS FALSE
             WHERE pend_header.tunneled_mcp_server_id = r.tunneled_mcp_server_id
               AND pend_header.deleted IS FALSE
               AND (lower(pend_header.name) = 'authorization' OR pend_header.value_from_request_header IS NOT NULL OR pend_header.is_secret)
           )
         )
       ))
ON CONFLICT (credential_kind, credential_id, mcp_server_id) WHERE deleted IS FALSE DO NOTHING;

-- name: RecordUpstreamClientSelections :execrows
-- Records, for one inbound credential, the upstream OAuth client it uses for
-- every MCP server it can reach, or an explicit no-auth choice. A NULL
-- scope_mcp_server_ids keeps issuance-wide reach; a supplied array restricts
-- recording to those servers, and an empty array records nothing.
-- exclude_mcp_server_ids leaves those servers without a row whatever else
-- would decide them, for servers issuance deferred until the person connects
-- them. An existing
-- client choice is never replaced. An existing no-auth choice is replaced
-- only once the server has an associated client and one is decided for the
-- credential: the no-auth choice is unusable by then, and recording the
-- decided client is what reconnecting would record.
--
-- Reach is a superset of what the credential is audience-bound to: every
-- proxied (remote or tunneled) server on the credential's user session
-- issuer, every proxied member of a gateway signing in through it, and, for an
-- organization issuer, every proxied server in the organization the
-- organization gateway serves. Hosted and unproxied servers keep serving from
-- the issuer's bindings, so they need no choice. A choice for a server the
-- credential is never presented to grants nothing, since the credential is
-- admitted on its own path before a choice is read.
--
-- A client is chosen when it is the server's single associated client that
-- the credential's issuer also binds, which is the client the issuer path
-- serves today. When the issuer binds several of the server's clients, the
-- one picked on the consent page (picked_mcp_server_ids and picked_client_ids,
-- parallel arrays) is chosen if it is still one of them; without a pick the
-- choice is left to a reconnection. A pick naming a typed auth client
-- (picked_auth_client_ids) records that client and its own registration when
-- the client is still enabled and offered by the server, whether or not the
-- issuer binds the registration: the consent page validated it. No-auth is chosen when the server has no
-- associated client: a server uses exactly the clients associated with it.
-- A server given a client later makes the no-auth choice unusable, so the
-- credential reconnects and records the client. A server whose associated
-- clients the credential's issuer binds none of is left without a row, a gap
-- that coverage reports and that a reconnection resolves; nothing is guessed.
-- While the upstream client choice stays authoritative, each choice recorded
-- here also names the typed auth client that serves it, when exactly one does
-- (see mapped below). That is how choices made between the auth client
-- backfill and enabling the typed resolver stay covered: issuance captures
-- them as it records them, and configuration changed since a run is picked up
-- by running the backfill again, which maps whatever is still unmapped.
-- An explicit typed pick on the consent page (picked_auth_client_ids) takes
-- precedence over the mapped client and is validated as before; the mapped
-- client only fills choices recorded without one. A recorded choice naming
-- any auth client, explicit or mapped, is never replaced here: only an
-- untyped no-auth choice is.
--
-- With typed_only, which the caller sets for an organization enforcing upstream
-- auth, upstream OAuth client associations decide nothing. A server's clients
-- are the registrations of the live, enabled remote_session and service_account
-- auth clients it offers, and no-auth is chosen when it offers no enabled
-- OAuth-backed auth client. The exact server offer supplies the registration
-- for automatic selection; no issuer-registration junction is consulted.
-- A registration counts only while it and its issuer are live and exactly one
-- offered client uses it, since a choice of a registration two clients share
-- names neither and the resolver serves it as ambiguous; that choice is left to
-- a pick.
WITH session_issuer AS (
    SELECT usi.id,
           usi.project_id,
           COALESCE(usi.organization_id, p.organization_id) AS organization_id
    FROM user_session_issuers AS usi
    LEFT JOIN projects AS p ON p.id = usi.project_id
    WHERE usi.id = @user_session_issuer_id
      AND usi.deleted IS FALSE
),
reachable AS (
    SELECT s.id, s.project_id
    FROM mcp_servers AS s
    JOIN projects AS p
      ON p.id = s.project_id
     AND p.deleted IS FALSE
    JOIN session_issuer AS si
      ON p.organization_id = si.organization_id
    WHERE s.deleted IS FALSE
      AND (sqlc.narg('scope_mcp_server_ids')::uuid[] IS NULL
           OR s.id = ANY(sqlc.narg('scope_mcp_server_ids')::uuid[]))
      AND (sqlc.narg('exclude_mcp_server_ids')::uuid[] IS NULL
           OR NOT s.id = ANY(sqlc.narg('exclude_mcp_server_ids')::uuid[]))
      AND (s.remote_mcp_server_id IS NOT NULL OR s.tunneled_mcp_server_id IS NOT NULL)
      AND (
        s.user_session_issuer_id = si.id
        OR si.project_id IS NULL
        OR EXISTS (
          SELECT 1
          FROM meta_mcp_server_members AS m
          JOIN meta_mcp_servers AS g
            ON g.id = m.meta_mcp_server_id
           AND g.deleted IS FALSE
          WHERE m.mcp_server_id = s.id
            AND m.deleted IS FALSE
            AND g.user_session_issuer_id = si.id
        )
      )
),
picked AS (
    -- The consent page's pick for each server, as parallel arrays.
    SELECT unnest(@picked_mcp_server_ids::uuid[]) AS mcp_server_id,
           unnest(@picked_client_ids::uuid[]) AS remote_session_client_id,
           NULLIF(unnest(@picked_auth_client_ids::uuid[]), '00000000-0000-0000-0000-000000000000'::uuid) AS auth_client_id
),
eligible AS (
    SELECT a.mcp_server_id,
           a.remote_session_client_id
    FROM mcp_server_remote_session_clients AS a
    JOIN reachable AS r
      ON r.id = a.mcp_server_id
    JOIN remote_session_clients AS c
      ON c.id = a.remote_session_client_id
     AND c.deleted IS FALSE
    WHERE a.deleted IS FALSE
      AND NOT @typed_only::boolean
    UNION ALL
    SELECT l.mcp_server_id,
           ac.remote_session_client_id
    FROM mcp_server_auth_clients AS l
    JOIN reachable AS r
      ON r.id = l.mcp_server_id
    JOIN mcp_auth_clients AS ac
      ON ac.id = l.auth_client_id
     AND ac.organization_id = l.organization_id
     AND (ac.project_id IS NULL OR ac.project_id = r.project_id)
     AND ac.deleted IS FALSE
     AND ac.enabled
     AND ac.client_type IN ('remote_session', 'service_account')
    JOIN remote_session_clients AS c
      ON c.id = ac.remote_session_client_id
     AND c.deleted IS FALSE
    JOIN remote_session_issuers AS rsi
      ON rsi.id = c.remote_session_issuer_id
     AND rsi.deleted IS FALSE
    WHERE l.deleted IS FALSE
      AND l.organization_id = (SELECT organization_id FROM session_issuer)
      AND @typed_only::boolean
    GROUP BY l.mcp_server_id, ac.remote_session_client_id
    HAVING count(DISTINCT ac.id) = 1
),
decided AS (
    SELECT r.id AS mcp_server_id,
           r.project_id,
           CASE WHEN pick.auth_client_id IS NOT NULL
                     AND pick.remote_session_client_id = '00000000-0000-0000-0000-000000000000'::uuid
                THEN NULL
                -- A picked typed client names its own registration, whether
                -- or not the issuer binds it for the server.
                WHEN pick.auth_client_id IS NOT NULL THEN (
                  SELECT ac.remote_session_client_id
                  FROM mcp_auth_clients AS ac
                  JOIN mcp_server_auth_clients AS link
                    ON link.auth_client_id = ac.id
                   AND link.mcp_server_id = r.id
                   AND link.organization_id = ac.organization_id
                   AND link.deleted IS FALSE
                  WHERE ac.id = pick.auth_client_id
                    AND ac.remote_session_client_id = pick.remote_session_client_id
                    AND ac.organization_id = (SELECT organization_id FROM session_issuer)
                    AND ac.deleted IS FALSE
                    AND ac.enabled
                )
                ELSE COALESCE(
             (
               SELECT CASE WHEN count(*) = 1 THEN (array_agg(e.remote_session_client_id))[1] END
               FROM eligible AS e
               WHERE e.mcp_server_id = r.id
             ),
             (
               SELECT e.remote_session_client_id
               FROM eligible AS e
               JOIN picked AS p
                 ON p.mcp_server_id = e.mcp_server_id
                AND p.remote_session_client_id = e.remote_session_client_id
               WHERE e.mcp_server_id = r.id
               LIMIT 1
             )
           ) END AS remote_session_client_id,
           CASE WHEN @typed_only::boolean THEN NOT EXISTS (
             SELECT 1
             FROM mcp_server_auth_clients AS l
             JOIN mcp_auth_clients AS ac
               ON ac.id = l.auth_client_id
              AND ac.organization_id = l.organization_id
              AND (ac.project_id IS NULL OR ac.project_id = r.project_id)
              AND ac.deleted IS FALSE
              AND ac.enabled
              AND ac.client_type NOT IN ('static_credential', 'pass_through')
             WHERE l.mcp_server_id = r.id
               AND l.organization_id = (SELECT organization_id FROM session_issuer)
               AND l.deleted IS FALSE
           ) ELSE NOT EXISTS (
             SELECT 1
             FROM mcp_server_remote_session_clients AS a
             WHERE a.mcp_server_id = r.id
               AND a.deleted IS FALSE
           ) END AS no_auth
    FROM reachable AS r
    LEFT JOIN picked AS pick ON pick.mcp_server_id = r.id
),
-- The typed auth client each decided choice names, by the rule the auth
-- client backfill maps recorded choices with, so a choice recorded now is the
-- choice the backfill would map: a client choice names the live, enabled
-- remote_session or service_account auth client of its registration linked
-- to the server, and a no-auth choice the server's linked, enabled
-- static_credential or pass_through client that carries exactly the server
-- source's current credential headers or, when the source has none, that an
-- administrator created or linked, while the server links no enabled
-- OAuth-backed client. A header client whose headers no longer match was
-- derived from a configuration since changed, so it is not the server's
-- headers: the choice is recorded unmapped, and the backfill maps it once it
-- has reconciled the clients. A choice is mapped only when exactly one such
-- client exists; otherwise it is recorded unmapped, as before, and coverage
-- reports it.
mapped AS (
    SELECT d.mcp_server_id,
           CASE WHEN count(ac.id) = 1 THEN (array_agg(ac.id))[1] END AS auth_client_id
    FROM decided AS d
    CROSS JOIN session_issuer AS si
    JOIN mcp_server_auth_clients AS l
      ON l.mcp_server_id = d.mcp_server_id
     AND l.deleted IS FALSE
    JOIN mcp_auth_clients AS ac
      ON ac.id = l.auth_client_id
     AND ac.organization_id = si.organization_id
     AND ac.deleted IS FALSE
     AND ac.enabled
    WHERE (d.remote_session_client_id IS NOT NULL
           AND ac.remote_session_client_id = d.remote_session_client_id
           AND ac.client_type IN ('remote_session', 'service_account'))
       OR (d.remote_session_client_id IS NULL
           AND d.no_auth
           AND ac.client_type IN ('static_credential', 'pass_through')
           -- The client carries the source's current credential headers,
           -- compared as stored. authclientbackfill.ListSelectionMappings
           -- repeats this comparison; the two must stay identical.
           AND (
             SELECT COALESCE(
                      cmp.client_headers = cmp.source_headers,
                      -- A source with no credential headers has none to carry. A
                      -- client or association an administrator created there is
                      -- the server's own configuration and mirrors nothing, as
                      -- GetAuthClientSelection reads it.
                      cmp.source_headers IS NULL
                      AND NOT (ac.source = 'backfill' AND NOT EXISTS (
                        SELECT 1
                        FROM mcp_server_auth_clients AS admin_link
                        WHERE admin_link.mcp_server_id = d.mcp_server_id
                          AND admin_link.auth_client_id = ac.id
                          AND admin_link.organization_id = ac.organization_id
                          AND admin_link.deleted IS FALSE
                          AND admin_link.source <> 'backfill'
                      ))
                    )
             FROM (
               SELECT (
                 SELECT string_agg(format('%L|%L|%L', lower(h.name), h.value, h.value_from_request_header), ',' ORDER BY lower(h.name), h.value, h.value_from_request_header)
                 FROM mcp_auth_client_headers AS h
                 WHERE h.auth_client_id = ac.id
                   AND h.deleted IS FALSE
               ) AS client_headers, (
                 SELECT string_agg(format('%L|%L|%L', lower(src.name), src.value, src.value_from_request_header), ',' ORDER BY lower(src.name), src.value, src.value_from_request_header)
                 FROM (
                   SELECT rh.name, rh.value, rh.value_from_request_header, rh.is_secret
                   FROM mcp_servers AS s
                   JOIN remote_mcp_servers AS r
                     ON r.id = s.remote_mcp_server_id
                    AND r.project_id = s.project_id
                    AND r.deleted IS FALSE
                   JOIN remote_mcp_server_headers AS rh
                     ON rh.remote_mcp_server_id = r.id
                    AND rh.deleted IS FALSE
                   WHERE s.id = d.mcp_server_id
                   UNION ALL
                   SELECT th.name, th.value, th.value_from_request_header, th.is_secret
                   FROM mcp_servers AS s
                   JOIN tunneled_mcp_servers AS t
                     ON t.id = s.tunneled_mcp_server_id
                    AND t.project_id = s.project_id
                    AND t.deleted IS FALSE
                   JOIN tunneled_mcp_server_headers AS th
                     ON th.tunneled_mcp_server_id = t.id
                    AND th.deleted IS FALSE
                   WHERE s.id = d.mcp_server_id
                 ) AS src
                 WHERE lower(src.name) = 'authorization' OR src.value_from_request_header IS NOT NULL OR src.is_secret
               ) AS source_headers
             ) AS cmp
           )
           AND NOT EXISTS (
             SELECT 1
             FROM mcp_server_auth_clients AS ol
             JOIN mcp_auth_clients AS other
               ON other.id = ol.auth_client_id
              AND other.organization_id = si.organization_id
              AND other.deleted IS FALSE
              AND other.enabled
             WHERE ol.mcp_server_id = d.mcp_server_id
               AND ol.deleted IS FALSE
               AND other.client_type IN ('remote_session', 'service_account', 'ema')
           ))
    GROUP BY d.mcp_server_id
),
-- The insert's foreign-key checks lock each server it records, in whatever
-- order the plan yields them, interleaved with locks on the clients each row
-- names. EMA writers (authclientbackfill.LockEMAWriterScope) lock every server
-- in a project FOR UPDATE in UUID order before its clients, so the servers
-- are locked here first, in that order, or the two deadlock.
locked_servers AS (
    SELECT s.id
    FROM mcp_servers AS s
    WHERE s.id IN (SELECT mcp_server_id FROM decided)
    ORDER BY s.id
    FOR KEY SHARE OF s
)
INSERT INTO upstream_client_selections (
    project_id,
    organization_id,
    credential_kind,
    credential_id,
    mcp_server_id,
    remote_session_client_id,
    client_attachment_scope,
    no_auth,
    auth_client_id,
    auth_client_attachment_scope,
    source
)
SELECT d.project_id,
       si.organization_id,
       @credential_kind::text,
       @credential_id::uuid,
       d.mcp_server_id,
       d.remote_session_client_id,
       chosen.attachment_scope,
       d.remote_session_client_id IS NULL AND auth_client.id IS NULL AND named.id IS NULL,
       COALESCE(auth_client.id, named.id),
       COALESCE(auth_client.attachment_scope, named.attachment_scope),
       @source::text
FROM decided AS d
JOIN locked_servers AS locked
  ON locked.id = d.mcp_server_id
CROSS JOIN session_issuer AS si
JOIN projects AS server_project
  ON server_project.id = d.project_id
LEFT JOIN remote_session_clients AS chosen
  ON chosen.id = d.remote_session_client_id
 AND chosen.deleted IS FALSE
 AND (chosen.project_id = server_project.id
      OR (chosen.project_id IS NULL AND chosen.organization_id = server_project.organization_id)
      OR (chosen.project_id IS NULL AND chosen.organization_id IS NULL))
LEFT JOIN picked AS pick ON pick.mcp_server_id = d.mcp_server_id
LEFT JOIN mcp_auth_clients AS auth_client
  ON auth_client.id = pick.auth_client_id
 AND auth_client.organization_id = si.organization_id
 AND (auth_client.project_id IS NULL OR auth_client.project_id = d.project_id)
 AND auth_client.deleted IS FALSE
 AND auth_client.enabled
 AND auth_client.remote_session_client_id IS NOT DISTINCT FROM d.remote_session_client_id
 AND auth_client.remote_session_client_id IS NOT DISTINCT FROM NULLIF(pick.remote_session_client_id, '00000000-0000-0000-0000-000000000000'::uuid)
 AND EXISTS (
   SELECT 1 FROM mcp_server_auth_clients AS link
   WHERE link.mcp_server_id = d.mcp_server_id
     AND link.auth_client_id = auth_client.id
     AND link.organization_id = si.organization_id
     AND link.deleted IS FALSE
 )
LEFT JOIN mapped AS m
  ON m.mcp_server_id = d.mcp_server_id
 AND pick.auth_client_id IS NULL
LEFT JOIN mcp_auth_clients AS named
  ON named.id = m.auth_client_id
WHERE (chosen.id IS NOT NULL
       OR (d.remote_session_client_id IS NULL AND (auth_client.id IS NOT NULL OR d.no_auth)))
  AND (pick.auth_client_id IS NULL OR auth_client.id IS NOT NULL)
ON CONFLICT (credential_kind, credential_id, mcp_server_id) WHERE deleted IS FALSE DO UPDATE
SET remote_session_client_id = EXCLUDED.remote_session_client_id,
    client_attachment_scope = EXCLUDED.client_attachment_scope,
    no_auth = FALSE,
    auth_client_id = EXCLUDED.auth_client_id,
    auth_client_attachment_scope = EXCLUDED.auth_client_attachment_scope,
    source = EXCLUDED.source,
    updated_at = clock_timestamp()
WHERE upstream_client_selections.no_auth
  AND upstream_client_selections.auth_client_id IS NULL
  AND upstream_client_selections.remote_session_client_id IS NULL
  AND EXCLUDED.remote_session_client_id IS NOT NULL;

-- name: RecordUpstreamClientSelectionsForCredentials :execrows
-- Records what RecordUpstreamClientSelections records, for several credential
-- lineages of one issuer at once: configuration changes and the offline
-- backfill decide existing credentials in bulk, while issuance keeps its own
-- statement. The decision must stay identical to that statement's. Duplicate
-- lineage IDs are processed once, and an empty array records nothing. A NULL
-- scope_mcp_server_ids keeps issuance-wide reach; a supplied array restricts
-- recording to those servers, and an empty array records nothing. An existing
-- client choice is never replaced. An existing no-auth choice is replaced
-- only once the server has an associated client and one is decided for the
-- credential: the no-auth choice is unusable by then, and recording the
-- decided client is what reconnecting would record.
--
-- Reach is a superset of what the credential is audience-bound to: every
-- proxied (remote or tunneled) server on the credential's user session
-- issuer, every proxied member of a gateway signing in through it, and, for an
-- organization issuer, every proxied server in the organization the
-- organization gateway serves. Hosted and unproxied servers keep serving from
-- the issuer's bindings, so they need no choice. A choice for a server the
-- credential is never presented to grants nothing, since the credential is
-- admitted on its own path before a choice is read.
--
-- A client is chosen when it is the server's single associated client that
-- the credential's issuer also binds, which is the client the issuer path
-- serves today. When the issuer binds several of the server's clients, the
-- one picked on the consent page (picked_mcp_server_ids and picked_client_ids,
-- parallel arrays) is chosen if it is still one of them; without a pick the
-- choice is left to a reconnection. A pick naming a typed auth client
-- (picked_auth_client_ids) records that client and its own registration when
-- the client is still enabled and offered by the server, whether or not the
-- issuer binds the registration: the consent page validated it. No-auth is chosen when the server has no
-- associated client: a server uses exactly the clients associated with it.
-- A server given a client later makes the no-auth choice unusable, so the
-- credential reconnects and records the client. A server whose associated
-- clients the credential's issuer binds none of is left without a row, a gap
-- that coverage reports and that a reconnection resolves; nothing is guessed.
-- While the upstream client choice stays authoritative, each choice recorded
-- here also names the typed auth client that serves it, when exactly one does
-- (see mapped below). That is how choices made between the auth client
-- backfill and enabling the typed resolver stay covered: issuance captures
-- them as it records them, and configuration changed since a run is picked up
-- by running the backfill again, which maps whatever is still unmapped.
-- An explicit typed pick on the consent page (picked_auth_client_ids) takes
-- precedence over the mapped client and is validated as before; the mapped
-- client only fills choices recorded without one. A recorded choice naming
-- any auth client, explicit or mapped, is never replaced here: only an
-- untyped no-auth choice is.
WITH credential_ids AS MATERIALIZED (
    SELECT DISTINCT unnest(@credential_ids::uuid[]) AS id
),
session_issuer AS (
    SELECT usi.id,
           usi.project_id,
           CASE WHEN usi.project_id IS NULL THEN usi.organization_id ELSE p.organization_id END AS organization_id
    FROM user_session_issuers AS usi
    LEFT JOIN projects AS p ON p.id = usi.project_id
    WHERE usi.id = @user_session_issuer_id
      AND usi.deleted IS FALSE
      AND (usi.project_id IS NULL OR p.deleted IS FALSE)
),
reachable AS MATERIALIZED (
    SELECT s.id, s.project_id
    FROM mcp_servers AS s
    JOIN projects AS p
      ON p.id = s.project_id
     AND p.deleted IS FALSE
    JOIN session_issuer AS si
      ON p.organization_id = si.organization_id
    WHERE s.deleted IS FALSE
      -- Skip discovery only when every requested lineage already has an
      -- immutable choice. An untyped no-auth choice remains eligible for
      -- replacement when OAuth becomes decided; guarded conflict updates still
      -- preserve each other lineage's explicit or immutable choice.
      AND EXISTS (
        SELECT 1 FROM credential_ids AS credential
        WHERE NOT EXISTS (
          SELECT 1 FROM upstream_client_selections AS existing
          WHERE existing.credential_kind = @credential_kind::text
            AND existing.credential_id = credential.id
            AND existing.mcp_server_id = s.id
            AND existing.organization_id = p.organization_id
            AND existing.deleted IS FALSE
            AND (NOT existing.no_auth
              OR existing.auth_client_id IS NOT NULL
              OR existing.remote_session_client_id IS NOT NULL)
        )
      )
      AND (sqlc.narg('scope_mcp_server_ids')::uuid[] IS NULL
           OR s.id = ANY(sqlc.narg('scope_mcp_server_ids')::uuid[]))
      AND (s.remote_mcp_server_id IS NOT NULL OR s.tunneled_mcp_server_id IS NOT NULL)
      AND (
        s.user_session_issuer_id = si.id
        OR si.project_id IS NULL
        OR EXISTS (
          SELECT 1
          FROM meta_mcp_server_members AS m
          JOIN meta_mcp_servers AS g
            ON g.id = m.meta_mcp_server_id
           AND g.deleted IS FALSE
          WHERE m.mcp_server_id = s.id
            AND m.deleted IS FALSE
            AND g.user_session_issuer_id = si.id
        )
      )
),
picked AS (
    -- The consent page's pick for each server, as parallel arrays.
    SELECT unnest(@picked_mcp_server_ids::uuid[]) AS mcp_server_id,
           unnest(@picked_client_ids::uuid[]) AS remote_session_client_id,
           NULLIF(unnest(@picked_auth_client_ids::uuid[]), '00000000-0000-0000-0000-000000000000'::uuid) AS auth_client_id
),
eligible AS (
    SELECT a.mcp_server_id,
           a.remote_session_client_id
    FROM mcp_server_remote_session_clients AS a
    JOIN reachable AS r
      ON r.id = a.mcp_server_id
    JOIN remote_session_clients AS c
      ON c.id = a.remote_session_client_id
     AND c.deleted IS FALSE
    WHERE a.deleted IS FALSE
      AND NOT @typed_only::boolean
    UNION ALL
    SELECT l.mcp_server_id,
           ac.remote_session_client_id
    FROM mcp_server_auth_clients AS l
    JOIN reachable AS r
      ON r.id = l.mcp_server_id
    JOIN mcp_auth_clients AS ac
      ON ac.id = l.auth_client_id
     AND ac.organization_id = l.organization_id
     AND (ac.project_id IS NULL OR ac.project_id = r.project_id)
     AND ac.deleted IS FALSE
     AND ac.enabled
     AND ac.client_type IN ('remote_session', 'service_account')
    JOIN remote_session_clients AS c
      ON c.id = ac.remote_session_client_id
     AND c.deleted IS FALSE
    JOIN remote_session_issuers AS rsi
      ON rsi.id = c.remote_session_issuer_id
     AND rsi.deleted IS FALSE
    WHERE l.deleted IS FALSE
      AND l.organization_id = (SELECT organization_id FROM session_issuer)
      AND @typed_only::boolean
      AND l.project_id = r.project_id
      AND (c.project_id = r.project_id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = l.organization_id)))
      AND (rsi.project_id = r.project_id OR (rsi.project_id IS NULL AND (rsi.organization_id IS NULL OR rsi.organization_id = l.organization_id)))
    GROUP BY l.mcp_server_id, ac.remote_session_client_id,
             CASE WHEN @typed_offer_repair::boolean THEN ac.id END
    HAVING @typed_offer_repair::boolean OR count(DISTINCT ac.id) = 1
),
decided AS MATERIALIZED (
    SELECT r.id AS mcp_server_id,
           r.project_id,
           CASE WHEN pick.auth_client_id IS NOT NULL
                     AND pick.remote_session_client_id = '00000000-0000-0000-0000-000000000000'::uuid
                THEN NULL
                -- A picked typed client names its own registration, whether
                -- or not the issuer binds it for the server.
                WHEN pick.auth_client_id IS NOT NULL THEN (
                  SELECT ac.remote_session_client_id
                  FROM mcp_auth_clients AS ac
                  JOIN mcp_server_auth_clients AS link
                    ON link.auth_client_id = ac.id
                   AND link.mcp_server_id = r.id
                   AND link.organization_id = ac.organization_id
                   AND link.deleted IS FALSE
                  WHERE ac.id = pick.auth_client_id
                    AND ac.remote_session_client_id = pick.remote_session_client_id
                    AND ac.organization_id = (SELECT organization_id FROM session_issuer)
                    AND ac.deleted IS FALSE
                    AND ac.enabled
                )
                ELSE COALESCE(
             (
               SELECT CASE WHEN count(*) = 1 THEN (array_agg(e.remote_session_client_id))[1] END
               FROM eligible AS e
               WHERE e.mcp_server_id = r.id
             ),
             (
               SELECT e.remote_session_client_id
               FROM eligible AS e
               JOIN picked AS p
                 ON p.mcp_server_id = e.mcp_server_id
                AND p.remote_session_client_id = e.remote_session_client_id
               WHERE e.mcp_server_id = r.id
               LIMIT 1
             )
           ) END AS remote_session_client_id,
           CASE WHEN @typed_only::boolean THEN NOT EXISTS (
             SELECT 1
             FROM mcp_server_auth_clients AS l
             JOIN mcp_auth_clients AS ac
               ON ac.id = l.auth_client_id
              AND ac.organization_id = l.organization_id
              AND (ac.project_id IS NULL OR ac.project_id = r.project_id)
              AND ac.deleted IS FALSE
              AND ac.enabled
              AND ac.client_type NOT IN ('static_credential', 'pass_through')
             WHERE l.mcp_server_id = r.id
               AND l.organization_id = (SELECT organization_id FROM session_issuer)
               AND l.deleted IS FALSE
           ) ELSE NOT EXISTS (
             SELECT 1
             FROM mcp_server_remote_session_clients AS a
             WHERE a.mcp_server_id = r.id
               AND a.deleted IS FALSE
           ) END AS no_auth
    FROM reachable AS r
    LEFT JOIN picked AS pick ON pick.mcp_server_id = r.id
),
-- The typed auth client each decided choice names, by the rule the auth
-- client backfill maps recorded choices with, so a choice recorded now is the
-- choice the backfill would map: a client choice names the live, enabled
-- remote_session or service_account auth client of its registration linked
-- to the server, and a no-auth choice the server's linked, enabled
-- static_credential or pass_through client that carries exactly the server
-- source's current credential headers or, when the source has none, that an
-- administrator created or linked, while the server links no enabled
-- OAuth-backed client. A header client whose headers no longer match was
-- derived from a configuration since changed, so it is not the server's
-- headers: the choice is recorded unmapped, and the backfill maps it once it
-- has reconciled the clients. A choice is mapped only when exactly one such
-- client exists; otherwise it is recorded unmapped, as before, and coverage
-- reports it.
mapped AS MATERIALIZED (
    SELECT d.mcp_server_id,
           CASE WHEN count(ac.id) = 1 THEN (array_agg(ac.id))[1] END AS auth_client_id
    FROM decided AS d
    CROSS JOIN session_issuer AS si
    JOIN mcp_server_auth_clients AS l
      ON l.mcp_server_id = d.mcp_server_id
     AND l.project_id = d.project_id
     AND l.organization_id = si.organization_id
     AND l.deleted IS FALSE
    JOIN mcp_auth_clients AS ac
      ON ac.id = l.auth_client_id
     AND ac.organization_id = si.organization_id
     AND (ac.project_id IS NULL OR ac.project_id = d.project_id)
     AND ac.deleted IS FALSE
     AND ac.enabled
    WHERE (d.remote_session_client_id IS NOT NULL
           AND ac.remote_session_client_id = d.remote_session_client_id
           AND ac.client_type IN ('remote_session', 'service_account'))
       OR (d.remote_session_client_id IS NULL
           AND d.no_auth
           AND ac.client_type IN ('static_credential', 'pass_through')
           -- The client carries the source's current credential headers,
           -- compared as stored. authclientbackfill.ListSelectionMappings
           -- repeats this comparison; the two must stay identical.
           AND (
             SELECT COALESCE(
                      cmp.client_headers = cmp.source_headers,
                      -- A source with no credential headers has none to carry. A
                      -- client or association an administrator created there is
                      -- the server's own configuration and mirrors nothing, as
                      -- GetAuthClientSelection reads it.
                      cmp.source_headers IS NULL
                      AND NOT (ac.source = 'backfill' AND NOT EXISTS (
                        SELECT 1
                        FROM mcp_server_auth_clients AS admin_link
                        WHERE admin_link.mcp_server_id = d.mcp_server_id
                          AND admin_link.auth_client_id = ac.id
                          AND admin_link.organization_id = ac.organization_id
                          AND admin_link.deleted IS FALSE
                          AND admin_link.source <> 'backfill'
                      ))
                    )
             FROM (
               SELECT (
                 SELECT string_agg(format('%L|%L|%L', lower(h.name), h.value, h.value_from_request_header), ',' ORDER BY lower(h.name), h.value, h.value_from_request_header)
                 FROM mcp_auth_client_headers AS h
                 WHERE h.auth_client_id = ac.id
                   AND h.deleted IS FALSE
               ) AS client_headers, (
                 SELECT string_agg(format('%L|%L|%L', lower(src.name), src.value, src.value_from_request_header), ',' ORDER BY lower(src.name), src.value, src.value_from_request_header)
                 FROM (
                   SELECT rh.name, rh.value, rh.value_from_request_header, rh.is_secret
                   FROM mcp_servers AS s
                   JOIN remote_mcp_servers AS r
                     ON r.id = s.remote_mcp_server_id
                    AND r.project_id = s.project_id
                    AND r.deleted IS FALSE
                   JOIN remote_mcp_server_headers AS rh
                     ON rh.remote_mcp_server_id = r.id
                    AND rh.deleted IS FALSE
                   WHERE s.id = d.mcp_server_id
                   UNION ALL
                   SELECT th.name, th.value, th.value_from_request_header, th.is_secret
                   FROM mcp_servers AS s
                   JOIN tunneled_mcp_servers AS t
                     ON t.id = s.tunneled_mcp_server_id
                    AND t.project_id = s.project_id
                    AND t.deleted IS FALSE
                   JOIN tunneled_mcp_server_headers AS th
                     ON th.tunneled_mcp_server_id = t.id
                    AND th.deleted IS FALSE
                   WHERE s.id = d.mcp_server_id
                 ) AS src
                 WHERE lower(src.name) = 'authorization' OR src.value_from_request_header IS NOT NULL OR src.is_secret
               ) AS source_headers
             ) AS cmp
           )
           AND NOT EXISTS (
             SELECT 1
             FROM mcp_server_auth_clients AS ol
             JOIN mcp_auth_clients AS other
               ON other.id = ol.auth_client_id
              AND other.organization_id = si.organization_id
              AND other.deleted IS FALSE
              AND other.enabled
             WHERE ol.mcp_server_id = d.mcp_server_id
               AND ol.deleted IS FALSE
               AND other.client_type IN ('remote_session', 'service_account', 'ema')
           ))
    GROUP BY d.mcp_server_id
)
INSERT INTO upstream_client_selections (
    project_id,
    organization_id,
    credential_kind,
    credential_id,
    mcp_server_id,
    remote_session_client_id,
    client_attachment_scope,
    no_auth,
    auth_client_id,
    auth_client_attachment_scope,
    source
)
SELECT d.project_id,
       si.organization_id,
       @credential_kind::text,
       credential.id,
       d.mcp_server_id,
       d.remote_session_client_id,
       chosen.attachment_scope,
       d.remote_session_client_id IS NULL AND auth_client.id IS NULL AND named.id IS NULL,
       COALESCE(auth_client.id, named.id),
       COALESCE(auth_client.attachment_scope, named.attachment_scope),
       @source::text
FROM decided AS d
CROSS JOIN session_issuer AS si
CROSS JOIN credential_ids AS credential
JOIN projects AS server_project
  ON server_project.id = d.project_id
LEFT JOIN remote_session_clients AS chosen
  ON chosen.id = d.remote_session_client_id
 AND chosen.deleted IS FALSE
 AND (chosen.project_id = server_project.id
      OR (chosen.project_id IS NULL AND chosen.organization_id = server_project.organization_id)
      OR (chosen.project_id IS NULL AND chosen.organization_id IS NULL))
LEFT JOIN picked AS pick ON pick.mcp_server_id = d.mcp_server_id
LEFT JOIN mcp_auth_clients AS auth_client
  ON auth_client.id = pick.auth_client_id
 AND auth_client.organization_id = si.organization_id
 AND (auth_client.project_id IS NULL OR auth_client.project_id = d.project_id)
 AND auth_client.deleted IS FALSE
 AND auth_client.enabled
 AND auth_client.remote_session_client_id IS NOT DISTINCT FROM d.remote_session_client_id
 AND auth_client.remote_session_client_id IS NOT DISTINCT FROM NULLIF(pick.remote_session_client_id, '00000000-0000-0000-0000-000000000000'::uuid)
 AND EXISTS (
   SELECT 1 FROM mcp_server_auth_clients AS link
   WHERE link.mcp_server_id = d.mcp_server_id
     AND link.auth_client_id = auth_client.id
     AND link.organization_id = si.organization_id
     AND link.deleted IS FALSE
 )
LEFT JOIN mapped AS m
  ON m.mcp_server_id = d.mcp_server_id
 AND pick.auth_client_id IS NULL
LEFT JOIN mcp_auth_clients AS named
  ON named.id = m.auth_client_id
WHERE (chosen.id IS NOT NULL
       OR (d.remote_session_client_id IS NULL AND (auth_client.id IS NOT NULL OR d.no_auth)))
  AND (pick.auth_client_id IS NULL OR auth_client.id IS NOT NULL)
  AND (NOT @typed_offer_repair::boolean OR d.remote_session_client_id IS NOT NULL OR named.id IS NOT NULL)
ON CONFLICT (credential_kind, credential_id, mcp_server_id) WHERE deleted IS FALSE DO UPDATE
SET remote_session_client_id = EXCLUDED.remote_session_client_id,
    client_attachment_scope = EXCLUDED.client_attachment_scope,
    no_auth = FALSE,
    auth_client_id = EXCLUDED.auth_client_id,
    auth_client_attachment_scope = EXCLUDED.auth_client_attachment_scope,
    source = EXCLUDED.source,
    updated_at = clock_timestamp()
WHERE upstream_client_selections.no_auth
  AND upstream_client_selections.auth_client_id IS NULL
  AND upstream_client_selections.remote_session_client_id IS NULL
  AND EXCLUDED.remote_session_client_id IS NOT NULL;

-- name: GetUpstreamClientSelection :one
-- One credential's choice for one MCP server, with whether it can still be
-- used: a chosen client and upstream must be live and still associated with
-- the server, the sign-in must be in scope, and a no-auth choice
-- holds only while the server has no associated client. A choice naming a
-- static_credential or pass_through auth client reads as no-auth, as it did
-- before the choice was mapped onto auth clients, whatever that client's
-- state: the typed resolver fails closed on it, this path does not.
-- An unusable choice is reported as such rather than replaced, so the caller
-- fails closed instead of switching clients.
-- ListUpstreamClientSelections repeats the usable expression; the two must
-- stay identical.
SELECT sel.remote_session_client_id,
       chosen.remote_session_issuer_id AS remote_session_issuer_id,
       (sel.no_auth OR headers_only.id IS NOT NULL)::boolean AS no_auth,
       sel.source,
       (
         CASE
           WHEN sel.no_auth OR headers_only.id IS NOT NULL THEN NOT EXISTS (
             SELECT 1
             FROM mcp_server_remote_session_clients AS a
             WHERE a.mcp_server_id = sel.mcp_server_id
               AND a.deleted IS FALSE
           )
           ELSE EXISTS (
             SELECT 1
             FROM mcp_server_remote_session_clients AS a
             JOIN remote_session_clients AS c
               ON c.id = a.remote_session_client_id
              AND c.deleted IS FALSE
             JOIN remote_session_issuers AS provider
               ON provider.id = c.remote_session_issuer_id AND NOT provider.deleted
             JOIN user_session_issuers AS sign_in
               ON sign_in.id = @user_session_issuer_id::uuid AND NOT sign_in.deleted
              AND (sign_in.project_id = sel.project_id OR (sign_in.project_id IS NULL AND sign_in.organization_id = sel.organization_id))
             WHERE a.mcp_server_id = sel.mcp_server_id
               AND a.remote_session_client_id = sel.remote_session_client_id
               AND a.project_id = sel.project_id AND a.organization_id = sel.organization_id
               AND a.deleted IS FALSE
           )
         END
       )::boolean AS usable
FROM upstream_client_selections AS sel
LEFT JOIN remote_session_clients AS chosen
  ON chosen.id = sel.remote_session_client_id
LEFT JOIN mcp_auth_clients AS headers_only
  ON headers_only.id = sel.auth_client_id
 AND sel.remote_session_client_id IS NULL
 AND headers_only.organization_id = sel.organization_id
 AND (headers_only.project_id IS NULL OR headers_only.project_id = sel.project_id)
 AND headers_only.client_type IN ('static_credential', 'pass_through')
WHERE sel.credential_kind = @credential_kind::text
  AND sel.credential_id = @credential_id::uuid
  AND sel.mcp_server_id = @mcp_server_id::uuid
  AND sel.organization_id = @organization_id::text
  AND sel.deleted IS FALSE;

-- name: ListUpstreamClientSelections :many
-- GetUpstreamClientSelection for several MCP servers at once, as a gateway
-- reads its members' choices. Servers without a choice have no row.
-- The usable expression repeats GetUpstreamClientSelection's; the two must
-- stay identical, since both callers fail closed on it.
SELECT sel.mcp_server_id,
       sel.remote_session_client_id,
       chosen.remote_session_issuer_id AS remote_session_issuer_id,
       (sel.no_auth OR headers_only.id IS NOT NULL)::boolean AS no_auth,
       sel.source,
       (
         CASE
           WHEN sel.no_auth OR headers_only.id IS NOT NULL THEN NOT EXISTS (
             SELECT 1
             FROM mcp_server_remote_session_clients AS a
             WHERE a.mcp_server_id = sel.mcp_server_id
               AND a.deleted IS FALSE
           )
           ELSE EXISTS (
             SELECT 1
             FROM mcp_server_remote_session_clients AS a
             JOIN remote_session_clients AS c
               ON c.id = a.remote_session_client_id
              AND c.deleted IS FALSE
             JOIN remote_session_issuers AS provider
               ON provider.id = c.remote_session_issuer_id AND NOT provider.deleted
             JOIN user_session_issuers AS sign_in
               ON sign_in.id = @user_session_issuer_id::uuid AND NOT sign_in.deleted
              AND (sign_in.project_id = sel.project_id OR (sign_in.project_id IS NULL AND sign_in.organization_id = sel.organization_id))
             WHERE a.mcp_server_id = sel.mcp_server_id
               AND a.remote_session_client_id = sel.remote_session_client_id
               AND a.project_id = sel.project_id AND a.organization_id = sel.organization_id
               AND a.deleted IS FALSE
           )
         END
       )::boolean AS usable
FROM upstream_client_selections AS sel
LEFT JOIN remote_session_clients AS chosen
  ON chosen.id = sel.remote_session_client_id
LEFT JOIN mcp_auth_clients AS headers_only
  ON headers_only.id = sel.auth_client_id
 AND sel.remote_session_client_id IS NULL
 AND headers_only.organization_id = sel.organization_id
 AND (headers_only.project_id IS NULL OR headers_only.project_id = sel.project_id)
 AND headers_only.client_type IN ('static_credential', 'pass_through')
WHERE sel.credential_kind = @credential_kind::text
  AND sel.credential_id = @credential_id::uuid
  AND sel.mcp_server_id = ANY(@mcp_server_ids::uuid[])
  AND sel.organization_id = @organization_id::text
  AND sel.deleted IS FALSE;

-- name: LockUserSessionConsentClient :one
-- Serializes remembered approval, automatic code issuance and withdrawal.
-- Remote inventory requests must finish before acquiring this lock.
SELECT cli.id
FROM user_session_clients AS cli
JOIN user_session_issuers AS iss ON iss.id = cli.user_session_issuer_id
WHERE cli.id = @user_session_client_id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND cli.deleted IS FALSE AND iss.deleted IS FALSE
FOR UPDATE OF cli;

-- name: RecordUserSessionConsent :one
INSERT INTO user_session_consents (project_id, organization_id, subject_urn, user_session_client_id, remote_set_hash)
SELECT cli.project_id, cli.organization_id, @subject_urn, cli.id, @remote_set_hash
FROM user_session_clients AS cli
JOIN user_session_issuers AS iss ON iss.id = cli.user_session_issuer_id
WHERE cli.id = @user_session_client_id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND cli.deleted IS FALSE AND iss.deleted IS FALSE
ON CONFLICT (subject_urn, user_session_client_id, remote_set_hash) WHERE deleted IS FALSE
DO UPDATE SET updated_at = clock_timestamp()
RETURNING *;

-- name: GetUserSessionConsentResource :one
SELECT r.*
FROM user_session_consent_resources AS r
JOIN user_session_consents AS c ON c.id = r.user_session_consent_id
JOIN user_session_clients AS cli ON cli.id = c.user_session_client_id
JOIN user_session_issuers AS iss ON iss.id = cli.user_session_issuer_id
WHERE r.project_id = @project_id::uuid
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND c.user_session_client_id = @user_session_client_id
  AND c.subject_urn = @subject_urn
  AND r.resource = @resource
  AND r.deleted IS FALSE AND c.deleted IS FALSE AND cli.deleted IS FALSE AND iss.deleted IS FALSE
ORDER BY r.created_at DESC, r.id DESC
LIMIT 1;

-- name: SupersedeUserSessionConsentResource :exec
-- A new explicit decision supersedes every older variant, including when
-- no complete inventory is available to save reusable evidence.
UPDATE user_session_consent_resources AS r
SET deleted_at = clock_timestamp()
FROM user_session_consents AS c, user_session_clients AS cli, user_session_issuers AS iss
WHERE r.user_session_consent_id = c.id
  AND cli.id = c.user_session_client_id AND iss.id = cli.user_session_issuer_id
  AND r.project_id = @project_id::uuid
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND c.user_session_client_id = @user_session_client_id
  AND c.subject_urn = @subject_urn AND r.resource = @resource
  AND r.deleted IS FALSE;

-- name: CreateUserSessionConsentResource :one
INSERT INTO user_session_consent_resources (
    project_id, user_session_consent_id, resource, inventory_hash,
    remote_set_hash, tool_selection, session_duration_hours
)
SELECT @project_id::uuid, c.id, @resource, @inventory_hash,
       @remote_set_hash, @tool_selection, @session_duration_hours
FROM user_session_consents AS c
JOIN user_session_clients AS cli ON cli.id = c.user_session_client_id
JOIN user_session_issuers AS iss ON iss.id = cli.user_session_issuer_id
WHERE c.id = @user_session_consent_id
  AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
  AND c.deleted IS FALSE AND cli.deleted IS FALSE AND iss.deleted IS FALSE
RETURNING *;

-- name: RevokeUserSessionConsentGroup :many
-- The caller holds the client's approval lock. Every saved variant is
-- withdrawn, without invalidating sessions or already-issued codes.
WITH revoked AS (
    UPDATE user_session_consents AS c SET deleted_at = clock_timestamp()
    FROM user_session_clients AS cli, user_session_issuers AS iss
    WHERE cli.id = c.user_session_client_id AND iss.id = cli.user_session_issuer_id
      AND (iss.project_id = @project_id::uuid OR (iss.project_id IS NULL AND iss.organization_id = @organization_id::text))
      AND c.user_session_client_id = @user_session_client_id AND c.subject_urn = @subject_urn
      AND c.deleted IS FALSE
    RETURNING c.*
), resources AS (
    UPDATE user_session_consent_resources AS r SET deleted_at = clock_timestamp()
    FROM revoked WHERE r.user_session_consent_id = revoked.id AND r.deleted IS FALSE
)
SELECT * FROM revoked;


-- name: CountLiveUserSessionConsentResourcesFixture :one
SELECT COUNT(*) FROM user_session_consent_resources
WHERE project_id = @project_id::uuid
  AND user_session_consent_id = ANY(@consent_ids::uuid[])
  AND deleted IS FALSE;

-- name: GetKitUserSessionIssuerByID :one
SELECT issuer.*
FROM user_session_issuers issuer
LEFT JOIN projects project ON project.id = issuer.project_id
WHERE issuer.id = @id AND issuer.deleted IS FALSE
  AND ((issuer.project_id = @project_id::uuid AND project.organization_id = @organization_id::text)
    OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text));

-- name: GetGatewaySessionScope :one
SELECT g.project_id, g.user_session_issuer_id
FROM meta_mcp_servers g
JOIN projects p ON p.id = g.project_id AND p.organization_id = g.organization_id AND p.deleted IS FALSE
WHERE g.id = @gateway_id AND g.organization_id = @organization_id AND g.deleted IS FALSE;

-- name: ListGatewaySessionEndpoints :many
SELECT e.slug, e.is_domain_root, d.domain
FROM mcp_endpoints e
JOIN meta_mcp_servers g ON g.id = e.meta_mcp_server_id AND g.project_id = e.project_id
LEFT JOIN custom_domains d ON d.id = e.custom_domain_id AND d.organization_id = g.organization_id AND d.deleted IS FALSE
WHERE e.meta_mcp_server_id = @gateway_id AND e.project_id = @project_id
AND g.organization_id = @organization_id AND e.deleted IS FALSE AND g.deleted IS FALSE;

-- name: ListGatewaySessionProjects :many
SELECT id FROM projects WHERE organization_id = @organization_id AND deleted IS FALSE;

-- name: ListGatewaySessions :many
-- Only authorized tenant/project identifiers reach this query. Issuer-scoped
-- sessions authorize all endpoints using that issuer; resource-bound sessions
-- authorize only the selected gateway's endpoint URLs.
WITH members AS (
SELECT ms.id, p.id AS project_id, ac.remote_session_client_id
 FROM mcp_servers ms
 JOIN projects p ON p.id = ms.project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE
 JOIN mcp_server_auth_clients offer ON offer.mcp_server_id = ms.id
   AND offer.project_id = ms.project_id AND offer.organization_id = p.organization_id AND offer.deleted IS FALSE
 JOIN mcp_auth_clients ac ON ac.id = offer.auth_client_id AND ac.organization_id = p.organization_id
   AND (ac.project_id IS NULL OR ac.project_id = p.id) AND ac.enabled AND ac.deleted IS FALSE
 WHERE ms.deleted IS FALSE AND ms.project_id = ANY(@project_ids::uuid[])
 AND (sqlc.narg('gateway_id')::uuid IS NULL OR EXISTS (
   SELECT 1 FROM meta_mcp_server_members m WHERE m.meta_mcp_server_id = sqlc.narg('gateway_id')
   AND m.project_id = ms.project_id AND m.mcp_server_id = ms.id AND m.deleted IS FALSE
 ))
)
SELECT s.id, s.user_session_issuer_id, s.user_session_client_id, s.subject_urn, s.jti,
       s.refresh_expires_at, s.expires_at, s.last_used_at,
       s.created_at, s.updated_at, s.deleted_at, s.deleted,
       iss.slug AS issuer_slug,
       c.client_name AS client_name,
       -- A dashboard mint stores no user_session_clients row. The refresh-token
       -- sentinel (sessiontokens.DashboardMintRefreshTokenHashPrefix) is the
       -- only mark, and the view turns it into FirstPartyClientName. Real
       -- refresh hashes are base64url and cannot contain ':', so the prefix
       -- cannot match one of those.
       COALESCE(s.refresh_token_hash LIKE 'dashboard-mint:%', false)::boolean AS dashboard_mint,
       c.client_id_metadata_uri AS client_id_metadata_uri,
       c.token_endpoint_auth_method AS client_token_endpoint_auth_method,
       -- Whether the client stores a secret, never the hash itself: the
       -- credential kind cannot be derived from the declared method alone (a
       -- method predating the column resolves by whether a secret is on the
       -- row), and the management API must not carry the hash.
       (c.client_secret_hash IS NOT NULL)::boolean AS client_has_secret,
       u.display_name AS user_display_name,
       u.email AS user_email,
       u.photo_url AS user_photo_url,
       k.name AS api_key_name
FROM user_sessions AS s
JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
LEFT JOIN user_session_clients AS c ON c.id = s.user_session_client_id AND c.organization_id = s.organization_id
LEFT JOIN users AS u
  ON s.subject_urn::text LIKE 'user:%'
  AND u.id = split_part(s.subject_urn::text, ':', 2)
  AND u.deleted_at IS NULL
LEFT JOIN api_keys AS k
  ON k.id = CASE
             WHEN s.subject_urn::text LIKE 'apikey:%'
             THEN split_part(s.subject_urn::text, ':', 2)::uuid
           END
  AND k.organization_id = s.organization_id
LEFT JOIN agents agent ON s.subject_urn::text = 'agent:' || agent.id::text AND agent.organization_id = @organization_id AND agent.deleted IS FALSE
WHERE s.organization_id = @organization_id
 AND iss.organization_id = @organization_id AND iss.deleted IS FALSE
 AND s.user_session_issuer_id = ANY(@issuer_ids::uuid[])
 AND (s.resource IS NULL OR s.resource = ANY(@resources::text[]))
 AND CASE @status::text
   WHEN 'active' THEN s.deleted IS FALSE AND s.refresh_expires_at > now()
   WHEN 'expired' THEN s.deleted IS FALSE AND s.refresh_expires_at <= now()
   WHEN 'revoked' THEN s.deleted IS TRUE
   ELSE TRUE END
 AND (@search::text = '' OR strpos(lower(s.subject_urn::text || ' ' || COALESCE(u.display_name, '') || ' ' || COALESCE(u.email, '') || ' ' || COALESCE(k.name, '') || ' ' || COALESCE(agent.name, '')), lower(@search)) > 0)
 AND (sqlc.narg('created_after')::timestamptz IS NULL OR s.created_at >= sqlc.narg('created_after'))
 AND (sqlc.narg('created_before')::timestamptz IS NULL OR s.created_at < sqlc.narg('created_before'))
 AND ((sqlc.narg('server_id')::uuid IS NULL AND sqlc.narg('provider_id')::uuid IS NULL) OR EXISTS (
 SELECT 1
FROM remote_sessions AS rs
JOIN LATERAL (SELECT s.subject_urn::text AS subject_urn, s.user_session_issuer_id AS issuer_id) AS pair
  ON (
    (pair.subject_urn NOT LIKE 'agent:%' AND rs.subject_urn = pair.subject_urn
      AND (rs.user_session_issuer_id = pair.issuer_id OR (
        pair.subject_urn LIKE 'user:%' AND EXISTS (
          SELECT 1 FROM user_session_issuers AS provenance
          LEFT JOIN projects AS source_project ON source_project.id = provenance.project_id
          WHERE provenance.id = rs.user_session_issuer_id
            AND (source_project.organization_id = @organization_id::text
                 OR (provenance.project_id IS NULL AND provenance.organization_id = @organization_id::text))
        ) AND EXISTS (
          SELECT 1 FROM members
          JOIN remote_session_clients AS registration ON registration.id = members.remote_session_client_id AND registration.deleted IS FALSE
          JOIN remote_session_issuers AS provider ON provider.id = registration.remote_session_issuer_id AND provider.deleted IS FALSE
          WHERE registration.id = rs.remote_session_client_id
            AND (sqlc.narg('server_id')::uuid IS NULL OR members.id = sqlc.narg('server_id'))
            AND (registration.project_id = members.project_id OR (registration.project_id IS NULL AND (registration.organization_id IS NULL OR registration.organization_id = @organization_id::text)))
            AND (provider.project_id = members.project_id OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = @organization_id::text)))
        )
      )))
    OR EXISTS (
      SELECT 1
      FROM principal_remote_session_bindings AS b
      JOIN agents AS a ON a.id = b.principal_id AND a.organization_id = b.organization_id
        AND a.deleted IS FALSE AND a.revoked_at IS NULL AND a.suspended_at IS NULL
        AND a.owner_reassignment_required_at IS NULL
      JOIN users AS owner ON owner.id = a.owner_user_id AND owner.deleted_at IS NULL
      JOIN organization_user_relationships AS membership ON membership.organization_id = a.organization_id
        AND membership.user_id = a.owner_user_id AND membership.deleted_at IS NULL
      JOIN remote_sessions AS attached ON attached.id = b.remote_session_id
        AND attached.subject_urn = 'user:' || a.owner_user_id
        AND b.attached_by_subject_id = attached.subject_urn
        AND attached.remote_session_client_id = b.remote_session_client_id
      JOIN remote_session_clients AS c ON c.id = attached.remote_session_client_id
      JOIN user_session_issuers AS target ON target.id = b.user_session_issuer_id
      JOIN user_session_issuers AS provenance ON provenance.id = attached.user_session_issuer_id
      JOIN projects AS p ON p.id = b.project_id AND p.organization_id = b.organization_id AND p.deleted IS FALSE
      JOIN remote_session_issuers AS issuer ON issuer.id = c.remote_session_issuer_id
      WHERE b.project_id = ANY(@project_ids::uuid[])
        AND b.organization_id = @organization_id::text
        AND 'agent:' || b.principal_id::text = pair.subject_urn
        AND b.user_session_issuer_id = pair.issuer_id
        AND b.remote_session_client_id = rs.remote_session_client_id
        AND b.revoked_at IS NULL
        AND attached.deleted IS FALSE
        AND c.deleted IS FALSE
        AND target.deleted IS FALSE
        AND provenance.deleted IS FALSE
        AND issuer.deleted IS FALSE
        AND (issuer.project_id = p.id OR (issuer.project_id IS NULL AND (issuer.organization_id IS NULL OR issuer.organization_id = p.organization_id)))
        AND (provenance.project_id = p.id OR (provenance.project_id IS NULL AND provenance.organization_id = @organization_id::text))
        AND (target.project_id = p.id OR (target.project_id IS NULL AND target.organization_id = @organization_id::text))
        AND (c.project_id = p.id OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
        AND attached.id = rs.id
    )
  )
JOIN user_session_issuers AS usi ON usi.id = pair.issuer_id
JOIN remote_session_clients AS rc ON rc.id = rs.remote_session_client_id
JOIN remote_session_issuers AS ri ON ri.id = rc.remote_session_issuer_id
WHERE (usi.project_id = ANY(@project_ids::uuid[]) OR (usi.project_id IS NULL AND usi.organization_id = @organization_id::text))
  AND (rc.project_id = ANY(@project_ids::uuid[]) OR (rc.project_id IS NULL AND (rc.organization_id IS NULL OR rc.organization_id = @organization_id)))
  AND rs.deleted IS FALSE
  AND rc.deleted IS FALSE
  AND ri.deleted IS FALSE
  AND (ri.project_id = ANY(@project_ids::uuid[]) OR (ri.project_id IS NULL AND (ri.organization_id IS NULL OR ri.organization_id = @organization_id)))

 AND (sqlc.narg('provider_id')::uuid IS NULL OR rc.remote_session_issuer_id = sqlc.narg('provider_id'))
 AND (sqlc.narg('server_id')::uuid IS NULL OR EXISTS (
 SELECT 1 FROM members WHERE members.id = sqlc.narg('server_id') AND members.remote_session_client_id = rc.id
 ))
 ))
 AND (sqlc.narg('cursor_id')::uuid IS NULL OR
 CASE WHEN @sort::text IN ('oldest', 'expiry') THEN
 (CASE @sort::text WHEN 'last_used' THEN COALESCE(s.last_used_at, '0001-01-01'::timestamptz) WHEN 'expiry' THEN s.refresh_expires_at ELSE s.created_at END, s.id) > (sqlc.narg('cursor_time')::timestamptz, sqlc.narg('cursor_id')::uuid)
 ELSE (CASE @sort::text WHEN 'last_used' THEN COALESCE(s.last_used_at, '0001-01-01'::timestamptz) WHEN 'expiry' THEN s.refresh_expires_at ELSE s.created_at END, s.id) < (sqlc.narg('cursor_time')::timestamptz, sqlc.narg('cursor_id')::uuid) END)
 ORDER BY
 CASE WHEN @sort::text IN ('oldest','expiry') THEN CASE @sort::text WHEN 'last_used' THEN COALESCE(s.last_used_at, '0001-01-01'::timestamptz) WHEN 'expiry' THEN s.refresh_expires_at ELSE s.created_at END END ASC,
 CASE WHEN @sort::text NOT IN ('oldest','expiry') THEN CASE @sort::text WHEN 'last_used' THEN COALESCE(s.last_used_at, '0001-01-01'::timestamptz) WHEN 'expiry' THEN s.refresh_expires_at ELSE s.created_at END END DESC,
 CASE WHEN @sort::text IN ('oldest','expiry') THEN s.id END ASC,
 CASE WHEN @sort::text NOT IN ('oldest','expiry') THEN s.id END DESC
 LIMIT @limit_value;

-- name: ListGatewaySessionFacets :many
-- Configuration facets are complete, independent of session pages and filters.
WITH members AS (
SELECT ms.id, ms.name, ac.remote_session_client_id
 FROM mcp_servers ms
 JOIN projects p ON p.id = ms.project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE
 JOIN mcp_server_auth_clients offer ON offer.mcp_server_id = ms.id
   AND offer.project_id = ms.project_id AND offer.organization_id = p.organization_id AND offer.deleted IS FALSE
 JOIN mcp_auth_clients ac ON ac.id = offer.auth_client_id AND ac.organization_id = p.organization_id
   AND (ac.project_id IS NULL OR ac.project_id = p.id) AND ac.enabled AND ac.deleted IS FALSE
 WHERE ms.deleted IS FALSE AND ms.project_id = ANY(@project_ids::uuid[])
 AND (sqlc.narg('gateway_id')::uuid IS NULL OR EXISTS (
   SELECT 1 FROM meta_mcp_server_members m WHERE m.meta_mcp_server_id = sqlc.narg('gateway_id')
   AND m.project_id = ms.project_id AND m.mcp_server_id = ms.id AND m.deleted IS FALSE
 ))
)
SELECT DISTINCT members.id AS server_id, members.name AS server_name,
 ri.id AS provider_id, ri.slug AS provider_name
FROM members
JOIN remote_session_clients rc ON rc.id = members.remote_session_client_id AND rc.deleted IS FALSE
JOIN remote_session_issuers ri ON ri.id = rc.remote_session_issuer_id AND ri.deleted IS FALSE
WHERE (rc.project_id = ANY(@project_ids::uuid[]) OR (rc.project_id IS NULL AND (rc.organization_id IS NULL OR rc.organization_id = @organization_id)))
 AND (ri.project_id = ANY(@project_ids::uuid[]) OR (ri.project_id IS NULL AND (ri.organization_id IS NULL OR ri.organization_id = @organization_id)))
ORDER BY members.name, members.id, ri.slug, ri.id;

-- name: ListGatewaySessionIssuers :many
-- Keep existing organization authorizations visible even when several issuers
-- temporarily make the gateway unavailable for new connections.
SELECT id FROM user_session_issuers
WHERE organization_id = @organization_id AND project_id IS NULL AND deleted IS FALSE;

-- name: GetReconnectSessionPolicy :one
-- Resolve the original credential across refresh rotation, without reviving
-- revoked/expired connections or borrowing another client's catalogue.
-- Sessions from an organization-wide issuer have no project and may reconnect
-- through any project's gateway in that organization.
SELECT us.tool_selection
FROM user_sessions AS us
JOIN user_session_clients AS c ON c.id = us.user_session_client_id
WHERE COALESCE(us.credential_id, us.id) = @credential_id::uuid
  AND us.user_session_issuer_id = @user_session_issuer_id::uuid
  AND us.organization_id = @organization_id::text
  AND (us.project_id IS NULL OR us.project_id = sqlc.narg('project_id')::uuid)
  AND c.user_session_issuer_id = us.user_session_issuer_id
  AND us.subject_urn = @subject_urn
  AND c.client_id = @client_id::text
  AND c.deleted IS FALSE
  AND us.deleted IS FALSE
  AND (us.expires_at > clock_timestamp() OR us.refresh_expires_at > clock_timestamp())
ORDER BY us.created_at DESC
LIMIT 1
FOR UPDATE OF us;

-- name: SoftDeleteReconnectUpstreamChoices :exec
-- Retire only active choices in the reviewed scope; preserve prior history.
UPDATE upstream_client_selections
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE credential_kind = 'user_session'
  AND credential_id = @credential_id::uuid
  AND organization_id = @organization_id::text
  AND mcp_server_id = ANY(@mcp_server_ids::uuid[])
  AND deleted IS FALSE;

-- name: UpdateReconnectSessionPolicy :many
UPDATE user_sessions AS us SET tool_selection = @tool_selection, updated_at = clock_timestamp()
WHERE COALESCE(us.credential_id, us.id) = @credential_id::uuid
  AND us.user_session_issuer_id = @user_session_issuer_id::uuid
  AND us.organization_id = @organization_id::text
  AND (us.project_id IS NULL OR us.project_id = sqlc.narg('project_id')::uuid)
  AND us.subject_urn = @subject_urn
  AND us.tool_selection -> 'catalog' ->> 'id' = @catalog_id::text
  AND EXISTS (SELECT 1 FROM user_session_clients AS c
    WHERE c.id = us.user_session_client_id AND c.client_id = @client_id::text
      AND c.user_session_issuer_id = us.user_session_issuer_id AND c.deleted IS FALSE)
  AND us.deleted IS FALSE
  AND (us.expires_at > clock_timestamp() OR us.refresh_expires_at > clock_timestamp())
RETURNING us.jti;

-- name: SeedWorkloadAgentAssignmentFixture :exec
-- Test fixture: workload identity writes belong to the workload identity
-- management API.
INSERT INTO workload_agent_assignments (organization_id, workload_issuer_id, subject, agent_id)
VALUES (@organization_id, @workload_issuer_id, @subject, @agent_id);

-- name: SeedWorkloadAdmissionFixture :one
INSERT INTO workload_identity_admissions (organization_id, project_id, workload_issuer_id, subject, name)
VALUES (@organization_id, sqlc.narg(project_id), @workload_issuer_id, @subject, @name)
RETURNING id;

-- name: WithdrawWorkloadAdmissionFixture :exec
UPDATE workload_identity_admissions SET deleted_at = clock_timestamp() WHERE id = @id;

-- name: SetUserSessionIssuerLifetimeFixture :exec
-- Test fixture: sets an issuer's session duration and inactivity timeout
-- directly, without the management API's validation and permission checks.
UPDATE user_session_issuers
SET session_duration = @session_duration,
    session_inactivity_timeout_seconds = sqlc.narg('session_inactivity_timeout_seconds')
WHERE id = @id AND project_id = @project_id;

-- name: ListUserSessionIssuerConsolidationSummaries :many
-- For each of the organization's issuers in issuer_ids: the live MCP servers
-- and meta MCP servers attached to it, counted as
-- ListOrganizationManagedUserSessionIssuerMCPServers lists them; how many of
-- those MCP servers are hosted; and whether Platform MCP setup created it. A
-- project-specific issuer's tenancy is read through its live project, as
-- ListOrganizationUserSessionIssuers reads it.
SELECT
    issuer.id,
    (
        SELECT COUNT(*)
        FROM mcp_servers AS server
        JOIN projects AS project ON project.id = server.project_id
        WHERE server.user_session_issuer_id = issuer.id
          AND server.deleted IS FALSE
          AND project.organization_id = @organization_id::text
          AND project.deleted IS FALSE
    ) + (
        SELECT COUNT(*)
        FROM meta_mcp_servers AS meta_server
        JOIN projects AS project ON project.id = meta_server.project_id
        WHERE meta_server.user_session_issuer_id = issuer.id
          AND meta_server.deleted IS FALSE
          AND project.organization_id = @organization_id::text
          AND project.deleted IS FALSE
    ) AS mcp_server_count,
    (
        SELECT COUNT(*)
        FROM mcp_servers AS server
        JOIN projects AS project ON project.id = server.project_id
        WHERE server.user_session_issuer_id = issuer.id
          AND server.deleted IS FALSE
          AND server.toolset_id IS NOT NULL
          AND project.organization_id = @organization_id::text
          AND project.deleted IS FALSE
    ) AS hosted_mcp_server_count,
    EXISTS (
        SELECT 1
        FROM platform_mcp_catalog_registrations AS registration
        WHERE registration.user_session_issuer_id = issuer.id
          AND registration.organization_id = @organization_id::text
          AND registration.user_session_issuer_owned IS TRUE
    ) AS created_by_platform_mcp_setup
FROM user_session_issuers AS issuer
LEFT JOIN projects AS issuer_project ON issuer_project.id = issuer.project_id
WHERE issuer.id = ANY(@issuer_ids::uuid[])
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND issuer_project.organization_id = @organization_id::text AND issuer_project.deleted IS FALSE)
  )
  AND issuer.deleted IS FALSE;

-- name: ListDCRRolloutIssuers :many
-- Every live inbound session issuer an organization owns, directly or through
-- one of its live projects, for the staff DCR rollout report and its admission
-- change, or only issuer_id when set. Ordered by id, the order the change locks
-- them in.
SELECT
    issuer.id,
    issuer.project_id,
    issuer_project.name AS project_name,
    issuer_project.slug AS project_slug,
    issuer.slug,
    issuer.client_id_metadata_admission_mode,
    issuer.dynamic_client_registration_admission_mode,
    issuer.updated_at
FROM user_session_issuers AS issuer
LEFT JOIN projects AS issuer_project ON issuer_project.id = issuer.project_id
WHERE issuer.deleted IS FALSE
  AND (sqlc.narg('issuer_id')::uuid IS NULL OR issuer.id = sqlc.narg('issuer_id')::uuid)
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND issuer_project.organization_id = @organization_id::text AND issuer_project.deleted IS FALSE)
  )
ORDER BY issuer.id
LIMIT @limit_value;

-- name: ListDCRRolloutClientGroups :many
-- Live inbound session clients of the given issuers, grouped by issuer,
-- registration kind and client name. A CIMD client is recognised by its
-- metadata URL. First-party clients are the dashboard Inspect client and
-- assistant workload clients. An operator-created client has the
-- user-session-client:create audit entry that its creation writes; a client
-- registered through /register writes none.
--
-- Activity reads live sessions only, through the partial client index, as the
-- CIMD candidate backfill does, so last activity is the latest among live
-- sessions. A refreshed session stays live, so this misses only sessions
-- revoked inside the window, and their clients are already registered, so DCR
-- admission does not affect them.
--
-- Client names are self-asserted and unbounded through /register, so groups
-- are keyed by the full name and only the returned name is cut to 256
-- characters. Each issuer returns its groups_per_issuer most active
-- groups plus every active DCR group, which the lockout check reads, and every
-- row carries its issuer's totals so the counts cover groups left out.
WITH clients AS (
    SELECT
        client.user_session_issuer_id,
        client.client_name AS full_name,
        CASE
            WHEN client.client_id_metadata_uri IS NOT NULL THEN 'cimd'
            WHEN client.client_id = @first_party_client_id::text
              OR client.assistant_runtime_id IS NOT NULL
              OR client.assistant_trigger_workload_binding_id IS NOT NULL THEN 'first_party'
            WHEN EXISTS (
                SELECT 1
                FROM audit_logs AS entry
                WHERE entry.organization_id = @organization_id::text
                  AND entry.subject_type = @client_subject_type::text
                  AND entry.subject_id = client.id::text
                  AND entry.action = @operator_create_action::text
            ) THEN 'operator'
            ELSE 'dcr'
        END AS kind,
        activity.last_activity_at
    FROM user_session_clients AS client
    JOIN user_session_issuers AS issuer ON issuer.id = client.user_session_issuer_id
    LEFT JOIN projects AS issuer_project ON issuer_project.id = issuer.project_id
    LEFT JOIN LATERAL (
        SELECT MAX(GREATEST(session.created_at, COALESCE(session.last_used_at, session.created_at))) AS last_activity_at
        FROM user_sessions AS session
        WHERE session.user_session_client_id = client.id
          AND session.deleted IS FALSE
    ) AS activity ON TRUE
    WHERE client.user_session_issuer_id = ANY(@issuer_ids::uuid[])
      AND client.deleted IS FALSE
      AND (
        (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
        OR (issuer.project_id IS NOT NULL AND issuer_project.organization_id = @organization_id::text)
      )
),
grouped AS (
    SELECT
        user_session_issuer_id,
        kind,
        left(full_name, 256) AS client_name,
        char_length(full_name) > 256 AS name_truncated,
        md5(full_name) AS name_key,
        COUNT(*) AS clients,
        COUNT(*) FILTER (WHERE last_activity_at >= @window_start::timestamptz) AS active_clients,
        MAX(last_activity_at) AS last_activity_at
    FROM clients
    GROUP BY user_session_issuer_id, kind, full_name
),
ranked AS (
    SELECT
        grouped.*,
        ROW_NUMBER() OVER (PARTITION BY user_session_issuer_id ORDER BY active_clients DESC, clients DESC, client_name, name_key, kind) AS issuer_rank,
        COUNT(*) OVER (PARTITION BY user_session_issuer_id) AS issuer_groups,
        COALESCE(SUM(clients) FILTER (WHERE kind = 'dcr') OVER (PARTITION BY user_session_issuer_id), 0) AS issuer_dcr_clients,
        COALESCE(SUM(clients) FILTER (WHERE kind = 'operator') OVER (PARTITION BY user_session_issuer_id), 0) AS issuer_operator_clients,
        COALESCE(SUM(clients) FILTER (WHERE kind = 'cimd') OVER (PARTITION BY user_session_issuer_id), 0) AS issuer_cimd_clients,
        COALESCE(SUM(clients) FILTER (WHERE kind = 'first_party') OVER (PARTITION BY user_session_issuer_id), 0) AS issuer_first_party_clients,
        COALESCE(SUM(active_clients) FILTER (WHERE kind = 'dcr') OVER (PARTITION BY user_session_issuer_id), 0) AS issuer_active_dcr_clients,
        COALESCE(SUM(active_clients) FILTER (WHERE kind = 'operator') OVER (PARTITION BY user_session_issuer_id), 0) AS issuer_active_operator_clients,
        COALESCE(SUM(active_clients) FILTER (WHERE kind = 'cimd') OVER (PARTITION BY user_session_issuer_id), 0) AS issuer_active_cimd_clients,
        COALESCE(SUM(active_clients) FILTER (WHERE kind = 'first_party') OVER (PARTITION BY user_session_issuer_id), 0) AS issuer_active_first_party_clients,
        MAX(last_activity_at) OVER (PARTITION BY user_session_issuer_id) AS issuer_last_activity_at
    FROM grouped
)
SELECT
    user_session_issuer_id,
    kind::text AS kind,
    client_name::text AS client_name,
    name_truncated::boolean AS name_truncated,
    clients::bigint AS clients,
    active_clients::bigint AS active_clients,
    last_activity_at::timestamptz AS last_activity_at,
    issuer_rank::bigint AS issuer_rank,
    issuer_groups::bigint AS issuer_groups,
    issuer_dcr_clients::bigint AS issuer_dcr_clients,
    issuer_operator_clients::bigint AS issuer_operator_clients,
    issuer_cimd_clients::bigint AS issuer_cimd_clients,
    issuer_first_party_clients::bigint AS issuer_first_party_clients,
    issuer_active_dcr_clients::bigint AS issuer_active_dcr_clients,
    issuer_active_operator_clients::bigint AS issuer_active_operator_clients,
    issuer_active_cimd_clients::bigint AS issuer_active_cimd_clients,
    issuer_active_first_party_clients::bigint AS issuer_active_first_party_clients,
    issuer_last_activity_at::timestamptz AS issuer_last_activity_at
FROM ranked
WHERE issuer_rank <= @groups_per_issuer::bigint
   OR (kind = 'dcr' AND active_clients > 0)
ORDER BY user_session_issuer_id, issuer_rank
LIMIT @limit_value;

-- name: CountDCRRolloutRegistrations :many
-- Clients registered through /register on the given issuers since
-- window_start, deleted ones included so a client removed since still counts
-- as a registration. The kind rules match ListDCRRolloutClientGroups.
SELECT
    client.user_session_issuer_id,
    COUNT(*)::bigint AS registrations
FROM user_session_clients AS client
JOIN user_session_issuers AS issuer ON issuer.id = client.user_session_issuer_id
LEFT JOIN projects AS issuer_project ON issuer_project.id = issuer.project_id
WHERE client.user_session_issuer_id = ANY(@issuer_ids::uuid[])
  AND client.client_id_issued_at >= @window_start::timestamptz
  AND client.client_id_metadata_uri IS NULL
  AND client.client_id <> @first_party_client_id::text
  AND client.assistant_runtime_id IS NULL
  AND client.assistant_trigger_workload_binding_id IS NULL
  AND NOT EXISTS (
    SELECT 1
    FROM audit_logs AS entry
    WHERE entry.organization_id = @organization_id::text
      AND entry.subject_type = @client_subject_type::text
      AND entry.subject_id = client.id::text
      AND entry.action = @operator_create_action::text
  )
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND issuer_project.organization_id = @organization_id::text)
  )
GROUP BY client.user_session_issuer_id;

-- name: ListDCRRolloutCustomCIMDClients :many
-- The custom client ID metadata document URLs the given issuers admit, for the
-- staff DCR rollout report's catalog coverage check.
SELECT
    custom.user_session_issuer_id,
    custom.client_id_metadata_uri
FROM user_session_issuer_cimd_clients AS custom
JOIN user_session_issuers AS issuer ON issuer.id = custom.user_session_issuer_id
LEFT JOIN projects AS issuer_project ON issuer_project.id = issuer.project_id
WHERE custom.user_session_issuer_id = ANY(@issuer_ids::uuid[])
  AND custom.deleted IS FALSE
  AND (
    (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
    OR (issuer.project_id IS NOT NULL AND issuer_project.organization_id = @organization_id::text)
  )
ORDER BY custom.user_session_issuer_id, custom.id
LIMIT @limit_value;
