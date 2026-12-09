import type { ResourceAudienceEntry } from "@gram/client/models/components/resourceaudienceentry.js";
import type { SetResourceAudienceEntry } from "@gram/client/models/components/setresourceaudienceentry.js";
import {
  withRule,
  type AudienceRule,
} from "@/pages/mcp/access/manageAccessState";
import type { AudienceLevel } from "@/pages/mcp/access/serverAudience";

export type NewServerAccessLevel = "Use" | "View" | "Manage" | "Manage and use";

export const NEW_SERVER_ACCESS_LEVELS: NewServerAccessLevel[] = [
  "Use",
  "View",
  "Manage",
  "Manage and use",
];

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

/**
 * Whether nobody would be able to connect to a server created now. Use from a
 * rule on every server counts once its blocks are applied. Use added on the
 * form names the new server, so a person's own rule outranks a block from a
 * role or everyone, but a role's does not, and neither outranks the
 * principal's own block on every server.
 */
export function nobodyCanConnect(
  entries: ResourceAudienceEntry[],
  added: NewServerAccessRow[],
  creatorConnects: boolean,
): boolean {
  if (creatorConnects) return false;
  if (everyServerRows(entries).some((row) => canUse(row.level))) return false;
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
  return !added.some(
    (row) =>
      canUse(row.level) &&
      (row.kind === "user"
        ? !ownConnectBlock(row.key)
        : !connectBlocked(row.key)),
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
 * for each person or role added on the form.
 */
export function audienceAfterCreate(
  own: AudienceRule[],
  added: NewServerAccessRow[],
): SetResourceAudienceEntry[] {
  let next: AudienceRule[] = own;
  let written: SetResourceAudienceEntry[] | null = null;
  for (const row of added) {
    for (const level of LEVEL_RULES[row.level]) {
      written = withRule(next, row.key, level);
      next = written;
    }
  }
  return written ?? [];
}
