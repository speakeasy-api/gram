import type { ResourceAudienceEntry } from "@gram/client/models/components/resourceaudienceentry.js";
import type { SetResourceAudienceEntry } from "@gram/client/models/components/setresourceaudienceentry.js";
import {
  withRule,
  type AudienceRule,
} from "@/pages/mcp/access/manageAccessState";
import {
  agentConnectBlocker,
  type AudienceLevel,
} from "@/pages/mcp/access/serverAudience";

type NewServerAccessLevel = "Use" | "View" | "Manage" | "Manage and use";

export interface NewServerAccessRow {
  key: string;
  name: string;
  kind: string;
  level: NewServerAccessLevel;
  /** Set when the rule reaches only some of the server's tools. */
  narrowed?: boolean;
}

const LEVEL_RULES: Record<NewServerAccessLevel, AudienceLevel[]> = {
  Use: ["use"],
  View: ["view"],
  Manage: ["manage"],
  "Manage and use": ["manage", "use"],
};

function canUse(level: NewServerAccessLevel): boolean {
  return LEVEL_RULES[level].includes("use");
}

/**
 * The rules on every server in the project, one row per principal, as they
 * will reach a server created now. A block on every server takes its level
 * away from that principal, and a block held by everyone takes it from every
 * row: a rule on every server names no server, so it never outranks a block.
 * Manage includes view, so a block on managing leaves view. A row is marked
 * narrowed when its Use reaches only some tools, by its own narrowing or by a
 * block on some tools.
 */
export function everyServerRows(
  entries: ResourceAudienceEntry[],
): NewServerAccessRow[] {
  const rules = entries.filter((entry) => entry.appliesTo === "all_resources");
  const everyone = rules.filter((entry) => entry.kind === "everyone");
  const byPrincipal = new Map<
    string,
    { entry: ResourceAudienceEntry; granted: Set<string>; narrowed: boolean }
  >();
  for (const entry of rules) {
    const current = byPrincipal.get(entry.principalUrn) ?? {
      entry,
      granted: new Set<string>(),
      narrowed: false,
    };
    byPrincipal.set(entry.principalUrn, current);
    if (isBlock(entry)) continue;
    current.granted.add(entry.level);
    if (entry.level === "manage") current.granted.add("view");
    if (isNarrowed(entry)) current.narrowed = true;
  }
  for (const current of byPrincipal.values()) {
    const blocks = [
      ...rules.filter(
        (entry) => entry.principalUrn === current.entry.principalUrn,
      ),
      ...everyone,
    ].filter(isBlock);
    for (const block of blocks) {
      if (isNarrowed(block)) {
        if (block.level === "blocked") current.narrowed = true;
        continue;
      }
      if (block.level === "blocked") current.granted.delete("use");
      if (block.level === "blocked_manage") current.granted.delete("manage");
      if (block.level === "blocked_view") {
        current.granted.delete("view");
        current.granted.delete("manage");
      }
    }
  }
  return [...byPrincipal.values()].flatMap(({ entry, granted, narrowed }) => {
    const level = levelOf(granted);
    if (!level) return [];
    return [
      {
        key: entry.principalUrn,
        name: entry.displayName,
        kind: entry.kind,
        level,
        narrowed: canUse(level) && narrowed,
      },
    ];
  });
}

/** The level pickers of the create-time Access section. */
export type NewServerAccessPicker = "use" | "view" | "manage";

export type NewServerAccessPicked = Record<NewServerAccessPicker, string[]>;

/** One principal picked on the form, with every level it was picked for. */
export interface NewServerAccessPick {
  key: string;
  kind: string;
  levels: AudienceLevel[];
}

/**
 * The principals picked in the Use, View and Manage boxes, one entry each. The
 * creator is left out: the create call writes their own grant.
 */
export function accessPicks(
  picked: NewServerAccessPicked,
  creatorKey: string,
): NewServerAccessPick[] {
  const byKey = new Map<string, NewServerAccessPick>();
  for (const level of ["use", "view", "manage"] as const) {
    for (const key of picked[level]) {
      if (key === creatorKey) continue;
      const pick = byKey.get(key) ?? { key, kind: kindOf(key), levels: [] };
      if (!pick.levels.includes(level)) pick.levels.push(level);
      byKey.set(key, pick);
    }
  }
  return [...byKey.values()];
}

function kindOf(principalUrn: string): string {
  return principalUrn.split(":", 1)[0] ?? "unknown";
}

/**
 * Whether nobody would be able to connect to a server created now. Use from a
 * rule on every server counts once its blocks are applied. Agents never count:
 * an agent can only connect where its owner can, so a person must reach it. Use
 * picked on the form names the new server, so a person's own rule outranks a
 * block from a role or everyone, but a role's does not, and neither outranks
 * the principal's own block on every server.
 */
export function nobodyCanConnect(
  entries: ResourceAudienceEntry[],
  picks: NewServerAccessPick[],
  creatorConnects: boolean,
): boolean {
  if (creatorConnects) return false;
  if (
    everyServerRows(entries).some(
      (row) => row.kind !== "agent" && canUse(row.level),
    )
  )
    return false;
  const connectBlocked = (principalUrn: string) =>
    entries.some(
      (entry) =>
        entry.appliesTo === "all_resources" &&
        entry.level === "blocked" &&
        !isNarrowed(entry) &&
        (entry.principalUrn === principalUrn || entry.kind === "everyone"),
    );
  const ownConnectBlock = (principalUrn: string) =>
    entries.some(
      (entry) =>
        entry.appliesTo === "all_resources" &&
        entry.level === "blocked" &&
        !isNarrowed(entry) &&
        entry.principalUrn === principalUrn,
    );
  return !picks.some(
    (pick) =>
      pick.kind !== "agent" &&
      pick.levels.includes("use") &&
      (pick.kind === "user"
        ? !ownConnectBlock(pick.key)
        : !connectBlocked(pick.key)),
  );
}

function isBlock(entry: ResourceAudienceEntry): boolean {
  return entry.level.startsWith("blocked");
}

function isNarrowed(entry: ResourceAudienceEntry): boolean {
  return (
    (entry.tools ?? []).length > 0 || (entry.dispositions ?? []).length > 0
  );
}

function levelOf(granted: Set<string>): NewServerAccessLevel | null {
  const manage = granted.has("manage");
  const use = granted.has("use");
  if (manage && use) return "Manage and use";
  if (manage) return "Manage";
  if (use) return "Use";
  if (granted.has("view")) return "View";
  return null;
}

/**
 * The rules to save on a server just created: the ones already naming it
 * (the creator's own, written by the create call) and one per level picked
 * for each person, role or agent.
 */
export function audienceAfterCreate(
  own: AudienceRule[],
  picks: NewServerAccessPick[],
): SetResourceAudienceEntry[] {
  let next: AudienceRule[] = own;
  let written: SetResourceAudienceEntry[] | null = null;
  for (const pick of picks) {
    for (const level of pick.levels) {
      written = withRule(next, pick.key, level);
      next = written;
    }
  }
  return written ?? [];
}

/**
 * Agents a rule on every server lets use a server created now, after blocks.
 * They are listed by name rather than as rows: the rule is the agent's own
 * setup, and what it reaches is still bounded by its owner.
 */
export function agentsUsingEveryServer(
  entries: ResourceAudienceEntry[],
): NewServerAccessRow[] {
  const blocker = agentConnectBlocker(
    entries.filter((entry) => entry.appliesTo === "all_resources"),
  );
  return everyServerRows(entries).filter(
    (row) => row.kind === "agent" && canUse(row.level) && !blocker(row.key),
  );
}

/**
 * What the create-time picker says about each agent: withheld when a role's or
 * everyone's block on every server would make a rule here do nothing, or
 * already covered by its own unnarrowed rule on every server.
 */
export function agentPickerLimits(entries: ResourceAudienceEntry[]): {
  blockedReason: (principalUrn: string) => string | undefined;
  alreadyReaches: { principalUrn: string; reason: string }[];
} {
  const everyServer = entries.filter(
    (entry) => entry.appliesTo === "all_resources",
  );
  const blocker = agentConnectBlocker(everyServer);
  return {
    blockedReason: (principalUrn) => {
      if (!principalUrn.startsWith("agent:")) return undefined;
      const by = blocker(principalUrn);
      return by ? `Blocked by ${by} on every server` : undefined;
    },
    alreadyReaches: agentsUsingEveryServer(entries)
      .filter((row) => !row.narrowed)
      .map((row) => ({
        principalUrn: row.key,
        reason: "Already can use every server in this project",
      })),
  };
}

/**
 * The rows for every-server rules, with agents' Use taken out: it is named in
 * the agents line instead, or gone when a role's or everyone's block stops
 * it. An agent's Manage or View stays as its own row.
 */
export function everyServerRulesWithoutAgentUse(
  entries: ResourceAudienceEntry[],
): NewServerAccessRow[] {
  return everyServerRows(entries).flatMap((row) => {
    if (row.kind !== "agent" || !canUse(row.level)) return [row];
    if (row.level === "Manage and use")
      return [{ ...row, level: "Manage" as const, narrowed: false }];
    return [];
  });
}
