-- Queries for managing principal grants (RBAC).
-- principal_grants is org-scoped (no project_id); every query is scoped to organization_id.
-- Audience reads and replacements skip api_key rows: a key's policy is owned by the keys service.
--
-- A row with a non-NULL expires_at is a temporary grant. Once expires_at has
-- passed it grants nothing: every read used for authorization or display
-- filters it out, and a permanent write of the same grant takes the row over
-- by clearing expires_at. Audience reads and replacements see permanent rows
-- only, so saving an audience never turns a temporary grant permanent or
-- removes one.

-- name: ListPrincipalGrantsByOrg :many
-- Returns all live grant rows for an organization, optionally filtered by
-- principal URN.
SELECT id, organization_id, principal_urn, principal_type, scope, selectors, created_at, updated_at
FROM principal_grants
WHERE organization_id = @organization_id
  AND (@principal_urn::text = '' OR principal_urn = @principal_urn)
  AND (expires_at IS NULL OR expires_at > clock_timestamp())
ORDER BY principal_urn, scope;

-- name: LockRolePrincipalGrants :exec
-- Serializes grant writes for one role principal in an organization until the
-- transaction ends. Role edits and the assistant-role-grants backfill both take
-- it, so a backfill cannot recheck a role, lose a race with a revocation, and
-- then write grants back.
SELECT pg_advisory_xact_lock(hashtextextended('role-grants:' || @organization_id::text || ':' || @principal_urn::text, 0));

-- name: GetPrincipalGrants :many
-- Returns all grant rows matching a set of principal URNs within an org.
-- Used by the access resolver to load grants for a user+role in a single query.
-- inferred marks a grant the default auth permission backfill wrote that no
-- explicit write has taken over, so it never outranks an inherited block.
SELECT g.principal_urn, g.scope, g.selectors,
  EXISTS (
    SELECT 1
    FROM auth_permission_provisions p
    WHERE p.organization_id = g.organization_id
      AND p.principal_urn = g.principal_urn
      AND p.scope = g.scope
      AND p.selectors = g.selectors
      AND p.taken_over_at IS NULL
  )::boolean AS inferred
FROM principal_grants g
WHERE g.organization_id = @organization_id
  AND g.principal_urn = ANY(@principal_urns::text[])
  -- Grants are loaded per request, so an expired temporary grant stops
  -- authorizing the next request without a sign-out or role change.
  AND (g.expires_at IS NULL OR g.expires_at > clock_timestamp());

-- name: HasPermanentPrincipalGrants :one
-- Reports whether a principal holds any permanent grant. Provisioning uses it
-- to decide whether default grants were already written, so a temporary grant
-- given to the principal never stands in for them.
SELECT EXISTS (
  SELECT 1
  FROM principal_grants
  WHERE organization_id = @organization_id
    AND principal_urn = @principal_urn
    AND expires_at IS NULL
)::boolean AS has_grants;

-- name: ListPrincipalGrantsByResource :many
-- Returns grant rows for a single resource selector.
SELECT principal_urn, scope, selectors
FROM principal_grants
WHERE organization_id = @organization_id
  AND scope = @scope
  AND selectors @> jsonb_build_object(
    'resource_kind', sqlc.arg(resource_kind)::text,
    'resource_id', sqlc.arg(resource_id)::text
  )
  AND principal_type <> 'api_key'
  AND expires_at IS NULL
ORDER BY principal_urn;

-- name: ListPrincipalGrantsByResourceIDs :many
-- Returns grant rows for a set of resources under one scope in an org. Batched
-- form of ListPrincipalGrantsByResource that stays scoped to the caller's
-- resource ids, so listing one project's resources never loads the whole org.
-- Callers group the results by the selector's resource_id.
SELECT principal_urn, scope, selectors
FROM principal_grants
WHERE organization_id = @organization_id
  AND scope = @scope
  AND selectors @> jsonb_build_object(
    'resource_kind', sqlc.arg(resource_kind)::text
  )
  AND selectors->>'resource_id' = ANY(@resource_ids::text[])
  AND principal_type <> 'api_key'
  AND expires_at IS NULL
ORDER BY principal_urn;

-- name: UpsertPrincipalGrant :one
-- Creates or updates a single permanent grant row. On conflict (same
-- org/principal/scope/selectors), the existing row is kept and its updated_at
-- is bumped; a temporary row becomes permanent, since this write asks for
-- access with no deadline.
INSERT INTO principal_grants (organization_id, principal_urn, scope, selectors)
VALUES (@organization_id, @principal_urn, @scope, @selectors)
ON CONFLICT (organization_id, principal_urn, scope, selectors)
DO UPDATE SET
  expires_at = NULL,
  updated_at = clock_timestamp()
RETURNING id, organization_id, principal_urn, principal_type, scope, selectors, created_at, updated_at;

-- name: MarkAuthPermissionTakenOver :exec
-- An explicit grant write takes the grant over from the default auth
-- permission backfill: a rollback leaves it, and a rerun still never writes it
-- again. Run after the write, so a grant provisioned meanwhile is seen.
UPDATE auth_permission_provisions
SET taken_over_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND principal_urn = @principal_urn
  AND scope = @scope
  AND selectors = @selectors
  AND taken_over_at IS NULL;

-- name: LockAuthPermissionBackfill :exec
-- Takes the organization's auth client backfill lock for the transaction's
-- life; the key must match authclientbackfill's LockOrganizationBackfill.
SELECT pg_advisory_xact_lock(hashtext('authclientbackfill:' || @organization_id::text));

-- name: MarkPrincipalAuthPermissionsTakenOver :exec
-- An explicit write of a principal's whole policy takes every grant the
-- backfill provisioned for it over, including ones since removed.
UPDATE auth_permission_provisions
SET taken_over_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND principal_urn = @principal_urn
  AND taken_over_at IS NULL;

-- name: RecordAuthPermissionPolicyTakeover :exec
-- Records that an explicit write owns the principal's policy even when it
-- leaves no grant to mark, so the backfill never treats the principal as
-- untouched.
INSERT INTO auth_permission_provisions (organization_id, principal_urn, scope, selectors, kind, taken_over_at)
VALUES (@organization_id, @principal_urn, @scope, @selectors, @kind, clock_timestamp())
ON CONFLICT (organization_id, principal_urn, scope, selectors) DO UPDATE
SET taken_over_at = COALESCE(auth_permission_provisions.taken_over_at, EXCLUDED.taken_over_at),
    updated_at = clock_timestamp();

-- name: RecordAuthPermissionDefault :exec
-- Records a default grant written at organization creation.
INSERT INTO auth_permission_provisions (organization_id, principal_urn, scope, selectors, kind)
VALUES (@organization_id, @principal_urn, @scope, @selectors, @kind)
ON CONFLICT (organization_id, principal_urn, scope, selectors) DO NOTHING;

-- name: InsertPrincipalGrantIfAbsent :execrows
-- Creates a single permanent grant row and leaves an existing identical
-- permanent row untouched. An identical temporary row, live or expired, is
-- made permanent and counts as written: the permanent grant did not exist.
INSERT INTO principal_grants (organization_id, principal_urn, scope, selectors)
VALUES (@organization_id, @principal_urn, @scope, @selectors)
ON CONFLICT (organization_id, principal_urn, scope, selectors)
DO UPDATE SET expires_at = NULL, updated_at = clock_timestamp()
WHERE principal_grants.expires_at IS NOT NULL;

-- name: DeletePrincipalGrant :execrows
-- Removes a specific grant row by ID, scoped to the organization for safety.
DELETE FROM principal_grants
WHERE id = @id
  AND organization_id = @organization_id;

-- name: DeletePrincipalGrantByIdentity :execrows
-- Removes a specific grant row by principal, scope, and selector.
DELETE FROM principal_grants
WHERE organization_id = @organization_id
  AND principal_urn = @principal_urn
  AND scope = @scope
  AND selectors = @selectors;

-- name: DeletePrincipalWildcardGrants :execrows
-- Removes a principal's unrestricted rows for one scope: a selector naming at
-- most a resource kind and the wildcard resource ID. Older writers stored the
-- kind as "*" or under another name, or left out resource_id (which the grant
-- matcher reads as "*"), so matching on the kind the scope implies today would
-- leave those rows granting access after an administrator removed them.
DELETE FROM principal_grants
WHERE organization_id = @organization_id
  AND principal_urn = @principal_urn
  AND scope = @scope
  AND COALESCE(selectors->>'resource_id', '*') = '*'
  AND (selectors - 'resource_kind' - 'resource_id') = '{}'::jsonb;

-- name: DeletePrincipalGrantsByTarget :execrows
-- Removes every permanent principal row for one exact grant target. Used by
-- audience replacement writes where the caller supplies the full desired
-- principal set. Temporary grants are not part of an audience and survive.
DELETE FROM principal_grants
WHERE organization_id = @organization_id
  AND scope = @scope
  AND selectors = @selectors
  AND principal_type <> 'api_key'
  AND expires_at IS NULL;

-- name: DeletePrincipalGrantsByResource :execrows
-- Removes permanent grant rows for a single resource selector. Used by
-- audience replacement writes; temporary grants are not part of an audience
-- and survive.
DELETE FROM principal_grants
WHERE organization_id = @organization_id
  AND scope = @scope
  AND selectors @> jsonb_build_object(
    'resource_kind', sqlc.arg(resource_kind)::text,
    'resource_id', sqlc.arg(resource_id)::text
  )
  AND principal_type <> 'api_key'
  AND expires_at IS NULL;

-- name: DeletePrincipalGrantsByPrincipal :execrows
-- Removes all grants for a specific principal within an org.
-- Useful when removing a user from an organization.
DELETE FROM principal_grants
WHERE organization_id = @organization_id
  AND principal_urn = @principal_urn;

-- Queries for temporary grants: principal_grants rows with a non-NULL
-- expires_at. One row per org/principal/scope/selectors still holds, so a
-- temporary grant and a permanent grant for the same target never coexist.

-- name: InsertTemporaryGrant :one
-- Creates a temporary grant, or restarts an expired one for the same target.
-- Returns no row when the target is already held permanently or by a live
-- temporary grant; the caller reports which with GetPrincipalGrantByIdentity.
INSERT INTO principal_grants (organization_id, principal_urn, scope, selectors, expires_at)
VALUES (@organization_id, @principal_urn, @scope, @selectors, @expires_at)
ON CONFLICT (organization_id, principal_urn, scope, selectors)
DO UPDATE SET
  expires_at = EXCLUDED.expires_at,
  created_at = clock_timestamp(),
  updated_at = clock_timestamp()
WHERE principal_grants.expires_at IS NOT NULL
  AND principal_grants.expires_at <= clock_timestamp()
RETURNING id, organization_id, principal_urn, scope, selectors, expires_at, created_at, updated_at, clock_timestamp()::timestamptz AS observed_at;

-- name: GetPrincipalGrantByIdentity :one
SELECT id, expires_at, clock_timestamp()::timestamptz AS observed_at
FROM principal_grants
WHERE organization_id = @organization_id
  AND principal_urn = @principal_urn
  AND scope = @scope
  AND selectors = @selectors;

-- name: GetTemporaryGrantForUpdate :one
-- Locks one temporary grant so a renewal or revocation sees the state it
-- changes. Permanent rows are never returned.
SELECT id, organization_id, principal_urn, scope, selectors, expires_at, created_at, updated_at, clock_timestamp()::timestamptz AS observed_at
FROM principal_grants
WHERE id = @id
  AND organization_id = @organization_id
  AND expires_at IS NOT NULL
FOR UPDATE;

-- name: ListTemporaryGrants :many
-- Lists an organization's temporary grants, soonest deadline first, optionally
-- for one principal. Expired grants are included only on request; revoked
-- grants are deleted and live on in the audit log.
SELECT id, organization_id, principal_urn, scope, selectors, expires_at, created_at, updated_at, clock_timestamp()::timestamptz AS observed_at
FROM principal_grants
WHERE organization_id = @organization_id
  AND expires_at IS NOT NULL
  AND (@principal_urn::text = '' OR principal_urn = @principal_urn)
  AND (@include_expired::boolean OR expires_at > clock_timestamp())
ORDER BY expires_at, id
LIMIT 500;

-- name: RenewTemporaryGrant :one
-- Moves a live temporary grant's deadline. The caller has locked it.
UPDATE principal_grants
SET expires_at = @expires_at, updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND expires_at > clock_timestamp()
RETURNING id, organization_id, principal_urn, scope, selectors, expires_at, created_at, updated_at, clock_timestamp()::timestamptz AS observed_at;

-- name: RevokeTemporaryGrant :one
-- Ends a live temporary grant early by deleting it. The expires_at condition
-- means a permanent grant is never removed this way.
DELETE FROM principal_grants
WHERE id = @id
  AND organization_id = @organization_id
  AND expires_at IS NOT NULL
  AND expires_at > clock_timestamp()
RETURNING id, organization_id, principal_urn, scope, selectors, expires_at, created_at, updated_at, clock_timestamp()::timestamptz AS observed_at;

-- Queries for authz challenge resolutions.
-- authz_challenge_resolutions is org-scoped (no project_id).

-- name: ListChallengeResolutions :many
-- Returns resolution records for a batch of challenge IDs within an org.
SELECT * FROM authz_challenge_resolutions
WHERE organization_id = @organization_id
  AND challenge_id = ANY(@challenge_ids::text[]);

-- name: ListRetainedResolvedChallengeIDs :many
-- Resolutions cannot predate their challenge, so records older than ClickHouse's
-- 90-day challenge retention cannot match a retained bucket.
SELECT challenge_id FROM authz_challenge_resolutions
WHERE organization_id = @organization_id
  AND created_at >= CURRENT_TIMESTAMP - INTERVAL '90 days';

-- name: LockChallengeResolutions :exec
-- One organization-scoped lock serializes challenge resolution without consuming
-- one shared lock entry per challenge in large buckets. Resolution traffic is rare,
-- and this keeps concurrent batches bounded and deterministic.
SELECT pg_advisory_xact_lock(hashtextextended(
  jsonb_build_array('access.challenge-resolution', @organization_id::text)::text, 0
));

-- name: InsertChallengeResolutions :many
-- Creates resolution records for one or more denied challenges.
-- Silently skips challenges that are already resolved (ON CONFLICT DO NOTHING).
INSERT INTO authz_challenge_resolutions (
  organization_id, challenge_id, principal_urn, scope,
  resource_kind, resource_id, resolution_type, role_slug, temporary_grant_id, resolved_by
)
SELECT
  @organization_id, unnest(@challenge_ids::text[]), @principal_urn, @scope,
  @resource_kind, @resource_id, @resolution_type, @role_slug, sqlc.narg(temporary_grant_id)::uuid, @resolved_by
ON CONFLICT (organization_id, challenge_id) DO NOTHING
RETURNING *;

-- name: ListChallengeResolutionTemporaryGrants :many
-- Returns each temporary grant a challenge resolution points at, expired ones
-- included. A grant that is missing was revoked (revocation deletes the row).
-- active compares the deadline with the database clock, the same clock
-- authorization reads grants with. created_at moves when an expired grant is
-- restarted, which tells a resolution of the earlier grant from the new one.
SELECT id, expires_at, created_at, (expires_at > clock_timestamp())::boolean AS active
FROM principal_grants
WHERE organization_id = @organization_id
  AND id = ANY(@ids::uuid[])
  AND expires_at IS NOT NULL;

-- name: ResolveChallengeWorkloadAgents :many
-- The agent each workload principal signs in as, for naming a workload's
-- challenges after its agent. Resolved the way
-- workloadidentity.ResolveWorkloadAgentAssignment resolves one workload: exact
-- before wildcard, the longer stem first, live issuers only, and wildcard
-- rules only while the issuer allows them. An agent that has been deleted
-- resolves to nothing, as does a workload with no assignment.
--
-- `workload:` is 9 characters and the issuer id a 36-character UUID, so the
-- issuer id starts at 10 and the external subject at 47.
SELECT w.principal_urn::text AS principal_urn, workload_agent.agent_id
FROM unnest(@principal_urns::text[]) AS w(principal_urn)
JOIN LATERAL (
  SELECT wa.agent_id
  FROM workload_agent_assignments AS wa
  JOIN workload_issuers AS wi ON wi.organization_id = wa.organization_id AND wi.id = wa.workload_issuer_id
  WHERE starts_with(w.principal_urn, 'workload:')
    AND wa.organization_id = @organization_id::text
    AND wa.workload_issuer_id::text = substring(w.principal_urn FROM 10 FOR 36)
    AND wa.deleted IS FALSE
    AND wi.deleted IS FALSE
    AND (
      (wa.match_kind = 'exact' AND wa.subject = substring(w.principal_urn FROM 47))
      OR (
        wa.match_kind = 'wildcard'
        AND wi.allow_wildcard_admission
        AND wa.subject LIKE '%*'
        AND length(wa.subject) > 1
        AND starts_with(substring(w.principal_urn FROM 47), left(wa.subject, length(wa.subject) - 1))
      )
    )
  ORDER BY (wa.match_kind = 'exact') DESC, length(wa.subject) DESC
  LIMIT 1
) AS workload_agent ON TRUE
JOIN agents AS a
  ON a.organization_id = @organization_id::text
  AND a.id = workload_agent.agent_id
  AND a.deleted IS FALSE;

-- name: ListAgentWorkloadAssignments :many
-- The live assignments that can sign workloads in as one agent, for finding
-- the workloads whose challenges count as the agent's. Wildcard rules count
-- only while their issuer allows wildcard admission. A workload these rules
-- match can still resolve to another agent through an exact or longer rule,
-- so callers confirm each candidate with ResolveChallengeWorkloadAgents.
SELECT wa.workload_issuer_id, wa.match_kind, wa.subject
FROM workload_agent_assignments AS wa
JOIN workload_issuers AS wi ON wi.organization_id = wa.organization_id AND wi.id = wa.workload_issuer_id
WHERE wa.organization_id = @organization_id
  AND wa.agent_id = @agent_id
  AND wa.deleted IS FALSE
  AND wi.deleted IS FALSE
  AND (
    wa.match_kind = 'exact'
    OR (
      wa.match_kind = 'wildcard'
      AND wi.allow_wildcard_admission
      AND wa.subject LIKE '%*'
      AND length(wa.subject) > 1
    )
  )
ORDER BY wa.workload_issuer_id, wa.match_kind, wa.subject;

-- name: GetGlobalRoleBySlug :one
SELECT *
FROM global_roles
WHERE workos_slug = @workos_slug;

-- name: ListGlobalRoles :many
SELECT *
FROM global_roles
WHERE deleted_at IS NULL
ORDER BY workos_slug;

-- name: UpsertGlobalRoleWithRequests :one
-- Upsert an environment-level role. WorkOS sync callers pass an event ID;
-- local/bootstrap callers pass NULL so an existing WorkOS event cursor is preserved.
-- Only inserts emit fanout requests; the outbox consumer paginates organizations.
WITH upserted AS (
INSERT INTO global_roles (
    workos_slug,
    workos_name,
    workos_description,
    workos_created_at,
    workos_updated_at,
    workos_last_event_id
) VALUES (
    @workos_slug,
    @workos_name,
    @workos_description,
    @workos_created_at,
    @workos_updated_at,
    @workos_last_event_id
)
ON CONFLICT (workos_slug) DO UPDATE SET
    workos_name = EXCLUDED.workos_name,
    workos_description = EXCLUDED.workos_description,
    workos_updated_at = EXCLUDED.workos_updated_at,
    workos_last_event_id = COALESCE(EXCLUDED.workos_last_event_id, global_roles.workos_last_event_id),
    deleted_at = NULL,
    workos_deleted_at = NULL,
    updated_at = clock_timestamp()
RETURNING id, (xmax = 0) AS inserted
)
SELECT (SELECT COALESCE(jsonb_agg(jsonb_build_object('global_role_id', id)), '[]'::jsonb) FROM upserted WHERE inserted)::jsonb AS requests;

-- name: MarkGlobalRoleDeleted :execrows
UPDATE global_roles
SET workos_deleted_at = @workos_deleted_at,
    workos_last_event_id = @workos_last_event_id,
    deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE workos_slug = @workos_slug
  AND deleted_at IS NULL;

-- name: GetOrganizationRoleBySlug :one
SELECT *
FROM organization_roles
WHERE organization_id = @organization_id
  AND workos_slug = @workos_slug;

-- name: ListOrganizationRolesByOrg :many
SELECT *
FROM organization_roles
WHERE organization_id = @organization_id
  AND deleted_at IS NULL
ORDER BY workos_slug;

-- name: CreateOrganizationRoleWithRequests :one
-- Creates an org-scoped role, reactivating a soft-deleted row for the same slug.
WITH created AS (
INSERT INTO organization_roles (
    organization_id,
    workos_slug,
    workos_name,
    workos_description,
    workos_created_at,
    workos_updated_at,
    workos_last_event_id
) VALUES (
    @organization_id,
    @workos_slug,
    @workos_name,
    @workos_description,
    @workos_created_at,
    @workos_updated_at,
    @workos_last_event_id
)
ON CONFLICT (organization_id, workos_slug) DO UPDATE SET
    workos_name = EXCLUDED.workos_name,
    workos_description = EXCLUDED.workos_description,
    workos_created_at = EXCLUDED.workos_created_at,
    workos_updated_at = EXCLUDED.workos_updated_at,
    deleted_at = NULL,
    workos_deleted_at = NULL,
    updated_at = clock_timestamp()
WHERE organization_roles.deleted_at IS NOT NULL
RETURNING *
)
SELECT
    (SELECT COALESCE(jsonb_agg(jsonb_build_object('organization_id', organization_id, 'role_urn', 'role:organization:' || id::text)), '[]'::jsonb) FROM created)::jsonb AS requests,
    id,
    ('role:organization:' || id::text)::text AS role_urn,
    workos_slug,
    workos_name,
    workos_description,
    workos_created_at,
    workos_updated_at,
    0::bigint AS member_count
FROM created;

-- name: UpsertOrganizationRoleWithRequests :one
-- Upsert an org-scoped role. WorkOS sync callers pass an event ID; local role
-- lifecycle callers pass NULL so an existing WorkOS event cursor is preserved.
-- Ordinary sync updates do not create distribution setup requests.
WITH upserted AS (
INSERT INTO organization_roles (
    organization_id,
    workos_slug,
    workos_name,
    workos_description,
    workos_created_at,
    workos_updated_at,
    workos_last_event_id
) VALUES (
    @organization_id,
    @workos_slug,
    @workos_name,
    @workos_description,
    @workos_created_at,
    @workos_updated_at,
    @workos_last_event_id
)
ON CONFLICT (organization_id, workos_slug) DO UPDATE SET
    workos_name = EXCLUDED.workos_name,
    workos_description = EXCLUDED.workos_description,
    workos_updated_at = EXCLUDED.workos_updated_at,
    workos_last_event_id = COALESCE(EXCLUDED.workos_last_event_id, organization_roles.workos_last_event_id),
    deleted_at = NULL,
    workos_deleted_at = NULL,
    updated_at = clock_timestamp()
RETURNING
    id,
    organization_id,
    workos_slug,
    workos_name,
    workos_description,
    workos_created_at,
    workos_updated_at,
    (xmax = 0) AS inserted
)
SELECT
    (SELECT COALESCE(jsonb_agg(jsonb_build_object('organization_id', organization_id, 'role_urn', 'role:organization:' || id::text)), '[]'::jsonb) FROM upserted WHERE inserted)::jsonb AS requests,
  upserted.id,
  ('role:organization:' || upserted.id::text)::text AS role_urn,
  upserted.workos_slug,
  upserted.workos_name,
  upserted.workos_description,
  upserted.workos_created_at,
  upserted.workos_updated_at,
  COUNT(ora.id)::bigint AS member_count
FROM upserted
LEFT JOIN organization_role_assignments AS ora
  ON ora.organization_id = upserted.organization_id
  AND ora.role_urn = 'role:organization:' || upserted.id::text
  AND ora.user_id IS NOT NULL
  AND ora.deleted_at IS NULL
GROUP BY upserted.id, upserted.workos_slug, upserted.workos_name, upserted.workos_description, upserted.workos_created_at, upserted.workos_updated_at;

-- name: MarkOrganizationRoleDeleted :execrows
UPDATE organization_roles
SET workos_deleted_at = @workos_deleted_at,
    workos_last_event_id = @workos_last_event_id,
    deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workos_slug = @workos_slug
  AND deleted_at IS NULL;

-- name: MarkOrganizationRoleDeletedLocally :execrows
UPDATE organization_roles
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workos_slug = @workos_slug
  AND deleted_at IS NULL;

-- name: ListActiveOrganizationRoles :many
WITH active_roles AS (
  SELECT id, workos_slug, workos_name, workos_description, workos_created_at, workos_updated_at, 'global'::text AS role_kind
  FROM global_roles
  WHERE deleted IS FALSE
    AND workos_deleted IS FALSE
  UNION ALL
  SELECT id, workos_slug, workos_name, workos_description, workos_created_at, workos_updated_at, 'organization'::text AS role_kind
  FROM organization_roles
  WHERE organization_id = @organization_id
    AND deleted IS FALSE
    AND workos_deleted IS FALSE
)
SELECT
  active_roles.id,
  ('role:' || active_roles.role_kind || ':' || active_roles.id::text)::text AS role_urn,
  active_roles.workos_slug,
  active_roles.workos_name,
  active_roles.workos_description,
  active_roles.workos_created_at,
  active_roles.workos_updated_at,
  COUNT(DISTINCT ora.id)::bigint AS member_count
FROM active_roles
LEFT JOIN organization_role_assignments AS ora
  ON ora.organization_id = @organization_id
  AND ora.role_urn = 'role:' || active_roles.role_kind || ':' || active_roles.id::text
  AND ora.user_id IS NOT NULL
  AND ora.deleted_at IS NULL
GROUP BY active_roles.id, active_roles.role_kind, active_roles.workos_slug, active_roles.workos_name, active_roles.workos_description, active_roles.workos_created_at, active_roles.workos_updated_at
ORDER BY active_roles.workos_slug;

-- name: GetActiveOrganizationRoleBySlug :one
WITH active_roles AS (
  SELECT id, workos_slug, workos_name, workos_description, workos_created_at, workos_updated_at, 'global'::text AS role_kind
  FROM global_roles
  WHERE global_roles.workos_slug = @workos_slug
    AND deleted IS FALSE
    AND workos_deleted IS FALSE
  UNION ALL
  SELECT id, workos_slug, workos_name, workos_description, workos_created_at, workos_updated_at, 'organization'::text AS role_kind
  FROM organization_roles
  WHERE organization_id = @organization_id
    AND organization_roles.workos_slug = @workos_slug
    AND deleted IS FALSE
    AND workos_deleted IS FALSE
)
SELECT
  active_roles.id,
  ('role:' || active_roles.role_kind || ':' || active_roles.id::text)::text AS role_urn,
  active_roles.workos_slug,
  active_roles.workos_name,
  active_roles.workos_description,
  active_roles.workos_created_at,
  active_roles.workos_updated_at,
  COUNT(DISTINCT ora.id)::bigint AS member_count
FROM active_roles
LEFT JOIN organization_role_assignments AS ora
  ON ora.organization_id = @organization_id
  AND ora.role_urn = 'role:' || active_roles.role_kind || ':' || active_roles.id::text
  AND ora.user_id IS NOT NULL
  AND ora.deleted_at IS NULL
GROUP BY active_roles.id, active_roles.role_kind, active_roles.workos_slug, active_roles.workos_name, active_roles.workos_description, active_roles.workos_created_at, active_roles.workos_updated_at
-- Organization roles shadow global roles if a slug ever collides.
ORDER BY active_roles.role_kind DESC
LIMIT 1;

-- name: LockOrganizationRoleByID :one
-- Platform mutations call this inside their receipt transaction before checking
-- an optimistic role version. Only custom organization roles are eligible.
SELECT id
FROM organization_roles
WHERE organization_id = @organization_id
  AND id = sqlc.arg(id)
  AND deleted IS FALSE
  AND workos_deleted IS FALSE
FOR UPDATE;

-- name: GetOrganizationRoleByID :one
WITH active_roles AS (
  SELECT id, workos_slug, workos_name, workos_description, workos_created_at, workos_updated_at, 'global'::text AS role_kind
  FROM global_roles
  WHERE global_roles.id = sqlc.arg(id)
    AND deleted IS FALSE
    AND workos_deleted IS FALSE
UNION ALL
  SELECT id, workos_slug, workos_name, workos_description, workos_created_at, workos_updated_at, 'organization'::text AS role_kind
  FROM organization_roles
  WHERE organization_id = @organization_id
    AND organization_roles.id = sqlc.arg(id)
    AND deleted IS FALSE
    AND workos_deleted IS FALSE
)
SELECT
  active_roles.id,
  ('role:' || active_roles.role_kind || ':' || active_roles.id::text)::text AS role_urn,
  active_roles.workos_slug,
  active_roles.workos_name,
  active_roles.workos_description,
  active_roles.workos_created_at,
  active_roles.workos_updated_at,
  COUNT(DISTINCT ora.id)::bigint AS member_count
FROM active_roles
LEFT JOIN organization_role_assignments AS ora
  ON ora.organization_id = @organization_id
  AND ora.role_urn = 'role:' || active_roles.role_kind || ':' || active_roles.id::text
  AND ora.user_id IS NOT NULL
  AND ora.deleted_at IS NULL
GROUP BY active_roles.id, active_roles.role_kind, active_roles.workos_slug, active_roles.workos_name, active_roles.workos_description, active_roles.workos_created_at, active_roles.workos_updated_at
-- Organization roles shadow global roles if an ID ever collides.
ORDER BY active_roles.role_kind DESC
LIMIT 1;

-- name: ListOrganizationRoleAssignmentsBySlug :many
SELECT
  ora.user_id,
  ora.workos_user_id,
  ora.workos_membership_id,
  COALESCE(organization_roles.workos_slug, global_roles.workos_slug)::text AS role_slug,
  ora.created_at
FROM organization_role_assignments AS ora
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ora.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE ora.organization_id = @organization_id
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) = @workos_role_slug
  AND ora.deleted_at IS NULL
ORDER BY ora.workos_user_id;

-- name: LockOrganizationUserRelationship :one
-- Serializes AddMemberRoleTx, UpdateMemberRoles, and connected-member sends.
-- Lock both rows so membership deletion and user soft-deletion cannot race the
-- active-state check. User deletion and membership deletion each need one of
-- these rows and therefore wait until this role mutation commits.
-- Provider event ingestion does not participate; not a lock for all writers.
SELECT our.id
FROM organization_user_relationships AS our
JOIN users ON users.id = our.user_id
WHERE our.organization_id = @organization_id
  AND our.user_id = sqlc.arg(user_id)::text
  AND our.deleted IS FALSE
  AND users.deleted_at IS NULL
FOR UPDATE OF users, our;

-- name: LockMemberRoleSync :exec
-- Cross-process serialization of RoleManager sends, including legacy unlinked members.
SELECT pg_advisory_xact_lock(hashtextextended(
  jsonb_build_array('access.member-role-sync', sqlc.arg(organization_id)::text, sqlc.arg(workos_user_id)::text)::text, 0
));

-- name: LockMemberRoleSyncRelationship :one
-- Keep a connected member's desired roles stable across the read and provider send.
-- Deleted relationships are returned so they cannot fall back to legacy assignments.
SELECT our.user_id, our.workos_membership_id, our.deleted,
  (users.deleted_at IS NOT NULL)::boolean AS user_deleted
FROM organization_user_relationships AS our
JOIN users ON users.id = our.user_id
WHERE our.organization_id = @organization_id
  AND users.workos_id = sqlc.arg(workos_user_id)::text
FOR UPDATE OF our;

-- name: RepairOrganizationRoleAssignmentUserLink :execrows
-- Repair only linkage; preserve roles and provider event/version metadata.
UPDATE organization_role_assignments
SET user_id = sqlc.arg(user_id)::text, updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workos_user_id = @workos_user_id
  AND role_urn = sqlc.arg(role_urn)::text
  AND user_id IS NULL
  AND deleted_at IS NULL;

-- name: GetOrganizationRoleAssignmentByWorkosUser :one
SELECT
  our.user_id,
  users.workos_id::text AS workos_user_id,
  our.workos_membership_id,
  COALESCE(organization_roles.id::text, global_roles.id::text, '')::text AS role_id,
  COALESCE(organization_roles.workos_slug, global_roles.workos_slug, '')::text AS role_slug,
  COALESCE(ora.created_at, our.created_at)::timestamptz AS created_at
FROM organization_user_relationships AS our
JOIN users
  ON users.id = our.user_id
LEFT JOIN LATERAL (
  SELECT *
  FROM organization_role_assignments
  WHERE organization_role_assignments.organization_id = our.organization_id
    AND organization_role_assignments.workos_user_id = users.workos_id
    AND organization_role_assignments.deleted_at IS NULL
  ORDER BY organization_role_assignments.created_at
  LIMIT 1
) AS ora ON TRUE
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = our.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE our.organization_id = @organization_id
  AND users.workos_id = sqlc.arg(workos_user_id)::text
  AND users.workos_id IS NOT NULL
  AND our.deleted IS FALSE
LIMIT 1;

-- name: ListOrganizationRoleAssignmentsByWorkosUsers :many
SELECT
  our.user_id,
  users.workos_id::text AS workos_user_id,
  our.workos_membership_id,
  COALESCE(organization_roles.workos_slug, global_roles.workos_slug, '')::text AS role_slug,
  COALESCE(ora.created_at, our.created_at)::timestamptz AS created_at
FROM organization_user_relationships AS our
JOIN users
  ON users.id = our.user_id
LEFT JOIN LATERAL (
  SELECT *
  FROM organization_role_assignments
  WHERE organization_role_assignments.organization_id = our.organization_id
    AND organization_role_assignments.workos_user_id = users.workos_id
    AND organization_role_assignments.deleted_at IS NULL
  ORDER BY organization_role_assignments.created_at
  LIMIT 1
) AS ora ON TRUE
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = our.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE our.organization_id = @organization_id
  AND users.workos_id = ANY(@workos_user_ids::text[])
  AND users.workos_id IS NOT NULL
  AND our.workos_membership_id IS NOT NULL
  AND our.deleted IS FALSE
ORDER BY users.workos_id, role_slug;

-- name: ListAccessMembers :many
WITH members AS (
SELECT
  users.id,
  users.display_name,
  users.email,
  users.photo_url,
  COALESCE(direct_roles.role_ids, '{}'::text[])::text[] AS role_ids,
  COALESCE(direct_roles.joined_at, our.created_at)::timestamptz AS joined_at,
  -- The member's identity-provider profile, when the directory has synced one.
  -- A member with no directory row, or one whose provider does not report the
  -- attribute, comes back as an empty string.
  COALESCE(du.attributes ->> 'department_name', '')::text AS department,
  COALESCE(dg_names.group_names, '{}'::text[])::text[] AS group_names,
  -- The same groups by stable ID. group_ids and group_id_names are parallel
  -- arrays: entry i of each describes the same group.
  COALESCE(dg_names.group_ids, '{}'::uuid[])::uuid[] AS group_ids,
  COALESCE(dg_names.group_id_names, '{}'::text[])::text[] AS group_id_names,
  (du.id IS NOT NULL)::boolean AS in_directory,
  COALESCE(mapped_roles.role_ids, '{}'::text[])::text[] AS directory_role_ids
FROM organization_user_relationships AS our
JOIN users
  ON users.id = our.user_id
LEFT JOIN LATERAL (
  -- The member's directory profile, chosen the same way as in
  -- ListUserRolePrincipals: the directory user linked to the member, falling
  -- back to an unlinked directory user with the same email. A profile linked
  -- to another user never matches. An email-matched row has a NULL user_id,
  -- and NULLs sort first under DESC, so the link test needs NULLS LAST to
  -- actually win; among equals the profile the directory updated most
  -- recently is the current one.
  SELECT d.id, d.attributes
  FROM directory_users d
  WHERE d.organization_id = our.organization_id
    AND d.deleted IS FALSE
    AND d.workos_deleted IS FALSE
    AND (d.user_id = users.id OR (d.user_id IS NULL AND LOWER(d.email) = LOWER(users.email)))
  ORDER BY (d.user_id = users.id) DESC NULLS LAST, d.workos_updated_at DESC, d.id
  LIMIT 1
) du ON TRUE
LEFT JOIN LATERAL (
  SELECT
    ARRAY_AGG(DISTINCT dg.name) AS group_names,
    ARRAY_AGG(dg.id ORDER BY dg.name, dg.id) AS group_ids,
    ARRAY_AGG(dg.name ORDER BY dg.name, dg.id) AS group_id_names
  FROM directory_user_group_memberships m
  INNER JOIN directory_groups dg
    ON dg.id = m.directory_group_id
    AND dg.organization_id = our.organization_id
    AND dg.deleted IS FALSE
    AND dg.workos_deleted IS FALSE
  WHERE m.directory_user_id = du.id
    AND m.deleted IS FALSE
) dg_names ON TRUE
LEFT JOIN LATERAL (
  -- Roles granted to the member's directory profile through directory role
  -- mappings, matched the same way as in ListUserRolePrincipals. Mappings that
  -- point at a deleted role are skipped.
  SELECT ARRAY_AGG(DISTINCT COALESCE(mapped_org_role.id::text, mapped_global_role.id::text)) AS role_ids
  FROM directory_role_mappings AS drm
  LEFT JOIN organization_roles AS mapped_org_role
    ON drm.role_urn = 'role:organization:' || mapped_org_role.id::text
    AND mapped_org_role.organization_id = drm.organization_id
    AND mapped_org_role.deleted IS FALSE
    AND mapped_org_role.workos_deleted IS FALSE
  LEFT JOIN global_roles AS mapped_global_role
    ON drm.role_urn = 'role:global:' || mapped_global_role.id::text
    AND mapped_global_role.deleted IS FALSE
    AND mapped_global_role.workos_deleted IS FALSE
  WHERE drm.organization_id = our.organization_id
    AND drm.deleted IS FALSE
    AND COALESCE(mapped_org_role.id, mapped_global_role.id) IS NOT NULL
    AND (
      (
        drm.source_kind = 'group'
        AND EXISTS (
          SELECT 1
          FROM directory_user_group_memberships AS m
          JOIN directory_groups AS dg
            ON dg.id = m.directory_group_id
            AND dg.organization_id = drm.organization_id
            AND dg.deleted IS FALSE
            AND dg.workos_deleted IS FALSE
          WHERE m.directory_user_id = du.id
            AND m.directory_group_id = drm.directory_group_id
            AND m.deleted IS FALSE
        )
      )
      OR (
        drm.source_kind = 'attribute'
        AND du.attributes ->> drm.attribute_key = drm.attribute_value
      )
    )
) mapped_roles ON TRUE
LEFT JOIN LATERAL (
  SELECT
    ARRAY_AGG(DISTINCT COALESCE(organization_roles.id::text, global_roles.id::text))
      FILTER (WHERE COALESCE(organization_roles.id, global_roles.id) IS NOT NULL) AS role_ids,
    MIN(ora.created_at) AS joined_at
  FROM organization_role_assignments AS ora
  LEFT JOIN organization_roles
    ON ora.role_urn = 'role:organization:' || organization_roles.id::text
    AND organization_roles.organization_id = our.organization_id
    AND organization_roles.deleted IS FALSE
    AND organization_roles.workos_deleted IS FALSE
  LEFT JOIN global_roles
    ON ora.role_urn = 'role:global:' || global_roles.id::text
    AND global_roles.deleted IS FALSE
    AND global_roles.workos_deleted IS FALSE
  WHERE ora.organization_id = our.organization_id
    AND ora.workos_user_id = users.workos_id
    AND ora.deleted_at IS NULL
) direct_roles ON TRUE
WHERE our.organization_id = @organization_id
  AND our.deleted IS FALSE
  AND users.deleted_at IS NULL
), matched AS (
  SELECT members.*,
    (@query_text::text <> '' AND
      LOWER(BTRIM(REGEXP_REPLACE(email, '[[:space:]]+', ' ', 'g'))) = @query_text) AS exact_email_match
  FROM members
  WHERE (@role_id::text = '' OR @role_id = ANY(role_ids || directory_role_ids))
    AND (
      @query_text::text = ''
      OR STRPOS(LOWER(BTRIM(REGEXP_REPLACE(display_name, '[[:space:]]+', ' ', 'g'))), @query_text) > 0
      OR STRPOS(LOWER(BTRIM(REGEXP_REPLACE(email, '[[:space:]]+', ' ', 'g'))), @query_text) > 0
      OR EXISTS (
        SELECT 1 FROM organization_roles AS role
        WHERE role.organization_id = @organization_id
          AND role.id::text = ANY(role_ids || directory_role_ids)
          AND STRPOS(LOWER(BTRIM(REGEXP_REPLACE(role.workos_name, '[[:space:]]+', ' ', 'g'))), @query_text) > 0
      )
      OR EXISTS (
        SELECT 1 FROM global_roles AS role
        WHERE role.id::text = ANY(role_ids || directory_role_ids)
          AND STRPOS(LOWER(BTRIM(REGEXP_REPLACE(role.workos_name, '[[:space:]]+', ' ', 'g'))), @query_text) > 0
      )
    )
)
SELECT matched.*,
  COUNT(*) OVER () AS total_matches,
  COUNT(*) FILTER (WHERE exact_email_match) OVER () AS exact_email_matches
FROM matched
ORDER BY exact_email_match DESC, email, id
LIMIT NULLIF(@limit_value::int, 0);

-- name: ListAccessNotificationUsers :many
SELECT
  users.id,
  users.email
FROM organization_user_relationships AS our
JOIN users
  ON users.id = our.user_id
WHERE our.organization_id = @organization_id
  AND our.deleted IS FALSE
  AND users.deleted_at IS NULL
  AND users.email <> ''
ORDER BY users.email, users.id;

-- name: ListActiveOrganizationAdmins :many
-- Returns a best-effort notification audience of active organization
-- administrators and their Loops contact fields. This is not an authorization
-- decision or a delivery guarantee; callers use the admins available when the
-- notification is sent.
-- Resolve roles only through the internal user ID. WorkOS role assignments
-- are not treated as internal authorization state until they are linked.
SELECT DISTINCT
  users.id,
  users.display_name,
  users.email
FROM organization_user_relationships AS our
JOIN users
  ON users.id = our.user_id
JOIN organization_role_assignments AS ora
  ON ora.organization_id = our.organization_id
  AND ora.user_id = users.id
  AND ora.deleted_at IS NULL
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ora.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE our.organization_id = @organization_id
  AND our.deleted IS FALSE
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) = 'admin'
  AND users.deleted_at IS NULL
  AND users.email <> ''
ORDER BY users.email, users.id;

-- name: GetActiveOrganizationAdmin :one
-- Returns one active organization administrator and their Loops contact fields.
-- Resolve roles only through the internal user ID. WorkOS role assignments
-- are not treated as internal authorization state until they are linked.
SELECT DISTINCT
  users.id,
  users.display_name,
  users.email
FROM organization_user_relationships AS our
JOIN users
  ON users.id = our.user_id
JOIN organization_role_assignments AS ora
  ON ora.organization_id = our.organization_id
  AND ora.user_id = users.id
  AND ora.deleted_at IS NULL
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ora.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE our.organization_id = @organization_id
  AND our.user_id = @user_id
  AND our.deleted IS FALSE
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) = 'admin'
  AND users.deleted_at IS NULL
  AND users.email <> '';

-- name: ListMemberRolePrincipalsByWorkosUser :many
SELECT
  COALESCE(organization_roles.workos_slug, global_roles.workos_slug)::text AS role_slug,
  ora.role_urn::text AS principal_urn
FROM organization_role_assignments AS ora
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ora.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE ora.organization_id = @organization_id
  AND ora.workos_user_id = @workos_user_id
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) IS NOT NULL
  AND ora.deleted_at IS NULL
ORDER BY role_slug;

-- name: ListMemberRolePrincipalsByWorkosUsers :many
-- The roles several members hold, in one read, for a role save that works
-- out what each member it assigns gains.
SELECT
  ora.workos_user_id,
  ora.role_urn::text AS principal_urn
FROM organization_role_assignments AS ora
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ora.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE ora.organization_id = @organization_id
  AND ora.workos_user_id = ANY(@workos_user_ids::text[])
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) IS NOT NULL
  AND ora.deleted_at IS NULL
ORDER BY ora.workos_user_id, ora.role_urn;

-- name: ListMemberRolePrincipalsByUser :many
SELECT
  COALESCE(organization_roles.workos_slug, global_roles.workos_slug)::text AS role_slug,
  ora.role_urn::text AS principal_urn
FROM organization_role_assignments AS ora
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ora.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE ora.organization_id = @organization_id
  AND ora.user_id = sqlc.arg(user_id)::text
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) IS NOT NULL
  AND ora.deleted_at IS NULL
ORDER BY role_slug;

-- name: ListMemberPrincipalsByUsers :many
-- Resolve active user and role principals together for a requested set of
-- owners. Roles come from direct assignments and from directory role
-- mappings, with the same rules as ListUserRolePrincipals: the profile is the
-- directory user linked to the member, falling back to an unlinked directory
-- user with the same email, and a mapping applies when its group contains the
-- profile or its attribute value matches it.
WITH active_users AS (
  SELECT users.id AS user_id, users.email
  FROM users
  JOIN organization_user_relationships AS our ON our.user_id = users.id
  WHERE our.organization_id = @organization_id
    AND users.id = ANY(@user_ids::text[])
    AND users.deleted_at IS NULL
    AND our.deleted_at IS NULL
),
profiles AS (
  SELECT DISTINCT ON (active_users.user_id) active_users.user_id, d.id, d.attributes
  FROM active_users
  JOIN directory_users AS d
    ON d.organization_id = @organization_id
    AND d.deleted IS FALSE
    AND d.workos_deleted IS FALSE
    AND (d.user_id = active_users.user_id OR (d.user_id IS NULL AND LOWER(d.email) = LOWER(active_users.email)))
  ORDER BY active_users.user_id, (d.user_id = active_users.user_id) DESC NULLS LAST, d.workos_updated_at DESC, d.id
)
SELECT user_id, ('user:' || user_id)::text AS principal_urn
FROM active_users
UNION
SELECT active_users.user_id, ora.role_urn::text AS principal_urn
FROM active_users
JOIN organization_role_assignments AS ora ON ora.user_id = active_users.user_id
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ora.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE ora.organization_id = @organization_id
  AND ora.deleted_at IS NULL
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) IS NOT NULL
UNION
SELECT profiles.user_id, drm.role_urn::text AS principal_urn
FROM profiles
JOIN directory_role_mappings AS drm
  ON drm.organization_id = @organization_id
  AND drm.deleted IS FALSE
WHERE (
    (
      drm.source_kind = 'group'
      AND EXISTS (
        SELECT 1
        FROM directory_user_group_memberships AS m
        JOIN directory_groups AS dg
          ON dg.id = m.directory_group_id
          AND dg.organization_id = drm.organization_id
          AND dg.deleted IS FALSE
          AND dg.workos_deleted IS FALSE
        WHERE m.directory_user_id = profiles.id
          AND m.directory_group_id = drm.directory_group_id
          AND m.deleted IS FALSE
      )
    )
    OR (
      drm.source_kind = 'attribute'
      AND profiles.attributes ->> drm.attribute_key = drm.attribute_value
    )
  )
  AND (
    EXISTS (
      SELECT 1
      FROM organization_roles AS r
      WHERE drm.role_urn = 'role:organization:' || r.id::text
        AND r.organization_id = drm.organization_id
        AND r.deleted IS FALSE
        AND r.workos_deleted IS FALSE
    )
    OR EXISTS (
      SELECT 1
      FROM global_roles AS g
      WHERE drm.role_urn = 'role:global:' || g.id::text
        AND g.deleted IS FALSE
        AND g.workos_deleted IS FALSE
    )
  );

-- name: ListOrganizationRoleAssignmentRecordsByWorkosUser :many
SELECT
  id,
  organization_id,
  workos_user_id,
  user_id,
  role_urn,
  workos_membership_id,
  workos_updated_at,
  workos_last_event_id,
  created_at,
  updated_at,
  deleted_at
FROM organization_role_assignments
WHERE organization_id = @organization_id
  AND workos_user_id = @workos_user_id
ORDER BY created_at;

-- name: UpsertOrganizationRoleAssignment :execrows
WITH input_role_urn AS (
  SELECT role_urn
  FROM (
    SELECT 'role:organization:' || id::text AS role_urn, 'organization'::text AS role_kind
    FROM organization_roles
    WHERE organization_roles.organization_id = @organization_id
      AND organization_roles.workos_slug = sqlc.arg(workos_role_slug)
      AND organization_roles.deleted IS FALSE
      AND organization_roles.workos_deleted IS FALSE
    UNION ALL
    SELECT 'role:global:' || id::text AS role_urn, 'global'::text AS role_kind
    FROM global_roles
    WHERE global_roles.workos_slug = sqlc.arg(workos_role_slug)
      AND global_roles.deleted IS FALSE
      AND global_roles.workos_deleted IS FALSE
  ) roles
  -- Keep assignment writes aligned with role reads: org roles shadow global roles.
  ORDER BY role_kind DESC
  LIMIT 1
)
INSERT INTO organization_role_assignments (
  organization_id,
  workos_user_id,
  user_id,
  role_urn,
  workos_membership_id,
  workos_updated_at,
  workos_last_event_id
)
SELECT
  @organization_id,
  @workos_user_id,
  @user_id,
  input_role_urn.role_urn,
  @workos_membership_id,
  @workos_updated_at,
  @workos_last_event_id
FROM input_role_urn
ON CONFLICT (organization_id, workos_user_id, role_urn) WHERE deleted_at IS NULL DO UPDATE SET
  user_id = COALESCE(EXCLUDED.user_id, organization_role_assignments.user_id),
  workos_membership_id = EXCLUDED.workos_membership_id,
  workos_updated_at = EXCLUDED.workos_updated_at,
  workos_last_event_id = COALESCE(EXCLUDED.workos_last_event_id, organization_role_assignments.workos_last_event_id),
  updated_at = clock_timestamp();

-- name: ReplaceOrganizationRoleAssignment :one
WITH input_role_urn AS (
  SELECT role_urn
  FROM (
    SELECT 'role:organization:' || id::text AS role_urn, 'organization'::text AS role_kind
    FROM organization_roles
    WHERE organization_roles.organization_id = @organization_id
      AND organization_roles.workos_slug = sqlc.arg(workos_role_slug)
      AND organization_roles.deleted IS FALSE
      AND organization_roles.workos_deleted IS FALSE
    UNION ALL
    SELECT 'role:global:' || id::text AS role_urn, 'global'::text AS role_kind
    FROM global_roles
    WHERE global_roles.workos_slug = sqlc.arg(workos_role_slug)
      AND global_roles.deleted IS FALSE
      AND global_roles.workos_deleted IS FALSE
  ) roles
  -- Keep assignment writes aligned with role reads: org roles shadow global roles.
  ORDER BY role_kind DESC
  LIMIT 1
),
upserted AS (
  INSERT INTO organization_role_assignments (
    organization_id,
    workos_user_id,
    user_id,
    role_urn,
    workos_membership_id,
    workos_updated_at,
    workos_last_event_id
  )
  SELECT
    @organization_id,
    @workos_user_id,
    @user_id,
    input_role_urn.role_urn,
    @workos_membership_id,
    @workos_updated_at,
    @workos_last_event_id
  FROM input_role_urn
  ON CONFLICT (organization_id, workos_user_id, role_urn) WHERE deleted_at IS NULL DO UPDATE SET
    user_id = COALESCE(EXCLUDED.user_id, organization_role_assignments.user_id),
    workos_membership_id = EXCLUDED.workos_membership_id,
    workos_updated_at = EXCLUDED.workos_updated_at,
    workos_last_event_id = COALESCE(EXCLUDED.workos_last_event_id, organization_role_assignments.workos_last_event_id),
    updated_at = clock_timestamp()
  RETURNING role_urn
),
deleted AS (
UPDATE organization_role_assignments
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_role_assignments.organization_id = @organization_id
  AND organization_role_assignments.workos_user_id = @workos_user_id
  AND EXISTS (SELECT 1 FROM upserted)
  AND organization_role_assignments.role_urn NOT IN (SELECT role_urn FROM upserted)
  AND organization_role_assignments.deleted_at IS NULL
  RETURNING 1
)
SELECT COUNT(*)::bigint FROM upserted;

-- name: SoftDeleteAllRoleAssignmentsByWorkosUser :execrows
UPDATE organization_role_assignments
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workos_user_id = @workos_user_id
  AND deleted_at IS NULL;

-- name: ListActiveRoleIDsByWorkosUser :many
SELECT
  COALESCE(organization_roles.id::text, global_roles.id::text, '')::text AS role_id
FROM organization_role_assignments AS ora
LEFT JOIN organization_roles
  ON ora.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ora.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ora.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
WHERE ora.organization_id = @organization_id
  AND ora.workos_user_id = @workos_user_id
  AND COALESCE(organization_roles.id, global_roles.id) IS NOT NULL
  AND ora.deleted_at IS NULL
ORDER BY role_id;

-- name: SoftDeleteRoleAssignmentsBySlug :execrows
-- Soft-deletes all active role assignments matching a specific role slug for a given user.
-- Used when deleting a role to remove just that role's assignments without affecting other roles.
UPDATE organization_role_assignments
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_role_assignments.organization_id = @organization_id
  AND organization_role_assignments.workos_user_id = @workos_user_id
  AND organization_role_assignments.role_urn IN (
    SELECT 'role:organization:' || organization_roles.id::text
    FROM organization_roles
    WHERE organization_roles.organization_id = @organization_id
      AND organization_roles.workos_slug = sqlc.arg(workos_role_slug)
    UNION ALL
    SELECT 'role:global:' || global_roles.id::text
    FROM global_roles
    WHERE global_roles.workos_slug = sqlc.arg(workos_role_slug)
  )
  AND organization_role_assignments.deleted_at IS NULL;

-- name: FindMCPResourceProject :one
-- Resolves the project owning one MCP resource, so a project-scoped grant is
-- checked against the resource's own project rather than any project the
-- caller happens to hold. A gateway server is addressed by its toolset id, a
-- remote or unproxied one by its own id, and an MCP gateway by its meta
-- server id. Tenancy and soft-deletion are decided by the project row in
-- every branch: a toolset outlives the project it belonged to.
SELECT project_id FROM (
  SELECT toolsets.project_id AS project_id
  FROM toolsets
  JOIN projects ON projects.id = toolsets.project_id
  WHERE projects.organization_id = @organization_id
    AND toolsets.id = sqlc.arg(resource_id)::uuid
    AND toolsets.deleted IS FALSE
    AND projects.deleted IS FALSE
  UNION ALL
  SELECT mcp_servers.project_id AS project_id
  FROM mcp_servers
  JOIN projects ON projects.id = mcp_servers.project_id
  WHERE projects.organization_id = @organization_id
    AND mcp_servers.id = sqlc.arg(resource_id)::uuid
    AND mcp_servers.deleted IS FALSE
    AND projects.deleted IS FALSE
  UNION ALL
  SELECT meta_mcp_servers.project_id AS project_id
  FROM meta_mcp_servers
  JOIN projects ON projects.id = meta_mcp_servers.project_id
  WHERE projects.organization_id = @organization_id
    AND meta_mcp_servers.id = sqlc.arg(resource_id)::uuid
    AND meta_mcp_servers.deleted IS FALSE
    AND projects.deleted IS FALSE
) AS owning
LIMIT 1;

-- name: FindMCPResourceProjects :many
-- FindMCPResourceProject for many resources at once; unknown ids are absent.
SELECT resource_id::uuid AS resource_id, project_id::uuid AS project_id FROM (
  SELECT toolsets.id AS resource_id, toolsets.project_id AS project_id
  FROM toolsets
  JOIN projects ON projects.id = toolsets.project_id
  WHERE projects.organization_id = @organization_id
    AND toolsets.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND toolsets.deleted IS FALSE
    AND projects.deleted IS FALSE
  UNION ALL
  SELECT mcp_servers.id AS resource_id, mcp_servers.project_id AS project_id
  FROM mcp_servers
  JOIN projects ON projects.id = mcp_servers.project_id
  WHERE projects.organization_id = @organization_id
    AND mcp_servers.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND mcp_servers.deleted IS FALSE
    AND projects.deleted IS FALSE
  UNION ALL
  SELECT meta_mcp_servers.id AS resource_id, meta_mcp_servers.project_id AS project_id
  FROM meta_mcp_servers
  JOIN projects ON projects.id = meta_mcp_servers.project_id
  WHERE projects.organization_id = @organization_id
    AND meta_mcp_servers.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND meta_mcp_servers.deleted IS FALSE
    AND projects.deleted IS FALSE
) AS owning;

-- name: FindMCPResourceVisibility :one
-- Resolves who may connect to one MCP resource without an access rule, as the
-- same three-valued visibility mcp_servers stores: 'public' endpoints skip the
-- connect check, 'private' ones enforce it, and 'disabled' ones serve nobody.
-- A hosted toolset reads its canonical wrapper's visibility, and one without
-- a wrapper serves nobody; the wrapper row itself reports the same id, and
-- 'disabled' wins between them. A gateway
-- (meta server) is reported as such: it has no connect check of its own, each
-- member server is checked instead. Resources are found by the same
-- identifiers and tenancy rules as FindMCPResourceProject.
SELECT resource_type, visibility FROM (
  SELECT
    'toolset'::text AS resource_type,
    COALESCE(cw.visibility, 'disabled')::text AS visibility,
    2 AS source_rank
  FROM toolsets
  JOIN projects ON projects.id = toolsets.project_id
  -- The canonical wrapper owns a hosted toolset's visibility.
  LEFT JOIN mcp_servers cw ON cw.id = toolsets.id AND cw.toolset_id = toolsets.id AND cw.project_id = toolsets.project_id AND cw.deleted IS FALSE
  WHERE projects.organization_id = @organization_id
    AND toolsets.id = sqlc.arg(resource_id)::uuid
    AND toolsets.deleted IS FALSE
    AND projects.deleted IS FALSE
    -- A server that kept the toolset's id after leaving it answers for that id instead.
    AND NOT EXISTS (
      SELECT 1 FROM mcp_servers kept
      WHERE kept.id = toolsets.id AND kept.project_id = toolsets.project_id AND kept.deleted IS FALSE
        AND kept.toolset_id IS DISTINCT FROM toolsets.id
    )
  UNION ALL
  SELECT 'mcp_server'::text AS resource_type, mcp_servers.visibility::text AS visibility, 1 AS source_rank
  FROM mcp_servers
  JOIN projects ON projects.id = mcp_servers.project_id
  WHERE projects.organization_id = @organization_id
    AND mcp_servers.id = sqlc.arg(resource_id)::uuid
    AND mcp_servers.deleted IS FALSE
    AND projects.deleted IS FALSE
  UNION ALL
  SELECT 'gateway'::text AS resource_type, meta_mcp_servers.visibility::text AS visibility, 0 AS source_rank
  FROM meta_mcp_servers
  JOIN projects ON projects.id = meta_mcp_servers.project_id
  WHERE projects.organization_id = @organization_id
    AND meta_mcp_servers.id = sqlc.arg(resource_id)::uuid
    AND meta_mcp_servers.deleted IS FALSE
    AND projects.deleted IS FALSE
) AS owning
ORDER BY (visibility = 'disabled') DESC, source_rank
LIMIT 1;

-- name: LockResourceAudience :exec
-- Serializes audience saves for one resource, so the version check and the
-- replacement that follows it cannot interleave with another administrator's.
-- The lock is held until the transaction ends.
SELECT pg_advisory_xact_lock(hashtextextended(@organization_id::text || ':' || sqlc.arg(resource_id)::text, 0));

-- name: ListAccessibleMCPServersForUser :many
-- Returns the MCP servers a user can reach, scoped to the user's principals
-- (user:id and their assigned roles).
--
-- Access here means authorization and nothing else. A plugin assignment is
-- distribution — it decides what a server is offered through, not who may call
-- it — and a user blocked by RBAC stays blocked however many plugins carry the
-- server, so plugin membership is deliberately not consulted.
--
-- The shape mirrors the authorization engine's own: a permission is an allow
-- grant for a scope minus a blocked_ grant proving the same server for that
-- scope or for one it implies (see authz/expressions.go): mcp:blocked_write
-- withdraws mcp:write, and mcp:blocked_read withdraws mcp:read and also
-- mcp:write, because a write check honours a read block (see scopeExpansions
-- in authz/scopes.go). mcp:blocked_connect withdraws mcp:connect only;
-- connect is implied by neither read nor write. A grant made directly to the
-- user that names this server outranks a block inherited from a role or
-- user:all, while the user's own blocks always apply (authz/precedence.go).
WITH user_grants AS (
  SELECT
    pg.scope,
    pg.selectors,
    (pg.principal_type = 'user' AND pg.principal_urn <> 'user:all') AS direct
  FROM principal_grants pg
  WHERE pg.organization_id = @organization_id
    AND pg.principal_urn = ANY(@principal_urns::text[])
    AND (pg.expires_at IS NULL OR pg.expires_at > clock_timestamp())
    AND pg.scope IN (
      'mcp:connect', 'mcp:read', 'mcp:write',
      'mcp:blocked_connect', 'mcp:blocked_read', 'mcp:blocked_write'
    )
), servers AS (
  SELECT ms.id, ms.name, ms.slug, ms.project_id, p.slug AS project_slug
  FROM mcp_servers ms
  JOIN projects p ON p.id = ms.project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE
  WHERE ms.deleted IS FALSE
    AND ms.visibility <> 'disabled'
), grant_matches AS (
  -- Each grant paired with the servers its selector proves, so the allow and
  -- the block are matched the same way rather than twice over.
  --
  -- This is Selector.Matches against a server-level check
  -- {resource_kind: mcp, resource_id: <server>, project_id: <project>}: every
  -- dimension the grant names must be the wildcard or equal to the check's
  -- value, and a dimension the check does not constrain (tool, disposition) is
  -- skipped. A project-scoped grant therefore reaches only its own project,
  -- and a tool-scoped grant still proves reach to the server.
  SELECT
    s.id AS server_id,
    ug.scope,
    ug.direct,
    COALESCE(ug.selectors->>'resource_id', '*') <> '*' AS concrete,
    -- Whether this grant would also satisfy StrictMatches, which exclusions
    -- use: every dimension it names must be one the check constrains. A
    -- tool- or disposition-scoped block narrows something inside the server,
    -- so it must not withdraw a server-level permission wholesale.
    NOT EXISTS (
      SELECT 1 FROM jsonb_object_keys(ug.selectors) AS key
      WHERE key NOT IN ('resource_kind', 'resource_id', 'project_id')
    ) AS strict
  FROM servers s
  JOIN user_grants ug ON (
    ug.selectors->>'resource_kind' IN ('*', 'mcp')
    AND ug.selectors->>'resource_id' IN ('*', s.id::text)
    AND (
      ug.selectors->>'project_id' IS NULL
      OR ug.selectors->>'project_id' IN ('*', s.project_id::text)
    )
  )
)
SELECT DISTINCT
  s.id,
  s.name,
  s.slug,
  s.project_id,
  s.project_slug
FROM servers s
JOIN grant_matches allowed
  ON allowed.server_id = s.id
  AND allowed.scope IN ('mcp:connect', 'mcp:read', 'mcp:write')
WHERE NOT EXISTS (
  SELECT 1 FROM grant_matches blocked
  WHERE blocked.server_id = s.id
    AND blocked.strict
    AND (
      blocked.scope = 'mcp:blocked_' || split_part(allowed.scope, ':', 2)
      OR (allowed.scope = 'mcp:write' AND blocked.scope = 'mcp:blocked_read')
    )
    AND (blocked.direct OR NOT (allowed.direct AND allowed.concrete))
)
ORDER BY s.name;

-- name: ListAccessibleSkillsForUser :many
-- Returns the skills a user can reach, scoped to the user's principals
-- (user:id and their assigned roles).
--
-- Authorization only, on the same terms as the MCP query above: a skill
-- distributed to a plugin the user holds is still unreachable if RBAC does not
-- allow it, so distribution is not consulted. Principal precedence also
-- matches: a direct grant naming the skill outranks an inherited block.
--
-- Blocks pair with allows by scope: skill:blocked_read withdraws skill:read and
-- also skill:write, because a write check honours a read block (see
-- scopeExpansions in authz/scopes.go), and skill:blocked_write withdraws
-- skill:write. Callers read the result as "skills this user can reach", which
-- is the skill:read check, and the engine does not withdraw that on
-- skill:blocked_write. So a user whose only grant is skill:write, blocked by
-- skill:blocked_write, is left out here although the engine lets them read the
-- skill. That case is kept as it was until list and single-skill access are
-- reconciled.
WITH user_grants AS (
  SELECT
    pg.scope,
    pg.selectors,
    (pg.principal_type = 'user' AND pg.principal_urn <> 'user:all') AS direct
  FROM principal_grants pg
  WHERE pg.organization_id = @organization_id
    AND pg.principal_urn = ANY(@principal_urns::text[])
    AND (pg.expires_at IS NULL OR pg.expires_at > clock_timestamp())
    AND pg.scope IN (
      'skill:read', 'skill:write',
      'skill:blocked_read', 'skill:blocked_write'
    )
), candidate_skills AS (
  SELECT s.id, s.name, s.display_name, s.project_id, p.slug AS project_slug
  FROM skills s
  JOIN projects p ON p.id = s.project_id AND p.organization_id = @organization_id AND p.deleted IS FALSE
  WHERE s.archived_at IS NULL
), grant_matches AS (
  -- Selector.Matches against {resource_kind: skill, resource_id: <skill>}.
  -- A skill scope permits no dimensions beyond those two (see
  -- authz.allowedSelectorKeys), so there is no project_id to honour here and
  -- no narrower block that could fail StrictMatches — the wildcard and the
  -- per-skill grant are the only shapes a skill grant can take.
  SELECT
    cs.id AS skill_id,
    ug.scope,
    ug.direct,
    COALESCE(ug.selectors->>'resource_id', '*') <> '*' AS concrete
  FROM candidate_skills cs
  JOIN user_grants ug ON (
    ug.selectors->>'resource_kind' IN ('*', 'skill')
    AND ug.selectors->>'resource_id' IN ('*', cs.id::text)
  )
)
SELECT DISTINCT
  cs.id,
  cs.name,
  cs.display_name,
  cs.project_id,
  cs.project_slug
FROM candidate_skills cs
JOIN grant_matches allowed
  ON allowed.skill_id = cs.id
  AND allowed.scope IN ('skill:read', 'skill:write')
WHERE NOT EXISTS (
  SELECT 1 FROM grant_matches blocked
  WHERE blocked.skill_id = cs.id
    AND (
      blocked.scope = 'skill:blocked_read'
      OR (blocked.scope = 'skill:blocked_write' AND allowed.scope = 'skill:write')
    )
    AND (blocked.direct OR NOT (allowed.direct AND allowed.concrete))
)
-- SELECT DISTINCT only permits ORDER BY over selected columns, and
-- skills.display_name is NOT NULL, so the coalesce it replaced never fell back.
ORDER BY cs.display_name, cs.name;
-- Agent role membership. Agents have no WorkOS identity, so these assignments
-- are local only and are never reconciled outward. The role joins mirror the
-- member queries above so a deleted role stops granting membership the moment
-- it is deleted, without a foreign key on role_urn.

-- name: ListAgentRoleAssignments :many
SELECT
  ara.agent_id,
  ara.role_urn::text AS principal_urn,
  COALESCE(organization_roles.workos_slug, global_roles.workos_slug)::text AS role_slug
FROM agent_role_assignments AS ara
LEFT JOIN organization_roles
  ON ara.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ara.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ara.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
JOIN agents
  ON agents.organization_id = ara.organization_id
  AND agents.id = ara.agent_id
  AND agents.deleted IS FALSE
WHERE ara.organization_id = @organization_id
  AND ara.deleted_at IS NULL
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) IS NOT NULL
ORDER BY principal_urn, ara.agent_id;

-- name: ListAgentRolePrincipals :many
-- The role principals one agent holds. Used on the request path to widen an
-- agent's own policy with the grants of the roles it belongs to.
SELECT ara.role_urn::text AS principal_urn
FROM agent_role_assignments AS ara
LEFT JOIN organization_roles
  ON ara.role_urn = 'role:organization:' || organization_roles.id::text
  AND organization_roles.organization_id = ara.organization_id
  AND organization_roles.deleted IS FALSE
  AND organization_roles.workos_deleted IS FALSE
LEFT JOIN global_roles
  ON ara.role_urn = 'role:global:' || global_roles.id::text
  AND global_roles.deleted IS FALSE
  AND global_roles.workos_deleted IS FALSE
JOIN agents
  ON agents.organization_id = ara.organization_id
  AND agents.id = ara.agent_id
  AND agents.deleted IS FALSE
WHERE ara.organization_id = @organization_id
  AND ara.agent_id = @agent_id
  AND ara.deleted_at IS NULL
  AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) IS NOT NULL
ORDER BY principal_urn;

-- name: ListAssignableAgents :many
-- Agents that may be named in a role or resource audience. Suspended and
-- revoked agents keep the assignments they already hold, but cannot be given
-- new ones, so lifecycle is filtered here rather than at the call site.
SELECT id, name
FROM agents
WHERE organization_id = @organization_id
  AND deleted IS FALSE
  AND suspended_at IS NULL
  AND revoked_at IS NULL
ORDER BY LOWER(name), id;

-- name: UpsertAgentRoleAssignment :execrows
INSERT INTO agent_role_assignments (organization_id, agent_id, role_urn)
SELECT @organization_id, agents.id, sqlc.arg(role_urn)::text
FROM agents
WHERE agents.organization_id = @organization_id
  AND agents.id = @agent_id
  AND agents.deleted IS FALSE
ON CONFLICT (organization_id, agent_id, role_urn) WHERE deleted_at IS NULL DO UPDATE SET
  updated_at = clock_timestamp();

-- name: SoftDeleteAgentRoleAssignmentsExcept :exec
-- Removes the role from every agent not in the retained set, so one write can
-- express the complete agent membership of a role.
UPDATE agent_role_assignments
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND role_urn = sqlc.arg(role_urn)::text
  AND deleted_at IS NULL
  AND NOT (agent_id = ANY(@retained_agent_ids::uuid[]));

-- name: SoftDeleteAgentRoleAssignmentsByRole :exec
UPDATE agent_role_assignments
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND role_urn = sqlc.arg(role_urn)::text
  AND deleted_at IS NULL;

-- name: ListAgentNames :many
-- Every agent a rule or assignment can still name, including suspended and
-- revoked ones. Those keep the access they already hold, so a surface that
-- resolved names from the assignable set alone would render them as deleted.
SELECT id, name
FROM agents
WHERE organization_id = @organization_id
  AND deleted IS FALSE
ORDER BY LOWER(name), id;

-- name: LockAgentRoleAssignments :exec
-- Serializes agent membership writes for one role, so a read-then-replace
-- cannot interleave with another administrator's. Held until the transaction
-- ends. The role row lock is not enough on its own: a system role lives in
-- global_roles and has no per-organization row to lock.
SELECT pg_advisory_xact_lock(hashtextextended(@organization_id::text || ':' || sqlc.arg(role_urn)::text, 0));

-- name: LockDirectoryRoleMappingSource :exec
-- Serializes mapping writes for one group or attribute value, so the prior
-- role read before an upsert is still current when the upsert lands. Row
-- locks cannot do this for a first-time mapping, which has no row yet. Held
-- until the transaction ends.
SELECT pg_advisory_xact_lock(hashtextextended('access.directory_role_mapping:' || sqlc.arg(source_key)::text, 0));

-- name: ListUserRolePrincipals :many
-- Every role principal a member holds, in one read: direct role assignments
-- first (the same rows as ListMemberRolePrincipalsByUser), then roles granted
-- through directory role mappings. A mapping applies when its group contains
-- the member's directory profile, or its attribute value matches it. The
-- profile is the directory user linked to the member, falling back to an
-- unlinked directory user with the same email. A profile linked to another
-- user never matches. Mappings that point at a deleted role are skipped. Callers
-- dedupe roles that come from both sources; from_directory_mapping tells the
-- two apart.
WITH direct AS (
  SELECT
    COALESCE(organization_roles.workos_slug, global_roles.workos_slug)::text AS role_slug,
    ora.role_urn::text AS principal_urn
  FROM organization_role_assignments AS ora
  LEFT JOIN organization_roles
    ON ora.role_urn = 'role:organization:' || organization_roles.id::text
    AND organization_roles.organization_id = ora.organization_id
    AND organization_roles.deleted IS FALSE
    AND organization_roles.workos_deleted IS FALSE
  LEFT JOIN global_roles
    ON ora.role_urn = 'role:global:' || global_roles.id::text
    AND global_roles.deleted IS FALSE
    AND global_roles.workos_deleted IS FALSE
  WHERE ora.organization_id = @organization_id
    AND ora.user_id = sqlc.arg(user_id)::text
    AND COALESCE(organization_roles.workos_slug, global_roles.workos_slug) IS NOT NULL
    AND ora.deleted_at IS NULL
),
member AS (
  SELECT u.id, u.email
  FROM users AS u
  WHERE u.id = sqlc.arg(user_id)::text
),
profile AS (
  SELECT d.id, d.attributes
  FROM directory_users AS d
  CROSS JOIN member
  WHERE d.organization_id = @organization_id
    AND d.deleted IS FALSE
    AND d.workos_deleted IS FALSE
    AND (d.user_id = member.id OR (d.user_id IS NULL AND LOWER(d.email) = LOWER(member.email)))
  ORDER BY (d.user_id = member.id) DESC NULLS LAST, d.workos_updated_at DESC, d.id
  LIMIT 1
),
mapped AS (
  SELECT DISTINCT drm.role_urn::text AS principal_urn
  FROM directory_role_mappings AS drm
  CROSS JOIN profile
  WHERE drm.organization_id = @organization_id
    AND drm.deleted IS FALSE
    AND (
      (
        drm.source_kind = 'group'
        AND EXISTS (
          SELECT 1
          FROM directory_user_group_memberships AS m
          JOIN directory_groups AS dg
            ON dg.id = m.directory_group_id
            AND dg.organization_id = drm.organization_id
            AND dg.deleted IS FALSE
            AND dg.workos_deleted IS FALSE
          WHERE m.directory_user_id = profile.id
            AND m.directory_group_id = drm.directory_group_id
            AND m.deleted IS FALSE
        )
      )
      OR (
        drm.source_kind = 'attribute'
        AND profile.attributes ->> drm.attribute_key = drm.attribute_value
      )
    )
    AND (
      EXISTS (
        SELECT 1
        FROM organization_roles AS r
        WHERE drm.role_urn = 'role:organization:' || r.id::text
          AND r.organization_id = drm.organization_id
          AND r.deleted IS FALSE
          AND r.workos_deleted IS FALSE
      )
      OR EXISTS (
        SELECT 1
        FROM global_roles AS g
        WHERE drm.role_urn = 'role:global:' || g.id::text
          AND g.deleted IS FALSE
          AND g.workos_deleted IS FALSE
      )
    )
)
SELECT
  principal_urn::text AS principal_urn,
  (source_rank = 1)::boolean AS from_directory_mapping
FROM (
  SELECT 0 AS source_rank, role_slug AS sort_key, principal_urn FROM direct
  UNION ALL
  SELECT 1 AS source_rank, principal_urn AS sort_key, principal_urn FROM mapped
) AS roles
ORDER BY source_rank, sort_key;

-- name: ListUserDirectoryRoleMappingSources :many
-- The directory role mappings that currently give a member each of their
-- mapped roles: one row per matching mapping, so a role reached through two
-- groups is listed twice. The profile and matching rules are the same as the
-- mapped half of ListUserRolePrincipals, which decides the roles themselves;
-- this read only says where they came from.
WITH member AS (
  SELECT u.id, u.email
  FROM users AS u
  WHERE u.id = sqlc.arg(user_id)::text
),
profile AS (
  SELECT d.id, d.attributes
  FROM directory_users AS d
  CROSS JOIN member
  WHERE d.organization_id = @organization_id
    AND d.deleted IS FALSE
    AND d.workos_deleted IS FALSE
    AND (d.user_id = member.id OR (d.user_id IS NULL AND LOWER(d.email) = LOWER(member.email)))
  ORDER BY (d.user_id = member.id) DESC NULLS LAST, d.workos_updated_at DESC, d.id
  LIMIT 1
)
SELECT
  drm.role_urn::text AS role_urn,
  drm.source_kind,
  dg.name AS directory_group_name,
  drm.attribute_key,
  drm.attribute_value
FROM directory_role_mappings AS drm
CROSS JOIN profile
LEFT JOIN directory_groups AS dg
  ON dg.id = drm.directory_group_id
  AND dg.organization_id = drm.organization_id
  AND dg.deleted IS FALSE
  AND dg.workos_deleted IS FALSE
WHERE drm.organization_id = @organization_id
  AND drm.deleted IS FALSE
  AND (
    (
      drm.source_kind = 'group'
      AND dg.id IS NOT NULL
      AND EXISTS (
        SELECT 1
        FROM directory_user_group_memberships AS m
        WHERE m.directory_user_id = profile.id
          AND m.directory_group_id = drm.directory_group_id
          AND m.deleted IS FALSE
      )
    )
    OR (
      drm.source_kind = 'attribute'
      AND profile.attributes ->> drm.attribute_key = drm.attribute_value
    )
  )
ORDER BY drm.role_urn, drm.source_kind, dg.name, drm.attribute_key, drm.attribute_value, drm.id;

-- name: ListAccessMemberDirectoryRoleSources :many
-- For every active member, the directory role mappings that currently give
-- them a role: one row per member and matching mapping, so a role reached
-- through two groups is listed twice. This is the batch form of
-- ListUserDirectoryRoleMappingSources: each member's directory profile is
-- chosen and matched the same way as in ListUserRolePrincipals, and mappings
-- that point at a deleted role are skipped, as in the mapped half of
-- ListAccessMembers.
WITH members AS (
  SELECT u.id, u.email
  FROM users AS u
  JOIN organization_user_relationships AS our
    ON our.user_id = u.id
    AND our.organization_id = @organization_id
    AND our.deleted IS FALSE
  WHERE u.deleted_at IS NULL
),
profiles AS (
  SELECT members.id AS user_id, p.id AS directory_user_id, p.attributes
  FROM members
  CROSS JOIN LATERAL (
    SELECT d.id, d.attributes
    FROM directory_users AS d
    WHERE d.organization_id = @organization_id
      AND d.deleted IS FALSE
      AND d.workos_deleted IS FALSE
      AND (d.user_id = members.id OR (d.user_id IS NULL AND LOWER(d.email) = LOWER(members.email)))
    ORDER BY (d.user_id = members.id) DESC NULLS LAST, d.workos_updated_at DESC, d.id
    LIMIT 1
  ) AS p
)
SELECT
  profiles.user_id::text AS user_id,
  COALESCE(mapped_org_role.id::text, mapped_global_role.id::text)::text AS role_id,
  drm.id AS mapping_id,
  drm.source_kind,
  drm.directory_group_id
FROM directory_role_mappings AS drm
JOIN profiles
  ON (
    drm.source_kind = 'group'
    AND EXISTS (
      SELECT 1
      FROM directory_user_group_memberships AS m
      JOIN directory_groups AS dg
        ON dg.id = m.directory_group_id
        AND dg.organization_id = drm.organization_id
        AND dg.deleted IS FALSE
        AND dg.workos_deleted IS FALSE
      WHERE m.directory_user_id = profiles.directory_user_id
        AND m.directory_group_id = drm.directory_group_id
        AND m.deleted IS FALSE
    )
  )
  OR (
    drm.source_kind = 'attribute'
    AND profiles.attributes ->> drm.attribute_key = drm.attribute_value
  )
LEFT JOIN organization_roles AS mapped_org_role
  ON drm.role_urn = 'role:organization:' || mapped_org_role.id::text
  AND mapped_org_role.organization_id = drm.organization_id
  AND mapped_org_role.deleted IS FALSE
  AND mapped_org_role.workos_deleted IS FALSE
LEFT JOIN global_roles AS mapped_global_role
  ON drm.role_urn = 'role:global:' || mapped_global_role.id::text
  AND mapped_global_role.deleted IS FALSE
  AND mapped_global_role.workos_deleted IS FALSE
WHERE drm.organization_id = @organization_id
  AND drm.deleted IS FALSE
  AND COALESCE(mapped_org_role.id, mapped_global_role.id) IS NOT NULL
ORDER BY profiles.user_id, role_id, drm.source_kind, drm.id;

-- name: ListDirectoryMappedRoleMemberCounts :many
-- Per role, the active members who hold it only through a directory role
-- mapping. Members with a live direct assignment of the same role are left
-- out, so callers add this to the direct member count. Each member's
-- directory profile is chosen the same way as in ListUserRolePrincipals.
-- A NULL role_urns counts every role; otherwise only the listed ones.
WITH members AS (
  SELECT u.id, u.email
  FROM users AS u
  JOIN organization_user_relationships AS our
    ON our.user_id = u.id
    AND our.organization_id = @organization_id
    AND our.deleted_at IS NULL
  WHERE u.deleted_at IS NULL
),
profiles AS (
  SELECT members.id AS user_id, p.id AS directory_user_id, p.attributes
  FROM members
  CROSS JOIN LATERAL (
    SELECT d.id, d.attributes
    FROM directory_users AS d
    WHERE d.organization_id = @organization_id
      AND d.deleted IS FALSE
      AND d.workos_deleted IS FALSE
      AND (d.user_id = members.id OR (d.user_id IS NULL AND LOWER(d.email) = LOWER(members.email)))
    ORDER BY (d.user_id = members.id) DESC NULLS LAST, d.workos_updated_at DESC, d.id
    LIMIT 1
  ) AS p
)
SELECT
  drm.role_urn::text AS role_urn,
  COUNT(DISTINCT profiles.user_id)::bigint AS member_count
FROM directory_role_mappings AS drm
JOIN profiles
  ON (
    drm.source_kind = 'group'
    AND EXISTS (
      SELECT 1
      FROM directory_user_group_memberships AS m
      JOIN directory_groups AS dg
        ON dg.id = m.directory_group_id
        AND dg.organization_id = drm.organization_id
        AND dg.deleted IS FALSE
        AND dg.workos_deleted IS FALSE
      WHERE m.directory_user_id = profiles.directory_user_id
        AND m.directory_group_id = drm.directory_group_id
        AND m.deleted IS FALSE
    )
  )
  OR (
    drm.source_kind = 'attribute'
    AND profiles.attributes ->> drm.attribute_key = drm.attribute_value
  )
WHERE drm.organization_id = @organization_id
  AND drm.deleted IS FALSE
  AND (sqlc.narg(role_urns)::text[] IS NULL OR drm.role_urn = ANY(sqlc.narg(role_urns)::text[]))
  AND NOT EXISTS (
    SELECT 1
    FROM organization_role_assignments AS ora
    WHERE ora.organization_id = drm.organization_id
      AND ora.role_urn = drm.role_urn
      AND ora.user_id = profiles.user_id
      AND ora.deleted_at IS NULL
  )
GROUP BY drm.role_urn;

-- name: ListDirectoryRoleMappings :many
SELECT
  drm.id,
  drm.source_kind,
  drm.directory_group_id,
  dg.name AS directory_group_name,
  drm.attribute_key,
  drm.attribute_value,
  -- A missing source matches nobody: a group mapping whose group is gone or
  -- tombstoned, or an attribute mapping no live directory user carries. The
  -- group name is still returned so the mapping can be recognised.
  (
    CASE
      WHEN drm.source_kind = 'group' THEN
        dg.id IS NULL OR dg.deleted OR dg.workos_deleted
      ELSE NOT EXISTS (
        SELECT 1
        FROM directory_users AS du
        WHERE du.organization_id = drm.organization_id
          AND du.deleted IS FALSE
          AND du.workos_deleted IS FALSE
          AND du.attributes ->> drm.attribute_key = drm.attribute_value
      )
    END
  )::boolean AS source_missing,
  drm.role_urn,
  drm.created_at,
  drm.updated_at
FROM directory_role_mappings AS drm
LEFT JOIN directory_groups AS dg
  ON dg.id = drm.directory_group_id
  AND dg.organization_id = drm.organization_id
WHERE drm.organization_id = @organization_id
  AND drm.deleted IS FALSE
ORDER BY drm.source_kind, dg.name, drm.attribute_key, drm.attribute_value, drm.id;

-- name: InsertDirectoryGroupRoleMapping :one
INSERT INTO directory_role_mappings (
  organization_id,
  source_kind,
  directory_group_id,
  role_urn
)
VALUES (
  @organization_id,
  'group',
  @directory_group_id,
  @role_urn
)
RETURNING id, role_urn, created_at, updated_at;

-- name: InsertDirectoryAttributeRoleMapping :one
INSERT INTO directory_role_mappings (
  organization_id,
  source_kind,
  attribute_key,
  attribute_value,
  role_urn
)
VALUES (
  @organization_id,
  'attribute',
  @attribute_key,
  @attribute_value,
  @role_urn
)
RETURNING id, role_urn, created_at, updated_at;

-- name: ListLiveDirectoryRoleMappingsForSource :many
SELECT id, role_urn, created_at, updated_at
FROM directory_role_mappings
WHERE organization_id = @organization_id
  AND deleted IS FALSE
  AND (
    (sqlc.narg('directory_group_id')::uuid IS NOT NULL AND directory_group_id = sqlc.narg('directory_group_id')::uuid)
    OR (
      sqlc.narg('attribute_key')::text IS NOT NULL
      AND attribute_key = sqlc.narg('attribute_key')::text
      AND attribute_value = sqlc.narg('attribute_value')::text
    )
  )
ORDER BY role_urn
FOR UPDATE;

-- name: ListLiveDirectoryMappingRoles :many
WITH live_global_roles AS (
  SELECT ('role:global:' || id::text)::text AS role_urn
  FROM global_roles
  WHERE ('role:global:' || id::text) = ANY(@role_urns::text[])
    AND deleted IS FALSE
    AND workos_deleted IS FALSE
  ORDER BY id
  FOR SHARE
), live_organization_roles AS (
  SELECT ('role:organization:' || id::text)::text AS role_urn
  FROM organization_roles
  WHERE organization_id = @organization_id
    AND ('role:organization:' || id::text) = ANY(@role_urns::text[])
    AND deleted IS FALSE
    AND workos_deleted IS FALSE
  ORDER BY id
  FOR SHARE
)
SELECT role_urn FROM live_global_roles
UNION ALL
SELECT role_urn FROM live_organization_roles;

-- name: GetDirectoryRoleMappingGroupSource :one
SELECT name, deleted, workos_deleted
FROM directory_groups
WHERE id = @id
  AND organization_id = @organization_id
FOR SHARE;

-- name: GetActiveDirectoryGroupName :one
SELECT name
FROM directory_groups
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
  AND workos_deleted IS FALSE;

-- name: GetDirectoryRoleMapping :one
SELECT id, source_kind, directory_group_id, attribute_key, attribute_value, role_urn
FROM directory_role_mappings
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE;

-- name: CheckDirectoryRoleInventoryOperator :one
SELECT id FROM users
WHERE id = @id AND admin IS TRUE AND deleted_at IS NULL
FOR SHARE;

-- name: GetDirectoryRoleInventoryOrganization :one
SELECT workos_id FROM organization_metadata
WHERE id = @id AND disabled_at IS NULL
FOR SHARE;

-- name: ListDirectoryRoleInventoryRoles :many
SELECT workos_slug::text AS role_slug, ('role:organization:' || id::text)::text AS role_urn
FROM organization_roles
WHERE organization_id = @organization_id AND deleted IS FALSE AND workos_deleted IS FALSE
  AND workos_slug = ANY(@role_slugs::text[])
UNION ALL
SELECT workos_slug::text AS role_slug, ('role:global:' || id::text)::text AS role_urn
FROM global_roles
WHERE deleted IS FALSE AND workos_deleted IS FALSE
  AND workos_slug = ANY(@role_slugs::text[])
ORDER BY role_slug, role_urn;

-- name: ListDirectoryRoleInventoryGroups :many
SELECT id, workos_directory_group_id
FROM directory_groups
WHERE organization_id = @organization_id AND deleted IS FALSE AND workos_deleted IS FALSE
  AND workos_directory_group_id = ANY(@workos_group_ids::text[])
ORDER BY id;

-- name: ListDirectoryRoleInventoryMembers :many
SELECT u.id
FROM organization_user_relationships AS m
JOIN users AS u ON u.id = m.user_id AND u.deleted_at IS NULL
WHERE m.organization_id = @organization_id AND m.deleted IS FALSE
ORDER BY u.id;

-- name: DeleteDirectoryRoleMapping :execrows
UPDATE directory_role_mappings
SET deleted_at = clock_timestamp(),
  updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE;

-- name: GetRemoteSessionRowDigestFixture :one
-- Test fixture: a digest of the whole stored row, so a test can prove it was
-- not touched without reading any credential value.
SELECT md5(row_to_json(s)::text) AS row_digest FROM remote_sessions s WHERE s.id = @id;
-- name: ListManagedAssistantAgentIDs :many
-- The requested agents that are currently bound to a project's managed
-- assistant. Only these agents may hold organization-wide read policy; every
-- other agent has org:read filtered out of its runtime policy.
SELECT aab.agent_id::uuid AS agent_id
FROM assistant_agent_bindings AS aab
JOIN project_managed_assistants AS pma
  ON pma.project_id = aab.project_id
  AND pma.assistant_id = aab.assistant_id
JOIN assistants
  ON assistants.id = aab.assistant_id
  AND assistants.project_id = aab.project_id
  AND assistants.organization_id = aab.organization_id
  AND assistants.deleted IS FALSE
JOIN projects
  ON projects.id = aab.project_id
  AND projects.organization_id = aab.organization_id
  AND projects.deleted IS FALSE
JOIN agents
  ON agents.id = aab.agent_id
  AND agents.organization_id = aab.organization_id
  AND agents.project_id = aab.project_id
  AND agents.deleted IS FALSE
WHERE aab.organization_id = @organization_id
  AND aab.deleted IS FALSE
  AND aab.agent_id = ANY(@agent_ids::uuid[]);

-- name: ExpireLapsedAccessRequest :exec
-- Marks the requester's pending request for this access expired once its
-- window has passed, so a new request for the same access can be stored.
UPDATE access_requests
SET
  status = 'expired',
  resource_name = sqlc.narg(resource_name),
  updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND requester_user_id = @requester_user_id
  AND scope = @scope
  AND selector = @selector
  AND status = 'pending'
  AND expires_at <= clock_timestamp()
  AND deleted IS FALSE;

-- name: InsertAccessRequest :one
-- Stores a pending request. Returns no row when the requester already has a
-- pending request for the same access; the caller loads that one instead.
INSERT INTO access_requests (organization_id, requester_user_id, scope, selector, resource_name, message, challenge_ids, requested_duration_seconds, requested_until, expires_at)
VALUES (@organization_id, @requester_user_id, @scope, @selector, sqlc.narg(resource_name), sqlc.narg(message), @challenge_ids, sqlc.narg(requested_duration_seconds), sqlc.narg(requested_until), @expires_at)
ON CONFLICT (organization_id, requester_user_id, scope, selector) WHERE deleted IS FALSE AND status = 'pending'
DO NOTHING
RETURNING *;

-- name: GetPendingAccessRequest :one
SELECT *
FROM access_requests
WHERE organization_id = @organization_id
  AND requester_user_id = @requester_user_id
  AND scope = @scope
  AND selector = @selector
  AND status = 'pending'
  AND deleted IS FALSE;

-- name: GetAccessRequest :one
SELECT sqlc.embed(access_requests), principal_grants.expires_at AS grant_expires_at
FROM access_requests
LEFT JOIN principal_grants
  ON principal_grants.id = access_requests.temporary_grant_id
  AND principal_grants.organization_id = access_requests.organization_id
WHERE access_requests.organization_id = @organization_id
  AND access_requests.id = @id
  AND access_requests.deleted IS FALSE;

-- name: GetAccessRequestForUpdate :one
-- Locks one request so a decision or withdrawal sees the state it changes.
SELECT *
FROM access_requests
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE
FOR UPDATE;

-- name: ListAccessRequests :many
-- Lists an organization's requests, newest first. A pending request whose
-- window has passed counts as expired for the status filter.
SELECT sqlc.embed(access_requests), principal_grants.expires_at AS grant_expires_at
FROM access_requests
LEFT JOIN principal_grants
  ON principal_grants.id = access_requests.temporary_grant_id
  AND principal_grants.organization_id = access_requests.organization_id
WHERE access_requests.organization_id = @organization_id
  AND access_requests.deleted IS FALSE
  AND (sqlc.narg(requester_user_id)::text IS NULL OR access_requests.requester_user_id = sqlc.narg(requester_user_id)::text)
  AND (
    sqlc.narg(status)::text IS NULL
    OR (CASE
          WHEN access_requests.status = 'pending' AND access_requests.expires_at <= clock_timestamp() THEN 'expired'
          ELSE access_requests.status
        END) = sqlc.narg(status)::text
  )
ORDER BY access_requests.created_at DESC, access_requests.id DESC
LIMIT @max_rows;

-- name: DecideAccessRequest :one
-- Records a decision on a pending request and persists its verified label.
UPDATE access_requests
SET
  status = @status,
  resource_name = sqlc.narg(resource_name),
  decided_by_user_id = @decided_by_user_id,
  decided_via = @decided_via,
  decided_at = clock_timestamp(),
  temporary_grant_id = sqlc.narg(temporary_grant_id),
  challenge_ids = @challenge_ids,
  updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND id = @id
  AND status = 'pending'
  AND deleted IS FALSE
RETURNING *;

-- name: WithdrawAccessRequest :one
UPDATE access_requests
SET
  status = 'withdrawn',
  resource_name = sqlc.narg(resource_name),
  updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND id = @id
  AND requester_user_id = @requester_user_id
  AND status = 'pending'
  AND deleted IS FALSE
RETURNING *;

-- name: ListAccessRequestPeople :many
-- Names the requesters and deciders a list of requests mentions.
SELECT id, display_name, email
FROM users
WHERE id = ANY(@ids::text[]);

-- name: InsertAccessRequestMessage :one
-- Records a notification sent for an access request. One per recipient and
-- provider, so a retried send that already recorded its message inserts
-- nothing.
INSERT INTO access_request_messages (
  organization_id
  , access_request_id
  , provider
  , kind
  , recipient_user_id
  , slack_team_id
  , slack_user_id
  , slack_channel_id
  , slack_message_ts
) VALUES (
  @organization_id
  , @access_request_id
  , @provider
  , @kind
  , @recipient_user_id
  , @slack_team_id
  , @slack_user_id
  , @slack_channel_id
  , @slack_message_ts
)
ON CONFLICT (access_request_id, provider, recipient_user_id) WHERE deleted IS FALSE DO NOTHING
RETURNING *;

-- name: ListAccessRequestMessages :many
SELECT *
FROM access_request_messages
WHERE organization_id = @organization_id
  AND access_request_id = @access_request_id
  AND deleted IS FALSE
ORDER BY created_at, id;

-- name: GetAccessRequestMessageBySlackMessage :one
-- Resolves a Slack click to the DM it was made on. Slack signs the click, and
-- the click names its workspace, channel and message, so this lookup is not
-- tenant-scoped; the row it returns carries the tenant. A DM in a workspace
-- the organization has since disconnected finds no row.
SELECT sqlc.embed(m)
FROM access_request_messages m
JOIN slack_directory_connections c
  ON c.organization_id = m.organization_id
  AND c.slack_team_id = m.slack_team_id
  AND c.disconnected_at IS NULL
WHERE m.provider = 'slack'
  AND m.slack_team_id = @slack_team_id
  AND m.slack_channel_id = @slack_channel_id
  AND m.slack_message_ts = @slack_message_ts
  AND m.deleted IS FALSE
ORDER BY m.created_at, m.id
LIMIT 1;

-- name: FindAccessRequestProjectNames :many
-- Resolves display names of live projects in the organization.
SELECT
  id::text AS id,
  name::text AS name,
  TRUE AS is_project
FROM projects
WHERE organization_id = @organization_id
  AND id = ANY(sqlc.arg(resource_ids)::uuid[])
  AND deleted IS FALSE;

-- name: FindAccessRequestMCPServerNames :many
-- Resolves display names and read-permission metadata for concrete MCP
-- resources (server, toolset, gateway) inside the organization for scopes that
-- check endpoint admission (such as mcp:connect). Bare project IDs are
-- excluded. A server is named by its own name, then its slug, then its id, the
-- label members see for it when they connect, never by a backing toolset or
-- upstream server.
SELECT DISTINCT ON (id)
  id::text AS id,
  grant_id::text AS grant_id,
  name::text AS name,
  project_id::text AS project_id,
  is_gateway::boolean AS is_gateway,
  FALSE AS is_project
FROM (
  SELECT
    ms.id::text AS id,
    COALESCE(ms.toolset_id, ms.id)::text AS grant_id,
    COALESCE(NULLIF(ms.name, ''), NULLIF(ms.slug, ''), ms.id::text)::text AS name,
    ms.project_id::text AS project_id,
    FALSE AS is_gateway,
    0 AS source_rank
  FROM mcp_servers ms
  JOIN projects p ON p.id = ms.project_id
  WHERE p.organization_id = @organization_id
    AND ms.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND ms.deleted IS FALSE
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    t.id::text AS id,
    t.id::text AS grant_id,
    t.name::text AS name,
    t.project_id::text AS project_id,
    FALSE AS is_gateway,
    1 AS source_rank
  FROM toolsets t
  JOIN projects p ON p.id = t.project_id
  WHERE p.organization_id = @organization_id
    AND t.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND t.deleted IS FALSE
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    mms.id::text AS id,
    mms.id::text AS grant_id,
    mms.name::text AS name,
    mms.project_id::text AS project_id,
    TRUE AS is_gateway,
    2 AS source_rank
  FROM meta_mcp_servers mms
  JOIN projects p ON p.id = mms.project_id
  WHERE p.organization_id = @organization_id
    AND mms.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND mms.deleted IS FALSE
    AND p.deleted IS FALSE
) AS found
ORDER BY id, source_rank;

-- name: FindAccessRequestMCPResourceNames :many
-- Resolves display names, canonical management grant IDs, and read-permission
-- metadata for MCP resources (server, toolset, gateway) or project collections
-- inside the organization. Toolset-backed MCP servers resolve canonical_id to
-- their backing toolset ID to match MCP management authorization.
SELECT DISTINCT ON (id)
  id::text AS id,
  canonical_id::text AS canonical_id,
  name::text AS name,
  project_id::text AS project_id,
  is_gateway::boolean AS is_gateway,
  is_project::boolean AS is_project
FROM (
  SELECT
    ms.id::text AS id,
    COALESCE(ms.toolset_id, ms.id)::text AS canonical_id,
    COALESCE(
      ms.name,
      t.name,
      rms.name,
      tms.name,
      ums.name,
      ms.slug,
      rms.slug,
      ums.slug,
      ms.id::text
    )::text AS name,
    ms.project_id::text AS project_id,
    FALSE AS is_gateway,
    FALSE AS is_project,
    0 AS source_rank
  FROM mcp_servers ms
  JOIN projects p ON p.id = ms.project_id
  LEFT JOIN toolsets t ON t.id = ms.toolset_id AND t.project_id = ms.project_id AND t.deleted IS FALSE
  LEFT JOIN remote_mcp_servers rms ON rms.id = ms.remote_mcp_server_id AND rms.project_id = ms.project_id AND rms.deleted IS FALSE
  LEFT JOIN tunneled_mcp_servers tms ON tms.id = ms.tunneled_mcp_server_id AND tms.project_id = ms.project_id AND tms.deleted IS FALSE
  LEFT JOIN unproxied_mcp_servers ums ON ums.id = ms.unproxied_mcp_server_id AND ums.project_id = ms.project_id AND ums.deleted IS FALSE
  WHERE p.organization_id = @organization_id
    AND ms.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND ms.deleted IS FALSE
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    t.id::text AS id,
    t.id::text AS canonical_id,
    t.name::text AS name,
    t.project_id::text AS project_id,
    FALSE AS is_gateway,
    FALSE AS is_project,
    1 AS source_rank
  FROM toolsets t
  JOIN projects p ON p.id = t.project_id
  WHERE p.organization_id = @organization_id
    AND t.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND t.deleted IS FALSE
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    mms.id::text AS id,
    mms.id::text AS canonical_id,
    mms.name::text AS name,
    mms.project_id::text AS project_id,
    TRUE AS is_gateway,
    FALSE AS is_project,
    2 AS source_rank
  FROM meta_mcp_servers mms
  JOIN projects p ON p.id = mms.project_id
  WHERE p.organization_id = @organization_id
    AND mms.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND mms.deleted IS FALSE
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    p.id::text AS id,
    p.id::text AS canonical_id,
    p.name::text AS name,
    p.id::text AS project_id,
    FALSE AS is_gateway,
    TRUE AS is_project,
    3 AS source_rank
  FROM projects p
  WHERE p.organization_id = @organization_id
    AND p.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND p.deleted IS FALSE
) AS found
ORDER BY id, source_rank;

-- name: FindAccessRequestEnvironmentNames :many
-- Resolves display names of environments or project collections inside the
-- organization, together with their owning project ID for read-permission
-- checks.
SELECT DISTINCT ON (id)
  id::text AS id,
  name::text AS name,
  project_id::text AS project_id,
  is_project::boolean AS is_project
FROM (
  SELECT
    e.id::text AS id,
    e.name::text AS name,
    e.project_id::text AS project_id,
    FALSE AS is_project,
    0 AS source_rank
  FROM environments e
  JOIN projects p ON p.id = e.project_id
  WHERE p.organization_id = @organization_id
    AND e.organization_id = @organization_id
    AND e.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND e.deleted IS FALSE
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    p.id::text AS id,
    p.name::text AS name,
    p.id::text AS project_id,
    TRUE AS is_project,
    1 AS source_rank
  FROM projects p
  WHERE p.organization_id = @organization_id
    AND p.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND p.deleted IS FALSE
) AS found
ORDER BY id, source_rank;

-- name: FindAccessRequestSkillNames :many
-- Resolves display names of active skills or project collections inside the
-- organization, together with their owning project ID for read-permission
-- checks.
SELECT DISTINCT ON (id)
  id::text AS id,
  name::text AS name,
  project_id::text AS project_id,
  is_project::boolean AS is_project
FROM (
  SELECT
    s.id::text AS id,
    COALESCE(NULLIF(s.display_name, ''), s.name)::text AS name,
    s.project_id::text AS project_id,
    FALSE AS is_project,
    0 AS source_rank
  FROM skills s
  JOIN projects p ON p.id = s.project_id
  WHERE p.organization_id = @organization_id
    AND s.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND s.archived_at IS NULL
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    p.id::text AS id,
    p.name::text AS name,
    p.id::text AS project_id,
    TRUE AS is_project,
    1 AS source_rank
  FROM projects p
  WHERE p.organization_id = @organization_id
    AND p.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND p.deleted IS FALSE
) AS found
ORDER BY id, source_rank;

-- name: FindAccessRequestAssistantNames :many
-- Resolves display names of assistants or project collections inside the
-- organization, together with their owning project ID for read-permission
-- checks.
SELECT DISTINCT ON (id)
  id::text AS id,
  name::text AS name,
  project_id::text AS project_id,
  is_project::boolean AS is_project
FROM (
  SELECT
    a.id::text AS id,
    a.name::text AS name,
    a.project_id::text AS project_id,
    FALSE AS is_project,
    0 AS source_rank
  FROM assistants a
  JOIN projects p ON p.id = a.project_id
  WHERE p.organization_id = @organization_id
    AND a.organization_id = @organization_id
    AND a.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND a.deleted IS FALSE
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    p.id::text AS id,
    p.name::text AS name,
    p.id::text AS project_id,
    TRUE AS is_project,
    1 AS source_rank
  FROM projects p
  WHERE p.organization_id = @organization_id
    AND p.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND p.deleted IS FALSE
) AS found
ORDER BY id, source_rank;

-- name: FindAccessRequestChatNames :many
-- Checks that chat sessions or project collections exist inside the
-- organization and returns non-sensitive labels. Concrete chat sessions return
-- their session ID rather than their title.
SELECT DISTINCT ON (id)
  id::text AS id,
  name::text AS name,
  is_project::boolean AS is_project
FROM (
  SELECT
    c.id::text AS id,
    c.id::text AS name,
    FALSE AS is_project,
    0 AS source_rank
  FROM chats c
  JOIN projects p ON p.id = c.project_id
  WHERE p.organization_id = @organization_id
    AND c.organization_id = @organization_id
    AND c.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND c.deleted IS FALSE
    AND p.deleted IS FALSE
  UNION ALL
  SELECT
    p.id::text AS id,
    p.name::text AS name,
    TRUE AS is_project,
    1 AS source_rank
  FROM projects p
  WHERE p.organization_id = @organization_id
    AND p.id = ANY(sqlc.arg(resource_ids)::uuid[])
    AND p.deleted IS FALSE
) AS found
ORDER BY id, source_rank;

-- name: FindAccessRequestAgentNames :many
-- Checks that live agents exist inside the organization and returns their
-- agent ID as a non-sensitive label. When an agent is bound to a project, that
-- project must also be live and in the same organization.
SELECT
  a.id::text AS id,
  a.id::text AS name,
  FALSE AS is_project
FROM agents a
LEFT JOIN projects p
  ON p.id = a.project_id
  AND p.organization_id = @organization_id
  AND p.deleted IS FALSE
WHERE a.organization_id = @organization_id
  AND a.id = ANY(sqlc.arg(resource_ids)::uuid[])
  AND a.deleted IS FALSE
  AND (a.project_id IS NULL OR p.id IS NOT NULL);

-- name: ListMCPResourceProjects :many
-- The project of each MCP server, gateway or toolset id among ids in the
-- organization, deleted ones included. An MCP server is listed under its own id
-- and under its toolset's.
SELECT resources.resource_id::uuid AS resource_id, resources.project_id::uuid AS project_id
FROM (
  SELECT server.id AS resource_id, server.project_id FROM mcp_servers AS server WHERE server.id = ANY(@ids::uuid[])
  UNION ALL
  SELECT server.toolset_id AS resource_id, server.project_id FROM mcp_servers AS server WHERE server.toolset_id = ANY(@ids::uuid[])
  UNION ALL
  SELECT gateway.id AS resource_id, gateway.project_id FROM meta_mcp_servers AS gateway WHERE gateway.id = ANY(@ids::uuid[]) AND gateway.organization_id = @organization_id::text
  UNION ALL
  SELECT toolset.id AS resource_id, toolset.project_id FROM toolsets AS toolset WHERE toolset.id = ANY(@ids::uuid[]) AND toolset.organization_id = @organization_id::text
) AS resources
JOIN projects AS project ON project.id = resources.project_id AND project.organization_id = @organization_id::text;
