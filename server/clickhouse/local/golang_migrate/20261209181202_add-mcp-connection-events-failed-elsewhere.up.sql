ALTER TABLE `gram`.`mcp_connection_events` ADD COLUMN `failed_elsewhere` LowCardinality(String) COMMENT 'Where a failure happened when it was not at the provider host the row names: speakeasy, server or unknown. Empty when not marked, which includes every row written before this column.
@access: confidential';
