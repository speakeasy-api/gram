-- Columns that application code no longer reads or writes but that are still in
-- schema.sql until their drop migration ships. sqlc packages that list this file
-- after schema.sql generate code as if these columns were already gone, so their
-- expanded `SELECT *` and `RETURNING *` never name them and keep working once the
-- columns are dropped. Remove each statement in the migration that drops its
-- column.

-- No longer read or written since Shadow MCP official server links lost their on/off switch (AIS-929).
ALTER TABLE shadow_mcp_official_servers DROP COLUMN allow_direct_access;

-- The plaintext upstream OpenRouter key (DNO-1571). Nothing reads or writes it
-- any more.
ALTER TABLE openrouter_api_keys DROP COLUMN key;

-- Pending, not retired: grants_enforced is added by a migration that must reach
-- every environment before any code names it. A backend-only promotion can ship
-- a server image ahead of its migration, and generated `SELECT *` readers that
-- name the column would then fail every API key lookup. Remove this statement in
-- the change that first reads the column.
ALTER TABLE api_keys DROP COLUMN grants_enforced;

-- Pending, not retired: revocation_retry_at is added by a migration that must
-- reach every environment before any code names it (AIM-1129). Remove this
-- statement in the change that first reads the column.
ALTER TABLE remote_sessions DROP COLUMN revocation_retry_at;
