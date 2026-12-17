-- A legacy value is the unkeyed SHA-256 hex written before DNO-1663..1666. Keyed
-- values carry a "<version>:" prefix, and cleared ones "cleared:<id>", so none
-- of them is 64 bare hex characters.

-- name: CountLegacyFingerprints :one
-- Counts legacy values per table, and how many of them a run may clear now:
-- rows untouched since @cutoff that can no longer release a held call or let a
-- warned call through. approvals_open are requests under a live policy that
-- can still be asked for, decided or used; a run never clears them. Names
-- nothing.
SELECT
    (SELECT COUNT(*) FROM risk_policy_approvals
     WHERE call_fingerprint ~ '^[0-9a-f]{64}$')::bigint AS approvals,
    (SELECT COUNT(*) FROM risk_policy_approvals
     WHERE call_fingerprint ~ '^[0-9a-f]{64}$'
       AND updated_at <= @cutoff::timestamptz
       AND (status NOT IN ('blocked', 'pending', 'approved') OR expires_at <= clock_timestamp()
            OR EXISTS (SELECT 1 FROM risk_policies p WHERE p.id = risk_policy_id AND p.deleted)))::bigint AS approvals_clearable,
    (SELECT COUNT(*) FROM risk_policy_approvals
     WHERE call_fingerprint ~ '^[0-9a-f]{64}$'
       AND status IN ('blocked', 'pending', 'approved')
       AND (expires_at IS NULL OR expires_at > clock_timestamp())
       AND NOT EXISTS (SELECT 1 FROM risk_policies p WHERE p.id = risk_policy_id AND p.deleted))::bigint AS approvals_open,
    (SELECT COUNT(*) FROM risk_policy_challenges
     WHERE call_fingerprint ~ '^[0-9a-f]{64}$')::bigint AS challenges,
    (SELECT COUNT(*) FROM risk_policy_challenges
     WHERE call_fingerprint ~ '^[0-9a-f]{64}$'
       AND updated_at <= @cutoff::timestamptz
       AND (expires_at IS NULL OR expires_at <= clock_timestamp()))::bigint AS challenges_clearable,
    (SELECT COUNT(*) FROM platform_mcp_feedback
     WHERE input_hash ~ '^[0-9a-f]{64}$')::bigint AS feedback,
    (SELECT COUNT(*) FROM platform_mcp_feedback
     WHERE input_hash ~ '^[0-9a-f]{64}$'
       AND created_at <= @cutoff::timestamptz)::bigint AS feedback_clearable;

-- name: ClearLegacyApprovalFingerprints :many
-- Replaces one batch of clearable legacy approval fingerprints, after
-- @after_id, with a value no call matches. A request that can still be asked
-- for, decided or used keeps its digest: a blocked request has no expiry until
-- the agent asks for approval. Requests under a deleted policy can no longer
-- release anything, so they are cleared whatever their status. Deleted rows
-- are cleared too: the digest is still at rest.
UPDATE risk_policy_approvals
SET call_fingerprint = 'cleared:' || id::text
WHERE id IN (
    SELECT a.id
    FROM risk_policy_approvals a
    WHERE a.id > @after_id
      AND a.call_fingerprint ~ '^[0-9a-f]{64}$'
      AND a.updated_at <= @cutoff::timestamptz
      AND (a.status NOT IN ('blocked', 'pending', 'approved') OR a.expires_at <= clock_timestamp()
           OR EXISTS (SELECT 1 FROM risk_policies p WHERE p.id = a.risk_policy_id AND p.deleted))
    ORDER BY a.id
    LIMIT @batch_size
    FOR UPDATE SKIP LOCKED
  )
  AND call_fingerprint ~ '^[0-9a-f]{64}$'
RETURNING id;

-- name: ClearLegacyChallengeFingerprints :many
-- Replaces one batch of clearable legacy challenge fingerprints, after
-- @after_id, with a value no call matches. Never NULL: a NULL fingerprint is
-- the acknowledgement of a call that has no fingerprint, a different kind of
-- row.
UPDATE risk_policy_challenges
SET call_fingerprint = 'cleared:' || id::text
WHERE id IN (
    SELECT c.id
    FROM risk_policy_challenges c
    WHERE c.id > @after_id
      AND c.call_fingerprint ~ '^[0-9a-f]{64}$'
      AND c.updated_at <= @cutoff::timestamptz
      AND (c.expires_at IS NULL OR c.expires_at <= clock_timestamp())
    ORDER BY c.id
    LIMIT @batch_size
    FOR UPDATE SKIP LOCKED
  )
  AND call_fingerprint ~ '^[0-9a-f]{64}$'
RETURNING id;

-- name: ClearLegacyFeedbackInputHashes :many
-- Replaces one batch of legacy feedback input hashes, after @after_id, on rows
-- created before @cutoff. A retry of a cleared row is matched on its stored
-- fields instead, so it still replays.
UPDATE platform_mcp_feedback
SET input_hash = 'cleared:' || id::text
WHERE id IN (
    SELECT f.id
    FROM platform_mcp_feedback f
    WHERE f.id > @after_id
      AND f.input_hash ~ '^[0-9a-f]{64}$'
      AND f.created_at <= @cutoff::timestamptz
    ORDER BY f.id
    LIMIT @batch_size
    FOR UPDATE SKIP LOCKED
  )
  AND input_hash ~ '^[0-9a-f]{64}$'
RETURNING id;

-- name: InsertRiskPolicyFixture :one
-- Test fixture: a policy for approval and challenge rows to reference.
INSERT INTO risk_policies (project_id, organization_id, name, sources, version)
VALUES (@project_id, @organization_id, 'Fixture policy', ARRAY['gram']::text[], 1)
RETURNING id;

-- name: DeleteRiskPolicyFixture :exec
-- Test fixture: soft-deletes a policy as the dashboard does.
UPDATE risk_policies SET deleted_at = clock_timestamp() WHERE id = @id;

-- name: InsertApprovalFixture :one
-- Test fixture: an approval row with a chosen fingerprint, lifetime and age.
INSERT INTO risk_policy_approvals (
    organization_id, project_id, risk_policy_id, policy_version, token, requester_urn,
    surface, tool_name, call_fingerprint, status, expires_at, updated_at
)
VALUES (
    @organization_id, @project_id, @risk_policy_id, 1, @token, 'agent:fixture',
    'mcp_gateway', 'fixture_tool', @call_fingerprint, @status, sqlc.narg(expires_at)::timestamptz, @updated_at
)
RETURNING id;

-- name: InsertChallengeFixture :one
-- Test fixture: a challenge row with a chosen fingerprint, lifetime and age.
INSERT INTO risk_policy_challenges (
    organization_id, project_id, risk_policy_id, user_id, tool_name, status,
    call_fingerprint, acknowledged_at, expires_at, updated_at
)
VALUES (
    @organization_id, @project_id, @risk_policy_id, 'user_fixture', 'fixture_tool', @status,
    sqlc.narg(call_fingerprint)::text, sqlc.narg(acknowledged_at)::timestamptz, sqlc.narg(expires_at)::timestamptz, @updated_at
)
RETURNING id;

-- name: InsertFeedbackFixture :one
-- Test fixture: a feedback row with a chosen input hash and age.
INSERT INTO platform_mcp_feedback (
    organization_id, subject_urn, category, idempotency_key, input_hash, expires_at, created_at
)
VALUES (
    @organization_id, 'user:fixture', 'other', @idempotency_key, @input_hash, @expires_at, @created_at
)
RETURNING id;

-- name: GetApprovalFingerprintFixture :one
SELECT call_fingerprint FROM risk_policy_approvals WHERE id = @id;

-- name: GetChallengeFingerprintFixture :one
SELECT call_fingerprint FROM risk_policy_challenges WHERE id = @id;

-- name: GetFeedbackInputHashFixture :one
SELECT input_hash FROM platform_mcp_feedback WHERE id = @id;

-- name: LockApprovalFixture :one
-- Test fixture: holds an approval row as a concurrent writer would.
SELECT id FROM risk_policy_approvals WHERE id = @id FOR UPDATE;
