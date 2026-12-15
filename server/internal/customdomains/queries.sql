-- name: CreateCustomDomain :one
INSERT INTO custom_domains (
    organization_id,
    domain,
    ingress_name,
    cert_secret_name,
    provisioner_kind,
    ip_allowlist
) VALUES (
    @organization_id,
    @domain,
    @ingress_name,
    @cert_secret_name,
    @provisioner_kind,
    @ip_allowlist
)
RETURNING *;

-- name: GetCustomDomainByOrganization :one
SELECT *
FROM custom_domains
WHERE organization_id = @organization_id
  AND deleted IS FALSE
LIMIT 1;

-- name: GetPendingDeletedCustomDomainByOrganization :one
SELECT *
FROM custom_domains
WHERE organization_id = @organization_id
  AND deleted IS TRUE
  AND ingress_name IS NOT NULL
  AND ingress_name <> ''
ORDER BY deleted_at DESC, id DESC
LIMIT 1;

-- name: LockCustomDomainByOrganization :one
SELECT *
FROM custom_domains
WHERE organization_id = @organization_id
  AND deleted IS FALSE
LIMIT 1
FOR UPDATE;

-- name: GetCustomDomainByDomain :one
-- Returns the verified live owner of a hostname. Unverified pending claims
-- are organization-scoped and may coexist across organizations until one
-- organization proves ownership.
SELECT *
FROM custom_domains
WHERE domain = @domain
  AND verified IS TRUE
  AND deleted IS FALSE;

-- name: LockCustomDomainName :exec
-- Serializes hostname creation and verification so a pending claim cannot
-- be inserted concurrently with another organization proving ownership.
SELECT pg_advisory_xact_lock(hashtextextended('custom_domain:' || @domain::text, 0));

-- name: LockCompetingUnverifiedCustomDomains :many
-- Locks unverified pending claims held by other organizations for a hostname
-- in deterministic row-ID order so verification can soft-delete them and
-- retain their pre-delete fields for audit snapshots.
SELECT *
FROM custom_domains
WHERE domain = @domain
  AND id <> @winner_id
  AND verified IS FALSE
  AND deleted IS FALSE
ORDER BY id
FOR UPDATE;

-- name: GetPendingDeletedCustomDomainByIDAndOrganization :one
-- Finds a specific tombstoned custom domain whose Kubernetes resource
-- cleanup has not completed yet so exact-target staff retries can
-- redispatch cleanup without repeating deletion or audit events.
SELECT *
FROM custom_domains
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS TRUE
  AND (
    (ingress_name IS NOT NULL AND ingress_name <> '')
    OR (cert_secret_name IS NOT NULL AND cert_secret_name <> '')
  );

-- name: GetOtherLiveCustomDomainClaimingResources :one
-- Finds another live custom domain that owns the same verified hostname or
-- persisted Kubernetes resource names so tombstone cleanup does not remove
-- another claim's resources.
SELECT *
FROM custom_domains
WHERE id <> @exclude_id
  AND deleted IS FALSE
  AND (
    (domain = @domain AND verified IS TRUE)
    OR (NULLIF(@ingress_name::text, '') IS NOT NULL AND ingress_name = @ingress_name::text)
    OR (NULLIF(@cert_secret_name::text, '') IS NOT NULL AND cert_secret_name = @cert_secret_name::text)
  )
ORDER BY verified DESC, id
LIMIT 1;

-- name: ListDeletedCustomDomainIDsByDomain :many
-- Lists tombstoned custom-domain IDs for a hostname so an authoritative Apply
-- by the live verified owner can take over or remove predecessor Kubernetes
-- resources without authorizing stale claims to touch successor objects.
SELECT id
FROM custom_domains
WHERE domain = @domain
  AND deleted IS TRUE;

-- name: TouchPendingCustomDomainForReverify :one
-- Advances updated_at under the row lock when CreateDomain accepts a reverify
-- for a live pending claim so an in-flight expiry detects the reverify and
-- yields another DNS check.
UPDATE custom_domains
SET updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
  AND verified IS FALSE
RETURNING *;

-- name: DeleteCustomDomainByIDAndOrganization :execrows
-- Soft-deletes one live custom-domain row scoped to its owning organization
-- and clears its DNS target token.
UPDATE custom_domains
SET
    deleted_at = clock_timestamp(),
    dns_target_token = NULL,
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE;

-- name: GetCustomDomainByID :one
SELECT *
FROM custom_domains
WHERE id = @id
  AND deleted IS FALSE;

-- name: LockCustomDomainByID :one
-- Mutations acquire the domain lock before endpoint/server rows.
SELECT id
FROM custom_domains
WHERE id = @id
  AND deleted IS FALSE
FOR UPDATE;

-- name: GetCustomDomainRouteConfig :one
-- Canonical desired-state read for reconciliation and health. Keep root
-- eligibility here so both paths agree on whether the secondary route exists.
SELECT
    d.id,
    d.organization_id,
    d.domain,
    d.verified,
    d.activated,
    d.ingress_name,
    d.cert_secret_name,
    d.provisioner_kind,
    d.ip_allowlist,
    d.deleted,
    d.dns_target_token,
    COALESCE(root_endpoint.id, '00000000-0000-0000-0000-000000000000'::uuid) AS root_mcp_endpoint_id,
    COALESCE(root_endpoint.slug, '')::text AS root_slug
FROM custom_domains AS d
LEFT JOIN LATERAL (
    SELECT e.id, e.slug
    FROM mcp_endpoints AS e
    JOIN projects AS p
      ON p.id = e.project_id
     AND p.deleted IS FALSE
    JOIN mcp_servers AS s
      ON s.id = e.mcp_server_id
     AND s.deleted IS FALSE
     AND s.visibility <> 'disabled'
    WHERE e.custom_domain_id = d.id
      AND e.is_domain_root IS TRUE
      AND e.deleted IS FALSE
    LIMIT 1
) AS root_endpoint ON TRUE
WHERE d.id = @id
  AND d.organization_id = @organization_id;

-- name: GetCustomDomainOrganizationIDForReconcile :one
-- Internal reconcile workflow lookup. The workflow is keyed by custom domain
-- ID alone, so this resolves the owning organization before the
-- organization-scoped GetCustomDomainRouteConfig read. Not reachable from
-- user-facing handlers. Includes deleted rows so reconciliation can clean up
-- their resources.
SELECT organization_id
FROM custom_domains
WHERE id = @id;

-- name: LockRootMcpEndpointSelection :many
-- The caller locks the parent custom-domain row first. Sort endpoint locks to
-- keep replacement and lifecycle mutations on one global lock order.
SELECT id
FROM mcp_endpoints
WHERE custom_domain_id = @custom_domain_id::uuid
  AND deleted IS FALSE
  AND (
    is_domain_root IS TRUE
    OR id = sqlc.narg('mcp_endpoint_id')::uuid
  )
ORDER BY id
FOR UPDATE;

-- name: ListEligibleRootMcpServersForOrganization :many
-- Servers an org admin may map to a custom domain root, across every project
-- in the organization, with one deterministic endpoint per server (a server
-- can carry several endpoints on a domain: prefer the root one, then the
-- oldest) so callers can distinguish attach-and-set from set. Slugless
-- servers are omitted unless already attached: the by-server path needs a
-- slug to name the endpoint it creates. A hosted server's canonical wrapper
-- (id = toolset id) is offered only when its one endpoint is on this domain.
SELECT
    s.id,
    s.name,
    s.slug,
    p.id AS project_id,
    p.name AS project_name,
    COALESCE(e.id, '00000000-0000-0000-0000-000000000000'::uuid) AS attached_endpoint_id,
    COALESCE(e.is_domain_root, FALSE)::boolean AS is_domain_root,
    COALESCE(e.slug, '')::text AS endpoint_slug
FROM mcp_servers AS s
JOIN projects AS p
  ON p.id = s.project_id
 AND p.deleted IS FALSE
LEFT JOIN LATERAL (
    SELECT e.id, e.slug, e.is_domain_root
    FROM mcp_endpoints AS e
    WHERE e.mcp_server_id = s.id
      AND e.custom_domain_id = @custom_domain_id::uuid
      AND e.deleted IS FALSE
    ORDER BY (e.is_domain_root IS TRUE) DESC, e.id
    LIMIT 1
) AS e ON TRUE
WHERE p.organization_id = @organization_id
  AND s.deleted IS FALSE
  AND s.visibility <> 'disabled'
  AND (COALESCE(s.slug, '') <> '' OR e.id IS NOT NULL)
  AND (s.toolset_id IS DISTINCT FROM s.id OR e.id IS NOT NULL)
ORDER BY p.name, s.name NULLS LAST, s.id;

-- name: GetEligibleRootMcpServerForOrganization :one
-- Org-scoped eligibility check for mapping a server to a domain root when no
-- endpoint exists yet; mirrors GetEligibleRootMcpEndpoint's server conditions.
SELECT s.*
FROM mcp_servers AS s
JOIN projects AS p
  ON p.id = s.project_id
 AND p.deleted IS FALSE
WHERE s.id = @mcp_server_id::uuid
  AND p.organization_id = @organization_id
  AND s.deleted IS FALSE
  AND s.visibility <> 'disabled'
FOR SHARE OF s;

-- name: GetMcpEndpointByCustomDomainAndServer :one
-- A server can carry several endpoints on one domain; reuse deterministically:
-- the current root endpoint when there is one, otherwise the oldest.
SELECT *
FROM mcp_endpoints
WHERE custom_domain_id = @custom_domain_id::uuid
  AND mcp_server_id = @mcp_server_id::uuid
  AND deleted IS FALSE
ORDER BY (is_domain_root IS TRUE) DESC, id
LIMIT 1;

-- name: GetEligibleRootMcpEndpoint :one
SELECT e.*
FROM mcp_endpoints AS e
JOIN projects AS p
  ON p.id = e.project_id
 AND p.deleted IS FALSE
JOIN mcp_servers AS s
  ON s.id = e.mcp_server_id
 AND s.deleted IS FALSE
 AND s.visibility <> 'disabled'
WHERE e.id = @mcp_endpoint_id::uuid
  AND e.custom_domain_id = @custom_domain_id::uuid
  AND e.deleted IS FALSE
  AND p.organization_id = @organization_id
FOR SHARE OF s;

-- name: ClearRootMcpEndpoint :exec
UPDATE mcp_endpoints
SET
    is_domain_root = NULL,
    updated_at = clock_timestamp()
WHERE custom_domain_id = @custom_domain_id::uuid
  AND is_domain_root IS TRUE
  AND deleted IS FALSE;

-- name: SetRootMcpEndpoint :exec
UPDATE mcp_endpoints
SET
    is_domain_root = TRUE,
    updated_at = clock_timestamp()
WHERE id = @mcp_endpoint_id::uuid
  AND custom_domain_id = @custom_domain_id::uuid
  AND deleted IS FALSE;

-- name: GetCustomDomainByIDAndOrganization :one
-- Organization-scoped variant of GetCustomDomainByID. Use this when the caller
-- has an organization context and needs to enforce that the custom domain
-- belongs to it (e.g. ownership checks on referenced custom_domain_id columns
-- in other tables).
SELECT *
FROM custom_domains
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE;

-- name: ListActivatedCustomDomainsForHealthCheck :many
SELECT id, organization_id
FROM custom_domains
WHERE activated IS TRUE
  AND deleted IS FALSE
  AND id > @after_id
ORDER BY id
LIMIT @page_limit;

-- name: ListVerifiedCustomDomainsForLegacySweep :many
-- Internal system-wide legacy resource sweep. Intentionally spans all
-- organizations; not reachable from user-facing handlers. Returns live verified
-- Ingress rows; the caller keeps those bound to the hostname-derived name or to
-- no stored name.
-- predecessor_ids lists the tombstoned rows for the same hostname, matching
-- ListDeletedCustomDomainIDsByDomain, which reconcile passes to Apply.
SELECT
    d.id,
    d.domain,
    COALESCE(d.ingress_name, '')::text AS resource_name,
    d.activated,
    ARRAY(
        SELECT p.id
        FROM custom_domains AS p
        WHERE p.domain = d.domain
          AND p.deleted IS TRUE
        ORDER BY p.id
    )::uuid[] AS predecessor_ids
FROM custom_domains AS d
WHERE d.deleted IS FALSE
  AND d.verified IS TRUE
  AND d.provisioner_kind = 'ingress'
  AND d.id > @after_id
ORDER BY d.id
LIMIT @page_limit;

-- name: ListActivatedCustomDomainResources :many
-- Internal system-wide orphan sweep. Intentionally spans all organizations;
-- not reachable from user-facing handlers. Keep the root-mapping predicate in
-- sync with GetCustomDomainRouteConfig so sweep and reconciler agree.
SELECT
    d.id,
    d.domain,
    d.provisioner_kind,
    COALESCE(d.ingress_name, '')::text AS resource_name,
    EXISTS (
        SELECT 1
        FROM mcp_endpoints AS e
        JOIN projects AS p
          ON p.id = e.project_id
         AND p.deleted IS FALSE
        JOIN mcp_servers AS s
          ON s.id = e.mcp_server_id
         AND s.deleted IS FALSE
         AND s.visibility <> 'disabled'
        WHERE e.custom_domain_id = d.id
          AND e.is_domain_root IS TRUE
          AND e.deleted IS FALSE
    ) AS has_root_mapping
FROM custom_domains AS d
WHERE d.activated IS TRUE
  AND d.ingress_name IS NOT NULL
  AND d.deleted IS FALSE;

-- name: GetOrganizationForHealthNotification :one
SELECT slug, default_host
FROM organization_metadata
WHERE id = @organization_id;

-- name: LockCustomDomainByIDAndOrganization :one
-- Org-scoped row lock for mutations that target one custom domain by id
-- (root-mapping updates, health writes). Domain lock comes before any
-- endpoint/server locks.
SELECT *
FROM custom_domains
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
FOR UPDATE;

-- name: UpdateCustomDomainHealth :one
UPDATE custom_domains
SET
    health_status = @health_status,
    health_issue = @health_issue,
    health_checked_at = @checked_at,
    unhealthy_since = @unhealthy_since,
    certificate_expires_at = @certificate_expires_at,
    consecutive_failures = @consecutive_failures,
    dns_routing_method = sqlc.narg(dns_routing_method),
    dns_configuration_status = sqlc.narg(dns_configuration_status),
    dns_checked_at = sqlc.narg(dns_checked_at),
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
RETURNING *;


-- name: SetCustomDomainVerified :one
-- Ownership verification is the sole writer of verified=true (the _gram TXT
-- check in the verification activity). Reconciliation only manages activation.
UPDATE custom_domains
SET
    verified = TRUE,
    updated_at = clock_timestamp()
WHERE id = @id
  AND deleted IS FALSE
RETURNING *;

-- name: ActivateVerifiedCustomDomain :execrows
-- Activation re-checks verification at write time: a health auto-disable
-- during the reconciler's convergence wait revokes verified, and the stale
-- snapshot the reconciler holds must not resurrect the domain. Never writes
-- verified — ownership verification is its sole writer.
UPDATE custom_domains
SET
    activated = TRUE,
    ingress_name = @ingress_name,
    cert_secret_name = @cert_secret_name,
    provisioner_kind = @provisioner_kind,
    updated_at = clock_timestamp()
WHERE id = @id
  AND deleted IS FALSE
  AND verified IS TRUE;

-- name: UpdateCustomDomain :one
UPDATE custom_domains
SET
    verified = COALESCE(@verified, verified),
    activated = COALESCE(@activated, activated),
    ingress_name = COALESCE(@ingress_name, ingress_name),
    cert_secret_name = COALESCE(@cert_secret_name, cert_secret_name),
    provisioner_kind = @provisioner_kind,
    updated_at = clock_timestamp()
WHERE id = @id
  AND deleted IS FALSE
RETURNING *;

-- name: UpdateCustomDomainResourceNames :one
-- Resource identity must survive a concurrent soft delete so the reconciler
-- can remove an Apply that completed after deletion began.
UPDATE custom_domains
SET
    ingress_name = @ingress_name,
    cert_secret_name = @cert_secret_name,
    provisioner_kind = @provisioner_kind,
    updated_at = clock_timestamp()
WHERE id = @id
RETURNING *;

-- name: EnsureCustomDomainResourceNames :execrows
-- Deletion checkpoint: fill derived resource identity when Apply never
-- persisted one, so the tombstone stays discoverable for cleanup retries.
-- COALESCE keeps identity persisted by a real Apply. Active rows only — a
-- cleaned tombstone must never be repopulated (its derived names may belong
-- to a successor domain reusing the hostname).
UPDATE custom_domains
SET
    ingress_name = COALESCE(NULLIF(ingress_name, ''), @ingress_name),
    cert_secret_name = COALESCE(NULLIF(cert_secret_name, ''), @cert_secret_name),
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE;

-- name: ClearDeletedCustomDomainResourceNames :exec
UPDATE custom_domains
SET
    ingress_name = NULL,
    cert_secret_name = NULL,
    updated_at = clock_timestamp()
WHERE id = @id
  AND deleted IS TRUE;

-- name: ClearAdoptedCustomDomainResourceNames :exec
-- Clears the stored resource names of deleted predecessor rows for a hostname
-- once the live verified owner's Apply has rewritten those resources with its
-- own custom domain ID. Only the listed predecessors whose stored names match
-- the applied names are cleared.
UPDATE custom_domains
SET
    ingress_name = NULL,
    cert_secret_name = NULL,
    updated_at = clock_timestamp()
WHERE domain = @domain
  AND id = ANY(@predecessor_ids::uuid[])
  AND deleted IS TRUE
  AND (
    (NULLIF(@ingress_name::text, '') IS NOT NULL AND ingress_name = @ingress_name::text)
    OR (NULLIF(@cert_secret_name::text, '') IS NOT NULL AND cert_secret_name = @cert_secret_name::text)
  );

-- name: ListDeletedCustomDomainsWithResourceNamesByDomain :many
-- Lists deleted rows for a hostname, other than the given row, that still
-- store Kubernetes resource names because their cleanup has not completed.
SELECT *
FROM custom_domains
WHERE domain = @domain
  AND id <> @exclude_id
  AND deleted IS TRUE
  AND (
    (ingress_name IS NOT NULL AND ingress_name <> '')
    OR (cert_secret_name IS NOT NULL AND cert_secret_name <> '')
  )
ORDER BY id;

-- name: GetDeletedCustomDomainByIDAndOrganization :one
-- Finds a specific tombstoned custom domain, with or without stored resource
-- names, so exact-target staff retries can redispatch its cleanup.
SELECT *
FROM custom_domains
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS TRUE;

-- name: RecordDeletedCustomDomainHandoffNames :execrows
-- Records hostname-derived resource names on a deleted row that stores none,
-- while a live verified claim on the hostname has yet to take over resources
-- that may carry this row's ID. The names keep the cleanup obligation until
-- that claim's Apply clears them or its own cleanup removes the binding.
UPDATE custom_domains
SET
    ingress_name = @ingress_name,
    cert_secret_name = @cert_secret_name,
    updated_at = clock_timestamp()
WHERE id = @id
  AND deleted IS TRUE
  AND (ingress_name IS NULL OR ingress_name = '')
  AND (cert_secret_name IS NULL OR cert_secret_name = '');

-- name: HasDeletedCustomDomainForOrganization :one
-- Reports whether an organization has a deleted row for a hostname.
SELECT EXISTS (
  SELECT 1
  FROM custom_domains
  WHERE domain = @domain
    AND organization_id = @organization_id
    AND deleted IS TRUE
) AS has_deleted;

-- name: UpdateCustomDomainIPAllowlist :one
UPDATE custom_domains
SET
    ip_allowlist = @ip_allowlist,
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND deleted IS FALSE
RETURNING *;

-- name: UpdateCustomDomainSettings :one
UPDATE custom_domains
SET
    ip_allowlist = CASE
        WHEN @update_ip_allowlist::boolean THEN @ip_allowlist::text[]
        ELSE ip_allowlist
    END,
    openai_apps_challenge_token = CASE
        WHEN @update_openai_apps_challenge_token::boolean THEN sqlc.narg('openai_apps_challenge_token')::text
        ELSE openai_apps_challenge_token
    END,
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND deleted IS FALSE
RETURNING *;

-- name: DeleteCustomDomain :exec
-- Clearing the DNS target token frees it from the live-row unique index and
-- stops the tombstone from claiming a per-domain target.
UPDATE custom_domains
SET
    deleted_at = clock_timestamp(),
    dns_target_token = NULL
WHERE organization_id = @organization_id
  AND deleted IS FALSE;

-- name: AssignCustomDomainDNSTargetToken :one
-- Tokens are immutable once set: only a live row without one is updated, so
-- concurrent assigners cannot overwrite each other. No row means the domain
-- already has a token or is no longer live.
UPDATE custom_domains
SET
    dns_target_token = @dns_target_token::text,
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE
  AND dns_target_token IS NULL
RETURNING dns_target_token;

-- name: GetCustomDomainDNSTargetToken :one
SELECT dns_target_token
FROM custom_domains
WHERE id = @id
  AND organization_id = @organization_id
  AND deleted IS FALSE;

-- name: GetCustomDomainByDomainAndOrganization :one
SELECT * FROM custom_domains
WHERE domain = @domain AND organization_id = @organization_id AND deleted IS FALSE;
