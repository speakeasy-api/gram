-- Schema changes that a migration has already applied but that application
-- code does not handle yet. sqlc packages that list this file after schema.sql
-- generate code as if each change had not happened, so a migration can ship
-- before the code that uses it, and an image built with it still runs against
-- a database the migration has not reached. Remove each statement in the PR
-- that updates its callers.

-- Organization encryption of integration credentials (DNO-1570). Until the
-- device integration and Slack workspace code moves to their credential
-- stores, it neither reads the new columns nor writes a NULL platform copy.
ALTER TABLE device_integration_configs ALTER COLUMN credentials_encrypted SET NOT NULL;
ALTER TABLE device_integration_configs DROP COLUMN credentials_org_encrypted;
ALTER TABLE slack_directory_connections DROP COLUMN credentials_org_encrypted;
