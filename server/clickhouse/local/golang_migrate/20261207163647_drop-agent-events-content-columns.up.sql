ALTER TABLE `gram`.`agent_events`
  DROP COLUMN `text`,
  DROP COLUMN `outcome_message`,
  DROP COLUMN `input_content`,
  DROP COLUMN `output_content`,
  DROP COLUMN `attributes`;
