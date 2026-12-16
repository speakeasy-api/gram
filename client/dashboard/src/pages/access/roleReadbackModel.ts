import type { ScopeDefinition } from "@gram/client/models/components/scopedefinition.js";
import type { Selector } from "@gram/client/models/components/selector.js";

import {
  credentialUsable,
  serverCredentials,
  type CredentialRef,
  type CredentialRule,
} from "./credentialAccessModel";
import {
  DISPOSITIONS,
  dispositionCopy,
  type ToolLimit,
} from "./mcpAccessModel";
import { computeRuleLabel } from "./roleDialogState";
import {
  LEVEL_LABEL,
  LEVELS,
  type McpRow,
  type McpRowView,
  type PlatformArea,
  type RoleDeny,
  coverageIncludes,
  mcpAllows,
  mcpBlocks,
  mcpRowKey,
  mcpToolLimit,
  platformAllows,
  platformCoverage,
  platformLevel,
  viewBeyondManage,
} from "./roleMatrixModel";
import type { Grants, ProjectRef } from "./roleMatrixParts";
import { isProjectScopedResourceType } from "./types";

/** One line in the save bar's "What changed" list. */
interface ReadbackChange {
  id: string;
  kind: "add" | "remove";
  text: string;
}

/** What saving would change, and what in the result will not work. */
export interface RoleReadback {
  changes: ReadbackChange[];
  warnings: string[];
}

interface RoleReadbackInput {
  grants: Grants;
  baselineGrants: Grants;
  credentialRules: CredentialRule[];
  areas: PlatformArea[];
  rowViews: McpRowView[];
  projects: ProjectRef[];
  clients: CredentialRef[] | null;
  denies: RoleDeny[];
  baselineDenies?: RoleDeny[];
  metadataChanges?: string[];
  credentialChangeLines?: { text: string; kind: "add" | "remove" }[];
}

function toolLimitSentence(limit: ToolLimit): string {
  switch (limit.kind) {
    case "all":
      return "every tool";
    case "tools":
      if (limit.tools.length === 0) return "no tools";
      return limit.tools.length === 1
        ? `1 tool (${limit.tools[0]})`
        : `${limit.tools.length} tools`;
    case "annotations": {
      const selected = new Set(limit.dispositions);
      const ordered = DISPOSITIONS.filter((d) => selected.delete(d));
      const labels = [...ordered, ...selected].map((d) =>
        dispositionCopy(d).label.toLowerCase(),
      );
      const named = limit.tools?.length ?? 0;
      if (labels.length === 0) {
        return named === 0
          ? "no tools"
          : named === 1
            ? "1 tool"
            : `${named} tools`;
      }
      const kindText =
        labels.length === 1
          ? `${labels[0]} tools`
          : `${labels.slice(0, -1).join(", ")} and ${labels[labels.length - 1]} tools`;
      if (named === 0) return kindText;
      return `${kindText} plus ${named} ${named === 1 ? "tool" : "tools"}`;
    }
  }
}

function toolLimitKey(limit: ToolLimit): string {
  switch (limit.kind) {
    case "all":
      return "all";
    case "tools":
      return `tools:${[...limit.tools].sort().join(",")}`;
    case "annotations":
      return `ann:${[...limit.dispositions].sort().join(",")}|${[...(limit.tools ?? [])].sort().join(",")}`;
  }
}

function serverLookupIds(view: McpRowView): string[] {
  const ids = new Set<string>();
  if (view.row.kind === "server") ids.add(view.row.serverId);
  if (view.server?.mcpServerId) ids.add(view.server.mcpServerId);
  for (const id of view.server?.mcpServerIds ?? []) ids.add(id);
  return [...ids];
}

function serverSignInMissing(
  serverIds: string | readonly string[],
  projectId: string,
  clients: CredentialRef[] | null,
  rules: CredentialRule[],
): boolean {
  if (!clients) return false;
  const offered = serverCredentials(clients, serverIds);
  if (offered.length === 0) return false;
  return !offered.some(
    (c) => credentialUsable(rules, c, projectId) === "allowed",
  );
}

function normalizedSelectorKey(s: Selector): string {
  return JSON.stringify([
    s.resourceKind,
    s.resourceId,
    s.projectId ?? "",
    s.tool ?? "",
    s.disposition ?? "",
    s.serverUrl ?? "",
  ]);
}

function scopeAllowSignature(grants: Grants, scopeSlug: string): string {
  const allowRules = (grants[scopeSlug]?.rules ?? []).filter(
    (r) => r.effect === "allow",
  );
  if (allowRules.length === 0) return "";
  const hasAll = allowRules.some((r) => r.selectors === null);
  const keys = [
    ...new Set(
      allowRules.flatMap((r) => (r.selectors ?? []).map(normalizedSelectorKey)),
    ),
  ].sort();
  return [...(hasAll ? ["*"] : []), ...keys].join("|");
}

/** View's signature where it counts on its own, and "" where Manage covers it. */
function ownViewSignature(grants: Grants, area: PlatformArea): string {
  if (!area.view) return "";
  const standsAlone =
    platformLevel(grants, area) === "view" ||
    viewBeyondManage(grants, area) !== undefined;
  return standsAlone ? scopeAllowSignature(grants, area.view.slug) : "";
}

function selectorTargetLabel(s: Selector, projects: ProjectRef[]): string {
  if (s.projectId) {
    return projects.find((p) => p.id === s.projectId)?.name ?? s.projectId;
  }
  if (s.resourceId !== "*") {
    return projects.find((p) => p.id === s.resourceId)?.name ?? s.resourceId;
  }
  return "all";
}

function describePlatformTargetDelta(
  prevGrants: Grants,
  grants: Grants,
  scope: ScopeDefinition,
  projects: ProjectRef[],
): string | null {
  const collect = (source: Grants) => {
    const allowRules = (source[scope.slug]?.rules ?? []).filter(
      (r) => r.effect === "allow",
    );
    const hasAll = allowRules.some((r) => r.selectors === null);
    const byKey = new Map<string, Selector>();
    for (const r of allowRules) {
      for (const s of r.selectors ?? []) {
        byKey.set(normalizedSelectorKey(s), s);
      }
    }
    return { hasAll, byKey };
  };
  const before = collect(prevGrants);
  const after = collect(grants);
  const added: string[] = [];
  const removed: string[] = [];
  if (after.hasAll && !before.hasAll) added.push("every project");
  if (before.hasAll && !after.hasAll) removed.push("every project");
  for (const [key, sel] of after.byKey) {
    if (!before.byKey.has(key)) {
      added.push(selectorTargetLabel(sel, projects));
    }
  }
  for (const [key, sel] of before.byKey) {
    if (!after.byKey.has(key)) {
      removed.push(selectorTargetLabel(sel, projects));
    }
  }
  const parts: string[] = [];
  if (added.length > 0) parts.push(`added ${added.join(", ")}`);
  if (removed.length > 0) parts.push(`removed ${removed.join(", ")}`);
  return parts.length > 0 ? parts.join("; ") : null;
}

function toolLimitCovers(broader: ToolLimit, narrower: ToolLimit): boolean {
  if (broader.kind === "all") return true;
  if (narrower.kind === "all") return false;
  const broaderDisps = new Set(
    broader.kind === "annotations" ? broader.dispositions : [],
  );
  const broaderTools = new Set(
    broader.kind === "tools" ? broader.tools : (broader.tools ?? []),
  );
  const narrowerDisps =
    narrower.kind === "annotations" ? narrower.dispositions : [];
  const narrowerTools =
    narrower.kind === "tools" ? narrower.tools : (narrower.tools ?? []);
  return (
    narrowerDisps.every((d) => broaderDisps.has(d)) &&
    narrowerTools.every((t) => broaderTools.has(t))
  );
}

function toolLimitDiffChanges(
  serverId: string,
  serverName: string,
  prev: ToolLimit,
  next: ToolLimit,
): ReadbackChange[] {
  if (prev.kind === "all" || next.kind === "all") {
    return [
      {
        id: `chg:mcp:connect:srv:${serverId}:lim`,
        kind: next.kind === "all" ? "add" : "remove",
        text: `${serverName}: ${toolLimitSentence(next)} (was ${toolLimitSentence(prev)})`,
      },
    ];
  }
  const prevDisps = new Set(
    prev.kind === "annotations" ? prev.dispositions : [],
  );
  const nextDisps = new Set(
    next.kind === "annotations" ? next.dispositions : [],
  );
  const prevTools = new Set(
    prev.kind === "tools" ? prev.tools : (prev.tools ?? []),
  );
  const nextTools = new Set(
    next.kind === "tools" ? next.tools : (next.tools ?? []),
  );
  const addedItems: string[] = [
    ...[...nextDisps]
      .filter((d) => !prevDisps.has(d))
      .map((d) => `${dispositionCopy(d).label.toLowerCase()} tools`),
    ...[...nextTools].filter((t) => !prevTools.has(t)).sort(),
  ];
  const removedItems: string[] = [
    ...[...prevDisps]
      .filter((d) => !nextDisps.has(d))
      .map((d) => `${dispositionCopy(d).label.toLowerCase()} tools`),
    ...[...prevTools].filter((t) => !nextTools.has(t)).sort(),
  ];
  const result: ReadbackChange[] = [];
  if (addedItems.length > 0) {
    result.push({
      id: `chg:mcp:connect:srv:${serverId}:lim:add`,
      kind: "add",
      text: `${serverName}: allow ${addedItems.join(", ")}`,
    });
  }
  if (removedItems.length > 0) {
    result.push({
      id: `chg:mcp:connect:srv:${serverId}:lim:rm`,
      kind: "remove",
      text: `${serverName}: remove ${removedItems.join(", ")}`,
    });
  }
  return result;
}

function projectScopePhrase(
  grants: Grants,
  scope: ScopeDefinition,
  projects: ProjectRef[],
): string {
  const canNarrow =
    scope.slug === "mcp:create" ||
    isProjectScopedResourceType(
      scope.resourceType as Parameters<typeof isProjectScopedResourceType>[0],
    );
  if (!canNarrow) return "";
  const rules = grants[scope.slug]?.rules ?? [];
  const allowRules = rules.filter((r) => r.effect === "allow");
  if (allowRules.length === 0) return "";
  if (allowRules.some((r) => r.selectors === null)) {
    return " in every project";
  }
  const labels = allowRules.map((r) =>
    computeRuleLabel(
      r.selectors,
      scope.resourceType as Parameters<typeof computeRuleLabel>[1],
      projects,
    ),
  );
  const unique = [...new Set(labels)].filter(
    (l) => l && l !== "All" && l !== "All projects",
  );
  if (unique.length === 0) return " in every project";
  return ` in ${unique.join(", ")}`;
}

function describeDenyLine(
  deny: RoleDeny,
  rowViews: McpRowView[],
  projects: ProjectRef[],
): { id: string; text: string } {
  const qualifyProject = projects.length > 1;
  const projectNameById = new Map(projects.map((p) => [p.id, p.name]));
  const qualifyServer = (name: string, projectId: string) => {
    if (!qualifyProject) return name;
    const pName = projectNameById.get(projectId);
    return pName ? `${name} (${pName})` : name;
  };
  const nameOf = (row: McpRow) => {
    if (row.kind === "all") return "every server";
    const match = rowViews.find(
      (v) =>
        v.row.kind === row.kind &&
        ((v.row.kind === "project" &&
          row.kind === "project" &&
          v.row.projectId === row.projectId) ||
          (v.row.kind === "server" &&
            row.kind === "server" &&
            v.row.serverId === row.serverId)),
    );
    if (match) {
      return row.kind === "server"
        ? qualifyServer(match.name, row.projectId)
        : match.name;
    }
    if (row.kind === "project") {
      return projectNameById.get(row.projectId) ?? "a removed project";
    }
    return "a removed server";
  };

  switch (deny.kind) {
    case "mcp-row": {
      const what =
        deny.levels.length === LEVELS.length
          ? "MCP access"
          : `MCP ${deny.levels.map((l) => LEVEL_LABEL[l]).join(" and ")}`;
      const where = nameOf(deny.row);
      return {
        id: `deny:mcp-row:${mcpRowKey(deny.row)}:${[...deny.levels].sort().join(",")}`,
        text: `${what} on ${where}`,
      };
    }
    case "mcp-tool": {
      const where = nameOf(deny.row);
      return {
        id: `deny:mcp-tool:${mcpRowKey(deny.row)}:${deny.tool}`,
        text:
          deny.tool === "*"
            ? `All tools on ${where}`
            : `Tool ${deny.tool} on ${where}`,
      };
    }
    case "mcp-other": {
      const { selector: s, level } = deny.rule;
      const project = s.projectId
        ? (projectNameById.get(s.projectId) ?? "a removed project")
        : undefined;
      const matchedServer =
        s.resourceId !== "*"
          ? rowViews.find(
              (v) => v.row.kind === "server" && v.row.serverId === s.resourceId,
            )
          : undefined;
      const target =
        s.resourceId === "*"
          ? project
            ? `every server in ${project}`
            : "every server"
          : matchedServer && matchedServer.row.kind === "server"
            ? qualifyServer(matchedServer.name, matchedServer.row.projectId)
            : "a removed server";
      const selKey = normalizedSelectorKey(s);
      if (level === "use" && s.disposition && !s.tool && !s.serverUrl) {
        const label = dispositionCopy(s.disposition).label;
        return {
          id: `deny:mcp-disp:${selKey}`,
          text: `${label} tools on ${target}`,
        };
      }
      return {
        id: `deny:mcp-other:${level}:${selKey}`,
        text: `${LEVEL_LABEL[level]} on ${target}`,
      };
    }
    case "area": {
      const scoped = isProjectScopedResourceType(
        deny.area.resourceType as Parameters<
          typeof isProjectScopedResourceType
        >[0],
      );
      return {
        id: `deny:area:${deny.area.category}`,
        text: scoped
          ? `${deny.area.label}, all projects`
          : `${deny.area.label}, whole organization`,
      };
    }
    case "scope": {
      const scoped = isProjectScopedResourceType(
        deny.scope.resourceType as Parameters<
          typeof isProjectScopedResourceType
        >[0],
      );
      return {
        id: `deny:scope:${deny.scope.slug}`,
        text: scoped
          ? `${deny.scope.label} on ${deny.area.label}, all projects`
          : `${deny.scope.label} on ${deny.area.label}`,
      };
    }
    case "rule": {
      const where = computeRuleLabel(
        deny.rule.selectors,
        deny.scope.resourceType as Parameters<typeof computeRuleLabel>[1],
        projects,
      );
      const selSig =
        deny.rule.selectors === null
          ? "*"
          : [...deny.rule.selectors]
              .map(normalizedSelectorKey)
              .sort()
              .join("|");
      return {
        id: `deny:rule:${deny.scope.slug}:${selSig}`,
        text: `${deny.scope.label} on ${where}`,
      };
    }
  }
}

function mcpConnectBlocked(grants: Grants, row: McpRow): boolean {
  if (mcpBlocks(grants, { kind: "all" }, "use")) return true;
  if (row.kind === "project") {
    return mcpBlocks(grants, row, "use");
  }
  if (row.kind === "server") {
    return (
      mcpBlocks(grants, { kind: "project", projectId: row.projectId }, "use") ||
      mcpBlocks(grants, row, "use")
    );
  }
  return false;
}

function mcpConnectEffective(grants: Grants, row: McpRow): boolean {
  if (mcpConnectBlocked(grants, row)) return false;
  if (mcpAllows(grants, row, "use")) return true;
  if (row.kind === "server") {
    if (mcpAllows(grants, { kind: "project", projectId: row.projectId }, "use"))
      return true;
    if (mcpAllows(grants, { kind: "all" }, "use")) return true;
  } else if (row.kind === "project") {
    if (mcpAllows(grants, { kind: "all" }, "use")) return true;
  }
  return false;
}

function mcpLevelEffective(
  grants: Grants,
  row: McpRow,
  level: "view" | "manage",
): boolean {
  if (mcpAllows(grants, row, level)) return true;
  if (level === "view" && mcpAllows(grants, row, "manage")) return true;
  if (row.kind === "server") {
    const projectRow: McpRow = { kind: "project", projectId: row.projectId };
    if (mcpAllows(grants, projectRow, level)) return true;
    if (level === "view" && mcpAllows(grants, projectRow, "manage"))
      return true;
  }
  if (row.kind !== "all") {
    if (mcpAllows(grants, { kind: "all" }, level)) return true;
    if (level === "view" && mcpAllows(grants, { kind: "all" }, "manage"))
      return true;
  }
  return false;
}

function mcpEffectiveLimit(grants: Grants, row: McpRow): ToolLimit {
  if (mcpAllows(grants, row, "use")) {
    return mcpToolLimit(grants, row) ?? { kind: "all" };
  }
  if (row.kind === "server") {
    const projectRow: McpRow = { kind: "project", projectId: row.projectId };
    if (mcpAllows(grants, projectRow, "use")) {
      return mcpToolLimit(grants, projectRow) ?? { kind: "all" };
    }
  }
  if (mcpAllows(grants, { kind: "all" }, "use")) {
    return mcpToolLimit(grants, { kind: "all" }) ?? { kind: "all" };
  }
  return { kind: "all" };
}

/** Count of platform permissions held across all areas, for the Platform tab badge. */
export function countActivePlatformPermissions(
  grants: Grants,
  areas: PlatformArea[],
): number {
  let total = 0;
  for (const area of areas) {
    const hasLevelPair = !!(area.view && area.manage);
    if (hasLevelPair) {
      const level = platformLevel(grants, area);
      total += level === "manage" ? 2 : level === "view" ? 1 : 0;
      for (const extra of area.extras) {
        if (platformAllows(grants, extra.slug)) total += 1;
      }
    } else {
      for (const scope of [
        ...(area.view ? [area.view] : []),
        ...(area.manage ? [area.manage] : []),
        ...area.extras,
      ]) {
        if (platformAllows(grants, scope.slug)) total += 1;
      }
    }
  }
  return total;
}

/** Reachable server and sign-in warning counts for the top-level MCP tab badge. */
export function mcpAccessSummary(
  grants: Grants,
  rowViews: McpRowView[],
  credentials?: { rules: CredentialRule[]; clients: CredentialRef[] | null },
): {
  reachableCount: number;
  totalServerCount: number;
  cantSignInCount: number;
} {
  const serverViews = rowViews.filter(
    (v) => v.row.kind === "server" && !v.server?.gateway,
  );
  const allConnect = mcpAllows(grants, { kind: "all" }, "use");

  let reachableCount = 0;
  let cantSignInCount = 0;

  for (const view of serverViews) {
    if (view.row.kind !== "server") continue;
    const { projectId } = view.row;
    const projectRow: McpRow = { kind: "project", projectId };
    if (mcpConnectBlocked(grants, view.row)) continue;

    const connect =
      mcpAllows(grants, view.row, "use") ||
      mcpAllows(grants, projectRow, "use") ||
      allConnect;
    if (!connect) continue;

    const limit = mcpAllows(grants, view.row, "use")
      ? mcpToolLimit(grants, view.row)
      : mcpAllows(grants, projectRow, "use")
        ? mcpToolLimit(grants, projectRow)
        : allConnect
          ? mcpToolLimit(grants, { kind: "all" })
          : undefined;
    if (limit && limit.kind === "tools" && limit.tools.length === 0) continue;

    reachableCount += 1;

    if (credentials && credentials.clients !== null) {
      const offered = serverCredentials(
        credentials.clients,
        serverLookupIds(view),
      );
      if (
        offered.length > 0 &&
        !offered.some(
          (client) =>
            credentialUsable(credentials.rules, client, projectId) ===
            "allowed",
        )
      ) {
        cantSignInCount += 1;
      }
    }
  }

  return {
    reachableCount,
    totalServerCount: serverViews.length,
    cantSignInCount,
  };
}

/**
 * Generates a plain-English read-back of what a role (or key) can do and what
 * changed since its baseline, directly from the underlying grants and rules.
 */
export function buildRoleReadback({
  grants,
  baselineGrants: prevGrants,
  credentialRules,
  areas,
  rowViews,
  projects,
  clients,
  denies,
  baselineDenies,
  metadataChanges = [],
  credentialChangeLines = [],
}: RoleReadbackInput): RoleReadback {
  const warnings: string[] = [];
  const changes: ReadbackChange[] = [];

  // ─── 1. MCP servers & projects ─────────────────────────────────
  const projectRows = rowViews.filter((v) => v.row.kind === "project");
  const serverRows = rowViews.filter(
    (v) => v.row.kind === "server" && !v.server?.gateway,
  );
  const gatewayRows = rowViews.filter(
    (v) => v.row.kind === "server" && !!v.server?.gateway,
  );

  const allConnectNow =
    mcpAllows(grants, { kind: "all" }, "use") &&
    !mcpConnectBlocked(grants, { kind: "all" });
  const allConnectPrev =
    mcpAllows(prevGrants, { kind: "all" }, "use") &&
    !mcpConnectBlocked(prevGrants, { kind: "all" });
  const allConnectLimitNow = allConnectNow
    ? mcpToolLimit(grants, { kind: "all" })
    : null;
  const allConnectLimitPrev = allConnectPrev
    ? mcpToolLimit(prevGrants, { kind: "all" })
    : null;

  if (allConnectNow && allConnectLimitNow) {
    const changed =
      !allConnectPrev ||
      !allConnectLimitPrev ||
      toolLimitKey(allConnectLimitNow) !== toolLimitKey(allConnectLimitPrev);
    if (changed) {
      if (!allConnectPrev) {
        changes.push({
          id: "chg:mcp:connect:all",
          kind: "add",
          text: `Connect to every server: ${toolLimitSentence(allConnectLimitNow)}`,
        });
      } else if (allConnectLimitPrev) {
        changes.push({
          id: "chg:mcp:connect:all",
          kind: "remove",
          text: `Every server: ${toolLimitSentence(allConnectLimitNow)} (was ${toolLimitSentence(allConnectLimitPrev)})`,
        });
      }
    }
  } else if (allConnectPrev) {
    changes.push({
      id: "chg:mcp:connect:all:rm",
      kind: "remove",
      text: "Connect to every server",
    });
  }

  for (const pv of projectRows) {
    if (pv.row.kind !== "project") continue;
    const nowOn =
      mcpAllows(grants, pv.row, "use") && !mcpConnectBlocked(grants, pv.row);
    const prevOn =
      mcpAllows(prevGrants, pv.row, "use") &&
      !mcpConnectBlocked(prevGrants, pv.row);
    const nowLim = nowOn ? mcpToolLimit(grants, pv.row) : null;
    const prevLim = prevOn ? mcpToolLimit(prevGrants, pv.row) : null;
    const coveredByAll =
      !!allConnectLimitNow &&
      !!nowLim &&
      toolLimitCovers(allConnectLimitNow, nowLim);

    if (nowOn && nowLim && !coveredByAll) {
      const changed =
        !prevOn || !prevLim || toolLimitKey(nowLim) !== toolLimitKey(prevLim);
      if (changed) {
        if (!prevOn) {
          changes.push({
            id: `chg:mcp:connect:proj:${pv.row.projectId}`,
            kind: "add",
            text: `Connect to every server in ${pv.name}: ${toolLimitSentence(nowLim)}`,
          });
        } else if (prevLim) {
          changes.push({
            id: `chg:mcp:connect:proj:${pv.row.projectId}`,
            kind: "remove",
            text: `Every server in ${pv.name}: ${toolLimitSentence(nowLim)} (was ${toolLimitSentence(prevLim)})`,
          });
        }
      }
    } else if (prevOn && !nowOn) {
      changes.push({
        id: `chg:mcp:connect:proj:${pv.row.projectId}:rm`,
        kind: "remove",
        text: `Connect to every server in ${pv.name}`,
      });
    }
  }

  for (const sv of serverRows) {
    if (sv.row.kind !== "server") continue;
    const reachableNow = mcpConnectEffective(grants, sv.row);
    const reachablePrev = mcpConnectEffective(prevGrants, sv.row);
    const ownNow =
      mcpAllows(grants, sv.row, "use") && !mcpConnectBlocked(grants, sv.row);
    const ownPrev =
      mcpAllows(prevGrants, sv.row, "use") &&
      !mcpConnectBlocked(prevGrants, sv.row);
    const limitNow = reachableNow ? mcpEffectiveLimit(grants, sv.row) : null;
    const limitPrev = reachablePrev
      ? mcpEffectiveLimit(prevGrants, sv.row)
      : null;

    if (
      reachableNow &&
      serverSignInMissing(
        serverLookupIds(sv),
        sv.row.projectId,
        clients,
        credentialRules,
      )
    ) {
      warnings.push(
        `${sv.name}: the role can connect, but no credential is allowed, so sign-in will fail.`,
      );
    }

    if (
      ownNow !== ownPrev ||
      (ownNow &&
        ownPrev &&
        limitNow &&
        limitPrev &&
        toolLimitKey(limitNow) !== toolLimitKey(limitPrev))
    ) {
      if (ownNow && !ownPrev && limitNow) {
        changes.push({
          id: `chg:mcp:connect:srv:${sv.row.serverId}`,
          kind: "add",
          text: `Connect to ${sv.name}: ${toolLimitSentence(limitNow)}`,
        });
      } else if (!ownNow && ownPrev) {
        changes.push({
          id: `chg:mcp:connect:srv:${sv.row.serverId}:rm`,
          kind: "remove",
          text: `Connect to ${sv.name}`,
        });
      } else if (ownNow && ownPrev && limitNow && limitPrev) {
        changes.push(
          ...toolLimitDiffChanges(
            sv.row.serverId,
            sv.name,
            limitPrev,
            limitNow,
          ),
        );
      }
    }
  }

  // MCP Manage and View
  const allManageNow = mcpAllows(grants, { kind: "all" }, "manage");
  const allManagePrev = mcpAllows(prevGrants, { kind: "all" }, "manage");
  const allViewNow = mcpAllows(grants, { kind: "all" }, "view");
  const allViewPrev = mcpAllows(prevGrants, { kind: "all" }, "view");

  if (allManageNow) {
    if (!allManagePrev) {
      changes.push({
        id: "chg:mcp:manage:all",
        kind: "add",
        text: "Manage every MCP server and gateway",
      });
    }
  } else {
    if (allManagePrev) {
      changes.push({
        id: "chg:mcp:manage:all:rm",
        kind: "remove",
        text: "Manage every MCP server and gateway",
      });
    }
    if (allViewNow) {
      if (!allViewPrev) {
        changes.push({
          id: "chg:mcp:view:all",
          kind: "add",
          text: "View every server and gateway",
        });
      }
    } else if (allViewPrev) {
      changes.push({
        id: "chg:mcp:view:all:rm",
        kind: "remove",
        text: "View every server and gateway",
      });
    }
  }

  const manageCoveredProjects = new Set<string>();
  const viewCoveredProjects = new Set<string>();
  for (const pv of projectRows) {
    if (pv.row.kind !== "project") continue;
    const mNow = mcpAllows(grants, pv.row, "manage");
    const mPrev = mcpAllows(prevGrants, pv.row, "manage");
    const vNow = mcpAllows(grants, pv.row, "view");
    const vPrev = mcpAllows(prevGrants, pv.row, "view");

    if (mNow && !allManageNow) {
      manageCoveredProjects.add(pv.row.projectId);
      if (!mPrev) {
        changes.push({
          id: `chg:mcp:manage:proj:${pv.row.projectId}`,
          kind: "add",
          text: `Manage every server in ${pv.name}`,
        });
      }
    } else if (mPrev && !mNow) {
      changes.push({
        id: `chg:mcp:manage:proj:${pv.row.projectId}:rm`,
        kind: "remove",
        text: `Manage every server in ${pv.name}`,
      });
    }

    if (vNow && !mNow && !allManageNow && !allViewNow) {
      viewCoveredProjects.add(pv.row.projectId);
      if (!vPrev) {
        changes.push({
          id: `chg:mcp:view:proj:${pv.row.projectId}`,
          kind: "add",
          text: `View every server in ${pv.name}`,
        });
      }
    } else if (vPrev && !vNow && !mNow && !allManageNow && !allViewNow) {
      changes.push({
        id: `chg:mcp:view:proj:${pv.row.projectId}:rm`,
        kind: "remove",
        text: `View every server in ${pv.name}`,
      });
    }
  }

  for (const rowView of [...serverRows, ...gatewayRows]) {
    if (rowView.row.kind !== "server") continue;
    const isGw = !!rowView.server?.gateway;
    const mNow = mcpAllows(grants, rowView.row, "manage");
    const mPrev = mcpAllows(prevGrants, rowView.row, "manage");
    const vNow = mcpAllows(grants, rowView.row, "view");
    const vPrev = mcpAllows(prevGrants, rowView.row, "view");

    if (
      mNow &&
      !allManageNow &&
      !manageCoveredProjects.has(rowView.row.projectId)
    ) {
      if (!mPrev) {
        changes.push({
          id: `chg:mcp:manage:srv:${rowView.row.serverId}`,
          kind: "add",
          text: `Manage ${rowView.name}: ${isGw ? "change its servers and settings" : "change its settings, tools and publishing"}`,
        });
      }
    } else if (mPrev && !mNow) {
      changes.push({
        id: `chg:mcp:manage:srv:${rowView.row.serverId}:rm`,
        kind: "remove",
        text: `Manage ${rowView.name}`,
      });
    }

    const effManageNow = mcpLevelEffective(grants, rowView.row, "manage");
    if (
      vNow &&
      !effManageNow &&
      !allViewNow &&
      !viewCoveredProjects.has(rowView.row.projectId)
    ) {
      if (!vPrev) {
        changes.push({
          id: `chg:mcp:view:srv:${rowView.row.serverId}`,
          kind: "add",
          text: `View ${rowView.name}`,
        });
      }
    } else if (
      vPrev &&
      !vNow &&
      !effManageNow &&
      !allViewNow &&
      !viewCoveredProjects.has(rowView.row.projectId)
    ) {
      changes.push({
        id: `chg:mcp:view:srv:${rowView.row.serverId}:rm`,
        kind: "remove",
        text: `View ${rowView.name}`,
      });
    }
  }

  // ─── 2. Platform access areas ──────────────────────────────────

  for (const area of areas) {
    const hasLevelPair = !!(area.view && area.manage);
    const lvlNow = platformLevel(grants, area);
    const lvlPrev = platformLevel(prevGrants, area);

    if (hasLevelPair && area.view && area.manage) {
      const scopeNow = lvlNow === "manage" ? area.manage : area.view;
      const scopePrev = lvlPrev === "manage" ? area.manage : area.view;
      const whereNow = projectScopePhrase(grants, scopeNow, projects);
      const sigNow =
        lvlNow !== "none" ? scopeAllowSignature(grants, scopeNow.slug) : "";
      const sigPrev =
        lvlPrev !== "none"
          ? scopeAllowSignature(prevGrants, scopePrev.slug)
          : "";
      const changed = lvlNow !== lvlPrev || sigNow !== sigPrev;
      const targetDelta =
        changed && lvlNow === lvlPrev && lvlNow !== "none"
          ? describePlatformTargetDelta(prevGrants, grants, scopeNow, projects)
          : null;

      if (lvlNow === "manage") {
        if (changed) {
          changes.push({
            id: `chg:plat:manage:${area.category}`,
            kind: "add",
            text: targetDelta
              ? `Manage ${area.label}: ${targetDelta}`
              : `Manage ${area.label}${whereNow}`,
          });
        }
      } else if (lvlNow === "view") {
        if (changed) {
          if (lvlPrev === "manage") {
            changes.push({
              id: `chg:plat:manage:${area.category}:rm`,
              kind: "remove",
              text: `Manage ${area.label} (kept View${whereNow})`,
            });
          } else {
            changes.push({
              id: `chg:plat:view:${area.category}`,
              kind: "add",
              text: targetDelta
                ? `View ${area.label}: ${targetDelta}`
                : `View ${area.label}${whereNow}`,
            });
          }
        }
      } else if (lvlPrev !== "none") {
        changes.push({
          id: `chg:plat:lvl:${area.category}:rm`,
          kind: "remove",
          text: `${lvlPrev === "manage" ? "Manage" : "View"} ${area.label}`,
        });
      }

      // View can reach further than Manage, so it gets a line of its own.
      const viewSigNow = ownViewSignature(grants, area);
      const viewSigPrev = ownViewSignature(prevGrants, area);
      if (lvlNow === "manage" && viewSigNow) {
        const where = projectScopePhrase(grants, area.view, projects);
        const viewChanged = viewSigNow !== viewSigPrev;
        if (viewChanged) {
          changes.push({
            id: `chg:plat:view:${area.category}`,
            kind: "add",
            text: `View ${area.label}${where}`,
          });
        }
      } else if (
        viewSigPrev &&
        (lvlNow === "manage" || (lvlNow === "none" && lvlPrev === "manage")) &&
        !coverageIncludes(
          platformCoverage(grants, area.manage.slug),
          platformCoverage(prevGrants, area.view.slug),
        )
      ) {
        changes.push({
          id: `chg:plat:view:${area.category}:rm`,
          kind: "remove",
          text: `View ${area.label}${projectScopePhrase(prevGrants, area.view, projects)}`,
        });
      }
    }

    const switches = hasLevelPair
      ? area.extras
      : [
          ...(area.view ? [area.view] : []),
          ...(area.manage ? [area.manage] : []),
          ...area.extras,
        ];

    for (const scope of switches) {
      const onNow = platformAllows(grants, scope.slug);
      const onPrev = platformAllows(prevGrants, scope.slug);
      const whereNow = onNow ? projectScopePhrase(grants, scope, projects) : "";
      const sigNow = onNow ? scopeAllowSignature(grants, scope.slug) : "";
      const sigPrev = onPrev ? scopeAllowSignature(prevGrants, scope.slug) : "";
      const changed = onNow !== onPrev || sigNow !== sigPrev;
      const targetDelta =
        changed && onNow && onPrev
          ? describePlatformTargetDelta(prevGrants, grants, scope, projects)
          : null;

      if (onNow) {
        const label =
          scope.slug === "mcp:create"
            ? `Add MCP servers${whereNow}`
            : `${scope.label}${whereNow}`;
        if (changed) {
          changes.push({
            id: `chg:plat:extra:${scope.slug}`,
            kind: "add",
            text: targetDelta ? `${scope.label}: ${targetDelta}` : label,
          });
        }
      } else if (onPrev) {
        changes.push({
          id: `chg:plat:extra:${scope.slug}:rm`,
          kind: "remove",
          text: scope.label,
        });
      }
    }
  }

  // ─── 3. Exclusions ───────────
  const prevDenyIds = new Set(
    (baselineDenies ?? []).map(
      (d) => describeDenyLine(d, rowViews, projects).id,
    ),
  );
  const nowDenyLines = denies.map((d) =>
    describeDenyLine(d, rowViews, projects),
  );
  const nowDenyIds = new Set(nowDenyLines.map((l) => l.id));

  for (const line of nowDenyLines) {
    if (!prevDenyIds.has(line.id)) {
      changes.push({
        id: `chg:${line.id}`,
        kind: "add",
        text: `Exclude ${line.text}`,
      });
    }
  }
  for (const prev of baselineDenies ?? []) {
    const line = describeDenyLine(prev, rowViews, projects);
    if (!nowDenyIds.has(line.id)) {
      changes.push({
        id: `chg:${line.id}:rm`,
        kind: "remove",
        text: `Remove exclusion: ${line.text}`,
      });
    }
  }

  // ─── 4. Credential and metadata changes ────────────────────────
  for (const cred of credentialChangeLines) {
    changes.push({
      id: `chg:cred:${cred.kind}:${cred.text}`,
      kind: cred.kind,
      text: cred.text,
    });
  }
  for (const meta of metadataChanges) {
    changes.push({
      id: `chg:meta:${meta}`,
      kind: "add",
      text: meta,
    });
  }

  return { changes, warnings };
}
