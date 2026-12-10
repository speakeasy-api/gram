-- atlas:nolint destructive

-- Drops otel_traces, an Event Feed table (DNO-1655, DNO-1656). It stored OTel
-- content in plaintext. Nothing reads or writes it any more. Each table
-- drops in its own migration, so a rejected drop leaves no partly applied
-- file and can be retried on its own.
-- Drop "otel_traces" table
DROP TABLE `gram`.`otel_traces`;
