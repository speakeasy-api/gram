-- MCP servers, gateway endpoints, plugins, meta MCP servers, remote sessions,
-- and killswitches (seed_04_servers.go). Each query is one statement of the
-- old demo.ensure_demo_org(); tenant identifiers arrive as parameters.

-- MCP servers and the Gateway Endpoint fronting them (AGE-3299).
-- Two backends so the gateway's member table shows both classes: the
-- toolset-backed pair (the hosted toolsets' canonical wrappers below)
-- executes in-process, the remotes are proxied. Each server is named for the
-- configuration it tests. The remotes' upstream is the MCP fixture the
-- Speakeasy server hosts (internal/demoseed/fixture): written here at a
-- reserved example.com host, then pointed at the hosted fixture by the
-- fixture servers phase (fixture_servers.go).
-- name: ServersInsertRemoteMCPServers :exec
INSERT INTO remote_mcp_servers (id, project_id, name, slug, transport_type, url) VALUES
  (@linear_id::uuid, @project_id::uuid, 'Example OAuth', 'example-oauth',
   'streamable-http', 'https://mcp-fixture.example.com/mcp/oauth'),
  (@slack_id::uuid, @project_id::uuid, 'Example Shared Credential', 'example-shared-credential',
   'streamable-http', 'https://mcp-fixture.example.com/mcp/shared');

-- Remote-backed servers must carry a Speakeasy-as-AS issuer for their lifetime
-- (mcp_servers_issuer_required_check); the gateway gets its own so clients
-- authenticate to it rather than to a member.
-- session_duration must be a Microseconds-only interval: the user-session
-- mint rejects Months components (see conv.PGIntervalToDuration).
-- The workforce issuer serves one shared authorization server for its MCP
-- servers at /oauth/usi/{id}. It is left unpinned: this seed runs against
-- every deployment, and an unpinned issuer URL follows the deployment's own
-- server URL.
-- name: ServersInsertUserSessionIssuers :exec
INSERT INTO user_session_issuers (id, project_id, organization_id, slug,
                                  authn_challenge_mode, session_duration,
                                  authorization_server_mode) VALUES
  (@workforce_id::uuid, NULL, @org_id::text, 'acme-workforce',
   'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'shared'),
  (@linear_id::uuid, @project_id::uuid, @org_id::text, 'example-oauth',
   'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'endpoint'),
  (@slack_id::uuid, @project_id::uuid, @org_id::text, 'example-shared-credential',
   'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'endpoint'),
  (@gateway_id::uuid, @project_id::uuid, @org_id::text, 'acme-agent-gateway',
   'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'endpoint'),
  (@code_gateway_id::uuid, @project_id::uuid, @org_id::text, 'python-code-gateway',
   'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'endpoint');

-- name: ServersInsertMCPServers :exec
INSERT INTO mcp_servers (id, project_id, name, slug,
                         remote_mcp_server_id, user_session_issuer_id,
                         visibility) VALUES
  (@linear_id::uuid, @project_id::uuid, 'Example OAuth', 'example-oauth',
   @remote_linear_id::uuid,
   @issuer_linear_id::uuid, 'private'),
  (@slack_id::uuid, @project_id::uuid, 'Example Shared Credential', 'example-shared-credential',
   @remote_slack_id::uuid,
   @issuer_slack_id::uuid, 'private');

-- name: ServersInsertRegistryPromotionCandidate :exec
-- Synthetic evidence stays ineligible and queues no public publication or messages.
INSERT INTO registry_promotion_candidates (id, organization_id, project_id, mcp_server_id, remote_mcp_server_id, source_revision, eligible, reason, curation_status, created_at)
VALUES (@id::uuid, @org_id::text, @project_id::uuid, @mcp_server_id::uuid, @remote_mcp_server_id::uuid, 'unobserved', false, 'insufficient_evidence', @curation_status::text, clock_timestamp() - make_interval(days => @age_days::integer))
ON CONFLICT (project_id,mcp_server_id) DO NOTHING;

-- Each hosted toolset owns a canonical wrapper (id = the toolset id) that
-- holds its hosting state, and one platform endpoint at the wrapper's slug.
-- The wrapper is the toolset's only MCP server: a second server over the
-- same toolset shows up as a duplicate in every server picker.
-- name: ServersInsertHostedToolsetMCPServers :exec
INSERT INTO mcp_servers (id, project_id, name, slug, toolset_id,
                         user_session_issuer_id, visibility, requires_upstream_auth)
SELECT t.id, t.project_id, t.name, v.slug, t.id, v.user_session_issuer_id, v.visibility, FALSE
FROM (VALUES
  (@toolset_1::uuid, @support_mcp_slug::text, NULL::uuid, 'public')
) AS v(toolset_id, slug, user_session_issuer_id, visibility)
JOIN toolsets t ON t.id = v.toolset_id AND t.project_id = @project_id::uuid AND t.deleted IS FALSE;

-- The endpoint id is det_uuid(<name seed> || 'endpoint-hosted-' || slug),
-- computed in SQL with the same md5 formula as detUUID in names.go.
-- name: ServersInsertHostedToolsetEndpoints :exec
INSERT INTO mcp_endpoints (id, project_id, mcp_server_id, custom_domain_id, slug)
SELECT overlay(overlay(md5(@endpoint_name_prefix::text || t.slug) placing '5' from 13) placing '8' from 17)::uuid,
       s.project_id, s.id, NULL, s.slug
FROM mcp_servers s
JOIN toolsets t ON t.id = s.id AND t.project_id = s.project_id AND t.deleted IS FALSE
WHERE s.project_id = @project_id::uuid AND s.toolset_id = s.id AND s.deleted IS FALSE;

-- Check Access scenarios on the Example Shared Credential server. Contractors blocks connecting, which
-- wins over every other role's grant: Mateo (a contractor through the
-- directory) is blocked even though Engineer reaches every server, and his
-- own grant covering every server cannot outrank the block. Priya holds the
-- role too, but a grant made to her by name for that server outranks it. The
-- user grants are cleared by id at the top of the seed.
-- name: ServersInsertContractorsBlock :exec
INSERT INTO principal_grants (id, organization_id, principal_urn, scope, selectors)
SELECT @id::uuid, @org_id::text,
       'role:organization:' || r.id, 'mcp:blocked_connect',
       jsonb_build_object('resource_kind', 'mcp',
         'resource_id', (@shared_server_id::uuid)::text)
FROM organization_roles r
WHERE r.organization_id = @org_id::text AND r.workos_slug = 'contractors';

-- Support Desk names its servers one by one, the MCP access tab's main
-- shape: the OpenAPI Server with every tool (toolset-backed, so the
-- grant names the toolset), the Example Shared Credential server only for tools
-- annotated read-only.
-- name: ServersInsertSupportDeskGrants :exec
INSERT INTO principal_grants (organization_id, principal_urn, scope, selectors)
SELECT @org_id::text, 'role:organization:' || r.id, 'mcp:connect', sel
FROM organization_roles r
CROSS JOIN (VALUES
  (jsonb_build_object('resource_kind', 'mcp',
     'resource_id', (@toolset_1::uuid)::text)),
  (jsonb_build_object('resource_kind', 'mcp',
     'resource_id', (@slack_server_id::uuid)::text,
     'disposition', 'read_only'))
) AS v(sel)
WHERE r.organization_id = @org_id::text AND r.workos_slug = 'support-desk';

-- name: ServersInsertCheckAccessUserGrants :exec
INSERT INTO principal_grants (id, organization_id, principal_urn, scope, selectors)
VALUES
  (@direct_id::uuid, @org_id::text,
   'user:' || @direct_user_id::text, 'mcp:connect',
   jsonb_build_object('resource_kind', 'mcp',
     'resource_id', (@shared_server_id::uuid)::text)),
  (@wildcard_id::uuid, @org_id::text,
   'user:' || @wildcard_user_id::text, 'mcp:connect',
   jsonb_build_object('resource_kind', 'mcp', 'resource_id', '*'));

-- Distribute these servers to the seeded organization roles holding
-- mcp:connect, including disposition-limited connect. mcp:read and
-- mcp:write neither allow connecting nor deliver servers. Store server identities, not legacy toolset memberships. Content
-- has no manual/automatic distinction and never widens a plugin's audience.
-- name: ServersInsertRoleServerMemberships :execrows
INSERT INTO plugin_servers (plugin_id, mcp_server_id, display_name)
SELECT p.id, s.id, s.name
FROM plugins p
JOIN plugin_assignments a ON a.plugin_id = p.id AND a.organization_id = @org_id::text
JOIN organization_roles r ON a.principal_urn = 'role:organization:' || r.id
  AND r.organization_id = @org_id::text
CROSS JOIN mcp_servers s
WHERE p.organization_id = @org_id::text AND p.project_id = @project_id::uuid
  AND s.project_id = @project_id::uuid
  -- Of the hosted toolsets' wrappers, distribute only the OpenAPI Server
  -- (API Key); the server-specific sign-in and external OAuth toolsets stay
  -- out of plugins.
  AND (s.id IS DISTINCT FROM s.toolset_id
       OR s.id = @support_server_id::uuid)
  AND EXISTS (
    SELECT 1 FROM principal_grants g
    WHERE g.organization_id = @org_id::text AND g.principal_urn = a.principal_urn
      AND g.scope = 'mcp:connect'
      AND g.selectors->>'resource_kind' = 'mcp'
      AND g.selectors->>'resource_id' = '*');

-- A hand-curated supplement gives Team Access a multiple-plugin example:
-- Engineer reaches the Example Shared Credential server through both its role plugin and this one. Other
-- servers/roles keep their single-match and no-match examples.
-- name: ServersInsertEngineeringEssentialsPlugin :one
INSERT INTO plugins (organization_id, project_id, name, slug, auto_sync_enabled)
VALUES (@org_id::text, @project_id::uuid, 'Engineering Essentials', 'engineering-essentials', false)
RETURNING id;

-- name: ServersInsertEngineeringEssentialsAssignment :exec
INSERT INTO plugin_assignments (plugin_id, organization_id, principal_urn)
SELECT @plugin_id::uuid, @org_id::text, 'role:organization:' || id
FROM organization_roles
WHERE organization_id = @org_id::text AND workos_slug = 'engineer';

-- name: ServersInsertEngineeringEssentialsServers :execrows
INSERT INTO plugin_servers (plugin_id, mcp_server_id, display_name)
SELECT @plugin_id::uuid, id, name FROM mcp_servers
WHERE project_id = @project_id::uuid AND slug = 'example-shared-credential';

-- A well-known vendor's MCP server (Linear, Notion), with its own endpoint
-- and sign-in, set up as Auto-Configure would: the vendor's authorization
-- server, a client ID metadata document client Speakeasy serves at the
-- deployment's own URL, and the server's links to them. The vendor fetches
-- the document when someone signs in, so nothing is registered ahead of time
-- and each caller signs in to their own account. Locally, where the vendor
-- cannot reach the document, the client becomes one registered by DCR
-- (vendor_apps.go).
-- name: ServersInsertVendorAppServer :exec
WITH remote AS (
  INSERT INTO remote_mcp_servers (id, project_id, name, slug, transport_type, url)
  VALUES (@remote_id::uuid, @project_id::uuid, @name::text, @key::text,
          'streamable-http', @url::text)
  RETURNING id
), issuer AS (
  INSERT INTO user_session_issuers (id, project_id, organization_id, slug,
                                    authn_challenge_mode, session_duration,
                                    authorization_server_mode)
  VALUES (@issuer_id::uuid, @project_id::uuid, @org_id::text, @key::text,
          'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'endpoint')
  RETURNING id
), server AS (
  INSERT INTO mcp_servers (id, project_id, name, slug, toolset_id,
                           remote_mcp_server_id, user_session_issuer_id,
                           visibility)
  SELECT @server_id::uuid, @project_id::uuid, @name::text, @key::text, NULL,
         remote.id, issuer.id, 'private'
  FROM remote, issuer
  RETURNING id
)
INSERT INTO mcp_endpoints (id, project_id, meta_mcp_server_id, mcp_server_id, slug)
SELECT @endpoint_id::uuid, @project_id::uuid, NULL, server.id, @slug::text
FROM server;

-- An authorization server, as its metadata document
-- (<issuer>/.well-known/oauth-authorization-server) describes it: a vendor's,
-- or the MCP fixture's DCR-only one.
-- name: ServersInsertVendorAppIssuer :exec
INSERT INTO remote_session_issuers
  (id, project_id, organization_id, slug, issuer, authorization_endpoint,
   token_endpoint, registration_endpoint, revocation_endpoint,
   scopes_supported, grant_types_supported, response_types_supported,
   token_endpoint_auth_methods_supported, code_challenge_methods_supported,
   client_id_metadata_document_supported, name, metadata_fetched_at)
VALUES
  (@id::uuid, @project_id::uuid, @organization_id::text, @key::text,
   @issuer::text, @authorization_endpoint::text, @token_endpoint::text,
   @registration_endpoint::text, @revocation_endpoint::text,
   @scopes::text[], ARRAY['authorization_code', 'refresh_token'],
   ARRAY['code'], @token_endpoint_auth_methods::text[],
   ARRAY['S256'], @client_id_metadata_document_supported::boolean, @name::text,
   clock_timestamp());

-- A client ID metadata document client: Speakeasy serves the document at
-- client_id, on the callback origin it records.
-- name: ServersInsertVendorAppClient :exec
INSERT INTO remote_session_clients
  (id, project_id, organization_id, remote_session_issuer_id, client_id,
   client_id_metadata_uri, client_id_issued_at, token_endpoint_auth_method,
   callback_base_url)
VALUES
  (@id::uuid, @project_id::uuid, @organization_id::text,
   @remote_session_issuer_id::uuid, @client_id::text, @client_id::text,
   clock_timestamp(), 'none', @callback_base_url::text);

-- name: ServersInsertVendorAppProtectedResource :exec
INSERT INTO remote_protected_resources
  (id, project_id, organization_id, resource_identifier, metadata_url,
   authorization_servers, scopes_supported, metadata_fetched_at)
VALUES
  (@id::uuid, @project_id::uuid, @organization_id::text, @resource::text,
   @metadata_url::text, ARRAY[@issuer::text], @scopes::text[], clock_timestamp());

-- name: ServersInsertLinearRemoteSessionIssuer :exec
INSERT INTO remote_session_issuers
  (id, project_id, organization_id, slug, issuer, authorization_endpoint,
   token_endpoint, jwks_uri, scopes_supported, grant_types_supported,
   response_types_supported, token_endpoint_auth_methods_supported,
   code_challenge_methods_supported, client_id_metadata_document_supported,
   name, scope_override)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text,
   'mcp-fixture-oauth', 'https://mcp-fixture.example.com',
   'https://mcp-fixture.example.com/oauth/authorize',
   'https://mcp-fixture.example.com/oauth/token',
   NULL,
   ARRAY['notes:read', 'notes:write'], ARRAY['authorization_code', 'refresh_token'],
   ARRAY['code'], ARRAY['none'], ARRAY['S256'], TRUE,
   -- An issuer-wide scope override, shown on the provider's page.
   'MCP Fixture OAuth', ARRAY['notes:read']);

-- name: ServersInsertLinearRemoteSessionClient :exec
INSERT INTO remote_session_clients
  (id, project_id, organization_id, remote_session_issuer_id, client_id,
   client_id_metadata_uri, client_id_issued_at, token_endpoint_auth_method,
   scope)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text,
   @remote_session_issuer_id::uuid,
   @client_id::text,
   @client_id::text, clock_timestamp(), 'none',
   -- No scope of its own: the resource pin decides once discovery is on.
   NULL);

-- mcp_servers.remote_session_issuer_id is denormalized from a server's client
-- associations, and the app recomputes it after the commit that writes them
-- (ResyncMCPServerRemoteSessionIssuers). Seeding them in SQL never goes through
-- that path, so stamp what the resync would derive. Left NULL, outbound token
-- routing fails closed and the server reads as having no identity.
-- name: ServersStampRemoteSessionIssuer :exec
UPDATE mcp_servers
SET remote_session_issuer_id = @remote_session_issuer_id::uuid
WHERE id = @mcp_server_id::uuid
  AND project_id = @project_id::uuid;

-- One server's outbound session client association. The app records it when
-- User Identity is configured on the server, or when the server is the only
-- consumer of its inbound session issuer; the seed writes it directly.
-- name: ServersInsertServerClientAssociation :exec
INSERT INTO mcp_server_remote_session_clients
  (id, project_id, organization_id, mcp_server_id, remote_session_client_id,
   client_attachment_scope)
SELECT @id::uuid, @project_id::uuid, @org_id::text, @mcp_server_id::uuid,
       c.id, c.attachment_scope
FROM remote_session_clients AS c
WHERE c.id = @remote_session_client_id::uuid;

-- One seeded credential's choice for one server, as issuance records it: the
-- client the credential uses there, or no-auth when the client is omitted.
-- no_auth follows the parameter, so a client id that resolves to no client
-- fails the no-auth check instead of being recorded as no-auth. The projects
-- delete cascades these rows.
-- name: ServersInsertUpstreamClientChoice :exec
INSERT INTO upstream_client_selections
  (id, project_id, organization_id, credential_kind, credential_id,
   mcp_server_id, remote_session_client_id, client_attachment_scope,
   auth_client_id, auth_client_attachment_scope, no_auth, source)
SELECT @id::uuid, @project_id::uuid, @org_id::text, @credential_kind::text,
       @credential_id::uuid, @mcp_server_id::uuid, c.id, c.attachment_scope,
       auth_client.id, auth_client.attachment_scope,
       (sqlc.narg(auth_client_id)::uuid IS NULL AND sqlc.narg(remote_session_client_id)::uuid IS NULL), @source::text
FROM (SELECT 1) AS one
LEFT JOIN remote_session_clients AS c
  ON c.id = sqlc.narg(remote_session_client_id)::uuid
LEFT JOIN mcp_auth_clients AS auth_client
  ON auth_client.id = sqlc.narg(auth_client_id)::uuid
 AND auth_client.organization_id = @org_id::text;

-- The Example OAuth server's protected resource, read recently, with a scope
-- pin for the server's scope panel.
-- name: ServersUpsertLinearProtectedResource :exec
INSERT INTO remote_protected_resources
  (id, project_id, organization_id, resource_identifier, metadata_url,
   authorization_servers, scopes_supported, scope_override, metadata_fetched_at)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text,
   'https://mcp-fixture.example.com/mcp/oauth',
   'https://mcp-fixture.example.com/.well-known/oauth-protected-resource/mcp/oauth',
   ARRAY['https://mcp-fixture.example.com'], ARRAY['notes:read', 'notes:write'],
   ARRAY['notes:read'], now() - interval '2 hours')
ON CONFLICT (project_id, resource_identifier) WHERE deleted IS FALSE DO UPDATE
SET metadata_url = EXCLUDED.metadata_url,
    authorization_servers = EXCLUDED.authorization_servers,
    scopes_supported = EXCLUDED.scopes_supported,
    scope_override = EXCLUDED.scope_override,
    metadata_fetched_at = EXCLUDED.metadata_fetched_at,
    updated_at = clock_timestamp();

-- name: ServersInsertSlackIdentityHeader :exec
INSERT INTO remote_mcp_server_headers
  (id, remote_mcp_server_id, name, description, is_required, is_secret, value)
VALUES
  (@id::uuid,
   @remote_mcp_server_id::uuid, 'Authorization',
   'Inert demo Service Account credential', TRUE, FALSE,
   'Bearer DEMO-NONFUNCTIONAL-TOKEN');

-- name: ServersInsertMetaMCPServer :exec
INSERT INTO meta_mcp_servers (id, organization_id, project_id, name,
                              user_session_issuer_id) VALUES
  (@id::uuid, @org_id::text, @project_id::uuid, 'Multi-Server Gateway',
   @user_session_issuer_id::uuid);

-- sort_order is the order agents see members in list_servers.
-- name: ServersInsertMetaMCPServerMembers :exec
INSERT INTO meta_mcp_server_members (id, project_id, meta_mcp_server_id,
                                     mcp_server_id, sort_order) VALUES
  (@support_member_id::uuid, @project_id::uuid,
   @meta_id::uuid, @support_server_id::uuid, 0),
  (@linear_member_id::uuid, @project_id::uuid,
   @meta_id::uuid, @linear_server_id::uuid, 1),
  (@slack_member_id::uuid, @project_id::uuid,
   @meta_id::uuid, @slack_server_id::uuid, 2);

-- Stored as Progressive (the column default) because the shared demo org has
-- no code runtime; local fixtures switch it to code_mode (RunLocalFixtures).
-- name: ServersInsertCodeGateway :exec
INSERT INTO meta_mcp_servers (id, organization_id, project_id, name,
                              user_session_issuer_id) VALUES
  (@id::uuid, @org_id::text, @project_id::uuid, 'Python Code Gateway',
   @user_session_issuer_id::uuid);

-- name: ServersInsertCodeGatewayMembers :exec
INSERT INTO meta_mcp_server_members (id, project_id, meta_mcp_server_id,
                                     mcp_server_id, sort_order) VALUES
  (@support_member_id::uuid, @project_id::uuid,
   @meta_id::uuid, @support_server_id::uuid, 0),
  (@oauth_member_id::uuid, @project_id::uuid,
   @meta_id::uuid, @oauth_server_id::uuid, 1);

-- name: ServersInsertCodeGatewayEndpoint :exec
INSERT INTO mcp_endpoints (id, project_id, meta_mcp_server_id, mcp_server_id, slug) VALUES
  (@id::uuid, @project_id::uuid, @meta_id::uuid, NULL, @slug::text);

-- Linear was a member until three days ago. Its dispatches are still in
-- ClickHouse (gwgone rows), so the Activity section can show that a removed
-- member drops out of Calls by member while the gateway totals keep them.
-- name: ServersInsertRemovedGatewayMember :exec
INSERT INTO meta_mcp_server_members (id, project_id, meta_mcp_server_id,
                                     mcp_server_id, sort_order, deleted_at) VALUES
  (@id::uuid, @project_id::uuid,
   @meta_id::uuid, @server_id::uuid, 3,
   now() - interval '3 days');

-- Endpoint slugs on the platform domain are globally unique and org-slug
-- prefixed, so they are built from the tenant's OrgSlug.
-- name: ServersInsertGatewayEndpoints :exec
INSERT INTO mcp_endpoints (id, project_id, meta_mcp_server_id, mcp_server_id, slug) VALUES
  (@gateway_endpoint_id::uuid, @project_id::uuid,
   @meta_id::uuid, NULL, @gateway_slug::text),
  (@linear_endpoint_id::uuid, @project_id::uuid, NULL,
   @linear_server_id::uuid, @linear_slug::text),
  (@slack_endpoint_id::uuid, @project_id::uuid, NULL,
   @slack_server_id::uuid, @slack_slug::text);

-- Enterprise Managed Authorization (EMA). Acme Identity is a fictional
-- company identity provider. The shared workforce sign-in only trusts it for
-- inbound EMA, so the other servers' sign-in is unaffected. Speakeasy's own
-- issuer is not seeded: it needs a KMS signing key. Reserved example hosts
-- and an inert client secret keep every row inert. Locally, the Enterprise
-- Sign-In (ID-JAG) Server signs in through it, and the local fixtures point
-- it at the dev-idp (local_ema.go). The servers are added after role
-- distribution, so plugins skip them.
-- name: ServersInsertEMAIdentityProvider :exec
INSERT INTO remote_session_issuers
  (id, project_id, organization_id, slug, issuer, authorization_endpoint,
   token_endpoint, jwks_uri, scopes_supported, grant_types_supported,
   response_types_supported, token_endpoint_auth_methods_supported,
   code_challenge_methods_supported, oidc, name)
VALUES
  (@id::uuid, NULL, @org_id::text, 'acme-identity',
   'https://login.acme-identity.example',
   'https://login.acme-identity.example/oauth2/v1/authorize',
   'https://login.acme-identity.example/oauth2/v1/token',
   'https://login.acme-identity.example/oauth2/v1/keys',
   ARRAY['openid', 'profile', 'email'],
   ARRAY['authorization_code', 'refresh_token'],
   ARRAY['code'], ARRAY['client_secret_basic'], ARRAY['S256'], TRUE,
   'Acme Identity');

-- Speakeasy's registration at the company provider. Only the local
-- Enterprise Sign-In issuer signs in through it. The seed stores its secret
-- through clientsecrets.
-- name: ServersInsertEMAIdentityProviderClient :exec
INSERT INTO remote_session_clients
  (id, project_id, organization_id, remote_session_issuer_id, client_id,
   token_endpoint_auth_method, grant_types, scope)
VALUES
  (@id::uuid, NULL, @org_id::text, @remote_session_issuer_id::uuid,
   'demo-acme-identity-sign-in',
   'client_secret_basic', ARRAY['authorization_code', 'refresh_token'],
   ARRAY['openid', 'profile', 'email']);

-- Inbound EMA: the workforce issuer accepts ID-JAGs from Acme Identity. Only
-- the issuer is linked, never the sign-in client, so interactive sign-in stays
-- on the organization's own login.
-- name: ServersTrustEMAIdentityProviderForInboundEMA :execrows
UPDATE user_session_issuers
SET trusted_remote_session_issuer_id = @ema_provider::uuid
WHERE id = @workforce_issuer::uuid
  AND organization_id = @org_id::text
  AND project_id IS NULL
  AND deleted IS FALSE;

-- Acme Wiki: an EMA service the workforce sign-in has a binding for, seeded
-- disabled and display-only in every org. The server has no sign-in of its
-- own: on the workforce issuer it would be that issuer's only consumer, and so
-- owed every client bound there. Its service has not accepted a provider yet,
-- and it carries a saved provider order. Reserved example hosts and an inert
-- client secret keep every row inert.
-- name: ServersInsertEMAWikiRemoteMCPServer :exec
INSERT INTO remote_mcp_servers (id, project_id, name, slug, transport_type, url) VALUES
  (@id::uuid, @project_id::uuid, 'Acme Wiki', 'acme-wiki',
   'streamable-http', 'https://mcp.acme-wiki.example/mcp');

-- name: ServersInsertEMAWikiMCPServer :exec
INSERT INTO mcp_servers (id, project_id, name, slug, toolset_id,
                         remote_mcp_server_id, user_session_issuer_id,
                         visibility) VALUES
  (@id::uuid, @project_id::uuid, 'Acme Wiki', 'acme-wiki',
   NULL, @remote_id::uuid, NULL, 'disabled');

-- name: ServersInsertEMAWikiVendorIssuer :exec
INSERT INTO remote_session_issuers
  (id, project_id, organization_id, slug, issuer, token_endpoint, name,
   grant_types_supported, authorization_grant_profiles_supported,
   token_endpoint_auth_methods_supported)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text,
   'acme-wiki-auth', 'https://auth.acme-wiki.example',
   'https://auth.acme-wiki.example/oauth/token', 'Acme Wiki',
   ARRAY['authorization_code', 'urn:ietf:params:oauth:grant-type:jwt-bearer'],
   ARRAY['urn:ietf:params:oauth:grant-profile:id-jag'],
   ARRAY['client_secret_basic']);

-- The seed stores the client's secret through clientsecrets.
-- name: ServersInsertEMAWikiVendorClient :exec
INSERT INTO remote_session_clients
  (id, project_id, organization_id, remote_session_issuer_id, client_id,
   token_endpoint_auth_method, grant_types, scope)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text,
   @issuer_id::uuid, 'demo-acme-wiki-client',
   'client_secret_basic',
   ARRAY['authorization_code', 'urn:ietf:params:oauth:grant-type:jwt-bearer'],
   ARRAY['pages:read']);

-- name: ServersInsertEMAWikiProtectedResource :exec
INSERT INTO remote_protected_resources
  (id, project_id, organization_id, resource_identifier, metadata_url,
   authorization_servers, scopes_supported, metadata_fetched_at)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text,
   'https://mcp.acme-wiki.example/mcp',
   'https://mcp.acme-wiki.example/.well-known/oauth-protected-resource/mcp',
   ARRAY['https://auth.acme-wiki.example'], ARRAY['pages:read'],
   now() - interval '2 hours');

-- name: ServersInsertEMAWikiBinding :exec
INSERT INTO remote_session_ema_bindings
  (id, project_id, organization_id, user_session_issuer_id,
   remote_session_issuer_id, resource, remote_session_client_id, generation,
   state, grant_source, created_at, updated_at)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text,
   @user_session_issuer_id::uuid, @issuer_id::uuid,
   'https://mcp.acme-wiki.example/mcp', @client_id::uuid, 1,
   'ready', 'administrator_declared',
   now() - interval '1 day', now() - interval '1 day');

-- A saved order for Acme Wiki, so its service page shows "Use default".
-- name: ServersInsertEMAProviderOrder :exec
INSERT INTO remote_session_ema_providers
  (id, organization_id, vendor_issuer, remote_session_issuer_id, position)
VALUES
  (@id::uuid, @org_id::text, 'https://auth.acme-wiki.example',
   @remote_session_issuer_id::uuid, 0);

-- Live connections spread across the MCP servers, not pooled on one issuer.
-- The identity page's connections tab groups by MCP server, and every
-- session hanging off the partner gateway collapsed that view to a single
-- row: the one shape that makes a grouping control look broken. Each
-- person also gets at least one, so no one's tab reads "no connections"
-- while their usage panels show a week of traffic.
-- name: ServersInsertUserSessionClients :exec
INSERT INTO user_session_clients
  (id, project_id, organization_id, user_session_issuer_id, client_id,
   client_secret_hash, client_name, redirect_uris, client_id_issued_at,
   token_endpoint_auth_method)
VALUES
  (@linear_client_id::uuid, @project_id::uuid, @org_id::text,
   @linear_issuer_id::uuid, 'gram_demo_client_linear', NULL,
   'Claude Code', ARRAY['http://127.0.0.1:41293/callback'],
   now() - interval '10 days', 'none'),
  (@slack_client_id::uuid, @project_id::uuid, @org_id::text,
   @slack_issuer_id::uuid, 'gram_demo_client_service_account', NULL,
   'Cursor', ARRAY['http://127.0.0.1:41294/callback'],
   now() - interval '8 days', 'none'),
  (@gateway_client_id::uuid, @project_id::uuid, @org_id::text,
   @gateway_issuer_id::uuid, 'gram_demo_client_gateway', NULL,
   'Claude Desktop', ARRAY['http://127.0.0.1:41295/callback'],
   now() - interval '13 days', 'none');

-- One live user session. Offsets are interval strings ('11 days',
-- '-40 minutes') applied to now(), as the old VALUES list did inline.
-- name: ServersInsertUserSession :exec
INSERT INTO user_sessions
  (id, project_id, organization_id, user_session_issuer_id, user_session_client_id,
   subject_urn, jti, refresh_token_hash, refresh_expires_at, expires_at,
   last_used_at, created_at)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text,
   @user_session_issuer_id::uuid, @user_session_client_id::uuid,
   'user:' || @user_id::text, @jti::text,
   @refresh_token_hash::text,
   now() + (@refresh_expires_in::text)::interval, now() + (@expires_in::text)::interval,
   now() - (@last_used_ago::text)::interval, now() - (@created_ago::text)::interval);

-- Inert upstream account, owned by the human on the Example OAuth server session 6. Both
-- active release agents share that human owner. The explicit client link
-- makes this exact session reachable from the requesting session's issuer.
-- The client sits under the Example OAuth server's own outbound session issuer: every client
-- bound to one inbound session issuer must share an outbound issuer, or the
-- mcp_servers.remote_session_issuer_id derivation above would come out NULL.
-- Reserved example endpoints and no refresh token keep this display fixture
-- from becoming a usable outbound credential while its dummy access token,
-- stored through upstreamtokens, reads as connected. A held re-check lease
-- keeps the idle re-check from presenting it anywhere.
-- name: ServersInsertAttachmentClient :exec
INSERT INTO remote_session_clients
  (id, project_id, organization_id, remote_session_issuer_id, client_id,
   token_endpoint_auth_method, scope, legacy_callback_url)
VALUES (@id::uuid, @project_id::uuid, @org_id::text,
        @remote_session_issuer_id::uuid,
        (@id::uuid)::text, 'none',
        -- No scope of its own: the resource pin decides once discovery is on.
        NULL, TRUE);

-- The seed stores the session's token through upstreamtokens, for the
-- organization this returns.
-- name: ServersInsertAttachmentSession :one
INSERT INTO remote_sessions
  (id, subject_urn, user_session_issuer_id, remote_session_client_id, organization_id,
   access_expires_at, auto_refresh, scopes,
   upstream_display_name, created_at, last_used_at, last_refresh_attempt_at)
VALUES (@id::uuid,
        'user:' || @user_id::text, @user_session_issuer_id::uuid,
        @remote_session_client_id::uuid,
        (SELECT org.id FROM remote_session_clients AS client
         LEFT JOIN projects AS project ON project.id = client.project_id
         JOIN organization_metadata AS org ON org.id = COALESCE(project.organization_id, client.organization_id)
         WHERE client.id = @remote_session_client_id::uuid),
        now() + @expires_in::interval, false,
        ARRAY['releases:read'], 'Fictional release account',
        now() - interval '3 days', now() - interval '40 minutes', now() + interval '10 years')
RETURNING organization_id;

-- Outbound sessions on the Example OAuth server's CIMD client, one per last-validation outcome
-- plus one never validated, so the admin server health page shows every
-- validation state. Written with a held re-check lease, and the seed stores a
-- dummy token through upstreamtokens, for the organization this returns; the
-- fixture servers phase (fixture_servers.go) swaps in MCP fixture tokens and
-- releases the lease. grant_generation above 1 records re-authorizations.
-- An empty status is the never-validated session (NULL status and
-- last_validated_at).
-- name: ServersInsertValidatedSession :one
INSERT INTO remote_sessions
  (id, subject_urn, user_session_issuer_id, remote_session_client_id, organization_id,
   access_expires_at, auto_refresh, scopes,
   grant_generation, last_validated_at, validation_status, created_at, last_used_at,
   last_refresh_attempt_at)
VALUES (@id::uuid,
        'user:' || @user_id::text, @user_session_issuer_id::uuid,
        @remote_session_client_id::uuid,
        (SELECT org.id FROM remote_session_clients AS client
         LEFT JOIN projects AS project ON project.id = client.project_id
         JOIN organization_metadata AS org ON org.id = COALESCE(project.organization_id, client.organization_id)
         WHERE client.id = @remote_session_client_id::uuid),
        now() + interval '7 days', false,
        ARRAY['notes:read'], @grant_generation::bigint,
        CASE WHEN @status::text <> '' THEN now() - make_interval(hours => @hours_ago::int) END,
        NULLIF(@status::text, ''), now() - make_interval(days => @days_ago::int),
        now() - make_interval(hours => @hours_ago::int), now() + interval '10 years')
RETURNING organization_id;

-- Many principals can reference one exact human-owned session. Reconnecting
-- must never silently replace these references with a different session.
-- name: ServersInsertAttachmentBinding :exec
INSERT INTO principal_remote_session_bindings
  (id, project_id, organization_id, principal_id, user_session_issuer_id,
   remote_session_client_id, remote_session_id, grant_generation, attached_by_subject_id)
SELECT @id::uuid, @project_id::uuid, @org_id::text,
       @principal_id::uuid,
       @user_session_issuer_id::uuid,
       @remote_session_client_id::uuid,
       rs.id, rs.grant_generation, 'user:' || @attached_by_user_id::text
FROM remote_sessions rs
WHERE rs.id = @remote_session_id::uuid;

-- Display-only policy fixtures for the credential wizard. Exact project and
-- remote MCP resource IDs avoid wildcard delegation; owner/caller access is
-- still intersected at runtime. No API key or usable upstream secret is seeded.
-- name: ServersInsertAgentConnectGrant :exec
INSERT INTO principal_grants
  (id, organization_id, principal_urn, scope, selectors)
VALUES (@id::uuid, @org_id::text,
        'agent:' || (@agent_id::uuid)::text,
        'mcp:connect', jsonb_build_object(
          'resource_kind', 'mcp',
          'resource_id', (@mcp_server_id::uuid)::text,
          'project_id', (@project_id::uuid)::text));

-- Killswitches. Six stable aggregates exercise every customer status and
-- the principal-first overlap/history stories. Direct SQL mirrors lifecycle
-- transactions: immutable complete snapshots, superseded predecessors,
-- completed replay receipts, and current_version pointing at the newest
-- version. All resource keys are fronting server IDs.
-- name: ServersInsertKillswitchPrescriptions :exec
INSERT INTO killswitch_prescriptions
  (id, organization_id, definition_key, principal_kind, principal_key,
   resource_kind, current_version, created_at, updated_at)
VALUES
  (@active_selected_id::uuid, @org_id::text,
   'mcp_tool_execution', 'user', @user_1::text, 'mcp_server', 1,
   now() - interval '8 days', now() - interval '8 days'),
  (@active_all_id::uuid, @org_id::text,
   'mcp_tool_execution', 'user', @user_1::text, 'mcp_server', 1,
   now() - interval '7 days', now() - interval '7 days'),
  (@scheduled_all_id::uuid, @org_id::text,
   'mcp_tool_execution', 'user', @user_3::text, 'mcp_server', 1,
   now() - interval '1 hour', now() - interval '1 hour'),
  (@changed_id::uuid, @org_id::text,
   'mcp_tool_execution', 'user', @user_2::text, 'mcp_server', 2,
   now() - interval '6 days', now() - interval '2 days'),
  (@lifted_id::uuid, @org_id::text,
   'mcp_tool_execution', 'user', @user_4::text, 'mcp_server', 2,
   now() - interval '5 days', now() - interval '12 hours'),
  (@expired_id::uuid, @org_id::text,
   'mcp_tool_execution', 'user', @user_5::text, 'mcp_server', 1,
   now() - interval '4 days', now() - interval '4 days');

-- name: ServersInsertKillswitchPrescriptionVersions :exec
INSERT INTO killswitch_prescription_versions
  (organization_id, prescription_id, version, state, resource_scope, starts_at,
   expires_at, activated_at, superseded_at, internal_note, external_note,
   created_at)
VALUES
  (@org_id::text, @active_selected_id::uuid, 1,
   'active', 'selected', NULL, NULL, now() - interval '8 days', NULL,
   E'Incident containment for the fictional support workflow.\nReview after the demo investigation.',
   E'MCP tool calls are paused for this member.\n<script>alert("demo")</script>\n**This is plain text, not Markdown.**',
   now() - interval '8 days'),
  (@org_id::text, @active_all_id::uuid, 1,
   'active', 'all', NULL, NULL, now() - interval '7 days', NULL,
   'Overlapping all-server containment for the fictional support incident.',
   'MCP tool calls are paused across all current and future servers.',
   now() - interval '7 days'),
  (@org_id::text, @scheduled_all_id::uuid, 1,
   'active', 'all', now() + interval '2 days', now() + interval '6 days',
   now() - interval '1 hour', NULL,
   'Scheduled maintenance window for the fictional platform team.',
   'MCP tool calls will be paused during scheduled maintenance.',
   now() - interval '1 hour'),
  (@org_id::text, @changed_id::uuid, 1,
   'active', 'selected', NULL, NULL, now() - interval '6 days',
   now() - interval '2 days',
   'Initial three-server scope for the fictional reconciliation review.',
   'MCP tool calls are paused while access is reviewed.',
   now() - interval '6 days'),
  (@org_id::text, @changed_id::uuid, 2,
   'active', 'selected', NULL, NULL, now() - interval '6 days', NULL,
   'Narrowed after review; only the support server remains in scope.',
   'MCP tool calls remain paused for the support server.',
   now() - interval '2 days'),
  (@org_id::text, @lifted_id::uuid, 1,
   'active', 'selected', NULL, NULL, now() - interval '5 days',
   now() - interval '12 hours',
   'Temporary pause for a fictional credential review.',
   'MCP tool calls are paused during the credential review.',
   now() - interval '5 days'),
  (@org_id::text, @lifted_id::uuid, 2,
   'inactive', 'selected', NULL, NULL, now() - interval '5 days', NULL,
   'Temporary pause for a fictional credential review.',
   'MCP tool calls are paused during the credential review.',
   now() - interval '12 hours'),
  (@org_id::text, @expired_id::uuid, 1,
   'active', 'selected', NULL, now() - interval '1 day',
   now() - interval '4 days', NULL,
   'Bounded pause for a completed fictional operations exercise.',
   'MCP tool calls were paused for the operations exercise.',
   now() - interval '4 days');

-- name: ServersInsertKillswitchVersionResources :exec
INSERT INTO killswitch_prescription_version_resources
  (organization_id, prescription_id, version, resource_key)
VALUES
  (@org_id::text, @active_selected_id::uuid, 1, (@support_server_id::uuid)::text),
  (@org_id::text, @changed_id::uuid, 1, (@support_server_id::uuid)::text),
  (@org_id::text, @changed_id::uuid, 1, (@vendor_server_id::uuid)::text),
  (@org_id::text, @changed_id::uuid, 1, (@linear_server_id::uuid)::text),
  (@org_id::text, @changed_id::uuid, 2, (@support_server_id::uuid)::text),
  (@org_id::text, @lifted_id::uuid, 1, (@slack_server_id::uuid)::text),
  (@org_id::text, @lifted_id::uuid, 2, (@slack_server_id::uuid)::text),
  (@org_id::text, @expired_id::uuid, 1, (@vendor_server_id::uuid)::text);

-- name: ServersInsertKillswitchExpiryEvent :exec
INSERT INTO killswitch_expiry_events
  (organization_id, prescription_id, version, recorded_at)
VALUES (@org_id::text, @prescription_id::uuid, 1,
        now() - interval '23 hours');

-- One completed killswitch operation receipt. expires_at and created_at are
-- interval strings applied to now(); updated_at equals created_at.
-- name: ServersInsertKillswitchOperation :exec
INSERT INTO killswitch_operations
  (organization_id, operation_id, actor_user_id, operation, request_hash,
   status, response, expires_at, created_at, updated_at)
VALUES
  (@org_id::text, @operation_id::uuid,
   @actor_user_id::text, @operation::text, 'sha256:' || repeat(@hash_digit::text, 64), 'completed',
   jsonb_build_object('response_version', 'killswitch-operation-response-v1',
     'prescription_id', (@prescription_id::uuid)::text,
     'prescription_version', @prescription_version::int, 'state', @state::text),
   now() + (@expires_in::text)::interval, now() - (@created_ago::text)::interval,
   now() - (@created_ago::text)::interval);

-- Typed auth clients, as the upstream OAuth migration records them: the
-- Example OAuth server's personal client over its OAuth registration, and one
-- static credential it also offers, so the server settings show a server
-- offering two. The Example Shared Credential server sends its own static
-- header and offers none.
-- The projects delete cascades the clients, their headers and associations.
-- name: ServersInsertAuthClient :exec
INSERT INTO mcp_auth_clients
  (id, organization_id, project_id, client_type, source, name,
   remote_session_client_id, client_attachment_scope)
SELECT @id::uuid, @org_id::text, @project_id::uuid, @client_type::text,
       @source::text, @name::text, c.id, c.attachment_scope
FROM (SELECT 1) AS one
LEFT JOIN remote_session_clients AS c
  ON c.id = sqlc.narg(remote_session_client_id)::uuid;

-- name: ServersInsertAuthClientEMA :execrows
INSERT INTO mcp_auth_client_emas
  (auth_client_id, organization_id, remote_session_client_id, remote_session_issuer_id, resource, requested_scopes)
SELECT client.id, binding.organization_id, binding.remote_session_client_id,
       binding.remote_session_issuer_id, binding.resource, binding.requested_scopes
FROM remote_session_ema_bindings AS binding
JOIN mcp_auth_clients AS client
  ON client.id = @auth_client_id::uuid
 AND client.organization_id = binding.organization_id
 AND client.remote_session_client_id = binding.remote_session_client_id
WHERE binding.id = @binding_id::uuid
  AND binding.organization_id = @org_id::text
  AND binding.project_id = @project_id::uuid
  AND client.project_id = binding.project_id
  AND binding.state = 'ready';

-- The value is a placeholder; stored values are never returned.
-- name: ServersInsertAuthClientHeader :exec
INSERT INTO mcp_auth_client_headers
  (id, auth_client_id, organization_id, name, is_secret, value)
VALUES
  (@id::uuid, @auth_client_id::uuid, @org_id::text, @name::text, TRUE,
   @value::text);

-- name: ServersCopyStaticCredentialHeader :execrows
INSERT INTO mcp_auth_client_headers
 (id, auth_client_id, organization_id, name, description, is_required, is_secret, value, value_from_request_header)
SELECT @id::uuid, client.id, client.organization_id,
 source.name, source.description, source.is_required, source.is_secret, source.value, source.value_from_request_header
FROM remote_mcp_server_headers AS source
JOIN remote_mcp_servers AS server ON server.id = source.remote_mcp_server_id AND server.project_id = @project_id::uuid
JOIN mcp_auth_clients AS client ON client.id = @auth_client_id::uuid AND client.project_id = server.project_id
 AND client.organization_id = @org_id::text
WHERE source.id = @header_id::uuid AND NOT source.deleted AND NOT server.deleted;

-- name: ServersInsertServerAuthClient :exec
INSERT INTO mcp_server_auth_clients
  (id, project_id, organization_id, mcp_server_id, auth_client_id,
   client_attachment_scope, source)
SELECT @id::uuid, @project_id::uuid, @org_id::text, @mcp_server_id::uuid,
       ac.id, ac.attachment_scope, ac.source
FROM mcp_auth_clients AS ac
WHERE ac.id = @auth_client_id::uuid;

-- Engineers may use the shared token; Contractors are blocked from
-- it on every server that offers it. Cleared by id at the top of the seed.
-- name: ServersInsertAuthClientRoleGrants :exec
INSERT INTO principal_grants (id, organization_id, principal_urn, scope, selectors)
SELECT v.id, @org_id::text, 'role:organization:' || r.id, v.scope,
       jsonb_build_object('resource_kind', 'mcp_auth_client',
         'resource_id', (@auth_client_id::uuid)::text)
FROM (VALUES
  (@use_id::uuid, 'engineer', 'mcp:auth'),
  (@block_id::uuid, 'contractors', 'mcp:blocked_auth')
) AS v(id, slug, scope)
JOIN organization_roles r
  ON r.organization_id = @org_id::text AND r.workos_slug = v.slug;

-- An app that signs in to the Example OAuth server without a browser, so it cannot pick a
-- credential on the consent screen.
-- name: ServersInsertHeadlessClient :exec
INSERT INTO user_session_clients
  (id, project_id, organization_id, user_session_issuer_id, client_id,
   client_secret_hash, client_name, redirect_uris, client_id_issued_at,
   token_endpoint_auth_method)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text, @issuer_id::uuid,
   'gram_demo_client_nightly_report', NULL, 'Nightly report job',
   ARRAY[]::text[], now() - interval '6 days', 'none');

-- The credential the headless app's sessions use on one server.
-- name: ServersInsertIssuanceProfile :exec
INSERT INTO issuance_selection_profiles
  (id, organization_id, project_id, user_session_issuer_id,
   user_session_client_id, name)
VALUES
  (@id::uuid, @org_id::text, @project_id::uuid, @issuer_id::uuid,
   @client_id::uuid, @name::text);

-- name: ServersInsertIssuanceProfileChoice :exec
INSERT INTO upstream_client_selections
  (id, project_id, organization_id, credential_kind, credential_id,
   mcp_server_id, remote_session_client_id, client_attachment_scope, no_auth,
   auth_client_id, auth_client_attachment_scope, source)
SELECT @id::uuid, @project_id::uuid, @org_id::text, 'issuance_profile',
       @profile_id::uuid, @mcp_server_id::uuid, ac.remote_session_client_id,
       NULL, FALSE, ac.id, ac.attachment_scope, 'issuance'
FROM mcp_auth_clients AS ac
WHERE ac.id = @auth_client_id::uuid AND ac.organization_id = @org_id::text;

-- name: ServersAttachAssistantServer :exec
INSERT INTO assistant_mcp_servers (id, assistant_id, mcp_server_id, project_id)
VALUES (@id::uuid, @assistant_id::uuid, @mcp_server_id::uuid, @project_id::uuid);

-- The outbound credential an administrator chose for an assistant's turns
-- under one root trigger and execution context, as version 1 of its profile.
-- name: ServersInsertExecutionProfile :exec
INSERT INTO execution_selection_profiles
  (id, organization_id, project_id, assistant_id, trigger_instance_id, execution_context)
VALUES
  (@id::uuid, @org_id::text, @project_id::uuid, @assistant_id::uuid,
   @trigger_instance_id::uuid, @execution_context::text);

-- name: ServersInsertExecutionProfileVersion :exec
INSERT INTO execution_selection_profile_versions
  (id, profile_id, organization_id, project_id, version, source)
VALUES (@id::uuid, @profile_id::uuid, @org_id::text, @project_id::uuid, 1, 'admin');

-- name: ServersInsertExecutionProfileChoice :exec
INSERT INTO upstream_client_selections
  (id, project_id, organization_id, credential_kind, credential_id,
   mcp_server_id, remote_session_client_id, client_attachment_scope, no_auth,
   auth_client_id, auth_client_attachment_scope, source)
SELECT @id::uuid, @project_id::uuid, @org_id::text, 'execution_profile_version',
       @version_id::uuid, @mcp_server_id::uuid, ac.remote_session_client_id,
       NULL, FALSE, ac.id, ac.attachment_scope, 'admin'
FROM mcp_auth_clients AS ac
WHERE ac.id = @auth_client_id::uuid AND ac.organization_id = @org_id::text;

-- name: ServersInsertOrganizationGatewayClient :exec
INSERT INTO user_session_clients
 (id, project_id, organization_id, user_session_issuer_id, client_id, client_name,
 redirect_uris, client_id_issued_at, token_endpoint_auth_method)
VALUES (@id::uuid, NULL, @org_id::text, @issuer_id::uuid,
 (@id::uuid)::text, 'Example desktop client', ARRAY['http://127.0.0.1:41296/callback'], now(), 'none');

-- name: ServersInsertOrganizationGatewaySession :exec
-- Inert authorizations remain visible while the gateway is disabled.
-- Access tokens expired one hour ago; refresh authorization has its own deadline.
INSERT INTO user_sessions
 (id, organization_id, user_session_issuer_id, user_session_client_id, subject_urn,
 jti, refresh_token_hash, refresh_expires_at, expires_at, last_used_at, created_at)
VALUES (@id::uuid, @org_id::text, @issuer_id::uuid, @client_id::uuid, 'user:' || @user_id::text,
 @jti::text, @refresh_token_hash::text,
 now() + (@refresh_expires_in::text)::interval,
 now() - interval '1 hour', now() - (@last_used_ago::text)::interval, now() - (@created_ago::text)::interval);

-- Inspect tab: the annotations an admin keeps for a remote server's tools.
-- One call per server; the arrays are aligned by position. The upsert keeps
-- a rerun of the local fixtures idempotent; the projects cascade clears the
-- rows on every reseed.
-- name: ServersUpsertToolMetadata :execrows
INSERT INTO mcp_server_tool_metadata
  (project_id, mcp_server_id, tool_name, title, read_only_hint,
   destructive_hint, idempotent_hint, open_world_hint)
SELECT @project_id::uuid, @mcp_server_id::uuid, unnest(@tool_names::text[]),
       unnest(@titles::text[]), unnest(@read_only_hints::boolean[]),
       unnest(@destructive_hints::boolean[]), unnest(@idempotent_hints::boolean[]),
       unnest(@open_world_hints::boolean[])
ON CONFLICT (mcp_server_id, tool_name) WHERE deleted IS FALSE
DO UPDATE SET title = EXCLUDED.title, read_only_hint = EXCLUDED.read_only_hint,
  destructive_hint = EXCLUDED.destructive_hint, idempotent_hint = EXCLUDED.idempotent_hint,
  open_world_hint = EXCLUDED.open_world_hint, updated_at = clock_timestamp();

-- A block on one tool of one server for a role: an organization role by
-- slug, or else the global role of that slug (Admin). Tool-scoped exclusions
-- match strictly, so the role still connects to the server and its other
-- tools. Custom role grants are cleared with the roles on every reseed; a
-- global role's block is cleared by id in the org phase. Inserts nothing when
-- no role of that slug exists (global roles may be absent on a fresh stack).
-- name: ServersInsertToolBlock :execrows
INSERT INTO principal_grants (id, organization_id, principal_urn, scope, selectors)
SELECT @id::uuid, @org_id::text, r.principal_urn, 'mcp:blocked_connect',
       jsonb_build_object('resource_kind', 'mcp',
         'resource_id', (@mcp_server_id::uuid)::text, 'tool', @tool::text)
FROM (
  SELECT COALESCE(
    (SELECT 'role:organization:' || o.id FROM organization_roles o
     WHERE o.organization_id = @org_id::text AND o.workos_slug = @role_slug::text
       AND o.deleted IS FALSE AND o.workos_deleted IS FALSE),
    (SELECT 'role:global:' || g.id FROM global_roles g
     WHERE g.workos_slug = @role_slug::text
       AND g.deleted IS FALSE AND g.workos_deleted IS FALSE LIMIT 1)) AS principal_urn
) r
WHERE r.principal_urn IS NOT NULL
ON CONFLICT DO NOTHING;

-- A third gateway, stored in Direct mode, so the gateway pages show all
-- three discovery modes (Acme Agent Gateway is Progressive, Python Code
-- Gateway Code Mode locally). Its own issuer, like every gateway.
-- name: ServersInsertDirectGatewayIssuer :exec
INSERT INTO user_session_issuers (id, project_id, organization_id, slug,
                                  authn_challenge_mode, session_duration,
                                  authorization_server_mode) VALUES
  (@id::uuid, @project_id::uuid, @org_id::text, 'engineering-direct-gateway',
   'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'endpoint');

-- name: ServersInsertDirectGateway :exec
INSERT INTO meta_mcp_servers (id, organization_id, project_id, name,
                              user_session_issuer_id, discovery_mode) VALUES
  (@id::uuid, @org_id::text, @project_id::uuid, 'Engineering Direct Gateway',
   @user_session_issuer_id::uuid, 'direct');

-- name: ServersInsertGatewayMember :exec
INSERT INTO meta_mcp_server_members (id, project_id, meta_mcp_server_id,
                                     mcp_server_id, sort_order) VALUES
  (@id::uuid, @project_id::uuid, @meta_id::uuid, @mcp_server_id::uuid, @sort_order::integer)
ON CONFLICT DO NOTHING;

-- Connection health (seed_04_connection_health.go): one MCP authentication
-- provider with five servers and a gateway, so the provider's Overview,
-- Connections and server tabs have a month of sign-ins to show.
-- name: ServersInsertHealthIssuer :exec
INSERT INTO user_session_issuers (id, project_id, organization_id, slug,
                                  authn_challenge_mode, session_duration,
                                  authorization_server_mode, created_at) VALUES
  (@id::uuid, @project_id::uuid, @org_id::text, 'acme-sso',
   'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'endpoint',
   now() - interval '45 days');

-- name: ServersInsertHealthServer :exec
WITH remote AS (
  INSERT INTO remote_mcp_servers (id, project_id, name, slug, transport_type, url, created_at)
  VALUES (@remote_id::uuid, @project_id::uuid, @name::text, @slug::text,
          'streamable-http', @url::text, now() - interval '45 days')
  RETURNING id
), server AS (
  INSERT INTO mcp_servers (id, project_id, name, slug, remote_mcp_server_id,
                           user_session_issuer_id, visibility, created_at)
  SELECT @server_id::uuid, @project_id::uuid, @name::text, @slug::text, remote.id,
         @issuer_id::uuid, 'private', now() - interval '45 days'
  FROM remote
  RETURNING id
)
INSERT INTO mcp_endpoints (id, project_id, meta_mcp_server_id, mcp_server_id, slug, created_at)
SELECT @endpoint_id::uuid, @project_id::uuid, NULL, server.id, @endpoint_slug::text,
       now() - interval '45 days'
FROM server;

-- name: ServersInsertHealthGateway :exec
WITH gateway AS (
  INSERT INTO meta_mcp_servers (id, organization_id, project_id, name,
                                user_session_issuer_id, created_at)
  VALUES (@id::uuid, @org_id::text, @project_id::uuid, 'Engineering Tools',
          @issuer_id::uuid, now() - interval '40 days')
  RETURNING id
)
INSERT INTO mcp_endpoints (id, project_id, meta_mcp_server_id, mcp_server_id, slug, created_at)
SELECT @endpoint_id::uuid, @project_id::uuid, gateway.id, NULL, @endpoint_slug::text,
       now() - interval '40 days'
FROM gateway;

-- name: ServersInsertHealthClient :exec
INSERT INTO user_session_clients
  (id, project_id, organization_id, user_session_issuer_id, client_id,
   client_name, redirect_uris, client_id_metadata_uri, client_id_issued_at,
   token_endpoint_auth_method)
VALUES (@id::uuid, @project_id::uuid, @org_id::text, @issuer_id::uuid, @client_id::text,
        @client_name::text, ARRAY[@redirect_uri::text],
        sqlc.narg(metadata_uri)::text, now() - interval '45 days', 'none');

-- One MCP sign-in of a person, ended or live, at explicit times.
-- name: ServersInsertHealthSession :exec
INSERT INTO user_sessions
  (id, project_id, organization_id, user_session_issuer_id, user_session_client_id,
   subject_urn, jti, refresh_token_hash, refresh_expires_at, expires_at,
   last_used_at, created_at, updated_at, deleted_at)
VALUES
  (@id::uuid, @project_id::uuid, @org_id::text, @issuer_id::uuid, @client_id::uuid,
   'user:' || @user_id::text, (@id::uuid)::text, 'demo-inert:' || (@id::uuid)::text,
   @refresh_expires_at::timestamptz, @expires_at::timestamptz,
   @last_used_at::timestamptz, @created_at::timestamptz,
   COALESCE(sqlc.narg(deleted_at)::timestamptz, @last_used_at::timestamptz),
   sqlc.narg(deleted_at)::timestamptz);

-- Support Tools: the Speakeasy-served version of the Customer Support server
-- that people also call directly (the Shadow MCP inventory seeds its URL).
-- It proxies the same URL, so the Shadow MCP page shows the two linked
-- automatically and direct calls are sent here. Reserved example hosts keep
-- it inert.
-- name: ServersInsertShadowOfficialRemoteMCPServer :exec
INSERT INTO remote_mcp_servers (id, project_id, name, slug, transport_type, url) VALUES
  (@id::uuid, @project_id::uuid, 'Support Tools', 'support-tools-official',
   'streamable-http', 'https://support-tools.example.com/mcp');

-- It has its own sign-in with no clients bound, so it owes no upstream
-- client associations; on the shared workforce sign-in it would owe one for
-- every client bound there.
-- name: ServersInsertShadowOfficialUserSessionIssuer :exec
INSERT INTO user_session_issuers (id, project_id, organization_id, slug,
                                  authn_challenge_mode, session_duration,
                                  authorization_server_mode) VALUES
  (@id::uuid, @project_id::uuid, @org_id::text, 'support-tools-official',
   'interactive', make_interval(secs => 14 * 24 * 60 * 60), 'endpoint');

-- name: ServersInsertShadowOfficialMCPServer :exec
INSERT INTO mcp_servers (id, project_id, name, slug,
                         remote_mcp_server_id, user_session_issuer_id,
                         visibility) VALUES
  (@id::uuid, @project_id::uuid, 'Support Tools', 'support-tools-official',
   @remote_id::uuid, @issuer_id::uuid, 'private');

-- name: ServersInsertShadowOfficialEndpoint :exec
INSERT INTO mcp_endpoints (id, project_id, mcp_server_id, custom_domain_id, slug) VALUES
  (@id::uuid, @project_id::uuid, @mcp_server_id::uuid, NULL, @slug::text);

-- Plugin content once every server exists (the "plugin servers" phase). The
-- app attaches a server to the project's Default plugin when it gets its
-- first endpoint; the seed inserts servers directly, so it attaches them
-- here. Publishable means the rule ServersInsertRoleServerMemberships uses
-- plus a live endpoint, which is what the app requires (Acme Wiki has none).
-- name: ServersInsertDefaultPluginServers :execrows
INSERT INTO plugin_servers (plugin_id, mcp_server_id, display_name)
SELECT p.id, s.id, s.name
FROM plugins p
CROSS JOIN mcp_servers s
WHERE p.organization_id = @org_id::text AND p.project_id = @project_id::uuid
  AND p.is_default AND NOT p.deleted
  AND s.project_id = @project_id::uuid AND NOT s.deleted
  AND (s.id IS DISTINCT FROM s.toolset_id OR s.id = @support_server_id::uuid)
  AND EXISTS (SELECT 1 FROM mcp_endpoints e
              WHERE e.mcp_server_id = s.id AND e.project_id = @project_id::uuid AND NOT e.deleted)
ON CONFLICT DO NOTHING;

-- Role plugins (the auto-created ones; Engineering Essentials stays curated)
-- also take the servers created after the "mcp servers" phase inserted their
-- first memberships: every publishable server for a role with wildcard
-- mcp:connect, and the servers a role is granted by id, minus any server the
-- role is blocked from connecting to. Existing memberships are left as they
-- are.
-- name: ServersFillRolePluginServers :execrows
INSERT INTO plugin_servers (plugin_id, mcp_server_id, display_name)
SELECT DISTINCT p.id, s.id, s.name
FROM plugins p
JOIN plugin_assignments a ON a.plugin_id = p.id AND a.organization_id = @org_id::text
JOIN organization_roles r ON a.principal_urn = 'role:organization:' || r.id
  AND r.organization_id = @org_id::text
JOIN principal_grants g ON g.organization_id = @org_id::text AND g.principal_urn = a.principal_urn
  AND g.scope = 'mcp:connect' AND g.selectors->>'resource_kind' = 'mcp'
JOIN mcp_servers s ON s.project_id = @project_id::uuid AND NOT s.deleted
  AND g.selectors->>'resource_id' IN ('*', s.id::text)
WHERE p.organization_id = @org_id::text AND p.project_id = @project_id::uuid
  AND p.auto_created AND NOT p.is_default AND NOT p.deleted
  AND (s.id IS DISTINCT FROM s.toolset_id OR s.id = @support_server_id::uuid)
  AND NOT EXISTS (SELECT 1 FROM principal_grants b
                  WHERE b.organization_id = @org_id::text AND b.principal_urn = a.principal_urn
                    AND b.scope = 'mcp:blocked_connect' AND b.selectors->>'resource_kind' = 'mcp'
                    AND b.selectors->>'resource_id' IN ('*', s.id::text))
  AND EXISTS (SELECT 1 FROM mcp_endpoints e
              WHERE e.mcp_server_id = s.id AND e.project_id = @project_id::uuid AND NOT e.deleted)
  AND NOT EXISTS (SELECT 1 FROM plugin_servers ps
                  WHERE ps.plugin_id = p.id AND ps.mcp_server_id = s.id AND NOT ps.deleted);
