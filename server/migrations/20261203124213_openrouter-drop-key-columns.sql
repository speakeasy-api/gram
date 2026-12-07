-- Modify "openrouter_api_keys" table
-- atlas:nolint DS103 BC104
ALTER TABLE "openrouter_api_keys" DROP COLUMN "key_hash", DROP COLUMN "key_encrypted", DROP COLUMN "key_org_encrypted";
