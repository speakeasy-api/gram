-- Create "device_agent_profiles" table
CREATE TABLE "device_agent_profiles" (
  "id" uuid NOT NULL DEFAULT generate_uuidv7(),
  "organization_id" text NOT NULL,
  "name" text NOT NULL,
  "layer" text NOT NULL,
  "harnesses" text[] NOT NULL DEFAULT ARRAY[]::text[],
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "deleted_at" timestamptz NULL,
  "deleted" boolean NOT NULL GENERATED ALWAYS AS (deleted_at IS NOT NULL) STORED,
  PRIMARY KEY ("id"),
  CONSTRAINT "device_agent_profiles_organization_id_fkey" FOREIGN KEY ("organization_id") REFERENCES "organization_metadata" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Create index "device_agent_profiles_organization_id_id_key" to table: "device_agent_profiles"
CREATE UNIQUE INDEX "device_agent_profiles_organization_id_id_key" ON "device_agent_profiles" ("organization_id", "id");
-- Create index "device_agent_profiles_organization_id_name_key" to table: "device_agent_profiles"
CREATE UNIQUE INDEX "device_agent_profiles_organization_id_name_key" ON "device_agent_profiles" ("organization_id", "name") WHERE (deleted IS FALSE);
-- Set comment to column: "id" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."id" IS '@access: confidential';
-- Set comment to column: "organization_id" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."organization_id" IS '@access: confidential';
-- Set comment to column: "name" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."name" IS 'Admin-facing profile name.
@access: opaque-confidential';
-- Set comment to column: "layer" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."layer" IS 'Settings layer the profile writes: user or managed.
@access: confidential';
-- Set comment to column: "harnesses" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."harnesses" IS 'Harnesses the profile configures, such as claude_code.
@access: confidential';
-- Set comment to column: "created_at" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."updated_at" IS '@access: confidential';
-- Set comment to column: "deleted_at" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."deleted_at" IS '@access: confidential';
-- Set comment to column: "deleted" on table: "device_agent_profiles"
COMMENT ON COLUMN "device_agent_profiles"."deleted" IS '@access: confidential';
-- Create "device_agent_profile_configurations" table
CREATE TABLE "device_agent_profile_configurations" (
  "id" uuid NOT NULL DEFAULT generate_uuidv7(),
  "organization_id" text NOT NULL,
  "profile_id" uuid NOT NULL,
  "type" text NOT NULL,
  "body" jsonb NOT NULL DEFAULT '{}',
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "deleted_at" timestamptz NULL,
  "deleted" boolean NOT NULL GENERATED ALWAYS AS (deleted_at IS NOT NULL) STORED,
  PRIMARY KEY ("id"),
  CONSTRAINT "device_agent_profile_configurations_organization_id_fkey" FOREIGN KEY ("organization_id") REFERENCES "organization_metadata" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "device_agent_profile_configurations_profile_tenant_fkey" FOREIGN KEY ("organization_id", "profile_id") REFERENCES "device_agent_profiles" ("organization_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Create index "device_agent_profile_configurations_profile_id_type_key" to table: "device_agent_profile_configurations"
CREATE UNIQUE INDEX "device_agent_profile_configurations_profile_id_type_key" ON "device_agent_profile_configurations" ("profile_id", "type") WHERE (deleted IS FALSE);
-- Create index "device_agent_profile_configurations_profile_tenant_idx" to table: "device_agent_profile_configurations"
CREATE INDEX "device_agent_profile_configurations_profile_tenant_idx" ON "device_agent_profile_configurations" ("organization_id", "profile_id");
-- Set comment to column: "id" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."id" IS '@access: confidential';
-- Set comment to column: "organization_id" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."organization_id" IS '@access: confidential';
-- Set comment to column: "profile_id" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."profile_id" IS '@access: confidential';
-- Set comment to column: "type" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."type" IS 'Configuration type, such as inference_endpoint or hard_coded_config.
@access: confidential';
-- Set comment to column: "body" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."body" IS 'Admin-authored configuration for the type.
@access: opaque-restricted';
-- Set comment to column: "created_at" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."updated_at" IS '@access: confidential';
-- Set comment to column: "deleted_at" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."deleted_at" IS '@access: confidential';
-- Set comment to column: "deleted" on table: "device_agent_profile_configurations"
COMMENT ON COLUMN "device_agent_profile_configurations"."deleted" IS '@access: confidential';
-- Create "device_agent_profile_rules" table
CREATE TABLE "device_agent_profile_rules" (
  "id" uuid NOT NULL DEFAULT generate_uuidv7(),
  "organization_id" text NOT NULL,
  "position" integer NOT NULL,
  "principal_urn" text NOT NULL,
  "profile_id" uuid NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "deleted_at" timestamptz NULL,
  "deleted" boolean NOT NULL GENERATED ALWAYS AS (deleted_at IS NOT NULL) STORED,
  PRIMARY KEY ("id"),
  CONSTRAINT "device_agent_profile_rules_organization_id_fkey" FOREIGN KEY ("organization_id") REFERENCES "organization_metadata" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "device_agent_profile_rules_profile_tenant_fkey" FOREIGN KEY ("organization_id", "profile_id") REFERENCES "device_agent_profiles" ("organization_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Create index "device_agent_profile_rules_organization_id_position_key" to table: "device_agent_profile_rules"
CREATE UNIQUE INDEX "device_agent_profile_rules_organization_id_position_key" ON "device_agent_profile_rules" ("organization_id", "position") WHERE (deleted IS FALSE);
-- Create index "device_agent_profile_rules_profile_tenant_idx" to table: "device_agent_profile_rules"
CREATE INDEX "device_agent_profile_rules_profile_tenant_idx" ON "device_agent_profile_rules" ("organization_id", "profile_id");
-- Set comment to column: "id" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."id" IS '@access: confidential';
-- Set comment to column: "organization_id" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."organization_id" IS '@access: confidential';
-- Set comment to column: "position" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."position" IS 'Place in the list, from 0 at the top.
@access: confidential';
-- Set comment to column: "principal_urn" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."principal_urn" IS 'Audience the rule matches, in plugin_assignments URN form.
@access: confidential-pii';
-- Set comment to column: "profile_id" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."profile_id" IS '@access: confidential';
-- Set comment to column: "created_at" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."updated_at" IS '@access: confidential';
-- Set comment to column: "deleted_at" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."deleted_at" IS '@access: confidential';
-- Set comment to column: "deleted" on table: "device_agent_profile_rules"
COMMENT ON COLUMN "device_agent_profile_rules"."deleted" IS '@access: confidential';
