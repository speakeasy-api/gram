-- name: ListLiveProjects :many
-- The live projects among the ids in the enabled organizations, with their slugs, their organization's account tier and when its logs were last turned on, null while they are off.
SELECT
    p.id,
    p.organization_id,
    p.slug AS project_slug,
    om.slug AS organization_slug,
    om.gram_account_type,
    logs.created_at AS logs_on_since
FROM projects AS p
JOIN organization_metadata AS om
    ON om.id = p.organization_id
    AND om.disabled_at IS NULL
LEFT JOIN organization_features AS logs
    ON logs.organization_id = p.organization_id
    AND logs.feature_name = @logs_feature::text
    AND logs.deleted IS FALSE
WHERE p.id = ANY(@project_ids::uuid[])
    AND p.organization_id = ANY(@organization_ids::text[])
    AND p.deleted IS FALSE;

-- name: ListServerSignInProviders :many
-- The sign-in provider column of the live MCP servers among the ids, in the project, with the
-- distinct live providers their live client associations name.
SELECT
    m.id AS server_id,
    m.remote_session_issuer_id,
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
          AND a.project_id = m.project_id
          AND a.deleted IS FALSE
    )::uuid[] AS association_provider_ids
FROM mcp_servers AS m
WHERE m.id = ANY(@server_ids::uuid[])
    AND m.project_id = @project_id
    AND m.deleted IS FALSE;

-- name: ListGlobalSignInProviders :many
-- The live global sign-in providers among the ids. A project's or organization's own is not listed.
SELECT id, slug
FROM remote_session_issuers
WHERE id = ANY(@ids::uuid[])
    AND project_id IS NULL
    AND organization_id IS NULL
    AND deleted IS FALSE;
