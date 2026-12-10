-- Modify "channels_messages" table
ALTER TABLE "channels_messages" ALTER COLUMN "body" DROP NOT NULL, ADD COLUMN "body_org_encrypted" text NULL;
-- Set comment to column: "body_org_encrypted" on table: "channels_messages"
COMMENT ON COLUMN "channels_messages"."body_org_encrypted" IS 'Organization-key encrypted message text.
@access: opaque-restricted';
