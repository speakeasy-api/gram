import { useHideInsightsDock } from "@/components/insights-context";
import { ResourceListPage } from "@/components/page-templates";
import { ShadowMCPPolicySummary } from "@/components/shadow-mcp/ShadowMCPPolicySummary";
import { useOrganization } from "@/contexts/Auth";
import { orgAdminReadScope } from "@/lib/demo";
import { MCPApprovalsTab } from "@/pages/security/MCPApprovalsTab";

/**
 * Shadow MCP: every MCP server the project's agents used or asked for, and
 * which of them may connect. It sits beside Guardrails rather than inside
 * it: Guardrails holds the policies that scan agent sessions for risk, while
 * this page is an inventory the admin decides on row by row.
 *
 * The policy summary at the top states the one setting the page needs:
 * whether a server nobody decided on is allowed or blocked by default, with
 * an "Edit policy" action that reviews which servers a change affects.
 * Allowed is built in and needs no policy; there is no Shadow MCP policy to
 * set up in Guardrails.
 *
 * The inventory reads require org:admin, or org:demo_admin_read in the
 * read-only demo, so the page is gated there. Every
 * decision requires org:admin, and its controls stay disabled without it.
 *
 * The Project Assistant dock stays off here: it cannot read the inventory or
 * its requests, so it could only answer around the page's one job.
 */
export default function ShadowMCP(): JSX.Element {
  useHideInsightsDock();
  const organization = useOrganization();
  return (
    <ResourceListPage
      scope={orgAdminReadScope(organization.slug)}
      title="Shadow MCP"
      description="Decide which MCP servers your team's agents may connect to."
      hideToolbar
    >
      <div className="flex min-h-0 flex-1 flex-col gap-4">
        <ShadowMCPPolicySummary />
        <MCPApprovalsTab />
      </div>
    </ResourceListPage>
  );
}
