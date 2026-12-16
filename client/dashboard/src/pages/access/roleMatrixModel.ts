/**
 * The role editor's access matrix: a role's grants read as rows (All servers,
 * a project, a server, a platform area) by levels (Use, View, Manage) plus a
 * Blocked column.
 *
 * For MCP servers a cell is exactly one stored row: `(mcp:connect, server)` is
 * Use on that server, `(mcp:blocked_read, server)` is View blocked. The matrix
 * edits those rows and nothing else. Rows it has no cell for (a tool on every
 * server, a server URL, a block on one tool) are listed as other rules and
 * kept as stored, so opening and saving a role never changes access the
 * admin did not touch.
 */

import type { Scope } from "@gram/client/models/components/rolegrant.js";
import type { ScopeDefinition } from "@gram/client/models/components/scopedefinition.js";
import type {
  Disposition,
  Selector,
} from "@gram/client/models/components/selector.js";

import { serverHandle, type ToolLimit } from "./mcpAccessModel";
import type { Server, ServerGroup } from "./serverMerge";
import { selectorIdentity } from "./roleDialogState";
import { scopeCatalogue, scopeClosure } from "./scopeCatalogue";
import type { ResourceType, RoleGrant, ScopeRule } from "./types";

export type Level = "use" | "view" | "manage";

/** Lowest to highest. What each level includes is the server's to say: see mcpLevelIncludes. */
export const LEVELS: readonly Level[] = ["use", "view", "manage"];

export const LEVEL_LABEL: Record<Level, string> = {
  use: "Connect",
  view: "View",
  manage: "Manage",
};

/** The MCP scope each level stores as (scopeExpansions in authz/scopes.go). */
const MCP_LEVEL_SCOPE: Record<Level, Scope> = {
  use: "mcp:connect" as Scope,
  view: "mcp:read" as Scope,
  manage: "mcp:write" as Scope,
};

// ─── Grant plumbing ─────────────────────────────────────────────────────────

interface Flat {
  allowAll: boolean;
  allow: Selector[];
  denyAll: boolean;
  deny: Selector[];
}

function flatten(grant: RoleGrant | undefined): Flat {
  const flat: Flat = { allowAll: false, allow: [], denyAll: false, deny: [] };
  for (const rule of grant?.rules ?? []) {
    if (rule.effect === "allow") {
      if (rule.selectors === null) flat.allowAll = true;
      else flat.allow.push(...rule.selectors);
    } else if (rule.selectors === null) {
      flat.denyAll = true;
    } else {
      flat.deny.push(...rule.selectors);
    }
  }
  return flat;
}

function unflatten(scope: Scope, flat: Flat): RoleGrant | undefined {
  const rules: ScopeRule[] = [];
  if (flat.allowAll) {
    rules.push({
      id: crypto.randomUUID(),
      effect: "allow",
      selectors: null,
    });
  }
  if (flat.allow.length > 0) {
    rules.push({
      id: crypto.randomUUID(),
      effect: "allow",
      selectors: flat.allow,
    });
  }
  if (flat.denyAll) {
    rules.push({
      id: crypto.randomUUID(),
      effect: "deny",
      selectors: null,
    });
  }
  if (flat.deny.length > 0) {
    rules.push({
      id: crypto.randomUUID(),
      effect: "deny",
      selectors: flat.deny,
    });
  }
  return rules.length > 0 ? { scope, rules } : undefined;
}

function withGrant(
  grants: Record<string, RoleGrant>,
  scope: Scope,
  grant: RoleGrant | undefined,
): Record<string, RoleGrant> {
  const next = { ...grants };
  if (grant) next[scope] = grant;
  else delete next[scope];
  return next;
}

function editFlat(
  grants: Record<string, RoleGrant>,
  scope: Scope,
  edit: (flat: Flat) => Flat,
): Record<string, RoleGrant> {
  return withGrant(
    grants,
    scope,
    unflatten(scope, edit(flatten(grants[scope]))),
  );
}

// ─── MCP rows ───────────────────────────────────────────────────────────────

export type McpRow =
  | { kind: "all" }
  | { kind: "project"; projectId: string }
  | { kind: "server"; serverId: string; projectId: string };

export function mcpRowKey(row: McpRow): string {
  switch (row.kind) {
    case "all":
      return "all";
    case "project":
      return `project:${row.projectId}`;
    case "server":
      return `server:${row.serverId}`;
  }
}

/** The row above this one: a server sits in its project, a project in All. */
export function parentRow(row: McpRow): McpRow | null {
  switch (row.kind) {
    case "all":
      return null;
    case "project":
      return { kind: "all" };
    case "server":
      return { kind: "project", projectId: row.projectId };
  }
}

/** A matrix row with the names it is shown under. */
export interface McpRowView {
  row: McpRow;
  name: string;
  detail?: string;
  depth: 0 | 1 | 2;
  server?: Server;
}

/**
 * The matrix's rows, top to bottom: All servers, then each project with its
 * servers. A project without servers still takes grants for the ones added
 * later.
 */
export function mcpRowViews(
  groups: ServerGroup[],
  projects: { id: string; name: string }[],
): McpRowView[] {
  const rows: McpRowView[] = [
    {
      row: { kind: "all" },
      name: "All servers",
      detail: "Including servers added later",
      depth: 0,
    },
  ];
  for (const group of groups) {
    rows.push({
      row: { kind: "project", projectId: group.projectId },
      name: group.projectName,
      detail: serverCountLabel(group.servers),
      depth: 1,
    });
    for (const server of group.servers) {
      rows.push({
        row: {
          kind: "server",
          serverId: server.id,
          projectId: group.projectId,
        },
        name: server.name,
        detail: serverHandle(server),
        depth: 2,
        server,
      });
    }
  }
  const listed = new Set(groups.map((group) => group.projectId));
  for (const project of projects) {
    if (listed.has(project.id)) continue;
    rows.push({
      row: { kind: "project", projectId: project.id },
      name: project.name,
      detail: "No servers yet",
      depth: 1,
    });
  }
  return rows;
}

function isRowSelector(s: Selector, row: McpRow): boolean {
  if (s.resourceKind !== "mcp" || s.serverUrl) return false;
  switch (row.kind) {
    case "all":
      return s.resourceId === "*" && !s.projectId;
    case "project":
      return s.resourceId === "*" && s.projectId === row.projectId;
    case "server":
      // Platform-provisioned access names the server's project too.
      return (
        s.resourceId === row.serverId &&
        (!s.projectId || s.projectId === row.projectId)
      );
  }
}

/** A selector the row's cell stores as: no tool, no annotation. */
function isPlainRowSelector(s: Selector, row: McpRow): boolean {
  return isRowSelector(s, row) && !s.tool && !s.disposition;
}

/** Selectors Use on this row is limited to: tools or annotations on it. */
function isToolLimitSelector(s: Selector, row: McpRow): boolean {
  if (!isRowSelector(s, row) || (s.tool && s.disposition)) return false;
  if (row.kind === "server") return !!s.tool || !!s.disposition;
  // Every server has no tool list to pick from; annotations only.
  return row.kind === "all" && !!s.disposition;
}

function cellSelectors(row: McpRow, level: Level): (s: Selector) => boolean {
  return (s) =>
    isPlainRowSelector(s, row) ||
    (level === "use" && isToolLimitSelector(s, row));
}

function rowSelector(row: McpRow): Selector {
  switch (row.kind) {
    case "all":
      return { resourceKind: "mcp", resourceId: "*" };
    case "project":
      return { resourceKind: "mcp", resourceId: "*", projectId: row.projectId };
    case "server":
      return { resourceKind: "mcp", resourceId: row.serverId };
  }
}

/** Whether the role itself grants this level on this row. */
export function mcpAllows(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  level: Level,
): boolean {
  const flat = flatten(grants[MCP_LEVEL_SCOPE[level]]);
  if (row.kind === "all" && flat.allowAll) return true;
  return flat.allow.some(cellSelectors(row, level));
}

/** Whether the role itself blocks this level on this row. */
export function mcpBlocks(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  level: Level,
): boolean {
  const flat = flatten(grants[MCP_LEVEL_SCOPE[level]]);
  if (row.kind === "all" && flat.denyAll) return true;
  return flat.deny.some((s) => isPlainRowSelector(s, row));
}

/** Grant or take back one level on one row. Tool limits on Use go with it. */
export function setMcpAllow(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  level: Level,
  on: boolean,
): Record<string, RoleGrant> {
  return editFlat(grants, MCP_LEVEL_SCOPE[level], (flat) => {
    const matches = cellSelectors(row, level);
    const allow = flat.allow.filter((s) => !matches(s));
    if (row.kind === "all") return { ...flat, allowAll: on, allow };
    return { ...flat, allow: on ? [...allow, rowSelector(row)] : allow };
  });
}

/** Block or unblock one level on one row. */
export function setMcpBlock(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  level: Level,
  on: boolean,
): Record<string, RoleGrant> {
  return editFlat(grants, MCP_LEVEL_SCOPE[level], (flat) => {
    const deny = flat.deny.filter((s) => !isPlainRowSelector(s, row));
    if (row.kind === "all") return { ...flat, denyAll: on, deny };
    return { ...flat, deny: on ? [...deny, rowSelector(row)] : deny };
  });
}

/**
 * The Blocked column: block every level on the row, or none. Blocking also
 * takes back what the role grants on the row; a role that both grants and
 * blocks the same server says nothing an admin can act on.
 */
export function setMcpRowBlocked(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  on: boolean,
): Record<string, RoleGrant> {
  let next = grants;
  for (const level of LEVELS) {
    next = setMcpBlock(next, row, level, on);
    if (on) next = setMcpAllow(next, row, level, false);
  }
  return next;
}

/** Whether the role denies every level on this row. */
export function mcpRowDenied(
  grants: Record<string, RoleGrant>,
  row: McpRow,
): boolean {
  return LEVELS.every((level) => mcpBlocks(grants, row, level));
}

/** A block on one named tool of a row, stored on Connect. */
function isToolBlockSelector(s: Selector, row: McpRow): boolean {
  return (
    row.kind === "server" && isRowSelector(s, row) && !!s.tool && !s.disposition
  );
}

/** The tools of a server the role denies by name. */
export function mcpBlockedTools(
  grants: Record<string, RoleGrant>,
  row: McpRow,
): string[] {
  return flatten(grants[MCP_LEVEL_SCOPE.use])
    .deny.filter((s) => isToolBlockSelector(s, row))
    .flatMap((s) => (s.tool ? [s.tool] : []));
}

/** Deny one tool of a server, or take that deny back. */
export function setMcpToolBlocked(
  grants: Record<string, RoleGrant>,
  row: McpRow & { kind: "server" },
  tool: string,
  on: boolean,
): Record<string, RoleGrant> {
  return editFlat(grants, MCP_LEVEL_SCOPE.use, (flat) => {
    const deny = flat.deny.filter(
      (s) => !(isToolBlockSelector(s, row) && s.tool === tool),
    );
    return {
      ...flat,
      deny: on ? [...deny, { ...rowSelector(row), tool }] : deny,
    };
  });
}

/** Which tools Use on this row reaches; null when the row has no Use. */
export function mcpToolLimit(
  grants: Record<string, RoleGrant>,
  row: McpRow,
): ToolLimit | null {
  const flat = flatten(grants[MCP_LEVEL_SCOPE.use]);
  if (
    (row.kind === "all" && flat.allowAll) ||
    flat.allow.some((s) => isPlainRowSelector(s, row))
  ) {
    return { kind: "all" };
  }
  const limited = flat.allow.filter((s) => isToolLimitSelector(s, row));
  const tools = limited.flatMap((s) => (s.tool ? [s.tool] : []));
  const dispositions = limited.flatMap((s) =>
    s.disposition ? [s.disposition] : [],
  );
  if (dispositions.length > 0 && tools.length > 0) {
    return { kind: "annotations", dispositions, tools };
  }
  if (dispositions.length > 0) return { kind: "annotations", dispositions };
  if (tools.length > 0) return { kind: "tools", tools };
  return null;
}

function limitSelectors(base: Selector, limit: ToolLimit): Selector[] {
  switch (limit.kind) {
    case "all":
      return [base];
    case "tools":
      return limit.tools.map((tool) => ({ ...base, tool }));
    case "annotations":
      return [
        ...limit.dispositions.map((disposition: Disposition) => ({
          ...base,
          disposition,
        })),
        ...(limit.tools ?? []).map((tool) => ({ ...base, tool })),
      ];
  }
}

/** Limit Use on a row to some tools; the row keeps Use whatever the limit. */
export function setMcpToolLimit(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  limit: ToolLimit,
): Record<string, RoleGrant> {
  return editFlat(grants, MCP_LEVEL_SCOPE.use, (flat) => {
    const allow = flat.allow.filter((s) => !cellSelectors(row, "use")(s));
    const base = rowSelector(row);
    switch (limit.kind) {
      case "all":
        if (row.kind === "all") return { ...flat, allowAll: true, allow };
        return { ...flat, allow: [...allow, base] };
      case "tools":
        return {
          ...flat,
          allowAll: row.kind === "all" ? false : flat.allowAll,
          allow: [...allow, ...limit.tools.map((tool) => ({ ...base, tool }))],
        };
      case "annotations":
        return {
          ...flat,
          allowAll: row.kind === "all" ? false : flat.allowAll,
          allow: [...allow, ...limitSelectors(base, limit)],
        };
    }
  });
}

/**
 * Limit Use on a server that gets Use from a broader row. Grants add up, so a
 * limit on the server alone could not take tools away. Instead the broader
 * Use is split: All servers becomes Use on each project (or on each server,
 * when it carries an annotation limit), a project becomes Use on each of its
 * servers, and this server gets the limit. Servers added later to a split
 * scope are no longer covered.
 */
export function splitMcpToolLimit(
  grants: Record<string, RoleGrant>,
  target: McpRow & { kind: "server" },
  limit: ToolLimit,
  servers: (McpRow & { kind: "server" })[],
): Record<string, RoleGrant> {
  const all: McpRow = { kind: "all" };
  const project: McpRow = { kind: "project", projectId: target.projectId };
  const fromAll = mcpAllows(grants, all, "use");
  const fromProject = mcpAllows(grants, project, "use");
  const allLimit = mcpToolLimit(grants, all) ?? { kind: "all" };

  let next = grants;
  if (fromAll) next = setMcpAllow(next, all, "use", false);
  if (fromProject) next = setMcpAllow(next, project, "use", false);

  /** Give a row Use with a limit, keeping any Use it already had. */
  const grantUse = (row: McpRow, rowLimit: ToolLimit) => {
    const own = mcpToolLimit(next, row);
    if (own?.kind === "all") return;
    if (!own || rowLimit.kind === "all") {
      next = setMcpToolLimit(next, row, rowLimit);
      return;
    }
    // Both limited: keep the server's own rows and add the broader ones.
    const extra = limitSelectors(rowSelector(row), rowLimit);
    next = editFlat(next, MCP_LEVEL_SCOPE.use, (flat) => ({
      ...flat,
      allow: [...flat.allow, ...extra],
    }));
  };

  if (fromAll) {
    const projectIds = new Set(servers.map((row) => row.projectId));
    for (const projectId of projectIds) {
      // A project row can only hold Use on every tool.
      if (projectId !== target.projectId && allLimit.kind === "all") {
        grantUse({ kind: "project", projectId }, allLimit);
      }
    }
  }
  for (const row of servers) {
    if (row.serverId === target.serverId) continue;
    if (mcpAllows(next, { kind: "project", projectId: row.projectId }, "use")) {
      continue;
    }
    const inProject = row.projectId === target.projectId;
    if (inProject && fromProject) grantUse(row, { kind: "all" });
    else if (fromAll && (inProject || allLimit.kind !== "all")) {
      grantUse(row, allLimit);
    }
  }
  return setMcpToolLimit(next, target, limit);
}

/**
 * Limit Use on a row. A server that also gets Use from a row above splits
 * that row, whether or not it has Use of its own; otherwise the broader Use
 * would still reach every tool.
 */
export function limitMcpUse(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  limit: ToolLimit,
  servers: (McpRow & { kind: "server" })[],
): Record<string, RoleGrant> {
  if (row.kind !== "server") return setMcpToolLimit(grants, row, limit);
  const inherited =
    mcpAllows(grants, { kind: "all" }, "use") ||
    mcpAllows(grants, { kind: "project", projectId: row.projectId }, "use");
  return inherited
    ? splitMcpToolLimit(grants, row, limit, servers)
    : setMcpToolLimit(grants, row, limit);
}

/** Take back every MCP grant and block, including Create and other rules. */
export function clearMcp(
  grants: Record<string, RoleGrant>,
): Record<string, RoleGrant> {
  let next = withGrant(grants, MCP_CREATE_SCOPE, undefined);
  for (const level of LEVELS) {
    next = withGrant(next, MCP_LEVEL_SCOPE[level], undefined);
  }
  return next;
}

/** Add or remove a block on every tool carrying a given annotation on a row. */
export function setMcpDispositionBlocked(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  disposition: Disposition,
  on: boolean,
): Record<string, RoleGrant> {
  return editFlat(grants, MCP_LEVEL_SCOPE.use, (flat) => {
    const deny = flat.deny.filter(
      (s) =>
        !(isRowSelector(s, row) && !s.tool && s.disposition === disposition),
    );
    return {
      ...flat,
      deny: on ? [...deny, { ...rowSelector(row), disposition }] : deny,
    };
  });
}

/** Whether a row carries any annotation-based tool block on Connect. */
export function mcpBlockedDispositions(
  grants: Record<string, RoleGrant>,
  row: McpRow,
): Disposition[] {
  return flatten(grants[MCP_LEVEL_SCOPE.use])
    .deny.filter((s) => isRowSelector(s, row) && !s.tool && !!s.disposition)
    .flatMap((s) => (s.disposition ? [s.disposition] : []));
}

// ─── Creating servers ───────────────────────────────────────────────────────

const MCP_CREATE_SCOPE = "mcp:create" as Scope;

/**
 * Whether the role itself lets its holders add servers on this row. A new
 * server has no id to name, so only All servers and project rows carry it.
 */
export function mcpCreateAllows(
  grants: Record<string, RoleGrant>,
  row: McpRow,
): boolean {
  if (row.kind === "server") return false;
  const flat = flatten(grants[MCP_CREATE_SCOPE]);
  if (row.kind === "all" && flat.allowAll) return true;
  return flat.allow.some((s) => isPlainRowSelector(s, row));
}

/** Let the role add servers on an All servers or project row, or stop it. */
export function setMcpCreate(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  on: boolean,
): Record<string, RoleGrant> {
  if (row.kind === "server") return grants;
  return editFlat(grants, MCP_CREATE_SCOPE, (flat) => {
    const allow = flat.allow.filter((s) => !isPlainRowSelector(s, row));
    if (row.kind === "all") return { ...flat, allowAll: on, allow };
    return { ...flat, allow: on ? [...allow, rowSelector(row)] : allow };
  });
}

/** A stored MCP row the matrix has no cell for. */
export interface OtherMcpRule {
  key: string;
  level: Level;
  blocked: boolean;
  selector: Selector;
}

/**
 * Every MCP row the matrix cannot show, given the rows it does show. A row for
 * a server no longer listed (deleted, or its MCP switched off) is one of them.
 */
export function otherMcpRules(
  grants: Record<string, RoleGrant>,
  rows: McpRow[],
  /** Rows drawn without a Connect cell, such as gateways (View and Manage only). */
  viewOnly: ReadonlySet<string> = new Set(),
): OtherMcpRule[] {
  const result: OtherMcpRule[] = [];
  for (const level of LEVELS) {
    const flat = flatten(grants[MCP_LEVEL_SCOPE[level]]);
    const shown = (s: Selector, blocked: boolean) =>
      rows.some((row) =>
        blocked
          ? isPlainRowSelector(s, row) ||
            // A denied tool has its own row under its server.
            (level === "use" && isToolBlockSelector(s, row))
          : (level !== "use" || !viewOnly.has(mcpRowKey(row))) &&
            cellSelectors(row, level)(s),
      );
    for (const [blocked, list] of [
      [false, flat.allow],
      [true, flat.deny],
    ] as const) {
      for (const selector of list) {
        if (shown(selector, blocked)) continue;
        result.push({
          key: JSON.stringify([level, blocked, selector]),
          level,
          blocked,
          selector,
        });
      }
    }
  }
  return result;
}

export function removeOtherMcpRule(
  grants: Record<string, RoleGrant>,
  rule: OtherMcpRule,
): Record<string, RoleGrant> {
  const key = (s: Selector) => JSON.stringify([rule.level, rule.blocked, s]);
  return editFlat(grants, MCP_LEVEL_SCOPE[rule.level], (flat) =>
    rule.blocked
      ? { ...flat, deny: flat.deny.filter((s) => key(s) !== rule.key) }
      : { ...flat, allow: flat.allow.filter((s) => key(s) !== rule.key) },
  );
}

// ─── Platform areas ─────────────────────────────────────────────────────────

/**
 * One platform row group: the View and Manage levels of one catalogue
 * category, plus the permissions in it that have no level.
 */
export interface PlatformArea {
  category: string;
  /** The resource kind the level rules select, for the "Applies to" column. */
  resourceType: ResourceType;
  label: string;
  /** What the category covers, in a few words. */
  description: string;
  view?: ScopeDefinition;
  manage?: ScopeDefinition;
  /** Permissions in this category that are not a level, e.g. authorizing agents. */
  extras: ScopeDefinition[];
}

/**
 * What a category is called when its View and Manage share a row. Permission
 * names and descriptions come from the catalogue; only the category heading
 * is the dashboard's.
 */
const CATEGORY_COPY: Record<string, { label: string; description: string }> = {
  org: {
    label: "Organization",
    description: "Organization settings, members, roles and access.",
  },
  device_agent: {
    label: "Device agent",
    description: "The agent installed on members' machines.",
  },
  hooks: {
    label: "Hook events",
    description: "AI-tool hook events and telemetry sent to a project.",
  },
  project: {
    label: "Projects",
    description: "Projects and their settings.",
  },
  mcp_servers: {
    label: "MCP servers",
    description:
      "Adding servers. Access to each server is set under MCP access.",
  },
  environment: {
    label: "Environments",
    description: "Variables and secrets that servers use.",
  },
  // The role matrix gives MCP servers their own table; the agent permission
  // editor lists them under this heading.
  mcp: {
    label: "MCP servers",
    description: "MCP servers and their tools",
  },
  skill: { label: "Skills", description: "Skills shared in a project." },
  plugin: { label: "Plugins", description: "Plugins published in a project." },
  assistant: { label: "Assistants", description: "Assistants in a project." },
  channels: {
    label: "Channels",
    description: "Messaging between authorized instances.",
  },
  session: {
    label: "Agent sessions",
    description: "Other members' session transcripts.",
  },
  team_memory: {
    label: "Team memory",
    description: "The project's shared memory of sessions and memos.",
  },
  inference: {
    label: "Inference",
    description: "Run model inference without reading transcripts.",
  },
  log: {
    label: "Tool logs",
    description: "Tool arguments, results and prompt text.",
  },
  agent: { label: "Agents", description: "Agents and their settings." },
  workload: {
    label: "Workload identities",
    description: "Which workloads can act as which agents.",
  },
};

/**
 * Per-scope card grouping overrides so distinct product concepts do not share
 * a card (e.g., Channels separate from Projects, Device agent and Hook events
 * separate from Organization, Team memory separate from Agent sessions, and
 * Create MCP servers as its own card under Projects).
 */
const SCOPE_AREA_OVERRIDE: Record<string, string> = {
  "device_agent:sync": "device_agent",
  "device_agent:authorize": "device_agent",
  "org:hooks_ingest": "hooks",
  "channels:connect": "channels",
  "channels:admin": "channels",
  "channels:read_all": "channels",
  "memory:read": "team_memory",
  "memory:write": "team_memory",
  "mcp:create": "mcp_servers",
};

export interface PlatformTabGroup {
  id: string;
  title: string;
  description: string;
  areas: PlatformArea[];
}

const TAB_GROUP_SPECS: {
  id: string;
  title: string;
  description: string;
  categories: readonly string[];
}[] = [
  {
    id: "organization",
    title: "Organization",
    description: "Settings that span every project.",
    categories: ["org", "device_agent", "hooks"],
  },
  {
    id: "projects",
    title: "Projects",
    description:
      "Projects and what they contain. Each can be narrowed to some projects.",
    categories: [
      "project",
      "mcp_servers",
      "environment",
      "skill",
      "plugin",
      "assistant",
      "channels",
      "inference",
    ],
  },
  {
    id: "agents",
    title: "Agents",
    description: "Agents, the workloads that act as them, and their owners.",
    categories: ["agent", "workload"],
  },
  {
    id: "activity",
    title: "Other members' activity",
    description: "Reading what other members did. Everyone keeps their own.",
    categories: ["session", "log", "team_memory"],
  },
];

/**
 * Arrange platform areas into the editor's four tabs, ordering cards within
 * each tab to match the product grouping. Any unknown category from the server
 * still shows up under Organization so new scopes are never dropped.
 */
export function groupPlatformAreas(areas: PlatformArea[]): PlatformTabGroup[] {
  const byCategory = new Map(areas.map((area) => [area.category, area]));
  const placed = new Set<string>();
  const groups: PlatformTabGroup[] = TAB_GROUP_SPECS.map((spec) => {
    const groupAreas: PlatformArea[] = [];
    for (const category of spec.categories) {
      const area = byCategory.get(category);
      if (area) {
        groupAreas.push(area);
        placed.add(category);
      }
    }
    return {
      id: spec.id,
      title: spec.title,
      description: spec.description,
      areas: groupAreas,
    };
  });
  const unplaced = areas.filter((area) => !placed.has(area.category));
  if (unplaced.length > 0) {
    groups[0]!.areas.push(...unplaced);
  }
  return groups.filter((group) => group.areas.length > 0);
}

export function categoryCopy(category: string): {
  label: string;
  description: string;
} {
  const copy = CATEGORY_COPY[category];
  if (copy) return copy;
  const words = category.replace(/_/g, " ");
  return {
    label: words.charAt(0).toUpperCase() + words.slice(1),
    description: "",
  };
}

/**
 * Categories the matrix has no rows for. MCP servers have their own table;
 * auth clients are provisioned, not edited; risk policy grants are written by
 * the risk policy surface and the role endpoints reject them. Grants of these
 * stay in the form as stored, so Reset and Save never touch them.
 */
const OWN_TABLE_CATEGORIES = new Set(["mcp", "mcp_auth_client", "risk_policy"]);

function scopeAction(slug: string): string {
  return slug.slice(slug.indexOf(":") + 1);
}

/**
 * Group the permissions a role can hold into platform rows, one per catalogue
 * category in catalogue order. View is the category's read permission and
 * Manage is whichever permission the server says includes it; a category
 * whose only permission is a write (plugins) is an extra, not a row with an
 * empty View column. MCP is its own table.
 */
export function platformAreas(scopes: ScopeDefinition[]): PlatformArea[] {
  const byCategory = new Map<string, ScopeDefinition[]>();
  for (const scope of scopes) {
    const category = SCOPE_AREA_OVERRIDE[scope.slug] ?? scope.category;
    if (
      scope.visibility !== "user_visible" ||
      scope.slug.includes(":blocked_") ||
      OWN_TABLE_CATEGORIES.has(category)
    ) {
      continue;
    }
    const inCategory = byCategory.get(category) ?? [];
    inCategory.push(scope);
    byCategory.set(category, inCategory);
  }
  return [...byCategory].map(([category, inCategory]) => {
    const view = inCategory.find((s) => scopeAction(s.slug) === "read");
    const manage = view
      ? inCategory.find(
          (s) => s !== view && (s.subScopes ?? []).includes(view.slug),
        )
      : undefined;
    const levels = [view, manage].filter((s) => s !== undefined);
    const copy = categoryCopy(category);
    return {
      category,
      resourceType: (view ?? inCategory[0]!).resourceType as ResourceType,
      label: copy.label,
      description: copy.description,
      view,
      manage,
      extras: inCategory.filter((s) => !levels.includes(s)),
    };
  });
}

/** What a level of the MCP table lets a role do, in the catalogue's words. */
export function mcpLevelDescription(
  scopes: ScopeDefinition[],
  level: Level,
): string | undefined {
  return scopes.find((scope) => scope.slug === MCP_LEVEL_SCOPE[level])
    ?.description;
}

/**
 * The levels of the MCP table that a level's permission includes, as the
 * server describes it: Manage includes View; neither includes Connect.
 */
export function mcpLevelIncludes(
  scopes: ScopeDefinition[],
  level: Level,
): Level[] {
  const catalogue = scopeCatalogue(scopes);
  const closure = new Set(scopeClosure(catalogue, MCP_LEVEL_SCOPE[level]));
  return LEVELS.filter(
    (other) => other !== level && closure.has(MCP_LEVEL_SCOPE[other]),
  );
}

export function platformAllows(
  grants: Record<string, RoleGrant>,
  scope: string,
): boolean {
  return (grants[scope]?.rules ?? []).some((r) => r.effect === "allow");
}

/** Where a permission is granted: null is everywhere, undefined is nowhere. */
export type Coverage = Selector[] | null | undefined;

/** Everything the role's grants of one or more permissions add up to. */
export function platformCoverage(
  grants: Record<string, RoleGrant>,
  ...scopes: string[]
): Coverage {
  const allows = scopes
    .flatMap((scope) => grants[scope]?.rules ?? [])
    .filter((r) => r.effect === "allow");
  if (allows.length === 0) return undefined;
  const byIdentity = new Map<string, Selector>();
  for (const rule of allows) {
    if (rule.selectors === null) return null;
    for (const s of rule.selectors) byIdentity.set(selectorIdentity(s), s);
  }
  return [...byIdentity.values()];
}

/** Grant a permission on just these, or nowhere when empty. Blocks stay. */
export function setPlatformSelectors(
  grants: Record<string, RoleGrant>,
  scope: Scope,
  selectors: Selector[],
): Record<string, RoleGrant> {
  const rules = (grants[scope]?.rules ?? []).filter((r) => r.effect === "deny");
  if (selectors.length > 0) {
    rules.unshift({ id: crypto.randomUUID(), effect: "allow", selectors });
  }
  return withGrant(
    grants,
    scope,
    rules.length > 0 ? { scope, rules } : undefined,
  );
}

/** Whether `outer` already reaches everything `inner` does. */
export function coverageIncludes(outer: Coverage, inner: Coverage): boolean {
  if (inner === undefined || outer === null) return true;
  if (outer === undefined || inner === null) return false;
  const held = new Set(outer.map(selectorIdentity));
  return inner.every((s) => held.has(selectorIdentity(s)));
}

/**
 * Where View reaches past Manage, which already includes View wherever it
 * applies. Undefined when Manage is off or View adds nothing to it.
 */
export function viewBeyondManage(
  grants: Record<string, RoleGrant>,
  area: PlatformArea,
): Coverage {
  if (!area.view || !area.manage) return undefined;
  const manage = platformCoverage(grants, area.manage.slug);
  if (manage === undefined) return undefined;
  const view = platformCoverage(grants, area.view.slug);
  return coverageIncludes(manage, view) ? undefined : view;
}

/**
 * Reconcile View allow rules that Manage already covers against a baseline.
 *
 * Stored roles (such as the built-in Admin role) often hold both a View scope
 * (e.g. `org:read`) and the Manage scope that includes it (`org:admin`).
 * Because Manage locks View in the UI, toggling Manage off and back on drops
 * the redundant View rule, leaving a phantom unsaved change even though every
 * toggle matches the saved role. Conversely, adding a View rule while Manage is
 * narrowed and then widening Manage to cover it traps a redundant View rule
 * behind a locked control.
 *
 * When Manage covers every current View allow on a pair, align the View allows
 * with the baseline when the baseline's View allows are also covered by Manage
 * (or drop them otherwise). Denies and View grants that reach beyond Manage are
 * never touched.
 */
export function reconcileImpliedViewGrants(
  grants: Record<string, RoleGrant>,
  baseline: Record<string, RoleGrant>,
  scopes: ScopeDefinition[],
): Record<string, RoleGrant> {
  const pairs: Array<{ view: Scope; manage: Scope }> = [];
  for (const area of platformAreas(scopes)) {
    if (area.view && area.manage) {
      pairs.push({
        view: area.view.slug as Scope,
        manage: area.manage.slug as Scope,
      });
    }
  }
  const mcpWrite = scopes.find((s) => s.slug === MCP_LEVEL_SCOPE.manage);
  if (mcpWrite?.subScopes?.includes(MCP_LEVEL_SCOPE.view)) {
    pairs.push({ view: MCP_LEVEL_SCOPE.view, manage: MCP_LEVEL_SCOPE.manage });
  }

  let next = grants;
  for (const { view, manage } of pairs) {
    const manageCov = platformCoverage(next, manage);
    if (manageCov === undefined) continue;
    const currentViewCov = platformCoverage(next, view);
    if (!coverageIncludes(manageCov, currentViewCov)) continue;

    const baselineAllowRules = (baseline[view]?.rules ?? []).filter(
      (r) => r.effect === "allow",
    );
    const baselineCovered =
      baselineAllowRules.length > 0 &&
      coverageIncludes(manageCov, platformCoverage(baseline, view));
    const currentDenies = (next[view]?.rules ?? []).filter(
      (r) => r.effect === "deny",
    );
    const nextAllows = baselineCovered ? baselineAllowRules : [];
    const nextRules = [...nextAllows, ...currentDenies];
    if (!next[view] && nextRules.length === 0) continue;
    next = withGrant(
      next,
      view,
      nextRules.length > 0 ? { scope: view, rules: nextRules } : undefined,
    );
  }
  return next;
}

/** Grant a permission everywhere, or take every grant of it back. Blocks stay. */
export function setPlatformAllow(
  grants: Record<string, RoleGrant>,
  scope: Scope,
  on: boolean,
): Record<string, RoleGrant> {
  const rules = (grants[scope]?.rules ?? []).filter((r) => r.effect === "deny");
  if (on) {
    rules.unshift({
      id: crypto.randomUUID(),
      effect: "allow",
      selectors: null,
    });
  }
  return withGrant(
    grants,
    scope,
    rules.length > 0 ? { scope, rules } : undefined,
  );
}

/** "all" when the scope is blocked everywhere, "some" when only in places. */
export function platformBlock(
  grants: Record<string, RoleGrant>,
  scope: string | undefined,
): "all" | "some" | null {
  if (!scope) return null;
  const denies = (grants[scope]?.rules ?? []).filter(
    (r) => r.effect === "deny",
  );
  if (denies.some((r) => r.selectors === null)) return "all";
  return denies.length > 0 ? "some" : null;
}

const isBlockEverywhere = (rule: ScopeRule) =>
  rule.effect === "deny" && rule.selectors === null;

/** Take back a block everywhere on one permission. Narrower blocks stay. */
export function unblockPlatformScope(
  grants: Record<string, RoleGrant>,
  scope: Scope,
): Record<string, RoleGrant> {
  const rules = (grants[scope]?.rules ?? []).filter(
    (r) => !isBlockEverywhere(r),
  );
  return withGrant(
    grants,
    scope,
    rules.length > 0 ? { scope, rules } : undefined,
  );
}

/**
 * The Blocked column for a platform row. A block on View also blocks Manage
 * (scopeExpansions), so blocking stores on View alone and takes back what the
 * row grants; unblocking takes back the blocks everywhere on both. Blocks on
 * some projects stay either way.
 */
export function setPlatformBlocked(
  grants: Record<string, RoleGrant>,
  area: PlatformArea,
  on: boolean,
): Record<string, RoleGrant> {
  let next = grants;
  for (const def of [area.view, area.manage]) {
    if (!def) continue;
    const scope = def.slug as Scope;
    next = unblockPlatformScope(next, scope);
    if (!on) continue;
    const rules = (next[scope]?.rules ?? []).filter((r) => r.effect === "deny");
    next = withGrant(
      next,
      scope,
      rules.length > 0 ? { scope, rules } : undefined,
    );
  }
  const target = (area.view ?? area.manage)?.slug as Scope | undefined;
  if (on && target) {
    next = blockEverywhere(next, target);
  }
  return next;
}

/**
 * The Blocked column for a single permission that has no levels. Blocking
 * takes back what the row grants and stores a block everywhere; unblocking
 * takes the block back. Blocks on some projects stay either way.
 */
export function setPlatformScopeBlocked(
  grants: Record<string, RoleGrant>,
  scope: Scope,
  on: boolean,
): Record<string, RoleGrant> {
  let next = unblockPlatformScope(grants, scope);
  if (!on) return next;
  const rules = (next[scope]?.rules ?? []).filter((r) => r.effect === "deny");
  next = withGrant(
    next,
    scope,
    rules.length > 0 ? { scope, rules } : undefined,
  );
  return blockEverywhere(next, scope);
}

/**
 * Add a deny rule on one platform scope, either everywhere (`selectors === null`)
 * or on specific project selectors. Preserves any existing allows so lifting the
 * exclusion later restores the role's original configuration.
 */
export function addPlatformScopeDeny(
  grants: Record<string, RoleGrant>,
  scope: Scope,
  selectors: Selector[] | null,
): Record<string, RoleGrant> {
  const existing = grants[scope]?.rules ?? [];
  if (selectors === null) {
    if (existing.some(isBlockEverywhere)) return grants;
    return withGrant(grants, scope, {
      scope,
      rules: [
        ...existing,
        { id: crypto.randomUUID(), effect: "deny", selectors: null },
      ],
    });
  }
  return withGrant(grants, scope, {
    scope,
    rules: [
      ...existing,
      { id: crypto.randomUUID(), effect: "deny", selectors },
    ],
  });
}

/**
 * Remove one platform deny rule (or one selector from a multi-selector deny rule)
 * without touching any allows or sibling deny rules.
 */
export function removePlatformDenyRule(
  grants: Record<string, RoleGrant>,
  scope: Scope,
  ruleIndex: number,
  selectorIndex?: number,
): Record<string, RoleGrant> {
  const grant = grants[scope];
  if (!grant) return grants;
  const target = grant.rules[ruleIndex];
  if (!target || target.effect !== "deny") return grants;
  let rules: ScopeRule[];
  if (
    selectorIndex !== undefined &&
    target.selectors &&
    target.selectors.length > 1
  ) {
    const nextSelectors = target.selectors.filter(
      (_, i) => i !== selectorIndex,
    );
    rules = grant.rules.map((r, i) =>
      i === ruleIndex ? { ...r, selectors: nextSelectors } : r,
    );
  } else {
    rules = grant.rules.filter((_, i) => i !== ruleIndex);
  }
  return withGrant(
    grants,
    scope,
    rules.length > 0 ? { scope, rules } : undefined,
  );
}

/**
 * Lift an area-level exclusion row without removing separate Manage exclusions
 * when the area has a View scope.
 */
export function unblockPlatformAreaRow(
  grants: Record<string, RoleGrant>,
  area: PlatformArea,
): Record<string, RoleGrant> {
  let next = grants;
  const primary = area.view ?? area.manage;
  if (primary) {
    next = unblockPlatformScope(next, primary.slug as Scope);
  }
  for (const scope of blockableExtras(area)) {
    next = unblockPlatformScope(next, scope.slug as Scope);
  }
  return next;
}

function blockEverywhere(
  grants: Record<string, RoleGrant>,
  scope: Scope,
): Record<string, RoleGrant> {
  return withGrant(grants, scope, {
    scope,
    rules: [
      ...(grants[scope]?.rules ?? []),
      { id: crypto.randomUUID(), effect: "deny", selectors: null },
    ],
  });
}

/** Take back every platform grant and block, extras included. */
export function clearPlatform(
  grants: Record<string, RoleGrant>,
  areas: PlatformArea[],
): Record<string, RoleGrant> {
  let next = grants;
  for (const area of areas) {
    for (const def of [area.view, area.manage, ...area.extras]) {
      if (def) next = withGrant(next, def.slug as Scope, undefined);
    }
  }
  return next;
}

// ─── Platform levels ────────────────────────────────────────────────────────

/** The one level a platform area's card shows: Manage includes View. */
export type PlatformLevel = "none" | "view" | "manage";

export function platformLevel(
  grants: Record<string, RoleGrant>,
  area: PlatformArea,
): PlatformLevel {
  if (area.manage && platformAllows(grants, area.manage.slug)) return "manage";
  if (area.view && platformAllows(grants, area.view.slug)) return "view";
  return "none";
}

/**
 * Move an area to one level. Where the level applies moves with it, so a
 * role narrowed to two projects stays narrowed when View becomes Manage.
 * Blocks stay where they are stored.
 */
export function setPlatformLevel(
  grants: Record<string, RoleGrant>,
  area: PlatformArea,
  level: PlatformLevel,
): Record<string, RoleGrant> {
  const current = platformLevel(grants, area);
  if (current === level) return grants;
  const currentDef = current === "none" ? undefined : area[current];
  const carried = (
    currentDef ? (grants[currentDef.slug]?.rules ?? []) : []
  ).filter((r) => r.effect === "allow");
  let next = grants;
  for (const key of ["view", "manage"] as const) {
    const def = area[key];
    if (!def) continue;
    const scope = def.slug as Scope;
    const denies = (next[scope]?.rules ?? []).filter(
      (r) => r.effect === "deny",
    );
    const allows: ScopeRule[] =
      key !== level
        ? []
        : carried.length > 0
          ? carried.map((rule) => ({ ...rule, id: crypto.randomUUID() }))
          : [{ id: crypto.randomUUID(), effect: "allow", selectors: null }];
    const rules = [...allows, ...denies];
    next = withGrant(
      next,
      scope,
      rules.length > 0 ? { scope, rules } : undefined,
    );
  }
  return next;
}

/** The permissions of an area that a deny can be stored for. */
function blockableExtras(area: PlatformArea): ScopeDefinition[] {
  return area.extras.filter((scope) => !!scope.exclusionScope);
}

/** Whether the area can be denied as a whole. */
export function platformAreaBlockable(area: PlatformArea): boolean {
  if (area.view || area.manage) {
    return !!(area.view?.exclusionScope ?? area.manage?.exclusionScope);
  }
  return blockableExtras(area).length > 0;
}

/** Whether the role denies the area as a whole. */
export function platformAreaDenied(
  grants: Record<string, RoleGrant>,
  area: PlatformArea,
): boolean {
  const level = area.view ?? area.manage;
  if (level) return platformBlock(grants, level.slug) === "all";
  const extras = blockableExtras(area);
  return (
    extras.length > 0 &&
    extras.every((scope) => platformBlock(grants, scope.slug) === "all")
  );
}

/**
 * Deny an area as a whole, or take that deny back. An area with levels stores
 * it on View, which also blocks Manage; its single permissions that can be
 * blocked are blocked with it. Ones that cannot be blocked stay as they are.
 */
export function setPlatformAreaDenied(
  grants: Record<string, RoleGrant>,
  area: PlatformArea,
  on: boolean,
): Record<string, RoleGrant> {
  // The area's single permissions go with it: a card that says Denied must
  // not leave one of them granted underneath.
  let next =
    area.view || area.manage ? setPlatformBlocked(grants, area, on) : grants;
  for (const scope of blockableExtras(area)) {
    next = setPlatformScopeBlocked(next, scope.slug as Scope, on);
  }
  return next;
}

/** Gateways are drawn with a View cell only: Connect is checked on members. */
export function viewOnlyRows(rowViews: McpRowView[]): Set<string> {
  return new Set(
    rowViews
      .filter((view) => view.server?.gateway)
      .map((view) => mcpRowKey(view.row)),
  );
}

// ─── Explicit denies ────────────────────────────────────────────────────────

/** One standing refusal the role stores, as the editor lists it. */
export type RoleDeny =
  /** Levels denied on a matrix row; every level is a deny of the row. */
  | { kind: "mcp-row"; key: string; row: McpRow; levels: Level[] }
  | {
      kind: "mcp-tool";
      key: string;
      row: McpRow & { kind: "server" };
      tool: string;
    }
  /** A stored MCP block the matrix has no row for. */
  | { kind: "mcp-other"; key: string; rule: OtherMcpRule }
  | { kind: "area"; key: string; area: PlatformArea }
  /** One permission blocked everywhere, where its area is not denied. */
  | { kind: "scope"; key: string; area: PlatformArea; scope: ScopeDefinition }
  /** A block narrowed to some projects or resources. */
  | {
      kind: "rule";
      key: string;
      area: PlatformArea;
      scope: ScopeDefinition;
      ruleIndex: number;
      /** Index within `rule.selectors` when a saved multi-selector deny is split per target. */
      selectorIndex?: number;
      rule: ScopeRule;
    };

/**
 * Every deny the role stores. `rows` is the matrix's rows, or null while the
 * server inventory is still loading: MCP denies wait for it, since a block is
 * only "other" once its server is known to be missing.
 */
export function roleDenies(
  grants: Record<string, RoleGrant>,
  rows: McpRow[] | null,
  areas: PlatformArea[],
  /** Rows drawn with a View cell only, such as gateways. */
  viewOnly: ReadonlySet<string> = new Set(),
): RoleDeny[] {
  const result: RoleDeny[] = [];
  for (const row of rows ?? []) {
    const levels = LEVELS.filter((level) => mcpBlocks(grants, row, level));
    const key = mcpRowKey(row);
    // Partial row blocks list each level on its own so removing one level
    // never lifts a sibling level's exclusion.
    if (levels.length > 0 && levels.length < LEVELS.length) {
      for (const level of levels) {
        result.push({
          kind: "mcp-row",
          key: `row:${key}:${level}`,
          row,
          levels: [level],
        });
      }
    } else if (levels.length > 0) {
      result.push({ kind: "mcp-row", key: `row:${key}`, row, levels });
    }
    if (row.kind !== "server") continue;
    for (const tool of mcpBlockedTools(grants, row)) {
      result.push({
        kind: "mcp-tool",
        key: `tool:${row.serverId}:${tool}`,
        row,
        tool,
      });
    }
  }
  if (rows) {
    for (const rule of otherMcpRules(grants, rows, viewOnly)) {
      if (rule.blocked) {
        result.push({ kind: "mcp-other", key: `other:${rule.key}`, rule });
      }
    }
  }
  for (const area of areas) {
    const denied = platformAreaDenied(grants, area);
    if (denied) {
      result.push({ kind: "area", key: `area:${area.category}`, area });
    }
    // The area's deny is stored on its lowest level, or on every single
    // permission of an area without levels: those are the deny above.
    const whole = new Set<ScopeDefinition>(
      !denied
        ? []
        : [area.view ?? area.manage, ...blockableExtras(area)].filter(
            (scope) => scope !== undefined,
          ),
    );
    for (const scope of [area.view, area.manage, ...area.extras]) {
      if (!scope) continue;
      (grants[scope.slug]?.rules ?? []).forEach((rule, ruleIndex) => {
        if (rule.effect !== "deny") return;
        if (rule.selectors === null) {
          if (whole.has(scope)) return;
          result.push({
            kind: "scope",
            key: `scope:${scope.slug}`,
            area,
            scope,
          });
          return;
        }
        if (rule.selectors && rule.selectors.length > 1) {
          rule.selectors.forEach((selector, selectorIndex) => {
            result.push({
              kind: "rule",
              key: `rule:${scope.slug}:${rule.id}:${selectorIndex}`,
              area,
              scope,
              ruleIndex,
              selectorIndex,
              rule: { ...rule, selectors: [selector] },
            });
          });
          return;
        }
        result.push({
          kind: "rule",
          key: `rule:${scope.slug}:${rule.id}`,
          area,
          scope,
          ruleIndex,
          rule,
        });
      });
    }
  }
  return result;
}

/** "1 exclusion" / "3 exclusions", for section summaries. */
export function exclusionCountLabel(count: number): string {
  return count === 1 ? "1 exclusion" : `${count} exclusions`;
}

/**
 * Give a row Connect on the tools a limit names, on top of any Connect it
 * already has: a server limited to two tools keeps them and gains the rest.
 */
function addUseLimit(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  limit: ToolLimit,
): Record<string, RoleGrant> {
  const own = mcpToolLimit(grants, row);
  if (own?.kind === "all") return grants;
  if (!own || limit.kind === "all") return setMcpToolLimit(grants, row, limit);
  const extra = limitSelectors(rowSelector(row), limit);
  return editFlat(grants, MCP_LEVEL_SCOPE.use, (flat) => ({
    ...flat,
    allow: [...flat.allow, ...extra],
  }));
}

/**
 * Take one level away from a row that gets it from a wider row. Grants add
 * up, so nothing stored on the row itself could take it away: the wider
 * grant is split instead. A grant on every server becomes one on each other
 * project, and a grant on a project becomes one on each of its other
 * servers. Servers and projects added later are no longer covered by a
 * grant that was split.
 */
export function excludeMcpRow(
  grants: Record<string, RoleGrant>,
  row: McpRow,
  level: Level,
  rows: McpRow[],
): Record<string, RoleGrant> {
  if (row.kind === "all") return setMcpAllow(grants, row, level, false);
  const servers = rows.filter((r) => r.kind === "server");
  // Connect can be limited to some tools, which the split has to carry.
  if (level === "use" && row.kind === "server") {
    return splitMcpToolLimit(
      grants,
      row,
      { kind: "tools", tools: [] },
      servers,
    );
  }
  const all: McpRow = { kind: "all" };
  const project: McpRow = { kind: "project", projectId: row.projectId };
  const fromAll = mcpAllows(grants, all, level);
  const fromProject = mcpAllows(grants, project, level);
  const allLimit: ToolLimit = (level === "use"
    ? mcpToolLimit(grants, all)
    : null) ?? { kind: "all" };

  let next = grants;
  if (fromAll) {
    next = setMcpAllow(next, all, level, false);
    for (const other of rows) {
      if (other.kind !== "project" || other.projectId === row.projectId) {
        continue;
      }
      if (mcpAllows(next, other, level)) continue;
      // A project row holds a level on every tool; a narrower Connect goes
      // on each of its servers instead.
      if (allLimit.kind === "all") {
        next = setMcpAllow(next, other, level, true);
        continue;
      }
      for (const server of servers) {
        if (server.projectId !== other.projectId) continue;
        next = addUseLimit(next, server, allLimit);
      }
    }
  }
  if (row.kind === "project") {
    return fromProject ? setMcpAllow(next, row, level, false) : next;
  }
  // A server: its project's grant, own or just handed down, moves to the
  // project's other servers.
  if (fromAll || fromProject) {
    next = setMcpAllow(next, project, level, false);
    for (const server of servers) {
      if (
        server.projectId !== row.projectId ||
        server.serverId === row.serverId
      ) {
        continue;
      }
      if (!mcpAllows(next, server, level)) {
        next = setMcpAllow(next, server, level, true);
      }
    }
  }
  return setMcpAllow(next, row, level, false);
}

/** Counts a project's servers; its gateways are counted in their own group. */
function serverCountLabel(servers: Server[]): string {
  const count = servers.filter((server) => !server.gateway).length;
  return count === 1 ? "1 server" : `${count} servers`;
}
