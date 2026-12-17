-- atlas:txmode none

-- Create index "assistant_thread_events_dashboard_request_idx" to table: "assistant_thread_events"
CREATE INDEX CONCURRENTLY "assistant_thread_events_dashboard_request_idx" ON "assistant_thread_events" ("project_id", "assistant_id", (md5((source_payload_json ->> 'user_id'::text))), (md5((source_payload_json ->> 'idempotency_key'::text))), "created_at", "id") WHERE (((source_payload_json ->> 'user_id'::text) IS NOT NULL) AND ((source_payload_json ->> 'idempotency_key'::text) IS NOT NULL));
-- Modify "trigger_instances" table
ALTER TABLE "trigger_instances" ADD COLUMN "suspension_cleanup_completed_at" timestamptz NULL;
-- Create index "trigger_instances_pending_suspension_cleanup_idx" to table: "trigger_instances"
CREATE INDEX CONCURRENTLY "trigger_instances_pending_suspension_cleanup_idx" ON "trigger_instances" ("organization_id", "id") WHERE ((suspension_cleanup_completed_at IS NULL) AND ((status = 'suspended'::text) OR (deleted IS TRUE) OR ((definition_slug = 'wake'::text) AND (status = 'cancelled'::text))) AND (definition_slug = ANY (ARRAY['cron'::text, 'wake'::text])));
-- Set comment to column: "suspension_cleanup_completed_at" on table: "trigger_instances"
COMMENT ON COLUMN "trigger_instances"."suspension_cleanup_completed_at" IS '@access: confidential';
