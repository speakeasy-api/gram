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

-- Nothing reads or writes it: every issuer is 'custom' (AIM-1324). The drop
-- migration also removes its CHECK and user_session_issuers_project_default_key.
ALTER TABLE user_session_issuers DROP COLUMN classification;
