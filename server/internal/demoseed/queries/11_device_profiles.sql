-- Device config profiles and their rule list (Device Agent › Profiles).

-- name: DeviceProfilesLockRules :exec
-- The lock deviceprofiles LockOrganizationRules takes. Held before the
-- delete below takes any profile or rule row lock, so a reseed and a rule
-- save in the same organization run one after the other instead of
-- deadlocking on those rows.
SELECT pg_advisory_xact_lock(hashtextextended('device_agent_profile_rules:' || @organization_id::text, 0));

-- name: DeviceProfilesDelete :exec
-- Configurations and rules go with their profile (ON DELETE CASCADE).
DELETE FROM device_agent_profiles WHERE organization_id = @organization_id::text;

-- name: DeviceProfilesInsertProfile :exec
INSERT INTO device_agent_profiles (id, organization_id, name, layer, harnesses)
VALUES (@id, @organization_id::text, @name::text, @layer::text, @harnesses::text[]);

-- name: DeviceProfilesInsertConfiguration :exec
INSERT INTO device_agent_profile_configurations (id, organization_id, profile_id, type, body)
VALUES (@id, @organization_id::text, @profile_id, @type::text, @body::jsonb);

-- name: DeviceProfilesInsertRule :exec
INSERT INTO device_agent_profile_rules (id, organization_id, position, principal_urn, profile_id)
VALUES (@id, @organization_id::text, @position::integer, @principal_urn::text, @profile_id);

-- name: DeviceProfilesRoleURN :one
SELECT ('role:organization:' || id::text)::text AS principal_urn
FROM organization_roles
WHERE organization_id = @organization_id::text AND workos_slug = @slug::text;

-- name: DeviceProfilesDirectoryGroupID :one
SELECT id
FROM directory_groups
WHERE organization_id = @organization_id::text AND name = @name::text AND deleted IS FALSE;

-- name: PostflightDeviceProfiles :one
SELECT
  (SELECT count(*) FROM device_agent_profiles p WHERE p.organization_id = @organization_id::text AND p.deleted IS FALSE)::bigint AS profiles,
  (SELECT count(*) FROM device_agent_profile_configurations c WHERE c.organization_id = @organization_id::text AND c.deleted IS FALSE)::bigint AS configurations,
  (SELECT count(*) FROM device_agent_profile_rules r WHERE r.organization_id = @organization_id::text AND r.deleted IS FALSE)::bigint AS rules;
