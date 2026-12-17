-- name: GetProviderIssuer :one
-- A project's issuer, or an organization issuer of the project's organization.
SELECT issuer.id, issuer.session_duration
FROM user_session_issuers AS issuer
WHERE issuer.id = @issuer_id
  AND issuer.deleted IS FALSE
  AND (
    issuer.project_id = @project_id
    OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text)
  );

-- name: ListIssuerServerIDs :many
-- Servers and gateways in the project attached to the issuer, deleted ones
-- included so their earlier attempts stay attributed.
SELECT server.id
FROM mcp_servers AS server
WHERE server.project_id = @project_id
  AND server.user_session_issuer_id = @issuer_id
UNION ALL
SELECT gateway.id
FROM meta_mcp_servers AS gateway
WHERE gateway.project_id = @project_id
  AND gateway.organization_id = @organization_id::text
  AND gateway.user_session_issuer_id = @issuer_id;

-- name: ListServerNames :many
SELECT server.id, COALESCE(server.name, server.slug, '')::text AS name, 'mcp'::text AS kind, COALESCE(server.slug, '')::text AS slug
FROM mcp_servers AS server
WHERE server.project_id = @project_id
  AND server.deleted IS FALSE
  AND server.id = ANY(@ids::uuid[])
UNION ALL
SELECT gateway.id, gateway.name, 'gateway'::text AS kind, ''::text AS slug
FROM meta_mcp_servers AS gateway
WHERE gateway.project_id = @project_id
  AND gateway.organization_id = @organization_id::text
  AND gateway.deleted IS FALSE
  AND gateway.id = ANY(@ids::uuid[])
UNION ALL
SELECT toolset.id, toolset.name, 'toolset'::text AS kind, toolset.slug::text AS slug
FROM toolsets AS toolset
WHERE toolset.project_id = @project_id
  AND toolset.organization_id = @organization_id::text
  AND toolset.deleted IS FALSE
  AND toolset.id = ANY(@ids::uuid[])
UNION ALL
SELECT issuer.id, issuer.slug, 'authorization_server'::text AS kind, issuer.slug::text AS slug
FROM user_session_issuers AS issuer
WHERE (issuer.project_id = @project_id OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text))
  AND issuer.deleted IS FALSE
  AND issuer.id = ANY(@ids::uuid[]);

-- name: ListSignInProviderNames :many
-- The live sign-in providers among the ids the project can use: its own, its organization's and the platform's.
SELECT provider.id, provider.name, provider.issuer
FROM remote_session_issuers AS provider
WHERE (provider.project_id = @project_id
    OR (provider.project_id IS NULL AND (provider.organization_id = @organization_id::text OR provider.organization_id IS NULL)))
  AND provider.deleted IS FALSE
  AND provider.id = ANY(@ids::uuid[]);

-- name: ListServerSignIns :many
-- The live MCP sign-in of each server and gateway in the project, deleted servers
-- included as Connection Logs attributes their attempts, and each live MCP sign-in
-- among the ids. Only an MCP server's slug, Sessions tab and grant id are read: it has the
-- tab unless it is unproxied, and its permissions name its toolset when it has one.
SELECT server.id, 'mcp'::text AS kind, issuer.id AS issuer_id, server.slug, server.deleted,
       (server.unproxied_mcp_server_id IS NULL)::boolean AS sessions_tab,
       COALESCE(server.toolset_id, server.id) AS grant_id
FROM mcp_servers AS server
JOIN user_session_issuers AS issuer
  ON issuer.id = server.user_session_issuer_id
  AND issuer.deleted IS FALSE
  AND (issuer.project_id = @project_id OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text))
WHERE server.project_id = @project_id
  AND server.id = ANY(@ids::uuid[])
UNION ALL
SELECT gateway.id, 'gateway'::text AS kind, issuer.id, NULL::text, gateway.deleted, FALSE, gateway.id
FROM meta_mcp_servers AS gateway
JOIN user_session_issuers AS issuer
  ON issuer.id = gateway.user_session_issuer_id
  AND issuer.deleted IS FALSE
  AND (issuer.project_id = @project_id OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text))
WHERE gateway.project_id = @project_id
  AND gateway.organization_id = @organization_id::text
  AND gateway.id = ANY(@ids::uuid[])
UNION ALL
SELECT issuer.id, 'authorization_server'::text AS kind, issuer.id, NULL::text, FALSE, FALSE, issuer.id
FROM user_session_issuers AS issuer
WHERE (issuer.project_id = @project_id OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text))
  AND issuer.deleted IS FALSE
  AND issuer.id = ANY(@ids::uuid[]);

-- name: ListMemberNames :many
-- Members of the organization by user id. Users who left keep no name.
SELECT member.id, member.display_name, member.email
FROM users AS member
JOIN organization_user_relationships AS relationship
  ON relationship.user_id = member.id
WHERE relationship.organization_id = @organization_id::text
  AND relationship.deleted IS FALSE
  AND member.id = ANY(@ids::text[]);

-- name: GetSessionActivity :many
-- A credential keeps its id across refresh rotation, so it is one session. A
-- row lives from creation until deleted or its deadline; a dashboard mint has
-- no refresh, so its access token's. An organization session counts unless its
-- resource or client ties it to another project only. Credentials with a row
-- ending after live_since are read, all of their rows included.
WITH endpoints AS (
  SELECT endpoint.project_id, endpoint.slug, domain.domain AS host, COALESCE(endpoint.is_domain_root, FALSE) AS is_root,
         endpoint.created_at AS live_from,
         LEAST(COALESCE(endpoint.deleted_at, 'infinity'::timestamptz), COALESCE(domain.deleted_at, 'infinity'::timestamptz)) AS gone_at
  FROM mcp_endpoints AS endpoint
  JOIN projects AS project ON project.id = endpoint.project_id
  LEFT JOIN custom_domains AS domain ON domain.id = endpoint.custom_domain_id AND domain.organization_id = @organization_id::text
  WHERE project.organization_id = @organization_id::text
),
candidates AS (
  SELECT session.credential_id, session.id, session.project_id, session.created_at, session.deleted_at, session.deleted,
         session.refresh_token_hash, session.expires_at, session.refresh_expires_at, session.user_session_client_id, address.resource,
         substring(address.resource from '^https?://([^/?#]+)') AS resource_host,
         regexp_replace(regexp_replace(address.resource, '^https?://[^/?#]+', ''), '[?#].*$', '') AS resource_path,
         MIN(session.created_at) OVER (PARTITION BY COALESCE(session.credential_id, session.id)) AS signed_in_at
  FROM user_sessions AS session
  -- Sessions that name their project already have their scope.
  CROSS JOIN LATERAL (SELECT CASE WHEN session.project_id IS NULL THEN session.resource END AS resource) AS address
  WHERE session.user_session_issuer_id = @issuer_id
    AND (session.project_id = @project_id OR (session.project_id IS NULL AND session.organization_id = @organization_id::text))
    AND COALESCE(session.credential_id, session.id) IN (
      SELECT COALESCE(recent.credential_id, recent.id)
      FROM user_sessions AS recent
      WHERE recent.user_session_issuer_id = @issuer_id
        AND LEAST(COALESCE(recent.deleted_at, 'infinity'::timestamptz), CASE WHEN recent.refresh_token_hash LIKE @dashboard_mint_pattern::text THEN recent.expires_at ELSE recent.refresh_expires_at END) >= @live_since::timestamptz
    )
),
-- Materialize parsed addresses so endpoint matching can reuse them.
addressed AS MATERIALIZED (
  SELECT session.credential_id, session.id, session.project_id, session.created_at, session.deleted_at, session.deleted,
         session.refresh_token_hash, session.expires_at, session.refresh_expires_at, session.user_session_client_id,
         session.resource_host, session.resource_path, session.signed_in_at,
         EXISTS (SELECT 1 FROM custom_domains AS domain WHERE domain.organization_id = @organization_id::text AND domain.domain = session.resource_host) AS on_custom_domain,
         substring(session.resource_path from '/mcp/([^/]+)/?$') AS endpoint_slug,
         substring(session.resource_path from '/mcp/gateway/[^/]+/projects/([^/]+)/?$') AS gateway_project_slug,
         substring(session.resource from ':([0-9a-f-]{36})$') AS resource_project_id
  FROM candidates AS session
),
scoped AS (
  SELECT COALESCE(session.credential_id, session.id) AS credential,
         session.created_at AS started_at,
         LEAST(COALESCE(session.deleted_at, 'infinity'::timestamptz), CASE WHEN session.refresh_token_hash LIKE @dashboard_mint_pattern::text THEN session.expires_at ELSE session.refresh_expires_at END) AS ended_at,
         session.deleted
  FROM addressed AS session
  WHERE session.project_id = @project_id
     OR NOT COALESCE(
          EXISTS (SELECT 1 FROM projects AS project WHERE project.organization_id = @organization_id::text
                    AND project.id::text = session.resource_project_id AND project.id <> @project_id)
          OR EXISTS (SELECT 1 FROM user_session_clients AS client
                     WHERE client.id = session.user_session_client_id AND client.organization_id = @organization_id::text
                       AND client.project_id <> @project_id)
          OR session.gateway_project_slug <> (SELECT project.slug FROM projects AS project WHERE project.id = @project_id AND project.organization_id = @organization_id::text)
          OR (SELECT bool_and(endpoint.project_id <> @project_id) FROM endpoints AS endpoint
              WHERE endpoint.live_from <= session.signed_in_at AND endpoint.gone_at > session.signed_in_at
                AND (endpoint.host = session.resource_host OR (endpoint.host IS NULL AND NOT session.on_custom_domain))
                AND ((endpoint.is_root AND session.resource_path IN ('', '/')) OR endpoint.slug = session.endpoint_slug)),
          FALSE)
),
lives AS (
  SELECT scoped.credential, MIN(scoped.started_at) AS started_at, MAX(scoped.ended_at) AS ended_at
  FROM scoped
  GROUP BY scoped.credential
),
days AS (
  SELECT day_start::timestamptz AS day_start
  FROM generate_series(@from_day::timestamptz, @last_day::timestamptz, '24 hours'::interval) AS day_start
)
SELECT days.day_start,
       COUNT(DISTINCT scoped.credential)::bigint AS active_sessions,
       (SELECT COUNT(DISTINCT live.credential) FROM scoped AS live
        WHERE live.deleted IS FALSE AND live.ended_at > statement_timestamp())::bigint AS active_now,
       (SELECT COALESCE(AVG(EXTRACT(EPOCH FROM ended.ended_at - ended.started_at)), -1) FROM lives AS ended
        WHERE ended.ended_at >= @average_from::timestamptz
          AND ended.ended_at < @average_to::timestamptz
          AND ended.ended_at <= statement_timestamp())::float8 AS average_seconds
FROM days
LEFT JOIN scoped
  ON scoped.started_at < days.day_start + '24 hours'::interval
  AND scoped.ended_at > days.day_start
GROUP BY days.day_start
ORDER BY days.day_start;

-- name: SetGatewayIssuerFixture :execrows
-- Test fixture: moves a gateway in a project to another MCP authentication provider.
UPDATE meta_mcp_servers
SET user_session_issuer_id = @issuer_id
WHERE id = @id
  AND project_id = @project_id;

-- name: TurnLogsOnFixture :exec
-- Test fixture: turns an organization's logs on at a given time.
INSERT INTO organization_features (organization_id, feature_name, created_at)
VALUES (@organization_id, 'logs', @created_at);

-- name: GetLogsOnSince :one
-- When the organization's logs were last turned on: the active row's creation, none while off.
SELECT created_at
FROM organization_features
WHERE organization_id = @organization_id
  AND feature_name = @feature_name
  AND deleted IS FALSE;

-- name: GetLiveServerPage :one
-- A live MCP server in the project: its slug, and the id its permissions name (its toolset when it has one).
SELECT server.id, server.slug, COALESCE(server.name, server.slug, '')::text AS name, COALESCE(server.toolset_id, server.id) AS grant_id
FROM mcp_servers AS server
WHERE server.project_id = @project_id
  AND server.id = @id
  AND server.deleted IS FALSE;

-- name: GetServerGrantID :one
-- The id permissions name for a live MCP server (its toolset when it has one),
-- gateway or toolset of the project.
SELECT grant_id::uuid AS grant_id
FROM (
  SELECT COALESCE(server.toolset_id, server.id) AS grant_id
  FROM mcp_servers AS server
  WHERE server.project_id = @project_id
    AND server.id = @id
    AND server.deleted IS FALSE
  UNION ALL
  SELECT gateway.id AS grant_id
  FROM meta_mcp_servers AS gateway
  WHERE gateway.project_id = @project_id
    AND gateway.organization_id = @organization_id::text
    AND gateway.id = @id
    AND gateway.deleted IS FALSE
  UNION ALL
  SELECT toolset.id AS grant_id
  FROM toolsets AS toolset
  WHERE toolset.project_id = @project_id
    AND toolset.organization_id = @organization_id::text
    AND toolset.id = @id
    AND toolset.deleted IS FALSE
) AS candidates
LIMIT 1;

-- name: ListRemovedGatewaysInProject :many
-- Every removed gateway in the project, read through the project_id index.
SELECT gateway.id
FROM meta_mcp_servers AS gateway
WHERE gateway.project_id = @project_id
  AND gateway.organization_id = @organization_id::text
  AND gateway.deleted IS TRUE;

-- name: ListPersonSignIns :many
-- One person's sign-ins to Speakeasy under one MCP sign-in, for one server's
-- resource or with none recorded, soonest deadline first. A project's MCP
-- sign-in mints rows in its project; an organization's mints rows with no
-- project. Expired ones are kept so the reader can say a sign-in ended; revoked
-- and rotated ones are deleted and left out. Dashboard and ID-JAG sign-ins store
-- a placeholder in place of a refresh token, so they are not refreshable. One
-- row past the page says the page was cut short.
SELECT
  us.user_session_client_id,
  (us.refresh_token_hash IS NOT NULL
    AND us.refresh_token_hash NOT LIKE 'dashboard-mint:%'
    AND us.refresh_token_hash NOT LIKE 'id-jag:%')::boolean AS refreshable,
  us.refresh_expires_at,
  us.expires_at,
  us.session_inactivity_timeout_seconds,
  us.session_absolute_expires_at,
  (us.resource IS NULL)::boolean AS resource_unrecorded
FROM user_sessions AS us
JOIN user_session_issuers AS issuer ON issuer.id = us.user_session_issuer_id
WHERE us.organization_id = @organization_id::text
  AND us.user_session_issuer_id = @issuer_id
  AND us.subject_urn = @subject_urn
  AND us.deleted IS FALSE
  AND (us.resource IS NULL OR us.resource = @resource::text)
  AND issuer.deleted IS FALSE
  AND (
    (issuer.project_id = sqlc.narg(project_id)::uuid AND us.project_id = issuer.project_id)
    OR (issuer.project_id IS NULL AND issuer.organization_id = @organization_id::text AND us.project_id IS NULL)
  )
ORDER BY LEAST(
    us.refresh_expires_at,
    us.session_absolute_expires_at,
    CASE WHEN us.refresh_token_hash IS NULL
      OR us.refresh_token_hash LIKE 'dashboard-mint:%'
      OR us.refresh_token_hash LIKE 'id-jag:%'
      THEN us.expires_at END
  ) ASC, us.id
LIMIT 51;

-- name: ListRegistrationIdleLimits :many
-- The inactivity limits of service registrations the project can reach. A
-- connection unused for that long stops working, so it has no set end.
SELECT registration.id, registration.session_inactivity_timeout_seconds
FROM remote_session_clients AS registration
WHERE registration.id = ANY(@ids::uuid[])
  AND registration.deleted IS FALSE
  AND registration.session_inactivity_timeout_seconds IS NOT NULL
  AND (
    registration.project_id = @project_id::uuid
    OR (registration.project_id IS NULL AND (registration.organization_id IS NULL OR registration.organization_id = @organization_id::text))
  );

-- name: ProjectInOrganization :one
-- Whether the project belongs to the organization, for reads that trust a
-- resolved project the way the shared upstream grant query does.
SELECT EXISTS (
  SELECT 1 FROM projects
  WHERE id = @project_id AND organization_id = @organization_id::text AND deleted IS FALSE
)::boolean AS belongs;

-- name: GetConnectionTarget :one
-- An MCP server or gateway in the project, removed ones included so earlier
-- attempts keep their name, with its MCP sign-in and that sign-in's mode, and the
-- id an MCP server's permissions name (its toolset when it has one).
SELECT target.kind::text AS kind, target.name::text AS name, target.deleted::boolean AS deleted,
  target.user_session_issuer_id, COALESCE(issuer.authorization_server_mode, '')::text AS issuer_mode,
  target.grant_id::uuid AS grant_id
FROM (
  SELECT 'mcp'::text AS kind, COALESCE(server.name, server.slug, '')::text AS name, server.deleted, server.user_session_issuer_id,
    COALESCE(server.toolset_id, server.id) AS grant_id
  FROM mcp_servers AS server
  JOIN projects AS project ON project.id = server.project_id
  WHERE server.id = @id AND server.project_id = @project_id AND project.organization_id = @organization_id::text
  UNION ALL
  SELECT 'gateway'::text AS kind, gateway.name::text AS name, gateway.deleted, gateway.user_session_issuer_id, gateway.id AS grant_id
  FROM meta_mcp_servers AS gateway
  WHERE gateway.id = @id AND gateway.project_id = @project_id AND gateway.organization_id = @organization_id::text
) AS target
LEFT JOIN user_session_issuers AS issuer ON issuer.id = target.user_session_issuer_id AND issuer.deleted IS FALSE
LIMIT 1;

-- name: ListOfferedServiceRegistrations :many
-- The service registrations the servers offer through typed auth-client offers,
-- with the name the setup shows for each. A gateway's members are passed by the
-- caller, which keeps only the ones the reader may see.
SELECT DISTINCT ac.remote_session_client_id::uuid AS registration_id,
  COALESCE(NULLIF(rc.display_name, ''), NULLIF(ri.name, ''), ri.slug, '')::text AS name
FROM mcp_server_auth_clients AS offer
JOIN mcp_auth_clients AS ac ON ac.id = offer.auth_client_id AND ac.organization_id = offer.organization_id
JOIN remote_session_clients AS rc ON rc.id = ac.remote_session_client_id
JOIN remote_session_issuers AS ri ON ri.id = rc.remote_session_issuer_id
WHERE offer.project_id = @project_id
  AND offer.organization_id = @organization_id::text
  AND offer.deleted IS FALSE
  AND ac.deleted IS FALSE AND ac.enabled
  AND ac.remote_session_client_id IS NOT NULL
  AND rc.deleted IS FALSE
  AND offer.mcp_server_id = ANY(@server_ids::uuid[]);

-- name: ListLiveServerGrants :many
-- Live MCP servers in the project, with the id their permissions name (their toolset when they have one).
SELECT server.id, COALESCE(server.toolset_id, server.id) AS grant_id
FROM mcp_servers AS server
WHERE server.project_id = @project_id
  AND server.id = ANY(@ids::uuid[])
  AND server.deleted IS FALSE;

-- name: ListRecentChangesOnSubjects :many
-- The newest audit entries on any of these subjects in an organization within a time range, at most row_limit.
SELECT subject_id, action, actor_type, actor_id, is_internal, created_at
FROM audit_logs
WHERE organization_id = @organization_id
  AND subject_id = ANY(@subject_ids::text[])
  AND created_at > @after
  AND created_at < @before
ORDER BY seq DESC
LIMIT @row_limit;

-- name: ListGatewayPlacements :many
-- The servers currently placed in these gateways.
SELECT member.meta_mcp_server_id AS gateway_id, member.mcp_server_id AS member_id
FROM meta_mcp_server_members AS member
WHERE member.project_id = @project_id
  AND member.meta_mcp_server_id = ANY(@gateway_ids::uuid[])
  AND member.deleted IS FALSE;

-- name: ListLiveGateways :many
-- The gateways among these ids that are live in the project.
SELECT gateway.id
FROM meta_mcp_servers AS gateway
WHERE gateway.project_id = @project_id
  AND gateway.organization_id = @organization_id::text
  AND gateway.id = ANY(@ids::uuid[])
  AND gateway.deleted IS FALSE;
