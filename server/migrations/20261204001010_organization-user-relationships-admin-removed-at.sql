-- Modify "organization_user_relationships" table
ALTER TABLE "organization_user_relationships" ADD COLUMN "admin_removed_at" timestamptz NULL;
-- Set comment to column: "admin_removed_at" on table: "organization_user_relationships"
COMMENT ON COLUMN "organization_user_relationships"."admin_removed_at" IS 'Timestamp recorded when an organization administrator removes the member. Identity-provider sync and WorkOS membership events do not clear this column; explicit re-addition through an invitation or organization provisioning does.
@access: confidential';
