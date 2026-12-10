-- atlas:txmode none

-- Modify "assets" table
ALTER TABLE "assets" ALTER COLUMN "sha256" DROP NOT NULL, ADD COLUMN "content_mac" text NULL;
-- Create index "assets_project_id_content_mac_key" to table: "assets"
CREATE UNIQUE INDEX CONCURRENTLY "assets_project_id_content_mac_key" ON "assets" ("project_id", "content_mac") WHERE (content_mac IS NOT NULL);
-- Set comment to column: "name" on table: "assets"
COMMENT ON COLUMN "assets"."name" IS 'Stored asset name. Chat attachments stored before content_mac existed include a content digest.
@access: restricted';
-- Set comment to column: "url" on table: "assets"
COMMENT ON COLUMN "assets"."url" IS 'Storage path for the asset. Chat attachments stored before content_mac existed include a content digest.
@access: restricted';
-- Set comment to column: "sha256" on table: "assets"
COMMENT ON COLUMN "assets"."sha256" IS 'SHA-256 digest of the stored asset content. Null on assets deduplicated by content_mac instead.
@access: restricted';
-- Set comment to column: "content_mac" on table: "assets"
COMMENT ON COLUMN "assets"."content_mac" IS 'Keyed per-organization HMAC of the stored asset content, as "<pepper version>:<hex>". Deduplicates chat attachments without storing an unkeyed digest that could confirm guessed content.
@access: restricted';
