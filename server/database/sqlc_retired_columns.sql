-- Columns that application code no longer reads or writes but that are still in
-- schema.sql until their drop migration ships, and columns whose constraint is
-- being relaxed ahead of the code that relies on it. sqlc packages that list this file
-- after schema.sql generate code as if these columns were already gone, so their
-- expanded `SELECT *` and `RETURNING *` never name them and keep working once the
-- columns are dropped. Remove each statement in the migration that drops its
-- column.

-- No longer read or written since Shadow MCP official server links lost their on/off switch (AIS-929).
ALTER TABLE shadow_mcp_official_servers DROP COLUMN allow_direct_access;

-- The plaintext upstream OpenRouter key (DNO-1571). key_encrypted replaced it and
-- nothing reads or writes it any more.
ALTER TABLE openrouter_api_keys DROP COLUMN key;

-- key_hash became nullable for federated policy-only rows ahead of the code
-- that writes them. Until that code ships, generated code keeps reading it as
-- NOT NULL. Remove this statement in the change that makes readers
-- NULL-tolerant, and write NULL only once no older reader is running: an old
-- reader fails to scan a NULL key_hash. In this stack that change writes NULL
-- only on the federated path, which stays off until the whole stack is
-- deployed.
ALTER TABLE openrouter_api_keys ALTER COLUMN key_hash SET NOT NULL;
