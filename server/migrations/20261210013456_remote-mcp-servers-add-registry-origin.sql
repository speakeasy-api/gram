-- Modify "remote_mcp_servers" table
ALTER TABLE "remote_mcp_servers" ADD COLUMN "registry_specifier" text NULL, ADD COLUMN "registry_version" text NULL;
-- Set comment to column: "registry_specifier" on table: "remote_mcp_servers"
COMMENT ON COLUMN "remote_mcp_servers"."registry_specifier" IS 'The catalogue entry the server was installed from, such as com.example/mcp. NULL when it was added by URL, or installed before entries were recorded and its URL matches no catalogue entry.
@access: confidential';
-- Set comment to column: "registry_version" on table: "remote_mcp_servers"
COMMENT ON COLUMN "remote_mcp_servers"."registry_version" IS 'The catalogue entry version the server was installed from, such as 1.0.0. Set together with registry_specifier.
@access: confidential';
