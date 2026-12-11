-- Create "mcp_catalogue_sync_state" table
CREATE TABLE "mcp_catalogue_sync_state" (
  "id" boolean NOT NULL DEFAULT true,
  "applied_generation" timestamptz NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("id"),
  CONSTRAINT "mcp_catalogue_sync_state_singleton" CHECK (id)
);
-- Set comment to column: "id" on table: "mcp_catalogue_sync_state"
COMMENT ON COLUMN "mcp_catalogue_sync_state"."id" IS 'Always true: the table holds one row.
@access: confidential';
-- Set comment to column: "applied_generation" on table: "mcp_catalogue_sync_state"
COMMENT ON COLUMN "mcp_catalogue_sync_state"."applied_generation" IS 'Commit time of the build whose code catalogue was last synced. Syncs from builds with an earlier commit time are refused.
@access: confidential';
-- Set comment to column: "created_at" on table: "mcp_catalogue_sync_state"
COMMENT ON COLUMN "mcp_catalogue_sync_state"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "mcp_catalogue_sync_state"
COMMENT ON COLUMN "mcp_catalogue_sync_state"."updated_at" IS '@access: confidential';
