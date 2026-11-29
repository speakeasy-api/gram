-- Modify "user_session_issuers" table
ALTER TABLE "user_session_issuers" ADD COLUMN "allowed_redirect_hosts" text[] NOT NULL DEFAULT '{}';
-- Set comment to column: "allowed_redirect_hosts" on table: "user_session_issuers"
COMMENT ON COLUMN "user_session_issuers"."allowed_redirect_hosts" IS '@access: restricted';
