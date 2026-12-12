-- Create "organization_lifecycle_operations" table
CREATE TABLE "organization_lifecycle_operations" (
  "organization_id" text NOT NULL,
  "operation_id" text NOT NULL,
  "request_hash" text NOT NULL,
  "result" jsonb NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("organization_id", "operation_id")
);
-- Set comment to column: "organization_id" on table: "organization_lifecycle_operations"
COMMENT ON COLUMN "organization_lifecycle_operations"."organization_id" IS '@access: confidential';
-- Set comment to column: "operation_id" on table: "organization_lifecycle_operations"
COMMENT ON COLUMN "organization_lifecycle_operations"."operation_id" IS '@access: confidential';
-- Set comment to column: "request_hash" on table: "organization_lifecycle_operations"
COMMENT ON COLUMN "organization_lifecycle_operations"."request_hash" IS '@access: confidential';
-- Set comment to column: "result" on table: "organization_lifecycle_operations"
COMMENT ON COLUMN "organization_lifecycle_operations"."result" IS 'Typed lifecycle transition result without provider details.
@access: confidential';
-- Set comment to column: "created_at" on table: "organization_lifecycle_operations"
COMMENT ON COLUMN "organization_lifecycle_operations"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "organization_lifecycle_operations"
COMMENT ON COLUMN "organization_lifecycle_operations"."updated_at" IS '@access: confidential';
-- Create "organization_lifecycles" table
CREATE TABLE "organization_lifecycles" (
  "organization_id" text NOT NULL,
  "generation" bigint NOT NULL,
  "state" jsonb NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("organization_id")
);
-- Set comment to column: "organization_id" on table: "organization_lifecycles"
COMMENT ON COLUMN "organization_lifecycles"."organization_id" IS '@access: confidential';
-- Set comment to column: "generation" on table: "organization_lifecycles"
COMMENT ON COLUMN "organization_lifecycles"."generation" IS '@access: confidential';
-- Set comment to column: "state" on table: "organization_lifecycles"
COMMENT ON COLUMN "organization_lifecycles"."state" IS 'Typed lifecycle policy state, timestamps and secret-free outcome codes.
@access: confidential';
-- Set comment to column: "created_at" on table: "organization_lifecycles"
COMMENT ON COLUMN "organization_lifecycles"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "organization_lifecycles"
COMMENT ON COLUMN "organization_lifecycles"."updated_at" IS '@access: confidential';
