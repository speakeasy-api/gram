-- atlas:txmode none

-- Modify "remote_session_clients" table
ALTER TABLE "remote_session_clients" ADD CONSTRAINT "remote_session_clients_managed_credential_source_check" CHECK ((managed_credential_source IS NULL) OR (managed_credential_source <> ''::text)) NOT VALID, ADD COLUMN "managed_credential_source" text NULL;
ALTER TABLE "remote_session_clients" VALIDATE CONSTRAINT "remote_session_clients_managed_credential_source_check";
-- Set comment to column: "managed_credential_source" on table: "remote_session_clients"
COMMENT ON COLUMN "remote_session_clients"."managed_credential_source" IS '@access: confidential';
