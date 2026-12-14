-- Postflight asserts, second half (postgres.sql lines 3693-4302): identity,
-- connections, workloads, Slack, widgets, and sigint. Each query is one
-- count the Go code in seed_09_postflight_identity.go checks.

-- The seed never creates API keys: any row left here was minted by a demo
-- visitor and would grant programmatic access that survives the reseed.
-- name: PostflightIDAPIKeys :one
SELECT count(*) FROM api_keys WHERE organization_id = @org_id::text;

-- name: PostflightIDAgentGrants :one
SELECT count(*) FROM principal_grants
WHERE organization_id = @org_id::text AND principal_urn LIKE 'agent:%';

-- name: PostflightIDScopedAgentGrants :one
SELECT count(*) FROM principal_grants
WHERE organization_id = @org_id::text
  AND principal_urn IN (@agent_urn_1::text, @agent_urn_4::text)
  AND scope = 'mcp:connect'
  AND selectors = jsonb_build_object(
    'resource_kind', 'mcp',
    'resource_id', @mcp_server_id::text,
    'project_id', @project_id_text::text);

-- name: PostflightIDSessionAttachments :one
SELECT count(*)
FROM principal_remote_session_bindings b
JOIN agents a ON a.id = b.principal_id AND a.organization_id = b.organization_id
JOIN remote_sessions rs ON rs.id = b.remote_session_id
JOIN user_sessions us ON us.id = @user_session_id::uuid
WHERE b.organization_id = @org_id::text AND b.project_id = @project_id::uuid
  AND b.revoked_at IS NULL AND a.suspended_at IS NULL AND a.revoked_at IS NULL
  AND b.remote_session_id = ANY(@remote_session_ids::uuid[])
  AND b.remote_session_client_id = rs.remote_session_client_id
  AND b.user_session_issuer_id = us.user_session_issuer_id
  AND rs.subject_urn = b.attached_by_subject_id
  AND b.attached_by_subject_id = rs.subject_urn
  AND (rs.access_token_encrypted <> '' OR rs.access_token_org_encrypted <> '');

-- name: PostflightIDSessionBindings :one
SELECT count(*) FROM principal_remote_session_bindings
WHERE organization_id = @org_id::text;

-- name: PostflightIDUserOwnedUpstreamSessions :one
SELECT count(*) FROM remote_sessions
WHERE user_session_issuer_id IN
  (SELECT id FROM user_session_issuers WHERE project_id = @project_id::uuid);

-- The Example OAuth server's sign-ins. The live ones hold MCP fixture
-- tokens (fixture_servers.go); the expired ones keep the dummy token.
-- name: PostflightIDPerUserUpstreamSessions :one
SELECT count(*) FROM remote_sessions
WHERE remote_session_client_id = @remote_session_client_id::uuid
  AND deleted IS FALSE
  AND (access_token_encrypted <> '' OR access_token_org_encrypted <> '')
  AND (validation_status IS NULL
       OR validation_status IN ('valid', 'rejected_by_member', 'inactive', 'unknown'));

-- name: PostflightIDAgents :one
SELECT count(*) FROM agents WHERE organization_id = @org_id::text;

-- name: PostflightIDAgentSessions :one
SELECT count(*) FROM user_sessions
WHERE organization_id = @org_id::text AND subject_urn LIKE 'agent:%';

-- This External OAuth row drives the metadata recommendation. Keep its count
-- stable so a rerun cannot duplicate it or silently drop the demo surface.
-- name: PostflightIDExternalOAuthMetadata :one
SELECT count(*) FROM external_oauth_server_metadata
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- name: PostflightIDChainingIssuer :one
SELECT count(*) FROM remote_session_issuers
WHERE project_id = @project_id::uuid AND organization_id = @org_id::text
  AND id = @chaining_issuer::uuid
  AND metadata IS NULL AND metadata_fetched_at IS NULL AND deleted IS FALSE;

-- name: PostflightIDChainingClient :one
SELECT count(*) FROM remote_session_clients
WHERE project_id = @project_id::uuid AND id = @chaining_client::uuid
  AND remote_session_issuer_id = @chaining_issuer::uuid
  AND grant_types = ARRAY['urn:ietf:params:oauth:grant-type:jwt-bearer']
  AND client_secret_encrypted IS NULL AND client_secret_org_encrypted IS NULL
  AND deleted IS FALSE;

-- name: PostflightIDJamfIssuer :one
SELECT count(*) FROM remote_session_issuers
WHERE project_id = @project_id::uuid AND organization_id = @org_id::text
  AND id = @jamf_issuer::uuid
  AND token_endpoint IS NOT NULL AND token_endpoint <> ''
  AND authorization_endpoint IS NULL AND jwks_uri IS NULL
  AND metadata IS NULL AND metadata_fetched_at IS NULL AND deleted IS FALSE;

-- Exactly one self client in the tenant.
-- name: PostflightIDSelfClients :one
SELECT count(*) FROM remote_session_clients
WHERE (project_id = @project_id::uuid OR organization_id = @org_id::text)
  AND credential_owner = 'self' AND deleted IS FALSE;

-- It holds a secret. postflightEncryption checks that the transition state
-- can read it.
-- name: PostflightIDJamfSelfClient :one
SELECT count(*) FROM remote_session_clients
WHERE project_id = @project_id::uuid
  AND id = @jamf_client::uuid
  AND remote_session_issuer_id = @jamf_issuer::uuid
  AND credential_owner = 'self'
  AND token_endpoint_auth_method = 'client_secret_post'
  AND (client_secret_encrypted IS NOT NULL OR client_secret_org_encrypted IS NOT NULL)
  AND grant_types = ARRAY['client_credentials']
  AND deleted IS FALSE;

-- Nobody connects a self client, and no MCP server offers this one.
-- name: PostflightIDJamfClientOffers :one
SELECT count(*) FROM mcp_server_auth_clients offer
JOIN mcp_auth_clients client ON client.id = offer.auth_client_id AND client.organization_id = offer.organization_id
WHERE client.remote_session_client_id = @jamf_client::uuid
  AND offer.organization_id = @org_id::text AND offer.project_id = @project_id::uuid
  AND client.deleted IS FALSE AND offer.deleted IS FALSE;

-- name: PostflightIDJamfClientSessions :one
SELECT count(*) FROM remote_sessions
WHERE remote_session_client_id = @jamf_client::uuid;

-- name: PostflightIDJamfIssuerServers :one
SELECT count(*) FROM mcp_servers
WHERE project_id = @project_id::uuid
  AND remote_session_issuer_id = @jamf_issuer::uuid;

-- The registrations are the point of the Connections surfaces: one per
-- credential kind, plus the pre-column row. A rerun that dropped or
-- duplicated any of them would leave the badges telling a different story
-- than the one they were seeded to tell.
-- Two upstream MCP issuers, two independent gateway issuers, and one
-- Connections issuer.
-- name: PostflightIDProjectUserSessionIssuers :one
SELECT count(*) FROM user_session_issuers
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- name: PostflightIDOrgUserSessionIssuers :one
SELECT count(*) FROM user_session_issuers
WHERE organization_id = @org_id::text AND project_id IS NULL AND deleted IS FALSE;

-- The workforce issuer shows a shared authorization server.
-- name: PostflightIDWorkforceIssuer :one
SELECT count(*) FROM user_session_issuers
WHERE id = @workforce_issuer::uuid
  AND organization_id = @org_id::text
  AND authorization_server_mode = 'shared'
  AND deleted IS FALSE;

-- name: PostflightIDUserSessionClients :one
SELECT count(*) FROM user_session_clients
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- EMA: one ready binding, no cached credentials, and no saved provider
-- order. The workforce issuer accepts ID-JAGs from the fictional provider
-- without federating interactive sign-in through it.
-- name: PostflightIDWorkforceInboundEMATrust :one
SELECT count(*) FROM user_session_issuers
WHERE id = @workforce_issuer::uuid
  AND organization_id = @org_id::text
  AND trusted_remote_session_issuer_id = @ema_provider::uuid
  AND trusted_remote_session_client_id IS NULL;

-- name: PostflightIDReadyEMABindings :one
SELECT count(*) FROM remote_session_ema_bindings
WHERE organization_id = @org_id::text AND project_id = @project_id::uuid
  AND state = 'ready';

-- name: PostflightIDEMACredentials :one
SELECT count(*) FROM remote_session_ema_credentials
WHERE organization_id = @org_id::text;

-- name: PostflightIDTrustedIssuerSessions :one
SELECT count(*) FROM trusted_issuer_sessions
WHERE organization_id = @org_id::text;

-- name: PostflightIDSavedEMAProviders :one
SELECT count(*) FROM remote_session_ema_providers
WHERE organization_id = @org_id::text AND deleted IS FALSE;

-- The Example OAuth server's outbound session issuer, the identity chaining example, Jamf
-- Pro, Acme Wiki's authorization server, Linear and Notion.
-- name: PostflightIDProjectRemoteSessionIssuers :one
SELECT count(*) FROM remote_session_issuers
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- name: PostflightIDRemoteIdentityClients :one
SELECT count(*) FROM remote_session_clients
WHERE project_id = @project_id::uuid AND organization_id = @org_id::text
  AND client_id_issued_at IS NOT NULL AND deleted IS FALSE;

-- The Example OAuth server offers one personal registration, owned by its stamped provider.
-- name: PostflightIDLinearPersonalOffer :one
SELECT CASE WHEN bool_and(registration.remote_session_issuer_id = @linear_remote_issuer::uuid)
            THEN count(*) ELSE 0 END::bigint
FROM mcp_server_auth_clients AS offer
JOIN mcp_auth_clients AS auth_client
  ON auth_client.id = offer.auth_client_id
 AND auth_client.organization_id = offer.organization_id
JOIN remote_session_clients AS registration ON registration.id = auth_client.remote_session_client_id
WHERE offer.mcp_server_id = @linear_server::uuid
  AND offer.project_id = @project_id::uuid
  AND offer.organization_id = @org_id::text
  AND offer.deleted IS FALSE
  AND auth_client.deleted IS FALSE AND auth_client.enabled
  AND auth_client.client_type = 'remote_session'
  AND registration.deleted IS FALSE
  AND registration.credential_owner = 'subject';

-- name: PostflightIDLinearStampedServers :one
SELECT count(*) FROM mcp_servers
WHERE project_id = @project_id::uuid
  AND remote_session_issuer_id = @linear_remote_issuer::uuid;

-- The fixture servers phase moves it to the hosted fixture and pins both
-- of the fixture's scopes, so a new sign-in can read and write notes.
-- name: PostflightIDLinearProtectedResource :one
SELECT count(*) FROM remote_protected_resources
WHERE project_id = @project_id::uuid AND deleted IS FALSE
  AND resource_identifier = @resource::text
  AND scope_override = ARRAY['notes:read', 'notes:write'];

-- name: PostflightIDServerClientAssociations :one
SELECT count(*) FROM mcp_server_remote_session_clients
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- Check both the total and the expected credential/server/client tuples so
-- forty-one misassigned choices cannot satisfy postflight.
-- name: PostflightIDUpstreamClientChoices :one
WITH live AS (
  SELECT choice.*, EXISTS (
    SELECT 1 FROM mcp_server_auth_clients offer
    JOIN mcp_auth_clients client
      ON client.id = offer.auth_client_id
     AND client.organization_id = offer.organization_id
    JOIN remote_session_clients registration ON registration.id = client.remote_session_client_id AND registration.deleted IS FALSE
    JOIN remote_session_issuers issuer ON issuer.id = registration.remote_session_issuer_id AND issuer.deleted IS FALSE
    WHERE offer.mcp_server_id = choice.mcp_server_id
      AND offer.project_id = choice.project_id
      AND offer.organization_id = choice.organization_id
      AND offer.deleted IS FALSE
      AND client.id = choice.auth_client_id
      AND client.remote_session_client_id = choice.remote_session_client_id
      AND client.client_type IN ('remote_session', 'ema')
      AND client.deleted IS FALSE AND client.enabled
  ) AS personal_offer
  FROM upstream_client_selections choice
  WHERE choice.project_id = @project_id::uuid AND choice.deleted IS FALSE
    AND choice.credential_kind = 'user_session'
    AND NOT EXISTS (
      SELECT 1 FROM user_sessions s
      WHERE s.id = choice.credential_id AND s.project_id = choice.project_id
        AND s.user_session_issuer_id = @health_issuer_id::uuid
    )
)
SELECT count(*) FROM live
WHERE (SELECT count(*) FROM live) = 41
  AND credential_kind = 'user_session'
  AND (
    (credential_id = ANY(@linear_session_ids::uuid[])
     AND mcp_server_id = @linear_server_id::uuid
     AND remote_session_client_id = @linear_client_id::uuid
     AND no_auth IS FALSE
     AND personal_offer)
    OR
    (credential_id = ANY(@slack_session_ids::uuid[])
     AND mcp_server_id = @slack_server_id::uuid
     AND remote_session_client_id IS NULL
     AND auth_client_id = @slack_auth_client_id::uuid
     AND no_auth IS FALSE)
    OR
    (credential_id = ANY(@org_session_ids::uuid[])
     AND mcp_server_id = ANY(@org_no_auth_server_ids::uuid[])
     AND remote_session_client_id IS NULL
     AND client_attachment_scope IS NULL
     AND no_auth IS TRUE)
    OR
    (credential_id = ANY(@org_session_ids::uuid[])
     AND no_auth IS FALSE
     AND personal_offer)
  );

-- The connection health provider's held sign-ins each record no upstream
-- sign-in on every server of the provider.
-- name: PostflightIDHealthUpstreamClientChoices :one
SELECT count(*)
FROM upstream_client_selections u
JOIN user_sessions s ON s.id = u.credential_id AND s.project_id = u.project_id AND s.deleted IS FALSE
JOIN mcp_servers m ON m.id = u.mcp_server_id AND m.project_id = u.project_id
WHERE u.project_id = @project_id::uuid AND u.deleted IS FALSE
  AND u.credential_kind = 'user_session'
  AND s.user_session_issuer_id = @health_issuer_id::uuid
  AND m.user_session_issuer_id = @health_issuer_id::uuid
  AND u.no_auth AND u.remote_session_client_id IS NULL;

-- Count live choices outside the intended set: the Example OAuth server
-- through its main client, the Example Shared Credential server with no
-- upstream authentication, and the organization gateway's choices of each
-- server's associated client, each on a seeded session. Connection health
-- sign-ins may only choose no upstream sign-in on the provider's own servers.
-- name: PostflightIDMisassignedUpstreamClientChoices :one
SELECT count(*)
FROM upstream_client_selections u
WHERE u.project_id = @project_id::uuid AND u.deleted IS FALSE
  AND u.credential_kind = 'user_session'
  AND NOT (
    EXISTS (SELECT 1 FROM user_sessions hs
            JOIN mcp_servers hm ON hm.id = u.mcp_server_id AND hm.project_id = u.project_id
            WHERE hs.id = u.credential_id AND hs.deleted IS FALSE
              AND hs.user_session_issuer_id = @health_issuer_id::uuid
              AND hm.user_session_issuer_id = @health_issuer_id::uuid)
    AND u.no_auth AND u.remote_session_client_id IS NULL
  )
  AND NOT (
    EXISTS (SELECT 1 FROM user_sessions s WHERE s.id = u.credential_id AND s.deleted IS FALSE
            AND s.user_session_issuer_id IS DISTINCT FROM @health_issuer_id::uuid)
    AND (
      (u.mcp_server_id = @linear_server_id::uuid AND u.remote_session_client_id = @linear_client_id::uuid)
      OR (u.mcp_server_id = @slack_server_id::uuid AND u.auth_client_id = @slack_auth_client_id::uuid AND NOT u.no_auth)
      OR (u.credential_id = ANY(@org_session_ids::uuid[])
          AND u.mcp_server_id = ANY(@org_no_auth_server_ids::uuid[]) AND u.no_auth)
      OR (u.credential_id = ANY(@org_session_ids::uuid[]) AND NOT u.no_auth
          AND EXISTS (SELECT 1 FROM mcp_server_auth_clients offer
                      JOIN mcp_auth_clients client
                        ON client.id = offer.auth_client_id
                       AND client.organization_id = offer.organization_id
                      JOIN remote_session_clients registration ON registration.id = client.remote_session_client_id AND registration.deleted IS FALSE
                      JOIN remote_session_issuers issuer ON issuer.id = registration.remote_session_issuer_id AND issuer.deleted IS FALSE
                      WHERE offer.mcp_server_id = u.mcp_server_id
                        AND offer.project_id = u.project_id
                        AND offer.organization_id = u.organization_id
                        AND offer.deleted IS FALSE
                        AND client.id = u.auth_client_id
                        AND client.remote_session_client_id = u.remote_session_client_id
                        AND client.client_type IN ('remote_session', 'ema')
                        AND client.deleted IS FALSE AND client.enabled))
    )
  );

-- The headless app's one profile, choosing the shared token on the Example OAuth server,
-- which is still enabled and offered there.
-- name: PostflightIDIssuanceProfileChoices :one
SELECT count(*)
FROM upstream_client_selections u
JOIN issuance_selection_profiles p
  ON p.id = u.credential_id AND p.organization_id = u.organization_id
 AND p.deleted IS FALSE
JOIN mcp_auth_clients ac
  ON ac.id = u.auth_client_id AND ac.organization_id = u.organization_id
 AND ac.deleted IS FALSE AND ac.enabled
JOIN mcp_server_auth_clients l
  ON l.auth_client_id = ac.id AND l.mcp_server_id = u.mcp_server_id
 AND l.project_id = @project_id::uuid AND l.deleted IS FALSE
WHERE u.project_id = @project_id::uuid AND u.deleted IS FALSE
  AND u.credential_kind = 'issuance_profile'
  AND p.user_session_client_id = @client_id::uuid
  AND u.mcp_server_id = @linear_server_id::uuid
  AND u.auth_client_id = @auth_client_id::uuid;

-- The identity-bound assistant's person-backed and userless turns use the
-- shared token on the Example OAuth server, by an administrator's choice in each profile's
-- latest version, and the token is still enabled and offered there.
-- name: PostflightIDExecutionProfileChoices :one
SELECT count(*)
FROM upstream_client_selections u
JOIN execution_selection_profile_versions v
  ON v.id = u.credential_id
 AND v.version = (
   SELECT max(latest.version)
   FROM execution_selection_profile_versions latest
   WHERE latest.profile_id = v.profile_id
 )
JOIN execution_selection_profiles p
  ON p.id = v.profile_id AND p.deleted IS FALSE
JOIN mcp_auth_clients ac
  ON ac.id = u.auth_client_id AND ac.organization_id = u.organization_id
 AND ac.deleted IS FALSE AND ac.enabled
JOIN mcp_server_auth_clients l
  ON l.auth_client_id = ac.id AND l.mcp_server_id = u.mcp_server_id
 AND l.project_id = @project_id::uuid AND l.deleted IS FALSE
WHERE u.project_id = @project_id::uuid AND u.deleted IS FALSE
  AND u.credential_kind = 'execution_profile_version'
  AND u.source = 'admin'
  AND p.assistant_id = @assistant_id::uuid
  AND p.execution_context IN ('user_backed', 'userless')
  AND u.mcp_server_id = @linear_server_id::uuid
  AND u.auth_client_id = @auth_client_id::uuid;

-- name: PostflightIDServiceAccountHeaders :one
SELECT count(*)
FROM remote_mcp_server_headers header
JOIN remote_mcp_servers remote ON remote.id = header.remote_mcp_server_id
WHERE remote.project_id = @project_id::uuid AND header.deleted IS FALSE
  AND lower(header.name) = 'authorization' AND header.value IS NOT NULL;

-- Managed-agent credentials are a separate surface from ordinary MCP
-- connections, even though both fixtures belong to the same project.
-- name: PostflightIDProjectAgentSessions :one
SELECT count(*) FROM user_sessions
WHERE project_id = @project_id::uuid AND deleted IS FALSE
  AND subject_urn LIKE 'agent:%';

-- name: PostflightIDConnections :one
SELECT count(*) FROM user_sessions
WHERE project_id = @project_id::uuid AND deleted IS FALSE
  AND subject_urn NOT LIKE 'agent:%'
  AND subject_urn NOT LIKE 'workload:%';

-- Spread across servers, not pooled on one: the connections tab groups by
-- MCP server, and a single group makes that view look broken.
-- name: PostflightIDConnectionServers :one
SELECT count(DISTINCT user_session_issuer_id) FROM user_sessions
WHERE project_id = @project_id::uuid AND deleted IS FALSE
  AND subject_urn NOT LIKE 'agent:%'
  AND subject_urn NOT LIKE 'workload:%';

-- Everyone holds one. A person whose usage panels show a week of traffic
-- beside an empty connections tab reads as a broken join.
-- name: PostflightIDUsersWithoutConnection :one
SELECT count(*) FROM unnest(@user_ids::text[]) AS u(id)
WHERE NOT EXISTS (
  SELECT 1 FROM user_sessions s
  WHERE s.project_id = @project_id::uuid AND s.deleted IS FALSE
    AND s.subject_urn = 'user:' || u.id);

-- Every seeded connection hangs off a registration. One with none would be
-- filed under "Unknown client" and carry no credential reading at all.
-- name: PostflightIDUnregisteredConnections :one
SELECT count(*) FROM user_sessions
WHERE project_id = @project_id::uuid AND deleted IS FALSE AND user_session_client_id IS NULL
  AND subject_urn NOT LIKE 'agent:%'
  AND subject_urn NOT LIKE 'workload:%';

-- The legacy assistant stays without a dedicated agent.
-- name: PostflightIDAssistants :one
SELECT count(*) FROM assistants
WHERE organization_id = @org_id::text AND project_id = @project_id::uuid AND deleted IS FALSE;

-- name: PostflightIDTriggerInstances :one
SELECT count(*) FROM trigger_instances
WHERE organization_id = @org_id::text AND project_id = @project_id::uuid AND deleted IS FALSE;

-- name: PostflightIDAssistantAgentBindings :one
SELECT count(*) FROM assistant_agent_bindings
WHERE organization_id = @org_id::text AND project_id = @project_id::uuid;

-- name: PostflightIDAssistantThreads :one
SELECT count(*) FROM assistant_threads WHERE project_id = @project_id::uuid;

-- name: PostflightIDTriggerWorkloadBindings :one
SELECT count(*) FROM trigger_workload_bindings
WHERE organization_id = @org_id::text AND project_id = @project_id::uuid;

-- name: PostflightIDBoundAssistantRoot :one
SELECT count(*)
FROM trigger_workload_bindings t
JOIN assistant_agent_bindings b ON b.id = t.assistant_binding_id
JOIN assistants a ON a.id = b.assistant_id
JOIN agents ag ON ag.id = b.agent_id
JOIN trigger_instances r ON r.id = t.trigger_id
JOIN workload_issuers i ON i.id = t.workload_issuer_id
JOIN workload_identity_admissions adm ON adm.workload_issuer_id = i.id
  AND adm.organization_id = @org_id::text AND adm.project_id = @project_id::uuid
  AND adm.subject = t.subject AND adm.match_kind = 'exact' AND adm.deleted IS FALSE
JOIN workload_agent_assignments wa ON wa.workload_issuer_id = i.id
  AND wa.organization_id = @org_id::text AND wa.agent_id = ag.id
  AND wa.subject = t.subject AND wa.match_kind = 'exact' AND wa.deleted IS FALSE
WHERE t.organization_id = @org_id::text AND t.project_id = @project_id::uuid
  AND t.deleted IS FALSE AND b.deleted IS FALSE
  AND a.id = @assistant_id::uuid
  AND ag.project_id = @project_id::uuid AND ag.owner_user_id = @owner_user_id::text
  AND ag.suspended_at IS NULL AND ag.revoked_at IS NULL
  AND i.issuer = @issuer::text AND i.jwks_uri = @jwks_uri::text AND i.allow_wildcard_admission IS FALSE
  AND r.definition_slug = 'dashboard' AND r.target_kind = 'assistant' AND r.target_ref = a.id::text
  AND t.subject = 'assistant-trigger:' || r.id::text
  AND (SELECT count(*) FROM principal_grants g
    WHERE g.organization_id = @org_id::text AND g.principal_urn = 'agent:' || ag.id::text) = 5
  AND EXISTS (
    SELECT 1 FROM principal_grants g
    WHERE g.organization_id = @org_id::text
      AND g.principal_urn = 'agent:' || ag.id::text
      AND g.scope = 'mcp:connect'
      AND g.expires_at IS NULL
      AND g.selectors = jsonb_build_object(
        'resource_kind', 'mcp',
        'resource_id', @assistants_builtin_id::text,
        'project_id', @project_id::text
      )
  );

-- Workload sessions, and the trust configuration that labels them. A
-- workload whose issuer or assignment went missing would render as an
-- unnamed issuer with no agent, which is a real state but not the one seeded.
-- name: PostflightIDWorkloadIssuers :one
SELECT count(*) FROM workload_issuers
WHERE organization_id = @org_id::text AND deleted IS FALSE;

-- name: PostflightIDWorkloadAdmissions :one
SELECT count(*) FROM workload_identity_admissions
WHERE organization_id = @org_id::text AND deleted IS FALSE;

-- The seed writes these tables in raw SQL, so it never passes through
-- workloadidentity.ValidateSubjectRule the way the management API does. This
-- assert is that validation, applied to what was actually written, over both
-- tables that carry a subject rule: an admission decides whether a machine is
-- recognised at all, an assignment decides what it inherits, and the two have
-- to widen together. Anything wrong here reseeds daily into the demo
-- organization and reads as working configuration.
-- name: PostflightIDInvalidSubjectRules :one
WITH rules AS (
  SELECT 'admission' AS source, a.subject, a.match_kind, i.allow_wildcard_admission
  FROM workload_identity_admissions a
  JOIN workload_issuers i ON i.id = a.workload_issuer_id
  WHERE a.organization_id = @org_id::text AND a.deleted IS FALSE
  UNION ALL
  SELECT 'assignment', g.subject, g.match_kind, i.allow_wildcard_admission
  FROM workload_agent_assignments g
  JOIN workload_issuers i ON i.id = g.workload_issuer_id
  WHERE g.organization_id = @org_id::text AND g.deleted IS FALSE
)
SELECT count(*) AS stray,
  coalesce(string_agg(format('%s %L', source, subject), ', '), '')::text AS stray_detail
FROM rules
WHERE CASE match_kind
  -- A subject is otherwise opaque, so no character would be reserved. A "*"
  -- is refused anyway: no platform puts one in a sub, so its presence means
  -- the author wanted a wildcard and instead stored a literal matching
  -- nothing at all.
  WHEN 'exact' THEN subject LIKE '%*%'
    -- A wimse:// or spiffe:// subject needs a trust domain, no user
    -- information, port, query or fragment, and well-formed percent escapes.
    OR (subject ~* '^(wimse|spiffe):' AND (
      subject !~* '^(wimse|spiffe)://[^/?#@:]+(/[^?#]*)?$'
      OR subject ~ '%(?![0-9A-Fa-f]{2})'))
  WHEN 'wildcard' THEN
    -- Enforced on read, so clearing the issuer flag is a kill switch. A rule
    -- written under an issuer that forbids wildcards is already inert.
    allow_wildcard_admission IS FALSE
    -- The terminator is mandatory and is the only "*" permitted: everything
    -- before it is the stem, which has to be a non-empty prefix rather than
    -- "match anything".
    OR subject NOT LIKE '%*'
    OR left(subject, length(subject) - 1) = ''
    OR left(subject, length(subject) - 1) LIKE '%*%'
    -- Whitespace before the "*" is part of the stem, so the rule matches
    -- nothing while looking correct.
    OR right(left(subject, length(subject) - 1), 1) IN (' ', E'\t', E'\r', E'\n')
    -- The same identifier syntax, checked on the stem as far as it goes.
    OR (left(subject, length(subject) - 1) ~* '^(wimse|spiffe):' AND (
      left(subject, length(subject) - 1) !~* '^(wimse|spiffe)://[^/?#@:]+(/[^?#]*)?$'
      OR left(subject, length(subject) - 1) ~ '%(?![0-9A-Fa-f]{2})'))
  ELSE TRUE
END;

-- name: PostflightIDWorkloadAssignments :one
SELECT count(*) FROM workload_agent_assignments
WHERE organization_id = @org_id::text AND deleted IS FALSE;

-- An admission may not out-reach its issuer's tier: an organization-tier
-- admission has to name an organization-tier issuer. The management API refuses
-- the pairing and the admission lookup ignores it, so a seeded row in that shape
-- would be silently inert — the page would list it and no workload would match.
-- name: PostflightIDAdmissionsOutreachingIssuer :one
SELECT count(*)
FROM workload_identity_admissions a
JOIN workload_issuers i ON i.organization_id = a.organization_id AND i.id = a.workload_issuer_id
WHERE a.organization_id = @org_id::text AND a.deleted IS FALSE AND i.deleted IS FALSE
  AND i.project_id IS NOT NULL
  AND (a.project_id IS NULL OR a.project_id <> i.project_id);

-- A wildcard rule standing for a fleet is the headline of this fixture, so its
-- agent has to be one a workload can actually inherit. A suspended or revoked
-- agent resolves and is then denied, which reads as a broken feature.
-- name: PostflightIDWildcardAssignmentsToInactiveAgents :one
SELECT count(*)
FROM workload_agent_assignments g
JOIN agents ag ON ag.organization_id = g.organization_id AND ag.id = g.agent_id
WHERE g.organization_id = @org_id::text AND g.deleted IS FALSE
  AND g.match_kind = 'wildcard'
  AND (ag.suspended_at IS NOT NULL OR ag.revoked_at IS NOT NULL);

-- name: PostflightIDWorkloadSessions :one
SELECT count(*) FROM user_sessions
WHERE project_id = @project_id::uuid AND deleted IS FALSE
  AND subject_urn LIKE 'workload:%';

-- The Shadow AI status column is only worth looking at when it shows more
-- than one answer. Only a decided tool gets a row here — unreviewed IS the
-- absence of one — so the table stores just the two decided states, and
-- both have to survive the reseed with their full complement of rows.
-- name: PostflightIDApprovedAITools :one
SELECT count(*) FROM ai_scan_targets
WHERE organization_id = @org_id::text AND status = 'approved';

-- name: PostflightIDBlockedAITools :one
SELECT count(*) FROM ai_scan_targets
WHERE organization_id = @org_id::text AND status = 'blocked';

-- Anything else in the column would be a row the seed no longer means to
-- write: an undecided overlay row renders as unreviewed and is
-- indistinguishable on the page from a tool nobody has touched.
-- name: PostflightIDUndecidedAITools :one
SELECT count(*) FROM ai_scan_targets
WHERE organization_id = @org_id::text AND status NOT IN ('approved', 'blocked');

-- name: PostflightIDDirectoryRoleMappings :one
SELECT count(*) FROM directory_role_mappings
WHERE organization_id = @org_id::text AND deleted IS FALSE;

-- name: PostflightIDPendingDirectoryReviewItems :one
SELECT count(*) FROM directory_review_items
WHERE organization_id = @org_id::text AND state = 'pending';

-- name: PostflightIDDirectoryReviewEmailsEnabled :one
SELECT count(*) FROM directory_review_org_states
WHERE organization_id = @org_id::text AND emails_disabled_at IS NULL;

-- name: PostflightIDDeletedGroupMappings :one
SELECT count(*) FROM directory_role_mappings drm
JOIN directory_groups dg ON dg.id = drm.directory_group_id
  AND dg.organization_id = drm.organization_id
WHERE drm.organization_id = @org_id::text AND drm.deleted IS FALSE
  AND dg.workos_deleted IS TRUE;

-- name: PostflightIDInfraGroupMappedRoles :one
SELECT count(DISTINCT drm.role_urn) FROM directory_role_mappings drm
JOIN directory_groups dg ON dg.id = drm.directory_group_id
  AND dg.organization_id = drm.organization_id
WHERE drm.organization_id = @org_id::text AND drm.deleted IS FALSE
  AND dg.name = 'Infra'
  AND dg.deleted IS FALSE AND dg.workos_deleted IS FALSE;

-- name: PostflightIDGitHubCheckAccessGrants :one
SELECT count(*) FROM principal_grants
WHERE organization_id = @org_id::text
  AND id IN (@contractors_block::uuid, @direct_grant::uuid, @wildcard_grant::uuid);

-- name: PostflightIDSlackIdentityMappings :one
SELECT count(*) FROM slack_identity_mappings
WHERE organization_id = @org_id::text AND revoked_at IS NULL;

-- name: PostflightIDMessageParticipants :one
SELECT count(*) FROM chat_message_participants WHERE project_id = @project_id::uuid;

-- name: PostflightIDSlackDirectoryMemberships :one
SELECT count(*) FROM slack_directory_memberships WHERE organization_id = @org_id::text;

-- name: PostflightIDSlackDirectoryConnections :one
SELECT count(*) FROM slack_directory_connections WHERE organization_id = @org_id::text;

-- name: PostflightIDWidgets :one
SELECT count(*) FROM widgets WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- Sigint postflights preserve the complete authoring story: all modes,
-- ordered memberships, a shared catalog entry, and an incomplete draft.
-- name: PostflightIDSigintSignals :one
SELECT count(*) FROM sigint_custom_signals
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- name: PostflightIDSigintSensors :one
SELECT count(*) FROM sigint_sensors
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- name: PostflightIDSigintSensorModes :one
SELECT count(*) FROM sigint_sensors
WHERE project_id = @project_id::uuid AND deleted IS FALSE
  AND (id, mode) IN (
    (@service_areas::uuid, 'multi_label'),
    (@primary_service::uuid, 'exclusive'),
    (@impact::uuid, 'ordered_score'),
    (@draft_campaign::uuid, 'multi_label')
  );

-- name: PostflightIDSigintMemberships :one
SELECT count(*) FROM sigint_sensor_signals
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- name: PostflightIDSigintSignalMemberships :one
SELECT count(*)
FROM sigint_sensor_signals
WHERE project_id = @project_id::uuid AND deleted IS FALSE
  AND signal_id = @signal_id::uuid;

-- name: PostflightIDSigintSensorMemberships :one
SELECT count(*)
FROM sigint_sensor_signals
WHERE project_id = @project_id::uuid AND deleted IS FALSE
  AND sensor_id = @sensor_id::uuid;

-- name: PostflightIDSigintOrderedScore :one
SELECT count(*) FROM (
  SELECT array_agg(signal_id ORDER BY sort_order) AS signal_ids
  FROM sigint_sensor_signals
  WHERE project_id = @project_id::uuid AND deleted IS FALSE
    AND sensor_id = @impact::uuid
  HAVING array_agg(signal_id ORDER BY sort_order) = ARRAY[
    @signal_low::uuid,
    @signal_medium::uuid,
    @signal_high::uuid
  ]::uuid[]
) ordered_score;

-- name: PostflightIDSigintNonConsecutiveOrder :one
SELECT count(*) FROM (
  SELECT sort_order,
         row_number() OVER (
           PARTITION BY sensor_id ORDER BY sort_order, id
         ) - 1 AS expected_order
  FROM sigint_sensor_signals
  WHERE project_id = @project_id::uuid AND deleted IS FALSE
) memberships
WHERE sort_order <> expected_order;

-- name: PostflightIDSigintDanglingMemberships :one
SELECT count(*)
FROM sigint_sensor_signals ss
LEFT JOIN sigint_sensors s
  ON s.project_id = ss.project_id AND s.id = ss.sensor_id
LEFT JOIN sigint_custom_signals cs
  ON cs.project_id = ss.project_id AND cs.id = ss.signal_id
WHERE ss.project_id = @project_id::uuid AND ss.deleted IS FALSE
  AND (s.id IS NULL OR s.deleted IS TRUE
    OR cs.id IS NULL OR cs.deleted IS TRUE);

-- name: PostflightIDGatewayIssuers :one
SELECT count(DISTINCT user_session_issuer_id)::bigint
FROM meta_mcp_servers
WHERE project_id = @project_id::uuid AND deleted IS FALSE;

-- Only the dedicated workload and its owner may receive inference grants.
-- name: PostflightIDInferenceGrants :one
SELECT count(*) FROM principal_grants
WHERE organization_id = @org_id::text AND scope = 'inference:execute';

-- Verify admission, assignment, active agent and both explicit grant ceilings
-- together, rather than accepting unrelated rows that happen to meet counts.
-- name: PostflightIDInferenceWorkload :one
SELECT count(*)
FROM workload_issuers i
JOIN workload_identity_admissions a
  ON a.organization_id = i.organization_id AND a.workload_issuer_id = i.id
JOIN workload_agent_assignments w
  ON w.organization_id = a.organization_id AND w.workload_issuer_id = a.workload_issuer_id
  AND w.subject = a.subject AND w.match_kind = a.match_kind
JOIN agents ag ON ag.organization_id = w.organization_id AND ag.id = w.agent_id
JOIN principal_grants agent_grant
  ON agent_grant.organization_id = ag.organization_id AND agent_grant.principal_urn = 'agent:' || ag.id::text
JOIN principal_grants owner_grant
  ON owner_grant.organization_id = ag.organization_id AND owner_grant.principal_urn = 'user:' || ag.owner_user_id
WHERE i.organization_id = @org_id::text AND i.id = @issuer_id::uuid
  AND i.deleted IS FALSE AND i.project_id IS NULL
  AND i.issuer = 'https://inference.example.com'
  AND i.jwks_uri = 'https://inference.example.com/.well-known/jwks.json'
  AND i.allow_wildcard_admission IS FALSE
  AND a.deleted IS FALSE AND a.project_id = @project_id::uuid
  AND a.subject = 'service:acme:summary-worker' AND a.match_kind = 'exact'
  AND w.deleted IS FALSE AND ag.id = @agent_id::uuid
  AND ag.project_id = @project_id::uuid AND ag.suspended_at IS NULL AND ag.revoked_at IS NULL
  AND agent_grant.scope = 'inference:execute' AND owner_grant.scope = agent_grant.scope
  AND agent_grant.selectors = jsonb_build_object(
    'resource_kind', 'inference', 'resource_id', '*', 'project_id', ag.project_id::text)
  AND owner_grant.selectors = agent_grant.selectors;

-- name: PostflightIDSlackbotSession :one
SELECT count(*) FROM assistant_threads t
JOIN chats c ON c.id = t.chat_id AND c.project_id = t.project_id
WHERE t.project_id = @project_id::uuid
  AND t.source_kind = 'speakeasy_slack'
  AND t.deleted IS FALSE
  AND c.deleted IS FALSE
  AND c.session_surface = 'speakeasy-slack';
-- name: PostflightIDLinkedAITools :one
SELECT count(*) FROM ai_scan_targets t
JOIN ai_products p ON p.id = t.ai_product_id
WHERE t.organization_id = @org_id::text AND t.ai_product_id = t.id
  AND t.id IN ('claude-code', 'codex', 'hermes-agent', 'zed', 'goose');
