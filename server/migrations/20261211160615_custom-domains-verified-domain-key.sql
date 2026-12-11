-- atlas:txmode none

-- Create index "custom_domains_verified_domain_key" to table: "custom_domains"
CREATE UNIQUE INDEX CONCURRENTLY "custom_domains_verified_domain_key" ON "custom_domains" ("domain") WHERE ((deleted IS FALSE) AND (verified IS TRUE));
