import { InsightsConfig } from "@/components/insights-dock";
import { INSIGHTS_SUGGESTIONS } from "@/lib/insights-suggestions";
import { shadowAITargetsInsightsContext } from "@/pages/security/shadow-ai-targets-insights";
import { useAiScanTargets } from "@gram/client/react-query/aiScanTargets.js";
import { useHideInsightsDock } from "@/components/insights-context";
import { TabbedPage } from "@/components/page-templates";
import { ShadowMCPPolicySummary } from "@/components/shadow-mcp/ShadowMCPPolicySummary";
import { AiScanTargetsSection } from "@/pages/device-agent/ai-scan-targets";
import { useOrganization } from "@/contexts/Auth";
import { orgAdminReadScope } from "@/lib/demo";
import { MCPApprovalsTab } from "@/pages/security/MCPApprovalsTab";
import { AIDetectionsTab } from "@/pages/shadow-ai/AIDetectionsTab";
import { useSearchParams } from "react-router";

// Keep the existing route and default MCP view for bookmarks and approval links.
// Demo admins may read the inventory; mutations retain their org-admin gates.
export default function ShadowMCP(): JSX.Element {
  const organization = useOrganization();
  const [search] = useSearchParams();
  const requested = search.get("tab");
  const activeTab =
    requested === "ai" || requested === "targets" ? requested : "mcp";

  return (
    <TabbedPage
      scope={orgAdminReadScope(organization.slug)}
      title="Shadow AI"
      description="Review detected MCP servers and AI tools, and configure what device agents scan for."
      activeTab={activeTab}
      tabs={[
        { value: "mcp", label: "Shadow MCP", href: "?tab=mcp" },
        { value: "ai", label: "AI Detections", href: "?tab=ai" },
        { value: "targets", label: "Scan Targets", href: "?tab=targets" },
      ]}
    >
      {activeTab !== "targets" && <HideInsightsDock />}
      {activeTab === "mcp" && (
        <div className="flex min-h-0 flex-1 flex-col gap-4">
          <ShadowMCPPolicySummary />
          <MCPApprovalsTab />
        </div>
      )}
      {activeTab === "ai" && <AIDetectionsTab />}
      {activeTab === "targets" && (
        <>
          <ShadowAITargetsInsights />
          <AiScanTargetsSection title="Shadow AI targets" />
        </>
      )}
    </TabbedPage>
  );
}

function HideInsightsDock() {
  useHideInsightsDock();
  return null;
}

function ShadowAITargetsInsights() {
  const list = useAiScanTargets(undefined, undefined, { throwOnError: false });
  if (!list.data) return null;
  return (
    <InsightsConfig
      contextInfo={shadowAITargetsInsightsContext(list.data)}
      suggestions={INSIGHTS_SUGGESTIONS["shadow-ai-targets"]}
      title="Shadow AI target insights"
      subtitle="Ask what the library covers and what shadow MCP activity looks like. Match content is redacted before it reaches the assistant."
    />
  );
}
