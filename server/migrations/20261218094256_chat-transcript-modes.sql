-- Create "project_chat_transcript_modes" table
CREATE TABLE "project_chat_transcript_modes" (
  "project_id" uuid NOT NULL,
  "organization_id" text NOT NULL,
  "mode" text NOT NULL,
  "mode_changed_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("project_id"),
  CONSTRAINT "project_chat_transcript_modes_organization_id_project_id_fkey" FOREIGN KEY ("organization_id", "project_id") REFERENCES "projects" ("organization_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "project_chat_transcript_modes_mode_check" CHECK (mode <> ''::text)
);
-- Create index "project_chat_transcript_modes_organization_id_project_id_idx" to table: "project_chat_transcript_modes"
CREATE INDEX "project_chat_transcript_modes_organization_id_project_id_idx" ON "project_chat_transcript_modes" ("organization_id", "project_id");
-- Set comment to column: "project_id" on table: "project_chat_transcript_modes"
COMMENT ON COLUMN "project_chat_transcript_modes"."project_id" IS '@access: confidential';
-- Set comment to column: "organization_id" on table: "project_chat_transcript_modes"
COMMENT ON COLUMN "project_chat_transcript_modes"."organization_id" IS '@access: confidential';
-- Set comment to column: "mode" on table: "project_chat_transcript_modes"
COMMENT ON COLUMN "project_chat_transcript_modes"."mode" IS 'shadow or encrypted. A project with no row is in plaintext mode.
@access: confidential';
-- Set comment to column: "mode_changed_at" on table: "project_chat_transcript_modes"
COMMENT ON COLUMN "project_chat_transcript_modes"."mode_changed_at" IS '@access: confidential';
-- Set comment to column: "created_at" on table: "project_chat_transcript_modes"
COMMENT ON COLUMN "project_chat_transcript_modes"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "project_chat_transcript_modes"
COMMENT ON COLUMN "project_chat_transcript_modes"."updated_at" IS '@access: confidential';
