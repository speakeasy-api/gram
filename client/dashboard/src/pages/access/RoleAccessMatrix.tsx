import { Badge } from "@/components/ui/Badge";
import { Skeleton } from "@/components/ui/Skeleton";
import {
  PageTabsList,
  PageTabsTrigger,
  Tabs,
  TabsContent,
} from "@/components/ui/Tabs";
import { Text } from "@/components/ui/Text";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { ScopeDefinition } from "@gram/client/models/components/scopedefinition.js";
import { AlertTriangle } from "lucide-react";
import { useMemo, useState, type JSX, type ReactNode } from "react";

import { CredentialAccessTable } from "./CredentialAccessTable";
import { McpAccessSection, type McpCredentialsState } from "./McpAccessSection";
import { ExclusionsSection } from "./RoleDenies";
import {
  mcpRowViews,
  platformAreas,
  roleDenies,
  viewOnlyRows,
} from "./roleMatrixModel";
import {
  type Grants,
  type PermissionHolder,
  type ProjectRef,
} from "./roleMatrixParts";
import { RolePlatformRows } from "./RolePlatformRows";
import {
  countActivePlatformPermissions,
  mcpAccessSummary,
} from "./roleReadbackModel";
import type { OrgMcpServers } from "./useOrgMcpServers";

export interface CredentialsSectionProps extends McpCredentialsState {
  sectionId?: string;
  clientsError: boolean;
  onRetry: () => void;
  disabled?: boolean;
}

function TabHeader({
  summary,
  description,
  badge,
}: {
  summary: string;
  description: string;
  badge?: ReactNode;
}): JSX.Element {
  return (
    <div className="flex flex-col gap-1">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="font-medium">{summary}</span>
        {badge}
      </div>
      <Text muted small>
        {description}
      </Text>
    </div>
  );
}

/**
 * The permission tabs of the role (or API key) editor: Platform access, MCP
 * access, Credentials, and (for roles) Exclusions, under a sticky tab bar.
 */
export function RoleAccessMatrix({
  grants,
  onChange,
  scopes,
  projects,
  inventory,
  loading,
  markAgentIneligible,
  memberCount = 0,
  activeTab: controlledTab,
  onActiveTabChange,
  onEditRule,
  credentials,
  assignedTab,
  holder = "role",
  showExclusions = true,
}: {
  grants: Grants;
  onChange: (change: (prev: Grants) => Grants) => void;
  scopes: ScopeDefinition[];
  projects: ProjectRef[];
  inventory: OrgMcpServers;
  /** An existing role's grants are still loading. */
  loading: boolean;
  /** Mark permissions agents cannot hold, once the role has an agent. */
  markAgentIneligible: boolean;
  /** How many members hold the role, for the exclusion acknowledgement. */
  memberCount?: number;
  /** Controlled active tab. */
  activeTab?: string;
  onActiveTabChange?: (tab: string) => void;
  /** Narrow one rule of a platform permission to particular projects. */
  onEditRule: (scope: Scope, ruleIndex: number) => void;
  /** Outbound credentials state shared between MCP server panels and the Credentials tab. */
  credentials?: CredentialsSectionProps;
  /** Optional 5th tab ("Assigned to") for People / Directory mappings and Agents. Omitted for API keys and hideAssignments. */
  assignedTab?: { count: string; content: ReactNode };
  /** Who holds these permissions (role or API key). */
  holder?: PermissionHolder;
  /** Show the Exclusions tab (roles have exclusions; API keys will not). */
  showExclusions?: boolean;
}): JSX.Element {
  const [uncontrolledTab, setUncontrolledTab] = useState("platform");
  const activeTab = controlledTab ?? uncontrolledTab;
  const setActiveTab = (next: string) => {
    if (onActiveTabChange) onActiveTabChange(next);
    else setUncontrolledTab(next);
  };

  const areas = useMemo(() => platformAreas(scopes), [scopes]);
  const rowViews = useMemo(
    () => mcpRowViews(inventory.groups, projects),
    [inventory.groups, projects],
  );
  const viewOnly = useMemo(() => viewOnlyRows(rowViews), [rowViews]);
  const denies = useMemo(
    () =>
      roleDenies(
        grants,
        inventory.settled ? rowViews.map((view) => view.row) : null,
        areas,
        viewOnly,
      ),
    [grants, inventory.settled, rowViews, areas, viewOnly],
  );

  const platformCount = useMemo(
    () => countActivePlatformPermissions(grants, areas),
    [grants, areas],
  );

  const mcpSummary = useMemo(
    () => mcpAccessSummary(grants, rowViews, credentials),
    [grants, rowViews, credentials],
  );

  const hasPendingMcpDenies = useMemo(() => {
    if (inventory.settled) return false;
    return ["mcp:connect", "mcp:read", "mcp:write"].some((scope) =>
      (grants[scope]?.rules ?? []).some((rule) => rule.effect === "deny"),
    );
  }, [grants, inventory.settled]);

  if (loading) {
    return (
      <Skeleton>
        <div className="h-64 w-full" />
      </Skeleton>
    );
  }

  const ruleCount = credentials?.rules.length ?? 0;
  const credentialsSummary =
    ruleCount === 0
      ? "No credential rules"
      : ruleCount === 1
        ? "1 credential rule"
        : `${ruleCount} credential rules`;
  const platformSummary =
    platformCount === 0
      ? "No platform permissions"
      : platformCount === 1
        ? "1 platform permission"
        : `${platformCount} platform permissions`;
  const mcpSummaryText = !inventory.settled
    ? inventory.isError
      ? "Servers unavailable"
      : "Loading servers…"
    : mcpSummary.totalServerCount === 0
      ? "No servers yet"
      : `${mcpSummary.reachableCount} of ${mcpSummary.totalServerCount} ${mcpSummary.totalServerCount === 1 ? "server" : "servers"} reachable`;
  const exclusionsSummary =
    hasPendingMcpDenies && denies.length === 0
      ? inventory.isError
        ? "MCP exclusions unavailable"
        : "Loading exclusions…"
      : denies.length === 0
        ? "No exclusions"
        : denies.length === 1
          ? "1 exclusion"
          : `${denies.length} exclusions`;

  return (
    <Tabs value={activeTab} onValueChange={setActiveTab} className="gap-0">
      <div className="border-border bg-card sticky top-0 z-20 flex flex-wrap items-center gap-3 border-b">
        <div className="min-w-0 flex-1 overflow-x-auto">
          <PageTabsList>
            <PageTabsTrigger value="platform">Platform access</PageTabsTrigger>
            <PageTabsTrigger value="mcp">
              <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                <span>MCP access</span>
                {mcpSummary.cantSignInCount > 0 && (
                  <AlertTriangle
                    aria-label="Needs attention"
                    className="text-warning size-3.5 shrink-0"
                  />
                )}
              </span>
            </PageTabsTrigger>
            {credentials && (
              <PageTabsTrigger value="credentials">Credentials</PageTabsTrigger>
            )}
            {showExclusions && (
              <PageTabsTrigger value="exclusions">Exclusions</PageTabsTrigger>
            )}
            {assignedTab && (
              <PageTabsTrigger value="assigned">Assigned to</PageTabsTrigger>
            )}
          </PageTabsList>
        </div>
      </div>

      <TabsContent value="platform" className="flex flex-col gap-10 pt-8">
        <TabHeader
          summary={platformSummary}
          description={
            holder === "key"
              ? "What the key can see or change across the product. Manage includes View."
              : "What the role can see or change across the product. Manage includes View."
          }
        />
        <RolePlatformRows
          grants={grants}
          onChange={onChange}
          areas={areas}
          projects={projects}
          markAgentIneligible={markAgentIneligible}
          onEditRule={onEditRule}
        />
      </TabsContent>

      <TabsContent value="mcp" className="flex flex-col gap-6 pt-8">
        <TabHeader
          summary={mcpSummaryText}
          badge={
            mcpSummary.cantSignInCount > 0 ? (
              <Badge variant="warning" size="sm">
                <Badge.LeftIcon>
                  <AlertTriangle aria-hidden="true" />
                </Badge.LeftIcon>
                <Badge.Text>
                  {mcpSummary.cantSignInCount} can&apos;t sign in
                </Badge.Text>
              </Badge>
            ) : undefined
          }
          description={
            holder === "key"
              ? "Which servers and gateways the key can connect to, see or manage."
              : "Which servers and gateways the role can connect to, see or manage."
          }
        />
        <McpAccessSection
          bare
          grants={grants}
          onChange={onChange}
          scopes={scopes}
          projects={projects}
          inventory={inventory}
          rowViews={rowViews}
          credentials={credentials}
          holder={holder}
        />
      </TabsContent>

      {credentials && (
        <TabsContent value="credentials" className="flex flex-col gap-6 pt-8">
          <TabHeader
            summary={credentialsSummary}
            description={
              holder === "key"
                ? "Which outbound credentials the key may sign in with, by kind or one by one."
                : "Which outbound credentials the role may sign in with, by kind or one by one."
            }
          />
          <div id={credentials.sectionId}>
            <CredentialAccessTable
              bare
              holder="role"
              rules={credentials.rules}
              onChange={credentials.onChange}
              clients={credentials.clients}
              clientsError={credentials.clientsError}
              onRetry={credentials.onRetry}
              projects={projects}
              disabled={credentials.disabled}
            />
          </div>
        </TabsContent>
      )}

      {showExclusions && (
        <TabsContent value="exclusions" className="flex flex-col gap-6 pt-8">
          <TabHeader
            summary={exclusionsSummary}
            description="Standing refusals that win over every grant. Rarely needed."
          />
          <ExclusionsSection
            bare
            denies={denies}
            rowViews={rowViews}
            areas={areas}
            projects={projects}
            inventory={inventory}
            hasPendingMcpDenies={hasPendingMcpDenies}
            memberCount={memberCount}
            onChange={onChange}
          />
        </TabsContent>
      )}

      {assignedTab && (
        <TabsContent value="assigned" className="flex flex-col gap-6 pt-8">
          <TabHeader
            summary={assignedTab.count}
            description="People and agents that hold this role."
          />
          {assignedTab.content}
        </TabsContent>
      )}
    </Tabs>
  );
}
