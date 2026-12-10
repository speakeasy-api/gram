-- Schema changes that a migration has already applied but that application
-- code does not handle yet. sqlc packages that list this file after schema.sql
-- generate code as if each change had not happened, so a migration can ship
-- before the code that uses it, and an image built with it still runs against
-- a database the migration has not reached. Remove each statement in the PR
-- that updates its callers.

-- Keyed dedupe of chat attachments (DNO-1661). Until asset readers handle a
-- NULL sha256 and chat attachments write content_mac, the code neither reads
-- the new column nor expects a NULL digest.
ALTER TABLE assets ALTER COLUMN sha256 SET NOT NULL;
ALTER TABLE assets DROP COLUMN content_mac;

-- Organization encryption of Channels message bodies (DNO-1658). Until the
-- Channels code seals bodies, it writes and reads only the plaintext column.
ALTER TABLE channels_messages ALTER COLUMN body SET NOT NULL;
ALTER TABLE channels_messages DROP COLUMN body_org_encrypted;
