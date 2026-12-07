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

-- The plaintext matched text of a risk finding (DNO-1650). Nothing reads it, so
-- it is deleted rather than encrypted.
ALTER TABLE risk_results DROP COLUMN match;
ALTER TABLE risk_results DROP COLUMN spans;
