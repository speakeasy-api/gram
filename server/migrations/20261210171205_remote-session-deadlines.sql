-- Modify "remote_sessions" table
ALTER TABLE "remote_sessions" ADD COLUMN "session_expires_at" timestamptz NULL, ADD COLUMN "session_idle_expires_at" timestamptz NULL;
-- Set comment to column: "session_expires_at" on table: "remote_sessions"
COMMENT ON COLUMN "remote_sessions"."session_expires_at" IS 'Deadline set by the client''s maximum session duration: the start of the grant plus that maximum. NULL means no maximum.
@access: confidential';
-- Set comment to column: "session_idle_expires_at" on table: "remote_sessions"
COMMENT ON COLUMN "remote_sessions"."session_idle_expires_at" IS 'Deadline set by the client''s inactivity timeout: the last use plus that timeout, never past session_expires_at. NULL means no inactivity timeout.
@access: confidential';
