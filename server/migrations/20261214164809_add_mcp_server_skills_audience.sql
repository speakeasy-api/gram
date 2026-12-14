-- Modify "mcp_servers" table
ALTER TABLE "mcp_servers" ADD COLUMN "skills_audience" text NULL;
-- Set comment to column: "skills_audience" on table: "mcp_servers"
COMMENT ON COLUMN "mcp_servers"."skills_audience" IS '@access: confidential';
