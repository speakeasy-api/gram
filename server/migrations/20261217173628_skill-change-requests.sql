-- Create "skill_change_requests" table
CREATE TABLE "skill_change_requests" (
  "id" uuid NOT NULL DEFAULT generate_uuidv7(),
  "project_id" uuid NOT NULL,
  "skill_id" uuid NOT NULL,
  "base_version_id" uuid NOT NULL,
  "revision" bigint NOT NULL DEFAULT 1,
  "title" text NOT NULL,
  "description" text NULL,
  "content" text NOT NULL,
  "canonical_sha256" text NOT NULL,
  "raw_sha256" text NOT NULL,
  "status" text NOT NULL DEFAULT 'open',
  "created_by_user_id" text NOT NULL,
  "resolved_by_user_id" text NULL,
  "resolved_at" timestamptz NULL,
  "merged_version_id" uuid NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("id"),
  CONSTRAINT "skill_change_requests_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "skill_change_requests_project_id_skill_id_fkey" FOREIGN KEY ("project_id", "skill_id") REFERENCES "skills" ("project_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "skill_change_requests_skill_id_base_version_id_fkey" FOREIGN KEY ("skill_id", "base_version_id") REFERENCES "skill_versions" ("skill_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "skill_change_requests_skill_id_merged_version_id_fkey" FOREIGN KEY ("skill_id", "merged_version_id") REFERENCES "skill_versions" ("skill_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "skill_change_requests_content_size_check" CHECK (octet_length(content) <= 65536),
  CONSTRAINT "skill_change_requests_title_check" CHECK ((title <> ''::text) AND (char_length(title) <= 200))
);
-- Create index "skill_change_requests_project_id_id_key" to table: "skill_change_requests"
CREATE UNIQUE INDEX "skill_change_requests_project_id_id_key" ON "skill_change_requests" ("project_id", "id");
-- Create index "skill_change_requests_project_id_raw_sha256_idx" to table: "skill_change_requests"
CREATE INDEX "skill_change_requests_project_id_raw_sha256_idx" ON "skill_change_requests" ("project_id", "raw_sha256");
-- Create index "skill_change_requests_project_id_skill_id_created_at_id_idx" to table: "skill_change_requests"
CREATE INDEX "skill_change_requests_project_id_skill_id_created_at_id_idx" ON "skill_change_requests" ("project_id", "skill_id", "created_at" DESC, "id" DESC);
-- Create index "skill_change_requests_skill_id_canonical_sha256_idx" to table: "skill_change_requests"
CREATE INDEX "skill_change_requests_skill_id_canonical_sha256_idx" ON "skill_change_requests" ("skill_id", "canonical_sha256");
-- Set comment to column: "id" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."id" IS '@access: confidential';
-- Set comment to column: "project_id" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."project_id" IS '@access: confidential';
-- Set comment to column: "skill_id" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."skill_id" IS '@access: confidential';
-- Set comment to column: "base_version_id" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."base_version_id" IS 'The version the change is written against: the skill''s current version when it was proposed, or the version an edit last marked it as written against. A merge is refused once the skill has moved past it.
@access: confidential';
-- Set comment to column: "revision" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."revision" IS 'Starts at 1 and goes up with every edit. Edits and merges name the revision their author saw and are refused when it is not the latest, so nobody merges or overwrites a newer draft unseen.
@access: confidential';
-- Set comment to column: "title" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."title" IS 'Short summary written by the author.
@access: opaque-restricted';
-- Set comment to column: "description" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."description" IS 'Why the change is proposed, written by the author. Handlers limit it to 4,000 characters.
@access: opaque-restricted';
-- Set comment to column: "content" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."content" IS 'The complete proposed SKILL.md.
@access: opaque-restricted';
-- Set comment to column: "canonical_sha256" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."canonical_sha256" IS 'Digest of the proposed SKILL.md and supporting files, computed as for a skill version. Tells a device capture that this content was already proposed.
@access: confidential';
-- Set comment to column: "raw_sha256" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."raw_sha256" IS 'Lowercase hex SHA-256 of the exact proposed SKILL.md bytes. Lets hook ingest see that a device''s content is already proposed, so it does not ask for it again.
@access: confidential';
-- Set comment to column: "status" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."status" IS 'open, merged or closed.
@access: confidential';
-- Set comment to column: "created_by_user_id" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."created_by_user_id" IS '@access: confidential';
-- Set comment to column: "resolved_by_user_id" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."resolved_by_user_id" IS 'User who merged or closed the change request.
@access: confidential';
-- Set comment to column: "resolved_at" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."resolved_at" IS '@access: confidential';
-- Set comment to column: "merged_version_id" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."merged_version_id" IS 'The skill version a merge recorded. NULL until merged.
@access: confidential';
-- Set comment to column: "created_at" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "skill_change_requests"
COMMENT ON COLUMN "skill_change_requests"."updated_at" IS '@access: confidential';
-- Create "skill_change_request_files" table
CREATE TABLE "skill_change_request_files" (
  "change_request_id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "path" text NOT NULL,
  "content" bytea NOT NULL,
  "sha256" text NOT NULL,
  "size_bytes" bigint NOT NULL,
  "content_type" text NOT NULL,
  "created_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  "updated_at" timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY ("change_request_id", "path"),
  CONSTRAINT "skill_change_request_files_project_id_change_request_id_fkey" FOREIGN KEY ("project_id", "change_request_id") REFERENCES "skill_change_requests" ("project_id", "id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "skill_change_request_files_content_size_check" CHECK (octet_length(content) <= 5242880),
  CONSTRAINT "skill_change_request_files_path_check" CHECK ((path <> ''::text) AND (char_length(path) <= 512))
);
-- Set comment to column: "change_request_id" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."change_request_id" IS '@access: confidential';
-- Set comment to column: "project_id" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."project_id" IS '@access: confidential';
-- Set comment to column: "path" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."path" IS 'Slash-separated path relative to the skill root, for example references/REFERENCE.md.
@access: opaque-confidential';
-- Set comment to column: "content" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."content" IS 'Exact file bytes. May be executable code or binary data.
@access: opaque-restricted';
-- Set comment to column: "sha256" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."sha256" IS 'Lowercase hex SHA-256 of content.
@access: confidential';
-- Set comment to column: "size_bytes" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."size_bytes" IS '@access: confidential';
-- Set comment to column: "content_type" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."content_type" IS '@access: confidential';
-- Set comment to column: "created_at" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."created_at" IS '@access: confidential';
-- Set comment to column: "updated_at" on table: "skill_change_request_files"
COMMENT ON COLUMN "skill_change_request_files"."updated_at" IS '@access: confidential';
