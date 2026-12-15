-- atlas:txmode none

-- Create index "custom_domains_deleted_domain_idx" to table: "custom_domains"
CREATE INDEX CONCURRENTLY "custom_domains_deleted_domain_idx" ON "custom_domains" ("domain", "id") WHERE (deleted IS TRUE);
