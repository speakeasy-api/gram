-- atlas:txmode none

-- Create index "remote_sessions_subject_client_deleted_at_idx" to table: "remote_sessions"
CREATE INDEX CONCURRENTLY "remote_sessions_subject_client_deleted_at_idx" ON "remote_sessions" ("subject_urn", "remote_session_client_id", "deleted_at" DESC) WHERE (deleted IS TRUE);
