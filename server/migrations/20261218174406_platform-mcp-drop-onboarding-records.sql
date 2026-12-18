-- Modify "platform_mcp_feedback" table
-- atlas:nolint DS103 BC104
ALTER TABLE "platform_mcp_feedback" DROP COLUMN "workflow_id";
-- Drop "platform_mcp_onboarding_milestones" table
-- atlas:nolint DS102 BC103
DROP TABLE "platform_mcp_onboarding_milestones";
-- Drop "platform_mcp_selected_use_evidence" table
-- atlas:nolint DS102 BC103
DROP TABLE "platform_mcp_selected_use_evidence";
-- Drop "platform_mcp_distributions" table
-- atlas:nolint DS102 BC103
DROP TABLE "platform_mcp_distributions";
-- Drop "platform_mcp_onboarding_workflows" table
-- atlas:nolint DS102 BC103
DROP TABLE "platform_mcp_onboarding_workflows";
