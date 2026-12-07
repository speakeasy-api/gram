-- atlas:txmode none

-- Create index "security_audit_logs_org_subject_action_project_seq_idx" to table: "security_audit_logs"
CREATE INDEX CONCURRENTLY "security_audit_logs_org_subject_action_project_seq_idx" ON "security_audit_logs" ("organization_id", "subject_type", "subject_id", "action", "project_id", "seq" DESC);
