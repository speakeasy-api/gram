ALTER TABLE `gram`.`agent_events`
  ADD COLUMN `attributes` JSON COMMENT 'Record attributes verbatim, including Speakeasy enrichments. Anything not typed above survives here.
@access: opaque-restricted' CODEC(ZSTD(1)),
  ADD COLUMN `output_content` String COMMENT 'Deprecated with no replacement, decided 2026-10-07: text carries the words and attributes carries the structure. Nothing reads it, and the writer stops filling it once the column enrichers land. Was the normalized output message JSON.
@access: opaque-restricted' CODEC(ZSTD(1)),
  ADD COLUMN `input_content` String COMMENT 'Deprecated with no replacement, decided 2026-10-07: text carries the words and attributes carries the structure. Nothing reads it, and the writer stops filling it once the column enrichers land. Was the normalized input message JSON.
@access: opaque-restricted' CODEC(ZSTD(1)),
  ADD COLUMN `outcome_message` String COMMENT 'Producer-stated message accompanying an error outcome. Empty otherwise.
@access: opaque-restricted' CODEC(ZSTD(1)),
  ADD COLUMN `text` String COMMENT 'The record in words. Empty where the producer put everything in attributes, in which case raw_event_name is the readable headline.
@access: opaque-restricted' CODEC(ZSTD(1));
