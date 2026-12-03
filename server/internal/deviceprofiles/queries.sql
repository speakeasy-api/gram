-- name: CreateProfile :one
INSERT INTO device_agent_profiles (organization_id, name, layer, harnesses)
VALUES (@organization_id, @name, @layer, @harnesses::text[])
RETURNING *;

-- name: GetProfile :one
SELECT *
FROM device_agent_profiles
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE;

-- name: ListProfiles :many
SELECT *
FROM device_agent_profiles
WHERE organization_id = @organization_id
  AND deleted IS FALSE
ORDER BY name, id;

-- name: UpdateProfile :one
UPDATE device_agent_profiles
SET name = @name,
    layer = @layer,
    harnesses = @harnesses::text[],
    -- Never earlier than the last save, even if the clock moves back, so a
    -- profile's updated_at only ever increases.
    updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 microsecond')
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE
RETURNING *;

-- name: DeleteProfile :one
UPDATE device_agent_profiles
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE
RETURNING id;

-- name: ListProfileConfigurations :many
-- Live configurations of the given live profiles, by profile then type.
SELECT c.*
FROM device_agent_profile_configurations c
JOIN device_agent_profiles p
  ON p.organization_id = c.organization_id
  AND p.id = c.profile_id
  AND p.deleted IS FALSE
WHERE c.organization_id = @organization_id
  AND c.profile_id = ANY(@profile_ids::uuid[])
  AND c.deleted IS FALSE
ORDER BY c.profile_id, c.type;

-- name: CreateProfileConfiguration :one
-- Adds a configuration to a live profile. It returns no row when the profile
-- is missing or deleted.
INSERT INTO device_agent_profile_configurations (organization_id, profile_id, type, body)
SELECT p.organization_id, p.id, @type, @body
FROM device_agent_profiles p
WHERE p.organization_id = @organization_id
  AND p.id = @profile_id
  AND p.deleted IS FALSE
RETURNING *;

-- name: DeleteProfileConfigurations :exec
-- Soft-deletes every live configuration of a profile. Saving a profile calls
-- this and then recreates the configurations it keeps, in one transaction.
UPDATE device_agent_profile_configurations
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND profile_id = @profile_id
  AND deleted IS FALSE;

-- name: ListRules :many
-- The organization's live rule list, top first.
SELECT *
FROM device_agent_profile_rules
WHERE organization_id = @organization_id
  AND deleted IS FALSE
ORDER BY position;

-- name: CountRulesForProfile :one
SELECT COUNT(*)
FROM device_agent_profile_rules
WHERE organization_id = @organization_id
  AND profile_id = @profile_id
  AND deleted IS FALSE;

-- name: DeleteRules :exec
-- Soft-deletes the organization's whole rule list. Replacing the list calls
-- this and then inserts the new rules, in one transaction.
UPDATE device_agent_profile_rules
SET deleted_at = clock_timestamp(),
    updated_at = clock_timestamp()
WHERE organization_id = @organization_id
  AND deleted IS FALSE;

-- name: CreateRule :one
-- Adds a rule that applies a live profile. It returns no row when the profile
-- is missing or deleted.
INSERT INTO device_agent_profile_rules (organization_id, position, principal_urn, profile_id)
SELECT p.organization_id, @position, @principal_urn, p.id
FROM device_agent_profiles p
WHERE p.organization_id = @organization_id
  AND p.id = @profile_id
  AND p.deleted IS FALSE
RETURNING *;

-- name: ListRuleProfiles :many
-- The organization's live rules, top first, each with its live profile and
-- that profile's live configurations: every rule when all_rules is true,
-- otherwise only rules whose audience is one of principal_urns. One
-- statement, so the rules, profiles and configurations all come from the
-- same snapshot.
SELECT
  r.id AS rule_id,
  r.position,
  r.principal_urn,
  p.id AS profile_id,
  p.name AS profile_name,
  p.layer,
  p.harnesses,
  COALESCE((
    SELECT jsonb_agg(jsonb_build_object('id', c.id, 'type', c.type, 'body', c.body) ORDER BY c.type)
    FROM device_agent_profile_configurations c
    WHERE c.organization_id = p.organization_id
      AND c.profile_id = p.id
      AND c.deleted IS FALSE
  ), '[]'::jsonb)::jsonb AS configurations
FROM device_agent_profile_rules r
JOIN device_agent_profiles p
  ON p.organization_id = r.organization_id
  AND p.id = r.profile_id
  AND p.deleted IS FALSE
WHERE r.organization_id = @organization_id
  AND (@all_rules::boolean OR r.principal_urn = ANY(@principal_urns::text[]))
  AND r.deleted IS FALSE
ORDER BY r.position;

-- name: LockOrganizationRules :exec
-- Serializes writes to an organization's rule list and the profile deletes
-- that must see it, for the rest of the transaction.
SELECT pg_advisory_xact_lock(hashtextextended('device_agent_profile_rules:' || @organization_id::text, 0));

-- name: CountRulesByProfile :many
-- How many live rules apply each of the organization's profiles.
SELECT profile_id, COUNT(*) AS rule_count
FROM device_agent_profile_rules
WHERE organization_id = @organization_id
  AND deleted IS FALSE
GROUP BY profile_id;

-- name: LockProfile :one
-- The live profile, locked for the rest of the transaction. Saves and
-- deletes take it before reading or changing the profile's configurations.
SELECT *
FROM device_agent_profiles
WHERE organization_id = @organization_id
  AND id = @id
  AND deleted IS FALSE
FOR UPDATE;

-- name: GetRuleListVersion :one
-- What the rule list version is computed from: the live rules in order, and,
-- only when there are none, when the list was last cleared. Every save
-- inserts rules with new ids, so a non-empty list never repeats an earlier
-- version; the clear time tells empty lists apart.
SELECT
  ARRAY(
    SELECT r.id
    FROM device_agent_profile_rules r
    WHERE r.organization_id = @organization_id
      AND r.deleted IS FALSE
    ORDER BY r.position
  )::uuid[] AS live_rule_ids,
  (
    SELECT MAX(d.deleted_at)
    FROM device_agent_profile_rules d
    WHERE d.organization_id = @organization_id
      AND d.deleted IS TRUE
      AND NOT EXISTS (
        SELECT 1
        FROM device_agent_profile_rules l
        WHERE l.organization_id = @organization_id
          AND l.deleted IS FALSE
      )
  )::timestamptz AS last_cleared_at;
