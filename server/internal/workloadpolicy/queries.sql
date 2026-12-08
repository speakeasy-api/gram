-- Every query here is scoped to organization_id, and to project_id wherever a
-- row can carry one. The trust policy has an organization tier whose rows hold
-- project_id IS NULL by design, so organization_id is the tenancy boundary and
-- project_id narrows within it rather than replacing it.

-- name: ListWorkloadIssuers :many
-- Issuers the caller can see: the organization tier plus the selected
-- project's. Organization tier first, then by name, so a list reads the same
-- way every time.
SELECT *
FROM workload_issuers
WHERE organization_id = @organization_id
  AND (project_id IS NULL OR project_id = @project_id)
  AND deleted IS FALSE
ORDER BY (project_id IS NULL) DESC, name;

-- name: GetWorkloadIssuer :one
-- Scoped exactly as ListWorkloadIssuers is, so the set a caller can name by id
-- is the set it can see. Organization alone is not enough: a sibling project's
-- issuer is invisible in the list, so reading or withdrawing one by supplying
-- its UUID would let a project-scoped caller act on a row it cannot observe.
SELECT *
FROM workload_issuers
WHERE organization_id = @organization_id
  AND (project_id IS NULL OR project_id = @project_id)
  AND id = @id
  AND deleted IS FALSE;

-- name: FindWorkloadIssuersByIssuer :many
-- Resolves the issuer named on a write path. Tenancy-scoped, so naming a row
-- the caller cannot see is a not-found rather than something checked
-- afterwards. Returns every match because the issuer column is not unique: the
-- caller refuses an ambiguous spelling rather than picking one.
--
-- Matched against a caller-built candidate set, exactly as the verification path
-- matches an assertion's iss. The column stays raw so the issuer index remains
-- usable; canonicalization applies to the supplied URL only. Registering under a
-- spelling that admission would never match is the failure this avoids.
SELECT *
FROM workload_issuers
WHERE organization_id = @organization_id
  AND (project_id IS NULL OR project_id = @project_id)
  AND issuer = ANY(@issuers::text[])
  AND deleted IS FALSE
ORDER BY (project_id IS NULL) DESC, name;

-- name: CreateWorkloadIssuer :one
INSERT INTO workload_issuers (organization_id, project_id, name, description, tags, issuer, jwks_uri, allow_wildcard_admission, allow_assertion_reuse)
VALUES (@organization_id, @project_id, @name, sqlc.narg(description), @tags, @issuer, @jwks_uri, @allow_wildcard_admission, sqlc.narg(allow_assertion_reuse))
RETURNING *;

-- name: UpdateWorkloadIssuer :one
-- Writes every editable field, so the caller merges an edit into the row it
-- read under LockWorkloadIssuerForWrite. Scoped as GetWorkloadIssuer is: a row
-- the caller cannot list is a row it cannot edit. The issuer URL and the
-- wildcard setting are deliberately absent.
UPDATE workload_issuers
SET name = @name,
    description = sqlc.narg(description),
    tags = @tags,
    jwks_uri = @jwks_uri,
    allow_assertion_reuse = sqlc.narg(allow_assertion_reuse),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND (project_id IS NULL OR project_id = @project_id)
  AND id = @id
  AND deleted IS FALSE
RETURNING *;

-- name: SoftDeleteWorkloadIssuer :one
-- Carries the same project predicate as the read above rather than trusting the
-- caller to have gone through it: the withdrawal is the destructive half, and a
-- row the caller cannot list is a row it cannot withdraw.
UPDATE workload_issuers
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND (project_id IS NULL OR project_id = @project_id)
  AND id = @id
  AND deleted IS FALSE
RETURNING *;

-- name: ListWorkloadAdmissions :many
-- The admitted set as an operator reads it: the subject, the issuer that must
-- assert it, and the agent it inherits its policy from. The assignment is keyed
-- on (issuer, match_kind, subject) rather than on the admission row, because an
-- admission is tiered and an assignment is not.
SELECT
  a.*,
  i.issuer AS issuer_url,
  i.name AS issuer_name,
  i.allow_wildcard_admission,
  g.agent_id,
  ag.name AS agent_name
FROM workload_identity_admissions a
JOIN workload_issuers i
  ON i.organization_id = a.organization_id
 AND i.id = a.workload_issuer_id
 AND i.deleted IS FALSE
 -- The same visibility predicate the issuer list uses. Without it an admission
 -- naming another project's issuer would surface here, and the issuer column
 -- would name a row this caller cannot otherwise see.
 AND (i.project_id IS NULL OR i.project_id = @project_id)
LEFT JOIN workload_agent_assignments g
  ON g.organization_id = a.organization_id
 AND g.workload_issuer_id = a.workload_issuer_id
 AND g.match_kind = a.match_kind
 AND g.subject = a.subject
 AND g.deleted IS FALSE
LEFT JOIN agents ag
  ON ag.organization_id = g.organization_id
 AND ag.id = g.agent_id
 AND ag.deleted IS FALSE
WHERE a.organization_id = @organization_id
  AND (a.project_id IS NULL OR a.project_id = @project_id)
  AND a.deleted IS FALSE
ORDER BY (a.project_id IS NULL) DESC, i.name, a.subject;

-- name: ListAgentWorkloadAdmissions :many
-- Every rule that signs a workload in as one agent, across the organization
-- tier and every project, or only the organization tier and @project_id when
-- it is set. A project-tier rule is otherwise listed only in its own project.
SELECT
  a.*,
  p.slug AS project_slug,
  i.project_id AS issuer_project_id,
  i.issuer AS issuer_url,
  i.name AS issuer_name,
  i.allow_wildcard_admission,
  g.agent_id,
  ag.name AS agent_name
FROM workload_agent_assignments g
JOIN agents ag
  ON ag.organization_id = g.organization_id
 AND ag.id = g.agent_id
 AND ag.deleted IS FALSE
JOIN workload_identity_admissions a
  ON a.organization_id = g.organization_id
 AND a.workload_issuer_id = g.workload_issuer_id
 AND a.match_kind = g.match_kind
 AND a.subject = g.subject
 AND a.deleted IS FALSE
JOIN workload_issuers i
  ON i.organization_id = a.organization_id
 AND i.id = a.workload_issuer_id
 AND i.deleted IS FALSE
 AND (i.project_id IS NULL OR i.project_id = a.project_id)
LEFT JOIN projects p
  ON p.organization_id = a.organization_id
 AND p.id = a.project_id
 AND p.deleted IS FALSE
WHERE g.organization_id = @organization_id
  AND g.agent_id = @agent_id
  AND g.deleted IS FALSE
  -- A deleted project's rules are not reported; the organization's always are.
  AND (a.project_id IS NULL OR p.id IS NOT NULL)
  AND (
    sqlc.narg(project_id)::uuid IS NULL
    OR a.project_id IS NULL
    OR a.project_id = sqlc.narg(project_id)::uuid
  )
ORDER BY (a.project_id IS NULL) DESC, p.slug, i.name, a.subject;

-- name: ListProjectWorkloadIssuerURLs :many
-- The stored URLs of the live project-tier issuers in the given projects, to
-- tell which inherited organization issuers each project overrides.
SELECT project_id, issuer
FROM workload_issuers
WHERE organization_id = @organization_id
  AND project_id = ANY(@project_ids::uuid[])
  AND deleted IS FALSE;

-- name: GetWorkloadAdmission :one
SELECT *
FROM workload_identity_admissions
WHERE organization_id = @organization_id
  AND id = @id
  AND (project_id IS NULL OR project_id = @project_id)
  AND deleted IS FALSE;

-- name: CreateWorkloadAdmission :one
INSERT INTO workload_identity_admissions (organization_id, project_id, workload_issuer_id, subject, match_kind, name, tags)
VALUES (@organization_id, @project_id, @workload_issuer_id, @subject, @match_kind, @name, @tags)
RETURNING *;

-- name: UpdateWorkloadAdmission :one
-- Writes every editable field, so the caller merges an edit into the row it
-- read under LockWorkloadIssuerForWrite. Scoped as GetWorkloadAdmission is: a
-- row the caller cannot list is a row it cannot edit. The subject, match kind,
-- issuer, and tier are deliberately absent.
UPDATE workload_identity_admissions
SET name = sqlc.narg(name),
    tags = @tags,
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND id = @id
  AND (project_id IS NULL OR project_id = @project_id)
  AND deleted IS FALSE
RETURNING *;

-- name: SoftDeleteWorkloadAdmission :one
UPDATE workload_identity_admissions
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND id = @id
  AND (project_id IS NULL OR project_id = @project_id)
  AND deleted IS FALSE
RETURNING *;

-- name: SoftDeleteWorkloadAdmissionsByIssuer :many
-- ON DELETE CASCADE only fires on a hard delete, so withdrawing an issuer has
-- to tombstone its admissions explicitly or they stay in the active set
-- pointing at a tombstone. Returns the rows so each one can be audited.
UPDATE workload_identity_admissions
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND deleted IS FALSE
RETURNING *;

-- name: UpsertWorkloadAgentAssignment :one
-- One assignment per live (issuer, match_kind, subject). Re-admitting a subject
-- repoints its agent rather than colliding. The unique index is partial on
-- deleted IS FALSE, so a withdrawn assignment does not conflict and a fresh row
-- is inserted beside the tombstone, which is what keeps the withdrawal auditable.
INSERT INTO workload_agent_assignments (organization_id, workload_issuer_id, subject, match_kind, agent_id)
VALUES (@organization_id, @workload_issuer_id, @subject, @match_kind, @agent_id)
ON CONFLICT (organization_id, workload_issuer_id, match_kind, subject) WHERE deleted IS FALSE
DO UPDATE SET agent_id = EXCLUDED.agent_id, updated_at = clock_timestamp()
RETURNING *;

-- name: LockWorkloadIssuerForWrite :one
-- Serializes every write under one issuer on the issuer row itself, taken before
-- any child row is read or written.
--
-- The admissions cannot be the lock target. FOR UPDATE locks rows that exist, and
-- the case that matters is an admission that does not exist yet: a withdrawal
-- counts the tuple, sees none remaining, and a concurrent admit inserts one and
-- assigns it before the withdrawal removes the shared assignment — leaving a live
-- admission with no agent, which the token endpoint refuses. Locking existing
-- admissions cannot prevent an insert; only something both paths must hold can,
-- and the issuer is the one row every write under it has to resolve first.
--
-- One row per issuer also means one lock target, so there is no ordering between
-- several locks to get wrong and no deadlock between the withdrawal paths.
SELECT id
FROM workload_issuers
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE
FOR UPDATE;

-- name: AdmissionOutsideProjectOverlapsRule :one
-- Whether a live admission outside one project, at the organization tier or in
-- another project, could match a subject that an agent assignment rule under
-- this issuer could also match.
--
-- ResolveWorkloadAgentAssignment picks a workload's agent by (issuer, subject)
-- with no project arm, so writing such a rule can change the agent of a
-- workload admitted outside the project: the same tuple repoints a shared
-- assignment, and an exact rule or a longer wildcard stem outranks the rule
-- the other admission's workloads resolve to now.
--
-- @stem is the rule's subject for an exact rule and its wildcard stem
-- otherwise. Two rules overlap when both are exact and equal, or when one is a
-- wildcard whose stem leads the other's subject or stem. The issuer's wildcard
-- permission is ignored, so re-enabling it cannot widen what this allowed.
SELECT EXISTS (
  SELECT 1
  FROM workload_identity_admissions a
  WHERE a.organization_id = @organization_id
    AND a.workload_issuer_id = @workload_issuer_id
    AND a.project_id IS DISTINCT FROM @project_id::uuid
    AND a.deleted IS FALSE
    AND (
      (a.match_kind = 'exact' AND NOT @wildcard::boolean AND a.subject = @stem::text)
      OR (a.match_kind = 'wildcard' AND starts_with(@stem::text, left(a.subject, length(a.subject) - 1)))
      OR (
        @wildcard::boolean
        AND starts_with(
          CASE WHEN a.match_kind = 'wildcard' THEN left(a.subject, length(a.subject) - 1) ELSE a.subject END,
          @stem::text
        )
      )
    )
);

-- name: CountLiveAdmissionsForSubject :one
-- How many live admissions still name this tuple, across both tiers. The agent
-- assignment is keyed on (issuer, match_kind, subject) and is therefore shared
-- by them, so withdrawing one tier must not strip the agent from the other:
-- that admission would survive with no policy and be refused at the token
-- endpoint, which reads as a broken rule rather than a withdrawn one.
SELECT count(*)
FROM workload_identity_admissions
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND match_kind = @match_kind
  AND subject = @subject
  AND deleted IS FALSE;

-- name: GetWorkloadAgentAssignmentForSubject :many
-- The live assignment for this tuple, read before any conditional delete so the
-- withdrawal's before-snapshot records which agent the admission ran under even
-- when the other tier keeps the assignment. Returns rows rather than one so a
-- missing assignment is an empty result, not an error: an admission with no agent
-- is a state the policy allows and the audit record has to be able to say so.
SELECT *
FROM workload_agent_assignments
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND match_kind = @match_kind
  AND subject = @subject
  AND deleted IS FALSE;

-- name: SoftDeleteWorkloadAgentAssignmentForSubject :many
-- Keyed the way the assignment is, not by admission id. Returns rows so the
-- withdrawal is auditable, and is a no-op when nothing was assigned.
UPDATE workload_agent_assignments
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND match_kind = @match_kind
  AND subject = @subject
  AND deleted IS FALSE
RETURNING *;

-- name: SoftDeleteWorkloadAgentAssignmentsByIssuer :many
UPDATE workload_agent_assignments
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND deleted IS FALSE
RETURNING *;

-- name: ListWorkloadAgentAssignmentsForAgent :many
-- Every live assignment naming one agent, under any issuer and whatever tiers
-- admit its tuple: the rules that deleting the agent has to withdraw. Ordered
-- so the withdrawal and its audit entries are written in a stable order.
SELECT *
FROM workload_agent_assignments
WHERE organization_id = @organization_id
  AND agent_id = @agent_id
  AND deleted IS FALSE
ORDER BY workload_issuer_id, match_kind, subject;

-- name: GetWorkloadIssuerForAgentWithdrawal :one
-- The issuer a deleted agent's assignment names, for the withdrawal's audit
-- snapshot. Carries no tier predicate because deleting an agent withdraws its
-- rules in every project, and no deleted predicate because an assignment left
-- under a withdrawn issuer still has to be cleared.
SELECT *
FROM workload_issuers
WHERE organization_id = @organization_id
  AND id = @id;

-- name: SoftDeleteWorkloadAdmissionsForSubject :many
-- Withdraws every tier's admission of one tuple, which only deleting the
-- tuple's agent does: with no agent left to run under, an admission at either
-- tier would be refused at the token endpoint and would keep the subject from
-- being admitted again. Returns the rows so each one can be audited.
UPDATE workload_identity_admissions
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND match_kind = @match_kind
  AND subject = @subject
  AND deleted IS FALSE
RETURNING *;

-- name: GetOrganizationAgent :one
-- Resolves the agent an admission assigns, within the caller's organization, so
-- naming another tenant's agent is a not-found rather than a rejected insert.
SELECT id, name
FROM agents
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE;

-- name: LockAgentForAssignment :one
-- Holds a live agent in place while the caller's transaction assigns a subject
-- to it, and must run before LockWorkloadIssuerForWrite. Deleting an agent
-- takes its row FOR UPDATE and then withdraws its assignments, so a delete in
-- flight makes this wait and then return no row, and a delete that starts
-- later waits for the caller to commit and withdraws what it wrote. The
-- assignment's foreign key takes the same lock but too late and without the
-- liveness check: it would wait for the delete, then succeed against the
-- soft-deleted row, after the delete had already listed the agent's
-- assignments.
--
-- FOR KEY SHARE is the weakest lock that conflicts with that FOR UPDATE, and
-- the one the foreign key takes anyway, so this blocks nothing the insert
-- would not. Agent first, issuer second is the order deletion uses too, so
-- the two cannot deadlock.
SELECT id
FROM agents
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE
FOR KEY SHARE;

-- name: GetDeviceJoinAgent :one
-- The agent a join token would enroll devices under, with what deciding who may
-- create one needs: its owner, and whether it can run at all.
SELECT id, name, owner_user_id, suspended_at, revoked_at, owner_reassignment_required_at
FROM agents
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE;

-- name: CreateWorkloadDeviceJoinToken :one
INSERT INTO workload_device_join_tokens (organization_id, token_hash, agent_id, created_by_user_id, expires_at)
VALUES (@organization_id, @token_hash, @agent_id, @created_by_user_id, @expires_at)
RETURNING *;

-- name: ConsumeWorkloadDeviceJoinToken :one
-- Claims the token in the statement that reads it, so a replay or racing
-- redemption updates nothing. Keyed by hash alone: the organization is what it
-- discovers, and the hash is unique across organizations.
UPDATE workload_device_join_tokens
SET consumed_at = clock_timestamp(), consumed_by_subject = @subject, updated_at = clock_timestamp()
WHERE token_hash = @token_hash
  AND consumed_at IS NULL
  AND expires_at > clock_timestamp()
  AND deleted IS FALSE
RETURNING *;

-- name: GetReplayedDeviceRegistration :one
-- The enrollment a spent token produced, for the same key retrying after a crash.
-- Only within the token's lifetime, while the device is still enrolled under its agent.
-- Keys live only under the organization's device issuer, so the key is reached
-- through it and workload_device_keys_subject_key serves the lookup.
SELECT t.organization_id, t.agent_id, t.consumed_by_subject AS subject, i.issuer
FROM workload_device_join_tokens t
JOIN workload_issuers i
  ON i.organization_id = t.organization_id
  AND i.project_id IS NULL
  AND i.key_source = 'device_keys'
  AND i.deleted IS FALSE
JOIN workload_device_keys k
  ON k.organization_id = i.organization_id
  AND k.workload_issuer_id = i.id
  AND k.subject = t.consumed_by_subject
  AND k.deleted IS FALSE
JOIN workload_identity_admissions a
  ON a.organization_id = k.organization_id
  AND a.workload_issuer_id = k.workload_issuer_id
  AND a.subject = k.subject
  AND a.match_kind = 'exact'
  AND a.deleted IS FALSE
JOIN workload_agent_assignments w
  ON w.organization_id = k.organization_id
  AND w.workload_issuer_id = k.workload_issuer_id
  AND w.subject = k.subject
  AND w.match_kind = 'exact'
  AND w.agent_id = t.agent_id
  AND w.deleted IS FALSE
WHERE t.token_hash = @token_hash
  AND t.consumed_at IS NOT NULL
  AND t.expires_at > clock_timestamp()
  AND t.deleted IS FALSE
  AND k.thumbprint = @thumbprint;

-- name: FindDeviceIssuer :many
-- The organization's Speakeasy device issuer, at the organization tier so its
-- devices are recognised under both organization and project authorization
-- servers.
SELECT *
FROM workload_issuers
WHERE organization_id = @organization_id
  AND project_id IS NULL
  AND key_source = 'device_keys'
  AND deleted IS FALSE
ORDER BY created_at, id;

-- name: CreateDeviceIssuer :one
-- A concurrent enrollment may create it first; the caller then re-reads it.
-- Wildcards are off: every device subject is minted by Speakeasy and admitted
-- exactly.
INSERT INTO workload_issuers (organization_id, project_id, name, issuer, jwks_uri, allow_wildcard_admission, key_source)
VALUES (@organization_id, NULL, @name, @issuer, @jwks_uri, false, 'device_keys')
ON CONFLICT (organization_id, name) WHERE deleted IS FALSE AND project_id IS NULL DO NOTHING
RETURNING *;

-- name: CreateWorkloadDeviceKey :one
INSERT INTO workload_device_keys (organization_id, workload_issuer_id, subject, public_jwk, thumbprint, hostname, serial)
VALUES (@organization_id, @workload_issuer_id, @subject, @public_jwk, @thumbprint, @hostname, @serial)
RETURNING *;

-- name: CreateOrganizationFixture :exec
-- Test fixture: another organization's rows are not reachable through the
-- caller's API.
INSERT INTO organization_metadata (id, name, slug) VALUES (@id, @name, @slug);

-- name: CreateNamedWorkloadAdmissionFixture :one
INSERT INTO workload_identity_admissions (organization_id, workload_issuer_id, subject, name)
VALUES (@organization_id, @workload_issuer_id, @subject, @name)
RETURNING id;

-- name: GetWorkloadAdmissionNameFixture :one
SELECT name FROM workload_identity_admissions WHERE id = @id;

-- name: GetWorkloadIssuerNameFixture :one
SELECT name FROM workload_issuers WHERE id = @id;

-- name: GetWorkloadIssuerDeletedFixture :one
SELECT deleted FROM workload_issuers WHERE id = @id;

-- name: SoftDeleteWorkloadDeviceKeysForSubject :many
-- Withdrawing a device's admission also retires its key, so a re-admission of
-- the same subject cannot quietly bring an old key back.
UPDATE workload_device_keys
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND workload_issuer_id = @workload_issuer_id
  AND subject = @subject
  AND deleted IS FALSE
RETURNING *;

-- name: WorkloadSubjectWasExactlyAdmitted :one
-- Whether any historical issuer row for these issuer URLs ever admitted the
-- exact subject, including withdrawn admissions and recreated issuers.
SELECT EXISTS (
  SELECT 1
  FROM workload_identity_admissions a
  JOIN workload_issuers i ON i.id = a.workload_issuer_id
  WHERE a.organization_id = @organization_id
    AND i.organization_id = @organization_id
    AND i.issuer = ANY(@issuers::text[])
    AND a.subject = @subject
    AND a.match_kind = 'exact'
);
