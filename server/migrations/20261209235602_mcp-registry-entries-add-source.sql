-- Modify "mcp_registry_entries" table
ALTER TABLE "mcp_registry_entries" ADD COLUMN "source" text NOT NULL DEFAULT 'database';
-- Set comment to column: "source" on table: "mcp_registry_entries"
COMMENT ON COLUMN "mcp_registry_entries"."source" IS 'Where the entry is maintained: code (the catalogue files in the repository, synced on deploy and read-only to staff) or database (staff-created or promoted, editable).
@access: confidential';
