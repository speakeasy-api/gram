-- name: CreateMCPServer :one
INSERT INTO mcp_servers (
    id,
    project_id,
    name,
    slug,
    environment_id,
    user_session_issuer_id,
    remote_mcp_server_id,
    tunneled_mcp_server_id,
    toolset_id,
    unproxied_mcp_server_id,
    tool_variations_group_id,
    visibility,
    network_access_mode,
    requires_upstream_auth
)
VALUES (
    @id,
    @project_id,
    @name,
    @slug,
    @environment_id,
    @user_session_issuer_id,
    @remote_mcp_server_id,
    @tunneled_mcp_server_id,
    @toolset_id,
    @unproxied_mcp_server_id,
    @tool_variations_group_id,
    @visibility,
    sqlc.narg('network_access_mode'),
    CASE WHEN sqlc.narg('toolset_id')::uuid IS NOT NULL
              AND sqlc.narg('user_session_issuer_id')::uuid IS NULL THEN FALSE END
)
RETURNING *;

-- name: GetMCPServerByIDAndProjectID :one
SELECT *
FROM mcp_servers
WHERE id = @id AND project_id = @project_id AND deleted IS FALSE;

-- name: ListMCPServersByIDsAndProjectID :many
-- GetMCPServerByIDAndProjectID for several ids at once.
SELECT *
FROM mcp_servers
WHERE id = ANY(@ids::uuid[]) AND project_id = @project_id AND deleted IS FALSE;

-- name: GetServableMCPServerByIDAndProjectID :one
-- GetMCPServerByIDAndProjectID for an endpoint being served, plus whether the
-- server offers the feedback tool, so the gateway reads the tool's settings
-- only for servers that do.
SELECT
    sqlc.embed(s),
    EXISTS (
        SELECT 1
        FROM mcp_server_feedback_configs AS feedback
        WHERE feedback.mcp_server_id = s.id
          AND feedback.project_id = s.project_id
          AND feedback.enabled
    ) AS feedback_tool_enabled
FROM mcp_servers AS s
WHERE s.id = @id AND s.project_id = @project_id AND s.deleted IS FALSE;

-- name: GetMCPServerByToolsetID :one
-- Enabled first, then the canonical wrapper (id = toolset id), then oldest.
SELECT *
FROM mcp_servers
WHERE toolset_id = @toolset_id::uuid AND project_id = @project_id AND deleted IS FALSE
ORDER BY (visibility = 'disabled'), (id = toolset_id) DESC, created_at, id
LIMIT 1;

-- name: ListEnabledMCPServersByToolsetID :many
-- At most two rows are needed: zero means the legacy route has no attributable
-- wrapper, one is unambiguous, and two means callers must reject attribution.
-- A live canonical wrapper (id = toolset id) is the toolset's hosting wrapper,
-- so other toolset-backed servers are candidates only when it is absent.
SELECT *
FROM mcp_servers ms
WHERE ms.toolset_id = @toolset_id::uuid
  AND ms.project_id = @project_id
  AND ms.deleted IS FALSE
  AND ms.visibility <> 'disabled'
  AND (
    ms.id = ms.toolset_id
    OR NOT EXISTS (
      SELECT 1 FROM mcp_servers c
      WHERE c.id = ms.toolset_id AND c.project_id = ms.project_id AND c.deleted IS FALSE
    )
  )
ORDER BY ms.created_at, ms.id
LIMIT 2;

-- name: GetMCPServerBackingToolset :one
-- The toolset that backs a live MCP server in the project, when that toolset
-- is live and in the same project. NULL for a server with no backing toolset,
-- or one whose toolset is deleted or belongs to another project.
SELECT t.id AS toolset_id
FROM mcp_servers AS s
LEFT JOIN toolsets AS t
  ON t.id = s.toolset_id
 AND t.project_id = s.project_id
 AND t.deleted IS FALSE
WHERE s.id = @id AND s.project_id = @project_id AND s.deleted IS FALSE;

-- name: LockMCPServerByIDAndProjectID :one
SELECT *
FROM mcp_servers
WHERE id = @id AND project_id = @project_id AND deleted IS FALSE
FOR UPDATE;

-- name: LockMCPServersByIDs :many
SELECT *
FROM mcp_servers
WHERE project_id = @project_id
  AND id = ANY(@ids::uuid[])
  AND deleted IS FALSE
ORDER BY id
FOR UPDATE;

-- name: GetMCPServerByIDAndOrganizationID :one
-- Fetch an MCP server by id scoped to an organization via its project's
-- organization_id. For organization-administrator flows that span projects but
-- must stay within the caller's org (e.g. outbound session client detach).
SELECT m.*
FROM mcp_servers AS m
JOIN projects AS p ON p.id = m.project_id
WHERE m.id = @id
  AND p.organization_id = @organization_id
  AND m.deleted IS FALSE;

-- name: LockLiveMCPServersInOrganization :many
SELECT m.id
FROM mcp_servers AS m
JOIN projects AS p ON p.id = m.project_id
WHERE m.id = ANY(@ids::uuid[])
  AND p.organization_id = @organization_id
  AND m.deleted IS FALSE
  AND p.deleted IS FALSE
ORDER BY m.id
FOR SHARE OF m, p;

-- name: ListLiveMCPServerIDsInOrganization :many
SELECT m.id
FROM mcp_servers AS m
JOIN projects AS p ON p.id = m.project_id
WHERE m.id = ANY(@ids::uuid[])
  AND p.organization_id = @organization_id
  AND m.deleted IS FALSE
  AND p.deleted IS FALSE
ORDER BY m.id;

-- name: HasLiveMCPServerInOrganization :one
-- Reports whether an MCP server is live and owned by the organization:
-- the server is not deleted and its project is not deleted. Used by
-- kill-switch resource validation, where a server under a soft-deleted
-- project must stop counting as a current organization resource.
SELECT EXISTS(
  SELECT 1
  FROM mcp_servers AS m
  JOIN projects AS p ON p.id = m.project_id
  WHERE m.id = @id
    AND p.organization_id = @organization_id
    AND m.deleted IS FALSE
    AND p.deleted IS FALSE
) AS exists;

-- name: GetMCPServerBySlug :one
SELECT *
FROM mcp_servers
WHERE slug = @slug AND project_id = @project_id AND deleted IS FALSE;

-- name: ListMCPServersByProjectID :many
-- A toolset-backed row whose toolset is deleted serves nothing, so it is not
-- listed. Neither is a retired approvals server (builtin_backend), which the
-- gateway answers as not found until a cleanup migration deletes it.
SELECT ms.*
FROM mcp_servers ms
WHERE ms.project_id = @project_id
  AND ms.deleted IS FALSE
  AND ms.builtin_backend IS NULL
  AND (
    ms.toolset_id IS NULL
    OR EXISTS (
      SELECT 1 FROM toolsets t
      WHERE t.id = ms.toolset_id AND t.project_id = ms.project_id AND t.deleted IS FALSE
    )
  )
  AND (sqlc.narg('remote_mcp_server_id')::uuid IS NULL OR ms.remote_mcp_server_id = sqlc.narg('remote_mcp_server_id')::uuid)
  AND (sqlc.narg('tunneled_mcp_server_id')::uuid IS NULL OR ms.tunneled_mcp_server_id = sqlc.narg('tunneled_mcp_server_id')::uuid)
  AND (sqlc.narg('toolset_id')::uuid IS NULL OR ms.toolset_id = sqlc.narg('toolset_id')::uuid)
  AND (sqlc.narg('unproxied_mcp_server_id')::uuid IS NULL OR ms.unproxied_mcp_server_id = sqlc.narg('unproxied_mcp_server_id')::uuid)
ORDER BY ms.created_at DESC;

-- name: ListMCPServersByOrganizationID :many
-- List every MCP server in an organization via each project's organization_id.
-- For organization-administrator flows that span projects (e.g. the RBAC
-- connection-policy picker), which carry no project scope.
SELECT m.*
FROM mcp_servers AS m
JOIN projects AS p ON p.id = m.project_id
WHERE p.organization_id = @organization_id
  AND m.deleted IS FALSE
  AND p.deleted IS FALSE
  -- Same retired approvals server and live-toolset rules as
  -- ListMCPServersByProjectID.
  AND m.builtin_backend IS NULL
  AND (
    m.toolset_id IS NULL
    OR EXISTS (
      SELECT 1 FROM toolsets t
      WHERE t.id = m.toolset_id AND t.project_id = m.project_id AND t.deleted IS FALSE
    )
  )
ORDER BY m.created_at DESC;

-- name: ListPublicMCPServersWithProjectsByOrganizationID :many
-- List an organization's public MCP servers, each with its project's slug and
-- name, for the setting that blocks public servers from using stored secrets.
-- Same live-row rules as ListMCPServersByOrganizationID.
SELECT
  m.id,
  m.name,
  m.slug,
  m.project_id,
  m.toolset_id,
  m.remote_mcp_server_id,
  p.slug AS project_slug,
  p.name AS project_name
FROM mcp_servers AS m
JOIN projects AS p ON p.id = m.project_id
WHERE p.organization_id = @organization_id
  AND m.visibility = 'public'
  AND m.deleted IS FALSE
  AND p.deleted IS FALSE
  AND m.builtin_backend IS NULL
  AND (
    m.toolset_id IS NULL
    OR EXISTS (
      SELECT 1 FROM toolsets t
      WHERE t.id = m.toolset_id AND t.project_id = m.project_id AND t.deleted IS FALSE
    )
  )
ORDER BY m.created_at DESC;

-- name: ListMCPServersByProjectIDLimited :many
SELECT id, project_id, name, slug, environment_id, user_session_issuer_id, remote_mcp_server_id, tunneled_mcp_server_id, toolset_id, unproxied_mcp_server_id, tool_variations_group_id, visibility, network_access_mode, created_at, updated_at, deleted_at, deleted
FROM mcp_servers
WHERE project_id = @project_id
  AND deleted IS FALSE
ORDER BY id ASC
LIMIT @limit_value;

-- name: ListMCPServersByLiveProjectForOrganizationLimited :many
SELECT m.*
FROM mcp_servers AS m
JOIN projects AS p
  ON p.id = m.project_id
 AND p.organization_id = @organization_id
 AND p.deleted IS FALSE
WHERE m.project_id = @project_id
  AND m.deleted IS FALSE
ORDER BY m.id ASC
LIMIT @limit_value;

-- name: GetMCPServerByLiveProjectForOrganization :one
SELECT m.*
FROM mcp_servers AS m
JOIN projects AS p
  ON p.id = m.project_id
 AND p.organization_id = @organization_id
 AND p.deleted IS FALSE
WHERE m.id = @id
  AND m.project_id = @project_id
  AND m.deleted IS FALSE;

-- name: ListMCPServersForTelemetryByProjectID :many
-- Includes soft-deleted servers so tool-usage telemetry can classify historical
-- rows whose backing MCP server has since been deleted (or recreated). The
-- backend source ids (remote_mcp_server_id / tunneled_mcp_server_id) recorded on
-- telemetry rows outlive the mcp_servers row, so matching against deleted rows
-- keeps a call's target_type stable instead of falling through to
-- shadow_mcp_server. Live servers are ordered first so a source id shared by a
-- live and a deleted server resolves to the live one.
SELECT id, name, slug, remote_mcp_server_id, tunneled_mcp_server_id
FROM mcp_servers
WHERE project_id = @project_id
ORDER BY deleted ASC, created_at DESC;

-- name: UpdateMCPServer :one
UPDATE mcp_servers
SET
    name = @name,
    slug = @slug,
    environment_id = @environment_id,
    user_session_issuer_id = CASE
        WHEN @clear_user_session_issuer::boolean THEN NULL
        ELSE COALESCE(sqlc.narg('user_session_issuer_id'), user_session_issuer_id)
    END,
    -- Detaching the issuer clears the derived outbound issuer, which no resync can reach.
    remote_session_issuer_id = CASE
        WHEN @clear_user_session_issuer::boolean THEN NULL
        ELSE remote_session_issuer_id
    END,
    remote_mcp_server_id = @remote_mcp_server_id,
    tunneled_mcp_server_id = @tunneled_mcp_server_id,
    toolset_id = @toolset_id,
    unproxied_mcp_server_id = @unproxied_mcp_server_id,
    tool_variations_group_id = @tool_variations_group_id,
    visibility = @visibility,
    -- Serving skills to all users is an opt-in for a public hosted server
    -- only. Leaving public visibility or the hosted backend clears it, so
    -- sharing resumes only through a fresh, authorized setSkillsAudience.
    skills_audience = CASE
        WHEN @visibility::text = 'public' AND @toolset_id::uuid IS NOT NULL THEN skills_audience
        ELSE NULL
    END,
    network_access_mode = CASE
        WHEN @network_access_mode_set::boolean THEN sqlc.narg('network_access_mode')
        ELSE network_access_mode
    END,
    updated_at = clock_timestamp()
WHERE id = @id AND project_id = @project_id AND deleted IS FALSE
RETURNING *;

-- name: SyncHostedMCPServer :one
-- Projects a toolset's hosting columns onto its canonical wrapper (id = toolset id).
-- Unsetting the issuer clears the derived outbound issuer, which no resync can reach.
UPDATE mcp_servers
SET
    name = @name,
    slug = @slug,
    visibility = @visibility,
    -- Leaving public visibility clears the all-users skills opt-in (see
    -- UpdateMCPServer).
    skills_audience = CASE WHEN @visibility::text = 'public' THEN skills_audience ELSE NULL END,
    user_session_issuer_id = sqlc.narg('user_session_issuer_id'),
    remote_session_issuer_id = CASE
        WHEN sqlc.narg('user_session_issuer_id')::uuid IS NULL THEN NULL
        ELSE remote_session_issuer_id
    END,
    tool_variations_group_id = @tool_variations_group_id,
    network_access_mode = @network_access_mode,
    updated_at = clock_timestamp()
WHERE id = @id
  AND project_id = @project_id
  AND toolset_id = @id
  AND deleted IS FALSE
RETURNING *;

-- name: DeleteMCPServer :one
UPDATE mcp_servers
SET deleted_at = clock_timestamp()
WHERE id = @id AND project_id = @project_id AND deleted IS FALSE
RETURNING *;

-- name: LockMCPServerToolMetadataWrite :exec
-- Acquire a transaction-scoped advisory lock keyed on the MCP server ID so
-- tool metadata mutations on the same server serialize across processes.
--
-- Two things depend on this. The authoritative write touches an unbounded set
-- of rows in two branches, so competing full syncs with different tool sets can
-- take row locks in opposing orders and deadlock. And every mutation reads the
-- collection before and after itself to build its audit snapshots, which under
-- READ COMMITTED would otherwise straddle another transaction's commit and
-- record a transition that never happened.
SELECT pg_advisory_xact_lock(hashtextextended(@mcp_server_id::text, 0));

-- name: AddMissingMCPServerToolMetadata :many
-- Records tools the catalog has no live entry for, leaving existing entries
-- untouched. Used when the proxy discovers tools from the upstream, where
-- concurrent requests routinely race to record the same tool, so a conflict
-- means another request got there first rather than a stale caller. RETURNING
-- yields only the rows actually inserted. See SetMCPServerToolMetadata for why
-- the payload is unpacked with ->> rather than jsonb_to_recordset.
INSERT INTO mcp_server_tool_metadata (
    project_id,
    mcp_server_id,
    tool_name,
    title,
    read_only_hint,
    destructive_hint,
    idempotent_hint,
    open_world_hint
)
SELECT
    @project_id,
    @mcp_server_id,
    elem->>'tool_name',
    elem->>'title',
    (elem->>'read_only_hint')::boolean,
    (elem->>'destructive_hint')::boolean,
    (elem->>'idempotent_hint')::boolean,
    (elem->>'open_world_hint')::boolean
FROM jsonb_array_elements(@tools::jsonb) AS elem
ON CONFLICT (mcp_server_id, tool_name) WHERE deleted IS FALSE DO NOTHING
RETURNING *;

-- name: SetMCPServerToolMetadata :many
-- Upsert every listed tool and return the complete collection. Unlisted live
-- rows are either returned unchanged or soft-deleted, never both.
--
-- The conflict target is the partial unique index on (mcp_server_id, tool_name)
-- WHERE deleted IS FALSE, so re-adding a soft-deleted tool inserts a fresh row
-- rather than resurrecting the tombstoned one. A tool_name repeated within
-- @tools trips the ON CONFLICT cardinality check (SQLSTATE 21000), aborting the
-- statement rather than silently applying one of the duplicates.
-- The input CTE unpacks each element with ->> rather than jsonb_to_recordset:
-- sqlc's static analyzer never learns a column-definition list, so a
-- recordset alias leaves every input.<column> reference unresolvable (and
-- crashes sqlc outright under the managed analyzer). Selecting from
-- jsonb_array_elements references only the element itself, and the per-column
-- names below are ordinary select-list aliases, which sqlc does understand.
-- ->> yields NULL for both an absent key and a JSON null, which is exactly the
-- "hint unset" case these nullable columns encode.
WITH input AS (
    SELECT
        elem->>'tool_name' AS tool_name,
        elem->>'title' AS title,
        (elem->>'read_only_hint')::boolean AS read_only_hint,
        (elem->>'destructive_hint')::boolean AS destructive_hint,
        (elem->>'idempotent_hint')::boolean AS idempotent_hint,
        (elem->>'open_world_hint')::boolean AS open_world_hint
    FROM jsonb_array_elements(@tools::jsonb) AS elem
),
upserted AS (
    INSERT INTO mcp_server_tool_metadata (
        project_id,
        mcp_server_id,
        tool_name,
        title,
        read_only_hint,
        destructive_hint,
        idempotent_hint,
        open_world_hint
    )
    SELECT
        @project_id,
        @mcp_server_id,
        input.tool_name,
        input.title,
        input.read_only_hint,
        input.destructive_hint,
        input.idempotent_hint,
        input.open_world_hint
    FROM input
    ON CONFLICT (mcp_server_id, tool_name) WHERE deleted IS FALSE
    DO UPDATE SET
        title = EXCLUDED.title,
        read_only_hint = EXCLUDED.read_only_hint,
        destructive_hint = EXCLUDED.destructive_hint,
        idempotent_hint = EXCLUDED.idempotent_hint,
        open_world_hint = EXCLUDED.open_world_hint,
        updated_at = clock_timestamp()
    WHERE mcp_server_tool_metadata.project_id = @project_id
    RETURNING *
),
unlisted AS (
    SELECT * FROM mcp_server_tool_metadata
    WHERE mcp_server_id = @mcp_server_id
      AND project_id = @project_id
      AND deleted IS FALSE
      AND NOT EXISTS (
          SELECT 1 FROM input WHERE input.tool_name = mcp_server_tool_metadata.tool_name
      )
),
removed AS (
    UPDATE mcp_server_tool_metadata
    SET deleted_at = clock_timestamp()
    WHERE NOT @preserve_unlisted::boolean
      AND id IN (SELECT id FROM unlisted)
    RETURNING *
)
SELECT
    id, project_id, mcp_server_id, tool_name, title,
    read_only_hint, destructive_hint, idempotent_hint, open_world_hint,
    created_at, updated_at, deleted_at, deleted,
    false AS was_deleted
FROM upserted
UNION ALL
SELECT
    id, project_id, mcp_server_id, tool_name, title,
    read_only_hint, destructive_hint, idempotent_hint, open_world_hint,
    created_at, updated_at, deleted_at, deleted,
    false AS was_deleted
FROM unlisted WHERE @preserve_unlisted::boolean
UNION ALL
SELECT
    id, project_id, mcp_server_id, tool_name, title,
    read_only_hint, destructive_hint, idempotent_hint, open_world_hint,
    created_at, updated_at, deleted_at, deleted,
    true AS was_deleted
FROM removed
ORDER BY tool_name;

-- name: AddMCPServerToolMetadata :many
-- Strictly additive counterpart to SetMCPServerToolMetadata. There is
-- deliberately no ON CONFLICT clause: a tool that already holds a live stored
-- entry must abort the whole statement with a unique violation (SQLSTATE 23505)
-- rather than being silently updated or skipped, so a caller working from a
-- stale view of stored state is told so. The partial unique index covers only
-- live rows, so a tool whose sole prior row is a tombstone inserts fresh.
--
-- See SetMCPServerToolMetadata above for why the payload is unpacked with ->>
-- rather than jsonb_to_recordset.
INSERT INTO mcp_server_tool_metadata (
    project_id,
    mcp_server_id,
    tool_name,
    title,
    read_only_hint,
    destructive_hint,
    idempotent_hint,
    open_world_hint
)
SELECT
    @project_id,
    @mcp_server_id,
    elem->>'tool_name',
    elem->>'title',
    (elem->>'read_only_hint')::boolean,
    (elem->>'destructive_hint')::boolean,
    (elem->>'idempotent_hint')::boolean,
    (elem->>'open_world_hint')::boolean
FROM jsonb_array_elements(@tools::jsonb) AS elem
RETURNING *;

-- name: ListMCPServerToolMetadata :many
SELECT *
FROM mcp_server_tool_metadata
WHERE mcp_server_id = @mcp_server_id
  AND project_id = @project_id
  AND (@include_deleted::boolean OR deleted IS FALSE)
ORDER BY tool_name, created_at;

-- name: ListEffectiveMCPServerToolAnnotations :many
WITH target_server AS (
  SELECT s.toolset_id, s.tool_variations_group_id
  FROM mcp_servers s
  WHERE s.id = @mcp_server_id
    AND s.project_id = @project_id
    AND s.deleted IS FALSE
),
effective_variation_group AS (
  SELECT COALESCE(
    s.tool_variations_group_id,
    t.tool_variations_group_id,
    (
      SELECT ptv.group_id
      FROM project_tool_variations ptv
      JOIN tool_variations_groups ptvg
        ON ptvg.id = ptv.group_id
       AND ptvg.project_id = @project_id
       AND ptvg.deleted IS FALSE
      WHERE ptv.project_id = @project_id
      ORDER BY ptv.id DESC
      LIMIT 1
    )
  ) AS group_id
  FROM target_server s
  LEFT JOIN toolsets t
    ON t.id = s.toolset_id
   AND t.project_id = @project_id
   AND t.deleted IS FALSE
),
latest_toolset_version AS (
  SELECT tv.tool_urns
  FROM target_server s
  JOIN toolsets t
    ON t.id = s.toolset_id
   AND t.project_id = @project_id
   AND t.deleted IS FALSE
  JOIN LATERAL (
    SELECT version.tool_urns
    FROM toolset_versions version
    WHERE version.toolset_id = t.id
      AND version.deleted IS FALSE
    ORDER BY version.version DESC
    LIMIT 1
  ) tv ON TRUE
),
active_deployment AS (
  SELECT d.id
  FROM deployments d
  JOIN deployment_statuses ds ON ds.deployment_id = d.id
  WHERE d.project_id = @project_id
    AND ds.status = 'completed'
  ORDER BY d.seq DESC
  LIMIT 1
),
source_annotations AS (
  SELECT
    h.tool_urn,
    h.name AS tool_name,
    h.read_only_hint,
    h.destructive_hint,
    h.idempotent_hint,
    h.open_world_hint
  FROM latest_toolset_version tv
  JOIN http_tool_definitions h ON h.tool_urn = ANY(tv.tool_urns)
  JOIN active_deployment sd ON sd.id = h.deployment_id
  WHERE h.project_id = @project_id
    AND h.deleted IS FALSE
  UNION ALL
  SELECT
    f.tool_urn,
    f.name AS tool_name,
    f.read_only_hint,
    f.destructive_hint,
    f.idempotent_hint,
    f.open_world_hint
  FROM latest_toolset_version tv
  JOIN function_tool_definitions f ON f.tool_urn = ANY(tv.tool_urns)
  JOIN active_deployment ad ON ad.id = f.deployment_id
  WHERE f.project_id = @project_id
    AND f.deleted IS FALSE
),
varied_annotations AS (
  SELECT
    COALESCE(v.name, source.tool_name) AS tool_name,
    COALESCE(v.read_only_hint, source.read_only_hint) AS read_only_hint,
    COALESCE(v.destructive_hint, source.destructive_hint) AS destructive_hint,
    COALESCE(v.idempotent_hint, source.idempotent_hint) AS idempotent_hint,
    COALESCE(v.open_world_hint, source.open_world_hint) AS open_world_hint
  FROM source_annotations source
  LEFT JOIN effective_variation_group variation_group ON TRUE
  LEFT JOIN tool_variations_groups owned_variation_group
    ON owned_variation_group.id = variation_group.group_id
   AND owned_variation_group.project_id = @project_id
   AND owned_variation_group.deleted IS FALSE
  LEFT JOIN tool_variations v
    ON v.group_id = owned_variation_group.id
   AND v.src_tool_urn = source.tool_urn
   AND v.deleted IS FALSE
),
effective_annotations AS (
  SELECT
    m.tool_name,
    m.read_only_hint,
    m.destructive_hint,
    m.idempotent_hint,
    m.open_world_hint,
    0 AS source_priority
  FROM mcp_server_tool_metadata m
  WHERE m.mcp_server_id = @mcp_server_id
    AND m.project_id = @project_id
    AND m.deleted IS FALSE
  UNION ALL
  SELECT
    tool_name,
    read_only_hint,
    destructive_hint,
    idempotent_hint,
    open_world_hint,
    1 AS source_priority
  FROM varied_annotations
)
SELECT DISTINCT ON (tool_name)
  tool_name,
  read_only_hint,
  destructive_hint,
  idempotent_hint,
  open_world_hint
FROM effective_annotations
ORDER BY tool_name, source_priority;

-- name: UpdateMCPServerToolMetadata :one
UPDATE mcp_server_tool_metadata
SET title = @title,
    read_only_hint = @read_only_hint,
    destructive_hint = @destructive_hint,
    idempotent_hint = @idempotent_hint,
    open_world_hint = @open_world_hint,
    updated_at = clock_timestamp()
WHERE mcp_server_id = @mcp_server_id
  AND project_id = @project_id
  AND tool_name = @tool_name
  AND deleted IS FALSE
RETURNING *;

-- name: DeleteMCPServerToolMetadata :one
UPDATE mcp_server_tool_metadata
SET deleted_at = clock_timestamp()
WHERE mcp_server_id = @mcp_server_id
  AND project_id = @project_id
  AND tool_name = @tool_name
  AND deleted IS FALSE
RETURNING *;

-- name: ListMCPServerIDsByUserSessionIssuerID :many
-- Every live MCP server in the project bound to one inbound session issuer.
-- An inbound session issuer is not unique per MCP server, so an operation that
-- mutates the issuer's client binding reaches every server listed here.
SELECT id
FROM mcp_servers
WHERE project_id = @project_id
  AND user_session_issuer_id = @user_session_issuer_id
  AND deleted IS FALSE
ORDER BY id;

-- name: ResyncMCPServerRemoteSessionIssuers :execrows
-- Stamp exactly one live upstream provider for the server. A typed OAuth
-- offer is authoritative, including disabled/detached offers; servers without
-- typed OAuth history may still use direct server associations. Sign-in
-- issuer links are FK compatibility only and never determine this stamp.
WITH scoped AS (
    SELECT server.id, project.id AS project_id, project.organization_id, signin.id AS signin_id
    FROM mcp_servers AS server
    JOIN projects AS project ON project.id = server.project_id AND NOT project.deleted
    JOIN user_session_issuers AS signin ON signin.id = server.user_session_issuer_id
      AND (signin.project_id = project.id OR (signin.project_id IS NULL AND signin.organization_id = project.organization_id))
    WHERE signin.id = ANY(@user_session_issuer_ids::uuid[])
      AND project.id = @project_id::uuid AND project.organization_id = @organization_id::text
      AND NOT server.deleted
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
), derived AS (
    SELECT server.id, server.signin_id,
           CASE WHEN count(DISTINCT provider.id) = 1 THEN (array_agg(DISTINCT provider.id) FILTER (WHERE provider.id IS NOT NULL))[1] END AS remote_session_issuer_id
    FROM scoped AS server
    LEFT JOIN candidates ON candidates.id = server.id
    LEFT JOIN remote_session_clients AS registration ON registration.id = candidates.remote_session_client_id
      AND NOT registration.deleted
      AND (registration.project_id = server.project_id OR (registration.project_id IS NULL AND (registration.organization_id IS NULL OR registration.organization_id = server.organization_id)))
    LEFT JOIN remote_session_issuers AS provider ON provider.id = registration.remote_session_issuer_id
      AND NOT provider.deleted
      AND (provider.project_id = server.project_id OR (provider.project_id IS NULL AND (provider.organization_id IS NULL OR provider.organization_id = server.organization_id)))
    GROUP BY server.id, server.signin_id
)
UPDATE mcp_servers AS server
SET remote_session_issuer_id = derived.remote_session_issuer_id,
    updated_at = clock_timestamp()
FROM derived
WHERE server.id = derived.id
  AND NOT server.deleted
  AND server.user_session_issuer_id = derived.signin_id
  AND server.project_id = @project_id::uuid
  AND EXISTS (SELECT 1 FROM projects AS project
              WHERE project.id = server.project_id AND project.organization_id = @organization_id::text AND NOT project.deleted)
  AND server.remote_session_issuer_id IS DISTINCT FROM derived.remote_session_issuer_id;

-- name: ListProjectsSharingOrganizationUserSessionIssuers :many
-- Projects of the organization with a live MCP server on one of the named
-- organization-level inbound session issuers. Their servers share the issuer's
-- client bindings, so a binding change on it is resynced in each of them.
SELECT DISTINCT s.project_id
FROM mcp_servers AS s
JOIN projects AS p ON p.id = s.project_id
JOIN user_session_issuers AS usi ON usi.id = s.user_session_issuer_id
WHERE s.user_session_issuer_id = ANY(@user_session_issuer_ids::uuid[])
  AND usi.project_id IS NULL
  AND usi.organization_id = @organization_id::text
  AND usi.deleted IS FALSE
  AND p.organization_id = @organization_id::text
  AND p.deleted IS FALSE
  AND s.deleted IS FALSE
ORDER BY s.project_id;

-- name: DeleteAssistantMCPServersByMCPServer :exec
DELETE FROM assistant_mcp_servers
WHERE mcp_server_id = @mcp_server_id AND project_id = @project_id;

-- name: ListServableMCPServersByOrganizationID :many
-- Candidate members for a gateway whose membership is derived rather than
-- stored: an agent gateway has no meta_mcp_server_members rows, so it
-- enumerates here and lets the caller's own grants do the narrowing.
--
-- Organization-wide on purpose. Agent grants are organization-scoped and a
-- selector's project is optional, so an agent may legitimately reach servers
-- in several projects; scoping this to one project would serve less than the
-- agent was granted. The caller's mcp:connect check is what narrows the
-- result, so enumerating widely here exposes nothing extra.
--
-- Filtered exactly as ListServableMetaMCPMembers — disabled servers and
-- slugless legacy rows are excluded — so a server invisible to the stored
-- serving path is invisible to a derived one too. Carries the same backend
-- and dispatch columns that path needs, plus each member's project, since
-- members no longer share one, and each member's network access mode, which
-- the caller matches against the request's ingress surface so a private_only
-- server stays invisible on the public one. Also reports whether the backing
-- toolset's latest live version contains a Platform tool, so the organization
-- gateway can drop those toolsets the same way automatic plugin delivery does
-- (roledelivery.HasPlatformTool). The check runs here rather than in Go because
-- this query serves every gateway request, and returning every tool URN only to
-- reduce it to one flag would scale with toolset size. Ordered by project then
-- slug: a derived gateway has no operator-authored order, and slugs are unique
-- only within a project, so the pair is what makes the listing stable.
-- association_provider_ids are the distinct live providers of the member's
-- live client associations.
SELECT
    s.id AS mcp_server_id,
    s.project_id AS mcp_server_project_id,
    p.slug AS mcp_server_project_slug,
    s.name AS mcp_server_name,
    s.slug AS mcp_server_slug,
    s.visibility AS mcp_server_visibility,
    s.network_access_mode AS mcp_server_network_access_mode,
    s.toolset_id AS mcp_server_toolset_id,
    s.remote_mcp_server_id AS mcp_server_remote_mcp_server_id,
    s.tunneled_mcp_server_id AS mcp_server_tunneled_mcp_server_id,
    s.unproxied_mcp_server_id AS mcp_server_unproxied_mcp_server_id,
    s.environment_id AS mcp_server_environment_id,
    s.tool_variations_group_id AS mcp_server_tool_variations_group_id,
    s.remote_session_issuer_id AS mcp_server_remote_session_issuer_id,
    EXISTS (
        SELECT 1
        FROM mcp_server_feedback_configs AS feedback
        WHERE feedback.mcp_server_id = s.id
          AND feedback.project_id = s.project_id
          AND feedback.enabled
    ) AS mcp_server_feedback_tool_enabled,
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
        WHERE a.mcp_server_id = s.id
          AND a.deleted IS FALSE
    )::uuid[] AS mcp_server_association_provider_ids,
    COALESCE(t.resource_identifier, '')::text AS tunneled_resource_identifier,
    EXISTS (
      SELECT 1 FROM unnest(latest.tool_urns) AS u(urn)
      WHERE u.urn LIKE 'tools:platform:%'
    )::boolean AS has_platform_tool
FROM mcp_servers s
JOIN projects p
  ON p.id = s.project_id
 AND p.deleted IS FALSE
LEFT JOIN tunneled_mcp_servers t
  ON t.id = s.tunneled_mcp_server_id
 AND t.project_id = s.project_id
 AND t.deleted IS FALSE
LEFT JOIN toolsets backing
  ON backing.id = s.toolset_id
 AND backing.project_id = s.project_id
 AND backing.deleted IS FALSE
LEFT JOIN LATERAL (
  SELECT v.tool_urns FROM toolset_versions v
  WHERE v.toolset_id = backing.id AND v.deleted IS FALSE
  ORDER BY v.version DESC LIMIT 1
) latest ON true
WHERE p.organization_id = @organization_id
  AND s.deleted IS FALSE
  AND s.visibility <> 'disabled'
  AND s.slug IS NOT NULL
ORDER BY s.project_id, s.slug;

-- name: ListToolsetSummariesByIDs :many
-- tool_count resolves URNs like mv.readToolsetTools, minus :proxy URNs; callers add platform_tool_urns.
WITH active_deployments AS MATERIALIZED (
  SELECT p.project_id, d.id
  FROM (
    SELECT DISTINCT ts.project_id
    FROM toolsets ts
    WHERE ts.id = ANY(@toolset_ids::uuid[])
      AND ts.organization_id = @organization_id
      AND ts.project_id = ANY(@project_ids::uuid[])
      AND ts.deleted IS FALSE
  ) p
  CROSS JOIN LATERAL (
    SELECT d.id
    FROM deployments d
    JOIN deployment_statuses ds ON ds.deployment_id = d.id
    WHERE d.project_id = p.project_id
      AND d.organization_id = @organization_id
      AND ds.status = 'completed'
    ORDER BY d.seq DESC
    LIMIT 1
  ) d
)
SELECT
    t.id
  , t.slug
  , t.name
  , t.description
  , t.tool_selection_mode
  , t.external_oauth_server_id
  , (
      (
        SELECT COUNT(DISTINCT h.name)
        FROM http_tool_definitions h
        WHERE h.deployment_id = ad.id
          AND h.tool_urn = ANY(lv.tool_urns)
          AND h.deleted IS FALSE
      )
      + (
        SELECT COUNT(*)
        FROM function_tool_definitions f
        WHERE f.deployment_id = ad.id
          AND f.project_id = t.project_id
          AND f.deleted IS FALSE
          AND f.tool_urn = ANY(lv.tool_urns)
      )
      + (
        SELECT COUNT(DISTINCT pt.tool_urn)
        FROM prompt_templates pt
        WHERE pt.project_id = t.project_id
          AND pt.deleted IS FALSE
          AND pt.tool_urn = ANY(lv.tool_urns)
      )
    )::bigint AS tool_count
  , ARRAY(
      SELECT DISTINCT u.urn
      FROM unnest(lv.tool_urns) AS u(urn)
      WHERE u.urn LIKE 'tools:platform:%'
      ORDER BY u.urn
    )::text[] AS platform_tool_urns
  , COALESCE(origin.origin_registry_specifier, '')::text AS registry_specifier
FROM toolsets t
LEFT JOIN LATERAL (
  SELECT tv.tool_urns
  FROM toolset_versions tv
  WHERE tv.toolset_id = t.id
    AND tv.deleted IS FALSE
  ORDER BY tv.version DESC
  LIMIT 1
) lv ON TRUE
LEFT JOIN active_deployments ad ON ad.project_id = t.project_id
LEFT JOIN LATERAL (
  SELECT o.origin_registry_specifier
  FROM toolset_origins o
  WHERE o.toolset_id = t.id
    AND o.organization_id = t.organization_id
    AND o.deleted IS FALSE
  ORDER BY o.created_at DESC
  LIMIT 1
) origin ON TRUE
WHERE t.id = ANY(@toolset_ids::uuid[])
  AND t.organization_id = @organization_id
  AND t.project_id = ANY(@project_ids::uuid[])
  AND t.deleted IS FALSE;

-- name: ListMCPServerIDsWithEndpoints :many
-- Any live endpoint counts, addressable or not.
SELECT DISTINCT e.mcp_server_id::uuid AS mcp_server_id
FROM mcp_endpoints e
JOIN projects p
  ON p.id = e.project_id
  AND p.organization_id = @organization_id
  AND p.deleted IS FALSE
WHERE e.project_id = ANY(@project_ids::uuid[])
  AND e.mcp_server_id = ANY(@mcp_server_ids::uuid[])
  AND e.deleted IS FALSE;

-- name: ListToolsetHostingMCPServerIDs :many
-- A toolset's host is its canonical wrapper (id = toolset id); without one, its
-- oldest server with an endpoint. Visibility is ignored so a toggle never moves it.
SELECT DISTINCT ON (ms.toolset_id)
    ms.toolset_id::uuid AS toolset_id
  , ms.id AS mcp_server_id
FROM mcp_servers ms
JOIN projects p
  ON p.id = ms.project_id
  AND p.organization_id = @organization_id
  AND p.deleted IS FALSE
WHERE ms.toolset_id = ANY(@toolset_ids::uuid[])
  AND ms.project_id = ANY(@project_ids::uuid[])
  AND ms.deleted IS FALSE
  AND (
    ms.id = ms.toolset_id
    OR (
      NOT EXISTS (
        SELECT 1 FROM mcp_servers c
        WHERE c.id = ms.toolset_id AND c.project_id = ms.project_id AND c.deleted IS FALSE
      )
      AND EXISTS (
        SELECT 1 FROM mcp_endpoints e
        WHERE e.mcp_server_id = ms.id AND e.project_id = ms.project_id AND e.deleted IS FALSE
      )
    )
  )
ORDER BY ms.toolset_id, (ms.id = ms.toolset_id) DESC, ms.created_at, ms.id;

-- name: ListMCPServerConsentConfigurations :many
-- Hash stored routing configuration in one tenant-scoped read. Header secrets
-- remain ciphertext; tool definitions are deliberately outside this boundary.
--
-- configuration_hash takes the outbound issuer from the column and
-- association_configuration_hash from the server's associations: their one
-- provider, or null with several or none. jsonb stores its keys sorted, so
-- adding the issuer to the rest renders the same text as building every key
-- at once.
--
-- The typed hashes are what an approval is compared on where typed auth
-- clients choose upstream authentication: they leave out a proxied server's
-- outbound issuer, which decides nothing there, so resynchronizing it changes
-- nothing an approval covers. A hosted server is still routed by that issuer,
-- so its typed hashes cover it.
WITH servers AS (
    SELECT m.id, m.project_id, m.toolset_id, m.remote_session_issuer_id,
           jsonb_build_object(
               'remote', m.remote_mcp_server_id, 'url', r.url,
               'transport', r.transport_type,
               'tunnel', m.tunneled_mcp_server_id, 'resource', t.resource_identifier,
               'toolset', m.toolset_id, 'environment', m.environment_id,
               'variation', m.tool_variations_group_id,
               'visibility', m.visibility, 'network', m.network_access_mode,
               'requires_auth', m.requires_upstream_auth,
               'headers', COALESCE((
                   SELECT jsonb_agg(jsonb_build_array(h.name, h.value,
                              h.value_from_request_header, h.is_required, h.is_secret)
                                    ORDER BY h.name, h.id)
                   FROM remote_mcp_server_headers AS h
                   WHERE h.remote_mcp_server_id = r.id AND h.deleted IS FALSE
               ), '[]'::jsonb)
           ) AS base,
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
               WHERE a.mcp_server_id = m.id
                 AND a.deleted IS FALSE
           )::uuid[] AS association_provider_ids
    FROM mcp_servers AS m
    JOIN projects AS p ON p.id = m.project_id
     AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
    LEFT JOIN remote_mcp_servers AS r ON r.id = m.remote_mcp_server_id
     AND r.project_id = m.project_id AND r.deleted IS FALSE
    LEFT JOIN tunneled_mcp_servers AS t ON t.id = m.tunneled_mcp_server_id
     AND t.project_id = m.project_id AND t.deleted IS FALSE
    WHERE m.id = ANY(@mcp_server_ids::uuid[]) AND m.deleted IS FALSE
)
SELECT id, project_id,
       encode(sha256(convert_to(
           (base || jsonb_build_object('issuer', remote_session_issuer_id))::text, 'UTF8')), 'hex')::text AS configuration_hash,
       encode(sha256(convert_to(
           (base || jsonb_build_object('issuer',
               CASE WHEN cardinality(association_provider_ids) = 1 THEN association_provider_ids[1] END))::text, 'UTF8')), 'hex')::text AS association_configuration_hash,
       encode(sha256(convert_to(
           (CASE WHEN toolset_id IS NULL THEN base
                 ELSE base || jsonb_build_object('issuer', remote_session_issuer_id) END)::text, 'UTF8')), 'hex')::text AS typed_configuration_hash,
       encode(sha256(convert_to(
           (CASE WHEN toolset_id IS NULL THEN base
                 ELSE base || jsonb_build_object('issuer',
                     CASE WHEN cardinality(association_provider_ids) = 1 THEN association_provider_ids[1] END) END)::text, 'UTF8')), 'hex')::text AS typed_association_configuration_hash
FROM servers;

-- name: ListMCPServerAssociationProviders :one
-- The distinct live providers an MCP server's live client associations name.
SELECT ARRAY(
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
           WHERE a.mcp_server_id = m.id
             AND a.deleted IS FALSE
       )::uuid[] AS association_provider_ids
FROM mcp_servers AS m
WHERE m.id = @id AND m.project_id = @project_id AND m.deleted IS FALSE;

-- name: CountEMAClientHeadersFixture :one
SELECT count(*) FROM mcp_auth_client_headers
WHERE auth_client_id = @auth_client_id AND organization_id = @organization_id AND NOT deleted;

-- name: SetEMABindingGatewayIssuerFixture :exec
UPDATE remote_session_ema_bindings SET user_session_issuer_id = @user_session_issuer_id
WHERE remote_session_client_id = @remote_session_client_id AND project_id = @project_id;

-- name: UpdateMCPServerNetworkAccessMode :execrows
UPDATE mcp_servers
SET network_access_mode = @network_access_mode,
    updated_at = clock_timestamp()
WHERE mcp_servers.id = @id
  AND mcp_servers.project_id = @project_id
  AND mcp_servers.deleted IS FALSE
  AND EXISTS (SELECT 1 FROM projects p WHERE p.id = mcp_servers.project_id AND p.deleted IS FALSE);

-- name: LockLiveRemoteMCPSource :one
SELECT TRUE
FROM remote_mcp_servers
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE
FOR UPDATE;

-- name: LockLiveTunneledMCPSource :one
SELECT TRUE
FROM tunneled_mcp_servers
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE
FOR UPDATE;

-- name: CountUserSessionIssuerServingServers :one
-- MCP servers and gateways that authenticate against the issuer, across the
-- organization. More than one means the issuer is a shared sign-in.
SELECT (
  (SELECT count(*) FROM mcp_servers AS ms
   JOIN projects AS p ON p.id = ms.project_id AND p.organization_id = @organization_id::text AND p.deleted IS FALSE
   WHERE ms.user_session_issuer_id = @user_session_issuer_id::uuid AND ms.deleted IS FALSE)
  +
  (SELECT count(*) FROM meta_mcp_servers AS g
   WHERE g.user_session_issuer_id = @user_session_issuer_id::uuid
     AND g.organization_id = @organization_id::text AND g.deleted IS FALSE)
)::bigint AS server_count;

-- name: SummarizeMCPServerUsage :one
-- Active sessions able to reach one MCP server: issued by its issuer and either
-- issuer-scoped (resource IS NULL) or bound to one of its addresses. Custom
-- domain addresses match by full URL; platform addresses match by path, since
-- the platform answers under several hosts.
SELECT count(*)::bigint AS connection_count,
       count(DISTINCT s.subject_urn)::bigint AS subject_count,
       count(*) FILTER (WHERE s.resource IS NULL)::bigint AS issuer_scoped_count,
       max(s.last_used_at)::timestamptz AS last_used_at
FROM user_sessions AS s
WHERE s.organization_id = @organization_id::text
  AND s.user_session_issuer_id = @user_session_issuer_id::uuid
  AND s.deleted IS FALSE
  AND s.refresh_expires_at > clock_timestamp()
  AND (s.resource IS NULL
       OR s.resource = ANY(@resources::text[])
       OR substring(s.resource FROM '^https?://[^/]+(/.*)$') = ANY(@platform_paths::text[]));

-- name: ListMCPServerUsageSubjects :many
-- Per-subject view of SummarizeMCPServerUsage, most recently used first.
WITH grouped AS (
  SELECT s.subject_urn::text AS subject_urn,
         count(*)::bigint AS connection_count,
         count(*) FILTER (WHERE s.resource IS NULL)::bigint AS issuer_scoped_count,
         max(s.last_used_at)::timestamptz AS last_used_at,
         array_remove(array_agg(DISTINCT c.client_name), NULL)::text[] AS client_names
  FROM user_sessions AS s
  LEFT JOIN user_session_clients AS c
    ON c.id = s.user_session_client_id
    AND c.organization_id = s.organization_id
    AND c.user_session_issuer_id = s.user_session_issuer_id
    AND c.deleted IS FALSE
  WHERE s.organization_id = @organization_id::text
    AND s.user_session_issuer_id = @user_session_issuer_id::uuid
    AND s.deleted IS FALSE
    AND s.refresh_expires_at > clock_timestamp()
    AND (s.resource IS NULL
         OR s.resource = ANY(@resources::text[])
         OR substring(s.resource FROM '^https?://[^/]+(/.*)$') = ANY(@platform_paths::text[]))
  GROUP BY s.subject_urn
)
SELECT g.subject_urn, g.connection_count, g.issuer_scoped_count, g.last_used_at, g.client_names,
       u.display_name AS user_display_name,
       u.email AS user_email,
       u.photo_url AS user_photo_url,
       k.name AS api_key_name,
       agent.name AS agent_name
FROM grouped AS g
LEFT JOIN users AS u
  ON g.subject_urn LIKE 'user:%'
  AND u.id = split_part(g.subject_urn, ':', 2)
  AND u.deleted_at IS NULL
LEFT JOIN api_keys AS k
  ON k.id = CASE WHEN g.subject_urn LIKE 'apikey:%' THEN split_part(g.subject_urn, ':', 2)::uuid END
  AND k.organization_id = @organization_id::text
LEFT JOIN agents AS agent
  ON g.subject_urn = 'agent:' || agent.id::text
  AND agent.organization_id = @organization_id::text AND agent.deleted IS FALSE
ORDER BY g.last_used_at DESC NULLS LAST, g.subject_urn
LIMIT @row_limit::int;

-- name: SetMCPServerSkillsAudience :one
-- NULL stores the members-only default.
UPDATE mcp_servers
SET skills_audience = sqlc.narg('skills_audience'),
    updated_at = clock_timestamp()
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE
RETURNING *;

-- name: SetMCPServerSetupGuideCompleted :one
-- Marking the guide done again keeps the first completion time.
UPDATE mcp_servers
SET setup_guide_completed_at = CASE
      WHEN @completed::boolean THEN COALESCE(setup_guide_completed_at, clock_timestamp())
      ELSE NULL
    END,
    updated_at = clock_timestamp()
WHERE id = @id
  AND project_id = @project_id
  AND deleted IS FALSE
RETURNING *;
