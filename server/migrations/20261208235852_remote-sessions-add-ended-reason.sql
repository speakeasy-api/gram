-- Modify "remote_sessions" table
ALTER TABLE "remote_sessions" ADD COLUMN "ended_reason" text NULL, ADD COLUMN "ended_at" timestamptz NULL;
-- Set comment to column: "ended_reason" on table: "remote_sessions"
COMMENT ON COLUMN "remote_sessions"."ended_reason" IS '@access: confidential';
-- Set comment to column: "ended_at" on table: "remote_sessions"
COMMENT ON COLUMN "remote_sessions"."ended_at" IS '@access: confidential';
