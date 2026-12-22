-- Create "remote_session_issuer_headers" table
CREATE TABLE "remote_session_issuer_headers" (
  "remote_session_issuer_id" uuid NOT NULL,
  "name" text NOT NULL,
  "value_org_encrypted" text NOT NULL,
  "issuer_url" text NOT NULL,
  PRIMARY KEY ("remote_session_issuer_id", "name"),
  CONSTRAINT "remote_session_issuer_headers_remote_session_issuer_id_fkey" FOREIGN KEY ("remote_session_issuer_id") REFERENCES "remote_session_issuers" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "remote_session_issuer_headers_issuer_url_check" CHECK (issuer_url <> ''::text),
  CONSTRAINT "remote_session_issuer_headers_name_check" CHECK (name <> ''::text),
  CONSTRAINT "remote_session_issuer_headers_value_org_encrypted_check" CHECK (value_org_encrypted <> ''::text)
);
-- Set comment to column: "remote_session_issuer_id" on table: "remote_session_issuer_headers"
COMMENT ON COLUMN "remote_session_issuer_headers"."remote_session_issuer_id" IS '@access: confidential';
-- Set comment to column: "name" on table: "remote_session_issuer_headers"
COMMENT ON COLUMN "remote_session_issuer_headers"."name" IS '@access: confidential';
-- Set comment to column: "value_org_encrypted" on table: "remote_session_issuer_headers"
COMMENT ON COLUMN "remote_session_issuer_headers"."value_org_encrypted" IS '@access: secret-restricted';
-- Set comment to column: "issuer_url" on table: "remote_session_issuer_headers"
COMMENT ON COLUMN "remote_session_issuer_headers"."issuer_url" IS '@access: restricted';
