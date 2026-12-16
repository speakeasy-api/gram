import { Alert } from "@/components/ui/Alert";
import { Badge } from "@/components/ui/Badge";
import { Button } from "@/components/ui/Button";
import { Checkbox } from "@/components/ui/Checkbox";
import { SearchBar } from "@/components/ui/SearchBar";
import { SegmentedControl } from "@/components/ui/SegmentedControl";
import { Skeleton } from "@/components/ui/Skeleton";
import { Switch } from "@/components/ui/Switch";
import { Text } from "@/components/ui/Text";
import { SimpleTooltip } from "@/components/ui/Tooltip";
import { clientTypeLabel } from "@/lib/auth-clients";
import { cn } from "@/lib/utils";
import type { ScopeDefinition } from "@gram/client/models/components/scopedefinition.js";
import type { Disposition } from "@gram/client/models/components/selector.js";
import { useMetaMcpMembers } from "@gram/client/react-query/metaMcpMembers.js";
import {
  AlertTriangle,
  Ban,
  Check,
  ChevronRight,
  Globe,
  Info,
  MoreHorizontal,
  Network,
  Server,
  X,
} from "lucide-react";
import { Fragment, useMemo, useState, type JSX } from "react";

import {
  allowCredentialInProject,
  allowCredentialRow,
  credentialAccessSource,
  credentialUsable,
  revokeCredentialInProject,
  revokeCredentialRow,
  serverCredentials,
  type CredentialRef,
  type CredentialRule,
} from "./credentialAccessModel";
import {
  DISPOSITIONS,
  dispositionCopy,
  fuzzyMatch,
  indexServers,
  toggleDisposition,
  toolDisposition,
  toolLimitReaches,
  type ServerWithProject,
  type ToolLimit,
} from "./mcpAccessModel";
import {
  excludeMcpRow,
  LEVEL_LABEL,
  LEVELS,
  type Level,
  limitMcpUse,
  type McpRow,
  type McpRowView,
  mcpAllows,
  mcpBlockedDispositions,
  mcpBlockedTools,
  mcpBlocks,
  mcpLevelDescription,
  mcpLevelIncludes,
  mcpRowDenied,
  mcpRowKey,
  mcpToolLimit,
  type OtherMcpRule,
  otherMcpRules,
  parentRow,
  removeOtherMcpRule,
  setMcpAllow,
  setMcpToolLimit,
  viewOnlyRows,
} from "./roleMatrixModel";
import {
  Cell,
  type CellState,
  DeniedBadge,
  FoldingSection,
  LegendCell,
  type Grants,
  type PermissionHolder,
  type ProjectRef,
} from "./roleMatrixParts";
import type { OrgMcpServers } from "./useOrgMcpServers";
import { useServerTools } from "./useServerTools";

/**
 * How many projects the grid lists before the rest fold behind a "more"
 * row, so a long list stays scannable.
 */
const PROJECT_CLIP = 10;
const TOOL_SEARCH_THRESHOLD = 16;

// Eyebrow carries its own colour; a text colour beside it would merge it away.
const TH =
  "text-eyebrow bg-muted sticky top-0 z-10 px-2 py-3 text-center shadow-[inset_0_-1px_0_var(--color-border)]";
const TD = "px-2 py-2 text-center align-middle";
const COLUMN_COUNT = 4;

type McpKindFilter = "all" | "servers" | "gateways";

/** Credentials state passed into MCP Access so server detail panels write directly to it. */
export interface McpCredentialsState {
  rules: CredentialRule[];
  /** The organization's credentials, or null while they load. */
  clients: CredentialRef[] | null;
  clientsError?: boolean;
  onRetry?: () => void;
  onChange: (next: CredentialRule[]) => void;
}

type GatewayMemberStatus = "reachable" | "cant-sign-in" | "no-connect";

/** Every physical / grant ID associated with a server row, for credential & gateway lookups. */
function serverLookupIds(view: McpRowView): string[] {
  const ids = new Set<string>();
  if (view.row.kind === "server") ids.add(view.row.serverId);
  if (view.server?.mcpServerId) ids.add(view.server.mcpServerId);
  for (const id of view.server?.mcpServerIds ?? []) ids.add(id);
  return [...ids];
}

/** How a server reaches its tools, for the in-place server detail panel. */
interface ToolAccess {
  connect: "own" | "inherited" | "none";
  from?: string;
  limit: ToolLimit;
}

function rowName(view: McpRowView): string {
  if (view.row.kind === "all") return "all servers";
  return view.server?.gateway ? `${view.name} gateway` : view.name;
}

function searchText(view: McpRowView): string {
  const group = view.server?.gateway ? " Gateway" : "";
  return `${view.name} ${view.detail ?? ""}${group}`;
}

function cellCount(states: CellState[]): number {
  return states.filter((s) => s === "on" || s === "inherited").length;
}

function permissionsLabel(count: number): string {
  if (count === 0) return "No permissions";
  return count === 1 ? "1 permission" : `${count} permissions`;
}

function HeadCell({
  children,
  hint,
  left,
}: {
  children: string;
  hint?: string;
  left?: boolean;
}): JSX.Element {
  return (
    <th scope="col" className={cn(TH, left && "pl-4 text-left")}>
      {hint ? (
        <SimpleTooltip tooltip={hint}>
          <span
            tabIndex={0}
            aria-label={`${children}: ${hint}`}
            className="inline-flex cursor-default items-center gap-1"
          >
            {children}
            <Info aria-hidden="true" className="size-3" />
          </span>
        </SimpleTooltip>
      ) : (
        children
      )}
    </th>
  );
}

/**
 * Which MCP servers and gateways a role or key can connect to, view, or manage.
 * Opening a server reveals its tool scope (by annotation or individual tools)
 * and upstream credential switches; opening a gateway lists the servers it
 * combines and their reachability.
 */
export function McpAccessSection({
  grants,
  onChange,
  scopes,
  projects,
  inventory,
  rowViews,
  credentials,
  holder = "role",
  defaultOpen = false,
  bare = false,
}: {
  grants: Grants;
  onChange: (change: (prev: Grants) => Grants) => void;
  scopes: ScopeDefinition[];
  projects: ProjectRef[];
  inventory: OrgMcpServers;
  rowViews: McpRowView[];
  credentials?: McpCredentialsState;
  holder?: PermissionHolder;
  defaultOpen?: boolean;
  bare?: boolean;
}): JSX.Element {
  const columnHint = (level: Level, base: string) => {
    const included = mcpLevelIncludes(scopes, level)
      .map((other) => LEVEL_LABEL[other])
      .reverse();
    return included.length > 0
      ? `${base} Includes ${included.join(" and ")}.`
      : base;
  };
  const columnHints: Record<Level, string> = {
    use: columnHint(
      "use",
      "Connect to a server and call its tools. Open a server to narrow its tools.",
    ),
    view: columnHint("view", "See settings and tool list."),
    manage: columnHint(
      "manage",
      mcpLevelDescription(scopes, "manage") || "Change, publish and delete.",
    ),
  };

  const [query, setQuery] = useState("");
  const [kindFilter, setKindFilter] = useState<McpKindFilter>("all");
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const [openServers, setOpenServers] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const [openGateways, setOpenGateways] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  /**
   * Rows whose Connect stays ticked with no tool chosen yet. Connect with no
   * tools stores nothing, so the tick would otherwise vanish when switching to
   * Choose before any annotation or tool is picked.
   */
  const [connectNoTools, setConnectNoTools] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const setNoTools = (row: McpRow, on: boolean) =>
    setConnectNoTools((prev) => {
      const key = mcpRowKey(row);
      if (prev.has(key) === on) return prev;
      const next = new Set(prev);
      if (on) next.add(key);
      else next.delete(key);
      return next;
    });

  const toggleIn = (
    set: (update: (prev: ReadonlySet<string>) => ReadonlySet<string>) => void,
    id: string,
  ) =>
    set((prev) => {
      const next = new Set(prev);
      if (!next.delete(id)) next.add(id);
      return next;
    });

  const serverIndex = useMemo(
    () => indexServers(inventory.groups),
    [inventory.groups],
  );
  const projectSlugs = useMemo(
    () => new Map(projects.map((p) => [p.id, p.slug])),
    [projects],
  );

  const [showAllProjects, setShowAllProjects] = useState(false);
  const projectIds = useMemo(
    () =>
      rowViews.flatMap((view) =>
        view.row.kind === "project" ? [view.row.projectId] : [],
      ),
    [rowViews],
  );

  const viewByKey = useMemo(
    () => new Map(rowViews.map((view) => [mcpRowKey(view.row), view])),
    [rowViews],
  );

  const ancestors = (row: McpRow): McpRowView[] => {
    const result: McpRowView[] = [];
    for (let up = parentRow(row); up; up = parentRow(up)) {
      const view = viewByKey.get(mcpRowKey(up));
      if (view) result.push(view);
    }
    return result;
  };

  const deniedOn = (view: McpRowView): McpRowView | undefined =>
    [view, ...ancestors(view.row)].find((up) => mcpRowDenied(grants, up.row));

  const connectOnly = (row: McpRow) =>
    connectNoTools.has(mcpRowKey(row)) && !mcpAllows(grants, row, "use");

  const cellState = (
    view: McpRowView,
    level: Level,
  ): {
    state: CellState;
    reason?: string;
    locked?: boolean;
    handedDown?: boolean;
  } => {
    const { row } = view;
    if (mcpBlocks(grants, row, level)) {
      return {
        state: "blocked",
        reason: "Excluded: manage in the Exclusions section below.",
        locked: true,
      };
    }
    const blockedAbove = ancestors(row).find((up) =>
      mcpBlocks(grants, up.row, level),
    );
    const noTools =
      level === "use" &&
      connectNoTools.has(mcpRowKey(row)) &&
      !mcpAllows(grants, row, level);
    if (noTools) {
      return {
        state: "on",
        reason: "No tools chosen yet, so this grants nothing until one is",
      };
    }
    if (mcpAllows(grants, row, level)) {
      return blockedAbove
        ? {
            state: "on",
            reason: `Excluded on ${rowName(blockedAbove)}, so this has no effect`,
          }
        : { state: "on" };
    }
    if (blockedAbove) {
      return {
        state: "inherited-blocked",
        reason: `Excluded on ${rowName(blockedAbove)}`,
      };
    }
    const includes = (other: Level) =>
      other === level || mcpLevelIncludes(scopes, other).includes(level);
    const higher = LEVELS.find(
      (other) =>
        other !== level && includes(other) && mcpAllows(grants, row, other),
    );
    if (higher) {
      return {
        state: "inherited",
        reason: `${LEVEL_LABEL[higher]} includes ${LEVEL_LABEL[level]}`,
      };
    }
    for (const up of ancestors(row)) {
      const from = LEVELS.find(
        (other) => includes(other) && mcpAllows(grants, up.row, other),
      );
      if (from) {
        const alsoCovered = [view, ...ancestors(row)].some((covering) =>
          LEVELS.some(
            (other) =>
              other !== level &&
              includes(other) &&
              mcpAllows(grants, covering.row, other),
          ),
        );
        const handedDown = from === level && !alsoCovered;
        return {
          state: "inherited",
          reason: handedDown
            ? `${LEVEL_LABEL[from]} on ${rowName(up)}. Untick to leave ${rowName(view)} out.`
            : `${LEVEL_LABEL[from]} on ${rowName(up)}`,
          handedDown,
        };
      }
    }
    if (level === "use") {
      const pending = ancestors(row).find((up) => connectOnly(up.row));
      if (pending) {
        return {
          state: "inherited",
          reason: `Connect on ${rowName(pending)}, with no tools chosen yet`,
        };
      }
    }
    return { state: "off" };
  };

  const reaches = (state: CellState) => state === "on" || state === "inherited";

  const toggleCell = (view: McpRowView, level: Level, state: CellState) => {
    if (level === "use") setNoTools(view.row, false);
    onChange((prev) => setMcpAllow(prev, view.row, level, state === "off"));
  };

  const inheritedLimit = (view: McpRowView): ToolLimit => {
    for (const up of ancestors(view.row)) {
      if (mcpAllows(grants, up.row, "use")) {
        return mcpToolLimit(grants, up.row) ?? { kind: "all" };
      }
    }
    return { kind: "all" };
  };

  const toolAccess = (view: McpRowView): ToolAccess => {
    const ancestorWithUse = ancestors(view.row).find((up) =>
      mcpAllows(grants, up.row, "use"),
    );
    const ancLimit = ancestorWithUse ? inheritedLimit(view) : null;
    if (mcpAllows(grants, view.row, "use")) {
      const ownLimit = mcpToolLimit(grants, view.row) ?? { kind: "all" };
      // Grants add up: if a broader row already grants All tools, the
      // effective limit is All tools even when a narrower local rule exists.
      if (ancLimit?.kind === "all" && ownLimit.kind !== "all") {
        return {
          connect: "inherited",
          from: rowName(ancestorWithUse!),
          limit: { kind: "all" },
        };
      }
      return {
        connect: "own",
        limit: ownLimit,
      };
    }
    if (connectNoTools.has(mcpRowKey(view.row))) {
      return { connect: "own", limit: { kind: "tools", tools: [] } };
    }
    if (ancestorWithUse) {
      return {
        connect: "inherited",
        from: rowName(ancestorWithUse),
        limit: ancLimit ?? { kind: "all" },
      };
    }
    const pending = ancestors(view.row).find((up) => connectOnly(up.row));
    return pending
      ? {
          connect: "inherited",
          from: rowName(pending),
          limit: { kind: "tools", tools: [] },
        }
      : { connect: "none", limit: { kind: "all" } };
  };

  const matrixRows = rowViews.map((view) => view.row);
  const rowsWithoutGateways = rowViews
    .filter((view) => !view.server?.gateway)
    .map((view) => view.row);
  const splitRows = (level: Level) =>
    level === "use" ? rowsWithoutGateways : matrixRows;
  const serverRows = rowsWithoutGateways.flatMap((row) =>
    row.kind === "server" ? [row] : [],
  );

  const serverViews = rowViews.filter(
    (view) => view.row.kind === "server" && !view.server?.gateway,
  );
  const connectDeniedOn = (view: McpRowView): McpRowView | undefined =>
    [view, ...ancestors(view.row)].find((up) =>
      mcpBlocks(grants, up.row, "use"),
    );
  const isServerReachable = (view: McpRowView): boolean => {
    if (deniedOn(view) || connectDeniedOn(view)) return false;
    if (!reaches(cellState(view, "use").state)) return false;
    const { limit } = toolAccess(view);
    return !(limit.kind === "tools" && limit.tools.length === 0);
  };

  const serverCantSignIn = (view: McpRowView): boolean => {
    const { row } = view;
    if (
      row.kind !== "server" ||
      view.server?.gateway ||
      !credentials ||
      credentials.clients === null
    ) {
      return false;
    }
    if (!isServerReachable(view)) return false;
    const offered = serverCredentials(
      credentials.clients,
      serverLookupIds(view),
    );
    if (offered.length === 0) return false;
    return !offered.some(
      (client) =>
        credentialUsable(credentials.rules, client, row.projectId) ===
        "allowed",
    );
  };

  const rowHasExclusions = (view: McpRowView): boolean => {
    const chain = [view, ...ancestors(view.row)];
    if (
      chain.some((up) =>
        LEVELS.some((level) => mcpBlocks(grants, up.row, level)),
      )
    ) {
      return true;
    }
    if (view.row.kind === "server" && !view.server?.gateway) {
      if (mcpBlockedTools(grants, view.row).length > 0) return true;
      if (chain.some((up) => mcpBlockedDispositions(grants, up.row).length > 0))
        return true;
    }
    if (view.row.kind === "project") {
      if (chain.some((up) => mcpBlockedDispositions(grants, up.row).length > 0))
        return true;
    }
    return false;
  };

  // Index server reachability & sign-in status by grant id AND every wrapper
  // mcp_servers row id so gateway member rows resolve accurately.
  const memberStatusByServerId = new Map<string, GatewayMemberStatus>();
  for (const view of serverViews) {
    if (view.row.kind !== "server") continue;
    const status: GatewayMemberStatus = !isServerReachable(view)
      ? "no-connect"
      : serverCantSignIn(view)
        ? "cant-sign-in"
        : "reachable";
    for (const id of serverLookupIds(view)) {
      memberStatusByServerId.set(id, status);
    }
  }

  const reachableCount = serverViews.filter(isServerReachable).length;
  const cantSignInCount = serverViews.filter(serverCantSignIn).length;

  const projectChildren = useMemo(() => {
    const map = new Map<string, McpRowView[]>();
    for (const view of rowViews) {
      if (view.row.kind !== "server") continue;
      const list = map.get(view.row.projectId) ?? [];
      list.push(view);
      map.set(view.row.projectId, list);
    }
    return map;
  }, [rowViews]);

  const projectPermCount = (projectView: McpRowView): number => {
    if (projectView.row.kind !== "project") return 0;
    const own = cellCount(
      LEVELS.map((level) => cellState(projectView, level).state),
    );
    const children = projectChildren.get(projectView.row.projectId) ?? [];
    const childTotal = children.reduce((sum, child) => {
      const levels = child.server?.gateway
        ? (["view", "manage"] as const)
        : LEVELS;
      return (
        sum + cellCount(levels.map((level) => cellState(child, level).state))
      );
    }, 0);
    return own + childTotal;
  };

  const clipped = projectIds.length > PROJECT_CLIP;
  const hiddenProjects =
    clipped && !showAllProjects && !query && kindFilter === "all"
      ? projectIds.length - PROJECT_CLIP
      : 0;
  const hiddenWithPermissions =
    hiddenProjects === 0
      ? 0
      : projectIds
          .slice(PROJECT_CLIP)
          .filter((projectId) =>
            rowViews.some(
              (view) =>
                view.row.kind !== "all" &&
                view.row.projectId === projectId &&
                (LEVELS.some(
                  (level) =>
                    mcpAllows(grants, view.row, level) ||
                    mcpBlocks(grants, view.row, level),
                ) ||
                  mcpBlockedTools(grants, view.row).length > 0),
            ),
          ).length;

  const projectsWithChildren = useMemo(() => {
    const ids = new Set<string>();
    for (const view of rowViews) {
      if (view.row.kind !== "server") continue;
      if (kindFilter === "servers" && view.server?.gateway) continue;
      if (kindFilter === "gateways" && !view.server?.gateway) continue;
      ids.add(view.row.projectId);
    }
    return ids;
  }, [rowViews, kindFilter]);

  const visibleRows = useMemo(() => {
    const matchesKind = (view: McpRowView): boolean => {
      if (view.row.kind !== "server") return true;
      if (kindFilter === "servers") return !view.server?.gateway;
      if (kindFilter === "gateways") return !!view.server?.gateway;
      return true;
    };
    const filtering = !!query || kindFilter !== "all";
    if (!filtering) {
      const shown = new Set(
        showAllProjects ? projectIds : projectIds.slice(0, PROJECT_CLIP),
      );
      return rowViews.filter((view) => {
        if (view.row.kind === "all") return true;
        if (view.row.kind === "project") return shown.has(view.row.projectId);
        if (view.row.kind !== "server") return false;
        return (
          shown.has(view.row.projectId) && expanded.has(view.row.projectId)
        );
      });
    }
    const matchingProjects = new Set(
      rowViews
        .filter(
          (view) =>
            view.row.kind === "server" &&
            matchesKind(view) &&
            (!query || fuzzyMatch(query, searchText(view))),
        )
        .map((view) => (view.row as { projectId: string }).projectId),
    );
    return rowViews.filter((view) => {
      if (view.row.kind === "all") return false;
      if (view.row.kind === "project") {
        return matchingProjects.has(view.row.projectId);
      }
      if (!matchesKind(view)) return false;
      if (query) return fuzzyMatch(query, searchText(view));
      return expanded.has(view.row.projectId) || kindFilter === "gateways";
    });
  }, [rowViews, query, kindFilter, expanded, showAllProjects, projectIds]);

  const other = useMemo(
    () =>
      inventory.settled
        ? otherMcpRules(
            grants,
            rowViews.map((view) => view.row),
            viewOnlyRows(rowViews),
          ).filter((rule) => !rule.blocked)
        : [],
    [grants, rowViews, inventory.settled],
  );

  const otherItems: OtherRuleItem[] = other.map((rule) => {
    const { selector: s } = rule;
    const isDisabledServer =
      s.resourceId !== "*" && !!inventory.disabledServerIds?.has(s.resourceId);
    const missingServer =
      s.resourceId !== "*" &&
      !serverIndex.has(s.resourceId) &&
      !isDisabledServer;
    const missingProject =
      !!s.projectId && !projects.some((p) => p.id === s.projectId);
    const orphan = missingServer || missingProject;
    const projectName = s.projectId
      ? projects.find((p) => p.id === s.projectId)?.name
      : undefined;
    const orphanDetail = missingServer
      ? `${LEVEL_LABEL[rule.level]} on a removed server${projectName ? ` in ${projectName}` : ""}`
      : `${LEVEL_LABEL[rule.level]} on a removed project`;
    const text = isDisabledServer
      ? `Allows ${LEVEL_LABEL[rule.level]} on a server with MCP turned off${projectName ? ` in ${projectName}` : ""} (kept as stored)`
      : describeOtherRule(rule, serverIndex, projects);
    return {
      key: rule.key,
      text,
      orphan,
      orphanDetail,
      onRemove: () => onChange((prev) => removeOtherMcpRule(prev, rule)),
    };
  });

  const all = viewByKey.get("all");
  const summary = (
    <>
      {all && mcpRowDenied(grants, all.row) ? (
        <span className="text-destructive">Denied on all servers</span>
      ) : serverViews.length > 0 ? (
        <span>
          {reachableCount} of {serverViews.length}{" "}
          {serverViews.length === 1 ? "server" : "servers"} reachable
        </span>
      ) : null}
      {cantSignInCount > 0 && (
        <Badge variant="warning" size="sm">
          <Badge.LeftIcon>
            <AlertTriangle aria-hidden="true" />
          </Badge.LeftIcon>
          <Badge.Text>{cantSignInCount} can&apos;t sign in</Badge.Text>
        </Badge>
      )}
    </>
  );

  const body = (
    <>
      <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
        <span className="text-muted-foreground flex items-center gap-2 text-sm">
          <LegendCell state="on" />
          Allowed here
        </span>
        <span className="text-muted-foreground flex items-center gap-2 text-sm">
          <LegendCell state="inherited" />
          Inherited from a wider row
        </span>
        <span className="text-muted-foreground flex items-center gap-2 text-sm">
          <Server aria-hidden="true" className="size-4" />
          Server: Connect reaches its tools
        </span>
        <span className="text-muted-foreground flex items-center gap-2 text-sm">
          <Network aria-hidden="true" className="size-4" />
          Gateway: combines servers, no Connect of its own
        </span>
      </div>

      <div className="border-border bg-card border">
        <div className="border-border flex flex-wrap items-center gap-3 border-b px-4 py-3">
          <SearchBar
            value={query}
            onChange={setQuery}
            placeholder="Search servers and gateways"
            className="w-full sm:w-72"
          />
          <SegmentedControl
            ariaLabel="Filter MCP rows"
            value={kindFilter}
            onChange={(value) => setKindFilter(value as McpKindFilter)}
            options={[
              { value: "all", label: "All" },
              { value: "servers", label: "Servers" },
              { value: "gateways", label: "Gateways" },
            ]}
          />
        </div>

        {inventory.isError && (
          <Alert variant="error" className="m-4 text-sm">
            <span className="flex flex-wrap items-center gap-2">
              Could not load this organization&rsquo;s MCP servers.
              <Button variant="tertiary" size="xs" onClick={inventory.refetch}>
                <Button.Text>Retry</Button.Text>
              </Button>
            </span>
          </Alert>
        )}

        <div className="overflow-x-clip">
          <table className="w-full table-fixed border-collapse text-sm">
            <colgroup>
              <col />
              <col className="w-[13%]" />
              <col className="w-[13%]" />
              <col className="w-[13%]" />
            </colgroup>
            <thead>
              <tr>
                <HeadCell left>Projects, servers and gateways</HeadCell>
                <HeadCell hint={columnHints.use}>Connect</HeadCell>
                <HeadCell hint={columnHints.view}>View</HeadCell>
                <HeadCell hint={columnHints.manage}>Manage</HeadCell>
              </tr>
            </thead>
            <tbody className="divide-border divide-y">
              {visibleRows.map((view) => {
                const { row } = view;
                const gateway = !!view.server?.gateway;
                const denied = deniedOn(view);
                const hasExcl = rowHasExclusions(view);

                if (row.kind === "all") {
                  const allPermCount = cellCount(
                    LEVELS.map((level) => cellState(view, level).state),
                  );
                  return (
                    <tr key={mcpRowKey(row)} className="bg-muted/50">
                      <th
                        scope="row"
                        className="py-2.5 pr-2 pl-4 text-left font-normal"
                      >
                        <span className="flex items-start gap-2">
                          <Globe
                            aria-hidden="true"
                            className="mt-0.5 size-4 shrink-0"
                          />
                          <span className="min-w-0">
                            <span className="block font-medium">
                              All servers
                            </span>
                            <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                              <span>
                                Every project, including servers added later ·{" "}
                                {permissionsLabel(allPermCount)}
                              </span>
                              {hasExcl && (
                                <SimpleTooltip tooltip="Has exclusions: see the Exclusions tab">
                                  <Ban
                                    aria-label="Has exclusions"
                                    className="text-destructive size-3 shrink-0"
                                  />
                                </SimpleTooltip>
                              )}
                            </span>
                          </span>
                        </span>
                      </th>
                      {LEVELS.map((level) => {
                        const { state, reason, locked } = cellState(
                          view,
                          level,
                        );
                        return (
                          <td key={level} className={TD}>
                            <Cell
                              state={state}
                              reason={reason}
                              label={`${LEVEL_LABEL[level]} ${rowName(view)}`}
                              onToggle={
                                locked
                                  ? undefined
                                  : () => toggleCell(view, level, state)
                              }
                            />
                          </td>
                        );
                      })}
                    </tr>
                  );
                }

                if (row.kind === "project") {
                  const hasChildren = projectsWithChildren.has(row.projectId);
                  const isOpen =
                    hasChildren &&
                    (!!query ||
                      kindFilter === "gateways" ||
                      expanded.has(row.projectId));
                  const projectLabel = (
                    <span className="min-w-0">
                      <span className="block truncate font-medium">
                        {view.name}
                      </span>
                      <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                        {permissionsLabel(projectPermCount(view))}
                        {hasExcl && (
                          <SimpleTooltip tooltip="Has exclusions: see the Exclusions section">
                            <Ban
                              aria-label="Has exclusions"
                              className="text-destructive size-3 shrink-0"
                            />
                          </SimpleTooltip>
                        )}
                      </span>
                    </span>
                  );
                  return (
                    <tr key={mcpRowKey(row)} className="bg-muted/30">
                      <th
                        scope="row"
                        className="py-2 pr-2 pl-4 text-left font-normal"
                      >
                        {hasChildren ? (
                          <button
                            type="button"
                            disabled={!!query || kindFilter === "gateways"}
                            onClick={
                              !!query || kindFilter === "gateways"
                                ? undefined
                                : () => toggleIn(setExpanded, row.projectId)
                            }
                            aria-expanded={isOpen}
                            className={cn(
                              "-ml-1 flex max-w-full items-start gap-1 text-left",
                              !!query || kindFilter === "gateways"
                                ? "cursor-default"
                                : "cursor-pointer",
                            )}
                          >
                            <ChevronRight
                              aria-hidden="true"
                              className={cn(
                                "mt-0.5 size-4 shrink-0 transition-transform",
                                isOpen && "rotate-90",
                              )}
                            />
                            {projectLabel}
                          </button>
                        ) : (
                          <div className="-ml-1 flex max-w-full items-start gap-1 text-left">
                            <span
                              aria-hidden="true"
                              className="mt-0.5 size-4 shrink-0"
                            />
                            {projectLabel}
                          </div>
                        )}
                      </th>
                      {LEVELS.map((level) => {
                        const { state, reason, locked, handedDown } = cellState(
                          view,
                          level,
                        );
                        return (
                          <td key={level} className={TD}>
                            <Cell
                              state={state}
                              reason={reason}
                              label={`${LEVEL_LABEL[level]} ${rowName(view)}`}
                              narrowable={handedDown}
                              onToggle={
                                locked || (handedDown && !inventory.settled)
                                  ? undefined
                                  : handedDown
                                    ? () =>
                                        onChange((prev) =>
                                          excludeMcpRow(
                                            prev,
                                            row,
                                            level,
                                            splitRows(level),
                                          ),
                                        )
                                    : () => toggleCell(view, level, state)
                              }
                            />
                          </td>
                        );
                      })}
                    </tr>
                  );
                }

                if (row.kind === "server" && gateway) {
                  const isOpen = openGateways.has(row.serverId);
                  const gwCount = cellCount([
                    cellState(view, "view").state,
                    cellState(view, "manage").state,
                  ]);
                  return (
                    <Fragment key={mcpRowKey(row)}>
                      <tr className="bg-sky-50/60 dark:bg-sky-950/20">
                        <th
                          scope="row"
                          className="py-2 pr-2 pl-10 text-left font-normal"
                        >
                          <button
                            type="button"
                            onClick={() =>
                              toggleIn(setOpenGateways, row.serverId)
                            }
                            aria-expanded={isOpen}
                            className="-ml-1 flex max-w-full cursor-pointer items-start gap-1.5 text-left"
                          >
                            <ChevronRight
                              aria-hidden="true"
                              className={cn(
                                "mt-0.5 size-4 shrink-0 transition-transform",
                                isOpen && "rotate-90",
                              )}
                            />
                            <Network
                              aria-hidden="true"
                              className="mt-0.5 size-4 shrink-0 text-sky-700 dark:text-sky-400"
                            />
                            <span className="min-w-0">
                              <span className="flex items-center gap-2">
                                <span className="truncate font-medium">
                                  {view.name}
                                </span>
                                <Badge variant="information" size="sm">
                                  Gateway
                                </Badge>
                              </span>
                              <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                                {permissionsLabel(gwCount)}
                                {hasExcl && (
                                  <SimpleTooltip tooltip="Has exclusions: see the Exclusions section">
                                    <Ban
                                      aria-label="Has exclusions"
                                      className="text-destructive size-3 shrink-0"
                                    />
                                  </SimpleTooltip>
                                )}
                              </span>
                            </span>
                          </button>
                        </th>
                        <td className={TD}>
                          <SimpleTooltip tooltip="A gateway has no Connect of its own. Each call is checked against the server it lands on.">
                            <span
                              tabIndex={0}
                              className="text-muted-foreground cursor-default text-xs"
                            >
                              Per server
                            </span>
                          </SimpleTooltip>
                        </td>
                        {(["view", "manage"] as const).map((level) => {
                          const { state, reason, locked, handedDown } =
                            cellState(view, level);
                          return (
                            <td key={level} className={TD}>
                              <Cell
                                state={state}
                                reason={reason}
                                label={`${LEVEL_LABEL[level]} ${rowName(view)}`}
                                narrowable={handedDown}
                                onToggle={
                                  locked || (handedDown && !inventory.settled)
                                    ? undefined
                                    : handedDown
                                      ? () =>
                                          onChange((prev) =>
                                            excludeMcpRow(
                                              prev,
                                              row,
                                              level,
                                              splitRows(level),
                                            ),
                                          )
                                      : () => toggleCell(view, level, state)
                                }
                              />
                            </td>
                          );
                        })}
                      </tr>
                      {isOpen && (
                        <GatewayDetailPanel
                          gatewayId={row.serverId}
                          projectSlug={projectSlugs.get(row.projectId)}
                          memberStatusByServerId={memberStatusByServerId}
                          disabledServerIds={inventory.disabledServerIds}
                        />
                      )}
                    </Fragment>
                  );
                }

                if (row.kind !== "server") return null;

                const isOpen = openServers.has(row.serverId);
                const entry = serverIndex.get(row.serverId);
                const warnCred = serverCantSignIn(view);
                const srvCount = cellCount(
                  LEVELS.map((level) => cellState(view, level).state),
                );
                return (
                  <Fragment key={mcpRowKey(row)}>
                    <tr>
                      <th
                        scope="row"
                        className="py-2 pr-2 pl-10 text-left font-normal"
                      >
                        <button
                          type="button"
                          onClick={() => toggleIn(setOpenServers, row.serverId)}
                          aria-expanded={isOpen}
                          aria-label={`${isOpen ? "Hide" : "Show"} details for ${view.name}`}
                          className="-ml-1 flex max-w-full cursor-pointer items-start gap-1.5 text-left"
                        >
                          <ChevronRight
                            aria-hidden="true"
                            className={cn(
                              "mt-0.5 size-4 shrink-0 transition-transform",
                              isOpen && "rotate-90",
                            )}
                          />
                          <Server
                            aria-hidden="true"
                            className="text-muted-foreground mt-0.5 size-4 shrink-0"
                          />
                          <span className="min-w-0">
                            <span className="block truncate font-medium">
                              {view.name}
                            </span>
                            <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                              {permissionsLabel(srvCount)}
                              {warnCred && (
                                <SimpleTooltip tooltip="Connects, but no credential is allowed, so sign-in fails">
                                  <AlertTriangle
                                    aria-label="Can't sign in"
                                    className="text-warning size-3 shrink-0"
                                  />
                                </SimpleTooltip>
                              )}
                              {hasExcl && (
                                <SimpleTooltip tooltip="Has exclusions: see the Exclusions section">
                                  <Ban
                                    aria-label="Has exclusions"
                                    className="text-destructive size-3 shrink-0"
                                  />
                                </SimpleTooltip>
                              )}
                            </span>
                          </span>
                        </button>
                      </th>
                      {LEVELS.map((level) => {
                        const { state, reason, locked, handedDown } = cellState(
                          view,
                          level,
                        );
                        return (
                          <td key={level} className={TD}>
                            <Cell
                              state={state}
                              reason={reason}
                              label={`${LEVEL_LABEL[level]} ${rowName(view)}`}
                              narrowable={handedDown}
                              onToggle={
                                locked || (handedDown && !inventory.settled)
                                  ? undefined
                                  : handedDown
                                    ? () =>
                                        onChange((prev) =>
                                          excludeMcpRow(
                                            prev,
                                            row,
                                            level,
                                            splitRows(level),
                                          ),
                                        )
                                    : () => toggleCell(view, level, state)
                              }
                            />
                          </td>
                        );
                      })}
                    </tr>
                    {isOpen && entry && (
                      <ServerDetailPanel
                        view={view}
                        row={row}
                        entry={entry}
                        grants={grants}
                        access={toolAccess(view)}
                        deniedOn={
                          (denied ?? connectDeniedOn(view))
                            ? rowName((denied ?? connectDeniedOn(view))!)
                            : undefined
                        }
                        blockedDispositions={[
                          ...new Set(
                            [view, ...ancestors(row)].flatMap((up) =>
                              mcpBlockedDispositions(grants, up.row),
                            ),
                          ),
                        ]}
                        serverRows={serverRows}
                        inventorySettled={inventory.settled}
                        credentials={credentials}
                        holder={holder}
                        onNoTools={(on) => setNoTools(row, on)}
                        onChange={onChange}
                      />
                    )}
                  </Fragment>
                );
              })}

              {clipped && !query && kindFilter === "all" && (
                <tr>
                  <td colSpan={COLUMN_COUNT} className="px-4 py-2">
                    <button
                      type="button"
                      aria-expanded={showAllProjects}
                      onClick={() => setShowAllProjects((prev) => !prev)}
                      className="text-muted-foreground hover:text-foreground -ml-1 inline-flex cursor-pointer items-center gap-2 text-sm"
                    >
                      <MoreHorizontal aria-hidden="true" className="size-4" />
                      {showAllProjects
                        ? "Show fewer projects"
                        : `Show ${hiddenProjects} more ${
                            hiddenProjects === 1 ? "project" : "projects"
                          }${
                            hiddenWithPermissions > 0
                              ? ` (${hiddenWithPermissions} with permissions)`
                              : ""
                          }`}
                    </button>
                  </td>
                </tr>
              )}
              {!inventory.settled && (
                <tr>
                  <td colSpan={COLUMN_COUNT} className="p-4">
                    <Skeleton>
                      <div className="h-24 w-full" />
                    </Skeleton>
                  </td>
                </tr>
              )}
              {inventory.settled &&
                visibleRows.length === 0 &&
                (query || kindFilter !== "all") && (
                  <tr>
                    <td
                      colSpan={COLUMN_COUNT}
                      className="text-muted-foreground px-4 py-6 text-sm"
                    >
                      {kindFilter === "gateways"
                        ? "No gateways match."
                        : "No servers or gateways match."}
                    </td>
                  </tr>
                )}
              {inventory.settled &&
                inventory.groups.length === 0 &&
                !query &&
                kindFilter === "all" && (
                  <tr>
                    <td
                      colSpan={COLUMN_COUNT}
                      className="text-muted-foreground px-4 py-6 text-sm"
                    >
                      No MCP servers yet. A tick on a project covers servers
                      added to it later.
                    </td>
                  </tr>
                )}
            </tbody>
          </table>
        </div>
      </div>

      {otherItems.length > 0 && <OtherMcpRules items={otherItems} />}

      <Text muted small>
        Grants add up: a tick on a project reaches every server and gateway in
        it, now and later. Exclusions live in their own tab.
      </Text>
    </>
  );

  if (bare) return <>{body}</>;

  return (
    <FoldingSection
      title="MCP Access"
      description={
        holder === "key"
          ? "Which servers and gateways the key can connect to, see or manage. A level on a project reaches everything in it."
          : "Which servers and gateways the role can connect to, see or manage. A level on a project reaches everything in it."
      }
      summary={summary}
      defaultOpen={defaultOpen}
    >
      {body}
    </FoldingSection>
  );
}

/**
 * In-place panel under an open MCP server row: left panel chooses which tools
 * Connect reaches (All tools vs Choose by annotation + individual tools);
 * right panel switches upstream credentials the server offers on or off.
 */
function ServerDetailPanel({
  view,
  row,
  entry,
  grants,
  access,
  deniedOn,
  blockedDispositions,
  serverRows,
  inventorySettled,
  credentials,
  holder,
  onNoTools,
  onChange,
}: {
  view: McpRowView;
  row: McpRow & { kind: "server" };
  entry: ServerWithProject;
  grants: Grants;
  access: ToolAccess;
  deniedOn: string | undefined;
  blockedDispositions: Disposition[];
  serverRows: (McpRow & { kind: "server" })[];
  inventorySettled: boolean;
  credentials?: McpCredentialsState;
  holder: PermissionHolder;
  onNoTools: (on: boolean) => void;
  onChange: (change: (prev: Grants) => Grants) => void;
}): JSX.Element {
  const source = useServerTools(entry);
  const [toolQuery, setToolQuery] = useState("");
  const [choosingWhileOff, setChoosingWhileOff] = useState(false);

  const connectBlocked = !!deniedOn || mcpBlocks(grants, row, "use");
  const mode: "all" | "choose" =
    access.connect === "none"
      ? choosingWhileOff
        ? "choose"
        : "all"
      : access.limit.kind === "all"
        ? "all"
        : "choose";

  const selectedDispositions: Disposition[] =
    access.connect !== "none" && access.limit.kind === "annotations"
      ? access.limit.dispositions
      : [];
  const namedTools: string[] =
    access.connect === "none"
      ? []
      : access.limit.kind === "annotations"
        ? (access.limit.tools ?? [])
        : access.limit.kind === "tools"
          ? access.limit.tools
          : [];
  const blockedTools = useMemo(
    () => new Set(mcpBlockedTools(grants, row)),
    [grants, row],
  );
  const blockedDispSet = useMemo(
    () => new Set(blockedDispositions),
    [blockedDispositions],
  );

  const readyTools = useMemo(
    () =>
      source.status === "ready"
        ? [...source.tools].sort((a, b) => a.name.localeCompare(b.name))
        : [],
    [source],
  );
  const filteredTools = useMemo(
    () =>
      toolQuery
        ? readyTools.filter((tool) => fuzzyMatch(toolQuery, tool.name))
        : readyTools,
    [readyTools, toolQuery],
  );

  const canSplitInherited = access.connect === "own" || inventorySettled;

  const setToolScopeMode = (next: "all" | "choose") => {
    if (connectBlocked || !canSplitInherited) return;
    if (next === "all") {
      setChoosingWhileOff(false);
      onNoTools(false);
      // Skip no-op clicks so an inherited project/org grant is never split.
      if (access.connect !== "none" && access.limit.kind === "all") return;
      // Granting All tools on one server is additive: add the local allow
      // directly without splitting broader inherited rules.
      onChange((prev) => setMcpToolLimit(prev, row, { kind: "all" }));
      return;
    }
    if (access.connect === "none") {
      setChoosingWhileOff(true);
      return;
    }
    if (access.limit.kind === "all") {
      onNoTools(true);
      onChange((prev) =>
        limitMcpUse(prev, row, { kind: "tools", tools: [] }, serverRows),
      );
    }
  };

  const handleToggleAnnotation = (disposition: Disposition) => {
    if (connectBlocked || !canSplitInherited) return;
    const isOn = selectedDispositions.includes(disposition);
    const nextDispositions = toggleDisposition(
      selectedDispositions,
      disposition,
      !isOn,
    );
    // Keep independent named tool selectors intact when an annotation covers
    // them so turning the annotation back off restores them.
    const nextLimit: ToolLimit =
      nextDispositions.length > 0
        ? {
            kind: "annotations",
            dispositions: nextDispositions,
            ...(namedTools.length > 0 ? { tools: namedTools } : {}),
          }
        : { kind: "tools", tools: namedTools };
    setChoosingWhileOff(false);
    onNoTools(nextDispositions.length === 0 && namedTools.length === 0);
    onChange((prev) => limitMcpUse(prev, row, nextLimit, serverRows));
  };

  const handleToggleTool = (toolName: string, checked: boolean) => {
    if (connectBlocked || !canSplitInherited) return;
    const nextNamed = checked
      ? [...new Set([...namedTools, toolName])]
      : namedTools.filter((name) => name !== toolName);
    const nextLimit: ToolLimit =
      selectedDispositions.length > 0
        ? {
            kind: "annotations",
            dispositions: selectedDispositions,
            ...(nextNamed.length > 0 ? { tools: nextNamed } : {}),
          }
        : { kind: "tools", tools: nextNamed };
    setChoosingWhileOff(false);
    onNoTools(selectedDispositions.length === 0 && nextNamed.length === 0);
    onChange((prev) => limitMcpUse(prev, row, nextLimit, serverRows));
  };

  const reachableToolCount = readyTools.filter((tool) => {
    if (connectBlocked || access.connect === "none") return false;
    if (blockedTools.has(tool.name)) return false;
    if (blockedDispSet.has(toolDisposition(tool))) return false;
    return toolLimitReaches(access.limit, tool);
  }).length;

  const lookupIds = serverLookupIds(view);
  const offeredCredentials =
    credentials && credentials.clients !== null
      ? serverCredentials(credentials.clients, lookupIds)
      : null;

  return (
    <tr className="bg-muted/20">
      <td colSpan={COLUMN_COUNT} className="py-4 pr-4 pl-10">
        <div className="grid gap-4 lg:grid-cols-[3fr_2fr]">
          {/* Left panel: Tools Connect reaches */}
          <div className="border-border bg-card flex flex-col gap-3 border p-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="text-sm font-medium">Tools Connect reaches</div>
              <SegmentedControl
                ariaLabel={`Tool scope for ${view.name}`}
                value={
                  access.connect === "none" && !choosingWhileOff ? null : mode
                }
                disabled={connectBlocked || !canSplitInherited}
                onChange={(value) =>
                  setToolScopeMode(value as "all" | "choose")
                }
                options={[
                  { value: "all", label: "All tools" },
                  { value: "choose", label: "Choose" },
                ]}
              />
            </div>

            {connectBlocked ? (
              <div className="flex flex-wrap items-center gap-2 text-sm">
                <DeniedBadge />
                <span className="text-muted-foreground">
                  Connect is excluded{deniedOn ? ` on ${deniedOn}` : ""}. Manage
                  exclusions in the Exclusions section below.
                </span>
              </div>
            ) : mode === "all" ? (
              <div className="flex flex-col gap-1.5">
                <Text muted small>
                  {access.connect === "none"
                    ? `Turn on Connect above, or pick All tools / Choose to grant tool access on ${view.name}.`
                    : blockedTools.size > 0 || blockedDispositions.length > 0
                      ? `All tools are allowed on ${view.name}, except excluded tools below. Switch to Choose to narrow by annotation or individual tools.`
                      : `Every tool on ${view.name} is reachable, including tools added later. Switch to Choose to narrow by annotation or individual tools.`}
                </Text>
                {access.connect !== "none" &&
                  (blockedTools.size > 0 || blockedDispositions.length > 0) && (
                    <div className="flex flex-wrap items-center gap-1.5 text-xs">
                      <DeniedBadge />
                      <span className="text-muted-foreground">
                        Excluded:{" "}
                        {[
                          ...blockedDispositions.map(
                            (d) =>
                              `${dispositionCopy(d).label.toLowerCase()} tools`,
                          ),
                          ...(blockedTools.size > 0
                            ? [
                                `${blockedTools.size} named ${blockedTools.size === 1 ? "tool" : "tools"}`,
                              ]
                            : []),
                        ].join(", ")}
                        . Manage under Exclusions.
                      </span>
                    </div>
                  )}
              </div>
            ) : (
              <>
                <div className="flex flex-wrap items-center gap-2">
                  <Text muted small>
                    Any tool marked
                  </Text>
                  {DISPOSITIONS.map((disposition) => {
                    const copy = dispositionCopy(disposition);
                    const on = selectedDispositions.includes(disposition);
                    const dispBlocked = blockedDispSet.has(disposition);
                    return (
                      <SimpleTooltip
                        key={disposition}
                        tooltip={
                          dispBlocked
                            ? `${copy.label} tools are excluded in the Exclusions section below.`
                            : copy.description
                        }
                      >
                        <button
                          type="button"
                          aria-pressed={on}
                          disabled={dispBlocked}
                          onClick={() => handleToggleAnnotation(disposition)}
                          className={cn(
                            "inline-flex h-8 items-center gap-1.5 border px-2.5 text-sm transition-colors",
                            dispBlocked
                              ? "border-destructive/40 text-destructive/70 cursor-not-allowed line-through"
                              : on
                                ? "cursor-pointer border-emerald-700 text-emerald-700 dark:border-emerald-500 dark:text-emerald-500"
                                : "border-border text-muted-foreground hover:border-foreground/40 cursor-pointer",
                          )}
                        >
                          {on && !dispBlocked && (
                            <Check aria-hidden="true" className="size-3.5" />
                          )}
                          {copy.label}
                        </button>
                      </SimpleTooltip>
                    );
                  })}
                </div>

                {source.status === "loading" && (
                  <Text muted small>
                    Loading tools…
                  </Text>
                )}
                {source.status === "error" && (
                  <div className="flex flex-wrap items-center gap-2 text-sm">
                    <Text muted small>
                      Couldn&rsquo;t load this server&rsquo;s tools.
                    </Text>
                    <Button variant="tertiary" size="xs" onClick={source.retry}>
                      <Button.Text>Retry</Button.Text>
                    </Button>
                  </div>
                )}
                {(source.status === "dynamic" || source.status === "none") && (
                  <Text muted small>
                    This server resolves its tools when they&rsquo;re called, so
                    individual tools can&rsquo;t be listed. Annotation rules
                    above still apply.
                  </Text>
                )}
                {source.status === "needs-connect" && (
                  <div className="flex flex-wrap items-center gap-2 text-sm">
                    <Text muted small>
                      Sign in to this server and its tools are listed here.
                    </Text>
                    {source.connect && (
                      <Button
                        variant="secondary"
                        size="xs"
                        onClick={source.connect}
                      >
                        <Button.Text>Connect</Button.Text>
                      </Button>
                    )}
                  </div>
                )}
                {source.status === "needs-write" && (
                  <Text muted small>
                    Someone who can manage {view.name} has to connect it once to
                    record its tools.
                  </Text>
                )}
                {source.status === "ready" &&
                  (readyTools.length === 0 ? (
                    <Text muted small>
                      This server has no tools.
                    </Text>
                  ) : (
                    <>
                      <div className="flex items-center justify-between gap-2">
                        <Text muted small>
                          Plus these tools
                        </Text>
                        <Text muted small>
                          {reachableToolCount} of {readyTools.length} reachable
                        </Text>
                      </div>
                      {readyTools.length > TOOL_SEARCH_THRESHOLD && (
                        <SearchBar
                          value={toolQuery}
                          onChange={setToolQuery}
                          placeholder="Search tools"
                          className="w-full sm:w-64"
                        />
                      )}
                      <div className="grid max-h-64 grid-cols-1 gap-x-6 overflow-y-auto md:grid-cols-2">
                        {filteredTools.map((tool) => {
                          const disp = toolDisposition(tool);
                          const byAnn = selectedDispositions.includes(disp);
                          const byName = namedTools.includes(tool.name);
                          const ownDenied = blockedTools.has(tool.name);
                          const dispDenied = blockedDispSet.has(disp);
                          const toolDenied = ownDenied || dispDenied;
                          const checked = !toolDenied && (byAnn || byName);
                          return (
                            <label
                              key={tool.id}
                              className={cn(
                                "flex items-center gap-2 py-1 text-sm",
                                byAnn || toolDenied
                                  ? "cursor-default"
                                  : "cursor-pointer",
                              )}
                            >
                              <Checkbox
                                aria-label={tool.name}
                                checked={checked}
                                disabled={byAnn || toolDenied}
                                onCheckedChange={(next) =>
                                  handleToggleTool(tool.name, next === true)
                                }
                              />
                              <span
                                className={cn(
                                  "truncate font-mono text-xs",
                                  toolDenied &&
                                    "text-muted-foreground line-through",
                                )}
                              >
                                {tool.name}
                              </span>
                              {disp !== "unannotated" && (
                                <Badge variant="neutral" size="sm">
                                  {dispositionCopy(disp).label}
                                </Badge>
                              )}
                              {toolDenied && <DeniedBadge />}
                            </label>
                          );
                        })}
                      </div>
                    </>
                  ))}
              </>
            )}
          </div>

          {/* Right panel: Signs in with */}
          <div className="border-border bg-card flex flex-col gap-3 border p-4">
            <div>
              <div className="text-sm font-medium">Signs in with</div>
              <Text muted small>
                The credentials {view.name} offers.{" "}
                {holder === "key"
                  ? "This key signs in upstream with the ones switched on."
                  : "People with this role sign in upstream with the ones switched on."}
              </Text>
            </div>
            {credentials?.clientsError ? (
              <div className="flex flex-wrap items-center gap-2 text-sm">
                <Text muted small>
                  Couldn&rsquo;t load credentials. Sign-in status is unknown.
                </Text>
                {credentials.onRetry && (
                  <Button
                    type="button"
                    variant="secondary"
                    size="xs"
                    onClick={credentials.onRetry}
                  >
                    <Button.Text>Retry</Button.Text>
                  </Button>
                )}
              </div>
            ) : !credentials || offeredCredentials === null ? (
              <Skeleton>
                <div className="h-12 w-full" />
              </Skeleton>
            ) : offeredCredentials.length === 0 ? (
              <Text muted small>
                This server offers no credentials. The resource behind it needs
                none, or none is set up and turned on yet.
              </Text>
            ) : (
              offeredCredentials.map((client) => {
                const source = credentialAccessSource(
                  credentials.rules,
                  client,
                  row.projectId,
                );
                const blocked = source.kind === "blocked";
                const checked =
                  source.kind !== "blocked" && source.kind !== "none";
                const lookupIdSet = new Set(lookupIds);
                const otherProjectServers = client.servers.filter(
                  (s) => s.projectId !== row.projectId,
                );
                const otherSameProjectServers = client.servers.filter(
                  (s) =>
                    s.projectId === row.projectId && !lookupIdSet.has(s.id),
                );
                const sharedAcrossProjects = otherProjectServers.length > 0;
                const sharedInProject = otherSameProjectServers.length > 0;
                const managedInCredentials =
                  source.kind === "custom" ||
                  (source.kind === "tier" && sharedAcrossProjects);
                const sourceCaption =
                  source.kind === "custom"
                    ? "Allowed by a rule under Credentials"
                    : source.kind === "tier" && sharedAcrossProjects
                      ? source.from.kind === "all"
                        ? "Allowed by All credentials · edit under Credentials"
                        : source.from.kind === "type"
                          ? `Allowed by every ${clientTypeLabel(source.from.clientType).toLowerCase()} credential · edit under Credentials`
                          : "Allowed across projects · edit under Credentials"
                      : source.kind === "project-client"
                        ? "Allowed in this project only"
                        : sharedInProject
                          ? `Shared with ${otherSameProjectServers
                              .map((s) => s.name ?? s.slug ?? s.id)
                              .join(", ")}`
                          : null;
                return (
                  <div
                    key={client.id}
                    className="border-border flex items-center gap-3 border-t pt-3"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2 text-sm font-medium">
                        <span>{clientTypeLabel(client.clientType)}</span>
                        {blocked && <DeniedBadge />}
                      </div>
                      <div className="text-muted-foreground truncate font-mono text-xs">
                        {client.name}
                      </div>
                      {sourceCaption && (
                        <div className="text-muted-foreground text-xs">
                          {sourceCaption}
                        </div>
                      )}
                    </div>
                    <Switch
                      aria-label={
                        sharedInProject
                          ? `Use ${client.name} on ${view.name} and ${otherSameProjectServers
                              .map((s) => s.name ?? s.slug ?? s.id)
                              .join(", ")}`
                          : `Use ${client.name} on ${view.name}`
                      }
                      checked={checked}
                      disabled={blocked || managedInCredentials}
                      onCheckedChange={(on) => {
                        if (!credentials.clients || managedInCredentials)
                          return;
                        const credRow = {
                          kind: "client" as const,
                          clientId: client.id,
                          clientType: client.clientType,
                        };
                        if (on) {
                          credentials.onChange(
                            sharedAcrossProjects
                              ? allowCredentialInProject(
                                  credentials.rules,
                                  credRow,
                                  row.projectId,
                                )
                              : allowCredentialRow(credentials.rules, credRow),
                          );
                          return;
                        }
                        if (source.kind === "project-client") {
                          credentials.onChange(
                            revokeCredentialInProject(
                              credentials.rules,
                              credRow,
                              row.projectId,
                            ),
                          );
                          return;
                        }
                        credentials.onChange(
                          revokeCredentialRow(
                            credentials.rules,
                            credRow,
                            credentials.clients,
                          ),
                        );
                      }}
                    />
                  </div>
                );
              })
            )}
            <Text muted small className="mt-auto">
              Rules on all credentials or a credential kind live under
              Credentials.
            </Text>
          </div>
        </div>
      </td>
    </tr>
  );
}

/**
 * In-place panel under an open gateway row: lists the servers the gateway
 * combines with each server's Connect reachability, and explains View/Manage
 * semantics for gateways.
 */
function GatewayDetailPanel({
  gatewayId,
  projectSlug,
  memberStatusByServerId,
  disabledServerIds,
}: {
  gatewayId: string;
  projectSlug: string | undefined;
  memberStatusByServerId: Map<string, GatewayMemberStatus>;
  disabledServerIds?: ReadonlySet<string>;
}): JSX.Element {
  const { data, isPending, isError, refetch } = useMetaMcpMembers(
    {
      metaMcpServerId: gatewayId,
      gramProject: projectSlug,
    },
    undefined,
    { enabled: !!projectSlug, throwOnError: false },
  );
  const members = data?.members ?? [];

  return (
    <tr className="bg-muted/20">
      <td colSpan={COLUMN_COUNT} className="py-4 pr-4 pl-10">
        <div className="grid gap-4 lg:grid-cols-[3fr_2fr]">
          <div className="border-border bg-card flex flex-col gap-2 border p-4">
            <div className="text-sm font-medium">Servers it combines</div>
            <Text muted small>
              Calls through a gateway are checked against each server&rsquo;s
              own Connect. Change Connect on the server rows above.
            </Text>
            {isPending && projectSlug ? (
              <Skeleton>
                <div className="h-16 w-full" />
              </Skeleton>
            ) : isError ? (
              <div className="flex flex-wrap items-center gap-2 text-sm">
                <Text muted small>
                  Couldn&rsquo;t load this gateway&rsquo;s servers.
                </Text>
                <Button
                  variant="tertiary"
                  size="xs"
                  onClick={() => void refetch()}
                >
                  <Button.Text>Retry</Button.Text>
                </Button>
              </div>
            ) : members.length === 0 ? (
              <Text muted small>
                This gateway doesn&rsquo;t combine any servers yet.
              </Text>
            ) : (
              <ul className="divide-border divide-y">
                {members.map((member) => {
                  const status = memberStatusByServerId.get(member.mcpServerId);
                  const isDisabled = !!disabledServerIds?.has(
                    member.mcpServerId,
                  );
                  const label =
                    member.mcpServerName ??
                    member.mcpServerSlug ??
                    "Unnamed server";
                  return (
                    <li
                      key={member.id}
                      className="flex items-center gap-3 py-2 text-sm"
                    >
                      <Server
                        aria-hidden="true"
                        className="text-muted-foreground size-4 shrink-0"
                      />
                      <span className="min-w-0 flex-1 truncate">{label}</span>
                      {status === "reachable" ? (
                        <Badge variant="success" size="sm">
                          Reachable
                        </Badge>
                      ) : status === "cant-sign-in" ? (
                        <Badge variant="warning" size="sm">
                          Can&rsquo;t sign in
                        </Badge>
                      ) : status === "no-connect" ? (
                        <Badge variant="neutral" size="sm">
                          No Connect
                        </Badge>
                      ) : isDisabled ? (
                        <Badge variant="neutral" size="sm">
                          MCP off
                        </Badge>
                      ) : (
                        <Badge variant="neutral" size="sm">
                          Status unknown
                        </Badge>
                      )}
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
          <div className="border-border bg-card flex flex-col gap-3 border p-4">
            <div className="text-sm font-medium">
              What View and Manage mean here
            </div>
            <div className="text-sm">
              <span className="font-medium">View</span>{" "}
              <span className="text-muted-foreground">
                see the gateway, its address and which servers it combines.
              </span>
            </div>
            <div className="text-sm">
              <span className="font-medium">Manage</span>{" "}
              <span className="text-muted-foreground">
                add or remove servers, change its settings, delete it. Adding a
                server never gives anyone Connect on it.
              </span>
            </div>
          </div>
        </div>
      </td>
    </tr>
  );
}

function otherRuleServerName(
  server: ServerWithProject["server"] | undefined,
): string {
  if (!server) return "a removed server";
  return server.gateway ? `${server.name} gateway` : server.name;
}

function describeOtherRule(
  rule: OtherMcpRule,
  serverIndex: Map<string, ServerWithProject>,
  projects: ProjectRef[],
): string {
  const { selector: s } = rule;
  const project = s.projectId
    ? (projects.find((p) => p.id === s.projectId)?.name ?? "a removed project")
    : undefined;
  const where =
    s.resourceId === "*"
      ? project
        ? `every server in ${project}`
        : "every server"
      : otherRuleServerName(serverIndex.get(s.resourceId)?.server);
  const parts = [where];
  if (s.tool) parts.push(`the ${s.tool} tool`);
  if (s.disposition) {
    parts.push(`${dispositionCopy(s.disposition).label.toLowerCase()} tools`);
  }
  if (s.serverUrl) parts.push(s.serverUrl);
  return `Allows ${LEVEL_LABEL[rule.level]} · ${parts.join(" · ")}`;
}

interface OtherRuleItem {
  key: string;
  text: string;
  orphan: boolean;
  orphanDetail: string;
  onRemove: () => void;
}

function OtherMcpRules({ items }: { items: OtherRuleItem[] }): JSX.Element {
  const orphans = items.filter((item) => item.orphan);
  const rest = items.filter((item) => !item.orphan);

  return (
    <div className="flex flex-col gap-2">
      {orphans.length > 0 && (
        <div className="border-border bg-muted/30 flex flex-wrap items-center gap-3 border px-4 py-3 text-sm">
          <AlertTriangle
            aria-hidden="true"
            className="text-muted-foreground size-4 shrink-0"
          />
          <div className="min-w-0 flex-1">
            <span className="font-medium">
              {orphans.length === 1
                ? "1 rule names a server that was deleted"
                : `${orphans.length} rules name servers that were deleted`}
            </span>{" "}
            <span className="text-muted-foreground">
              · {orphans.map((o) => o.orphanDetail).join("; ")}. It has no
              effect.
            </span>
          </div>
          <Button
            variant="tertiary"
            size="xs"
            onClick={() => {
              for (const item of orphans) item.onRemove();
            }}
          >
            <Button.Text>
              {orphans.length === 1 ? "Remove" : "Remove all"}
            </Button.Text>
          </Button>
        </div>
      )}
      {rest.length > 0 && (
        <div className="border-border bg-card border">
          <div className="border-border border-b px-4 py-2.5">
            <div className="text-eyebrow text-muted-foreground">
              Other rules
            </div>
          </div>
          <ul className="divide-border divide-y">
            {rest.map(({ key, text, onRemove }) => (
              <li
                key={key}
                className="flex items-center justify-between gap-3 px-4 py-2"
              >
                <span className="text-sm">{text}</span>
                <Button
                  variant="tertiary"
                  size="sm"
                  onClick={onRemove}
                  aria-label={`Remove rule: ${text}`}
                >
                  <Button.LeftIcon>
                    <X className="h-4 w-4" />
                  </Button.LeftIcon>
                </Button>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}
