-- reverse: drop "otel_traces" table
CREATE TABLE `gram`.`otel_traces` (
  `organization_id` String COMMENT 'Organization the span belongs to, from the provenance stamped at the ingest edge.
@access: confidential' CODEC(ZSTD(1)),
  `project_id` String COMMENT 'Project the span was ingested under, from the provenance stamped at the ingest edge.
@access: confidential' CODEC(ZSTD(1)),
  `time_unix_nano` Int64 COMMENT 'Span start time as Unix time (ns). Validated non-zero at the ingest edge.
@access: confidential' CODEC(Delta(8), ZSTD(1)),
  `timestamp` DateTime64(9) DEFAULT fromUnixTimestamp64Nano(time_unix_nano) COMMENT 'Human-readable timestamp derived from time_unix_nano.
@access: confidential',
  `duration_nano` Int64 COMMENT 'Span duration in nanoseconds (end time minus start time).
@access: confidential',
  `source` LowCardinality(String) COMMENT 'Canonicalized producer surface derived from resource service.name at write time (e.g. claude-code, litellm). unknown when the resource carries no service.name.
@access: confidential',
  `trace_id` String COMMENT 'Hex-encoded W3C trace id (32 chars).
@access: confidential' CODEC(ZSTD(1)),
  `span_id` String COMMENT 'Hex-encoded span id (16 chars).
@access: confidential' CODEC(ZSTD(1)),
  `parent_span_id` String COMMENT 'Hex-encoded parent span id. Empty for root spans.
@access: confidential' CODEC(ZSTD(1)),
  `span_name` String COMMENT 'Span name.
@access: opaque-confidential' CODEC(ZSTD(1)),
  `span_kind` LowCardinality(String) COMMENT 'OTLP span kind: unspecified | internal | server | client | producer | consumer.
@access: confidential',
  `status_code` LowCardinality(String) COMMENT 'OTLP status code: unspecified | ok | error.
@access: confidential',
  `status_message` String COMMENT 'Status message, set only when status_code is error.
@access: opaque-restricted' CODEC(ZSTD(1)),
  `trace_state` String COMMENT 'W3C tracestate header value. Empty when not reported.
@access: opaque-restricted' CODEC(ZSTD(1)),
  `span_attributes` JSON COMMENT 'Span attributes, including Speakeasy enrichments applied by the transform pipeline.
@access: opaque-restricted' CODEC(ZSTD(1)),
  `resource_attributes` JSON COMMENT 'Attributes of the resource that produced the span.
@access: opaque-restricted' CODEC(ZSTD(1)),
  `resource_schema_url` String COMMENT 'Schema URL of the resource. Empty when not reported.
@access: opaque-restricted' CODEC(ZSTD(1)),
  `scope_name` LowCardinality(String) COMMENT 'Instrumentation scope name. The transform pipeline rewrites this to com.speakeasy.ai.logging and keeps the producer scope in span_attributes under speakeasy.original_instrumentation_scope.name.
@access: confidential',
  `scope_version` String COMMENT 'Instrumentation scope version. Empty when not reported.
@access: confidential' CODEC(ZSTD(1)),
  `scope_attributes` JSON COMMENT 'Instrumentation scope attributes.
@access: opaque-restricted' CODEC(ZSTD(1)),
  INDEX `idx_otel_traces_source` ((source)) TYPE set(0) GRANULARITY 4,
  INDEX `idx_otel_traces_span_name` ((span_name)) TYPE bloom_filter(0.01),
  INDEX `idx_otel_traces_trace_id` ((trace_id)) TYPE bloom_filter(0.01)
) ENGINE = MergeTree
PRIMARY KEY (`organization_id`, `time_unix_nano`) ORDER BY (`organization_id`, `time_unix_nano`) PARTITION BY (toYYYYMMDD(fromUnixTimestamp64Nano(time_unix_nano))) TTL fromUnixTimestamp64Nano(time_unix_nano) + toIntervalDay(90) SETTINGS index_granularity = 8192 COMMENT 'Normalized OTel spans teed off the gram.otel.v1.Span topic after transform/enrichment, powering the org-scoped Event Feed. Ingestion is at-least-once, so Pub/Sub redelivery can produce duplicate rows and readers must tolerate them.';
