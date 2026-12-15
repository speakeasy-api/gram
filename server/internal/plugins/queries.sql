-- Queries for managing plugins (project-scoped distributable MCP server bundles).
-- plugins is project-scoped; every query is scoped to project_id (and organization_id where needed).

-- name: CreatePlugin :one
-- A NULL auto_sync_enabled means the plugin's changes publish automatically.
-- A NULL auto_add_servers_enabled leaves automatic server adding off.
INSERT INTO plugins (organization_id, project_id, name, slug, description, auto_sync_enabled, auto_add_servers_enabled)
VALUES (@organization_id, @project_id, @name, @slug, sqlc.narg('description'), sqlc.narg('auto_sync_enabled'),
  COALESCE(sqlc.narg('auto_add_servers_enabled')::boolean, FALSE))
RETURNING *;

-- name: CreateDefaultPlugin :one
-- Creates the project's fallback plugin (new servers land here absent explicit
-- routing to a named plugin). Called once, in the same transaction as project
-- creation. plugins_project_id_is_default_key enforces at most one per project.
INSERT INTO plugins (organization_id, project_id, name, slug, is_default)
VALUES (@organization_id, @project_id, 'Default', 'default', TRUE)
RETURNING *;

-- name: GetDefaultPlugin :one
-- Used by AttachToDefaultPlugin to find the fallback plugin new servers get
-- auto-attached to. No rows is expected for projects that predate the
-- Default-plugin feature; callers treat pgx.ErrNoRows as a no-op.
SELECT *
FROM plugins
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND is_default IS TRUE
  AND deleted IS FALSE;

-- name: GetProspectiveDefaultPlugin :one
SELECT *
FROM plugins
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND (is_default IS TRUE OR slug = 'default')
  AND deleted IS FALSE
ORDER BY (is_default IS TRUE) DESC
LIMIT 1;

-- name: GetDefaultPluginForUpdate :one
-- Serializes mutation of the existing Default plugin with concurrent deletion.
-- Callers must use this inside the transaction that attaches or removes a
-- plugin server; a deleted plugin deliberately returns no row.
SELECT *
FROM plugins
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND is_default IS TRUE
  AND deleted IS FALSE
FOR UPDATE;

-- name: PromoteToDefaultPlugin :one
-- Self-heals projects that already have a plugin sitting on the reserved
-- "default" slug (e.g. created manually before this feature shipped) by
-- flagging it as the project's is_default plugin. Called by
-- EnsureDefaultPlugin when CreateDefaultPlugin loses to
-- plugins_organization_id_project_id_slug_key instead of the is_default race.
UPDATE plugins
SET is_default = TRUE,
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND slug = 'default'
  AND deleted IS FALSE
RETURNING *;

-- name: IsDefaultProject :one
-- Whether @project_id is the org's default project — the oldest non-deleted
-- project by created_at, then id. Mirrors the default-project
-- definition the agent's getPlugins read path uses, so the audience the seeding
-- side grants matches the project the delivery side treats as default. Used to
-- decide whether a new plugin defaults to the org-wide audience: only plugins in
-- the default project do; plugins in other projects default to no assignments.
SELECT (
  SELECT p.id
  FROM projects p
  WHERE p.organization_id = @organization_id
    AND p.deleted IS FALSE
  ORDER BY p.created_at ASC, p.id ASC
  LIMIT 1
) = @project_id AS is_default;

-- name: GetPlugin :one
SELECT *
FROM plugins
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE;

-- name: GetPluginForUpdate :one
-- GetPlugin that also locks the row for the rest of the transaction.
SELECT *
FROM plugins
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE
FOR UPDATE;

-- name: LockPluginPackageContentShared :exec
-- Taken by every change that requests a publication of the project's plugin
-- packages; shared, so those changes only ever wait on LockPluginPackageContent.
SELECT pg_advisory_xact_lock_shared(hashtextextended('plugin-package-content:' || @project_id::text, 0));

-- name: LockPluginPackageContent :exec
-- Waits out every in-flight package-affecting change in the project and holds
-- off new ones until the transaction ends.
SELECT pg_advisory_xact_lock(hashtextextended('plugin-package-content:' || @project_id::text, 0));

-- name: GetPluginWithCounts :one
SELECT
  sqlc.embed(p),
  (SELECT count(*) FROM plugin_servers ps WHERE ps.plugin_id = p.id AND ps.deleted IS FALSE) AS server_count,
  (
    SELECT count(*)
    FROM skill_distributions sd
    JOIN skills s
      ON s.id = sd.skill_id
      AND s.project_id = sd.project_id
      AND s.archived_at IS NULL
    WHERE sd.plugin_id = p.id
      AND sd.project_id = p.project_id
      AND sd.channel = 'plugin'
      AND sd.assistant_id IS NULL
      AND sd.revoked_at IS NULL
      AND EXISTS (
        SELECT 1
        FROM skill_versions sv
        LEFT JOIN skill_version_origins svo
          ON svo.skill_version_id = sv.id
        WHERE sv.skill_id = sd.skill_id
          AND sv.spec_valid IS TRUE
          AND (sd.pinned_version_id IS NULL OR sv.id = sd.pinned_version_id)
          AND (
            sd.pinned_version_id IS NOT NULL
            OR svo.origin IS DISTINCT FROM 'captured'
            OR NOT EXISTS (
              SELECT 1
              FROM skill_versions authored
              LEFT JOIN skill_version_origins authored_origin
                ON authored_origin.skill_version_id = authored.id
              WHERE authored.skill_id = sv.skill_id
                AND authored_origin.origin IS DISTINCT FROM 'captured'
            )
          )
      )
  ) AS skill_count,
  (SELECT count(*) FROM plugin_assignments pa WHERE pa.plugin_id = p.id) AS assignment_count
FROM plugins p
WHERE p.id = @id
  AND p.organization_id = @organization_id
  AND p.project_id = @project_id
  AND p.deleted IS FALSE;

-- name: ListPlugins :many
SELECT
  p.*,
  (SELECT count(*) FROM plugin_servers ps WHERE ps.plugin_id = p.id AND ps.deleted IS FALSE) AS server_count,
  (
    SELECT count(*)
    FROM skill_distributions sd
    JOIN skills s
      ON s.id = sd.skill_id
      AND s.project_id = sd.project_id
      AND s.archived_at IS NULL
    WHERE sd.plugin_id = p.id
      AND sd.project_id = p.project_id
      AND sd.channel = 'plugin'
      AND sd.assistant_id IS NULL
      AND sd.revoked_at IS NULL
      AND EXISTS (
        SELECT 1
        FROM skill_versions sv
        LEFT JOIN skill_version_origins svo
          ON svo.skill_version_id = sv.id
        WHERE sv.skill_id = sd.skill_id
          AND sv.spec_valid IS TRUE
          AND (sd.pinned_version_id IS NULL OR sv.id = sd.pinned_version_id)
          AND (
            sd.pinned_version_id IS NOT NULL
            OR svo.origin IS DISTINCT FROM 'captured'
            OR NOT EXISTS (
              SELECT 1
              FROM skill_versions authored
              LEFT JOIN skill_version_origins authored_origin
                ON authored_origin.skill_version_id = authored.id
              WHERE authored.skill_id = sv.skill_id
                AND authored_origin.origin IS DISTINCT FROM 'captured'
            )
          )
      )
  ) AS skill_count,
  (SELECT count(*) FROM plugin_assignments pa WHERE pa.plugin_id = p.id) AS assignment_count
FROM plugins p
WHERE p.organization_id = @organization_id
  AND p.project_id = @project_id
  AND p.deleted IS FALSE
ORDER BY p.created_at DESC;

-- name: ListActivePluginsForProject :many
-- Seeds package resolution with every active plugin so empty plugins are not
-- omitted merely because they have no server or skill rows.
SELECT *
FROM plugins
WHERE project_id = @project_id
  AND deleted IS FALSE
  AND (COALESCE(cardinality(@plugin_ids::uuid[]), 0) = 0 OR id = ANY(@plugin_ids::uuid[]))
ORDER BY slug ASC;

-- name: UpdatePlugin :one
-- A NULL auto_sync_enabled or auto_add_servers_enabled argument keeps the
-- plugin's current setting.
UPDATE plugins
SET name = @name,
    slug = @slug,
    description = sqlc.narg('description'),
    auto_sync_enabled = COALESCE(sqlc.narg('auto_sync_enabled')::boolean, auto_sync_enabled),
    auto_add_servers_enabled = COALESCE(sqlc.narg('auto_add_servers_enabled')::boolean, auto_add_servers_enabled),
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE
RETURNING *;

-- name: ListAutoSyncPausedPluginSlugs :many
-- Slugs of the project's plugins whose auto sync is off. An automatic publish
-- keeps each of them as it was last published; only a manual sync publishes
-- their pending changes.
SELECT slug
FROM plugins
WHERE project_id = @project_id
  AND deleted IS FALSE
  AND auto_sync_enabled IS FALSE
ORDER BY slug ASC;

-- name: SoftDeletePluginServers :exec
-- Soft-deletes all servers belonging to a plugin.
UPDATE plugin_servers
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE plugin_id = @plugin_id
  AND deleted IS FALSE;

-- name: DeletePlugin :exec
UPDATE plugins
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE;

-- name: GetPluginServerByBackend :one
-- Look up a live plugin server by its mcp_server backend.
-- Used by AttachToDefaultPlugin to no-op on already-attached servers before
-- inserting: a duplicate insert can trip the (plugin_id, display_name)
-- unique index rather than a backend one, and either way the failed
-- statement aborts the caller's surrounding transaction.
SELECT id, plugin_id, project_id, mcp_server_id, meta_mcp_server_id, display_name, policy, sort_order, created_at, updated_at, deleted_at, deleted FROM plugin_servers
WHERE plugin_id = @plugin_id
  AND EXISTS (
    SELECT 1 FROM plugins
    WHERE plugins.id = plugin_servers.plugin_id
      AND plugins.project_id = @project_id
      AND plugins.organization_id = @organization_id
  )
  AND mcp_server_id = @mcp_server_id
  AND deleted IS FALSE
ORDER BY created_at, id
LIMIT 1;

-- name: PluginServerDisplayNameExists :one
-- Reports whether a live plugin server on the plugin already uses the display
-- name. AttachToDefaultPlugin checks this before inserting so it can uniquify
-- the name instead of tripping the (plugin_id, display_name) unique index,
-- whose failed insert would abort the caller's surrounding transaction.
-- Joins plugins to scope by project_id as defense-in-depth against IDOR.
SELECT EXISTS (
  SELECT 1 FROM plugin_servers
  JOIN plugins ON plugins.id = plugin_servers.plugin_id
  WHERE plugin_servers.plugin_id = @plugin_id
    AND plugins.project_id = @project_id
    AND plugin_servers.display_name = @display_name
    AND plugin_servers.deleted IS FALSE
);

-- name: SoftDeletePluginServersByMCPServerID :many
-- Soft-deletes every live plugin server backed by the mcp_server, joining
-- plugins for project scoping. Returns the removed rows with their plugin's
-- name and slug so callers can audit-log each removal. Used by mcpservers on
-- server deletion so a deleted server does not keep holding a plugin's
-- display name: the (plugin_id, display_name) unique index only excludes
-- soft-deleted rows.
UPDATE plugin_servers
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
FROM plugins
WHERE plugins.id = plugin_servers.plugin_id
  AND plugins.project_id = @project_id
  AND plugin_servers.mcp_server_id = @mcp_server_id
  AND plugin_servers.deleted IS FALSE
RETURNING plugin_servers.id, plugin_servers.plugin_id, plugin_servers.project_id, plugin_servers.mcp_server_id, plugin_servers.meta_mcp_server_id, plugin_servers.display_name, plugin_servers.policy, plugin_servers.sort_order, plugin_servers.created_at, plugin_servers.updated_at, plugin_servers.deleted_at, plugin_servers.deleted, plugins.name AS plugin_name, plugins.slug AS plugin_slug;

-- name: SoftDeletePluginServersByGatewayID :many
UPDATE plugin_servers
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
FROM plugins
WHERE plugins.id = plugin_servers.plugin_id
  AND plugins.project_id = @project_id
  AND plugins.organization_id = @organization_id
  AND plugin_servers.meta_mcp_server_id = @gateway_id
  AND plugin_servers.deleted IS FALSE
RETURNING plugin_servers.id, plugin_servers.plugin_id, plugin_servers.project_id, plugin_servers.mcp_server_id, plugin_servers.meta_mcp_server_id, plugin_servers.display_name, plugin_servers.policy, plugin_servers.sort_order, plugin_servers.created_at, plugin_servers.updated_at, plugin_servers.deleted_at, plugin_servers.deleted, plugins.name AS plugin_name, plugins.slug AS plugin_slug;

-- name: HasPluginMembershipForGateway :one
SELECT EXISTS (
  SELECT 1 FROM plugin_servers ps
  JOIN plugins p ON p.id = ps.plugin_id AND p.project_id = @project_id AND p.deleted IS FALSE
  JOIN meta_mcp_servers g ON g.id = ps.meta_mcp_server_id
    AND g.project_id = p.project_id AND g.organization_id = p.organization_id AND g.deleted IS FALSE
  WHERE ps.deleted IS FALSE AND g.id = @gateway_id
)::bool;

-- name: AddPluginServer :one
-- MCP server backends only. Gateway attachments must use
-- AddGatewayPluginServer, which supplies the project scope explicitly.
INSERT INTO plugin_servers (plugin_id, mcp_server_id, display_name, policy, sort_order)
VALUES (
  @plugin_id,
  @mcp_server_id,
  @display_name,
  @policy,
  @sort_order
)
RETURNING id, plugin_id, project_id, mcp_server_id, meta_mcp_server_id, display_name, policy, sort_order, created_at, updated_at, deleted_at, deleted;

-- name: HasCanonicalWrapper :one
-- A hosted entry is stored under its toolset's live canonical wrapper, which shares the toolset id.
SELECT EXISTS (
  SELECT 1 FROM mcp_servers
  WHERE id = @toolset_id AND toolset_id = @toolset_id AND project_id = @project_id
    AND deleted IS FALSE
)::bool;

-- name: ListCanonicalWrapperIDs :many
-- Of the given ids, those that are a live canonical hosted wrapper (toolset id = server id) of a live toolset in the project.
SELECT s.id FROM mcp_servers s
JOIN toolsets t ON t.id = s.toolset_id AND t.project_id = s.project_id AND t.deleted IS FALSE
WHERE s.project_id = @project_id AND s.id = ANY(@ids::uuid[]) AND s.toolset_id = s.id AND s.deleted IS FALSE;

-- name: AddGatewayPluginServer :one
INSERT INTO plugin_servers (plugin_id, project_id, meta_mcp_server_id, display_name, policy, sort_order)
SELECT p.id, p.project_id, @meta_mcp_server_id, @display_name, @policy, @sort_order
FROM plugins p
JOIN meta_mcp_servers g ON g.id = @meta_mcp_server_id
  AND g.project_id = p.project_id AND g.deleted IS FALSE
WHERE p.id = @plugin_id AND p.project_id = @project_id AND p.deleted IS FALSE
RETURNING id, plugin_id, project_id, mcp_server_id, meta_mcp_server_id, display_name, policy, sort_order, created_at, updated_at, deleted_at, deleted;

-- name: GetGatewayForPluginServer :one
SELECT g.id, g.name, g.visibility, (g.user_session_issuer_id IS NOT NULL)::bool AS has_oauth,
  EXISTS (
    SELECT 1 FROM mcp_endpoints e
    LEFT JOIN custom_domains cd ON cd.id = e.custom_domain_id AND cd.organization_id = g.organization_id
      AND cd.activated IS TRUE AND cd.verified IS TRUE AND cd.deleted IS FALSE
    WHERE e.meta_mcp_server_id = g.id AND e.project_id = g.project_id AND e.deleted IS FALSE
      AND (e.custom_domain_id IS NULL OR cd.id IS NOT NULL)
  ) AS has_endpoint
FROM meta_mcp_servers g
WHERE g.id = @meta_mcp_server_id AND g.project_id = @project_id AND g.deleted IS FALSE;

-- name: GetMcpServerForPluginServer :one
-- Resolve an mcp_server for plugin-server validation, scoped to the project so
-- IDs alone are never trusted. has_endpoint reports whether the server has at
-- least one usable endpoint so the caller can reject unpublishable servers.
-- is_unproxied reports whether the server is backed by an unproxied MCP
-- server, which is never proxied and so never has an mcp_endpoints row; the
-- caller exempts those servers from the has_endpoint requirement.
SELECT
  s.id,
  s.name,
  s.slug,
  s.visibility,
  EXISTS (
    SELECT 1 FROM mcp_endpoints e
    WHERE e.mcp_server_id = s.id AND e.deleted IS FALSE
  ) AS has_endpoint,
  (s.unproxied_mcp_server_id IS NOT NULL)::boolean AS is_unproxied
FROM mcp_servers s
WHERE
  s.id = @mcp_server_id
  AND s.project_id = @project_id
  AND s.deleted IS FALSE;

-- name: ListPluginServers :many
SELECT id, plugin_id, project_id, mcp_server_id, meta_mcp_server_id, display_name, policy, sort_order, created_at, updated_at, deleted_at, deleted
FROM plugin_servers
WHERE plugin_id = @plugin_id
  AND deleted IS FALSE
ORDER BY sort_order ASC, created_at ASC;

-- name: ListPluginServersByPluginIDs :many
-- Batch variant of ListPluginServers for callers that need every server for
-- a set of plugins (e.g. ListPlugins) without one round-trip per plugin.
-- Joins plugins and scopes by project_id as defense-in-depth, so this stays
-- safe even if a future caller passes plugin IDs it hasn't already scoped.
SELECT plugin_servers.id, plugin_servers.plugin_id, plugin_servers.project_id, plugin_servers.mcp_server_id, plugin_servers.meta_mcp_server_id, plugin_servers.display_name, plugin_servers.policy, plugin_servers.sort_order, plugin_servers.created_at, plugin_servers.updated_at, plugin_servers.deleted_at, plugin_servers.deleted
FROM plugin_servers
JOIN plugins ON plugins.id = plugin_servers.plugin_id
WHERE plugin_servers.plugin_id = ANY(@plugin_ids::uuid[])
  AND plugins.project_id = @project_id
  AND plugin_servers.deleted IS FALSE
ORDER BY plugin_servers.plugin_id, plugin_servers.sort_order ASC, plugin_servers.created_at ASC;

-- name: UpdatePluginServer :one
UPDATE plugin_servers
SET display_name = @display_name,
    policy = @policy,
    sort_order = @sort_order,
    updated_at = clock_timestamp()
WHERE id = @id
  AND plugin_id = @plugin_id
  AND deleted IS FALSE
RETURNING id, plugin_id, project_id, mcp_server_id, meta_mcp_server_id, display_name, policy, sort_order, created_at, updated_at, deleted_at, deleted;

-- name: SyncMcpServerDisplayName :execrows
-- Keep auto-derived plugin server names in sync with their MCP server while
-- preserving names customized through UpdatePluginServer.
UPDATE plugin_servers ps
SET display_name = @new_display_name,
    updated_at = clock_timestamp()
FROM plugins p
WHERE ps.plugin_id = p.id
  AND p.project_id = @project_id
  AND p.deleted IS FALSE
  AND ps.mcp_server_id = @mcp_server_id
  AND ps.display_name = @old_display_name
  AND ps.deleted IS FALSE
  AND NOT EXISTS (
    SELECT 1
    FROM plugin_servers sibling
    WHERE sibling.plugin_id = ps.plugin_id
      AND sibling.id <> ps.id
      AND sibling.display_name = @new_display_name
      AND sibling.deleted IS FALSE
  );

-- name: RemovePluginServer :one
-- Soft-deletes a plugin server and returns the removed row so the caller can
-- record the correct backend (toolset vs mcp_server) in the audit log.
UPDATE plugin_servers
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE id = @id
  AND plugin_id = @plugin_id
  AND deleted IS FALSE
RETURNING id, plugin_id, project_id, mcp_server_id, meta_mcp_server_id, display_name, policy, sort_order, created_at, updated_at, deleted_at, deleted;

-- name: HasPluginGithubConnectionForProject :one
SELECT EXISTS (
  SELECT 1 FROM plugin_github_connections WHERE project_id = @project_id
)::bool;

-- name: HasPluginMembershipForMCPServer :one
SELECT EXISTS (
  SELECT 1 FROM plugin_servers ps
  JOIN plugins p ON p.id = ps.plugin_id AND p.project_id = @project_id AND p.deleted IS FALSE
  JOIN mcp_servers s ON s.id = @mcp_server_id AND s.project_id = p.project_id AND s.deleted IS FALSE
  WHERE ps.deleted IS FALSE
    AND ps.mcp_server_id = s.id
)::bool;

-- name: HasPluginMembershipForToolset :one
-- A toolset reaches a package through an enabled MCP server it backs,
-- mirroring the package-generation queries. The toolset must belong to
-- the project, but its own deleted flag is ignored so a deletion can still be
-- traced to the plugins that carried it.
SELECT EXISTS (
  SELECT 1 FROM plugin_servers ps
  JOIN plugins p ON p.id = ps.plugin_id AND p.project_id = @project_id AND p.deleted IS FALSE
  JOIN toolsets t ON t.id = @toolset_id::uuid AND t.project_id = p.project_id
  JOIN mcp_servers s ON s.id = ps.mcp_server_id AND s.project_id = p.project_id
    AND s.deleted IS FALSE AND s.visibility <> 'disabled'
  WHERE ps.deleted IS FALSE
    AND s.toolset_id = t.id
)::bool;


-- name: AddPluginAssignment :one
-- Scoped to the org: the row is inserted only when @plugin_id resolves to a
-- non-deleted plugin in @organization_id, so a mismatched (plugin, org) pair
-- can never create a cross-tenant assignment. Returns no row (ErrNoRows) when
-- the plugin does not belong to the org. An empty @install_mode stores
-- 'default'. An existing row keeps its install mode.
INSERT INTO plugin_assignments (plugin_id, organization_id, principal_urn, install_mode)
SELECT p.id, @organization_id, @principal_urn, COALESCE(NULLIF(@install_mode::text, ''), 'default')
FROM plugins p
WHERE p.id = @plugin_id
  AND p.organization_id = @organization_id
  AND p.deleted IS FALSE
ON CONFLICT (plugin_id, principal_urn) DO UPDATE
  SET principal_urn = EXCLUDED.principal_urn
RETURNING *;

-- name: ListPluginAssignments :many
SELECT pa.*
FROM plugin_assignments pa
JOIN plugins p
  ON p.id = pa.plugin_id
  AND p.organization_id = pa.organization_id
  AND p.deleted IS FALSE
WHERE pa.plugin_id = @plugin_id
  AND pa.organization_id = @organization_id
  AND p.project_id = @project_id;

-- name: RemoveAllPluginAssignments :execrows
DELETE FROM plugin_assignments pa
USING plugins p
WHERE p.id = pa.plugin_id
  AND p.organization_id = pa.organization_id
  AND pa.plugin_id = @plugin_id
  AND pa.organization_id = @organization_id
  AND p.project_id = @project_id;

-- name: ListPluginsForRoleDeletion :many
-- Discover across the organization's projects, including archived plugins.
-- Each subsequent assignment deletion is scoped to the discovered project.
SELECT p.*
FROM plugins p
JOIN plugin_assignments pa ON pa.plugin_id = p.id AND pa.organization_id = p.organization_id
WHERE pa.organization_id = @organization_id
  AND pa.principal_urn = @principal_urn
ORDER BY p.id;

-- name: ListPluginsForGlobalRoleDeletion :many
-- Global role deletion discovers this exact principal across organizations.
-- Each subsequent assignment deletion retains that plugin's tenant/project scope.
SELECT p.*
FROM plugins p
JOIN plugin_assignments pa ON pa.plugin_id = p.id AND pa.organization_id = p.organization_id
WHERE pa.principal_urn = @principal_urn
ORDER BY p.id;

-- name: RemoveDeletedRolePluginAssignment :execrows
DELETE FROM plugin_assignments pa
USING plugins p
WHERE p.id = pa.plugin_id
  AND p.organization_id = pa.organization_id
  AND pa.organization_id = @organization_id
  AND p.project_id = @project_id
  AND pa.plugin_id = @plugin_id
  AND pa.principal_urn = @principal_urn;

-- name: ListPluginAudienceForRoleDeletionAudit :many
-- Include archived plugins: cleanup changes their audience too.
SELECT pa.principal_urn, pa.install_mode
FROM plugin_assignments pa
JOIN plugins p ON p.id = pa.plugin_id AND p.organization_id = pa.organization_id
WHERE pa.organization_id = @organization_id
  AND p.project_id = @project_id
  AND pa.plugin_id = @plugin_id
ORDER BY pa.principal_urn;

-- name: ListPluginEnvironmentConfigsForProject :many
-- Batch companion to ListPluginsWithMcpServersForProject. A hosted entry's
-- environment comes from its toolset, keyed by the canonical wrapper id (the
-- toolset's own id).
SELECT DISTINCT
  t.id AS toolset_id,
  ec.variable_name,
  ec.header_display_name
FROM plugin_servers ps
JOIN plugins p ON p.id = ps.plugin_id AND p.deleted IS FALSE
JOIN toolsets t ON t.id = ps.mcp_server_id AND t.project_id = p.project_id AND t.deleted IS FALSE
  AND EXISTS (SELECT 1 FROM mcp_servers c WHERE c.id = t.id AND c.toolset_id = c.id AND c.project_id = p.project_id)
JOIN mcp_metadata md ON md.mcp_server_id = t.id AND md.project_id = p.project_id
JOIN mcp_environment_configs ec ON ec.mcp_metadata_id = md.id AND ec.project_id = p.project_id
WHERE p.project_id = @project_id
  AND ps.deleted IS FALSE
  AND (COALESCE(cardinality(@plugin_ids::uuid[]), 0) = 0 OR p.id = ANY(@plugin_ids::uuid[]))
  AND ec.provided_by = 'user'
ORDER BY t.id, ec.variable_name ASC, ec.header_display_name ASC;

-- name: ListPluginsWithMcpServersForProject :many
-- Plugin generation for mcp_server-keyed entries. Each server resolves to
-- a single usable endpoint: custom-domain endpoints win over platform
-- endpoints, then oldest created_at.
-- Resolving the host inside the selection keeps endpoint choice and URL-host
-- construction in lockstep, so a dangling custom-domain endpoint is never
-- picked and emitted as a (wrong) platform URL. A server backed by an
-- unproxied MCP server never has an mcp_endpoints row, so it's resolved via
-- unproxied_mcp_servers, exposing the vendor's own URL. Servers
-- with neither a usable endpoint nor an unproxied backing are dropped unless
-- their stored network mode needs fail-closed validation. Private-only
-- endpoints are picked only from the ingress-pinned namespace; absence blocks
-- publication in Go.
-- env_toolset_id is set only for a toolset's canonical wrapper, whose
-- environment comes from the toolset.
SELECT
  p.id AS plugin_id,
  p.name AS plugin_name,
  p.slug AS plugin_slug,
  p.description AS plugin_description,
  p.organization_id AS plugin_organization_id,
  ps.id AS server_id,
  ps.display_name AS server_display_name,
  ps.policy AS server_policy,
  ps.sort_order AS server_sort_order,
  ps.mcp_server_id,
  s.slug AS mcp_server_slug,
  (s.visibility = 'public')::bool AS mcp_server_is_public,
  (s.user_session_issuer_id IS NOT NULL)::bool AS mcp_server_is_oauth,
  COALESCE(ep.slug, '')::text AS endpoint_slug,
  ep.custom_domain AS endpoint_custom_domain,
  ump.url AS unproxied_url,
  s.network_access_mode,
  COALESCE(private_ep.slug, '') AS private_endpoint_slug,
  ingress.dns_name AS private_dns_name,
  envt.id AS env_toolset_id
FROM plugins p
JOIN plugin_servers ps ON ps.plugin_id = p.id AND ps.deleted IS FALSE AND ps.meta_mcp_server_id IS NULL
JOIN mcp_servers s ON s.id = ps.mcp_server_id AND s.deleted IS FALSE AND s.project_id = p.project_id AND s.visibility <> 'disabled'
LEFT JOIN network_ingresses ingress ON ingress.organization_id = p.organization_id AND ingress.enabled IS TRUE AND ingress.deleted IS FALSE
LEFT JOIN LATERAL (
  SELECT e.slug
  FROM mcp_endpoints e
  WHERE e.mcp_server_id = s.id AND e.project_id = p.project_id AND e.deleted IS FALSE
    AND ((ingress.endpoint_namespace_kind = 'platform' AND ingress.custom_domain_id IS NULL AND e.custom_domain_id IS NULL)
      OR (ingress.endpoint_namespace_kind = 'custom_domain' AND ingress.custom_domain_id IS NOT NULL AND e.custom_domain_id = ingress.custom_domain_id))
  ORDER BY e.created_at, e.id
  LIMIT 1
) private_ep ON TRUE
LEFT JOIN LATERAL (
  SELECT e.slug, cd.domain AS custom_domain, e.created_at
  FROM mcp_endpoints e
  LEFT JOIN custom_domains cd
    ON cd.id = e.custom_domain_id
	AND cd.organization_id = p.organization_id
    AND cd.activated IS TRUE
    AND cd.verified IS TRUE
    AND cd.deleted IS FALSE
  WHERE e.mcp_server_id = s.id
	AND e.project_id = p.project_id
    AND e.deleted IS FALSE
    AND (e.custom_domain_id IS NULL OR cd.id IS NOT NULL)
  ORDER BY (e.custom_domain_id IS NULL) ASC, e.created_at ASC, e.id ASC
  LIMIT 1
) ep ON TRUE
LEFT JOIN unproxied_mcp_servers ump ON ump.id = s.unproxied_mcp_server_id AND ump.project_id = p.project_id AND ump.deleted IS FALSE
LEFT JOIN remote_mcp_servers rms ON rms.id = s.remote_mcp_server_id AND rms.project_id = p.project_id AND rms.deleted IS FALSE AND rms.transport_type IN ('streamable-http', 'sse')
LEFT JOIN tunneled_mcp_servers tms ON tms.id = s.tunneled_mcp_server_id AND tms.project_id = p.project_id AND tms.deleted IS FALSE AND tms.status <> 'revoked' AND (s.visibility <> 'public' OR tms.allow_public IS TRUE)
LEFT JOIN mcp_servers mcw ON mcw.id = s.toolset_id AND mcw.toolset_id = s.toolset_id AND mcw.project_id = p.project_id AND mcw.deleted IS FALSE
LEFT JOIN toolsets mts ON mts.id = s.toolset_id AND mts.project_id = p.project_id AND mts.deleted IS FALSE AND (mcw.id IS NULL OR mcw.visibility <> 'disabled')
LEFT JOIN toolsets envt ON envt.id = (CASE WHEN s.id = s.toolset_id THEN mts.id END) AND envt.project_id = p.project_id
WHERE p.project_id = @project_id
  AND p.deleted IS FALSE
  AND (COALESCE(cardinality(@plugin_ids::uuid[]), 0) = 0 OR p.id = ANY(@plugin_ids::uuid[]))
  AND (ep.slug IS NOT NULL OR private_ep.slug IS NOT NULL OR ump.url IS NOT NULL OR s.network_access_mode IS NOT NULL)
  AND (
    (s.remote_mcp_server_id IS NOT NULL AND rms.id IS NOT NULL)
    OR (s.tunneled_mcp_server_id IS NOT NULL AND tms.id IS NOT NULL)
    OR (s.toolset_id IS NOT NULL AND mts.id IS NOT NULL)
    OR (s.unproxied_mcp_server_id IS NOT NULL AND ump.id IS NOT NULL)
  )
ORDER BY p.slug, ps.sort_order ASC;

-- name: ListPluginsWithGatewaysForProject :many
SELECT p.id AS plugin_id, p.name AS plugin_name, p.slug AS plugin_slug,
  p.description AS plugin_description, ps.id AS server_id,
  ps.display_name AS server_display_name, ps.policy AS server_policy,
  ps.sort_order AS server_sort_order, g.id AS gateway_id,
  (g.visibility = 'public')::bool AS gateway_is_public,
  (g.user_session_issuer_id IS NOT NULL)::bool AS gateway_is_oauth,
  g.network_access_mode,
  COALESCE(ep.slug, '') AS endpoint_slug, ep.custom_domain AS endpoint_custom_domain,
  (ep.is_domain_root IS TRUE)::bool AS endpoint_is_domain_root,
  COALESCE(private_ep.slug, '') AS private_endpoint_slug,
  ingress.dns_name AS private_dns_name
FROM plugins p
JOIN plugin_servers ps ON ps.plugin_id = p.id AND ps.deleted IS FALSE AND ps.meta_mcp_server_id IS NOT NULL
JOIN meta_mcp_servers g ON g.id = ps.meta_mcp_server_id AND g.project_id = p.project_id AND g.deleted IS FALSE AND g.visibility <> 'disabled'
LEFT JOIN network_ingresses ingress ON ingress.organization_id = p.organization_id AND ingress.enabled IS TRUE AND ingress.deleted IS FALSE
LEFT JOIN LATERAL (
  SELECT e.slug FROM mcp_endpoints e
  WHERE e.meta_mcp_server_id = g.id AND e.project_id = p.project_id AND e.deleted IS FALSE
    AND ((ingress.endpoint_namespace_kind = 'platform' AND ingress.custom_domain_id IS NULL AND e.custom_domain_id IS NULL)
      OR (ingress.endpoint_namespace_kind = 'custom_domain' AND ingress.custom_domain_id IS NOT NULL AND e.custom_domain_id = ingress.custom_domain_id))
  ORDER BY e.created_at, e.id LIMIT 1
) private_ep ON TRUE
LEFT JOIN LATERAL (
  SELECT e.slug, e.is_domain_root, cd.domain AS custom_domain
  FROM mcp_endpoints e
  LEFT JOIN custom_domains cd ON cd.id = e.custom_domain_id AND cd.organization_id = p.organization_id
    AND cd.activated IS TRUE AND cd.verified IS TRUE AND cd.deleted IS FALSE
  WHERE e.meta_mcp_server_id = g.id AND e.project_id = p.project_id AND e.deleted IS FALSE
    AND (e.custom_domain_id IS NULL OR cd.id IS NOT NULL)
  ORDER BY (e.is_domain_root IS TRUE) DESC, (e.custom_domain_id IS NULL) ASC, e.created_at, e.id LIMIT 1
) ep ON TRUE
WHERE p.project_id = @project_id AND p.deleted IS FALSE
  AND (COALESCE(cardinality(@plugin_ids::uuid[]), 0) = 0 OR p.id = ANY(@plugin_ids::uuid[]))
ORDER BY p.slug, ps.sort_order;

-- name: ListAgentPluginCompatibilityIssuesForProject :many
-- Classifies every active intended attachment, including broken references that
-- the package-resolution queries intentionally omit. A tombstoned attachment
-- is not intended and is excluded. Any returned row makes its plugin fail
-- closed for the shared Agent Plugins package while legacy packages continue to
-- render from the subset that resolves.
WITH intended AS (
  SELECT
    p.id AS plugin_id,
    ps.id AS server_id,
    CASE
      WHEN ps.mcp_server_id IS NULL AND ps.meta_mcp_server_id IS NULL THEN 'missing_backend'
      WHEN ps.meta_mcp_server_id IS NOT NULL AND g.id IS NULL THEN 'gateway_missing'
      WHEN ps.meta_mcp_server_id IS NOT NULL AND g.visibility = 'disabled' THEN 'gateway_disabled'
      WHEN ps.meta_mcp_server_id IS NOT NULL AND g.network_access_mode IS NOT NULL AND g.network_access_mode NOT IN ('', 'public_only', 'dual', 'private_only') THEN 'gateway_network_mode_invalid'
      WHEN ps.meta_mcp_server_id IS NOT NULL AND g.network_access_mode = 'private_only' AND NOT EXISTS (
        SELECT 1 FROM network_ingresses ni
        JOIN mcp_endpoints e ON e.meta_mcp_server_id = g.id AND e.project_id = p.project_id AND e.deleted IS FALSE
          AND ((ni.endpoint_namespace_kind = 'platform' AND ni.custom_domain_id IS NULL AND e.custom_domain_id IS NULL)
            OR (ni.endpoint_namespace_kind = 'custom_domain' AND ni.custom_domain_id IS NOT NULL AND e.custom_domain_id = ni.custom_domain_id))
        WHERE ni.organization_id = p.organization_id AND ni.enabled IS TRUE AND ni.deleted IS FALSE
          AND ni.dns_name IS NOT NULL AND ni.dns_name <> ''
      ) THEN 'gateway_private_endpoint_unresolved'
      WHEN ps.meta_mcp_server_id IS NOT NULL AND g.network_access_mode IS DISTINCT FROM 'private_only' AND NOT EXISTS (
        SELECT 1 FROM mcp_endpoints e LEFT JOIN custom_domains cd ON cd.id = e.custom_domain_id
          AND cd.organization_id = p.organization_id AND cd.activated IS TRUE AND cd.verified IS TRUE AND cd.deleted IS FALSE
        WHERE e.meta_mcp_server_id = g.id AND e.project_id = p.project_id AND e.deleted IS FALSE
          AND (e.custom_domain_id IS NULL OR cd.id IS NOT NULL)
      ) THEN 'gateway_endpoint_unresolved'
      WHEN ps.mcp_server_id IS NOT NULL AND s.id IS NULL THEN 'mcp_server_missing'
      WHEN ps.mcp_server_id IS NOT NULL AND s.project_id <> p.project_id THEN 'mcp_server_wrong_project'
      WHEN ps.mcp_server_id IS NOT NULL AND s.deleted IS TRUE THEN 'mcp_server_deleted'
      WHEN ps.mcp_server_id IS NOT NULL AND s.visibility = 'disabled' THEN 'mcp_server_disabled'
      WHEN ps.mcp_server_id IS NOT NULL AND s.network_access_mode IS NOT NULL AND s.network_access_mode NOT IN ('', 'public_only', 'dual', 'private_only') THEN 'mcp_server_network_mode_invalid'
      WHEN ps.mcp_server_id IS NOT NULL AND s.remote_mcp_server_id IS NOT NULL AND (rms.id IS NULL OR rms.project_id <> p.project_id OR rms.deleted IS TRUE) THEN 'remote_backing_unresolved'
	  WHEN ps.mcp_server_id IS NOT NULL AND s.remote_mcp_server_id IS NOT NULL AND rms.transport_type NOT IN ('streamable-http', 'sse') THEN 'remote_transport_unsupported'
	  WHEN ps.mcp_server_id IS NOT NULL AND s.remote_mcp_server_id IS NOT NULL AND EXISTS (
		SELECT 1 FROM remote_mcp_server_headers rmh
		WHERE rmh.remote_mcp_server_id = rms.id AND rmh.deleted IS FALSE AND rmh.value_from_request_header IS NOT NULL
	  ) THEN 'remote_backing_requires_user_header'
      WHEN ps.mcp_server_id IS NOT NULL AND s.tunneled_mcp_server_id IS NOT NULL AND (tms.id IS NULL OR tms.project_id <> p.project_id OR tms.deleted IS TRUE OR tms.status = 'revoked') THEN 'tunneled_backing_unresolved'
	  WHEN ps.mcp_server_id IS NOT NULL AND s.tunneled_mcp_server_id IS NOT NULL AND s.visibility = 'public' AND tms.allow_public IS FALSE THEN 'tunneled_public_consent_missing'
	  WHEN ps.mcp_server_id IS NOT NULL AND s.tunneled_mcp_server_id IS NOT NULL AND EXISTS (
		SELECT 1 FROM tunneled_mcp_server_headers tmh
		WHERE tmh.tunneled_mcp_server_id = tms.id AND tmh.deleted IS FALSE AND tmh.value_from_request_header IS NOT NULL
	  ) THEN 'tunneled_backing_requires_user_header'
      WHEN ps.mcp_server_id IS NOT NULL AND s.toolset_id IS NOT NULL AND (mts.id IS NULL OR mts.project_id <> p.project_id OR mts.deleted IS TRUE OR mcw.visibility = 'disabled') THEN 'toolset_backing_unresolved'
	  WHEN ps.mcp_server_id IS NOT NULL AND s.toolset_id IS NOT NULL AND s.visibility = 'public' AND mcw.visibility <> 'public' THEN 'toolset_backing_auth_mismatch'
      -- Hosted entries read headers from the one metadata row published output uses.
      WHEN ps.mcp_server_id IS NOT NULL AND s.id = s.toolset_id AND EXISTS (
        SELECT 1
        FROM mcp_metadata md
        JOIN mcp_environment_configs ec ON ec.mcp_metadata_id = md.id AND ec.project_id = p.project_id
        WHERE md.mcp_server_id = s.toolset_id AND md.project_id = p.project_id AND ec.provided_by = 'user'
      ) THEN 'mcp_server_requires_user_header'
	  WHEN ps.mcp_server_id IS NOT NULL AND s.id IS DISTINCT FROM s.toolset_id AND EXISTS (
		SELECT 1
		FROM mcp_metadata md
		JOIN mcp_environment_configs ec ON ec.mcp_metadata_id = md.id AND ec.project_id = p.project_id
		WHERE md.mcp_server_id = s.id AND md.project_id = p.project_id AND ec.provided_by = 'user'
	  ) THEN 'mcp_server_requires_user_header'
	  WHEN ps.mcp_server_id IS NOT NULL AND s.id IS DISTINCT FROM s.toolset_id AND s.toolset_id IS NOT NULL AND EXISTS (
		SELECT 1
		FROM mcp_metadata md
		JOIN mcp_environment_configs ec ON ec.mcp_metadata_id = md.id AND ec.project_id = p.project_id
		WHERE md.mcp_server_id = mts.id AND EXISTS (SELECT 1 FROM mcp_servers c WHERE c.id = mts.id AND c.toolset_id = c.id AND c.project_id = p.project_id) AND md.project_id = p.project_id AND ec.provided_by = 'user'
	  ) THEN 'toolset_backing_requires_user_header'
      WHEN ps.mcp_server_id IS NOT NULL AND s.unproxied_mcp_server_id IS NOT NULL AND s.network_access_mode IN ('dual', 'private_only') THEN 'unproxied_private_network_unsupported'
      WHEN ps.mcp_server_id IS NOT NULL AND s.unproxied_mcp_server_id IS NOT NULL AND NOT EXISTS (
        SELECT 1
        FROM unproxied_mcp_servers ump
        WHERE ump.id = s.unproxied_mcp_server_id
          AND ump.project_id = p.project_id
          AND ump.deleted IS FALSE
      ) THEN 'unproxied_backing_unresolved'
      WHEN ps.mcp_server_id IS NOT NULL AND s.network_access_mode = 'private_only' AND NOT EXISTS (
        SELECT 1 FROM network_ingresses ni
        JOIN mcp_endpoints e ON e.project_id = p.project_id AND e.mcp_server_id = s.id AND e.deleted IS FALSE
          AND ((ni.endpoint_namespace_kind = 'platform' AND ni.custom_domain_id IS NULL AND e.custom_domain_id IS NULL)
            OR (ni.endpoint_namespace_kind = 'custom_domain' AND ni.custom_domain_id IS NOT NULL AND e.custom_domain_id = ni.custom_domain_id))
        WHERE ni.organization_id = p.organization_id AND ni.enabled IS TRUE AND ni.deleted IS FALSE
          AND ni.dns_name IS NOT NULL AND ni.dns_name <> ''
      ) THEN 'mcp_server_private_endpoint_unresolved'
      WHEN ps.mcp_server_id IS NOT NULL AND s.unproxied_mcp_server_id IS NULL AND s.network_access_mode IS DISTINCT FROM 'private_only'
        AND s.id IS DISTINCT FROM s.toolset_id AND NOT EXISTS (
        SELECT 1
        FROM mcp_endpoints e
        LEFT JOIN custom_domains cd
          ON cd.id = e.custom_domain_id
		  AND cd.organization_id = p.organization_id
          AND cd.activated IS TRUE
          AND cd.verified IS TRUE
          AND cd.deleted IS FALSE
        WHERE e.mcp_server_id = s.id
		  AND e.project_id = p.project_id
          AND e.deleted IS FALSE
          AND (e.custom_domain_id IS NULL OR cd.id IS NOT NULL)
      ) THEN 'mcp_server_endpoint_unresolved'
    END::text AS reason
  FROM plugins p
  JOIN plugin_servers ps ON ps.plugin_id = p.id AND ps.deleted IS FALSE
  LEFT JOIN meta_mcp_servers g ON g.id = ps.meta_mcp_server_id AND g.project_id = p.project_id AND g.deleted IS FALSE
  LEFT JOIN mcp_servers s ON s.id = ps.mcp_server_id
  LEFT JOIN remote_mcp_servers rms ON rms.id = s.remote_mcp_server_id
  LEFT JOIN tunneled_mcp_servers tms ON tms.id = s.tunneled_mcp_server_id
  LEFT JOIN toolsets mts ON mts.id = s.toolset_id
  LEFT JOIN mcp_servers mcw ON mcw.id = s.toolset_id AND mcw.toolset_id = s.toolset_id AND mcw.project_id = p.project_id AND mcw.deleted IS FALSE
  WHERE p.project_id = @project_id
    AND p.deleted IS FALSE
	AND (COALESCE(cardinality(@plugin_ids::uuid[]), 0) = 0 OR p.id = ANY(@plugin_ids::uuid[]))
), unresolved_skills AS (
  SELECT p.id AS plugin_id, sd.id AS server_id, 'skill_distribution_unresolved'::text AS reason
  FROM plugins p
  JOIN skill_distributions sd ON sd.plugin_id = p.id AND sd.project_id = p.project_id
  LEFT JOIN skills sk ON sk.id = sd.skill_id AND sk.project_id = p.project_id AND sk.archived_at IS NULL
  WHERE p.project_id = @project_id
    AND p.deleted IS FALSE
    AND (COALESCE(cardinality(@plugin_ids::uuid[]), 0) = 0 OR p.id = ANY(@plugin_ids::uuid[]))
    AND sd.channel = 'plugin'
    AND sd.assistant_id IS NULL
    AND sd.revoked_at IS NULL
    AND (
      sk.id IS NULL
      OR NOT EXISTS (
        SELECT 1
        FROM skill_versions sv
        LEFT JOIN skill_version_origins svo
          ON svo.skill_version_id = sv.id
        WHERE sv.skill_id = sd.skill_id
          AND sv.spec_valid IS TRUE
          AND (sd.pinned_version_id IS NULL OR sv.id = sd.pinned_version_id)
          AND (
            sd.pinned_version_id IS NOT NULL
            OR svo.origin IS DISTINCT FROM 'captured'
            OR NOT EXISTS (
              SELECT 1
              FROM skill_versions authored
              LEFT JOIN skill_version_origins authored_origin
                ON authored_origin.skill_version_id = authored.id
              WHERE authored.skill_id = sv.skill_id
                AND authored_origin.origin IS DISTINCT FROM 'captured'
            )
          )
      )
    )
)
SELECT plugin_id, server_id, reason
FROM intended
WHERE reason IS NOT NULL
UNION ALL
SELECT plugin_id, server_id, reason FROM unresolved_skills
ORDER BY plugin_id, server_id;

-- name: GetOrganizationName :one
SELECT name FROM organization_metadata WHERE id = @id;

-- name: IsOrganizationDisabled :one
-- Reports whether the organization is disabled. Every publish reads it first,
-- so a disabled organization's marketplace gets no new commits and no newly
-- minted plugin API keys.
SELECT (disabled_at IS NOT NULL)::boolean AS disabled FROM organization_metadata WHERE id = @id;

-- name: IsOrganizationFeatureEnabled :one
-- Reports whether an organization feature flag is enabled. Mirrors the
-- productfeatures service's read against organization_features so the generator
-- can honour org-level toggles (e.g. hooks_fail_open) at generation time.
SELECT EXISTS (
  SELECT 1
  FROM organization_features
  WHERE organization_id = @organization_id
    AND feature_name = @feature_name
    AND deleted IS FALSE
) AS enabled;

-- name: GetGitHubConnection :one
SELECT *
FROM plugin_github_connections
WHERE project_id = @project_id;

-- name: GetPluginPublishDestination :one
-- Read publication state and its write-once binding in one snapshot. Recovery
-- only changes unbound connections, and commits the new location, binding and
-- reset fingerprints together. A publisher sees the whole change or refuses
-- the old connection, without holding a pool connection across GitHub calls.
SELECT sqlc.embed(c), EXISTS (
  SELECT 1 FROM plugin_repository_bindings b
  WHERE b.project_id = c.project_id AND b.installation_id = c.installation_id
    AND lower(b.repo_owner) = lower(c.repo_owner) AND lower(b.repo_name) = lower(c.repo_name)
) AS bound
FROM plugin_github_connections c
WHERE c.project_id = @project_id;

-- name: ListPluginPublishCandidates :many
-- Lists candidates for the automated generator rollout, paginated by
-- project_id (pass the zero UUID to start): the union of (a) projects that
-- have published before (a plugin_github_connections row exists) -- the
-- original rollout population, kept so an already-connected project isn't
-- silently dropped just because it predates the Default-plugin feature and
-- has had no new attach activity since -- and (b) projects with a Default
-- plugin, published or not. (b) is the periodic safety net for the
-- best-effort initial-publish trigger fired inline by
-- CreateProject/toolsets/mcpendpoints: if that enqueue is ever lost (e.g. a
-- crash between commit and enqueue), this sweep picks it up within one tick
-- instead of leaving it stuck until a human notices. Republishing an
-- unchanged project is cheap -- SkipIfUnchanged short-circuits on the
-- fingerprint check before any GitHub/key work. The publish actor for each
-- row is resolved in this query, using the same fallback order as
-- ResolvePluginPublishActor. Page before resolving actors; key lookups use
-- the existing (organization_id, project_id, id) index prefix.
-- This is a deliberate cross-project sweep, so unlike the tenant-scoped
-- queries it is not constrained to a single project_id. Projects of disabled
-- organizations are left out: nothing is published for them.
WITH candidate_projects AS MATERIALIZED (
  SELECT cp.project_id, p.organization_id
  FROM (
    SELECT c.project_id FROM plugin_github_connections c WHERE c.project_id > @after_project_id
    UNION
    SELECT dp.project_id FROM plugins dp WHERE dp.is_default IS TRUE AND dp.deleted IS FALSE AND dp.project_id > @after_project_id
  ) cp
  JOIN projects p ON p.id = cp.project_id AND p.deleted IS FALSE
  JOIN organization_metadata o ON o.id = p.organization_id AND o.disabled_at IS NULL
  ORDER BY cp.project_id ASC
  LIMIT @result_limit
)
SELECT cp.project_id, cp.organization_id,
  COALESCE(
  (
    SELECT ak.created_by_user_id
    FROM api_keys ak
    JOIN users u ON u.id = ak.created_by_user_id
    JOIN organization_user_relationships our
      ON our.user_id = ak.created_by_user_id
     AND our.organization_id = cp.organization_id
     AND our.deleted IS FALSE
    WHERE ak.organization_id = cp.organization_id
      AND ak.project_id = cp.project_id
      AND ak.deleted IS FALSE
      AND ak.name LIKE 'plugins-mcp-%'
      AND u.deleted_at IS NULL
    ORDER BY ak.created_at DESC
    LIMIT 1
  ),
  (
    SELECT our.user_id
    FROM organization_user_relationships our
    JOIN users u ON u.id = our.user_id
    WHERE our.organization_id = cp.organization_id
      AND our.deleted IS FALSE
      AND our.user_id IS NOT NULL
      AND u.deleted_at IS NULL
    ORDER BY our.created_at ASC, our.user_id ASC
    LIMIT 1
  ),
  ''
)::text AS created_by_user_id
FROM candidate_projects cp
ORDER BY cp.project_id ASC;

-- name: ResolvePluginPublishActor :one
-- Picks the users.id that the plugin API keys minted by a publish are
-- attributed to. GetAPIKeyByKeyHash JOINs users on created_by_user_id, so the
-- id must belong to a current connected member of the organization (a
-- non-deleted users row plus a non-deleted organization_user_relationships
-- row) or the minted keys never authenticate. In order of preference: the
-- preferred actor (the user who made the change) when they are such a member;
-- the creator of the project's newest plugins-mcp API key when they still
-- are, so successive publishes keep one attribution; otherwise the
-- organization's oldest connected member. Returns '' when the organization has
-- no member at all.
SELECT COALESCE(
  (
    SELECT our.user_id
    FROM organization_user_relationships our
    JOIN users u ON u.id = our.user_id
    WHERE our.organization_id = @organization_id
      AND our.user_id = @preferred_user_id::text
      AND our.deleted IS FALSE
      AND u.deleted_at IS NULL
    LIMIT 1
  ),
  (
    SELECT ak.created_by_user_id
    FROM api_keys ak
    JOIN users u ON u.id = ak.created_by_user_id
    JOIN organization_user_relationships our
      ON our.user_id = ak.created_by_user_id
     AND our.organization_id = @organization_id
     AND our.deleted IS FALSE
    WHERE ak.organization_id = @organization_id
      AND ak.project_id = @project_id::uuid
      AND ak.deleted IS FALSE
      AND ak.name LIKE 'plugins-mcp-%'
      AND u.deleted_at IS NULL
    ORDER BY ak.created_at DESC
    LIMIT 1
  ),
  (
    SELECT our.user_id
    FROM organization_user_relationships our
    JOIN users u ON u.id = our.user_id
    WHERE our.organization_id = @organization_id
      AND our.deleted IS FALSE
      AND our.user_id IS NOT NULL
      AND u.deleted_at IS NULL
    ORDER BY our.created_at ASC, our.user_id ASC
    LIMIT 1
  ),
  ''
)::text AS user_id;

-- name: GetGitHubConnectionByMarketplaceTokenHash :one
-- Resolves a marketplace proxy URL token, by its hash, to the upstream
-- connection. The token is the auth credential, so there's no project scope to
-- apply ahead of it.
SELECT *
FROM plugin_github_connections
WHERE marketplace_token_hash = @marketplace_token_hash;

-- name: ResolveGitHubConnectionByMarketplaceToken :one
-- Resolves a marketplace proxy URL token to the upstream connection by the
-- token's hash or, until the marketplace token backfill moves it, through the
-- deprecated plaintext marketplace_token column. One statement reads one
-- snapshot, so a token the backfill moves during a request still resolves.
-- plaintext_token reports which form matched. The token is the auth
-- credential, so there's no project scope to apply ahead of it.
-- organization_disabled lets the caller refuse a token whose organization is
-- disabled before minting an installation token. The organization is reached
-- through the project because the connection's own organization_id is
-- nullable until its backfill completes.
SELECT sqlc.embed(plugin_github_connections),
       (plugin_github_connections.marketplace_token_hash IS NULL)::boolean AS plaintext_token,
       (om.disabled_at IS NOT NULL)::boolean AS organization_disabled
FROM plugin_github_connections
JOIN projects p ON p.id = plugin_github_connections.project_id
JOIN organization_metadata om ON om.id = p.organization_id
WHERE (
       plugin_github_connections.marketplace_token_hash = @marketplace_token_hash
       OR (
           plugin_github_connections.marketplace_token_hash IS NULL
           AND plugin_github_connections.marketplace_token = @marketplace_token::text
       )
   )
LIMIT 1;

-- name: LockPluginRepositoryBinding :exec
-- Serialize first publish provisioning and staff migration for a project.
SELECT pg_advisory_xact_lock(hashtextextended('plugin-repository:' || CAST(sqlc.arg(project_id) AS uuid)::text, 0));

-- name: TryLockPluginRepositoryProvisioningSlot :one
-- At most one first publish per database holds a session during GitHub I/O.
SELECT pg_try_advisory_lock(hashtextextended('plugin-repository-provisioning-slot', 0)) AS locked;

-- name: TryLockPluginRepositoryBinding :one
-- Optional package updates must not wait for a publisher while holding other resource locks.
SELECT pg_try_advisory_xact_lock(hashtextextended('plugin-repository:' || CAST(sqlc.arg(project_id) AS uuid)::text, 0)) AS locked;

-- name: TryLockPluginRepositoryBindingSession :one
-- Use the same key as the transaction lock used by staff migration.
SELECT pg_try_advisory_lock(hashtextextended('plugin-repository:' || CAST(sqlc.arg(project_id) AS uuid)::text, 0)) AS locked;

-- name: UnlockPluginRepositoryProvisioningSlot :one
SELECT pg_advisory_unlock(hashtextextended('plugin-repository-provisioning-slot', 0)) AS unlocked;

-- name: UnlockPluginRepositoryBindingSession :one
SELECT pg_advisory_unlock(hashtextextended('plugin-repository:' || CAST(sqlc.arg(project_id) AS uuid)::text, 0)) AS unlocked;

-- name: GetPluginRepositoryBinding :one
SELECT *
FROM plugin_repository_bindings
WHERE project_id = @project_id::uuid;

-- name: InsertPluginRepositoryBinding :exec
-- A binding cannot be replaced by another repository or claimed by another project.
INSERT INTO plugin_repository_bindings (project_id, repository_id, repo_owner, repo_name, installation_id)
VALUES (@project_id::uuid, @repository_id, @repo_owner, @repo_name, @installation_id);

-- name: UpsertGitHubConnection :one
-- Inserts or refreshes a project's GitHub connection. It never writes the
-- marketplace token. When the connection has no token yet, the publish path
-- stores one through package marketplacetokens, in the same transaction.
-- organization_id is the project's organization; an existing value is kept, so
-- a connection never moves to another organization's key. published_mcp_fingerprints,
-- published_hooks_version, and published_hooks_config record the per-plugin MCP
-- content hashes, the hooks generator version, and the hook-output-affecting
-- config just published; all are always overwritten so subsequent rollout runs
-- can detect independently whether the MCP or hooks component changed (including
-- hooks config drift a version bump can't capture, e.g. a marketplace rename or
-- browser-login toggle). published_hooks_config also records, under
-- published_marketplace_name, the marketplace name the repo was published under,
-- which freezes the project's marketplace name.
INSERT INTO plugin_github_connections (project_id, organization_id, installation_id, repo_owner, repo_name, published_mcp_fingerprints, published_hooks_version, published_hooks_config)
VALUES (@project_id, sqlc.narg('organization_id'), @installation_id, @repo_owner, @repo_name, @published_mcp_fingerprints, @published_hooks_version, @published_hooks_config)
ON CONFLICT (project_id) DO UPDATE
  SET installation_id = EXCLUDED.installation_id,
      organization_id = COALESCE(plugin_github_connections.organization_id, EXCLUDED.organization_id),
      repo_owner = EXCLUDED.repo_owner,
      repo_name = EXCLUDED.repo_name,
      published_mcp_fingerprints = EXCLUDED.published_mcp_fingerprints,
      published_hooks_version = EXCLUDED.published_hooks_version,
      published_hooks_config = EXCLUDED.published_hooks_config,
      updated_at = clock_timestamp()
RETURNING *;

-- name: RecordPublishedMarketplaceName :exec
-- Records the marketplace.json name a project's repo is known to hold, under
-- the published_marketplace_name key of published_hooks_config, without a
-- republish. The publish path calls it when it skips an unchanged publish:
-- matching shared MCP fingerprints prove the repo already carries that name.
-- It writes only while the recorded name still equals the one the caller read
-- (NULL when none was recorded), so it never overwrites a name that a
-- concurrent publish recorded. updated_at stays the last-published timestamp.
-- The key is not a hooks config field, so this never reads as a hooks change.
UPDATE plugin_github_connections
SET published_hooks_config = jsonb_set(
    COALESCE(published_hooks_config, '{}'::jsonb),
    '{published_marketplace_name}',
    to_jsonb(@marketplace_name::text)
  )
WHERE project_id = @project_id
  AND published_hooks_config ->> 'published_marketplace_name' IS NOT DISTINCT FROM sqlc.narg('recorded_marketplace_name')::text;

-- name: ForgetPublishedMarketplaceName :exec
-- Drops the recorded published marketplace name when it is the override an
-- admin just cleared. That name came from the override, not from the project's
-- default, so the project returns to its computed name and records it on its
-- next publish. A recorded name that differs from the cleared override is
-- still live in the repo (the override never published), so it stays.
-- updated_at stays the last-published timestamp.
UPDATE plugin_github_connections
SET published_hooks_config = published_hooks_config - 'published_marketplace_name'
WHERE project_id = @project_id
  AND published_hooks_config ->> 'published_marketplace_name' = @cleared_override::text;

-- name: GetGitHubConnectionOwner :one
-- Resolves which project currently owns a given installation/repo pair, and
-- whether that project has since been soft-deleted. Used to self-heal a
-- plugin_github_connections_installation_repo_key conflict on
-- UpsertGitHubConnection: a soft-deleted project's repo claim is stale (soft
-- deletes never clean up this table) and can be reclaimed by whichever
-- active project computes the same repo name next.
SELECT c.project_id, p.deleted AS project_deleted
FROM plugin_github_connections c
JOIN projects p ON p.id = c.project_id
WHERE c.installation_id = @installation_id
  AND LOWER(c.repo_owner) = LOWER(@repo_owner)
  AND LOWER(c.repo_name) = LOWER(@repo_name);

-- name: DeleteGitHubConnection :exec
-- Hard-deletes a project's GitHub connection row. plugin_github_connections
-- has no soft-delete column of its own; used only to reclaim a stale row left
-- behind by a soft-deleted project (see GetGitHubConnectionOwner) so its repo
-- slot can be reused by the project that now legitimately claims it.
DELETE FROM plugin_github_connections WHERE project_id = @project_id;

-- name: DeleteMarketplaceSettingsFixture :exec
-- Restore pre-settings state to test first publication and legacy defaults.
DELETE FROM project_marketplace_settings WHERE project_id = @project_id;

-- name: GetMarketplaceSettings :one
SELECT *
FROM project_marketplace_settings
WHERE project_id = @project_id;

-- name: GetProjectMarketplaceNameContext :one
-- Returns a project's slug and whether it's its org's default project (oldest by
-- created_at, then id), the two inputs needed to resolve its marketplace name — read from the
-- project row rather than trusting auth-context fields that some auth flows
-- (e.g. project-scoped API keys) leave unset.
SELECT
  pr.slug AS project_slug,
  (pr.id = (
    SELECT p2.id
    FROM projects p2
    WHERE p2.organization_id = pr.organization_id
      AND p2.deleted IS FALSE
    ORDER BY p2.created_at ASC, p2.id ASC
    LIMIT 1
  )) AS is_default_project
FROM projects pr
WHERE pr.id = @project_id
  AND pr.deleted IS FALSE;

-- name: LockMarketplaceSettings :one
-- Ensures a project's marketplace settings row exists and locks it for the rest
-- of the transaction, returning the values currently stored. Callers snapshot
-- the state their update is about to replace; the lock is what keeps that
-- snapshot from describing a row a concurrent update already replaced. A row of
-- all-NULL columns is the same as no row: every column falls back to its
-- server-side default.
INSERT INTO project_marketplace_settings (project_id)
VALUES (@project_id)
ON CONFLICT (project_id) DO UPDATE
  SET project_id = EXCLUDED.project_id
RETURNING *;

-- name: UpsertMarketplaceSettings :one
-- Writes only the settings the caller supplied: each column is applied when its
-- set_* flag is true and otherwise keeps the stored value, so a name-only and an
-- observability-only update running concurrently can't clobber each other. A
-- NULL marketplace_name clears the override and falls back to the server-side
-- default; NULL observability_enabled inherits whether hooks were published.
INSERT INTO project_marketplace_settings (project_id, marketplace_name, observability_enabled)
VALUES (
  @project_id,
  CASE WHEN @set_marketplace_name::boolean THEN sqlc.narg('marketplace_name')::text END,
  CASE WHEN @set_observability_enabled::boolean THEN sqlc.narg('observability_enabled')::boolean END
)
ON CONFLICT (project_id) DO UPDATE
  SET marketplace_name = CASE
        WHEN @set_marketplace_name::boolean THEN EXCLUDED.marketplace_name
        ELSE project_marketplace_settings.marketplace_name
      END,
      observability_enabled = CASE
        WHEN @set_observability_enabled::boolean THEN EXCLUDED.observability_enabled
        ELSE project_marketplace_settings.observability_enabled
      END,
      updated_at = clock_timestamp()
RETURNING *;

-- name: RevokeSkillDistributionsByPlugin :many
-- The resolved version is a LEFT JOIN so a distribution with no version it
-- can serve is still returned; resolved_version_id is the nil UUID then.
-- Deleting a plugin revokes the skill distributions it carries so active
-- distributions never reference a tombstoned plugin. The self-join returns
-- the pre-revocation updated_at for audit snapshots.
UPDATE skill_distributions sd
SET revoked_at = clock_timestamp(),
    updated_at = clock_timestamp()
FROM skill_distributions prev
JOIN skills s ON s.id = prev.skill_id
LEFT JOIN LATERAL (
  SELECT sv.id
  FROM skill_versions sv
  LEFT JOIN skill_version_origins svo
    ON svo.project_id = prev.project_id
    AND svo.skill_id = sv.skill_id
    AND svo.skill_version_id = sv.id
  WHERE sv.skill_id = prev.skill_id
    AND sv.spec_valid IS TRUE
    AND (prev.pinned_version_id IS NULL OR sv.id = prev.pinned_version_id)
    AND (
      prev.pinned_version_id IS NOT NULL
      OR svo.origin IS DISTINCT FROM 'captured'
      OR NOT EXISTS (
        SELECT 1
        FROM skill_versions authored
        LEFT JOIN skill_version_origins authored_origin
          ON authored_origin.skill_version_id = authored.id
        WHERE authored.skill_id = sv.skill_id
          AND authored_origin.origin IS DISTINCT FROM 'captured'
      )
    )
  ORDER BY (svo.origin IS DISTINCT FROM 'captured') DESC, COALESCE(sv.promoted_at, sv.created_at) DESC, sv.id DESC
  LIMIT 1
) resolved ON TRUE
WHERE prev.id = sd.id
  AND sd.project_id = @project_id
  AND sd.plugin_id = @plugin_id
  AND sd.channel = 'plugin'
  AND sd.assistant_id IS NULL
  AND sd.revoked_at IS NULL
RETURNING sd.*, prev.updated_at AS previous_updated_at, COALESCE(resolved.id, '00000000-0000-0000-0000-000000000000'::uuid) AS resolved_version_id, s.name AS skill_name, s.display_name AS skill_display_name;

-- name: ListPluginSkillsForProject :many
-- Plugin-generation companion to ListPluginsWithMcpServersForProject covering
-- skill distributions: each active distribution's plugin identity, skill name,
-- and resolved manifest content (the pinned version when set, otherwise the
-- latest valid version). Distributions with no valid resolvable version are
-- dropped — packages only ever carry valid manifests. Plugin identity is
-- selected here so a skills-only plugin (no servers) still generates a package.
SELECT
  p.id AS plugin_id,
  p.name AS plugin_name,
  p.slug AS plugin_slug,
  p.description AS plugin_description,
  s.name AS skill_name,
  resolved.id AS skill_version_id,
  resolved.content AS skill_content
FROM skill_distributions sd
JOIN plugins p ON p.id = sd.plugin_id AND p.deleted IS FALSE
JOIN skills s
  ON s.project_id = sd.project_id
  AND s.id = sd.skill_id
  AND s.archived_at IS NULL
JOIN LATERAL (
  SELECT sv.id, sv.content
  FROM skill_versions sv
  LEFT JOIN skill_version_origins svo
    ON svo.project_id = sd.project_id
    AND svo.skill_id = sv.skill_id
    AND svo.skill_version_id = sv.id
  WHERE sv.skill_id = sd.skill_id
    AND sv.spec_valid IS TRUE
    AND (sd.pinned_version_id IS NULL OR sv.id = sd.pinned_version_id)
    AND (
      sd.pinned_version_id IS NOT NULL
      OR svo.origin IS DISTINCT FROM 'captured'
      OR NOT EXISTS (
        SELECT 1
        FROM skill_versions authored
        LEFT JOIN skill_version_origins authored_origin
          ON authored_origin.skill_version_id = authored.id
        WHERE authored.skill_id = sv.skill_id
          AND authored_origin.origin IS DISTINCT FROM 'captured'
      )
    )
  ORDER BY (svo.origin IS DISTINCT FROM 'captured') DESC, COALESCE(sv.promoted_at, sv.created_at) DESC, sv.id DESC
  LIMIT 1
) resolved ON TRUE
WHERE sd.project_id = @project_id
	AND (COALESCE(cardinality(@plugin_ids::uuid[]), 0) = 0 OR p.id = ANY(@plugin_ids::uuid[]))
  AND sd.channel = 'plugin'
  AND sd.plugin_id IS NOT NULL
  AND sd.assistant_id IS NULL
  AND sd.revoked_at IS NULL
ORDER BY p.slug ASC, s.name ASC;

-- name: ListPluginSkillFilesForProject :many
-- The supporting files of the skill versions ListPluginSkillsForProject
-- resolved, so a plugin package carries each skill's whole directory next to
-- its SKILL.md.
SELECT skill_version_id, path, content
FROM skill_version_files
WHERE project_id = @project_id
  AND skill_version_id = ANY(@skill_version_ids::uuid[])
ORDER BY skill_version_id, path;

-- name: SetPluginAutoCreatedFixture :exec
-- Fixture for verifying read-only plugin origin metadata in inventory responses.
UPDATE plugins SET auto_created = @auto_created WHERE id = @id AND project_id = @project_id;

-- Test fixtures for role setup lifecycle and transactional fault injection.

-- name: DisableRoleSetupOrganizationFixture :exec
UPDATE organization_metadata SET disabled_at = clock_timestamp() WHERE id = $1;

-- name: DeleteRoleSetupRoleFixture :exec
UPDATE organization_roles SET deleted_at = clock_timestamp() WHERE 'role:organization:' || id::text = @role_urn::text AND organization_id = @organization_id;

-- name: DeleteRoleSetupWorkOSRoleFixture :exec
UPDATE organization_roles SET workos_deleted_at = clock_timestamp() WHERE 'role:organization:' || id::text = @role_urn::text AND organization_id = @organization_id;

-- name: DeleteRoleSetupProjectFixture :exec
UPDATE projects SET deleted_at = clock_timestamp() WHERE id = $1;

-- name: RestoreRoleSetupProjectFixture :exec
UPDATE projects SET deleted_at = NULL WHERE id = $1;

-- name: AgeDeletedRoleSetupProjectFixture :exec
UPDATE projects SET created_at = '1990-01-01', deleted_at = clock_timestamp() WHERE id = $1;

-- name: AgeRoleSetupProjectFixture :exec
UPDATE projects SET created_at = '2000-01-01' WHERE id = $1;

-- name: CountLivePluginServersByMCPServerIDFixture :one
SELECT count(*) FROM plugin_servers ps JOIN plugins p ON p.id = ps.plugin_id
WHERE p.project_id = @project_id AND ps.mcp_server_id = @mcp_server_id AND ps.deleted IS FALSE;

-- name: CreateRoleSetupGlobalRoleFixture :exec
INSERT INTO global_roles (id, workos_slug, workos_name, workos_created_at, workos_updated_at) VALUES ($1,'setup-global','Global Engineering',clock_timestamp(),clock_timestamp());

-- name: CreateRoleSetupCatalogRegistrationFixture :exec
INSERT INTO platform_mcp_catalog_registrations (organization_id,project_id,source_kind,catalog_provider,catalog_reference,status,mcp_server_id) VALUES ($1,$2,'remote','direct-remote-url-v1','https://example.com/mcp','active',$3);

-- name: DeleteRoleSetupCatalogRegistrationFixture :exec
DELETE FROM platform_mcp_catalog_registrations WHERE mcp_server_id = $1 AND project_id = $2;

-- name: CreateRoleSetupPublicationFailureFunctionFixture :exec
CREATE FUNCTION reject_setup_publication() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.topic = 'gram.plugins.v1.PublicationRequested' THEN RAISE EXCEPTION 'injected publication failure'; END IF; RETURN NEW; END $$;

-- name: CreateRoleSetupPublicationFailureTriggerFixture :exec
CREATE TRIGGER reject_setup_publication BEFORE INSERT ON publish_outbox FOR EACH ROW EXECUTE FUNCTION reject_setup_publication();

-- name: DropRoleSetupPublicationFailureTriggerFixture :exec
DO $$ BEGIN
  DROP TRIGGER reject_setup_publication ON publish_outbox;
END $$;

-- name: CreateRoleSetupPauseFunctionFixture :exec
CREATE FUNCTION test_pause_plugin_write() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   IF TG_ARGV[0] = '' OR NEW.slug = TG_ARGV[0] THEN
     PERFORM pg_advisory_xact_lock(8241243);
   END IF;
   RETURN NEW;
 END $$;

-- name: CreateRoleSetupPauseAllTriggerFixture :exec
CREATE TRIGGER test_pause_plugin_write BEFORE INSERT OR UPDATE ON plugins FOR EACH ROW EXECUTE FUNCTION test_pause_plugin_write('');

-- name: CreateRoleSetupPauseSalesTriggerFixture :exec
CREATE TRIGGER test_pause_plugin_write BEFORE INSERT OR UPDATE ON plugins FOR EACH ROW EXECUTE FUNCTION test_pause_plugin_write('sales-team');

-- name: LockRoleSetupPauseFixture :exec
SELECT pg_advisory_xact_lock(8241243);

-- name: GetRoleSetupBlockedPIDFixture :one
SELECT COALESCE((SELECT pid FROM pg_catalog.pg_stat_activity WHERE datname = current_database() AND @blocker::int = ANY(pg_blocking_pids(pid)) ORDER BY pid LIMIT 1), 0)::integer AS pid;

-- name: ListRoleDeliveryServers :many
-- Keep ineligible live backends as removal candidates. Only additions require eligibility.
-- Load latest live contents with the inventory for typed platform classification.
-- Prefer the canonical wrapper, but allow fallback when it is enabled and endpointless.
-- A disabled canonical wrapper still blocks automatic delivery through alternatives.
-- A wrapper whose backing toolset is deleted is never delivered.
SELECT m.id, m.project_id, COALESCE(NULLIF(m.name, ''), NULLIF(m.slug, ''), m.id::text)::text AS name,
  COALESCE(m.toolset_id, m.id)::uuid AS resource_id, m.toolset_id AS legacy_toolset_id,
  (m.visibility <> 'disabled' AND (m.toolset_id IS NULL OR backing.id IS NOT NULL) AND (m.unproxied_mcp_server_id IS NOT NULL OR EXISTS (
    SELECT 1 FROM mcp_endpoints e WHERE e.mcp_server_id = m.id AND e.project_id = p.id AND e.deleted IS FALSE
  )) AND NOT (m.toolset_id IS NOT NULL AND m.id <> m.toolset_id AND EXISTS (
    SELECT 1 FROM mcp_servers canonical WHERE canonical.id = m.toolset_id AND canonical.project_id = p.id AND canonical.deleted IS FALSE
      AND (canonical.visibility = 'disabled' OR canonical.unproxied_mcp_server_id IS NOT NULL OR EXISTS (
        SELECT 1 FROM mcp_endpoints e WHERE e.mcp_server_id = canonical.id AND e.project_id = p.id AND e.deleted IS FALSE
      ))
  )))::boolean AS eligible, latest.tool_urns
FROM mcp_servers m JOIN projects p ON p.id = m.project_id
LEFT JOIN toolsets backing ON backing.id = m.toolset_id AND backing.project_id = p.id AND backing.deleted IS FALSE
LEFT JOIN LATERAL (
  SELECT v.tool_urns FROM toolset_versions v
  WHERE v.toolset_id = backing.id AND v.deleted IS FALSE
  ORDER BY v.version DESC LIMIT 1
) latest ON true
WHERE p.organization_id = @organization_id AND p.id = @project_id
  AND p.deleted IS FALSE AND m.deleted IS FALSE
ORDER BY m.id;

-- name: HasRoleDeliveryMembership :one
-- Automatic delivery treats all wrappers on the same toolset as one delivery.
-- Setup/eligibility preserve deleted history; explicit new grants/audiences do not.
SELECT EXISTS (
  SELECT 1 FROM plugin_servers ps JOIN plugins p ON p.id = ps.plugin_id
  WHERE p.id = @plugin_id AND p.organization_id = @organization_id AND p.project_id = @project_id
    AND ((ps.mcp_server_id = sqlc.narg('mcp_server_id')::uuid)
      OR (ps.mcp_server_id IN (
        SELECT m.id FROM mcp_servers m
        WHERE m.toolset_id = sqlc.narg('legacy_toolset_id')::uuid
          AND m.project_id = @project_id AND m.deleted IS FALSE
      )))
    AND (ps.deleted IS FALSE OR @preserve_removal::boolean)
);

-- name: ListRoleDeliveryProjects :many
-- Organization-scoped discovery; every subsequent content write uses the discovered project.
SELECT p.id, p.slug, o.slug AS organization_slug
FROM projects p JOIN organization_metadata o ON o.id = p.organization_id
WHERE p.organization_id = @organization_id AND p.deleted IS FALSE AND o.disabled_at IS NULL
ORDER BY p.id;

-- name: ListRoleDeliveryPlugins :many
-- Organization-scoped role event discovery; locks and writes retain exact project scope.
-- Only plugins that opted in to automatic server adding take part.
SELECT p.id, p.project_id
FROM plugins p JOIN projects project ON project.id = p.project_id
WHERE p.organization_id = @organization_id AND project.organization_id = @organization_id
  AND p.deleted IS FALSE AND project.deleted IS FALSE
  AND p.auto_add_servers_enabled IS TRUE
  AND EXISTS (SELECT 1 FROM plugin_assignments a WHERE a.plugin_id = p.id
    AND a.organization_id = @organization_id AND a.principal_urn = @principal_urn)
ORDER BY p.project_id, p.id;

-- name: ListProjectRoleDeliveryPluginsForUpdate :many
-- Only plugins that opted in to automatic server adding take part.
SELECT p.id FROM plugins p
WHERE p.organization_id = @organization_id AND p.project_id = @project_id AND p.deleted IS FALSE
  AND p.auto_add_servers_enabled IS TRUE
  AND EXISTS (SELECT 1 FROM plugin_assignments a WHERE a.plugin_id = p.id AND a.organization_id = @organization_id
    AND (a.principal_urn LIKE 'role:organization:%' OR a.principal_urn LIKE 'role:global:%'))
ORDER BY p.id FOR UPDATE OF p;

-- name: LockRoleDeliveryPlugin :one
SELECT id FROM plugins
WHERE id = @plugin_id AND organization_id = @organization_id AND project_id = @project_id AND deleted IS FALSE
FOR UPDATE;

-- name: LockRoleDeliveryProject :one
SELECT id FROM projects
WHERE id = @project_id AND organization_id = @organization_id AND deleted IS FALSE
FOR SHARE;

-- name: ListRolePluginsForResource :many
-- Live contents only.
SELECT DISTINCT a.principal_urn, p.id AS plugin_id, p.name, p.slug
FROM plugins p
JOIN plugin_assignments a ON a.plugin_id = p.id AND a.organization_id = p.organization_id
JOIN plugin_servers ps ON ps.plugin_id = p.id AND (ps.project_id IS NULL OR ps.project_id = p.project_id)
WHERE p.organization_id = @organization_id AND p.project_id = @project_id
  AND p.deleted_at IS NULL AND ps.deleted_at IS NULL
  AND a.principal_urn = ANY(@principal_urns::text[])
  AND (
    EXISTS (SELECT 1 FROM mcp_servers m WHERE m.id = @resource_id AND m.project_id = p.project_id AND m.deleted IS FALSE
      AND ps.mcp_server_id = m.id)
    OR EXISTS (SELECT 1 FROM toolsets t WHERE t.id = @resource_id AND t.project_id = p.project_id AND t.organization_id = p.organization_id AND t.deleted_at IS NULL
      AND EXISTS (SELECT 1 FROM mcp_servers m WHERE m.id = ps.mcp_server_id AND m.toolset_id = t.id AND m.project_id = p.project_id AND m.deleted IS FALSE AND m.visibility <> 'disabled'))
    OR EXISTS (SELECT 1 FROM meta_mcp_servers m WHERE m.id = @resource_id AND m.id = ps.meta_mcp_server_id AND m.project_id = p.project_id AND m.deleted IS FALSE)
  )
ORDER BY a.principal_urn, p.name, p.id;
-- name: ListDeliveryToolsetToolURNs :many
-- Resolve direct and wrapped toolsets without changing removal eligibility.
SELECT latest.tool_urns
FROM toolsets t
JOIN projects p ON p.id = t.project_id
CROSS JOIN LATERAL (
  SELECT v.tool_urns FROM toolset_versions v
  WHERE v.toolset_id = t.id AND v.deleted IS FALSE
  ORDER BY v.version DESC LIMIT 1
) latest
WHERE p.organization_id = @organization_id AND p.id = @project_id
  AND p.deleted IS FALSE AND t.deleted IS FALSE
  AND (t.id = sqlc.narg('toolset_id')::uuid OR EXISTS (
    SELECT 1 FROM mcp_servers m
    WHERE m.id = sqlc.narg('mcp_server_id')::uuid
      AND m.project_id = p.id AND m.toolset_id = t.id AND m.deleted IS FALSE
  ));

-- name: ListPlatformCleanupMemberships :many
-- Exact membership audit provenance only. Initiating-user Default attachments
-- and manually updated entries remain ambiguous and must never be auto-cleaned.
SELECT ps.id, ps.plugin_id, ps.project_id, ps.mcp_server_id, ps.meta_mcp_server_id, ps.display_name, ps.policy, ps.sort_order, ps.created_at, ps.updated_at, ps.deleted_at, ps.deleted,
  (EXISTS (
    SELECT 1 FROM audit_logs a
    WHERE a.organization_id = @organization_id AND a.project_id = @project_id
      AND a.subject_type = 'plugin' AND a.subject_id = ps.plugin_id::text
      AND a.action = 'plugin:server_add' AND a.metadata->>'server_id' = ps.id::text
    GROUP BY a.subject_id
    HAVING count(*) = 1 AND bool_and(a.actor_type = 'system' AND a.actor_id = 'automatic-role-distribution')
  ) AND NOT EXISTS (
    SELECT 1 FROM audit_logs a
    WHERE a.organization_id = @organization_id AND a.project_id = @project_id
      AND a.subject_type = 'plugin' AND a.subject_id = ps.plugin_id::text
      AND a.metadata->>'server_id' = ps.id::text
      AND a.action IN ('plugin:server_update', 'plugin:server_remove')
  ))::boolean AS automatic_provenance
FROM plugin_servers ps
JOIN plugins p ON p.id = ps.plugin_id
JOIN projects project ON project.id = p.project_id
LEFT JOIN mcp_servers m ON m.id = ps.mcp_server_id AND m.project_id = @project_id AND m.deleted IS FALSE
WHERE p.organization_id = @organization_id AND p.project_id = @project_id
  AND project.organization_id = @organization_id AND project.deleted IS FALSE
  AND p.deleted IS FALSE AND ps.deleted IS FALSE
  AND m.toolset_id IS NOT NULL
  AND (sqlc.narg('toolset_id')::uuid IS NULL OR m.toolset_id = sqlc.narg('toolset_id')::uuid)
  AND (cardinality(@membership_ids::uuid[]) = 0 OR ps.id = ANY(@membership_ids::uuid[]))
  AND ps.id > @after_id::uuid
ORDER BY ps.id
LIMIT @page_size::integer;

-- name: LockPlatformCleanupMemberships :many
-- Lock exact live rows before the final audit-provenance read. Manual updates
-- lock these rows even when they do not acquire project admission/plugin locks.
SELECT ps.id
FROM plugin_servers ps
JOIN plugins p ON p.id = ps.plugin_id
JOIN projects project ON project.id = p.project_id
WHERE p.organization_id = @organization_id AND p.project_id = @project_id
  AND project.organization_id = @organization_id AND project.deleted IS FALSE
  AND p.deleted IS FALSE AND ps.deleted IS FALSE
  AND ps.id = ANY(@membership_ids::uuid[])
ORDER BY ps.id
FOR UPDATE OF ps;

-- name: RemovePlatformCleanupMembership :one
-- Reassert tenant scope on the write after cleanup's scoped reads and row locks.
UPDATE plugin_servers ps
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
FROM plugins p, projects project
WHERE ps.id = @id AND ps.plugin_id = @plugin_id AND ps.deleted IS FALSE
  AND p.id = ps.plugin_id AND p.deleted IS FALSE
  AND p.organization_id = @organization_id AND p.project_id = @project_id
  AND project.id = p.project_id AND project.organization_id = @organization_id
  AND project.deleted IS FALSE
RETURNING ps.id, ps.plugin_id, ps.project_id, ps.mcp_server_id, ps.meta_mcp_server_id, ps.display_name, ps.policy, ps.sort_order, ps.created_at, ps.updated_at, ps.deleted_at, ps.deleted;

-- name: CountLiveMCPEndpointsForMetaMCPServerFixture :one
SELECT count(*) FROM mcp_endpoints WHERE meta_mcp_server_id = @meta_mcp_server_id::uuid AND deleted IS FALSE;

-- name: ActivateCustomDomainWithNameFixture :execrows
-- Test fixture: makes a domain addressable without exercising domain provisioning.
UPDATE custom_domains SET domain = @domain, verified = TRUE, activated = TRUE WHERE id = @id;

-- name: ActivateCustomDomainFixture :exec
-- Test fixture: makes a domain addressable without exercising domain provisioning.
UPDATE custom_domains SET verified = TRUE, activated = TRUE WHERE id = @id;

-- name: SetMCPEndpointDomainRootFixture :execrows
-- Test fixture: gateway root endpoints are not supported by the public root setter yet.
UPDATE mcp_endpoints SET is_domain_root = TRUE WHERE id = @id;

-- name: DeletePluginAssignmentFixture :exec
DELETE FROM plugin_assignments WHERE plugin_id = @plugin_id AND principal_urn = @principal_urn;

-- name: SetMetaMCPServerUserSessionIssuerFixture :execrows
-- Test fixture: a NULL issuer models a gateway whose required issuer disappeared after attachment.
UPDATE meta_mcp_servers SET user_session_issuer_id = sqlc.narg(user_session_issuer_id) WHERE id = @id;

-- name: ClearPublishedMCPFingerprintsFixture :exec
-- Test fixture: models a pre-fingerprint publication without changing the last-published timestamp.
UPDATE plugin_github_connections SET published_mcp_fingerprints = NULL WHERE project_id = @project_id;

-- name: SoftDeleteToolsetVersionFixture :exec
-- Test fixture: no production API soft-deletes an individual historical version.
UPDATE toolset_versions SET deleted_at = clock_timestamp() WHERE toolset_id = @toolset_id AND version = @version;

-- name: LockPluginForAssignments :one
-- Locks one exact live plugin. Dashboard and Platform MCP assignment writes
-- share this lock so concurrent replacements are serialized.
SELECT id, organization_id, project_id, name, slug, description, is_default, auto_created, auto_add_servers_enabled, created_at, updated_at, deleted_at, deleted
FROM plugins
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE
FOR UPDATE;

-- name: ListOrganizationMarketplaceProjectsPage :many
SELECT c.project_id
FROM plugin_github_connections c
JOIN projects p ON p.id = c.project_id
WHERE p.organization_id = @organization_id
  AND p.deleted IS FALSE
  AND c.project_id > @cursor
ORDER BY c.project_id ASC
LIMIT @page_limit;

-- name: ProjectHasMarketplaceConnection :one
SELECT EXISTS (
  SELECT 1
  FROM plugin_github_connections c
  JOIN projects p ON p.id = c.project_id
  WHERE c.project_id = @project_id
    AND p.organization_id = @organization_id
    AND p.deleted IS FALSE
);

-- name: GatewayDistributedToPrincipal :one
-- Whether a live plugin in the project attaches the gateway and is assigned
-- to the principal.
SELECT EXISTS (
  SELECT 1 FROM plugin_servers ps
  JOIN plugins p ON p.id = ps.plugin_id AND p.organization_id = @organization_id AND p.project_id = @project_id AND p.deleted IS FALSE
  JOIN plugin_assignments pa ON pa.plugin_id = p.id AND pa.organization_id = p.organization_id AND pa.principal_urn = @principal_urn
  WHERE ps.meta_mcp_server_id = @gateway_id AND ps.deleted IS FALSE
);

-- name: GetPluginGatewayNetworkAccessMode :one
SELECT g.network_access_mode
FROM meta_mcp_servers g
JOIN plugins p ON p.organization_id = g.organization_id AND p.project_id = g.project_id AND p.deleted IS FALSE
WHERE p.id = @plugin_id
  AND g.id = @gateway_id
  AND g.organization_id = @organization_id
  AND g.project_id = @project_id
  AND g.deleted IS FALSE;

-- name: ListPluginGatewayNetworkAccessModes :many
SELECT g.network_access_mode
FROM plugin_servers ps
JOIN plugins p ON p.id = ps.plugin_id AND p.organization_id = @organization_id AND p.project_id = @project_id AND p.deleted IS FALSE
JOIN meta_mcp_servers g ON g.id = ps.meta_mcp_server_id AND g.organization_id = p.organization_id AND g.project_id = p.project_id AND g.deleted IS FALSE
WHERE ps.plugin_id = @plugin_id
  AND ps.deleted IS FALSE
  AND g.visibility <> 'disabled';

-- name: ListCompletePluginAudience :many
SELECT assignment.principal_urn
FROM plugin_assignments AS assignment
JOIN plugins AS plugin
  ON plugin.id = assignment.plugin_id
 AND plugin.organization_id = assignment.organization_id
 AND plugin.deleted IS FALSE
WHERE assignment.plugin_id = @plugin_id
  AND assignment.organization_id = @organization_id
  AND plugin.project_id = @project_id
ORDER BY assignment.principal_urn;

-- name: SetPublicationMetadataFixture :exec
-- Test fixture: models historical and modern publication metadata shapes.
UPDATE plugin_github_connections
SET published_fingerprint = sqlc.narg(fingerprint),
    published_mcp_fingerprints = sqlc.narg(mcp_fingerprints),
    published_hooks_version = sqlc.narg(hooks_version),
    published_hooks_config = sqlc.narg(hooks_config)
WHERE project_id = @project_id;

-- name: RecordVerifiedLegacyHooks :one
-- Record authoritative repository evidence without changing last-published time.
-- Compare the snapshot after GitHub I/O, including the explicit project choice,
-- so concurrent publication/settings updates cannot be overwritten.
UPDATE plugin_github_connections c
SET published_hooks_version = CASE WHEN @has_hooks::boolean AND @expected_hooks_version::text = '' THEN 'legacy' ELSE published_hooks_version END,
    published_hooks_config = @verified_hooks_config::jsonb
WHERE c.id = @connection_id
  AND c.project_id = @project_id
  AND c.updated_at = @expected_updated_at
  AND (c.published_hooks_config IS DISTINCT FROM @verified_hooks_config::jsonb
       OR (@has_hooks::boolean AND @expected_hooks_version::text = ''))
  AND c.published_hooks_config IS NOT DISTINCT FROM @expected_hooks_config::jsonb
  AND c.published_mcp_fingerprints IS NOT DISTINCT FROM @expected_mcp_fingerprints::jsonb
  AND COALESCE(c.published_hooks_version, '') = @expected_hooks_version::text
  AND (SELECT s.observability_enabled FROM project_marketplace_settings s WHERE s.project_id = c.project_id)
      IS NOT DISTINCT FROM sqlc.narg(expected_observability_enabled)::boolean
  AND sqlc.narg(expected_observability_enabled)::boolean IS DISTINCT FROM FALSE
  AND EXISTS (SELECT 1 FROM plugin_repository_bindings b
    WHERE b.project_id = c.project_id AND b.id = sqlc.arg(expected_binding_id)::uuid AND b.repository_id = sqlc.arg(expected_repository_id)::bigint
      AND b.installation_id=c.installation_id AND lower(b.repo_owner)=lower(c.repo_owner) AND lower(b.repo_name)=lower(c.repo_name))
RETURNING c.*;
