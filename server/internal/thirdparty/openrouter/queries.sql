-- name: LockOpenRouterKeyProvisioning :exec
-- Serialize first-time key creation per (org, key type) so concurrent
-- completions cannot both mint an upstream OpenRouter key.
SELECT pg_advisory_xact_lock(hashtext('openrouter_key:' || @organization_id::text || ':' || @key_type::text));

-- name: AcquireOpenRouterKeyBillingLock :exec
SELECT pg_advisory_lock(
    hashtextextended('openrouter-' || @key_type::text || '-billing:' || @organization_id::text, 0)
);

-- name: ReleaseOpenRouterKeyBillingLock :one
SELECT pg_advisory_unlock(
    hashtextextended('openrouter-' || @key_type::text || '-billing:' || @organization_id::text, 0)
) AS unlocked;

-- name: CreateOpenRouterAPIKey :one
-- Stores both copies of the key sealed under the decided transition
-- generation. No rows means the transition moved; aiproviderkeys seals again.
INSERT INTO openrouter_api_keys (
    organization_id
  , key_type
  , key_encrypted
  , key_org_encrypted
  , key_hash
  , monthly_credits
  , disable_causes
)
SELECT
    v.organization_id
  , v.key_type
  , v.key_encrypted
  , v.key_org_encrypted
  , v.key_hash
  , v.monthly_credits
  , '{}'::text[]
FROM (
  SELECT
      @organization_id::text AS organization_id
    , @key_type::text AS key_type
    , sqlc.narg('key_encrypted')::text AS key_encrypted
    , sqlc.narg('key_org_encrypted')::text AS key_org_encrypted
    , @key_hash::text AS key_hash
    , @monthly_credits::bigint AS monthly_credits
) AS v
WHERE COALESCE((
  SELECT t.generation FROM organization_encryption_transitions AS t
  WHERE t.organization_id = v.organization_id AND t.use_case = 'ai-provider-keys'
  FOR KEY SHARE
), 0) = @decided_generation
RETURNING *;

-- name: AcquireOpenRouterBillingLock :exec
-- Shared with billing reconciliation and the disable-cause classifier.
SELECT pg_advisory_xact_lock(
    hashtextextended('openrouter-' || @key_type::text || '-billing:' || @organization_id::text, 0)
);

-- name: GetOpenRouterAPIKey :one
SELECT *
FROM openrouter_api_keys
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND deleted IS FALSE;

-- name: PrepareAPIKeyPolicy :one
-- Local-only policy preparation. The caller owns the transaction and has
-- already acquired lifecycle and per-key advisory locks in canonical order.
WITH existing AS MATERIALIZED (
  SELECT keys.key_type, keys.key_hash, keys.monthly_credits, keys.disabled, keys.disable_causes
  FROM openrouter_api_keys AS keys
  WHERE keys.organization_id = @organization_id
    AND keys.key_type = @key_type
    AND keys.deleted IS FALSE
  FOR UPDATE
), desired AS (
  SELECT
    key_type,
    key_hash,
    COALESCE(sqlc.narg(monthly_credits)::bigint, GREATEST(monthly_credits, sqlc.narg(enterprise_floor)::bigint)) AS monthly_credits,
    ARRAY(SELECT cause FROM unnest(disable_causes) WITH ORDINALITY AS causes(cause, position)
      WHERE NOT (cause = ANY(@remove_causes::text[])) ORDER BY position) AS disable_causes
  FROM existing
), updated AS (
  UPDATE openrouter_api_keys AS keys
  SET monthly_credits = desired.monthly_credits,
      disable_causes = desired.disable_causes,
      disabled = cardinality(desired.disable_causes) > 0,
      updated_at = CASE
        WHEN keys.monthly_credits IS DISTINCT FROM desired.monthly_credits
          OR keys.disable_causes IS DISTINCT FROM desired.disable_causes
          OR keys.disabled IS DISTINCT FROM (cardinality(desired.disable_causes) > 0)
          THEN GREATEST(clock_timestamp(), keys.updated_at + INTERVAL '1 microsecond')
        ELSE keys.updated_at
      END
  FROM desired
  WHERE keys.organization_id = @organization_id
    AND keys.key_type = @key_type
    AND keys.key_hash IS NOT DISTINCT FROM desired.key_hash
    AND keys.key_hash IS NOT DISTINCT FROM sqlc.narg('expected_key_hash')::text
    AND keys.deleted IS FALSE
    AND keys.disable_causes IS NOT NULL
  RETURNING keys.key_hash, keys.monthly_credits, keys.disabled, keys.disable_causes
)
SELECT
  existing.key_type,
  existing.key_hash AS before_key_hash,
  existing.monthly_credits AS before_monthly_credits,
  existing.disabled AS before_disabled,
  existing.disable_causes AS before_disable_causes,
  updated.key_hash AS after_key_hash,
  updated.monthly_credits AS after_monthly_credits,
  updated.disabled AS after_disabled,
  updated.disable_causes AS after_disable_causes
FROM existing
LEFT JOIN updated ON TRUE;

-- name: UpdateOpenRouterKey :one
UPDATE openrouter_api_keys
SET monthly_credits = @monthly_credits, key_hash = @key_hash,
    updated_at = GREATEST(clock_timestamp(), updated_at + INTERVAL '1 microsecond')
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND deleted IS FALSE
RETURNING *;

-- name: AddOpenRouterAPIKeyDisableCause :one
UPDATE openrouter_api_keys
SET disable_causes = CASE
      WHEN @disable_cause::text = ANY(disable_causes) THEN disable_causes
      ELSE ARRAY(
        SELECT cause
        FROM unnest(array_append(disable_causes, @disable_cause::text)) AS causes(cause)
        GROUP BY cause
        ORDER BY CASE cause
          WHEN 'admin_lock' THEN 1
          WHEN 'trial_demotion' THEN 2
          WHEN 'billing_inactive' THEN 3
          ELSE 4
        END
      )
    END,
    disabled = TRUE,
    updated_at = CASE
      WHEN @disable_cause::text = ANY(disable_causes) THEN updated_at
      ELSE GREATEST(clock_timestamp(), updated_at + INTERVAL '1 microsecond')
    END
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND key_hash IS NOT DISTINCT FROM sqlc.narg('key_hash')::text
  AND disable_causes IS NOT NULL
  AND deleted IS FALSE
RETURNING *;

-- name: RemoveOpenRouterAPIKeyDisableCause :one
UPDATE openrouter_api_keys
SET disable_causes = CASE
      WHEN @disable_cause::text = ANY(disable_causes) THEN ARRAY(
        SELECT cause
        FROM unnest(array_remove(disable_causes, @disable_cause::text)) AS causes(cause)
        GROUP BY cause
        ORDER BY CASE cause
          WHEN 'admin_lock' THEN 1
          WHEN 'trial_demotion' THEN 2
          WHEN 'billing_inactive' THEN 3
          ELSE 4
        END, cause
      )
      ELSE disable_causes
    END,
    disabled = CASE
      WHEN @disable_cause::text = ANY(disable_causes)
        AND cardinality(array_remove(disable_causes, @disable_cause::text)) = 0 THEN FALSE
      ELSE disabled
    END,
    monthly_credits = CASE
      WHEN @disable_cause::text = ANY(disable_causes) AND @update_monthly_credits::boolean
        THEN @monthly_credits::bigint
      ELSE monthly_credits
    END,
    updated_at = CASE
      WHEN @disable_cause::text = ANY(disable_causes)
        THEN GREATEST(clock_timestamp(), updated_at + INTERVAL '1 microsecond')
      ELSE updated_at
    END
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND key_hash IS NOT DISTINCT FROM sqlc.narg('key_hash')::text
  AND disable_causes IS NOT NULL
  AND deleted IS FALSE
RETURNING *;

-- name: DisableOpenRouterAPIKey :exec
-- Legacy query retained for compatibility. Generic disables are admin locks and
-- must preserve classified causes; unclassified rows remain untouched.
UPDATE openrouter_api_keys
SET disable_causes = CASE
      WHEN 'admin_lock' = ANY(disable_causes) THEN disable_causes
      ELSE array_prepend('admin_lock', disable_causes)
    END,
    disabled = TRUE,
    updated_at = CASE
      WHEN 'admin_lock' = ANY(disable_causes) THEN updated_at
      ELSE GREATEST(clock_timestamp(), updated_at + INTERVAL '1 microsecond')
    END
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND disable_causes IS NOT NULL
  AND deleted IS FALSE;

-- name: UpdateOpenRouterKeyMonthlyCredits :exec
-- Updates only monthly_credits for the given organization. Used by the
-- metrics-collection reconciliation path when the upstream OpenRouter limit
-- diverges from the locally cached value (e.g. after a manual change on the
-- OpenRouter dashboard). Distinct from UpdateOpenRouterKey, which is the
-- key-provisioning write path and also mutates key_hash.
UPDATE openrouter_api_keys
SET monthly_credits = @monthly_credits,
    updated_at = GREATEST(clock_timestamp(), updated_at + INTERVAL '1 microsecond')
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND deleted IS FALSE;

-- name: CompareAndSetOpenRouterKeyMonthlyCredits :execrows
-- Reconciles an upstream observation only while the local mirror still equals
-- what the caller observed. A concurrent explicit cap change wins this CAS.
UPDATE openrouter_api_keys
SET monthly_credits = @monthly_credits,
    updated_at = GREATEST(clock_timestamp(), updated_at + INTERVAL '1 microsecond')
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND monthly_credits = @current_monthly_credits
  AND (extract(epoch FROM updated_at) * 1000000)::bigint = @current_generation::bigint
  AND deleted IS FALSE;

-- name: RecordOpenRouterUsage :execrows
-- Records one platform-billed generation and adds it to its organization's
-- daily total in the same statement. A generation already recorded affects no
-- rows, so a retried or duplicated record is not counted twice.
WITH inserted AS (
  INSERT INTO openrouter_usage_ledger (
      id
    , organization_id
    , key_type
    , credential
    , api
    , usage_source
    , day
    , cost_usd
  ) VALUES (
      @id::text
    , @organization_id::text
    , @key_type::text
    , @credential::text
    , @api::text
    , sqlc.narg('usage_source')::text
    , @day::date
    , @cost_usd::numeric
  )
  ON CONFLICT (id) DO NOTHING
  RETURNING organization_id, key_type, day, cost_usd
)
INSERT INTO openrouter_usage_daily (organization_id, key_type, day, cost_usd, generation_count)
SELECT organization_id, key_type, day, cost_usd, 1 FROM inserted
ON CONFLICT (organization_id, key_type, day) DO UPDATE SET
    cost_usd = openrouter_usage_daily.cost_usd + EXCLUDED.cost_usd
  , generation_count = openrouter_usage_daily.generation_count + 1
  , updated_at = clock_timestamp();

-- name: GetOpenRouterUsageLedgerEntry :one
SELECT * FROM openrouter_usage_ledger WHERE id = @id;

-- name: GetOpenRouterUsageDaily :one
SELECT * FROM openrouter_usage_daily
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND day = @day;

-- name: CreateOpenRouterPolicyRow :one
-- Stores an organization's limit and disable causes for a key type it uses
-- through federated access tokens. The row holds no key material and no key
-- hash: there is no upstream key of its own. No rows means a row already
-- exists, so the caller re-reads it.
INSERT INTO openrouter_api_keys (
    organization_id
  , key_type
  , key_hash
  , monthly_credits
  , disable_causes
) VALUES (
    @organization_id::text
  , @key_type::text
  , NULL
  , @monthly_credits::bigint
  , '{}'::text[]
)
ON CONFLICT (organization_id, key_type) DO NOTHING
RETURNING *;

-- name: SumOpenRouterUsage :one
-- Metered usage for one organization and key type over the half-open UTC day
-- range [start_day, end_day).
SELECT COALESCE(SUM(cost_usd), 0)::float8 AS cost_usd
FROM openrouter_usage_daily
WHERE organization_id = @organization_id
  AND key_type = @key_type
  AND day >= @start_day::date
  AND day < @end_day::date;

