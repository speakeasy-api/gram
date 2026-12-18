import type {
  ChatTranscriptBackfill,
  ChatTranscriptBackfillOrganization,
  ChatTranscriptCompletion,
  ChatTranscriptModeChange,
  ChatTranscriptOrganization,
  ChatTranscriptProject,
} from "@/lib/gramAdminApi";

export type Backfill = ChatTranscriptBackfill;

// The most segments one progress bar draws. Above this many chunks, each
// segment stands for several chunks so the bar stays readable.
export const MAX_SEGMENTS = 100;

export type Segment = { state: "done" | "pending"; chunks: number };

// Whether the run changes on its own, so the page must keep polling.
export function isActive(run: Backfill): boolean {
  return (
    run.backfill_status === "running" ||
    run.backfill_status === "pausing" ||
    run.backfill_status === "stopping"
  );
}

// Whether the run still holds its place, so no other can start.
export function isUnfinished(run: Backfill): boolean {
  return (
    run.backfill_status !== "completed" && run.backfill_status !== "stopped"
  );
}

// Whether the run offers Pause. One that cannot be reached may still be going.
export function isPausable(run: Backfill): boolean {
  return (
    run.backfill_status === "running" || run.backfill_status === "unreachable"
  );
}

export function isPlanning(run: Backfill): boolean {
  return run.unplanned_organizations > 0;
}

// One segment per chunk, merged into at most MAX_SEGMENTS. A segment is done
// once every chunk it stands for is sealed.
export function segments(run: Backfill): Segment[] {
  if (isPlanning(run)) return [];
  const total = Math.max(run.chunks_completed + run.chunks_left, 1);
  const done =
    run.backfill_status === "completed" ? total : run.chunks_completed;
  const per = Math.ceil(total / MAX_SEGMENTS);
  const out: Segment[] = [];
  for (let start = 0; start < total; start += per) {
    const chunks = Math.min(per, total - start);
    out.push({ state: start + chunks <= done ? "done" : "pending", chunks });
  }
  return out;
}

export function percent(run: Backfill): number {
  if (run.backfill_status === "completed") return 100;
  const total = run.chunks_completed + run.chunks_left;
  if (isPlanning(run) || total === 0) return 0;
  return (run.chunks_completed / total) * 100;
}

export function formatDuration(seconds: number): string {
  const s = Math.max(Math.round(seconds), 0);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${s % 60}s`;
  const h = Math.floor(m / 60);
  return `${h}h ${m % 60}m`;
}

export function count(n: number, one: string, many: string): string {
  return `${n.toLocaleString()} ${n === 1 ? one : many}`;
}

// How long the run still takes. It counts sealing time only: a paused run's
// clock stops, so its estimate is how long the rest takes once resumed.
export function etaLabel(run: Backfill): string {
  if (run.backfill_status === "completed") return "Done";
  if (run.backfill_status === "stopped") return "Stopped";
  if (run.backfill_status === "unreachable") return "Unknown";
  if (isPlanning(run))
    return `Counting messages, ${count(run.unplanned_organizations, "organization", "organizations")} to go`;
  if (run.eta_seconds === undefined) return "After the first chunk";
  const left = formatDuration(run.eta_seconds);
  return isActive(run) ? `About ${left} left` : `About ${left} once resumed`;
}

export type Row = ChatTranscriptOrganization & {
  // Undefined until the server has counted the organization.
  total?: number;
  sealed?: number;
  // What the latest run did with it. Undefined when the run does not cover it.
  run?: ChatTranscriptBackfillOrganization;
};

const rank = (row: Row) => {
  if (row.run?.organization_status === "failed") return 0;
  return row.run?.organization_status === "sealing" ? 1 : 2;
};

// One row per organization, whatever is known about it so far. Those that need
// attention or change right now come first, the others stay in name order.
export function rows(
  organizations: ChatTranscriptOrganization[],
  completion: ReadonlyMap<string, ChatTranscriptCompletion>,
  run: Backfill | null,
): Row[] {
  const covered = new Map(
    (run?.organizations ?? []).map((o) => [o.organization_id, o]),
  );
  return organizations
    .map((organization) => {
      const known = completion.get(organization.id);
      const progress = covered.get(organization.id);
      if (!known) return { ...organization, run: progress };
      // The counts are from when the page loaded. What the run has passed
      // since is sealed too, so the larger of the two is closer.
      const passed = progress
        ? progress.processed_messages - progress.unsealable_messages
        : 0;
      const total = known.total_messages;
      const sealed = Math.min(Math.max(known.sealed_messages, passed), total);
      return { ...organization, total, sealed, run: progress };
    })
    .sort((a, b) => rank(a) - rank(b));
}

// The sum over the organizations counted so far.
export function overall(all: Row[]): {
  counted: number;
  total: number;
  sealed: number;
} {
  const out = { counted: 0, total: 0, sealed: 0 };
  for (const row of all) {
    if (row.total === undefined) continue;
    out.counted += 1;
    out.total += row.total;
    out.sealed += row.sealed ?? 0;
  }
  return out;
}

// Never rounds up to 100, so a bar only reads complete when it is.
export function sealedPercent(sealed: number, total: number): number {
  if (total === 0 || sealed >= total) return 100;
  return Math.floor((sealed / total) * 100);
}

// What a mode change did, in one line, and what kept the rest back.
export function modeChangeSummary(
  changes: ChatTranscriptModeChange[],
  projects: ChatTranscriptProject[],
): { changed: string | undefined; blocked: string[]; blockedCount: number } {
  const names = new Map(projects.map((p) => [p.id, p.name]));
  const changed = changes.filter((c) => c.changed).length;
  const blocked = new Map<string, string[]>();
  for (const { project_id: id, reason } of changes) {
    if (reason === undefined) continue;
    blocked.set(reason, [...(blocked.get(reason) ?? []), names.get(id) ?? id]);
  }
  return {
    changed:
      changed > 0
        ? `Changed ${count(changed, "project", "projects")}.`
        : undefined,
    blocked: [...blocked].map(
      ([reason, projects]) => `${projects.join(", ")}: ${reason}`,
    ),
    blockedCount: [...blocked.values()].flat().length,
  };
}
