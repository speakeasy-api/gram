-- name: AdminGetEnterpriseTrialRetryOperationIDs :one
-- The creation audit id is the immutable generation token. Self-service trial
-- creation records an armed action, while an admin grant records a started
-- action. Extension writes neither. seq orders generations; id breaks any
-- equal-seq tie.
WITH latest_arm AS (
    SELECT armed.id, armed.seq
    FROM audit_logs AS armed
    WHERE armed.organization_id = @target_organization_id
      AND armed.project_id IS NULL
      AND armed.action IN (
          'organization:enterprise_trial_armed',
          'organization:enterprise_trial_started'
      )
      AND armed.subject_id = @target_organization_id
      AND armed.subject_type = 'organization'
    ORDER BY armed.seq DESC, armed.id DESC
    LIMIT 1
), latest_demotion AS (
    SELECT demoted.id, demoted.seq
    FROM audit_logs AS demoted
    JOIN latest_arm ON (demoted.seq, demoted.id) > (latest_arm.seq, latest_arm.id)
    WHERE demoted.organization_id = @target_organization_id
      AND demoted.project_id IS NULL
      AND demoted.action = 'organization:enterprise_trial_demoted'
      AND demoted.subject_id = @target_organization_id
      AND demoted.subject_type = 'organization'
    ORDER BY demoted.seq DESC, demoted.id DESC
    LIMIT 1
), current_rearms AS (
    SELECT rearmed.id, rearmed.seq, rearmed.metadata->>'arm_operation_id' AS arm_operation_id
    FROM audit_logs AS rearmed
    JOIN latest_demotion ON (rearmed.seq, rearmed.id) > (latest_demotion.seq, latest_demotion.id)
    WHERE rearmed.organization_id = @target_organization_id
      AND rearmed.project_id IS NULL
      AND rearmed.action = 'organization:enterprise_trial_rearmed'
      AND rearmed.subject_id = @target_organization_id
      AND rearmed.subject_type = 'organization'
)
SELECT
    COALESCE((SELECT id::text FROM latest_arm), '')::text AS arm_operation_id,
    COALESCE((SELECT arm_operation_id FROM current_rearms ORDER BY seq DESC, id DESC LIMIT 1), '')::text AS rearm_arm_operation_id,
    (
        SELECT count(*)
        FROM current_rearms
        JOIN latest_arm ON current_rearms.arm_operation_id = latest_arm.id::text
    )::bigint AS matching_rearm_count;

-- name: GetProjectByID :one
SELECT id, slug
FROM projects
WHERE id = @id
  AND deleted IS FALSE;

-- name: GetProjectBySlug :one
SELECT id, slug
FROM projects
WHERE slug = @slug
  AND deleted IS FALSE;

-- name: AdminGetProjectDetailByID :one
SELECT
    p.id,
    p.name,
    p.slug,
    p.organization_id,
    p.logo_asset_id,
    p.functions_runner_version,
    p.created_at,
    p.updated_at,
    (SELECT count(*) FROM toolsets t WHERE t.project_id = p.id AND t.deleted IS FALSE)::bigint AS toolset_count,
    (SELECT count(*) FROM deployments d WHERE d.project_id = p.id)::bigint AS deployment_count,
    (SELECT count(*) FROM http_tool_definitions h WHERE h.project_id = p.id AND h.deleted IS FALSE)::bigint AS http_tool_count,
    (SELECT count(*) FROM environments e WHERE e.project_id = p.id AND e.deleted IS FALSE)::bigint AS environment_count,
    (SELECT count(*) FROM api_keys k WHERE k.project_id = p.id AND k.deleted IS FALSE)::bigint AS api_key_count,
    (SELECT count(*) FROM assistants a WHERE a.project_id = p.id AND a.deleted IS FALSE)::bigint AS assistant_count
FROM projects p
WHERE p.id = @id
  AND p.deleted IS FALSE;

-- name: AdminResolveProjectIDBySlug :one
-- The detail query above counts six child tables for every row it matches, and
-- two of those counts have no index on project_id to use. A project slug is
-- unique only within an organization, so a slug the whole platform uses matches
-- one project per organization, and that cost multiplies by the match count.
-- Resolving the slug to a single id first is what holds it to one project's
-- worth of counting.
--
-- Which project a duplicated slug names is arbitrary either way. The ORDER BY
-- only makes the same call answer the same way twice.
SELECT id
FROM projects
WHERE slug = @slug
  AND deleted IS FALSE
ORDER BY id
LIMIT 1;

-- name: AdminResolveProjectIDBySlugInOrganization :one
-- Scoped by the organization a slug names exactly one project, because the
-- unique index on (organization_id, slug) says so. That is what the resolve
-- above cannot promise.
SELECT id
FROM projects
WHERE organization_id = @organization_id
  AND slug = @slug
  AND deleted IS FALSE;

-- name: AdminResolveOrganizationID :one
-- A caller names an organization the way the URL does, by id or slug, and a
-- project row carries only the id. Resolving to the id first is what lets both
-- project addresses be checked against the same value.
--
-- Both columns are bare TEXT, so one organization's slug can equal another's id
-- and two rows can match. The ORDER BY settles that collision the way
-- AdminGetOrganization already does, with the exact id match first.
SELECT id
FROM organization_metadata
WHERE id = sqlc.arg('id_or_slug')::text
   OR slug = sqlc.arg('id_or_slug')::text
ORDER BY (id = sqlc.arg('id_or_slug')::text) DESC
LIMIT 1;

-- name: LockOrganizationMetadata :one
-- Conversion locks this row only after lifecycle and key advisory locks, before
-- reading eligibility or snapshot data that a concurrent admin update can change.
SELECT id
FROM organization_metadata
WHERE id = @id
FOR UPDATE;

-- name: AdminListOrganizations :many
-- Two paging modes share this query. A caller that supplies no sort key gets the
-- cursor walk it always had: the sort ladder collapses to all-NULL and the
-- tiebreaker alone orders the rows. A caller that supplies one gets offset paging.
WITH search AS (
    -- Escaped once here rather than per arm so the name and the slug arm cannot
    -- drift apart. Backslash goes first or it escapes the escapes that follow.
    -- Every id in both id spaces contains underscores and _ is a
    -- single-character wildcard, so an unescaped pasted id draws incidental
    -- matches out of the name and slug arms.
    SELECT
        sqlc.narg('q')::text AS term,
        '%' || replace(replace(replace(sqlc.narg('q')::text, '\', '\\'), '%', '\%'), '_', '\_') || '%' AS pattern
),
filtered AS (
    SELECT
        om.id,
        om.name,
        om.slug,
        om.gram_account_type AS account_type,
        -- Ranks by what the account pays rather than by how its type is spelled:
        -- enterprise, then pro and payg, then free, then any type off the list.
        CASE om.gram_account_type WHEN 'enterprise' THEN 0 WHEN 'pro' THEN 1 WHEN 'payg' THEN 1 WHEN 'free' THEN 2 ELSE 3 END AS account_tier,
        om.workos_id,
        bm.stripe_customer_id,
        bm.stripe_subscription_id,
        om.whitelisted,
        om.internal,
        om.disabled_at,
        -- converted/demoted precede the dates: those rows keep an ends_at that would otherwise read as running or expired.
        CASE
            WHEN t.organization_id IS NULL THEN 'none'
            WHEN t.converted_at IS NOT NULL THEN 'converted'
            WHEN t.demoted_at IS NOT NULL THEN 'demoted'
            WHEN t.ends_at <= now() THEN 'expired'
            WHEN t.ends_at <= now() + INTERVAL '7 days' THEN 'ending_soon'
            ELSE 'running'
        END::text AS trial_state,
        t.ends_at AS trial_ends_at,
        om.created_at,
        om.updated_at,
        members.member_count
    FROM organization_metadata om
    LEFT JOIN trials t ON t.organization_id = om.id
    LEFT JOIN billing_metadata bm ON bm.organization_id = om.id
    -- Only bounds/member sorting need pre-page counts. Keep the guard inside
    -- the aggregate so generic plans skip membership access too. NULL marks
    -- deferred display counts; real zero-member counts remain zero.
    CROSS JOIN LATERAL (
        SELECT CASE WHEN (sqlc.narg('min_members')::bigint IS NOT NULL OR sqlc.narg('max_members')::bigint IS NOT NULL OR sqlc.arg('sort_by')::text = 'member_count')
                    THEN count(*) END::bigint AS member_count
        FROM organization_user_relationships our
        WHERE (sqlc.narg('min_members')::bigint IS NOT NULL OR sqlc.narg('max_members')::bigint IS NOT NULL OR sqlc.arg('sort_by')::text = 'member_count')
          AND our.organization_id = om.id
          AND our.deleted IS FALSE
    ) members
    CROSS JOIN search
    WHERE
        -- The id arms compare exactly because a substring match on an opaque high-cardinality id produces incidental hits an operator cannot explain.
        -- They compare case-insensitively because a real WorkOS id embeds an uppercase ULID and a log pipeline hands the operator a lowercased copy of it.
        -- Exactness buys no index here, so do not "restore" one: the ILIKE arms share this OR group and no trigram index exists, so Postgres cannot build a BitmapOr and any non-null q scans the table whatever the id arms do.
        (
            search.term IS NULL
            OR om.name ILIKE search.pattern
            OR om.slug ILIKE search.pattern
            OR lower(om.id) = lower(search.term)
            OR lower(om.workos_id) = lower(search.term)
        )
        -- coalesce, not a bare cardinality: an absent filter reaches pgx as a nil
        -- slice and encodes to a NULL array, and cardinality(NULL) is NULL, which
        -- would drop every row instead of keeping every row.
        AND (coalesce(cardinality(sqlc.arg('account_types')::text[]), 0) = 0 OR om.gram_account_type = ANY(sqlc.arg('account_types')::text[]))
        AND (sqlc.narg('min_members')::bigint IS NULL OR members.member_count >= sqlc.narg('min_members')::bigint)
        AND (sqlc.narg('max_members')::bigint IS NULL OR members.member_count <= sqlc.narg('max_members')::bigint)
        AND (sqlc.narg('created_at_gte')::timestamptz IS NULL OR om.created_at >= sqlc.narg('created_at_gte')::timestamptz)
        AND (sqlc.narg('created_at_lt')::timestamptz IS NULL OR om.created_at < sqlc.narg('created_at_lt')::timestamptz)
        -- Status is strict, including exact organization and WorkOS ID searches.
        AND (
            sqlc.arg('disabled_status')::text = 'all'
            OR (sqlc.arg('disabled_status')::text = 'active' AND om.disabled_at IS NULL)
            OR (sqlc.arg('disabled_status')::text = 'disabled' AND om.disabled_at IS NOT NULL)
        )
        AND (sqlc.narg('whitelisted')::boolean IS NULL OR om.whitelisted = sqlc.narg('whitelisted')::boolean)
        AND (
            sqlc.arg('internal_status')::text = 'all'
            OR (sqlc.arg('internal_status')::text = 'internal' AND om.internal)
            OR (sqlc.arg('internal_status')::text = 'external' AND NOT om.internal)
        )
        -- Keep ID-shaped cursors compatible, but seek in the default creation
        -- order, not ID order. Resolve the anchor outside the filters so changes
        -- to its account/disabled state do not break an existing cursor. A
        -- deleted or unknown anchor exhausts the walk rather than restarting it.
        AND (
            sqlc.narg('after_id')::text IS NULL
            OR EXISTS (
                SELECT 1 FROM organization_metadata anchor
                WHERE anchor.id = sqlc.narg('after_id')::text
                  AND (om.created_at < anchor.created_at
                       OR (om.created_at = anchor.created_at AND om.id > anchor.id))
            )
        )
),
paged AS MATERIALIZED (
SELECT * FROM filtered
-- trial_state is computed in the CTE's select list, so it cannot be named in the
-- CTE's own WHERE. Filtering out here keeps the ladder to one copy per query.
WHERE coalesce(cardinality(sqlc.arg('trial_states')::text[]), 0) = 0 OR trial_state = ANY(sqlc.arg('trial_states')::text[])
-- The sort key stays a bound parameter, never an interpolated column name, so no
-- caller input reaches the parser. NULLS LAST is what keeps empty dates at the
-- bottom under DESC, where Postgres would otherwise put them first; on the ASC
-- arms it only spells out the default. Both are written out so the two arms of a
-- column read alike.
ORDER BY
    CASE WHEN sqlc.arg('sort_by')::text = 'name' AND sqlc.arg('sort_dir')::text = 'asc' THEN name END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'name' AND sqlc.arg('sort_dir')::text = 'desc' THEN name END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'slug' AND sqlc.arg('sort_dir')::text = 'asc' THEN slug END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'slug' AND sqlc.arg('sort_dir')::text = 'desc' THEN slug END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'account_type' AND sqlc.arg('sort_dir')::text = 'asc' THEN account_type END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'account_type' AND sqlc.arg('sort_dir')::text = 'desc' THEN account_type END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'account_tier' AND sqlc.arg('sort_dir')::text = 'asc' THEN account_tier END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'account_tier' AND sqlc.arg('sort_dir')::text = 'desc' THEN account_tier END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'member_count' AND sqlc.arg('sort_dir')::text = 'asc' THEN member_count END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'member_count' AND sqlc.arg('sort_dir')::text = 'desc' THEN member_count END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'created_at' AND sqlc.arg('sort_dir')::text = 'asc' THEN created_at END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'created_at' AND sqlc.arg('sort_dir')::text = 'desc' THEN created_at END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'disabled_at' AND sqlc.arg('sort_dir')::text = 'asc' THEN disabled_at END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'disabled_at' AND sqlc.arg('sort_dir')::text = 'desc' THEN disabled_at END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'trial_ends_at' AND sqlc.arg('sort_dir')::text = 'asc' THEN trial_ends_at END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'trial_ends_at' AND sqlc.arg('sort_dir')::text = 'desc' THEN trial_ends_at END DESC NULLS LAST,
    -- Without this tiebreaker rows that tie on the sort key can swap between calls, which drops or repeats rows across a page boundary.
    id ASC
LIMIT sqlc.arg('page_limit')::int
OFFSET sqlc.arg('page_offset')::bigint
)
-- MATERIALIZED keeps display-only membership access after LIMIT and OFFSET.
SELECT
    id, name, slug, account_type, workos_id, stripe_customer_id,
    stripe_subscription_id, whitelisted, internal, disabled_at, trial_state,
    trial_ends_at, created_at, updated_at,
    coalesce(member_count, (
        SELECT count(*)
        FROM organization_user_relationships our
        WHERE our.organization_id = paged.id
          AND our.deleted IS FALSE
    ))::bigint AS member_count
FROM paged
ORDER BY
    CASE WHEN sqlc.arg('sort_by')::text = 'name' AND sqlc.arg('sort_dir')::text = 'asc' THEN name END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'name' AND sqlc.arg('sort_dir')::text = 'desc' THEN name END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'slug' AND sqlc.arg('sort_dir')::text = 'asc' THEN slug END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'slug' AND sqlc.arg('sort_dir')::text = 'desc' THEN slug END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'account_type' AND sqlc.arg('sort_dir')::text = 'asc' THEN account_type END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'account_type' AND sqlc.arg('sort_dir')::text = 'desc' THEN account_type END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'account_tier' AND sqlc.arg('sort_dir')::text = 'asc' THEN account_tier END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'account_tier' AND sqlc.arg('sort_dir')::text = 'desc' THEN account_tier END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'member_count' AND sqlc.arg('sort_dir')::text = 'asc' THEN member_count END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'member_count' AND sqlc.arg('sort_dir')::text = 'desc' THEN member_count END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'created_at' AND sqlc.arg('sort_dir')::text = 'asc' THEN created_at END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'created_at' AND sqlc.arg('sort_dir')::text = 'desc' THEN created_at END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'disabled_at' AND sqlc.arg('sort_dir')::text = 'asc' THEN disabled_at END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'disabled_at' AND sqlc.arg('sort_dir')::text = 'desc' THEN disabled_at END DESC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'trial_ends_at' AND sqlc.arg('sort_dir')::text = 'asc' THEN trial_ends_at END ASC NULLS LAST,
    CASE WHEN sqlc.arg('sort_by')::text = 'trial_ends_at' AND sqlc.arg('sort_dir')::text = 'desc' THEN trial_ends_at END DESC NULLS LAST,
    -- Without this tiebreaker rows that tie on the sort key can swap between calls, which drops or repeats rows across a page boundary.
    id ASC;

-- name: AdminCountOrganizations :one
-- The count cannot ride on the page query. That query carries the cursor
-- predicate, so a window count inside it reports the rows after the cursor
-- rather than the rows the filters matched, and a page past the end returns no
-- row to carry a count at all. Keeping it out also leaves the page query free to
-- terminate early on its index scan.
--
-- The filter arms must stay identical to AdminListOrganizations, trial_states
-- included. That arm reads a column only the trials join can produce, so this
-- query carries the join and the same CASE ladder. The join stays count-safe
-- because organization_id is that table's primary key and cannot fan one
-- organization out into several counted rows.
WITH search AS (
    -- Identical to AdminListOrganizations, escaping included: a pasted id that
    -- reaches the rows through an escaped pattern and the total through an
    -- unescaped one gives the pager a count that disagrees with what it shows.
    SELECT
        sqlc.narg('q')::text AS term,
        '%' || replace(replace(replace(sqlc.narg('q')::text, '\', '\\'), '%', '\%'), '_', '\_') || '%' AS pattern
),
filtered AS (
    SELECT
        CASE
            WHEN t.organization_id IS NULL THEN 'none'
            WHEN t.converted_at IS NOT NULL THEN 'converted'
            WHEN t.demoted_at IS NOT NULL THEN 'demoted'
            WHEN t.ends_at <= now() THEN 'expired'
            WHEN t.ends_at <= now() + INTERVAL '7 days' THEN 'ending_soon'
            ELSE 'running'
        END::text AS trial_state
    FROM organization_metadata om
    LEFT JOIN trials t ON t.organization_id = om.id
    -- Match the list's active-membership definition without multiplying rows.
    -- Guard access inside the aggregate: generic plans must not scan members
    -- when both bounds are absent.
    CROSS JOIN LATERAL (
        SELECT count(*)::bigint AS member_count
        FROM organization_user_relationships our
        WHERE (sqlc.narg('min_members')::bigint IS NOT NULL OR sqlc.narg('max_members')::bigint IS NOT NULL)
          AND our.organization_id = om.id
          AND our.deleted IS FALSE
    ) members
    CROSS JOIN search
    WHERE
        (
            search.term IS NULL
            OR om.name ILIKE search.pattern
            OR om.slug ILIKE search.pattern
            OR lower(om.id) = lower(search.term)
            OR lower(om.workos_id) = lower(search.term)
        )
        AND (coalesce(cardinality(sqlc.arg('account_types')::text[]), 0) = 0 OR om.gram_account_type = ANY(sqlc.arg('account_types')::text[]))
        AND (sqlc.narg('min_members')::bigint IS NULL OR members.member_count >= sqlc.narg('min_members')::bigint)
        AND (sqlc.narg('max_members')::bigint IS NULL OR members.member_count <= sqlc.narg('max_members')::bigint)
        AND (sqlc.narg('created_at_gte')::timestamptz IS NULL OR om.created_at >= sqlc.narg('created_at_gte')::timestamptz)
        AND (sqlc.narg('created_at_lt')::timestamptz IS NULL OR om.created_at < sqlc.narg('created_at_lt')::timestamptz)
        -- Status is strict, including exact organization and WorkOS ID searches.
        AND (
            sqlc.arg('disabled_status')::text = 'all'
            OR (sqlc.arg('disabled_status')::text = 'active' AND om.disabled_at IS NULL)
            OR (sqlc.arg('disabled_status')::text = 'disabled' AND om.disabled_at IS NOT NULL)
        )
        AND (sqlc.narg('whitelisted')::boolean IS NULL OR om.whitelisted = sqlc.narg('whitelisted')::boolean)
        AND (
            sqlc.arg('internal_status')::text = 'all'
            OR (sqlc.arg('internal_status')::text = 'internal' AND om.internal)
            OR (sqlc.arg('internal_status')::text = 'external' AND NOT om.internal)
        )
)
SELECT count(*)::bigint FROM filtered
WHERE coalesce(cardinality(sqlc.arg('trial_states')::text[]), 0) = 0 OR trial_state = ANY(sqlc.arg('trial_states')::text[]);

-- name: AdminGetOrganizationStats :one
-- Blind to the list's filters by design: these figures must not move when an
-- operator filters. total and both 7-day windows count disabled organizations
-- too, so the strip reports the real platform size rather than the list's
-- default active-only view.
--
-- The join stays count-safe because organization_id is the trials primary key.
-- Both 7-day windows exclude their boundary: exactly seven days old is outside.
--
-- A customer is an organization on a paid account type, payg or enterprise. The
-- pair is the same one the organizations service uses to tell a paying account
-- from the rest, and the customer figures count disabled customers too.
WITH orgs AS (
    SELECT
        om.created_at,
        om.disabled_at,
        om.gram_account_type IN ('payg', 'enterprise') AS is_customer,
        -- Must stay identical to AdminListOrganizations: a figure counted from a
        -- shortened predicate would disagree with the rows clicking it lands on.
        CASE
            WHEN t.organization_id IS NULL THEN 'none'
            WHEN t.converted_at IS NOT NULL THEN 'converted'
            WHEN t.demoted_at IS NOT NULL THEN 'demoted'
            WHEN t.ends_at <= now() THEN 'expired'
            WHEN t.ends_at <= now() + INTERVAL '7 days' THEN 'ending_soon'
            ELSE 'running'
        END::text AS trial_state
    FROM organization_metadata om
    LEFT JOIN trials t ON t.organization_id = om.id
)
SELECT
    count(*)::bigint AS total,
    count(*) FILTER (WHERE created_at > now() - INTERVAL '7 days')::bigint AS created_last_7_days,
    count(*) FILTER (WHERE is_customer)::bigint AS customers,
    count(*) FILTER (WHERE is_customer AND created_at > now() - INTERVAL '7 days')::bigint AS customers_created_last_7_days,
    count(*) FILTER (WHERE trial_state = 'ending_soon')::bigint AS trials_ending_soon,
    count(*) FILTER (WHERE disabled_at IS NOT NULL)::bigint AS disabled,
    count(*) FILTER (WHERE disabled_at > now() - INTERVAL '7 days')::bigint AS disabled_last_7_days
FROM orgs;

-- name: AdminUpdateOrganization :exec
-- Admin-only mutation. Both fields are optional — caller passes NULL to skip
-- the field. NULL on both is a no-op (still touches updated_at).
UPDATE organization_metadata
SET
    gram_account_type = COALESCE(sqlc.narg('account_type')::text, gram_account_type),
    whitelisted = COALESCE(sqlc.narg('whitelisted')::boolean, whitelisted),
    updated_at = clock_timestamp()
WHERE id = @id;

-- name: LockEnterpriseTrialInOrganizations :one
SELECT organization_id
FROM trials
WHERE organization_id = ANY(@ids::text[])
  AND tier = 'enterprise'
ORDER BY organization_id
LIMIT 1
FOR UPDATE;

-- name: AdminBulkUpdateAccountType :many
-- One statement rather than a loop, so every id is matched against one snapshot.
-- RETURNING is how the caller learns which of its ids matched nothing.
UPDATE organization_metadata
SET
    gram_account_type = @account_type::text,
    updated_at = clock_timestamp()
WHERE id = ANY(@ids::text[])
RETURNING id;

-- name: AdminDisableOrganization :execrows
-- Operator-initiated disable. Keyed on the Speakeasy organization id rather than
-- workos_id so an organization that was never linked to WorkOS can still be
-- disabled. Deliberately leaves workos_last_event_id alone: that column is the
-- WorkOS webhook cursor and this is not a WorkOS event, so stamping it would
-- misrecord which event was last applied. Idempotent — the COALESCE keeps the
-- original timestamp when the organization is already disabled.
UPDATE organization_metadata
SET disabled_at = COALESCE(disabled_at, clock_timestamp()),
    updated_at = clock_timestamp()
WHERE id = @id;

-- name: AdminResolveOrganizations :many
-- Read-only lookup of organizations by id and by slug. An id is matched only against
-- id and a slug only against slug, so one organization's slug that equals
-- another's id cannot cross over; the caller sorts rows back to the identifier
-- that found them.
SELECT
    id,
    name,
    slug,
    gram_account_type AS account_type,
    whitelisted,
    disabled_at
FROM organization_metadata
WHERE id = ANY(@ids::text[])
   OR slug = ANY(@slugs::text[]);

-- name: AdminListOrganizationNames :many
-- Every organization by name, disabled ones included: their data is still
-- stored. One row is three short strings, so the whole list is one response.
SELECT id, name, slug
FROM organization_metadata
ORDER BY lower(name), id;

-- name: AdminListOrganizationIDsPage :many
SELECT id
FROM organization_metadata
WHERE id > @after_id
ORDER BY id
LIMIT @page_limit;

-- name: AdminEnableOrganization :execrows
-- Undo of AdminDisableOrganization, and likewise blind to workos_last_event_id.
-- Idempotent — enabling an already-active organization is a no-op beyond
-- updated_at.
UPDATE organization_metadata
SET disabled_at = NULL,
    updated_at = clock_timestamp()
WHERE id = @id;

-- name: LockOrganizationWhitelist :one
-- Pin the exact target and account context shown by whitelist approval.
SELECT id, name, slug, whitelisted, gram_account_type, disabled_at, updated_at
FROM organization_metadata
WHERE id = @id
FOR UPDATE;

-- name: SetOrganizationWhitelist :one
-- Only the demo-access gate changes; other account and lifecycle fields survive.
UPDATE organization_metadata
SET whitelisted = @whitelisted::boolean,
    updated_at = clock_timestamp()
WHERE id = @id
  AND whitelisted = @expected_whitelisted::boolean
RETURNING whitelisted;

-- name: LockOrganizationAccess :one
-- Pin canonical identity and current access state before a guarded transition.
SELECT id, name, slug, disabled_at, gram_account_type
FROM organization_metadata
WHERE id = @id
FOR UPDATE;

-- name: SetOrganizationAccess :one
-- Caller holds the metadata lock. Preserve disable timestamp semantics and the
-- WorkOS webhook cursor while checking that the expected state still matches.
UPDATE organization_metadata
SET disabled_at = CASE
        WHEN @enabled::boolean THEN NULL
        ELSE COALESCE(disabled_at, clock_timestamp())
    END,
    updated_at = clock_timestamp()
WHERE id = @id
  AND disabled_at IS NOT DISTINCT FROM @expected_disabled_at::timestamptz
RETURNING id, name, slug, disabled_at;

-- name: AdminListProjectsForOrganization :many
SELECT
    p.id,
    p.slug,
    p.name,
    p.created_at,
    p.updated_at,
    (SELECT count(*) FROM mcp_servers m
       WHERE m.project_id = p.id AND m.deleted IS FALSE)::bigint AS mcp_server_count
FROM projects p
WHERE p.organization_id = @organization_id
  AND p.deleted IS FALSE
ORDER BY p.created_at DESC
LIMIT 200;

-- name: AdminProjectBelongsToOrganization :one
SELECT EXISTS (
    SELECT 1 FROM projects
    WHERE id = @project_id AND organization_id = @organization_id AND deleted IS FALSE
);

-- name: AdminListProjectsWithOrganizations :many
-- The live projects among the ids, each with its organization, matched on both ids, in enabled organizations of the account tier.
SELECT
    p.id AS project_id,
    p.name AS project_name,
    p.slug AS project_slug,
    om.id AS organization_id,
    om.name AS organization_name,
    om.slug AS organization_slug
FROM projects AS p
JOIN organization_metadata AS om ON om.id = p.organization_id
WHERE p.id = ANY(@project_ids::uuid[])
    AND p.organization_id = ANY(@organization_ids::text[])
    AND p.deleted IS FALSE
    AND om.disabled_at IS NULL
    AND om.gram_account_type = @account_type::text;

-- name: AdminListProjectMcpServerRows :many
-- One row per live endpoint, and one with no endpoint columns for a server that
-- has none. custom_domain is null for an endpoint whose domain cannot serve it;
-- the caller skips those and picks the address with endpointaddr.PrimaryEndpoint.
SELECT
    m.id,
    m.name,
    m.slug,
    t.name AS toolset_name,
    r.url AS upstream_url,
    m.visibility,
    m.toolset_id,
    m.remote_mcp_server_id,
    m.tunneled_mcp_server_id,
    e.id AS endpoint_id,
    e.slug AS endpoint_slug,
    e.custom_domain_id AS endpoint_custom_domain_id,
    e.is_domain_root AS endpoint_is_domain_root,
    e.created_at AS endpoint_created_at,
    d.domain AS custom_domain,
    m.created_at
FROM mcp_servers m
JOIN projects p ON p.id = m.project_id
LEFT JOIN toolsets t ON t.id = m.toolset_id
LEFT JOIN remote_mcp_servers r ON r.id = m.remote_mcp_server_id AND r.project_id = m.project_id AND r.deleted IS FALSE
LEFT JOIN mcp_endpoints e ON e.mcp_server_id = m.id AND e.deleted IS FALSE
LEFT JOIN custom_domains d ON d.id = e.custom_domain_id AND d.deleted IS FALSE
    AND d.organization_id = p.organization_id
    AND d.verified IS TRUE AND d.activated IS TRUE
WHERE m.project_id = @project_id
  AND m.deleted IS FALSE
ORDER BY m.created_at, m.id;

-- name: AdminListOrganizationMembers :many
SELECT
    u.id,
    u.email,
    u.display_name,
    u.last_login,
    u.created_at,
    u.updated_at
FROM organization_user_relationships our
JOIN users u ON u.id = our.user_id
WHERE our.organization_id = @organization_id
  AND our.deleted IS FALSE
  AND u.deleted_at IS NULL
ORDER BY u.email ASC
-- One past the 200 returned, so the caller can report a truncated list.
LIMIT 201;

-- name: AdminListOrganizationMembersPage :many
SELECT
    u.id,
    u.email,
    u.display_name,
    u.last_login,
    u.created_at,
    u.updated_at
FROM organization_user_relationships our
JOIN users u ON u.id = our.user_id
WHERE our.organization_id = @organization_id
  AND our.deleted IS FALSE
  AND u.deleted_at IS NULL
  AND u.id > @after_user_id::text
ORDER BY u.id ASC
LIMIT @page_limit;

-- name: AdminGetOrganizationMemberCursor :one
SELECT u.id
FROM organization_user_relationships our
JOIN users u ON u.id = our.user_id
WHERE our.organization_id = @organization_id
  AND our.deleted IS FALSE
  AND u.deleted_at IS NULL
  AND u.id = @user_id;

-- name: AdminGetOrganization :one
-- Resolving a slug is opt-in because every admin write is keyed on id alone.
-- Both columns are bare TEXT, so one organization's slug can equal another's
-- id; a read-after-write that allowed slugs could then describe a different
-- organization than the one just written, and the operator would see a 200
-- reporting the write never happened. Reads that are not following a write pass
-- allow_slug true, which the dashboard relies on. The ORDER BY settles the same
-- collision for those reads: when the argument is one organization's id and
-- another's slug both rows match, and LIMIT 1 on its own would pick either, so
-- the exact id match is sorted first.
SELECT
    om.id,
    om.name,
    om.slug,
    om.gram_account_type AS account_type,
    om.workos_id,
    bm.stripe_customer_id,
    bm.stripe_subscription_id,
    om.whitelisted,
    om.internal,
    om.disabled_at,
    om.non_marketing_email_suppressed_at,
    -- The lifecycle state calculation must stay identical to AdminListOrganizations.
    CASE
        WHEN t.organization_id IS NULL THEN 'none'
        WHEN t.converted_at IS NOT NULL THEN 'converted'
        WHEN t.demoted_at IS NOT NULL THEN 'demoted'
        WHEN t.ends_at <= now() THEN 'expired'
        WHEN t.ends_at <= now() + INTERVAL '7 days' THEN 'ending_soon'
        ELSE 'running'
    END::text AS trial_state,
    t.tier AS trial_tier,
    t.ends_at AS trial_ends_at,
    t.converted_at AS trial_converted_at,
    t.demoted_at AS trial_demoted_at,
    tpm.updated_at AS trial_card_added_at,
    tpm.rejection_reason AS trial_card_rejection_reason,
    om.creation_source,
    om.adoption_dashboard_url,
    om.created_at,
    om.updated_at,
    (
        SELECT count(*)
        FROM organization_user_relationships our
        WHERE our.organization_id = om.id
          AND our.deleted IS FALSE
    )::bigint AS member_count
FROM organization_metadata om
LEFT JOIN trials t ON t.organization_id = om.id
LEFT JOIN trial_payment_methods tpm ON tpm.organization_id = om.id
LEFT JOIN billing_metadata bm ON bm.organization_id = om.id
WHERE om.id = sqlc.arg('id')::text
   OR (sqlc.arg('allow_slug')::boolean AND om.slug = sqlc.arg('id')::text)
ORDER BY (om.id = sqlc.arg('id')::text) DESC
LIMIT 1;

-- name: AdminSetOrganizationAdoptionDashboardURL :one
-- NULL clears the link. Keyed on id alone, like every other admin write.
UPDATE organization_metadata
SET
    adoption_dashboard_url = sqlc.narg('adoption_dashboard_url')::text,
    updated_at = clock_timestamp()
WHERE id = sqlc.arg('id')::text
RETURNING id;

-- name: LockOrganizationInternal :one
-- Pin the target and its current label. A change reads it so the audit entry
-- records the value it replaced; the PostHog mirror reads it so the value it
-- sends is the stored one. The slug is returned because the PostHog
-- organization group is keyed by it.
SELECT id, name, slug, internal
FROM organization_metadata
WHERE id = sqlc.arg('id')::text
FOR UPDATE;

-- name: AdminSetOrganizationInternal :execrows
-- Caller holds the metadata lock. Keyed on id alone, like every other admin
-- write; only the label changes.
UPDATE organization_metadata
SET
    internal = sqlc.arg('internal')::boolean,
    updated_at = clock_timestamp()
WHERE id = sqlc.arg('id')::text;

-- name: AdminAcquireStripeSubscriptionLock :exec
-- Serializes assignments of the same Stripe subscription across organizations.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg('stripe_subscription_id')::text, 0));

-- name: AdminSetStripeSubscription :one
UPDATE billing_metadata
SET
    stripe_subscription_id = sqlc.arg('stripe_subscription_id')::text,
    stripe_billing_cycle_anchor = sqlc.arg('stripe_billing_cycle_anchor')::timestamptz,
    billing_cycle_anchor_day = sqlc.arg('billing_cycle_anchor_day')::integer,
    updated_at = clock_timestamp()
FROM organization_metadata
WHERE billing_metadata.organization_id = organization_metadata.id
  AND billing_metadata.organization_id = sqlc.arg('organization_id')::text
  AND billing_metadata.stripe_customer_id = sqlc.arg('stripe_customer_id')::text
  AND billing_metadata.stripe_subscription_id IS NULL
  AND organization_metadata.gram_account_type = 'payg'
  -- A redeemed partner's retained anchor is immutable accounting provenance.
  AND NOT EXISTS (
    SELECT 1 FROM organization_promotion_applications application
    WHERE application.organization_id = billing_metadata.organization_id
      AND application.redeemed_at IS NOT NULL
  )
  AND NOT EXISTS (
    SELECT 1
    FROM billing_metadata AS other
    WHERE other.stripe_subscription_id = sqlc.arg('stripe_subscription_id')::text
      AND other.organization_id <> billing_metadata.organization_id
  )
RETURNING billing_metadata.organization_id;

-- name: AdminSetStripeCustomer :one
INSERT INTO billing_metadata (organization_id, stripe_customer_id)
VALUES (sqlc.arg('organization_id')::text, sqlc.arg('stripe_customer_id')::text)
ON CONFLICT (organization_id) DO UPDATE
SET
    stripe_customer_id = EXCLUDED.stripe_customer_id,
    updated_at = clock_timestamp()
WHERE billing_metadata.stripe_customer_id IS NULL
  AND billing_metadata.stripe_subscription_id IS NULL
RETURNING organization_id;

-- name: LockSupportMatrix :exec
SELECT pg_advisory_xact_lock(719438201);

-- name: SeedSupportPlatforms :exec
-- The catalog owns a platform's name, vendor, family, surface and order, so
-- those follow the file on every start; staff edit facts, not platforms.
INSERT INTO support_matrix_platforms (slug, name, vendor, family, surface, sort_order)
SELECT value->>'id', value->>'name', value->>'vendor', value->>'family', value->>'surface', ordinality::integer
FROM jsonb_array_elements(sqlc.arg(catalog)::jsonb->'products') WITH ORDINALITY
ON CONFLICT (slug) DO UPDATE SET
    name = EXCLUDED.name,
    vendor = EXCLUDED.vendor,
    family = EXCLUDED.family,
    surface = EXCLUDED.surface,
    sort_order = EXCLUDED.sort_order,
    updated_at = clock_timestamp()
WHERE support_matrix_platforms.name IS DISTINCT FROM EXCLUDED.name
   OR support_matrix_platforms.vendor IS DISTINCT FROM EXCLUDED.vendor
   OR support_matrix_platforms.family IS DISTINCT FROM EXCLUDED.family
   OR support_matrix_platforms.surface IS DISTINCT FROM EXCLUDED.surface
   OR support_matrix_platforms.sort_order IS DISTINCT FROM EXCLUDED.sort_order;

-- name: SeedSupportPlans :exec
-- The catalog owns plans outright: a plan it names is (re)instated with the
-- catalog's vendor, name and order, and RetireSupportPlans below soft-deletes
-- the ones it no longer names.
INSERT INTO support_matrix_plans (slug, vendor, name, sort_order)
SELECT value->>'id', value->>'vendor', value->>'name', ordinality::integer
FROM jsonb_array_elements(sqlc.arg(catalog)::jsonb->'plans') WITH ORDINALITY
ON CONFLICT (slug) DO UPDATE SET
    vendor = EXCLUDED.vendor,
    name = EXCLUDED.name,
    sort_order = EXCLUDED.sort_order,
    deleted_at = NULL,
    updated_at = clock_timestamp()
WHERE support_matrix_plans.vendor IS DISTINCT FROM EXCLUDED.vendor
   OR support_matrix_plans.name IS DISTINCT FROM EXCLUDED.name
   OR support_matrix_plans.sort_order IS DISTINCT FROM EXCLUDED.sort_order
   OR support_matrix_plans.deleted_at IS NOT NULL;

-- name: RetireSupportPlans :exec
-- An organization that declared a retired plan keeps its vendor and loses the
-- plan: the stack reads plans through deleted_at IS NULL.
UPDATE support_matrix_plans
SET deleted_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE deleted_at IS NULL
  AND slug NOT IN (
    SELECT value->>'id'
    FROM jsonb_array_elements(sqlc.arg(catalog)::jsonb->'plans')
  );

-- name: SeedSupportMethods :exec
-- The catalog owns a method's name, vendor, plan notes and order, so those
-- follow the file on every start; staff edit a method's facts and platform
-- mappings, never the method itself.
INSERT INTO support_matrix_integration_methods (slug, name, vendor, plan_notes, sort_order)
SELECT value->>'id', value->>'name', value->>'vendor', value->>'plans', ordinality::integer
FROM jsonb_array_elements(sqlc.arg(catalog)::jsonb->'methods') WITH ORDINALITY
ON CONFLICT (slug) DO UPDATE SET
    name = EXCLUDED.name,
    vendor = EXCLUDED.vendor,
    plan_notes = EXCLUDED.plan_notes,
    sort_order = EXCLUDED.sort_order,
    updated_at = clock_timestamp()
WHERE support_matrix_integration_methods.name IS DISTINCT FROM EXCLUDED.name
   OR support_matrix_integration_methods.vendor IS DISTINCT FROM EXCLUDED.vendor
   OR support_matrix_integration_methods.plan_notes IS DISTINCT FROM EXCLUDED.plan_notes
   OR support_matrix_integration_methods.sort_order IS DISTINCT FROM EXCLUDED.sort_order;

-- name: SeedSupportCapabilities :exec
INSERT INTO support_matrix_capabilities (slug, name, category, sort_order)
SELECT value->>'id', value->>'name', value->>'group', ordinality::integer
FROM jsonb_array_elements(sqlc.arg(catalog)::jsonb->'capabilities') WITH ORDINALITY
ON CONFLICT (slug) DO NOTHING;

-- name: SeedSupportReferences :exec
INSERT INTO support_matrix_method_capabilities (integration_method_id, capability_id, status, notes, needs_verification)
SELECT m.id, c.id, f.value->>'status', f.value->>'note', (f.value->>'verify')::boolean
FROM jsonb_array_elements(sqlc.arg(catalog)::jsonb->'methods') AS source
CROSS JOIN LATERAL jsonb_each(source->'facts') AS f
JOIN support_matrix_integration_methods m ON m.slug = source->>'id'
JOIN support_matrix_capabilities c ON c.slug = f.key
ON CONFLICT (integration_method_id, capability_id) DO NOTHING;

-- name: ReadSupportMatrix :one
WITH reference_facts AS (
  SELECT m.slug AS method_slug, jsonb_object_agg(c.slug, jsonb_build_object('status', r.status, 'note', r.notes, 'verify', r.needs_verification)) AS facts
  FROM support_matrix_method_capabilities r
  JOIN support_matrix_integration_methods m ON m.id = r.integration_method_id AND m.deleted_at IS NULL
  JOIN support_matrix_capabilities c ON c.id = r.capability_id AND c.deleted_at IS NULL
  WHERE r.deleted_at IS NULL GROUP BY m.slug
), coverage_facts AS (
  SELECT f.method_platform_id, jsonb_object_agg(c.slug, jsonb_build_object('status', f.status, 'note', f.notes, 'verify', f.needs_verification)) AS facts
  FROM support_matrix_coverage f
  JOIN support_matrix_capabilities c ON c.id = f.capability_id AND c.deleted_at IS NULL
  WHERE f.deleted_at IS NULL GROUP BY f.method_platform_id
), mappings AS (
  SELECT m.slug || '/' || p.slug AS key,
    jsonb_build_object('applicability', mp.applicability, 'conditions', mp.conditions, 'facts', coalesce(cf.facts, '{}'::jsonb)) AS value
  FROM support_matrix_method_platforms mp
  JOIN support_matrix_integration_methods m ON m.id = mp.integration_method_id AND m.deleted_at IS NULL
  JOIN support_matrix_platforms p ON p.id = mp.platform_id AND p.deleted_at IS NULL
  LEFT JOIN coverage_facts cf ON cf.method_platform_id = mp.id
  WHERE mp.deleted_at IS NULL
)
SELECT jsonb_build_object(
 'methods', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', m.slug, 'name', m.name, 'vendor', m.vendor, 'plans', m.plan_notes, 'facts', coalesce(r.facts, '{}'::jsonb)) ORDER BY m.sort_order, m.slug), '[]'::jsonb) FROM support_matrix_integration_methods m LEFT JOIN reference_facts r ON r.method_slug = m.slug WHERE m.deleted_at IS NULL),
 'products', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', p.slug, 'name', p.name, 'vendor', p.vendor, 'family', p.family, 'surface', p.surface) ORDER BY p.sort_order, p.slug), '[]'::jsonb) FROM support_matrix_platforms p WHERE p.deleted_at IS NULL),
 'capabilities', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', c.slug, 'name', c.name, 'group', c.category) ORDER BY c.sort_order, c.slug), '[]'::jsonb) FROM support_matrix_capabilities c WHERE c.deleted_at IS NULL),
 'draft', jsonb_build_object('mappings', (SELECT coalesce(jsonb_object_agg(key, value), '{}'::jsonb) FROM mappings), 'references', (SELECT coalesce(jsonb_object_agg(method_slug, facts), '{}'::jsonb) FROM reference_facts))
)::jsonb AS snapshot;

-- name: UpsertSupportMapping :one
INSERT INTO support_matrix_method_platforms (integration_method_id, platform_id, applicability, conditions)
SELECT m.id, p.id, sqlc.arg(applicability)::text, sqlc.arg(conditions)::text
FROM support_matrix_integration_methods m, support_matrix_platforms p
WHERE m.slug = sqlc.arg(method_slug)::text AND p.slug = sqlc.arg(platform_slug)::text AND m.deleted_at IS NULL AND p.deleted_at IS NULL
ON CONFLICT (integration_method_id, platform_id) DO UPDATE SET applicability = EXCLUDED.applicability, conditions = EXCLUDED.conditions, updated_at = clock_timestamp(), deleted_at = NULL
RETURNING id;

-- name: UpsertSupportCoverage :exec
INSERT INTO support_matrix_coverage (method_platform_id, capability_id, status, notes, needs_verification)
SELECT sqlc.arg(mapping_id)::uuid, c.id, sqlc.arg(status)::text, sqlc.arg(notes)::text, sqlc.arg(needs_verification)::boolean
FROM support_matrix_capabilities c WHERE c.slug = sqlc.arg(capability_slug)::text AND c.deleted_at IS NULL
ON CONFLICT (method_platform_id, capability_id) DO UPDATE SET status = EXCLUDED.status, notes = EXCLUDED.notes, needs_verification = EXCLUDED.needs_verification, verified_at = NULL, updated_at = clock_timestamp(), deleted_at = NULL;

-- name: UpsertSupportReference :exec
INSERT INTO support_matrix_method_capabilities (integration_method_id, capability_id, status, notes, needs_verification)
SELECT m.id, c.id, sqlc.arg(status)::text, sqlc.arg(notes)::text, sqlc.arg(needs_verification)::boolean
FROM support_matrix_integration_methods m, support_matrix_capabilities c
WHERE m.slug = sqlc.arg(method_slug)::text AND c.slug = sqlc.arg(capability_slug)::text AND m.deleted_at IS NULL AND c.deleted_at IS NULL
ON CONFLICT (integration_method_id, capability_id) DO UPDATE SET status = EXCLUDED.status, notes = EXCLUDED.notes, needs_verification = EXCLUDED.needs_verification, verified_at = NULL, updated_at = clock_timestamp(), deleted_at = NULL;

-- name: AdminListUsers :many
SELECT u.id, u.email, u.display_name, u.last_login
FROM users u
WHERE u.deleted_at IS NULL AND u.workos_deleted_at IS NULL
AND NOT EXISTS (SELECT 1 FROM unnest(@name_patterns::text[]) p(pattern) WHERE NOT (u.display_name ILIKE p.pattern))
AND NOT EXISTS (SELECT 1 FROM unnest(@email_patterns::text[]) p(pattern) WHERE NOT (u.email ILIKE p.pattern))
AND (cardinality(@org_patterns::text[]) = 0 OR EXISTS (
    SELECT 1 FROM organization_user_relationships m JOIN organization_metadata o ON o.id = m.organization_id
    WHERE m.user_id = u.id AND m.deleted IS FALSE
    AND NOT EXISTS (SELECT 1 FROM unnest(@org_patterns::text[]) p(pattern) WHERE NOT (o.name ILIKE p.pattern OR o.slug ILIKE p.pattern))
))
AND NOT EXISTS (
    SELECT 1 FROM unnest(@any_patterns::text[]) p(pattern)
    WHERE NOT (u.display_name ILIKE p.pattern OR u.email ILIKE p.pattern OR EXISTS (
    SELECT 1 FROM organization_user_relationships m JOIN organization_metadata o ON o.id = m.organization_id
    WHERE m.user_id = u.id AND m.deleted IS FALSE AND (o.name ILIKE p.pattern OR o.slug ILIKE p.pattern)
 ))
)
ORDER BY lower(u.email), u.id LIMIT @page_limit::int OFFSET @page_offset::int;

-- name: AdminCountUsers :one
-- Keep eligibility and search predicates identical to AdminListUsers.
SELECT count(*)
FROM users u
WHERE u.deleted_at IS NULL AND u.workos_deleted_at IS NULL
AND NOT EXISTS (SELECT 1 FROM unnest(@name_patterns::text[]) p(pattern) WHERE NOT (u.display_name ILIKE p.pattern))
AND NOT EXISTS (SELECT 1 FROM unnest(@email_patterns::text[]) p(pattern) WHERE NOT (u.email ILIKE p.pattern))
AND (cardinality(@org_patterns::text[]) = 0 OR EXISTS (
    SELECT 1 FROM organization_user_relationships m JOIN organization_metadata o ON o.id = m.organization_id
    WHERE m.user_id = u.id AND m.deleted IS FALSE
    AND NOT EXISTS (SELECT 1 FROM unnest(@org_patterns::text[]) p(pattern) WHERE NOT (o.name ILIKE p.pattern OR o.slug ILIKE p.pattern))
))
AND NOT EXISTS (
    SELECT 1 FROM unnest(@any_patterns::text[]) p(pattern)
    WHERE NOT (u.display_name ILIKE p.pattern OR u.email ILIKE p.pattern OR EXISTS (
    SELECT 1 FROM organization_user_relationships m JOIN organization_metadata o ON o.id = m.organization_id
    WHERE m.user_id = u.id AND m.deleted IS FALSE AND (o.name ILIKE p.pattern OR o.slug ILIKE p.pattern)
 ))
);

-- name: AdminListUsersOrganizationPreviews :many
WITH ranked AS (
    SELECT m.user_id, o.id, o.name, o.slug, o.disabled_at,
    count(*) OVER (PARTITION BY m.user_id) AS organization_count,
    row_number() OVER (PARTITION BY m.user_id ORDER BY lower(o.name), o.slug, o.id) AS position
    FROM organization_user_relationships m JOIN organization_metadata o ON o.id = m.organization_id
    WHERE m.user_id = ANY(@user_ids::text[]) AND m.deleted IS FALSE
)
SELECT user_id, id, name, slug, disabled_at, organization_count FROM ranked WHERE position <= 3
ORDER BY user_id, position;

-- name: AdminListUserOrganizations :many
SELECT o.id, o.name, o.slug, o.disabled_at
FROM organization_user_relationships m JOIN organization_metadata o ON o.id = m.organization_id
WHERE m.user_id = @user_id::text AND m.deleted IS FALSE
ORDER BY lower(o.name), o.slug, o.id LIMIT @page_limit::int OFFSET @page_offset::int;

-- name: AdminCountUserOrganizations :one
SELECT (SELECT count(*) FROM organization_user_relationships m WHERE m.user_id = u.id AND m.deleted IS FALSE) AS total
FROM users u WHERE u.id = @user_id::text AND u.deleted_at IS NULL AND u.workos_deleted_at IS NULL;

-- name: AdminListObservedOktaApplicationNames :many
-- Staff-only, deliberately cross-tenant: the OIN key is public catalog data
-- and only counts and labels leave here, never organization ids. Only active
-- applications with a live assignment count, as suggestions do; Okta's own
-- applications are excluded by (name, sign-on mode) as the sync defines them.
-- Labels are admin-editable per tenant and are used for matching, capped.
WITH live AS (
    SELECT a.organization_id, a.name, a.label, a.sign_on_mode
    FROM okta_applications AS a
    WHERE a.removed_at IS NULL
      AND a.status = 'ACTIVE'
      AND EXISTS (
        SELECT 1 FROM okta_application_assignments AS s
        WHERE s.organization_id = a.organization_id
          AND s.identity_provider_connection_id = a.identity_provider_connection_id
          AND s.okta_app_id = a.okta_app_id
          AND s.removed_at IS NULL
      )
      AND NOT EXISTS (
        SELECT 1
        FROM ROWS FROM (unnest(sqlc.arg(internal_names)::text[]), unnest(sqlc.arg(internal_modes)::text[])) AS i(name, mode)
        WHERE i.name = a.name AND i.mode = a.sign_on_mode
      )
)
SELECT
    l.name,
    COUNT(DISTINCT l.organization_id)::integer AS organizations,
    (ARRAY(SELECT DISTINCT x.label FROM live AS x WHERE x.name = l.name ORDER BY x.label LIMIT 8))::text[] AS labels,
    (ARRAY(SELECT DISTINCT x.sign_on_mode FROM live AS x WHERE x.name = l.name ORDER BY x.sign_on_mode))::text[] AS sign_on_modes
FROM live AS l
GROUP BY l.name
ORDER BY organizations DESC, l.name;

-- name: AdminListRegistryOktaMappings :many
-- Every OIN name a catalog entry claims, published or not, so a candidate
-- already taken can say by whom.
SELECT
    e.id AS registry_entry_id,
    (e.data #>> '{server,name}')::text AS entry_name,
    (n.value #>> '{}')::text AS oin_name
FROM mcp_registry_entries AS e
CROSS JOIN LATERAL jsonb_array_elements(
    CASE WHEN jsonb_typeof(e.data #> '{_meta,com.speakeasy.ai/okta,oinNames}') = 'array'
        THEN e.data #> '{_meta,com.speakeasy.ai/okta,oinNames}'
        ELSE '[]'::jsonb
    END
) AS n(value)
WHERE jsonb_typeof(n.value) = 'string';

-- name: AdminListRegistryEntryFacts :many
-- The fields the Okta matcher reads, for every entry.
SELECT
    id AS registry_entry_id,
    data
FROM mcp_registry_entries
ORDER BY (data #>> '{server,name}') COLLATE "C";

-- Test fixture: an issuer row as the Okta connection references it.
-- name: AdminGetIssuerFixture :one
SELECT id, issuer
FROM remote_session_issuers
WHERE id = @id;

-- name: RejectOrganizationEntitlementsFixture :exec
ALTER TABLE organization_features ADD CONSTRAINT test_reject_entitlements CHECK (false) NOT VALID;

-- name: AdminGetMcpServerAuth :one
-- The server describeMcpServerHealth reports on, keyed on the mcp_servers id.
-- A toolset-backed wrapper takes its
-- issuer from its own row, not its toolset's, matching how the MCP endpoint
-- resolves it; the legacy OAuth columns live on the toolset only.
-- toolset_wrapper_count counts the live wrappers competing for the toolset's
-- slug, so the caller can drop a toolset slug that would also select another
-- wrapper's calls. A live canonical wrapper (id = toolset id) owns the slug
-- outright: it counts as one, and any other wrapper of that toolset as two.
-- url_slug is the slug in the /mcp/<slug> path clients call: the primary live
-- endpoint's (custom domain first, as endpointaddr.PrimaryEndpoint ranks them;
-- a domain root has no such path), else the server's own slug.
SELECT
    m.id,
    COALESCE(m.name, t.name, m.slug, m.id::text)::text AS name,
    m.toolset_id,
    m.remote_mcp_server_id,
    m.tunneled_mcp_server_id,
    m.visibility,
    m.created_at,
    m.user_session_issuer_id,
    t.external_oauth_server_id,
    COALESCE((
        SELECT e.slug FROM mcp_endpoints e
        WHERE e.mcp_server_id = m.id AND e.deleted IS FALSE AND e.is_domain_root IS NOT TRUE
        ORDER BY (e.custom_domain_id IS NULL), e.created_at, e.id
        LIMIT 1
    ), m.slug, '')::text AS url_slug,
    COALESCE(t.slug, '')::text AS toolset_slug,
    w.wrapper_count AS toolset_wrapper_count
FROM mcp_servers m
LEFT JOIN toolsets t ON t.id = m.toolset_id AND t.project_id = m.project_id AND t.deleted IS FALSE
CROSS JOIN LATERAL (
    SELECT CASE
        WHEN m.id = m.toolset_id THEN 1
        WHEN EXISTS (
            SELECT 1 FROM mcp_servers c
            WHERE c.id = m.toolset_id AND c.project_id = m.project_id AND c.deleted IS FALSE
        ) THEN 2
        ELSE (
            SELECT count(*) FROM mcp_servers o
            WHERE o.toolset_id = m.toolset_id AND o.project_id = m.project_id AND o.deleted IS FALSE
        )
    END::bigint AS wrapper_count
) w
WHERE m.id = @id
  AND m.project_id = @project_id
  AND m.deleted IS FALSE;

-- name: AdminGetUserSessionIssuer :one
-- The issuer a server in the project points at. It may be attached to the
-- project, the organization or the platform; one attached anywhere else is not
-- visible to the project and reads as absent.
SELECT
    i.id,
    i.slug,
    i.authn_challenge_mode,
    (EXTRACT(EPOCH FROM i.session_duration) / 3600)::bigint AS session_duration_hours,
    i.session_inactivity_timeout_seconds,
    i.attachment_scope,
    i.client_id_metadata_admission_mode,
    i.dynamic_client_registration_admission_mode,
    i.use_authentication_host,
    i.authorization_server_mode,
    -- Matches authserver.IssuerURLPinned: a pin only counts in shared mode.
    (i.authorization_server_mode = 'shared' AND i.pinned_issuer_url IS NOT NULL AND i.pinned_issuer_url <> '')::boolean AS issuer_url_pinned,
    i.trusted_remote_session_issuer_id,
    i.trusted_remote_session_client_id,
    i.created_at
FROM user_session_issuers i
WHERE i.id = @id
  AND i.deleted IS FALSE
  AND (i.project_id = @project_id::uuid
       OR (i.project_id IS NULL AND (i.organization_id IS NULL OR i.organization_id = @organization_id::text)));

-- name: AdminListOtherServersUsingIssuer :many
-- Live servers in the project, other than the one described, that share the
-- issuer.
SELECT m.id, COALESCE(m.name, t.name, m.slug, m.id::text)::text AS name
FROM mcp_servers m
LEFT JOIN toolsets t ON t.id = m.toolset_id AND t.project_id = m.project_id AND t.deleted IS FALSE
WHERE m.project_id = @project_id
  AND m.user_session_issuer_id = @user_session_issuer_id::uuid
  AND m.id <> @exclude_id
  AND m.deleted IS FALSE
ORDER BY 2, 1;

-- name: AdminUserSessionStats :one
-- A refresh soft-deletes a session row and inserts a new one, so
-- last_issued_at includes refreshes.
SELECT
    count(DISTINCT subject_urn) FILTER (WHERE subject_urn LIKE 'user:%')::bigint AS distinct_subjects_ever,
    count(DISTINCT subject_urn) FILTER (WHERE subject_urn LIKE 'user:%' AND created_at >= @window_start)::bigint AS distinct_subjects_in_window,
    min(created_at)::timestamptz AS first_issued_at,
    max(created_at)::timestamptz AS last_issued_at,
    count(*) FILTER (WHERE deleted IS FALSE AND refresh_expires_at > clock_timestamp())::bigint AS live
FROM user_sessions
WHERE user_session_issuer_id = @user_session_issuer_id;

-- name: AdminListIssuerRemoteSessionClients :many
-- Live registrations with consent provenance under this inbound issuer,
-- or used directly for its trusted login. Offered clients are reported by the
-- separate upstream authentication section. Never expose secrets or errors.
SELECT
    c.id,
    (c.client_id_metadata_uri IS NOT NULL)::boolean AS is_cimd,
    (c.client_id_issued_at IS NOT NULL)::boolean AS is_dcr,
    c.token_endpoint_auth_method,
    c.scope,
    c.grant_types,
    (c.identity_provider_connection_id IS NOT NULL)::boolean AS has_identity_provider_connection,
    c.attachment_scope,
    c.upstream_rejected_at,
    c.session_inactivity_timeout_seconds,
    c.session_maximum_duration_seconds,
    r.id AS issuer_id,
    r.slug AS issuer_slug,
    r.name AS issuer_name,
    r.issuer AS issuer_url,
    r.attachment_scope AS issuer_attachment_scope,
    (r.tunneled_mcp_server_id IS NOT NULL)::boolean AS issuer_tunneled,
    r.oidc AS issuer_oidc,
    r.passthrough AS issuer_passthrough,
    r.code_challenge_methods_supported AS issuer_code_challenge_methods_supported,
    r.client_id_metadata_document_supported AS issuer_cimd_supported,
    r.scope_override AS issuer_scope_override,
    r.omit_scope_fallback AS issuer_omit_scope_fallback,
    r.metadata_fetched_at AS issuer_metadata_fetched_at,
    r.metadata_last_error_at AS issuer_metadata_last_error_at,
    r.jwks_last_error_at AS issuer_jwks_last_error_at
FROM user_session_issuers AS usi
JOIN remote_session_clients AS c ON c.deleted IS FALSE AND (
  c.id = usi.trusted_remote_session_client_id OR EXISTS (
    SELECT 1 FROM remote_sessions AS s
    WHERE s.remote_session_client_id = c.id AND s.user_session_issuer_id = usi.id
      AND s.deleted IS FALSE
  )
)
JOIN remote_session_issuers r ON r.id = c.remote_session_issuer_id AND r.deleted IS FALSE
WHERE usi.id = @user_session_issuer_id
  AND (c.project_id = @project_id::uuid OR (c.project_id IS NULL AND (c.organization_id IS NULL OR c.organization_id = @organization_id::text)))
  AND (r.project_id = @project_id::uuid OR (r.project_id IS NULL AND (r.organization_id IS NULL OR r.organization_id = @organization_id::text)))
ORDER BY c.created_at, c.id;

-- name: AdminRemoteSessionStats :many
-- Per client: distinct users with a live outbound session, fresh
-- authorizations beyond each session's first, and the first link. Scope
-- the stats to this inbound issuer's recorded consent provenance.
SELECT
    remote_session_client_id,
    count(DISTINCT subject_urn) FILTER (WHERE deleted IS FALSE)::bigint AS linked_subjects,
    COALESCE(sum(grant_generation - 1), 0)::bigint AS reauthorizations,
    min(created_at)::timestamptz AS first_linked_at
FROM remote_sessions
WHERE remote_session_client_id = ANY(@remote_session_client_ids::uuid[])
  AND user_session_issuer_id = @user_session_issuer_id
GROUP BY remote_session_client_id;

-- name: AdminRemoteSessionValidationCounts :many
-- Live sessions per client and last validation status. Sessions never
-- validated have a NULL status and are left out. Use the same provenance
-- scope as AdminRemoteSessionStats.
SELECT
    remote_session_client_id,
    validation_status::text AS validation_status,
    count(*)::bigint AS sessions
FROM remote_sessions
WHERE remote_session_client_id = ANY(@remote_session_client_ids::uuid[])
  AND user_session_issuer_id = @user_session_issuer_id
  AND deleted IS FALSE
  AND validation_status IS NOT NULL
GROUP BY remote_session_client_id, validation_status;

-- name: AdminListCustomerUsageOrganizations :many
-- The paying organizations the customer usage page reports on: active
-- enterprise organizations not on a running or ending trial, and active pro or
-- payg organizations that never trialled. A missing billing_metadata row means
-- calendar-month cycles, the same fallback the per-organization page applies.
WITH organizations AS (
    SELECT
        om.id,
        om.name,
        om.slug,
        om.gram_account_type AS account_type,
        -- converted/demoted precede the dates: those rows keep an ends_at that would otherwise read as running or expired.
        CASE
            WHEN t.organization_id IS NULL THEN 'none'
            WHEN t.converted_at IS NOT NULL THEN 'converted'
            WHEN t.demoted_at IS NOT NULL THEN 'demoted'
            WHEN t.ends_at <= now() THEN 'expired'
            WHEN t.ends_at <= now() + INTERVAL '7 days' THEN 'ending_soon'
            ELSE 'running'
        END::text AS trial_state,
        coalesce(bm.billing_cycle_anchor_day, 1)::int AS billing_cycle_anchor_day,
        om.created_at
    FROM organization_metadata om
    LEFT JOIN trials t ON t.organization_id = om.id
    LEFT JOIN billing_metadata bm ON bm.organization_id = om.id
    WHERE om.disabled_at IS NULL
      AND om.gram_account_type IN ('enterprise', 'pro', 'payg')
)
SELECT id, name, slug, account_type, trial_state, billing_cycle_anchor_day, created_at
FROM organizations
WHERE (account_type = 'enterprise' AND trial_state NOT IN ('running', 'ending_soon'))
   OR (account_type IN ('pro', 'payg') AND trial_state = 'none')
ORDER BY lower(name) ASC, id ASC;

-- name: ListSignupOffers :many
SELECT * FROM signup_offers ORDER BY created_at DESC, id DESC;

-- name: CreateSignupOffer :one
INSERT INTO signup_offers (name, stripe_promotion_code_id, signup_flow)
VALUES (@name, @stripe_promotion_code_id, @signup_flow)
RETURNING *;

-- name: UpdateSignupOffer :one
UPDATE signup_offers SET name = @name, stripe_promotion_code_id = @stripe_promotion_code_id,
 signup_flow = @signup_flow, enabled = @enabled, updated_at = clock_timestamp()
WHERE id = @id RETURNING *;

-- name: AdminListOrganizationNamesByIDs :many
-- Labels the hook client grids, whose rows carry only organization ids.
SELECT id, name, slug
FROM organization_metadata
WHERE id = ANY(@ids::text[]);

-- name: AdminBackfillMCPConnectFromReadWrite :one
-- Makes the connect access that mcp:read and mcp:write imply explicit, ahead
-- of removing that implication. Every unexpired mcp:read or mcp:write grant
-- gets an mcp:connect grant for the same principal and selectors, every
-- dimension included. Effect is ignored, as grant loading ignores it.
--
-- The copy lasts as long as the access it mirrors: the latest expiry among the
-- grants it is copied from, or permanent when any of them is. An existing
-- connect grant on the same selectors is kept, and only extended when it would
-- otherwise end before the access it mirrors.
--
-- A connect grant still provisioned by the default auth permission backfill is
-- inferred and never outranks an inherited block, while the read or write
-- grant it now stands in for does. Taking it over, as an explicit grant write
-- does, keeps that precedence. It is not taken over when a temporary grant
-- would make a permanent connect grant explicit for good.
--
-- created_before, when set, limits the copy to grants written before it, so a
-- rerun after the implication is removed leaves view-only grants alone.
-- Writes nothing that is already in place, so it is safe to run again.
--
-- The source rows are locked FOR SHARE, so a revocation racing the backfill
-- either commits first, and its grant is skipped, or waits until the backfill
-- commits, as if it had run after it. A revoked grant is never copied.
WITH locked AS (
  SELECT g.organization_id, g.principal_urn, g.selectors, g.expires_at
  FROM principal_grants AS g
  WHERE g.scope IN ('mcp:read', 'mcp:write')
    AND (g.expires_at IS NULL OR g.expires_at > clock_timestamp())
    AND (sqlc.narg('created_before')::timestamptz IS NULL OR g.created_at < sqlc.narg('created_before')::timestamptz)
  FOR SHARE
),
sources AS (
  SELECT
    l.organization_id,
    l.principal_urn,
    l.selectors,
    CASE WHEN bool_or(l.expires_at IS NULL) THEN NULL ELSE max(l.expires_at) END AS expires_at
  FROM locked AS l
  GROUP BY l.organization_id, l.principal_urn, l.selectors
),
written AS (
  INSERT INTO principal_grants (organization_id, principal_urn, scope, selectors, expires_at)
  SELECT s.organization_id, s.principal_urn, 'mcp:connect', s.selectors, s.expires_at
  FROM sources AS s
  ON CONFLICT (organization_id, principal_urn, scope, selectors) DO UPDATE
  SET expires_at = EXCLUDED.expires_at, updated_at = clock_timestamp()
  WHERE principal_grants.expires_at IS NOT NULL
    AND (EXCLUDED.expires_at IS NULL OR EXCLUDED.expires_at > principal_grants.expires_at)
  RETURNING (xmax = 0) AS inserted
),
taken_over AS (
  UPDATE auth_permission_provisions AS p
  SET taken_over_at = clock_timestamp(), updated_at = clock_timestamp()
  FROM sources AS s
  WHERE p.organization_id = s.organization_id
    AND p.principal_urn = s.principal_urn
    AND p.scope = 'mcp:connect'
    AND p.selectors = s.selectors
    AND p.taken_over_at IS NULL
    AND (
      s.expires_at IS NULL
      OR NOT EXISTS (
        SELECT 1
        FROM principal_grants AS c
        WHERE c.organization_id = s.organization_id
          AND c.principal_urn = s.principal_urn
          AND c.scope = 'mcp:connect'
          AND c.selectors = s.selectors
          AND c.expires_at IS NULL
      )
    )
  RETURNING p.id
)
SELECT
  (SELECT count(*) FROM written WHERE inserted)::bigint AS inserted,
  (SELECT count(*) FROM written WHERE NOT inserted)::bigint AS extended,
  (SELECT count(*) FROM taken_over)::bigint AS taken_over;

-- name: AdminInsertPrincipalGrantFixture :exec
-- Test fixture: writes a grant row as stored, including temporary, expired
-- and backdated rows no single writer produces together.
INSERT INTO principal_grants (organization_id, principal_urn, scope, selectors, expires_at, created_at)
VALUES (
  @organization_id,
  @principal_urn,
  @scope,
  @selectors,
  sqlc.narg('expires_at')::timestamptz,
  COALESCE(sqlc.narg('created_at')::timestamptz, clock_timestamp())
);

-- name: AdminInsertAuthPermissionProvisionFixture :exec
-- Test fixture: records a grant as provisioned by the default auth
-- permission backfill.
INSERT INTO auth_permission_provisions (organization_id, principal_urn, scope, selectors, kind)
VALUES (@organization_id, @principal_urn, @scope, @selectors, 'attachment');

-- name: AdminGetConnectGrantExpiryFixture :one
-- Test fixture: reads the expiry of one principal's connect grant.
SELECT expires_at
FROM principal_grants
WHERE organization_id = @organization_id
  AND principal_urn = @principal_urn
  AND scope = 'mcp:connect'
  AND selectors = @selectors;

-- name: AdminBackdateUserSessionFixture :exec
-- Test fixture: no writer backdates a session.
UPDATE user_sessions SET created_at = @created_at WHERE id = @id;

-- name: AdminListPlatformMCPFeedback :many
-- Expired rows wait for the next submission in their organization to delete
-- them, so this read hides them itself.
SELECT
    f.id,
    f.organization_id,
    om.name AS organization_name,
    om.slug AS organization_slug,
    f.subject_urn,
    u.email AS user_email,
    f.category,
    f.rating,
    f.success,
    f.tool_name,
    f.failure_category,
    f.note,
    f.delivery_state,
    f.created_at,
    f.expires_at
FROM platform_mcp_feedback AS f
LEFT JOIN organization_metadata AS om ON om.id = f.organization_id
LEFT JOIN users AS u ON 'user:' || u.id = f.subject_urn
    AND u.deleted_at IS NULL
    AND u.workos_deleted_at IS NULL
WHERE f.expires_at > clock_timestamp()
ORDER BY f.created_at DESC, f.id DESC
LIMIT @row_limit;

-- name: AdminInsertPlatformMCPFeedbackFixture :exec
-- Test fixture: the Platform MCP writer sets its own timestamps and rate limits.
INSERT INTO platform_mcp_feedback (organization_id, subject_urn, category, rating, tool_name, note, idempotency_key, input_hash, created_at, expires_at)
VALUES (@organization_id, @subject_urn, @category, @rating, @tool_name, @note, @idempotency_key, 'fixture', @created_at, @expires_at);

-- name: AdminListCustomDomains :many
-- Staff-wide read across organizations. A domain with no observed routing
-- method matches the unknown filter, since no supported method was observed.
SELECT
    d.id,
    d.organization_id,
    om.name AS organization_name,
    om.slug AS organization_slug,
    d.domain,
    d.verified,
    d.activated,
    d.dns_target_token,
    d.dns_routing_method,
    d.dns_configuration_status,
    d.dns_checked_at,
    d.health_status,
    d.health_issue,
    d.health_checked_at,
    d.created_at
FROM custom_domains d
JOIN organization_metadata om ON om.id = d.organization_id
WHERE d.deleted IS FALSE
  AND (sqlc.narg(organization_id)::text IS NULL OR d.organization_id = sqlc.narg(organization_id)::text)
  AND (
    sqlc.narg(dns_routing_method)::text IS NULL
    OR COALESCE(d.dns_routing_method, 'unknown') = sqlc.narg(dns_routing_method)::text
  )
ORDER BY d.domain, d.id;

-- name: AdminListOrganizationAssistants :many
-- Every live assistant of an organization with its creator's membership, for
-- the staff identity and runtime migrations. Identity state is read
-- separately through assistantidentity.States, its single definition.
SELECT
    a.id,
    a.project_id,
    p.slug AS project_slug,
    p.name AS project_name,
    a.name,
    a.status,
    a.runtime_version,
    a.created_by_user_id,
    u.email AS created_by_user_email,
    (u.id IS NOT NULL AND u.deleted_at IS NULL AND EXISTS (
        SELECT 1 FROM organization_user_relationships r
        WHERE r.organization_id = a.organization_id
          AND r.user_id = a.created_by_user_id
          AND r.deleted_at IS NULL
    ))::boolean AS creator_active,
    a.created_at
FROM assistants a
JOIN projects p ON p.id = a.project_id AND p.organization_id = a.organization_id AND p.deleted IS FALSE
LEFT JOIN users u ON u.id = a.created_by_user_id
WHERE a.organization_id = @organization_id
  AND a.deleted IS FALSE
ORDER BY p.name, a.name, a.id;

-- name: AdminListAssistantOrganizations :many
SELECT o.id, o.name, o.slug, count(*)::bigint AS assistants
FROM organization_metadata o
JOIN projects p ON p.organization_id = o.id AND p.deleted IS FALSE
JOIN assistants a ON a.organization_id = o.id AND a.project_id = p.id AND a.deleted IS FALSE
GROUP BY o.id, o.name, o.slug
ORDER BY lower(o.name), o.id;

-- name: AdminListAssistantAgentNames :many
WITH bound AS (
 SELECT a.id AS assistant_id, a.project_id, a.name, g.id AS agent_id, g.name AS agent_name,
 g.owner_user_id, g.owner_reassignment_required_at, g.owner_reassignment_reason,
 CASE WHEN g.revoked_at IS NOT NULL THEN 'revoked' WHEN g.suspended_at IS NOT NULL THEN 'suspended' ELSE 'active' END::text AS lifecycle
 FROM assistants a
 JOIN projects p ON p.id = a.project_id AND p.organization_id = a.organization_id AND p.deleted IS FALSE
 JOIN assistant_agent_bindings b ON b.assistant_id = a.id AND b.project_id = a.project_id AND b.organization_id = a.organization_id AND b.deleted IS FALSE
 JOIN agents g ON g.id = b.agent_id AND g.organization_id = a.organization_id AND g.project_id = a.project_id AND g.deleted IS FALSE
 WHERE a.organization_id = @organization_id AND a.deleted IS FALSE
)
SELECT bound.*, CASE
 WHEN agent_name <> 'Assistant ' || assistant_id::text OR agent_name = name THEN 'not_needed'
 WHEN EXISTS (SELECT 1 FROM agents other WHERE other.organization_id = @organization_id AND other.deleted IS FALSE AND other.id <> bound.agent_id AND lower(other.name) = lower(bound.name))
 OR EXISTS (SELECT 1 FROM bound other WHERE other.agent_id <> bound.agent_id AND other.agent_name = 'Assistant ' || other.assistant_id::text AND lower(other.name) = lower(bound.name)) THEN 'conflict'
 ELSE 'pending' END::text AS repair_state
FROM bound ORDER BY assistant_id;

-- name: AdminLockAssistantAgentNames :exec
SELECT a.id FROM assistants a
JOIN projects p ON p.id = a.project_id AND p.organization_id = a.organization_id AND p.deleted IS FALSE
JOIN assistant_agent_bindings b ON b.assistant_id = a.id AND b.project_id = a.project_id AND b.organization_id = a.organization_id AND b.deleted IS FALSE
JOIN agents g ON g.id = b.agent_id AND g.organization_id = a.organization_id AND g.project_id = a.project_id AND g.deleted IS FALSE
WHERE a.organization_id = @organization_id AND a.deleted IS FALSE
ORDER BY a.id FOR UPDATE OF a, p, b, g;

-- name: AdminRepairAssistantAgentName :execrows
UPDATE agents SET name = @name, updated_at = clock_timestamp()
WHERE id = @agent_id AND organization_id = @organization_id AND project_id = @project_id
AND deleted IS FALSE AND name = @old_name;

-- name: AdminListAssistantBuiltinGrantTargets :many
-- Every live assistant of an organization with a live bound dedicated agent,
-- plus whether it is the project's managed assistant. Locked in assistant ID
-- order so concurrent backfills serialize cleanly.
SELECT
    a.id AS assistant_id,
    a.project_id,
    a.name,
    g.id AS agent_id,
    g.name AS agent_name,
    EXISTS (
        SELECT 1
        FROM project_managed_assistants pma
        WHERE pma.project_id = a.project_id
          AND pma.assistant_id = a.id
    )::boolean AS is_managed,
    COALESCE(
        (
            SELECT array_agg(DISTINCT ti.auth_client_id ORDER BY ti.auth_client_id)
            FROM trigger_instances ti
            WHERE ti.project_id = a.project_id
              AND ti.definition_slug = 'slack'
              AND ti.target_kind = 'assistant'
              AND ti.target_ref = a.id::text
              AND ti.auth_client_id IS NOT NULL
              AND ti.deleted IS FALSE
        ),
        ARRAY[]::uuid[]
    )::uuid[] AS slack_auth_client_ids
FROM assistants a
JOIN projects p ON p.id = a.project_id AND p.organization_id = a.organization_id AND p.deleted IS FALSE
JOIN assistant_agent_bindings b ON b.assistant_id = a.id AND b.project_id = a.project_id AND b.organization_id = a.organization_id AND b.deleted IS FALSE
JOIN agents g ON g.id = b.agent_id AND g.organization_id = a.organization_id AND g.project_id = a.project_id AND g.deleted IS FALSE
WHERE a.organization_id = @organization_id
  AND a.deleted IS FALSE
ORDER BY a.id
FOR UPDATE OF a, b, g;

-- name: AdminGetMCPServerSourceToolset :one
SELECT t.slug, COALESCE(s.tool_variations_group_id, t.tool_variations_group_id, '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS variations_group_id
FROM mcp_servers s
JOIN projects p ON p.id = s.project_id AND p.deleted IS FALSE
JOIN organization_metadata o ON o.id = p.organization_id AND o.disabled_at IS NULL
LEFT JOIN toolsets t ON t.id = s.toolset_id AND t.project_id = p.id
    AND t.organization_id = o.id AND t.deleted IS FALSE
WHERE s.id = @server_id AND s.project_id = @project_id
    AND o.id = @organization_id AND s.deleted IS FALSE
    AND (s.toolset_id IS NULL OR t.id IS NOT NULL);

-- name: AdminListMCPServerOpenAPISources :many
SELECT DISTINCT a.id, a.name, a.url, a.content_type
FROM http_tool_definitions h
JOIN deployments_openapiv3_assets d ON d.id = h.openapiv3_document_id
JOIN assets a ON a.id = d.asset_id
WHERE h.id = ANY(@tool_ids::uuid[]) AND h.project_id = @project_id
    AND a.project_id = @project_id AND a.deleted IS FALSE
    AND h.deleted IS FALSE
ORDER BY a.name, a.id;

-- name: AdminListHooksPublishState :many
-- One row per marketplace repository: its organization and the hooks generator
-- version it last published. Feeds the hooks release progress counts.
SELECT
    p.organization_id,
    o.slug AS organization_slug,
    COALESCE(c.published_hooks_version, '')::text AS published_hooks_version
FROM plugin_github_connections c
JOIN projects p ON p.id = c.project_id AND p.deleted IS FALSE
JOIN organization_metadata o ON o.id = p.organization_id;

-- name: AdminListOrganizationEncryptionTransitions :many
-- Every organization with its transition state for one use case. An
-- organization without a transition row for the use case is in platform_key,
-- so the LEFT JOIN reports it there and the state filter matches it.
--
-- The caller reads which organizations have values from the use case's copy
-- stores and passes them as three parallel arrays. with_values_only keeps just
-- those organizations; sort_by_last_written lists the most recently written
-- first, then every other organization oldest first. Pages with LIMIT and
-- OFFSET: the list is staff-only and small.
WITH organizations_with_values AS (
  SELECT v.organization_id, v.value_count, v.last_written_at
  FROM ROWS FROM (
    unnest(@value_organization_ids::text[]),
    unnest(@value_counts::bigint[]),
    unnest(@value_last_written_at::timestamptz[])
  ) AS v(organization_id, value_count, last_written_at)
)
SELECT
  om.id AS organization_id,
  om.name,
  om.slug,
  (om.disabled_at IS NOT NULL)::boolean AS disabled,
  COALESCE(t.state, 'platform_key')::text AS state,
  t.state_changed_at,
  t.platform_copies_cleared_at,
  t.last_backfill_started_at,
  t.last_backfill_completed_at,
  t.last_backfill_remaining_count,
  t.last_backfill_unreadable_count,
  t.last_backfill_error,
  t.last_verified_at,
  COALESCE(v.value_count, 0)::bigint AS value_count,
  v.last_written_at::timestamptz AS last_written_at
FROM organization_metadata om
LEFT JOIN organization_encryption_transitions t
  ON t.organization_id = om.id
  AND t.use_case = @use_case
LEFT JOIN organizations_with_values v ON v.organization_id = om.id
WHERE (NOT @with_values_only::boolean OR v.organization_id IS NOT NULL)
  AND (
    sqlc.narg('state')::text IS NULL
    OR COALESCE(t.state, 'platform_key') = sqlc.narg('state')::text
  )
ORDER BY
  CASE WHEN @sort_by_last_written::boolean THEN v.last_written_at END DESC NULLS LAST,
  om.created_at,
  om.id
LIMIT @limit_value
OFFSET @offset_value;

-- name: AdminCountOrganizationEncryptionTransitionStates :many
-- How many organizations are in each transition state for one use case,
-- counting organizations without a row as platform_key. with_values_only
-- counts just the organizations in value_organization_ids, as
-- AdminListOrganizationEncryptionTransitions lists them.
SELECT
  COALESCE(t.state, 'platform_key')::text AS state,
  count(*) AS organizations
FROM organization_metadata om
LEFT JOIN organization_encryption_transitions t
  ON t.organization_id = om.id
  AND t.use_case = @use_case
WHERE NOT @with_values_only::boolean
   OR om.id = ANY(@value_organization_ids::text[])
GROUP BY 1
ORDER BY 1;

-- The AI client catalog is global reference data, not tenant-owned, so these
-- queries have no organization or project scope.

-- name: AdminListAIProducts :many
SELECT
  p.id,
  p.display_name,
  p.category,
  p.vendor_key,
  p.deleted,
  p.updated_at,
  (
    SELECT count(*)
    FROM ai_product_cimd_documents d
    WHERE d.ai_product_id = p.id AND d.deleted IS FALSE
  )::bigint AS document_count
FROM ai_products p
WHERE (@include_deleted::boolean OR p.deleted IS FALSE)
  AND (
    sqlc.narg('query')::text IS NULL
    OR strpos(lower(p.id), lower(sqlc.narg('query')::text)) > 0
    OR strpos(lower(p.display_name), lower(sqlc.narg('query')::text)) > 0
  )
-- Live products lead; within each group an exact ID match leads, so the
-- limit never hides a live one.
ORDER BY
  p.deleted,
  (sqlc.narg('query')::text IS NOT NULL AND p.id = lower(sqlc.narg('query')::text)) DESC,
  lower(p.display_name),
  p.id COLLATE "C"
LIMIT @row_limit;

-- NULL array elements are dropped and nested arrays flattened so one bad row
-- cannot fail the read. The block count counts organizations, not rows. A row
-- matches by its catalog link, or by id only when it is a legacy unlinked
-- decision-only row, so an organization's own target that reuses the id is
-- not counted.
-- name: AdminGetAIProduct :one
SELECT
  p.id,
  p.vendor_key,
  p.display_name,
  p.category,
  ARRAY(SELECT e FROM unnest(p.bundle_ids) AS e WHERE e IS NOT NULL)::text[] AS bundle_ids,
  ARRAY(SELECT e FROM unnest(p.binaries) AS e WHERE e IS NOT NULL)::text[] AS binaries,
  ARRAY(SELECT e FROM unnest(p.config_dirs) AS e WHERE e IS NOT NULL)::text[] AS config_dirs,
  ARRAY(SELECT e FROM unnest(p.process_names) AS e WHERE e IS NOT NULL)::text[] AS process_names,
  p.version_plist_key,
  ARRAY(SELECT e FROM unnest(p.client_info_names) AS e WHERE e IS NOT NULL)::text[] AS client_info_names,
  p.created_by,
  p.updated_by,
  p.created_at,
  p.updated_at,
  p.deleted,
  (
    SELECT count(DISTINCT t.organization_id)
    FROM ai_scan_targets t
    WHERE t.status = 'blocked'
      AND (
        t.ai_product_id = p.id
        OR (
          t.id = p.id AND t.ai_product_id IS NULL
          AND t.display_name IS NULL AND t.category IS NULL AND t.version_plist_key IS NULL
          AND cardinality(t.bundle_ids) = 0 AND cardinality(t.binaries) = 0
          AND cardinality(t.config_dirs) = 0 AND cardinality(t.process_names) = 0
          AND cardinality(t.cimd_vendor_keys) = 0 AND cardinality(t.oauth_client_ids) = 0
          AND cardinality(t.client_info_names) = 0
        )
      )
  )::bigint AS blocked_organization_count
FROM ai_products p
WHERE p.id = @id;

-- name: AdminListAIProductDocuments :many
SELECT
  id,
  url,
  display_name,
  enabled,
  is_pattern,
  verified_at,
  verification_error,
  created_by,
  updated_by,
  deleted,
  created_at,
  updated_at
FROM ai_product_cimd_documents
WHERE ai_product_id = @ai_product_id
ORDER BY deleted, url COLLATE "C", id;

-- Catalog writes are staff edits to global reference data. Every write takes
-- this lock first, so the whole-catalog check a write runs before commit sees
-- no other write in flight.
-- name: AdminLockAICatalog :exec
SELECT pg_advisory_xact_lock(hashtextextended('ai_products:staff-write', 0));

-- name: AdminGetAIProductState :one
SELECT id, vendor_key, deleted, updated_at FROM ai_products WHERE id = @id;

-- name: AdminCountOtherLiveAIProductsWithVendorKey :one
SELECT count(*)::bigint FROM ai_products
WHERE vendor_key = @vendor_key AND id <> @id AND deleted IS FALSE;

-- Staff catalog checks read organizations' scan targets across every
-- organization and return counts only. A product joining a vendor key an
-- organization's own target names would widen that target's matcher.
-- No index serves either filter; the table is small and the writes are rare.
-- name: AdminCountOrganizationsNamingVendorKey :one
SELECT count(DISTINCT organization_id)::bigint FROM ai_scan_targets
WHERE @vendor_key::text = ANY(cimd_vendor_keys);

-- Organizations' own targets already claiming a client id or vendor key a
-- write would newly give a catalog default.
-- name: AdminCountOrganizationsClaiming :one
SELECT count(DISTINCT organization_id)::bigint FROM ai_scan_targets
WHERE btrim(COALESCE(display_name, '')) <> ''
  AND (oauth_client_ids && @client_ids::text[] OR cimd_vendor_keys && @vendor_keys::text[]);

-- Organizations whose own targets fit beside the catalog defaults before a
-- write but would exceed the device list cap after it.
-- name: AdminCountOrganizationsOverTargetCap :one
SELECT count(*)::bigint FROM (
  SELECT organization_id FROM ai_scan_targets
  WHERE btrim(COALESCE(display_name, '')) <> '' AND NOT (id = ANY(@default_ids::text[]))
  GROUP BY organization_id
  HAVING count(*) + @default_count::bigint > @max_targets::bigint
    AND count(*) + @before_count::bigint <= @max_targets::bigint
) over_cap;

-- Organizations with their own target under any of the ids.
-- name: AdminCountOrganizationTargetsWithIDs :one
SELECT count(DISTINCT organization_id)::bigint FROM ai_scan_targets
WHERE id = ANY(@ids::text[]) AND btrim(COALESCE(display_name, '')) <> '';


-- name: AdminCreateAIProduct :execrows
INSERT INTO ai_products (
  id, vendor_key, display_name, category, bundle_ids, binaries, config_dirs,
  process_names, version_plist_key, client_info_names, created_by, updated_by
) VALUES (
  @id, @vendor_key, @display_name, sqlc.narg('category'), @bundle_ids::text[],
  @binaries::text[], @config_dirs::text[], @process_names::text[],
  sqlc.narg('version_plist_key'), @client_info_names::text[], @actor::text, @actor::text
)
ON CONFLICT (id) DO NOTHING;

-- Applies only to a live product still at the revision the edit was made from.
-- name: AdminUpdateAIProduct :execrows
UPDATE ai_products
SET display_name = @display_name,
  category = sqlc.narg('category'),
  bundle_ids = @bundle_ids::text[],
  binaries = @binaries::text[],
  config_dirs = @config_dirs::text[],
  process_names = @process_names::text[],
  version_plist_key = sqlc.narg('version_plist_key'),
  client_info_names = @client_info_names::text[],
  updated_by = @actor::text,
  updated_at = clock_timestamp()
WHERE id = @id AND deleted IS FALSE AND updated_at = @revision::timestamptz;

-- Documents are left as they are, so a restore brings them back with it.
-- name: AdminSetAIProductDeleted :execrows
UPDATE ai_products
SET deleted_at = CASE WHEN @deleted::boolean THEN clock_timestamp() ELSE NULL END,
  updated_by = @actor::text,
  updated_at = clock_timestamp()
WHERE id = @id AND deleted <> @deleted::boolean;

-- name: AdminGetAIProductDocumentState :one
SELECT d.ai_product_id, d.url, d.is_pattern, d.enabled, d.deleted, p.deleted AS product_deleted
FROM ai_product_cimd_documents d
JOIN ai_products p ON p.id = d.ai_product_id
WHERE d.id = @id;

-- A live URL belongs to one document; this names its owner for the conflict.
-- name: AdminFindLiveAIProductDocumentByURL :one
SELECT d.id, d.ai_product_id, d.is_pattern, p.display_name AS product_display_name, p.deleted AS product_deleted
FROM ai_product_cimd_documents d
JOIN ai_products p ON p.id = d.ai_product_id
WHERE d.url = @url AND d.deleted IS FALSE;

-- verified records that the live document passed a check just now.
-- name: AdminCreateAIProductDocument :one
INSERT INTO ai_product_cimd_documents (
  ai_product_id, url, display_name, enabled, is_pattern, verified_at, created_by, updated_by
)
SELECT p.id, @url, @display_name, @enabled, @is_pattern,
  CASE WHEN @verified::boolean THEN clock_timestamp() END,
  @actor::text, @actor::text
FROM ai_products p
WHERE p.id = @ai_product_id AND p.deleted IS FALSE
RETURNING id;

-- name: AdminSetAIProductDocumentEnabled :execrows
UPDATE ai_product_cimd_documents d
SET enabled = @enabled, updated_by = @actor::text, updated_at = clock_timestamp()
FROM ai_products p
WHERE d.id = @id AND p.id = d.ai_product_id
  AND d.deleted IS FALSE AND p.deleted IS FALSE AND d.enabled <> @enabled;

-- name: AdminDeleteAIProductDocument :execrows
UPDATE ai_product_cimd_documents d
SET deleted_at = clock_timestamp(), updated_by = @actor::text, updated_at = clock_timestamp()
FROM ai_products p
WHERE d.id = @id AND p.id = d.ai_product_id
  AND d.deleted IS FALSE AND p.deleted IS FALSE;

-- A check is not an edit, so the document's change stamp stays. A NULL
-- verification_error records a pass.
-- name: AdminSetAIProductDocumentVerification :execrows
UPDATE ai_product_cimd_documents d
SET verified_at = clock_timestamp(), verification_error = sqlc.narg('verification_error')::text
FROM ai_products p
WHERE d.id = @id AND p.id = d.ai_product_id
  AND d.deleted IS FALSE AND p.deleted IS FALSE;

-- Approved candidates whose document, or its product, is deleted. Locks them
-- so a removal and a concurrent decision serialize.
-- name: AdminListApprovedCIMDClientCandidatesOnRemovedDocuments :many
SELECT c.id, c.url
FROM cimd_client_candidates AS c
JOIN ai_product_cimd_documents AS d ON d.id = c.document_id
JOIN ai_products AS p ON p.id = d.ai_product_id
WHERE c.status = 'approved'
  AND (d.deleted OR p.deleted)
ORDER BY c.id
FOR UPDATE OF c;

-- Returns approved candidates to review, clearing the approval. reviewed_at
-- takes the reopen time, so an approval that started before this can tell
-- the review moved on; recording sightings never writes it.
-- name: AdminReopenCIMDClientCandidates :many
UPDATE cimd_client_candidates
SET
  status = 'pending',
  reason = NULL,
  reviewed_by = NULL,
  reviewed_at = clock_timestamp(),
  document_id = NULL,
  updated_at = clock_timestamp()
WHERE id = ANY(@ids::uuid[])
  AND status = 'approved'
RETURNING id;

-- CIMD client candidates are global staff review data. Sightings carry an
-- issuer's organization; a NULL organization is a platform-wide issuer.

-- Pending candidates, widest reach first. Reach is the sort key, so it is
-- computed for every pending candidate before the limit; the recorder caps
-- pending candidates per issuer, which keeps that set small.
-- name: AdminListPendingCIMDClientCandidates :many
SELECT
  c.id,
  c.url,
  c.client_name,
  c.status,
  c.first_seen_at,
  c.last_seen_at,
  c.reviewed_at,
  reach.issuer_count,
  reach.organization_count,
  reach.platform_wide
FROM cimd_client_candidates AS c
CROSS JOIN LATERAL (
  -- Live issuers only: a soft-deleted issuer, or one whose project is
  -- soft-deleted, no longer reaches anyone.
  SELECT
    count(*)::bigint AS issuer_count,
    count(DISTINCT s.organization_id)::bigint AS organization_count,
    COALESCE(bool_or(s.organization_id IS NULL), false)::boolean AS platform_wide
  FROM cimd_client_candidate_sightings AS s
  JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
  LEFT JOIN projects AS project ON project.id = iss.project_id
  WHERE s.candidate_id = c.id
    AND iss.deleted IS FALSE
    AND (iss.project_id IS NULL OR project.deleted IS FALSE)
) AS reach
WHERE c.status = 'pending'
  AND (
    sqlc.narg('query')::text IS NULL
    OR strpos(lower(c.url), lower(sqlc.narg('query')::text)) > 0
    OR strpos(lower(COALESCE(c.client_name, '')), lower(sqlc.narg('query')::text)) > 0
  )
ORDER BY
  reach.organization_count DESC,
  reach.platform_wide DESC,
  reach.issuer_count DESC,
  c.last_seen_at DESC,
  c.id
LIMIT @row_limit;

-- Decided candidates, most recently decided first. Decided rows are never
-- deleted, so the page is chosen first and reach is computed for it alone.
-- name: AdminListDecidedCIMDClientCandidates :many
WITH page AS (
  SELECT c.id
  FROM cimd_client_candidates AS c
  WHERE c.status = @status::text
    AND (
      sqlc.narg('query')::text IS NULL
      OR strpos(lower(c.url), lower(sqlc.narg('query')::text)) > 0
      OR strpos(lower(COALESCE(c.client_name, '')), lower(sqlc.narg('query')::text)) > 0
    )
  ORDER BY c.reviewed_at DESC NULLS LAST, c.last_seen_at DESC, c.id
  LIMIT @row_limit
)
SELECT
  c.id,
  c.url,
  c.client_name,
  c.status,
  c.first_seen_at,
  c.last_seen_at,
  c.reviewed_at,
  reach.issuer_count,
  reach.organization_count,
  reach.platform_wide
FROM page
JOIN cimd_client_candidates AS c ON c.id = page.id
CROSS JOIN LATERAL (
  -- Live issuers only: a soft-deleted issuer, or one whose project is
  -- soft-deleted, no longer reaches anyone.
  SELECT
    count(*)::bigint AS issuer_count,
    count(DISTINCT s.organization_id)::bigint AS organization_count,
    COALESCE(bool_or(s.organization_id IS NULL), false)::boolean AS platform_wide
  FROM cimd_client_candidate_sightings AS s
  JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
  LEFT JOIN projects AS project ON project.id = iss.project_id
  WHERE s.candidate_id = c.id
    AND iss.deleted IS FALSE
    AND (iss.project_id IS NULL OR project.deleted IS FALSE)
) AS reach
ORDER BY c.reviewed_at DESC NULLS LAST, c.last_seen_at DESC, c.id;

-- name: AdminGetCIMDClientCandidate :one
SELECT
  c.id,
  c.url,
  c.client_name,
  c.status,
  c.reason,
  c.reviewed_by,
  c.reviewed_at,
  c.document_id,
  d.ai_product_id AS product_id,
  p.display_name AS product_name,
  -- Whether the approval's document and its product are both still live.
  COALESCE(d.deleted IS FALSE AND p.deleted IS FALSE, false)::boolean AS document_live,
  c.first_seen_at,
  c.last_seen_at
FROM cimd_client_candidates AS c
LEFT JOIN ai_product_cimd_documents AS d ON d.id = c.document_id
LEFT JOIN ai_products AS p ON p.id = d.ai_product_id
WHERE c.id = @id;

-- Most recent first, soft-deleted issuers included. Filtered by
-- cimd_client_candidate_sightings_candidate_issuer_key; the sort is in memory.
-- Each row carries the candidate's reach, so the two come from one statement
-- and agree; no rows means no sightings and so no reach.
-- name: AdminListCIMDClientCandidateSightings :many
WITH reach AS (
  -- Live issuers only: a soft-deleted issuer, or one whose project is
  -- soft-deleted, no longer reaches anyone.
  SELECT
    count(*)::bigint AS issuer_count,
    count(DISTINCT rs.organization_id)::bigint AS organization_count,
    COALESCE(bool_or(rs.organization_id IS NULL), false)::boolean AS platform_wide
  FROM cimd_client_candidate_sightings AS rs
  JOIN user_session_issuers AS riss ON riss.id = rs.user_session_issuer_id
  LEFT JOIN projects AS rproject ON rproject.id = riss.project_id
  WHERE rs.candidate_id = @candidate_id
    AND riss.deleted IS FALSE
    AND (riss.project_id IS NULL OR rproject.deleted IS FALSE)
)
SELECT
  reach.issuer_count,
  reach.organization_count,
  reach.platform_wide,
  s.user_session_issuer_id,
  iss.slug AS issuer_slug,
  -- Same liveness rule as reach: a deleted project takes its issuers with it.
  (iss.deleted OR COALESCE(project.deleted, false))::boolean AS issuer_deleted,
  s.organization_id,
  om.name AS organization_name,
  om.slug AS organization_slug,
  s.last_seen_at
FROM cimd_client_candidate_sightings AS s
JOIN user_session_issuers AS iss ON iss.id = s.user_session_issuer_id
LEFT JOIN projects AS project ON project.id = iss.project_id
LEFT JOIN organization_metadata AS om ON om.id = s.organization_id
CROSS JOIN reach
WHERE s.candidate_id = @candidate_id
ORDER BY s.last_seen_at DESC, s.user_session_issuer_id
LIMIT @row_limit;

-- Decides only a pending candidate, so two concurrent decisions cannot both
-- land and a decision is never changed. Returns no row when it changed nothing.
-- name: AdminDecideCIMDClientCandidate :one
UPDATE cimd_client_candidates
SET
  status = @status::text,
  reason = sqlc.narg('reason')::text,
  reviewed_by = @reviewed_by::text,
  reviewed_at = clock_timestamp(),
  updated_at = clock_timestamp()
WHERE id = @id
  AND status = 'pending'
RETURNING id, url;

-- Locks one candidate for an approval, with the product its document belongs
-- to, so a concurrent decision waits for the approval to commit or roll back.
-- name: AdminLockCIMDClientCandidateForApproval :one
SELECT
  c.status,
  c.url,
  c.reviewed_by,
  d.ai_product_id AS product_id,
  COALESCE(d.deleted IS FALSE AND p.deleted IS FALSE, false)::boolean AS document_live,
  c.reviewed_at,
  c.document_id
FROM cimd_client_candidates AS c
LEFT JOIN ai_product_cimd_documents AS d ON d.id = c.document_id
LEFT JOIN ai_products AS p ON p.id = d.ai_product_id
WHERE c.id = @id
FOR UPDATE OF c;

-- Approves only a pending candidate, as AdminDecideCIMDClientCandidate decides.
-- name: AdminApproveCIMDClientCandidate :execrows
UPDATE cimd_client_candidates
SET
  status = 'approved',
  reason = NULL,
  reviewed_by = @reviewed_by::text,
  reviewed_at = clock_timestamp(),
  document_id = @document_id::uuid,
  updated_at = clock_timestamp()
WHERE id = @id
  AND status = 'pending';

-- name: AdminListAssistantSlackMigrationTargets :many
-- Every live assistant in live projects of an organization, with its live bound
-- dedicated agent ID when present. Locked in assistant ID order so concurrent
-- Slack migrations serialize cleanly.
SELECT
    a.id AS assistant_id,
    a.project_id,
    a.name,
    g.id AS agent_id
FROM assistants a
JOIN projects p
  ON p.id = a.project_id
 AND p.organization_id = a.organization_id
 AND p.deleted IS FALSE
LEFT JOIN assistant_agent_bindings b
  ON b.assistant_id = a.id
 AND b.project_id = a.project_id
 AND b.organization_id = a.organization_id
 AND b.deleted IS FALSE
LEFT JOIN agents g
  ON g.id = b.agent_id
 AND g.organization_id = a.organization_id
 AND g.project_id = a.project_id
 AND g.deleted IS FALSE
WHERE a.organization_id = @organization_id
  AND a.deleted IS FALSE
ORDER BY a.id
FOR UPDATE OF a;

-- name: AdminListAssistantSlackTriggers :many
-- Every live Slack trigger instance targeting one assistant in a project.
SELECT
    ti.id,
    ti.organization_id,
    ti.project_id,
    ti.definition_slug,
    ti.name,
    ti.environment_id,
    ti.auth_client_id,
    ti.target_kind,
    ti.target_ref,
    ti.target_display,
    ti.config_json,
    ti.status,
    ti.created_at,
    ti.updated_at
FROM trigger_instances ti
WHERE ti.organization_id = @organization_id
  AND ti.project_id = @project_id
  AND ti.definition_slug = 'slack'
  AND ti.target_kind = 'assistant'
  AND ti.target_ref = @assistant_id::text
  AND ti.status <> 'suspended'
  AND ti.deleted IS FALSE
ORDER BY ti.created_at, ti.id
FOR UPDATE OF ti;

-- name: AdminListAssistantSlackToolsets :many
-- Every hosted toolset attached to one assistant whose latest version includes
-- at least one tools:platform:slack:* tool URN.
SELECT
    ams.mcp_server_id,
    ams.environment_id AS attachment_environment_id,
    ts.id AS toolset_id,
    ts.name AS toolset_name,
    ts.slug AS toolset_slug,
    ts.default_environment_slug,
    latest.tool_urns::text[] AS tool_urns
FROM assistant_mcp_servers ams
JOIN mcp_servers ms
  ON ms.id = ams.mcp_server_id
 AND ms.project_id = ams.project_id
 AND ms.deleted IS FALSE
JOIN toolsets ts
  ON ts.id = ms.toolset_id
 AND ts.project_id = ams.project_id
 AND ts.organization_id = @organization_id
 AND ts.deleted IS FALSE
JOIN LATERAL (
    SELECT tv.tool_urns
    FROM toolset_versions tv
    WHERE tv.toolset_id = ts.id
      AND tv.deleted IS FALSE
    ORDER BY tv.version DESC
    LIMIT 1
) latest ON TRUE
WHERE ams.assistant_id = @assistant_id
  AND ams.project_id = @project_id
  AND EXISTS (
      SELECT 1
      FROM unnest(latest.tool_urns) AS u(tool_urn)
      WHERE u.tool_urn LIKE 'tools:platform:slack:%'
  )
ORDER BY ts.id;

-- name: AdminGetEnvironmentIDBySlug :one
SELECT e.id
FROM environments e
WHERE e.organization_id = @organization_id
  AND e.project_id = @project_id
  AND e.slug = @slug
  AND e.deleted IS FALSE;

-- name: AdminListEnvironmentSlackEntries :many
-- Reads encrypted Slack environment entries for one environment in a project.
SELECT
    ee.name,
    ee.value
FROM environment_entries ee
JOIN environments e
  ON e.id = ee.environment_id
 AND e.organization_id = @organization_id
 AND e.project_id = @project_id
 AND e.deleted IS FALSE
WHERE ee.environment_id = @environment_id
  AND upper(ee.name) IN ('SLACK_BOT_TOKEN', 'SLACK_USER_TOKEN', 'SLACK_SIGNING_SECRET', 'SLACK_TOKEN')
ORDER BY ee.name;

-- name: AdminFindAgentSlackAuthClient :one
-- Finds an existing live, enabled slack_app auth client in the assistant's
-- project (or org-shared) that the assistant's backing agent already holds
-- mcp:auth on.
SELECT ac.id
FROM mcp_auth_clients ac
JOIN principal_grants pg
  ON pg.organization_id = ac.organization_id
 AND pg.principal_urn = concat('agent:', @agent_id::uuid)
 AND pg.scope = 'mcp:auth'
 AND pg.selectors->>'resource_kind' = 'mcp_auth_client'
 AND pg.selectors->>'resource_id' = ac.id::text
 AND (pg.expires_at IS NULL OR pg.expires_at > clock_timestamp())
WHERE ac.organization_id = @organization_id
  AND (ac.project_id = @project_id OR ac.project_id IS NULL)
  AND ac.client_type = 'slack_app'
  AND ac.enabled IS TRUE
  AND ac.deleted IS FALSE
ORDER BY ac.created_at, ac.id
LIMIT 1;

-- name: AdminListAgentSlackAuthClientGrants :many
-- Lists all mcp:auth policy grants held by an agent targeting slack_app auth
-- clients in the organization so migration can consolidate onto one client.
SELECT
    pg.id AS grant_id,
    ac.id AS auth_client_id
FROM principal_grants pg
JOIN mcp_auth_clients ac
  ON ac.organization_id = pg.organization_id
 AND ac.id::text = pg.selectors->>'resource_id'
 AND ac.client_type = 'slack_app'
WHERE pg.organization_id = @organization_id
  AND pg.principal_urn = concat('agent:', @agent_id::uuid)
  AND pg.scope = 'mcp:auth'
  AND pg.selectors->>'resource_kind' = 'mcp_auth_client'
ORDER BY pg.id;

-- name: AdminRepointSlackTriggerToAuthClient :one
UPDATE trigger_instances
SET
    auth_client_id = @auth_client_id,
    environment_id = NULL,
    updated_at = clock_timestamp()
WHERE id = @id
  AND organization_id = @organization_id
  AND project_id = @project_id
  AND status <> 'suspended'
  AND deleted IS FALSE
RETURNING
    id,
    organization_id,
    project_id,
    definition_slug,
    name,
    environment_id,
    auth_client_id,
    target_kind,
    target_ref,
    target_display,
    config_json,
    status,
    created_at,
    updated_at;

-- name: AdminDetachAssistantMCPServer :execrows
DELETE FROM assistant_mcp_servers
WHERE assistant_id = @assistant_id
  AND mcp_server_id = @mcp_server_id
  AND project_id = @project_id;

-- name: AdminCountToolsetExternalReferences :one
-- Counts live references to a hosted toolset / MCP server across assistants,
-- plugins, meta MCP servers, Slack apps, and offered auth clients so migration
-- only soft-deletes toolsets that nothing else uses.
SELECT (
    (SELECT count(*) FROM assistant_mcp_servers ams
     JOIN assistants a ON a.id = ams.assistant_id AND a.deleted IS FALSE
     WHERE ams.mcp_server_id = @mcp_server_id AND ams.project_id = @project_id)
    + (SELECT count(*) FROM plugin_servers ps
       WHERE ps.mcp_server_id = @mcp_server_id AND ps.deleted IS FALSE)
    + (SELECT count(*) FROM meta_mcp_server_members m
       WHERE m.mcp_server_id = @mcp_server_id AND m.project_id = @project_id AND m.deleted IS FALSE)
    + (SELECT count(*) FROM slack_app_toolsets sat
       JOIN slack_apps sa ON sa.id = sat.slack_app_id AND sa.deleted IS FALSE
       WHERE sat.toolset_id = @toolset_id)
    + (SELECT count(*) FROM mcp_server_auth_clients msac
       WHERE msac.mcp_server_id = @mcp_server_id AND msac.project_id = @project_id AND msac.deleted IS FALSE)
)::bigint AS ref_count;

-- name: AdminListPluginRepositoryMigrations :many
WITH candidates AS (
  SELECT c.project_id, c.repo_owner, c.repo_name, b.project_id IS NOT NULL AS bound, b.repository_id
  FROM plugin_github_connections c
  LEFT JOIN plugin_repository_bindings b USING (project_id)
  WHERE c.project_id > @after_project_id::uuid
    AND (sqlc.narg('search_project_id')::uuid IS NULL OR c.project_id = sqlc.narg('search_project_id')::uuid)
  UNION ALL
  SELECT b.project_id, b.repo_owner, b.repo_name, true AS bound, b.repository_id
  FROM plugin_repository_bindings b
  WHERE b.project_id > @after_project_id::uuid
    AND (sqlc.narg('search_project_id')::uuid IS NULL OR b.project_id = sqlc.narg('search_project_id')::uuid)
    AND NOT EXISTS (SELECT 1 FROM plugin_github_connections c WHERE c.project_id = b.project_id)
)
SELECT p.id AS project_id, p.organization_id, p.name AS project_name, p.slug AS project_slug,
  c.repo_owner, c.repo_name, c.bound::boolean AS bound,
  coalesce(c.repository_id, 0)::bigint AS repository_id
FROM candidates c
JOIN projects p ON p.id = c.project_id AND p.deleted IS FALSE
WHERE @search_term::text = '' OR strpos(
  lower(c.repo_owner || '/' || c.repo_name || ' ' || p.id::text || ' ' || p.name || ' ' || p.slug),
  lower(@search_term::text)
) > 0
ORDER BY c.project_id
LIMIT @page_size;

-- name: AdminGetPluginRepositoryMigration :one
SELECT p.organization_id, c.installation_id, c.repo_owner, c.repo_name
FROM plugin_github_connections c
JOIN projects p ON p.id = c.project_id AND p.deleted IS FALSE
WHERE c.project_id = @project_id;

-- name: AdminLockPluginRepositoryMigrationConnection :one
-- Verify that the destination attested against GitHub is still current and lock it until commit.
SELECT c.project_id
FROM plugin_github_connections c
JOIN projects p ON p.id = c.project_id AND p.deleted IS FALSE
WHERE c.project_id = @project_id
  AND c.installation_id = @installation_id
  AND c.repo_owner = @repo_owner
  AND c.repo_name = @repo_name
FOR UPDATE OF c, p;

-- name: AdminFindPluginRepositoryID :one
SELECT repository_id
FROM plugin_repository_bindings
WHERE repository_id = @repository_id;

-- name: AdminReprovisionPluginRepository :execrows
-- The install URL and encrypted credential columns stay untouched. Preserve
-- the frozen marketplace identity and effective desired observability intent,
-- separately from evidence about the empty replacement repository.
-- The newly created repository is known empty, even when the source predates
-- fingerprints. Keep this evidence separate from the desired project choice.
UPDATE plugin_github_connections c
SET installation_id = @installation_id,
    repo_owner = @repo_owner,
    repo_name = @repo_name,
    published_fingerprint = NULL,
    published_mcp_fingerprints = NULL,
    published_hooks_version = NULL,
    published_hooks_config = jsonb_build_object('hooks_verified_absent', true, 'observability_desired', @observability_desired::boolean) || CASE
      WHEN published_hooks_config ->> 'published_marketplace_name' <> ''
      THEN jsonb_build_object('published_marketplace_name', published_hooks_config ->> 'published_marketplace_name')
      ELSE '{}'::jsonb
    END
WHERE c.project_id = @project_id;

-- name: AdminRetirePluginRepositoryBinding :execrows
-- Detach a binding from its project without deleting it. The retired row keeps
-- its repository ID reserved, so no project can claim that repository later.
UPDATE plugin_repository_bindings
SET project_id = NULL,
    updated_at = clock_timestamp()
WHERE project_id = @project_id::uuid
  AND repository_id = @repository_id;

-- name: AdminRelocatePluginRepositoryBinding :execrows
-- Record a verified new location for the same repository ID, for example after
-- a rename or a GitHub App reinstallation.
UPDATE plugin_repository_bindings
SET installation_id = @installation_id,
    repo_owner = @repo_owner,
    repo_name = @repo_name,
    updated_at = clock_timestamp()
WHERE project_id = @project_id::uuid
  AND repository_id = @repository_id;

-- name: AdminRelocatePluginRepositoryConnection :execrows
-- Move the connection to the same repository at its verified new location.
-- The repository keeps its contents, so publication state is preserved.
UPDATE plugin_github_connections
SET installation_id = @installation_id,
    repo_owner = @repo_owner,
    repo_name = @repo_name,
    updated_at = clock_timestamp()
WHERE project_id = @project_id;

-- name: AdminSearchAPIKeyRevocationOrganizations :many
-- Organizations a staff API key revocation can target, matched by name or slug
-- substring or by exact ID, each with the number of live keys it holds. Live
-- means what authentication admits: not revoked and not expired. With no
-- search term only organizations that hold a live key are listed, so the
-- first page is worth browsing; a term matches every organization. Liveness
-- uses statement_timestamp() so the browse filter and the count share one
-- cutoff and a listed organization never reports zero live keys.
WITH search AS (
    SELECT
        sqlc.narg('q')::text AS term,
        '%' || replace(replace(replace(sqlc.narg('q')::text, '\', '\\'), '%', '\%'), '_', '\_') || '%' AS pattern
)
SELECT
    om.id,
    om.name,
    om.slug,
    (
        SELECT count(*)
        FROM api_keys k
        WHERE k.organization_id = om.id
          AND k.deleted IS FALSE
          AND (k.expires_at IS NULL OR k.expires_at > statement_timestamp())
    )::bigint AS live_key_count
FROM organization_metadata om
CROSS JOIN search
WHERE (
        search.term IS NULL
        AND EXISTS (
            SELECT 1
            FROM api_keys k
            WHERE k.organization_id = om.id
              AND k.deleted IS FALSE
              AND (k.expires_at IS NULL OR k.expires_at > statement_timestamp())
        )
    )
   OR om.name ILIKE search.pattern
   OR om.slug ILIKE search.pattern
   OR lower(om.id) = lower(search.term)
-- An exact ID ranks first, then an exact slug, so a deep link's target is
-- never pushed past the limit by organizations that only contain the term.
ORDER BY (lower(om.id) = lower(coalesce(search.term, ''))) DESC,
         (lower(om.slug) = lower(coalesce(search.term, ''))) DESC,
         lower(om.name), om.id
LIMIT @row_limit;

-- name: AdminSearchAPIKeyRevocationProjects :many
-- Projects a staff API key revocation can target, matched by project or
-- organization name or slug substring, or by exact project or organization ID,
-- each with its organization and the number of live keys bound to it. With no
-- search term only projects that hold a live key are listed. Liveness uses
-- statement_timestamp() so the browse filter and the count share one cutoff.
WITH search AS (
    SELECT
        sqlc.narg('q')::text AS term,
        '%' || replace(replace(replace(sqlc.narg('q')::text, '\', '\\'), '%', '\%'), '_', '\_') || '%' AS pattern
)
SELECT
    p.id,
    p.name,
    p.slug,
    p.organization_id,
    om.name AS organization_name,
    om.slug AS organization_slug,
    (
        SELECT count(*)
        FROM api_keys k
        WHERE k.project_id = p.id
          AND k.deleted IS FALSE
          AND (k.expires_at IS NULL OR k.expires_at > statement_timestamp())
    )::bigint AS live_key_count
FROM projects p
JOIN organization_metadata om ON om.id = p.organization_id
CROSS JOIN search
WHERE p.deleted IS FALSE
  AND (
      (
          search.term IS NULL
          AND EXISTS (
              SELECT 1
              FROM api_keys k
              WHERE k.project_id = p.id
                AND k.deleted IS FALSE
                AND (k.expires_at IS NULL OR k.expires_at > statement_timestamp())
          )
      )
      OR p.name ILIKE search.pattern
      OR p.slug ILIKE search.pattern
      OR om.name ILIKE search.pattern
      OR om.slug ILIKE search.pattern
      OR p.id::text = lower(search.term)
      OR lower(om.id) = lower(search.term)
  )
ORDER BY (p.id::text = lower(coalesce(search.term, ''))) DESC, lower(om.name), lower(p.name), p.id
LIMIT @row_limit;

-- name: GetOrganizationLifecycle :one
SELECT generation, state FROM organization_lifecycles WHERE organization_id = @organization_id;

-- name: SaveOrganizationLifecycle :one
INSERT INTO organization_lifecycles (organization_id, generation, state)
VALUES (@organization_id, @generation, @state)
ON CONFLICT (organization_id) DO UPDATE
SET generation = EXCLUDED.generation, state = EXCLUDED.state, updated_at = clock_timestamp()
WHERE organization_lifecycles.generation = @expected_generation
RETURNING generation;

-- name: GetOrganizationLifecycleOperation :one
SELECT request_hash, result FROM organization_lifecycle_operations
WHERE organization_id = @organization_id AND operation_id = @operation_id;

-- name: SaveOrganizationLifecycleOperation :exec
INSERT INTO organization_lifecycle_operations (organization_id, operation_id, request_hash, result)
VALUES (@organization_id, @operation_id, @request_hash, @result);

-- name: OrganizationLifecycleNow :one
SELECT clock_timestamp()::timestamptz AS now;

-- name: AdminInsertSignInProviderFixture :one
INSERT INTO remote_session_issuers (slug, issuer, project_id)
VALUES (@slug, @issuer, sqlc.narg('project_id'))
RETURNING id;

-- name: CountOrganizationsWithoutOrganizationUserSessionIssuer :one
-- How many active organizations have no live organization-level user session
-- issuer.
SELECT count(*)::bigint
FROM organization_metadata AS o
WHERE o.disabled_at IS NULL
  AND NOT EXISTS (
    SELECT 1 FROM user_session_issuers AS issuer
    WHERE issuer.organization_id = o.id
      AND issuer.project_id IS NULL
      AND issuer.deleted IS FALSE
  );

-- name: CancelOrganizationAssistantEvents :exec
-- Caller holds the organization metadata FOR UPDATE lock. Terminalize queued
-- work rather than replaying it when access is restored; retain all payloads.
UPDATE assistant_thread_events AS event
SET status = 'cancelled',
    last_error = 'organization execution suspended',
    processed_at = clock_timestamp(),
    updated_at = clock_timestamp()
FROM assistants AS assistant
WHERE assistant.id = event.assistant_id
  AND assistant.project_id = event.project_id
  AND event.project_id IN (SELECT p.id FROM projects AS p WHERE p.organization_id = @organization_id)
  AND assistant.organization_id = @organization_id
  AND event.status IN ('pending', 'processing')
  AND event.deleted IS FALSE;

-- name: SuspendOrganizationTriggers :many
-- Lock and return each changed identity's prior state for an atomic audit.
WITH previous AS MATERIALIZED (
    SELECT trigger.* FROM trigger_instances AS trigger
    WHERE trigger.organization_id = @organization_id
      AND trigger.project_id IN (SELECT p.id FROM projects AS p WHERE p.organization_id = @organization_id)
      AND trigger.status <> 'suspended'
      AND (trigger.definition_slug <> 'wake' OR trigger.status NOT IN ('fired', 'cancelled'))
      AND trigger.deleted IS FALSE
    ORDER BY trigger.id
    FOR UPDATE
)
UPDATE trigger_instances AS trigger
SET status = 'suspended', updated_at = clock_timestamp()
FROM previous
WHERE trigger.id = previous.id
RETURNING previous.*, trigger.updated_at AS suspended_at;

-- name: AdminInsertExecutionSuspensionFixture :exec
-- Synthetic organization/project-owned queue and cron fixture.
WITH assistant AS (
    INSERT INTO assistants (project_id, organization_id, name, model, instructions)
    VALUES (@project_id, @organization_id, 'Example assistant', 'example/model', 'Example instructions')
    RETURNING id
), chat AS (
    INSERT INTO chats (project_id, organization_id)
    VALUES (@project_id, @organization_id)
    RETURNING id
), thread AS (
    INSERT INTO assistant_threads (assistant_id, project_id, correlation_id, chat_id, source_kind)
    SELECT assistant.id, @project_id, 'example', chat.id, 'manual'
    FROM assistant, chat
    RETURNING id, assistant_id
), trigger AS (
    INSERT INTO trigger_instances (organization_id, project_id, definition_slug, name, target_kind, target_ref, target_display, status)
    SELECT @organization_id, @project_id, 'cron', 'Example ' || fixture.status, 'assistant', assistant.id::text, 'Example assistant', fixture.status
    FROM assistant CROSS JOIN (VALUES ('active'), ('paused'), ('fired'), ('cancelled')) AS fixture(status)
)
INSERT INTO assistant_thread_events (assistant_thread_id, assistant_id, project_id, event_id, correlation_id, status, normalized_payload_json)
SELECT thread.id, thread.assistant_id, @project_id, fixture.status, 'example', fixture.status, '{"text":"preserved example"}'::jsonb
FROM thread CROSS JOIN (VALUES ('pending'), ('processing'), ('completed'), ('failed')) AS fixture(status);

-- name: AdminGetExecutionSuspensionFixture :one
SELECT array_agg(event.status ORDER BY event.event_id)::text[] AS statuses,
       count(*) FILTER (WHERE event.normalized_payload_json->>'text' = 'preserved example' AND event.deleted IS FALSE) AS retained_events,
       (SELECT array_agg(trigger.status ORDER BY trigger.name)::text[] FROM trigger_instances AS trigger WHERE trigger.project_id = @project_id) AS trigger_statuses
FROM assistant_thread_events AS event
WHERE event.project_id = @project_id;

-- name: AdminSetServerSignInProviderFixture :exec
UPDATE mcp_servers SET remote_session_issuer_id = @remote_session_issuer_id WHERE id = @id;

-- name: AdminGetLiveProjectSlugInOrganization :one
-- The slug of the live project, only when it belongs to the organization.
SELECT slug FROM projects
WHERE id = @project_id
    AND organization_id = @organization_id
    AND deleted IS FALSE;

-- name: AdminListOrganizationProjectsByID :many
-- Those of the projects that belong to the organization.
SELECT id, name, slug
FROM projects
WHERE organization_id = @organization_id
  AND id = ANY(@project_ids::uuid[])
  AND deleted IS FALSE;
-- name: LockOrganizationEmailSuppression :one
SELECT id FROM organization_metadata WHERE id = @id FOR UPDATE;

-- name: GetOrganizationEmailSuppression :one
SELECT o.id, o.non_marketing_email_suppressed_at,
  EXISTS (
    SELECT 1 FROM trials t WHERE t.organization_id = o.id
      AND t.demoted_at IS NOT NULL AND t.converted_at IS NULL
  ) AS automatically_suppressed
FROM organization_metadata o WHERE o.id = @id;

-- name: SetOrganizationEmailSuppression :exec
-- The caller already holds the organization row lock. Capture one wall clock
-- value after that lock, rather than the transaction start time.
WITH mutation_time AS MATERIALIZED (SELECT clock_timestamp() AS at)
UPDATE organization_metadata
SET non_marketing_email_suppressed_at = CASE WHEN @suppressed::boolean THEN mutation_time.at ELSE NULL END,
    updated_at = mutation_time.at
FROM mutation_time
WHERE id = @id;
