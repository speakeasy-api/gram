-- atlas:txmode none

-- Modify "remote_sessions" table
ALTER TABLE "remote_sessions" ADD COLUMN "revocation_retry_at" timestamptz NULL;
-- Create index "remote_sessions_revocation_retry_at_idx" to table: "remote_sessions"
CREATE INDEX CONCURRENTLY "remote_sessions_revocation_retry_at_idx" ON "remote_sessions" ("revocation_retry_at") WHERE (revocation_retry_at IS NOT NULL);
-- Set comment to column: "revocation_retry_at" on table: "remote_sessions"
COMMENT ON COLUMN "remote_sessions"."revocation_retry_at" IS 'When to retry revoking a removed grant at its authorization server after an attempt failed in a way a later attempt could fix. NULL means no retry is pending.
@access: confidential';
