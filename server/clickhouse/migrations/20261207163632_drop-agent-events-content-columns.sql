-- atlas:nolint destructive

-- Drops the agent_events conversation-content columns (DNO-1654). Nothing
-- reads them, and the writer stopped filling them in an earlier release.
-- Apply only after that writer is deployed, or its inserts fail.
ALTER TABLE `gram`.`agent_events`
  DROP COLUMN `text`,
  DROP COLUMN `outcome_message`,
  DROP COLUMN `input_content`,
  DROP COLUMN `output_content`,
  DROP COLUMN `attributes`;
