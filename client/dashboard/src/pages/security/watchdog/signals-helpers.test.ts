// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { RiskResult } from "@gram/client/models/components/riskresult.js";
import type { RiskSignal } from "@gram/client/models/components/risksignal.js";
import {
  filterSignalsByCategory,
  filterSignalsBySeverity,
  groupSignals,
  lockedEvidenceAccessTarget,
  revealTarget,
  signalBucketStarts,
  toggleFilterValue,
  trendPercent,
} from "./signals-helpers";

function signal(overrides: Partial<RiskSignal>): RiskSignal {
  return {
    key: "rule:secret.github_pat",
    ruleId: "secret.github_pat",
    category: "secrets",
    description: "",
    detectionSources: [],
    apps: [],
    mcpServerIds: [],
    toolNames: [],
    severity: "high",
    riskScore: 7.5,
    findings: 10,
    previousFindings: 5,
    users: 2,
    teams: 0,
    firstSeen: new Date("2026-08-01T00:00:00Z"),
    lastSeen: new Date("2026-08-02T00:00:00Z"),
    topUsers: [],
    sparkline: [],
    ...overrides,
  };
}

describe("groupSignals by server", () => {
  it("files a signal under every server it was seen on, unattributed last", () => {
    const a = signal({ key: "a", mcpServerIds: ["srv-1", "srv-2"] });
    const b = signal({ key: "b", mcpServerIds: [] });
    const c = signal({ key: "c", mcpServerIds: ["srv-2"] });
    const groups = groupSignals([a, b, c], "server");
    expect(groups.map((g) => [g.key, g.signals.map((s) => s.key)])).toEqual([
      ["srv-1", ["a"]],
      ["srv-2", ["a", "c"]],
      ["", ["b"]],
    ]);
  });
});

describe("trendPercent", () => {
  it("computes within-window growth from segment means", () => {
    // 9 buckets -> 3-bucket segments: first mean 1, last mean 3 -> +200%.
    expect(trendPercent([1, 1, 1, 2, 2, 2, 3, 3, 3])).toBeCloseTo(200);
    // First mean 4, last mean 1 -> -75%.
    expect(trendPercent([4, 4, 4, 2, 2, 2, 1, 1, 1])).toBeCloseTo(-75);
    // Flat series -> 0%.
    expect(trendPercent([5, 5, 5, 5, 5, 5])).toBeCloseTo(0);
  });

  it("returns null when the window opens with no findings", () => {
    expect(trendPercent([0, 0, 0, 4, 6, 8])).toBeNull();
  });

  it("returns null for series too short to compare", () => {
    expect(trendPercent([7])).toBeNull();
    expect(trendPercent([])).toBeNull();
  });
});

describe("groupSignals", () => {
  const signals = [
    signal({ key: "a", severity: "critical", category: "secrets" }),
    signal({ key: "b", severity: "medium", category: "pii" }),
    signal({ key: "c", severity: "critical", category: "pii" }),
  ];

  it("returns no groups for an empty list", () => {
    expect(groupSignals([], "severity")).toEqual([]);
    expect(groupSignals([], "category")).toEqual([]);
  });

  it("sections by severity in band order without reordering rows", () => {
    const groups = groupSignals(signals, "severity");
    expect(groups.map((g) => g.key)).toEqual(["critical", "medium"]);
    expect(groups[0]!.signals.map((s) => s.key)).toEqual(["a", "c"]);
  });

  it("sections by category in first-appearance order", () => {
    const groups = groupSignals(signals, "category");
    expect(groups.map((g) => g.key)).toEqual(["secrets", "pii"]);
    expect(groups[1]!.signals.map((s) => s.key)).toEqual(["b", "c"]);
  });

  it("sections by dominant team with unattributed last", () => {
    const teamSignals = [
      signal({
        key: "a",
        topUsers: [
          {
            email: "x@a.com",
            externalUserId: "x@a.com",
            team: "",
            findings: 5,
          },
          {
            email: "y@a.com",
            externalUserId: "y@a.com",
            team: "Platform",
            findings: 2,
          },
        ],
      }),
      signal({ key: "b", topUsers: [] }),
      signal({
        key: "c",
        topUsers: [
          {
            email: "z@a.com",
            externalUserId: "z@a.com",
            team: "Sales",
            findings: 1,
          },
        ],
      }),
    ];
    const groups = groupSignals(teamSignals, "team");
    expect(groups.map((g) => g.key)).toEqual(["Platform", "Sales", ""]);
    expect(groups[2]!.signals.map((s) => s.key)).toEqual(["b"]);
  });

  it("sections by principal, treating the unknown-user placeholder as unattributed", () => {
    const principalSignals = [
      signal({
        key: "a",
        topUsers: [
          {
            email: "x@a.com",
            externalUserId: "x@a.com",
            team: "",
            findings: 5,
          },
        ],
      }),
      signal({
        key: "b",
        topUsers: [
          {
            email: "Unknown user",
            externalUserId: "",
            team: "",
            findings: 3,
          },
        ],
      }),
      signal({ key: "c", topUsers: [] }),
    ];
    const groups = groupSignals(principalSignals, "principal");
    expect(groups.map((g) => g.key)).toEqual(["x@a.com", ""]);
    expect(groups[1]!.signals.map((s) => s.key)).toEqual(["b", "c"]);
  });

  it("sections by first observed app with unattributed last", () => {
    const appSignals = [
      signal({ key: "a", apps: ["codex", "cursor"] }),
      signal({ key: "b", apps: [] }),
      signal({ key: "c", apps: ["cursor"] }),
    ];
    const groups = groupSignals(appSignals, "app");
    expect(groups.map((g) => g.key)).toEqual(["codex", "cursor", ""]);
  });
});

describe("filterSignalsBySeverity", () => {
  const signals = [
    signal({ key: "a", severity: "critical" }),
    signal({ key: "b", severity: "low" }),
  ];

  it("passes everything through with no selection", () => {
    expect(filterSignalsBySeverity(signals, [])).toHaveLength(2);
  });

  it("keeps only the selected severities", () => {
    const filtered = filterSignalsBySeverity(signals, ["critical"]);
    expect(filtered.map((s) => s.key)).toEqual(["a"]);
  });
});

describe("filterSignalsByCategory", () => {
  const signals = [
    signal({ key: "a", category: "secrets" }),
    signal({ key: "b", category: "pii" }),
  ];

  it("passes everything through with no selection", () => {
    expect(filterSignalsByCategory(signals, [])).toHaveLength(2);
  });

  it("keeps only the selected categories", () => {
    const filtered = filterSignalsByCategory(signals, ["pii"]);
    expect(filtered.map((s) => s.key)).toEqual(["b"]);
  });
});

describe("toggleFilterValue", () => {
  it("adds a missing value and removes a present one", () => {
    expect(toggleFilterValue([], "secrets")).toEqual(["secrets"]);
    expect(toggleFilterValue(["secrets", "pii"], "secrets")).toEqual(["pii"]);
  });
});

describe("signalBucketStarts", () => {
  it("splits a day into 24 hour-wide epoch-aligned buckets", () => {
    const from = new Date("2026-08-01T10:30:00Z");
    const to = new Date("2026-08-02T10:30:00Z");
    const { starts, bucketMs } = signalBucketStarts(from, to, 25);
    expect(bucketMs).toBe(3_600_000);
    expect(starts).toHaveLength(25);
    // Aligned down to the hour that contains `from`.
    expect(new Date(starts[0]!).toISOString()).toBe("2026-08-01T10:00:00.000Z");
    expect(new Date(starts[24]!).toISOString()).toBe(
      "2026-08-02T10:00:00.000Z",
    );
  });

  it("rounds the width up and floors it at a minute", () => {
    const from = new Date("2026-08-01T00:00:00Z");
    expect(
      signalBucketStarts(from, new Date("2026-08-01T00:10:00Z"), 1).bucketMs,
    ).toBe(60_000);
    // 7 days / 24 = 25200s exactly.
    expect(
      signalBucketStarts(from, new Date("2026-08-08T00:00:00Z"), 24).bucketMs,
    ).toBe(25_200_000);
    // One extra second rounds the width up, never down.
    expect(
      signalBucketStarts(from, new Date("2026-08-08T00:00:01Z"), 24).bucketMs,
    ).toBe(25_201_000);
  });
});

describe("lockedEvidenceAccessTarget", () => {
  const MASK = "<redacted len=32 sha=0123abcd>";
  const result = (overrides: Partial<RiskResult>): RiskResult =>
    ({
      id: "r1",
      ruleId: "generic-api-key",
      source: "gitleaks",
      matchRedacted: MASK,
      ...overrides,
    }) as RiskResult;
  const none = () => false;

  it("flags an MCP finding's locked match", () => {
    expect(
      lockedEvidenceAccessTarget(
        [result({ mcpServerId: "mcp-1", chatId: undefined })],
        none,
      ),
    ).toBe("*");
  });

  it("flags an MCP finding even when it carries a chat", () => {
    expect(
      lockedEvidenceAccessTarget(
        [result({ mcpServerId: "mcp-1", chatId: "chat-1" })],
        none,
      ),
    ).toBe("chat-1");
  });

  it("flags a finding with no session", () => {
    expect(
      lockedEvidenceAccessTarget([result({ chatId: undefined })], none),
    ).toBe("*");
  });

  it("leaves chat findings to their title row", () => {
    expect(
      lockedEvidenceAccessTarget([result({ chatId: "chat-1" })], none),
    ).toBeUndefined();
  });

  it.each(["gitleaks", "llm_judge"])(
    "flags a %s row whose content was withheld",
    (source) => {
      expect(
        lockedEvidenceAccessTarget(
          [
            result({
              mcpServerId: "mcp-1",
              source,
              matchRedacted: undefined,
              contentWithheld: true,
            }),
          ],
          none,
        ),
      ).toBe("*");
    },
  );

  it("ignores a row whose content the server returned", () => {
    expect(
      lockedEvidenceAccessTarget(
        [
          result({
            mcpServerId: "mcp-1",
            chatId: "chat-owned",
            contentWithheld: false,
          }),
        ],
        none,
      ),
    ).toBeUndefined();
  });

  it("ignores rationale rows and rows with no match", () => {
    expect(
      lockedEvidenceAccessTarget(
        [
          result({ mcpServerId: "mcp-1", source: "llm_judge" }),
          result({ mcpServerId: "mcp-1", matchRedacted: undefined }),
        ],
        none,
      ),
    ).toBeUndefined();
  });

  it("needs every-session access for a sessionless match", () => {
    // A grant on one session doesn't reveal a match with no session.
    const oneSession = (target: string) => target === "chat-a";
    expect(
      lockedEvidenceAccessTarget(
        [result({ mcpServerId: "mcp-1", chatId: undefined })],
        oneSession,
      ),
    ).toBe("*");
    expect(
      lockedEvidenceAccessTarget(
        [result({ mcpServerId: "mcp-1", chatId: undefined })],
        (target) => target === "*",
      ),
    ).toBeUndefined();
  });

  it("checks a chat-bound MCP match against its own session", () => {
    expect(
      lockedEvidenceAccessTarget(
        [result({ mcpServerId: "mcp-1", chatId: "chat-a" })],
        (target) => target === "chat-a",
      ),
    ).toBeUndefined();
  });

  it("is undefined with no evidence", () => {
    expect(lockedEvidenceAccessTarget([], none)).toBeUndefined();
  });

  it("asks for every session when rows are locked on different sessions", () => {
    expect(
      lockedEvidenceAccessTarget(
        [
          result({ mcpServerId: "mcp-1", chatId: "chat-a" }),
          result({ mcpServerId: "mcp-1", chatId: "chat-b" }),
        ],
        none,
      ),
    ).toBe("*");
  });

  it("names a blocked session when every other session is readable", () => {
    expect(
      lockedEvidenceAccessTarget(
        [
          result({ mcpServerId: "mcp-1", chatId: "chat-a" }),
          result({ mcpServerId: "mcp-1", chatId: "chat-b" }),
        ],
        (target) => target === "*",
      ),
    ).toBe("chat-a");
  });
});

describe("revealTarget", () => {
  it("is the finding's session, or every session without one", () => {
    expect(revealTarget({ chatId: "chat-a" } as RiskResult)).toBe("chat-a");
    expect(revealTarget({ chatId: undefined } as RiskResult)).toBe("*");
    expect(revealTarget({ chatId: "" } as RiskResult)).toBe("*");
  });
});
