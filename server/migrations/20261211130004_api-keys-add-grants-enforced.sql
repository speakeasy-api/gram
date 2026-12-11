-- Modify "api_keys" table
ALTER TABLE "api_keys" ADD COLUMN "grants_enforced" boolean NOT NULL DEFAULT false;
-- Set comment to column: "grants_enforced" on table: "api_keys"
COMMENT ON COLUMN "api_keys"."grants_enforced" IS 'Whether the key is decided by its own RBAC grants rather than its transport scopes.
@access: confidential';
