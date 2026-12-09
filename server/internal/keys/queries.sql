-- name: CreateAPIKey :one
INSERT INTO api_keys (
    organization_id
  , project_id
  , created_by_user_id
  , name
  , key_prefix
  , key_hash
  , scopes
) VALUES (
    @organization_id
  , @project_id
  , @created_by_user_id
  , @name
  , @key_prefix
  , @key_hash
  , @scopes::text[]
)
RETURNING *;

-- name: CreateAgentAPIKey :one
INSERT INTO api_keys (
    organization_id
  , project_id
  , created_by_user_id
  , name
  , key_prefix
  , key_hash
  , scopes
  , subject_urn
  , delegated_grants
  , delegated_grants_version
  , expires_at
) VALUES (
    @organization_id
  , NULL
  , @created_by_user_id
  , @name
  , @key_prefix
  , @key_hash
  , ARRAY[]::text[]
  , @subject_urn
  , @delegated_grants::jsonb
  , @delegated_grants_version
  , @expires_at
)
RETURNING *;

-- name: GetAPIKeyByKeyHash :one
-- expires_at is enforced here rather than in Go so every credential shape --
-- agent principal keys and scoped keys given a grace expiry by a rotation --
-- stops authenticating at the same moment.
SELECT api_keys.*, users.email,
       EXISTS (SELECT 1 FROM assistant_inference_credentials c
               WHERE c.api_key_id = api_keys.id AND c.project_id = api_keys.project_id) AS superseded_kit_credential
FROM api_keys
JOIN users ON users.id = api_keys.created_by_user_id
WHERE key_hash = @key_hash
  AND deleted IS FALSE
  AND (expires_at IS NULL OR expires_at > clock_timestamp());

-- name: GetInactiveAPIKeyStateByKeyHash :one
-- Runs only after GetAPIKeyByKeyHash finds no live key, so a caller holding a
-- revoked or expired key gets a clear error instead of "not found". It never
-- authenticates anything.
SELECT deleted
     , (expires_at IS NOT NULL AND expires_at <= clock_timestamp())::boolean AS expired
FROM api_keys
WHERE key_hash = @key_hash;

-- name: GetIdleRevokedAPIKeyByKeyHash :one
-- When a key fails to authenticate, tells whether the idle API key revocation
-- job revoked it, so the error can say why and what to do. Only someone
-- holding the key can match its hash, so this tells them nothing about any
-- other key. The api_keys row has no reason column; the job's audit entry is
-- the record of why.
SELECT k.deleted_at
FROM api_keys k
WHERE k.key_hash = @key_hash
  AND k.deleted IS TRUE
  AND EXISTS (
    SELECT 1
    FROM audit_logs a
    WHERE a.organization_id = k.organization_id
      AND a.subject_type = 'api_key'
      AND a.subject_id = k.id::text
      AND a.action = 'api_key:revoke'
      AND a.actor_type = 'system'
      AND a.actor_id = @revoker::text
  );

-- name: GetActivePrincipalAPIKeyForAdmission :one
SELECT id
FROM api_keys
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
  AND cardinality(scopes) = 0
  AND subject_urn = @subject_urn
  AND created_by_user_id = @authorizer_user_id
  AND delegated_grants = @delegated_grants::jsonb
  AND delegated_grants_version = @delegated_grants_version
  AND expires_at > statement_timestamp()
  AND expires_at > created_at
  AND expires_at <= created_at + INTERVAL '365 days';

-- name: GetActiveLegacyAPIKeyForAdmission :one
-- A legacy key is admitted as its own principal only while its live row is in
-- the tenant, unrevoked and unexpired; agent keys keep their own admission.
SELECT id, project_id, scopes
FROM api_keys
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
  AND subject_urn IS NULL
  AND (expires_at IS NULL OR expires_at > clock_timestamp());

-- name: GetChatSessionAuthority :one
-- Always return one decision, including when tenant, project, or key is missing.
-- Materialize the clock so expiry and the caller's cache bound share one instant.
WITH observed AS MATERIALIZED (
    SELECT clock_timestamp()::timestamptz AS observed_at
)
SELECT COALESCE(
    organization_metadata.id IS NOT NULL
    AND organization_metadata.disabled_at IS NULL
    AND projects.id IS NOT NULL
    AND projects.organization_id = @organization_id::text
    AND projects.deleted IS FALSE
    AND (NOT @has_api_key::boolean OR (
        organization_metadata.whitelisted IS TRUE
        AND api_keys.id IS NOT NULL
        AND api_keys.organization_id = @organization_id::text
        AND api_keys.deleted IS FALSE
        AND api_keys.subject_urn IS NULL
        AND (api_keys.expires_at IS NULL OR api_keys.expires_at > observed.observed_at)
        AND (api_keys.project_id IS NULL OR api_keys.project_id = @project_id::uuid)
        AND api_keys.scopes && ARRAY['chat', 'producer']::text[]
    )),
    FALSE
)::boolean AS allowed,
api_keys.expires_at::timestamptz AS key_expires_at,
observed.observed_at::timestamptz AS observed_at
FROM observed
LEFT JOIN organization_metadata ON organization_metadata.id = @organization_id::text
LEFT JOIN projects ON projects.id = @project_id::uuid
LEFT JOIN api_keys ON @has_api_key::boolean AND api_keys.id = @api_key_id::uuid;

-- name: CurrentDatabaseTime :one
-- The database clock, used as the cutoff a credential rotation retires keys
-- against so the comparison shares a clock with api_keys.created_at.
SELECT clock_timestamp()::timestamptz;

-- Plugin distribution mints hooks keys as plugins-hooks-<timestamp>-<token>
-- (publish) or plugins-hooks-download-<timestamp>-<token> (ZIP download). The
-- two retirement statements below select that set the same way:
--
--   * the name matches the generated shape auth.IsOrgWidePluginHooksAPIKey
--     parses, and its six-character token marker agrees with the stored
--     key_prefix, so provenance is proven from the minting material rather than
--     from a name a user could once have typed;
--   * the key was created before the rotation began, which retires every
--     pre-rotation credential while leaving any replacement minted by an
--     overlapping rotation alone -- two concurrent rotations can race for
--     "newest key", but neither can revoke the other's replacement and neither
--     can leave a pre-rotation credential valid;
--   * the replacement of THIS rotation is excluded by hash as well, so the key
--     just handed to the caller cannot be swept up by its own statement.

-- name: RevokePluginHooksAPIKeysByProject :many
UPDATE api_keys
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE
  AND key_hash <> @replacement_key_hash
  AND created_at < @retire_keys_created_before
  AND scopes @> ARRAY['hooks']::text[]
  AND name ~ '^plugins-hooks-(download-)?[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$'
  AND right(key_prefix, 5) = left(substring(name from '[0-9a-f]{6}$'), 5)
RETURNING id, organization_id, project_id, name, key_prefix, scopes, expires_at;

-- name: ExpirePluginHooksAPIKeysByProject :many
-- LEAST keeps the earliest deadline: an already-expired key is excluded
-- outright, and a key already inside a grace window keeps that window rather
-- than having it extended, so repeated rotations cannot keep one credential
-- alive indefinitely.
UPDATE api_keys
SET expires_at = LEAST(COALESCE(expires_at, @expires_at), @expires_at)
  , updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE
  AND key_hash <> @replacement_key_hash
  AND created_at < @retire_keys_created_before
  AND (expires_at IS NULL OR expires_at > clock_timestamp())
  AND scopes @> ARRAY['hooks']::text[]
  AND name ~ '^plugins-hooks-(download-)?[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$'
  AND right(key_prefix, 5) = left(substring(name from '[0-9a-f]{6}$'), 5)
-- The returned expires_at is the deadline LEAST settled on, which for a key
-- already inside a shorter window is earlier than the one this rotation asked
-- for. Callers must report these rather than their own requested deadline.
RETURNING id, organization_id, project_id, name, key_prefix, scopes, expires_at;

-- name: LockMemberClaudeWebHooksAPIKeys :exec
-- First statement of the mint-and-revoke transaction: serializes a member's
-- Claude web key downloads so each revoke sees every earlier committed key,
-- and racing downloads cannot both stay live.
SELECT pg_advisory_xact_lock(hashtextextended('claude-web-hooks:' || @organization_id::text || ':' || @created_by_user_id::text, 0));

-- name: RevokeMemberClaudeWebHooksAPIKeys :many
-- Retires a member's earlier Claude web observability keys once a newer one is
-- minted, so repeated downloads leave one live key per member. Callers hold
-- LockMemberClaudeWebHooksAPIKeys, so downloads for one member run one at a
-- time. The key_prefix check proves a key was minted by this flow, as the
-- project rotation queries do, so a user-chosen name is never revoked.
UPDATE api_keys
SET deleted_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND created_by_user_id = @created_by_user_id
  AND deleted IS FALSE
  AND key_hash <> @replacement_key_hash
  AND created_at < @replacement_created_at
  AND scopes @> ARRAY['hooks']::text[]
  AND name ~ '^plugins-claude-web-hooks-[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$'
  AND right(key_prefix, 5) = left(substring(name from '[0-9a-f]{6}$'), 5)
RETURNING id, project_id, name;

-- name: RevokeStalePluginAPIKeys :many
-- Revokes plugin-minted keys nobody needs any more: plugins-hooks-* and
-- plugins-mcp-* (publish) and plugins-hooks-download-* (ZIP download). Claude
-- web keys are left alone because each member already keeps only one. Provenance
-- is proven the same way as the rotation queries above. A key is kept while any
-- of these holds:
--
--   * it was created within the retention window;
--   * it was created within the retention window up to and including the
--     project's latest publish, so the current plugin generation keeps working
--     however long ago it shipped. Revoked publish keys still count as
--     publishes; a download minted after the latest publish gets no extra time;
--   * it was used within the retention window.
WITH plugin_keys AS (
  SELECT id, project_id, name, created_at, last_accessed_at, deleted
  FROM api_keys
  WHERE name ~ '^plugins-(mcp|hooks|hooks-download)-[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$'
    AND right(key_prefix, 5) = left(substring(name from '[0-9a-f]{6}$'), 5)
),
last_publish AS (
  SELECT project_id, max(created_at) AS published_at
  FROM plugin_keys
  WHERE project_id IS NOT NULL
    AND name ~ '^plugins-(mcp|hooks)-[0-9]{8}-'
  GROUP BY project_id
),
stale AS (
  SELECT k.id
  FROM plugin_keys k
  LEFT JOIN last_publish lp ON lp.project_id = k.project_id
  WHERE k.deleted IS FALSE
    AND k.created_at < clock_timestamp() - (sqlc.arg(retention_days)::int * interval '1 day')
    AND (
      lp.published_at IS NULL
      OR k.created_at < lp.published_at - (sqlc.arg(retention_days)::int * interval '1 day')
      OR k.created_at > lp.published_at
    )
    AND (k.last_accessed_at IS NULL OR k.last_accessed_at < clock_timestamp() - (sqlc.arg(retention_days)::int * interval '1 day'))
  ORDER BY k.created_at
  LIMIT sqlc.arg(batch_size)
)
UPDATE api_keys
SET deleted_at = clock_timestamp()
  , updated_at = clock_timestamp()
WHERE id IN (SELECT id FROM stale)
  AND deleted IS FALSE
  -- Rechecked here so a use recorded while this statement waited on the row
  -- still spares the key.
  AND (last_accessed_at IS NULL OR last_accessed_at < clock_timestamp() - (sqlc.arg(retention_days)::int * interval '1 day'))
RETURNING id, organization_id, project_id, name, scopes;

-- name: ListAPIKeysByOrganization :many
-- Deliberately does NOT join users the way GetAPIKeyByKeyHash does. A key
-- whose created_by_user_id is not a users.id is unusable (auth's join drops
-- it), but hiding it here would leave the owner with an invisible row they
-- cannot inspect or delete. RepairOrphanedAPIKeyCreators repoints those rows
-- instead; the durable guarantee belongs on a foreign key, not on this SELECT.
SELECT api_keys.*
FROM api_keys
WHERE api_keys.organization_id = @organization_id
  AND api_keys.deleted IS FALSE
  AND api_keys.subject_urn IS NULL
  AND NOT EXISTS (
    SELECT 1
    FROM litellm_instances li
    WHERE li.organization_id = api_keys.organization_id
      AND li.project_id = api_keys.project_id
      AND li.api_key_id = api_keys.id
      AND li.deleted IS FALSE
  )
ORDER BY api_keys.created_at DESC;

-- name: ListAPIKeysByOrganizationPage :many
-- The keys.list page read: the same rows as ListAPIKeysByOrganization (and,
-- like it, deliberately not joined to users), walked newest first by keyset.
-- The page starts after (cursor_created_at, cursor_id). The first page passes
-- 'infinity' and the largest UUID, so the comparison is always present and
-- api_keys_organization_id_created_at_id_idx serves every page. A NULL
-- page_limit means LIMIT ALL; a NULL name_pattern matches every name. Every
-- other filter is likewise off when NULL (or FALSE for the two flags).
-- last_used_after and last_used_before bound last_accessed_at, so neither
-- matches a key that was never used; never_used matches only those.
SELECT api_keys.*
FROM api_keys
WHERE api_keys.organization_id = @organization_id
  AND api_keys.deleted IS FALSE
  AND api_keys.subject_urn IS NULL
  AND (api_keys.created_at, api_keys.id) < (@cursor_created_at::timestamptz, @cursor_id::uuid)
  AND (sqlc.narg(name_pattern)::text IS NULL OR api_keys.name ILIKE sqlc.narg(name_pattern)::text ESCAPE '\')
  AND (sqlc.narg(bound_project_id)::uuid IS NULL OR api_keys.project_id = sqlc.narg(bound_project_id)::uuid)
  AND (@organization_wide::boolean IS FALSE OR api_keys.project_id IS NULL)
  AND (sqlc.narg(scope)::text IS NULL OR sqlc.narg(scope)::text = ANY (api_keys.scopes))
  AND (@never_used::boolean IS FALSE OR api_keys.last_accessed_at IS NULL)
  AND (sqlc.narg(last_used_after)::timestamptz IS NULL OR api_keys.last_accessed_at >= sqlc.narg(last_used_after)::timestamptz)
  AND (sqlc.narg(last_used_before)::timestamptz IS NULL OR api_keys.last_accessed_at < sqlc.narg(last_used_before)::timestamptz)
  AND NOT EXISTS (
    SELECT 1
    FROM litellm_instances li
    WHERE li.organization_id = api_keys.organization_id
      AND li.project_id = api_keys.project_id
      AND li.api_key_id = api_keys.id
      AND li.deleted IS FALSE
  )
ORDER BY api_keys.created_at DESC, api_keys.id DESC
LIMIT sqlc.narg(page_limit)::int;

-- name: RepairOrphanedAPIKeyCreators :execrows
-- Points API keys whose created_by_user_id is not a users.id (including the
-- 'system' placeholder minted by the plugin rollout sweep) at the oldest
-- connected member of their organization. GetAPIKeyByKeyHash JOINs users on
-- that column, so these keys authenticate as 401 until this rewrite. This is
-- a deliberate cross-tenant repair — unlike tenant-scoped queries it is not
-- constrained to a project_id.
UPDATE api_keys k
SET
  created_by_user_id = member.user_id,
  updated_at = clock_timestamp()
FROM (
  SELECT DISTINCT ON (our.organization_id)
    our.organization_id,
    our.user_id
  FROM organization_user_relationships our
  JOIN users u ON u.id = our.user_id
  WHERE our.deleted IS FALSE
    AND our.user_id IS NOT NULL
    AND u.deleted_at IS NULL
  ORDER BY our.organization_id, our.created_at ASC, our.user_id ASC
) member
WHERE k.organization_id = member.organization_id
  AND k.deleted IS FALSE
  AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id = k.created_by_user_id);

-- name: ListAgentAPIKeys :many
SELECT *
FROM api_keys
WHERE organization_id = @organization_id
  AND subject_urn = @subject_urn
  AND deleted IS FALSE
ORDER BY created_at DESC;

-- name: GetAPIKeyByID :one
SELECT *
FROM api_keys
WHERE id = @id
  AND organization_id = @organization_id;

-- name: GetAPIKeyByIDForUpdate :one
SELECT *
FROM api_keys
WHERE id = @id
  AND organization_id = @organization_id
FOR UPDATE;

-- name: TouchAPIKeyUpdatedAt :one
UPDATE api_keys
SET updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
RETURNING updated_at;

-- name: IsAPIKeyManagedByActiveLiteLLMInstance :one
SELECT EXISTS (
  SELECT 1
  FROM litellm_instances li
  JOIN api_keys ak
    ON ak.organization_id = li.organization_id
   AND ak.project_id = li.project_id
   AND ak.id = li.api_key_id
  WHERE ak.id = @id
    AND ak.organization_id = @organization_id
    AND ak.deleted IS FALSE
    AND li.deleted IS FALSE
);

-- name: DeleteAPIKey :one
UPDATE api_keys
SET deleted_at = NOW()
WHERE id = @id
  AND organization_id = @organization_id
  AND subject_urn IS NULL
  AND deleted IS FALSE
RETURNING id, organization_id, project_id, name, scopes;

-- name: DeleteAgentAPIKey :one
UPDATE api_keys
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND subject_urn = @subject_urn
  AND deleted IS FALSE
RETURNING *;

-- name: ExtendAgentAPIKeyDelegatedGrants :one
-- Matches the policy the caller read, so a concurrent change to the same key
-- is never overwritten with a policy built from the older one.
UPDATE api_keys
SET delegated_grants = @delegated_grants::jsonb,
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND subject_urn = @subject_urn
  AND created_by_user_id = @created_by_user_id
  AND delegated_grants = @previous_delegated_grants::jsonb
  AND deleted IS FALSE
  AND expires_at > clock_timestamp()
RETURNING *;

-- name: DeleteAPIKeyByProject :one
UPDATE api_keys
SET deleted_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS FALSE
RETURNING id, organization_id, project_id, name, key_prefix, scopes;

-- name: UpdateAPIKeyLastAccessedAt :exec
UPDATE api_keys
SET last_accessed_at = clock_timestamp()
WHERE id = @id
  AND deleted IS FALSE
  -- This check reduces writes to the database to at most once per minute per
  -- key as a way to mitigate excessive write spikes.
  AND (last_accessed_at IS NULL OR last_accessed_at < clock_timestamp() - interval '1 minute');

-- name: CountLiveAuthClientsInOrganization :one
SELECT COUNT(*)
FROM mcp_auth_clients
WHERE organization_id = @organization_id
  AND id = ANY(@ids::uuid[])
  AND deleted IS FALSE;

-- name: StaffListAPIKeysForRevocation :many
-- Describes the live keys a staff revocation target matches. Callers set
-- exactly one of the four target filters; the project and organization filters
-- each take one or more IDs. It takes no locks, so a preview
-- never holds up authentication's usage writes; the revoke path first locks
-- with StaffLockAPIKeysForRevocation and then passes those IDs as key_ids.
SELECT k.id
     , k.organization_id
     , k.project_id
     , k.name
     , k.key_prefix
     , k.scopes
     , k.subject_urn
     , k.created_at
     , k.last_accessed_at
     , k.expires_at
     , u.email AS created_by_email
     , p.name AS project_name
     , p.slug AS project_slug
     , li.name AS litellm_instance_name
FROM api_keys k
LEFT JOIN users u ON u.id = k.created_by_user_id
LEFT JOIN projects p ON p.id = k.project_id
-- Revoking a managed key retires its instance, so the preview names it.
LEFT JOIN litellm_instances li ON li.api_key_id = k.id AND li.deleted IS FALSE
WHERE k.deleted IS FALSE
  -- Live means what authentication admits: an expired key no longer
  -- authenticates, so it neither counts toward the cap nor needs revoking.
  -- Keys passed as key_ids were already locked by StaffRevokeAPIKeysTx, which
  -- checks their expires_at against one cutoff taken after locking, so every
  -- locked key is described whether or not it has expired since.
  AND (sqlc.narg(key_ids)::uuid[] IS NOT NULL OR k.expires_at IS NULL OR k.expires_at > clock_timestamp())
  AND (sqlc.narg(key_id)::uuid IS NULL OR k.id = sqlc.narg(key_id)::uuid)
  AND (sqlc.narg(key_hash)::text IS NULL OR k.key_hash = sqlc.narg(key_hash)::text)
  AND (sqlc.narg(project_ids)::uuid[] IS NULL OR k.project_id = ANY(sqlc.narg(project_ids)::uuid[]))
  AND (sqlc.narg(organization_ids)::text[] IS NULL OR k.organization_id = ANY(sqlc.narg(organization_ids)::text[]))
  AND (sqlc.narg(key_ids)::uuid[] IS NULL OR k.id = ANY(sqlc.narg(key_ids)::uuid[]))
ORDER BY k.organization_id, k.project_id NULLS FIRST, k.created_at
LIMIT @row_limit;

-- name: StaffLockAPIKeysForRevocation :many
-- Locks the selected keys (key_ids) that are still live and still match a staff
-- revocation target, with the same target filters as
-- StaffListAPIKeysForRevocation, so the check that every selected key is
-- revocable and the revocation see a set no concurrent change can move.
SELECT k.id
FROM api_keys k
WHERE k.deleted IS FALSE
  AND (k.expires_at IS NULL OR k.expires_at > clock_timestamp())
  AND (sqlc.narg(key_id)::uuid IS NULL OR k.id = sqlc.narg(key_id)::uuid)
  AND (sqlc.narg(key_hash)::text IS NULL OR k.key_hash = sqlc.narg(key_hash)::text)
  AND (sqlc.narg(project_ids)::uuid[] IS NULL OR k.project_id = ANY(sqlc.narg(project_ids)::uuid[]))
  AND (sqlc.narg(organization_ids)::text[] IS NULL OR k.organization_id = ANY(sqlc.narg(organization_ids)::text[]))
  AND k.id = ANY(@key_ids::uuid[])
ORDER BY k.id
FOR UPDATE OF k;

-- name: StaffRevokeAPIKeys :many
-- Soft-deletes the exact keys a staff revocation locked. Every key shape is
-- included (legacy, agent and LiteLLM-managed): staff revocation is the
-- incident control, so nothing it names keeps authenticating.
UPDATE api_keys
SET deleted_at = clock_timestamp()
  , updated_at = clock_timestamp()
WHERE id = ANY(@ids::uuid[])
  AND deleted IS FALSE
RETURNING *;

-- name: GetRevokedAPIKeyByProject :one
-- A project key that is already revoked, so a lifecycle owner (a LiteLLM
-- instance) can still rotate or retire after staff revoked its key directly.
SELECT id, organization_id, project_id, name, key_prefix, scopes
FROM api_keys
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND deleted IS TRUE;

-- name: RevokeLeakedAPIKeys :many
-- Soft-deletes the live keys whose hash is in key_hashes. A secret scanner
-- found each of them in public, so they are revoked whatever they are: legacy
-- or agent key, plugin key, or a key a LiteLLM instance manages. Keys already
-- revoked or expired are left alone, so a repeated alert changes nothing.
-- key_hash is unique and indexed, so this is one indexed lookup per hash.
UPDATE api_keys k
SET deleted_at = clock_timestamp()
  , updated_at = clock_timestamp()
WHERE k.key_hash = ANY(@key_hashes::text[])
  AND k.deleted IS FALSE
  AND (k.expires_at IS NULL OR k.expires_at > clock_timestamp())
RETURNING k.*;

-- name: GetLeakedAPIKeyEmailDetails :one
-- What the leaked-key email needs about one key, read after it was revoked,
-- so revoked keys are included. creator_email is set only while the key's
-- creator is still an active member of the key's organization.
SELECT
  k.id,
  k.name,
  k.key_prefix,
  o.name AS organization_name,
  o.slug AS organization_slug,
  o.default_host,
  COALESCE(creator.email, '')::text AS creator_email
FROM api_keys k
JOIN organization_metadata o ON o.id = k.organization_id
LEFT JOIN LATERAL (
  SELECT u.email
  FROM users u
  JOIN organization_user_relationships our
    ON our.user_id = u.id
    AND our.organization_id = k.organization_id
    AND our.deleted IS FALSE
  WHERE u.id = k.created_by_user_id
    AND u.deleted_at IS NULL
    AND u.email <> ''
  LIMIT 1
) creator ON TRUE
WHERE k.id = @id
  AND k.organization_id = @organization_id;

-- name: CountIdleAPIKeysByOrganization :many
-- Counts idle keys per organization. A live key created before the idle
-- window is idle when it was never used, on any plan, or when its
-- organization is on the free plan or is the internal (staff) organization
-- and it was last used before the window. A paid organization's key that was
-- used at some point is never idle. Authentication touches last_accessed_at on
-- every admitted request, at most once a minute (UpdateAPIKeyLastAccessedAt).
-- internal_organization_id is the deployment's staff organization, or empty
-- when none is configured, which matches no organization. Left out:
--
--   * keys that expire by the end of the window, which expire on their own;
--   * plugin-minted keys, which plugin distribution owns: the plugin key
--     reaper retires publish and download keys, and each member keeps one
--     Claude web key. Provenance is proven as RevokeStalePluginAPIKeys proves
--     it, by the generated name and its key_prefix marker, so an ordinary key
--     a user named plugins-something is not exempt;
--   * keys an active LiteLLM instance manages, which the customer retires
--     through the instance, as with a manual revoke.
--
-- organization_id, when set, counts only that organization. as_of, when set,
-- is the moment the window is measured from, so a read-only report can count
-- and list against one cutoff; runs leave it null and use clock_timestamp().
--
-- ListIdleAPIKeys applies the same rule. The reads take no locks;
-- RevokeIdleAPIKeys checks the parts that can change again on the row it
-- updates.
SELECT k.organization_id
     , om.slug AS organization_slug
     , om.name AS organization_name
     , om.gram_account_type AS organization_account_type
     , count(*)::int AS idle_keys
FROM api_keys k
LEFT JOIN organization_metadata om ON om.id = k.organization_id
WHERE k.deleted IS FALSE
  AND k.created_at < COALESCE(sqlc.narg(as_of)::timestamptz, clock_timestamp()) - (sqlc.arg(idle_days)::int * interval '1 day')
  AND (
    k.last_accessed_at IS NULL
    OR (
      k.last_accessed_at < COALESCE(sqlc.narg(as_of)::timestamptz, clock_timestamp()) - (sqlc.arg(idle_days)::int * interval '1 day')
      AND EXISTS (
        SELECT 1
        FROM organization_metadata idle_om
        WHERE idle_om.id = k.organization_id
          AND (idle_om.gram_account_type = 'free' OR idle_om.id = sqlc.arg(internal_organization_id)::text)
      )
    )
  )
  AND (k.expires_at IS NULL OR k.expires_at > COALESCE(sqlc.narg(as_of)::timestamptz, clock_timestamp()) + (sqlc.arg(idle_days)::int * interval '1 day'))
  AND NOT (
    k.name ~ '^plugins-(mcp|hooks|hooks-download|claude-web-hooks)-[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$'
    AND right(k.key_prefix, 5) = left(substring(k.name from '[0-9a-f]{6}$'), 5)
  )
  AND NOT EXISTS (
    SELECT 1
    FROM litellm_instances li
    WHERE li.organization_id = k.organization_id
      AND li.project_id = k.project_id
      AND li.api_key_id = k.id
      AND li.deleted IS FALSE
  )
  AND (sqlc.narg(organization_id)::text IS NULL OR k.organization_id = sqlc.narg(organization_id)::text)
GROUP BY k.organization_id, om.slug, om.name, om.gram_account_type
ORDER BY k.organization_id;

-- name: ListIdleAPIKeys :many
-- One page of the given organizations' idle keys, oldest first, at most
-- max_keys of them, under the rule documented on
-- CountIdleAPIKeysByOrganization. after_created_at and after_id continue after
-- the last key of the previous page; leave them null for the first page.
SELECT k.id
     , k.organization_id
     , k.project_id
     , k.subject_urn
     , k.created_at
     , k.last_accessed_at
     , k.expires_at
     , k.name
     , k.key_prefix
FROM api_keys k
WHERE k.organization_id = ANY(@organization_ids::text[])
  AND k.deleted IS FALSE
  AND k.created_at < COALESCE(sqlc.narg(as_of)::timestamptz, clock_timestamp()) - (sqlc.arg(idle_days)::int * interval '1 day')
  AND (
    k.last_accessed_at IS NULL
    OR (
      k.last_accessed_at < COALESCE(sqlc.narg(as_of)::timestamptz, clock_timestamp()) - (sqlc.arg(idle_days)::int * interval '1 day')
      AND EXISTS (
        SELECT 1
        FROM organization_metadata idle_om
        WHERE idle_om.id = k.organization_id
          AND (idle_om.gram_account_type = 'free' OR idle_om.id = sqlc.arg(internal_organization_id)::text)
      )
    )
  )
  AND (k.expires_at IS NULL OR k.expires_at > COALESCE(sqlc.narg(as_of)::timestamptz, clock_timestamp()) + (sqlc.arg(idle_days)::int * interval '1 day'))
  AND NOT (
    k.name ~ '^plugins-(mcp|hooks|hooks-download|claude-web-hooks)-[0-9]{8}-[0-9]{6}-[0-9a-f]{6}$'
    AND right(k.key_prefix, 5) = left(substring(k.name from '[0-9a-f]{6}$'), 5)
  )
  AND NOT EXISTS (
    SELECT 1
    FROM litellm_instances li
    WHERE li.organization_id = k.organization_id
      AND li.project_id = k.project_id
      AND li.api_key_id = k.id
      AND li.deleted IS FALSE
  )
  AND (
    sqlc.narg(after_created_at)::timestamptz IS NULL
    OR (k.created_at, k.id) > (sqlc.narg(after_created_at)::timestamptz, sqlc.narg(after_id)::uuid)
  )
ORDER BY k.created_at, k.id
LIMIT sqlc.arg(max_keys);

-- name: RevokeIdleAPIKeys :many
-- Soft-deletes the listed keys that still meet the ListIdleAPIKeys rule. The
-- parts of the rule that can change are checked again on the locked row, so a
-- key used, revoked, given a nearer expiry or handed to a LiteLLM instance
-- since it was listed is spared, and a retried run revokes nothing twice. The
-- plugin key exemption is not checked again: a key's name and key_prefix never
-- change, so a listed key cannot have become a plugin key. The plan check locks the organization row FOR SHARE, so it
-- waits for a plan change in flight and rechecks the committed plan.
UPDATE api_keys k
SET deleted_at = clock_timestamp()
  , updated_at = clock_timestamp()
WHERE k.id = ANY(@ids::uuid[])
  AND k.deleted IS FALSE
  AND k.created_at < clock_timestamp() - (sqlc.arg(idle_days)::int * interval '1 day')
  AND (
    k.last_accessed_at IS NULL
    OR (
      k.last_accessed_at < clock_timestamp() - (sqlc.arg(idle_days)::int * interval '1 day')
      AND EXISTS (
        SELECT 1
        FROM organization_metadata idle_om
        WHERE idle_om.id = k.organization_id
          AND (idle_om.gram_account_type = 'free' OR idle_om.id = sqlc.arg(internal_organization_id)::text)
        FOR SHARE
      )
    )
  )
  AND (k.expires_at IS NULL OR k.expires_at > clock_timestamp() + (sqlc.arg(idle_days)::int * interval '1 day'))
  AND NOT EXISTS (
    SELECT 1
    FROM litellm_instances li
    WHERE li.organization_id = k.organization_id
      AND li.project_id = k.project_id
      AND li.api_key_id = k.id
      AND li.deleted IS FALSE
  )
RETURNING k.*;
