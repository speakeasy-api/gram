-- Modify "risk_results" table
-- atlas:nolint DS103 BC104
ALTER TABLE "risk_results" DROP COLUMN "match", DROP COLUMN "spans";
