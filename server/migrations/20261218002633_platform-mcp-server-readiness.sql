-- atlas:txmode none

-- Modify "platform_mcp_operation_receipts" table
ALTER TABLE "platform_mcp_operation_receipts" ADD COLUMN "mcp_server_id" uuid NULL, ADD CONSTRAINT "platform_mcp_operation_receipts_mcp_server_fkey" FOREIGN KEY ("project_id", "mcp_server_id") REFERENCES "mcp_servers" ("project_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE;
-- Create index "platform_mcp_operation_receipts_project_mcp_server_idx" to table: "platform_mcp_operation_receipts"
CREATE INDEX CONCURRENTLY "platform_mcp_operation_receipts_project_mcp_server_idx" ON "platform_mcp_operation_receipts" ("project_id", "mcp_server_id");
-- Set comment to column: "mcp_server_id" on table: "platform_mcp_operation_receipts"
COMMENT ON COLUMN "platform_mcp_operation_receipts"."mcp_server_id" IS '@access: confidential';
-- Create "platform_mcp_server_readiness" table
CREATE TABLE "platform_mcp_server_readiness" (
  "id" uuid NOT NULL DEFAULT generate_uuidv7(),
  "organization_id" text NOT NULL,
  "project_id" uuid NOT NULL,
  "mcp_server_id" uuid NOT NULL,
  "connection_id" uuid NULL,
  "connection_generation" uuid NULL,
  "user_id" text NULL,
  "acting_surface" text NULL,
  "provider_authorization_fingerprint" text NOT NULL,
  "state" text NOT NULL,
  "evidence_code" text NULL,
  "checked_at" timestamptz NOT NULL,
  "expires_at" timestamptz NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("id"),
  CONSTRAINT "platform_mcp_server_readiness_mcp_server_fkey" FOREIGN KEY ("project_id", "mcp_server_id") REFERENCES "mcp_servers" ("project_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "platform_mcp_server_readiness_organization_connection_fkey" FOREIGN KEY ("organization_id", "connection_id") REFERENCES "platform_mcp_connections" ("organization_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "platform_mcp_server_readiness_organization_id_fkey" FOREIGN KEY ("organization_id") REFERENCES "organization_metadata" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "platform_mcp_server_readiness_organization_project_fkey" FOREIGN KEY ("organization_id", "project_id") REFERENCES "projects" ("organization_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Create index "platform_mcp_server_readiness_actor_binding_key" to table: "platform_mcp_server_readiness"
CREATE UNIQUE INDEX "platform_mcp_server_readiness_actor_binding_key" ON "platform_mcp_server_readiness" ("mcp_server_id", "user_id", "acting_surface", "provider_authorization_fingerprint") WHERE (connection_id IS NULL);
-- Create index "platform_mcp_server_readiness_connection_binding_key" to table: "platform_mcp_server_readiness"
CREATE UNIQUE INDEX "platform_mcp_server_readiness_connection_binding_key" ON "platform_mcp_server_readiness" ("mcp_server_id", "connection_id", "connection_generation", "provider_authorization_fingerprint") WHERE (connection_id IS NOT NULL);
-- Create index "platform_mcp_server_readiness_mcp_server_checked_at_idx" to table: "platform_mcp_server_readiness"
CREATE INDEX "platform_mcp_server_readiness_mcp_server_checked_at_idx" ON "platform_mcp_server_readiness" ("mcp_server_id", "checked_at" DESC);
-- Create index "platform_mcp_server_readiness_organization_connection_idx" to table: "platform_mcp_server_readiness"
CREATE INDEX "platform_mcp_server_readiness_organization_connection_idx" ON "platform_mcp_server_readiness" ("organization_id", "connection_id");
-- Create index "platform_mcp_server_readiness_organization_project_idx" to table: "platform_mcp_server_readiness"
CREATE INDEX "platform_mcp_server_readiness_organization_project_idx" ON "platform_mcp_server_readiness" ("organization_id", "project_id");
-- Create index "platform_mcp_server_readiness_project_mcp_server_idx" to table: "platform_mcp_server_readiness"
CREATE INDEX "platform_mcp_server_readiness_project_mcp_server_idx" ON "platform_mcp_server_readiness" ("project_id", "mcp_server_id");
-- Set comment to column: "id" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."id" IS '@access: confidential';
-- Set comment to column: "organization_id" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."organization_id" IS '@access: confidential';
-- Set comment to column: "project_id" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."project_id" IS '@access: confidential';
-- Set comment to column: "mcp_server_id" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."mcp_server_id" IS '@access: confidential';
-- Set comment to column: "connection_id" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."connection_id" IS '@access: confidential';
-- Set comment to column: "connection_generation" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."connection_generation" IS '@access: confidential';
-- Set comment to column: "user_id" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."user_id" IS '@access: confidential';
-- Set comment to column: "acting_surface" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."acting_surface" IS '@access: confidential';
-- Set comment to column: "provider_authorization_fingerprint" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."provider_authorization_fingerprint" IS '@access: confidential';
-- Set comment to column: "state" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."state" IS '@access: confidential';
-- Set comment to column: "evidence_code" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."evidence_code" IS '@access: confidential';
-- Set comment to column: "checked_at" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."checked_at" IS '@access: confidential';
-- Set comment to column: "expires_at" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."expires_at" IS '@access: confidential';
-- Set comment to column: "created_at" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "platform_mcp_server_readiness"
COMMENT ON COLUMN "platform_mcp_server_readiness"."updated_at" IS '@access: confidential';
