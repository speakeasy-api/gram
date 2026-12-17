import { describe, expect, it } from "vitest";

import type { ChatTranscriptBackfillOrganization } from "@/lib/gramAdminApi";

import {
  etaLabel,
  formatDuration,
  isActive,
  isPausable,
  isUnfinished,
  MAX_SEGMENTS,
  overall,
  percent,
  rows,
  sealedPercent,
  segments,
  type Backfill,
} from "./backfillModel";

function run(overrides: Partial<Backfill> = {}): Backfill {
  return {
    backfill_status: "running",
    chunk_size: 1000,
    concurrency: 4,
    total_messages: 4500,
    processed_messages: 2000,
    sealed_messages: 2000,
    unsealable_messages: 0,
    chunks_completed: 2,
    chunks_left: 3,
    unplanned_organizations: 0,
    organizations: [],
    requested_by: "staff@example.com",
    started_at: "2026-01-02T03:04:05Z",
    ...overrides,
  };
}

function covered(
  id: string,
  overrides: Partial<ChatTranscriptBackfillOrganization> = {},
): ChatTranscriptBackfillOrganization {
  return {
    organization_id: id,
    organization_status: "waiting",
    total_messages: 100,
    processed_messages: 0,
    unsealable_messages: 0,
    skipped_projects: 0,
    ...overrides,
  };
}

const organizations = ["a", "b", "c"].map((id) => ({
  id,
  name: `Example ${id}`,
  slug: `example-${id}`,
}));

describe("segments", () => {
  it("draws one segment per chunk", () => {
    expect(segments(run()).map((s) => s.state)).toEqual([
      "done",
      "done",
      "pending",
      "pending",
      "pending",
    ]);
    expect(percent(run())).toBe(40);
  });

  it("merges chunks when there are more than the bar can draw", () => {
    const out = segments(run({ chunks_completed: 0, chunks_left: 1001 }));
    expect(out.length).toBeLessThanOrEqual(MAX_SEGMENTS);
    expect(out.reduce((sum, s) => sum + s.chunks, 0)).toBe(1001);
  });

  it("is empty while the run still counts", () => {
    const planning = run({ unplanned_organizations: 3 });
    expect(segments(planning)).toEqual([]);
    expect(percent(planning)).toBe(0);
    expect(etaLabel(planning)).toBe("Counting messages, 3 organizations to go");
  });

  it("is full once completed, also when there was nothing to seal", () => {
    const out = segments(
      run({
        backfill_status: "completed",
        chunks_completed: 0,
        chunks_left: 0,
      }),
    );
    expect(out).toEqual([{ state: "done", chunks: 1 }]);
  });
});

describe("estimate", () => {
  it("formats the time left", () => {
    expect(formatDuration(42)).toBe("42s");
    expect(formatDuration(125)).toBe("2m 5s");
    expect(formatDuration(3_700)).toBe("1h 1m");
    expect(etaLabel(run({ eta_seconds: 125 }))).toBe("About 2m 5s left");
    expect(etaLabel(run({ backfill_status: "paused", eta_seconds: 125 }))).toBe(
      "About 2m 5s once resumed",
    );
    expect(etaLabel(run())).toBe("After the first chunk");
  });
});

describe("status", () => {
  it("polls until the chunks in progress are done", () => {
    expect(isActive(run({ backfill_status: "pausing" }))).toBe(true);
    expect(isActive(run({ backfill_status: "stopping" }))).toBe(true);
    expect(isActive(run({ backfill_status: "paused" }))).toBe(false);
  });

  it("lets no other run start before this one ends", () => {
    expect(isUnfinished(run({ backfill_status: "paused" }))).toBe(true);
    expect(isUnfinished(run({ backfill_status: "unreachable" }))).toBe(true);
    expect(isUnfinished(run({ backfill_status: "stopped" }))).toBe(false);
  });

  it("lets staff pause a run that does not answer", () => {
    expect(isPausable(run({ backfill_status: "unreachable" }))).toBe(true);
    expect(isPausable(run({ backfill_status: "pausing" }))).toBe(false);
  });
});

describe("rows", () => {
  it("lists every organization before anything is counted", () => {
    const all = rows(organizations, new Map(), null);
    expect(all.map((r) => r.id)).toEqual(["a", "b", "c"]);
    expect(all.every((r) => r.total === undefined)).toBe(true);
    expect(overall(all)).toEqual({ counted: 0, total: 0, sealed: 0 });
  });

  it("adds what the run has sealed since the counts loaded", () => {
    const all = rows(
      organizations,
      new Map([
        [
          "a",
          { organization_id: "a", total_messages: 100, sealed_messages: 10 },
        ],
        [
          "b",
          { organization_id: "b", total_messages: 50, sealed_messages: 50 },
        ],
      ]),
      run({
        organizations: [
          covered("a", { processed_messages: 40, unsealable_messages: 5 }),
          covered("b", { processed_messages: 20 }),
        ],
      }),
    );
    expect(all[0]?.sealed).toBe(35);
    expect(all[1]?.sealed).toBe(50);
    expect(overall(all)).toEqual({ counted: 2, total: 150, sealed: 85 });
  });

  it("puts failed and sealing organizations first", () => {
    const all = rows(
      organizations,
      new Map(),
      run({
        organizations: [
          covered("b", { organization_status: "sealing" }),
          covered("c", { organization_status: "failed" }),
        ],
      }),
    );
    expect(all.map((r) => r.id)).toEqual(["c", "b", "a"]);
  });

  it("does not round up to complete", () => {
    expect(sealedPercent(999, 1000)).toBe(99);
    expect(sealedPercent(1000, 1000)).toBe(100);
    expect(sealedPercent(0, 0)).toBe(100);
  });
});
