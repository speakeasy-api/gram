-- atlas:txmode none

-- Drop index "user_session_issuers_project_default_key" from table: "user_session_issuers"
DROP INDEX CONCURRENTLY "user_session_issuers_project_default_key";
-- Modify "user_session_issuers" table
-- atlas:nolint DS103 BC104
ALTER TABLE "user_session_issuers" DROP CONSTRAINT "user_session_issuers_classification_check", DROP COLUMN "classification";
