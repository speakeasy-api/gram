-- Modify "openrouter_api_keys" table
ALTER TABLE "openrouter_api_keys" ALTER COLUMN "key_hash" DROP NOT NULL;
-- Create "openrouter_usage_daily" table
CREATE TABLE "openrouter_usage_daily" (
  "organization_id" text NOT NULL,
  "key_type" text NOT NULL,
  "day" date NOT NULL,
  "cost_usd" numeric(20,10) NOT NULL DEFAULT 0,
  "generation_count" bigint NOT NULL DEFAULT 0,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("organization_id", "key_type", "day"),
  CONSTRAINT "openrouter_usage_daily_organization_id_fkey" FOREIGN KEY ("organization_id") REFERENCES "organization_metadata" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Set comment to column: "organization_id" on table: "openrouter_usage_daily"
COMMENT ON COLUMN "openrouter_usage_daily"."organization_id" IS '@access: confidential';
-- Set comment to column: "key_type" on table: "openrouter_usage_daily"
COMMENT ON COLUMN "openrouter_usage_daily"."key_type" IS '@access: confidential';
-- Set comment to column: "day" on table: "openrouter_usage_daily"
COMMENT ON COLUMN "openrouter_usage_daily"."day" IS '@access: confidential';
-- Set comment to column: "cost_usd" on table: "openrouter_usage_daily"
COMMENT ON COLUMN "openrouter_usage_daily"."cost_usd" IS '@access: confidential';
-- Set comment to column: "generation_count" on table: "openrouter_usage_daily"
COMMENT ON COLUMN "openrouter_usage_daily"."generation_count" IS '@access: confidential';
-- Set comment to column: "created_at" on table: "openrouter_usage_daily"
COMMENT ON COLUMN "openrouter_usage_daily"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "openrouter_usage_daily"
COMMENT ON COLUMN "openrouter_usage_daily"."updated_at" IS '@access: confidential';
-- Create "openrouter_usage_ledger" table
CREATE TABLE "openrouter_usage_ledger" (
  "id" text NOT NULL,
  "organization_id" text NOT NULL,
  "key_type" text NOT NULL,
  "credential" text NOT NULL,
  "api" text NOT NULL,
  "usage_source" text NULL,
  "day" date NOT NULL,
  "cost_usd" numeric(20,10) NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("id"),
  CONSTRAINT "openrouter_usage_ledger_organization_id_fkey" FOREIGN KEY ("organization_id") REFERENCES "organization_metadata" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Create index "openrouter_usage_ledger_day_credential_key_type_idx" to table: "openrouter_usage_ledger"
CREATE INDEX "openrouter_usage_ledger_day_credential_key_type_idx" ON "openrouter_usage_ledger" ("day", "credential", "key_type");
-- Create index "openrouter_usage_ledger_organization_id_idx" to table: "openrouter_usage_ledger"
CREATE INDEX "openrouter_usage_ledger_organization_id_idx" ON "openrouter_usage_ledger" ("organization_id");
-- Set comment to column: "id" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."id" IS '@access: confidential';
-- Set comment to column: "organization_id" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."organization_id" IS '@access: confidential';
-- Set comment to column: "key_type" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."key_type" IS '@access: confidential';
-- Set comment to column: "credential" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."credential" IS '@access: confidential';
-- Set comment to column: "api" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."api" IS '@access: confidential';
-- Set comment to column: "usage_source" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."usage_source" IS 'The product surface that made the request. The chat proxy passes the caller''s X-Gram-Source header through, so this can hold arbitrary caller text.
@access: opaque-restricted';
-- Set comment to column: "day" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."day" IS '@access: confidential';
-- Set comment to column: "cost_usd" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."cost_usd" IS '@access: confidential';
-- Set comment to column: "created_at" on table: "openrouter_usage_ledger"
COMMENT ON COLUMN "openrouter_usage_ledger"."created_at" IS '@access: confidential';
