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
    updated_at = clock_timestamp()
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
-- Live configurations of the given profiles, by profile then type.
SELECT *
FROM device_agent_profile_configurations
WHERE organization_id = @organization_id
  AND profile_id = ANY(@profile_ids::uuid[])
  AND deleted IS FALSE
ORDER BY profile_id, type;

-- name: CreateProfileConfiguration :one
INSERT INTO device_agent_profile_configurations (organization_id, profile_id, type, body)
VALUES (@organization_id, @profile_id, @type, @body)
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
INSERT INTO device_agent_profile_rules (organization_id, position, principal_urn, profile_id)
VALUES (@organization_id, @position, @principal_urn, @profile_id)
RETURNING *;

-- name: ListMatchingRuleProfiles :many
-- Rules whose audience is one of the given principals, top first, with their
-- live profiles. The resolver renders and merges these per harness and layer.
SELECT
  r.id AS rule_id,
  r.position,
  r.principal_urn,
  p.id AS profile_id,
  p.name AS profile_name,
  p.layer,
  p.harnesses
FROM device_agent_profile_rules r
JOIN device_agent_profiles p
  ON p.organization_id = r.organization_id
  AND p.id = r.profile_id
  AND p.deleted IS FALSE
WHERE r.organization_id = @organization_id
  AND r.principal_urn = ANY(@principal_urns::text[])
  AND r.deleted IS FALSE
ORDER BY r.position;
