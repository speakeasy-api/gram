-- atlas:txmode none

-- Create index "remote_sessions_refresh_keepalive_due_v3_idx" to table: "remote_sessions"
CREATE INDEX CONCURRENTLY "remote_sessions_refresh_keepalive_due_v3_idx" ON "remote_sessions" ("updated_at", "id") WHERE ((deleted IS FALSE) AND ((refresh_token_encrypted IS NOT NULL) OR (refresh_token_org_encrypted IS NOT NULL)));
