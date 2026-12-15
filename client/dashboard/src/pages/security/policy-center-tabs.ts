import type { PageTab } from "@/components/page-templates";

// Suppressed findings used to be a third tab here; they now live in the
// Watchdog page's Suppressed section. `tab` is parsed as a string literal
// union, so a stale `?tab=dismissed` link falls back to "policies" rather
// than rendering an empty page.
export const POLICY_CENTER_TABS = [
  "policies",
  "detection-rules",
  "shadow-ai-targets",
  "tool-approvals",
  "exclusions",
  "quarantines",
] as const;

export type PolicyCenterTab = (typeof POLICY_CENTER_TABS)[number];

const TAB_LABEL: Record<PolicyCenterTab, string> = {
  policies: "Policies",
  "detection-rules": "Detection Rules",
  "shadow-ai-targets": "Shadow AI targets",
  "tool-approvals": "Tool approvals",
  exclusions: "Exclusion Rules",
  quarantines: "Quarantines",
};

export function policyCenterTabLabel(tab: PolicyCenterTab): string {
  return TAB_LABEL[tab];
}

/** The MCP approvals tab moved to the MCP tab of Shadow AI. Slack, block
 *  messages and bookmarks still carry its `?tab=` value. */
export function movedToShadowMCP(tab: string | null): boolean {
  return tab === "mcp-approvals";
}

/** The query string that selects a tab, for links that land on one from
 *  elsewhere: append it to the Guardrails href. */
export function policyCenterTabSearch(tab: PolicyCenterTab): string {
  return `?tab=${tab}`;
}

type PolicyCenterFlags = {
  toolApprovals?: boolean;
  /** Calls waiting for approval, shown on the Tool approvals tab so an
   *  approver sees them from any tab. "100+" when there are more. */
  pendingApprovals?: number | string;
};

function visibleTabs({
  toolApprovals = false,
}: PolicyCenterFlags): PolicyCenterTab[] {
  return POLICY_CENTER_TABS.filter(
    (tab) => toolApprovals || tab !== "tool-approvals",
  );
}

/** The tabs to show. Tool approvals is behind its rollout flag. */
export function policyCenterTabs(flags: PolicyCenterFlags = {}): PageTab[] {
  return visibleTabs(flags).map((tab) => ({
    value: tab,
    label:
      tab === "tool-approvals" && flags.pendingApprovals
        ? `${TAB_LABEL[tab]} (${flags.pendingApprovals})`
        : TAB_LABEL[tab],
    href: policyCenterTabSearch(tab),
  }));
}

/** The tab a link lands on: one that is hidden, such as Tool approvals with
 *  its flag off, falls back to "policies" rather than an empty page. */
export function resolvePolicyCenterTab(
  requested: PolicyCenterTab,
  flags: PolicyCenterFlags = {},
): PolicyCenterTab {
  return visibleTabs(flags).includes(requested) ? requested : "policies";
}
