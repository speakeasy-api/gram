-- Schema changes that a migration has already applied but that application
-- code does not handle yet. sqlc packages that list this file after schema.sql
-- generate code as if each change had not happened, so a migration can ship
-- before the code that uses it, and an image built with it still runs against
-- a database the migration has not reached. Remove each statement in the PR
-- that updates its callers.

-- Managed HubSpot OAuth (GRW-541). Keep existing clients independent of the
-- new source column until the application adopts managed credentials.
ALTER TABLE remote_session_clients DROP COLUMN managed_credential_source;
