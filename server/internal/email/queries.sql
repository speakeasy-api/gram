-- name: GetOrganizationEmailEligibility :one
SELECT
    (om.non_marketing_email_suppressed_at IS NOT NULL)::boolean AS manually_suppressed,
    COALESCE(t.demoted_at IS NOT NULL AND t.converted_at IS NULL, false)::boolean AS trial_demoted,
    GREATEST(
        om.non_marketing_email_suppression_cutoff_at,
        CASE WHEN t.demoted_at IS NOT NULL AND t.converted_at > t.demoted_at
            THEN t.converted_at END
    )::timestamptz AS non_marketing_email_suppression_cutoff_at
FROM organization_metadata AS om
LEFT JOIN trials AS t ON t.organization_id = om.id
WHERE om.id = $1;

-- name: LockOrganizationEmailAdmission :one
SELECT id
FROM organization_metadata
WHERE id = $1
FOR SHARE;

-- name: RecordOrganizationEmailOccurrence :one
INSERT INTO organization_email_occurrences (organization_id, event_key, created_at)
VALUES ($1, $2, $3)
ON CONFLICT (organization_id, event_key) DO UPDATE
SET created_at = organization_email_occurrences.created_at
RETURNING created_at, suppressed_at;

-- name: ClearEmailSuppressionCutoffFixture :exec
-- Test-only: model a demotion from before suppression cutoffs were deployed.
UPDATE organization_metadata
SET non_marketing_email_suppression_cutoff_at = NULL
WHERE id = @organization_id;

-- name: GetEmailObservationTimeFixture :one
-- Test-only: compare durable events to cutoffs using the database clock.
SELECT clock_timestamp()::timestamptz AS observed_at;

-- name: MarkOrganizationEmailOccurrenceSuppressed :execrows
UPDATE organization_email_occurrences
SET suppressed_at = COALESCE(suppressed_at, clock_timestamp())
WHERE organization_id = $1 AND event_key = $2;

-- name: IsEmailBackendBlockedFixture :one
-- Test-only: synchronize concurrent writers without relying on sleeps.
SELECT cardinality(pg_blocking_pids(@backend_pid::integer)) > 0 AS blocked;
