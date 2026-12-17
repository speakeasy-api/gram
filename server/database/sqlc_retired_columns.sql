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

-- The platform-key copies of outbound OAuth tokens (AIM-1009). Every
-- organization reads and writes them only under its organization key, so
-- nothing reads or writes these columns any more.
ALTER TABLE remote_sessions DROP COLUMN access_token_encrypted;
ALTER TABLE remote_sessions DROP COLUMN refresh_token_encrypted;
ALTER TABLE remote_session_ema_credentials DROP COLUMN access_token_encrypted;
ALTER TABLE trusted_issuer_sessions DROP COLUMN identity_assertion_encrypted;
ALTER TABLE trusted_issuer_sessions DROP COLUMN refresh_token_encrypted;
ALTER TABLE trusted_issuer_sessions DROP COLUMN upstream_subject_encrypted;
ALTER TABLE trusted_issuer_sessions DROP COLUMN nonce_encrypted;

-- Pending, not retired: grants_enforced is added by a migration that must reach
-- every environment before any code names it. A backend-only promotion can ship
-- a server image ahead of its migration, and generated `SELECT *` readers that
-- name the column would then fail every API key lookup. Remove this statement in
-- the change that first reads the column.
ALTER TABLE api_keys DROP COLUMN grants_enforced;

-- Pending: the schema PR's server image must also work before its migration.
-- Remove this exclusion only with the application that consumes cleanup receipts.
ALTER TABLE trigger_instances DROP COLUMN suspension_cleanup_completed_at;
