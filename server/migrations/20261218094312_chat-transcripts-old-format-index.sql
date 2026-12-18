-- atlas:txmode none

-- Create index "chat_message_transcripts_project_id_source_hash_idx" to table: "chat_message_transcripts"
CREATE INDEX CONCURRENTLY "chat_message_transcripts_project_id_source_hash_idx" ON "chat_message_transcripts" ("project_id") WHERE (source_hash IS NOT NULL);
