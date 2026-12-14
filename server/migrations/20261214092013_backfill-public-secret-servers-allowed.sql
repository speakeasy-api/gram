-- Keep today's behaviour for every organization that already exists (DNO-1697).
--
-- The public_secret_servers_blocked product feature blocks anonymous callers
-- of public MCP servers from running tools with stored secrets. It reads like
-- organization_gateway_disabled:
--   - no row at all: blocked (the default for organizations created later)
--   - an active row: blocked
--   - only soft-deleted rows: allowed (an explicit opt-out)
--
-- This inserts one soft-deleted row per existing organization, so each one is
-- recorded as "allowed" before the enforcement code ships. An admin can turn
-- the block on later from organization settings.
--
-- Safe to re-run: an organization that already has any row for the feature,
-- active or soft-deleted, is skipped, so an admin's later choice is kept.
INSERT INTO organization_features (organization_id, feature_name, deleted_at)
SELECT om.id, 'public_secret_servers_blocked', clock_timestamp()
FROM organization_metadata AS om
WHERE NOT EXISTS (
  SELECT 1
  FROM organization_features AS existing
  WHERE existing.organization_id = om.id
    AND existing.feature_name = 'public_secret_servers_blocked'
);
