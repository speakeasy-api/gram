-- Modify "user_session_issuers" table
ALTER TABLE "user_session_issuers" ADD COLUMN "dynamic_client_registration_admission_mode" text NULL;
-- Set comment to column: "dynamic_client_registration_admission_mode" on table: "user_session_issuers"
COMMENT ON COLUMN "user_session_issuers"."dynamic_client_registration_admission_mode" IS '@access: confidential';
