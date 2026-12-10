-- atlas:txmode none

-- Create index "channels_messages_plaintext_body_idx" to table: "channels_messages"
CREATE INDEX CONCURRENTLY "channels_messages_plaintext_body_idx" ON "channels_messages" ("organization_id", "project_id", "id") WHERE (body IS NOT NULL);
