-- Modify "remote_session_clients" table
ALTER TABLE "remote_session_clients" ADD COLUMN "session_inactivity_timeout_seconds" integer NULL, ADD COLUMN "session_maximum_duration_seconds" integer NULL;
-- Set comment to column: "session_inactivity_timeout_seconds" on table: "remote_session_clients"
COMMENT ON COLUMN "remote_session_clients"."session_inactivity_timeout_seconds" IS 'Outbound session inactivity limit, in seconds. NULL means no limit.
@access: confidential';
-- Set comment to column: "session_maximum_duration_seconds" on table: "remote_session_clients"
COMMENT ON COLUMN "remote_session_clients"."session_maximum_duration_seconds" IS 'Outbound session maximum duration, in seconds. NULL means no limit.
@access: confidential';
-- Modify "remote_sessions" table
ALTER TABLE "remote_sessions" ADD COLUMN "authorized_at" timestamptz NULL;
-- Set comment to column: "authorized_at" on table: "remote_sessions"
COMMENT ON COLUMN "remote_sessions"."authorized_at" IS '@access: confidential';
-- Modify "user_session_consent_resources" table
ALTER TABLE "user_session_consent_resources" ADD COLUMN "session_inactivity_hours" integer NULL;
-- Set comment to column: "session_inactivity_hours" on table: "user_session_consent_resources"
COMMENT ON COLUMN "user_session_consent_resources"."session_inactivity_hours" IS 'Inactivity limit the person chose on the consent screen, in hours. NULL when no choice was made.
@access: confidential';
-- Modify "user_session_issuers" table
ALTER TABLE "user_session_issuers" ADD COLUMN "session_inactivity_timeout_seconds" integer NULL;
-- Set comment to column: "session_inactivity_timeout_seconds" on table: "user_session_issuers"
COMMENT ON COLUMN "user_session_issuers"."session_inactivity_timeout_seconds" IS 'Sliding inactivity limit for issued sessions, in seconds. NULL keeps the legacy fixed-duration behavior.
@access: confidential';
-- Modify "user_sessions" table
ALTER TABLE "user_sessions" ADD COLUMN "session_inactivity_timeout_seconds" integer NULL, ADD COLUMN "session_absolute_expires_at" timestamptz NULL;
-- Set comment to column: "session_inactivity_timeout_seconds" on table: "user_sessions"
COMMENT ON COLUMN "user_sessions"."session_inactivity_timeout_seconds" IS 'Inactivity limit copied from the issuer at issuance, in seconds. NULL marks a legacy fixed-duration session.
@access: confidential';
-- Set comment to column: "session_absolute_expires_at" on table: "user_sessions"
COMMENT ON COLUMN "user_sessions"."session_absolute_expires_at" IS '@access: confidential';
