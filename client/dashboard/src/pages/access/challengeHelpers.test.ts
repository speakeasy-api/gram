// @vitest-environment node
import { unrecognized } from "@gram/client/types/unrecognized.js";
import {
  canAssignChallengeRole,
  challengeAgentDisplay,
  challengeAgentFilterLabel,
  challengeAgentId,
  countChallenges,
  hasActiveTemporaryGrant,
  reasonLabel,
  resolutionSummary,
  scopeChallenges,
} from "./challengeHelpers";
import { describe, expect, it } from "vitest";

import type { AuthzChallenge } from "@gram/client/models/components/authzchallenge.js";

describe("canAssignChallengeRole", () => {
  it("allows one concrete user", () => {
    expect(
      canAssignChallengeRole({
        principalType: "user",
        principalUrn: "user:u1",
      }),
    ).toBe(true);
  });

  it.each([
    { principalType: "user" as const, principalUrn: "user:all" },
    { principalType: "api_key" as const, principalUrn: "api_key:key1" },
    { principalType: "assistant" as const, principalUrn: "assistant:a1" },
    { principalType: "agent" as const, principalUrn: "agent:a1" },
    {
      principalType: "workload" as const,
      principalUrn: "workload:issuer:subject",
    },
  ])("rejects $principalType principal $principalUrn", (principal) => {
    expect(canAssignChallengeRole(principal)).toBe(false);
  });
});

function makeChallenge(
  overrides: Partial<AuthzChallenge> = {},
): AuthzChallenge {
  return {
    id: "ch-1",
    evaluatedGrantCount: 1,
    matchedGrantCount: 0,
    operation: "require",
    organizationId: "org-1",
    outcome: "deny",
    principalType: "user",
    principalUrn: "user:u1",
    reason: "scope_unsatisfied",
    roleSlugs: [],
    scope: "project:read",
    timestamp: new Date("2026-05-01T00:00:00Z"),
    ...overrides,
  };
}

describe("reasonLabel", () => {
  it("explains a refused personal connection without naming its owner", () => {
    expect(reasonLabel("connection_owner_mismatch")).toBe(
      "This connection belongs to another member and works only for them.",
    );
  });
});

describe("scopeChallenges", () => {
  const challenges = [
    makeChallenge({
      id: "1",
      userEmail: "alice@acme.com",
      scope: "project:read",
    }),
    makeChallenge({
      id: "2",
      userEmail: "bob@acme.com",
      scope: "project:read",
    }),
    makeChallenge({
      id: "3",
      userEmail: "alice@acme.com",
      scope: "org:admin",
    }),
    makeChallenge({
      id: "4",
      userEmail: "bob@acme.com",
      scope: "org:admin",
    }),
  ];

  it("returns all challenges when both filters are 'all'", () => {
    const result = scopeChallenges(challenges, "all", "all");
    expect(result).toHaveLength(4);
  });

  it("filters by principal", () => {
    const result = scopeChallenges(challenges, "alice@acme.com", "all");
    expect(result).toHaveLength(2);
    expect(result.every((c) => c.userEmail === "alice@acme.com")).toBe(true);
  });

  it("filters by scope", () => {
    const result = scopeChallenges(challenges, "all", "org:admin");
    expect(result).toHaveLength(2);
    expect(result.every((c) => c.scope === "org:admin")).toBe(true);
  });

  it("filters by both principal and scope", () => {
    const result = scopeChallenges(challenges, "alice@acme.com", "org:admin");
    expect(result).toHaveLength(1);
    expect(result[0]!.id).toBe("3");
  });

  it("returns empty when no matches", () => {
    const result = scopeChallenges(challenges, "nobody@acme.com", "all");
    expect(result).toHaveLength(0);
  });

  it("falls back to principalUrn when userEmail is undefined", () => {
    const noEmail = [
      makeChallenge({
        id: "5",
        principalUrn: "api_key:k1",
        userEmail: undefined,
      }),
      makeChallenge({
        id: "6",
        principalUrn: "api_key:k2",
        userEmail: undefined,
      }),
    ];
    const result = scopeChallenges(noEmail, "api_key:k1", "all");
    expect(result).toHaveLength(1);
    expect(result[0]!.id).toBe("5");
  });
});

describe("countChallenges", () => {
  it("counts empty list", () => {
    expect(countChallenges([])).toEqual({
      all: 0,
      deny: 0,
      allow: 0,
      resolved: 0,
    });
  });

  it("counts denied challenges", () => {
    const challenges = [
      makeChallenge({ outcome: "deny" }),
      makeChallenge({ outcome: "deny" }),
    ];
    expect(countChallenges(challenges)).toEqual({
      all: 2,
      deny: 2,
      allow: 0,
      resolved: 0,
    });
  });

  it("counts allowed challenges", () => {
    const challenges = [
      makeChallenge({ outcome: "allow" }),
      makeChallenge({ outcome: "allow" }),
    ];
    expect(countChallenges(challenges)).toEqual({
      all: 2,
      deny: 0,
      allow: 2,
      resolved: 0,
    });
  });

  it("counts resolved challenges regardless of outcome", () => {
    const challenges = [
      makeChallenge({
        outcome: "deny",
        resolvedAt: new Date("2026-05-02T00:00:00Z"),
      }),
      makeChallenge({
        outcome: "allow",
        resolvedAt: new Date("2026-05-02T00:00:00Z"),
      }),
    ];
    expect(countChallenges(challenges)).toEqual({
      all: 2,
      deny: 0,
      allow: 0,
      resolved: 2,
    });
  });

  it("does not count an error outcome as allowed", () => {
    const challenges = [makeChallenge({ outcome: "error" })];
    expect(countChallenges(challenges)).toEqual({
      all: 1,
      deny: 0,
      allow: 0,
      resolved: 0,
    });
  });

  it("handles mixed outcomes", () => {
    const challenges = [
      makeChallenge({ id: "1", outcome: "deny" }),
      makeChallenge({ id: "2", outcome: "allow" }),
      makeChallenge({ id: "3", outcome: "deny", resolvedAt: new Date() }),
      makeChallenge({ id: "4", outcome: "error" }),
      makeChallenge({ id: "5", outcome: "deny" }),
    ];
    expect(countChallenges(challenges)).toEqual({
      all: 5,
      deny: 2,
      allow: 1,
      resolved: 1,
    });
  });
});

it("never counts unknown or error challenge outcomes as allowed", () => {
  const challenges = [
    makeChallenge({ outcome: unrecognized("future_outcome") }),
    makeChallenge({ outcome: "error" }),
    makeChallenge({ outcome: "deny" }),
    makeChallenge({ outcome: "allow" }),
  ];
  expect(countChallenges(challenges)).toEqual({
    all: 4,
    allow: 1,
    deny: 1,
    resolved: 0,
  });
});

describe("resolutionSummary", () => {
  const now = new Date("2026-11-12T12:00:00Z");
  const later = new Date("2026-11-12T14:00:00Z");
  const earlier = new Date("2026-11-12T11:00:00Z");
  const format = (d: Date) => d.toISOString();
  const resolved = {
    resolvedAt: earlier,
    resolutionRoleSlug: undefined,
    resolutionTemporaryGrant: undefined,
  };

  it("is null for an unresolved row", () => {
    expect(
      resolutionSummary(
        { ...resolved, resolvedAt: undefined, resolutionType: undefined },
        now,
        format,
      ),
    ).toBeNull();
  });

  it("names the role assigned, or a dismissal", () => {
    expect(
      resolutionSummary(
        {
          ...resolved,
          resolutionType: "role_assigned",
          resolutionRoleSlug: "auditor",
        },
        now,
        format,
      ),
    ).toBe("Role assigned: auditor");
    expect(
      resolutionSummary(
        { ...resolved, resolutionType: "dismissed" },
        now,
        format,
      ),
    ).toBe("Dismissed");
  });

  it("says when temporary access ends, or that it ended", () => {
    const withGrant = (
      status: "active" | "expired" | "revoked",
      expiresAt?: Date,
    ) => ({
      ...resolved,
      resolutionType: "temporary_grant" as const,
      resolutionTemporaryGrant: { id: "g", status, expiresAt },
    });
    expect(resolutionSummary(withGrant("active", later), now, format)).toBe(
      `Temporary access · ends ${later.toISOString()}`,
    );
    expect(resolutionSummary(withGrant("expired", earlier), now, format)).toBe(
      "Temporary access, expired",
    );
    expect(resolutionSummary(withGrant("revoked"), now, format)).toBe(
      "Temporary access, revoked",
    );
    // Fetched as active, but the deadline has passed since.
    expect(resolutionSummary(withGrant("active", earlier), now, format)).toBe(
      "Temporary access, expired",
    );
  });
});

describe("hasActiveTemporaryGrant", () => {
  const now = new Date("2026-11-12T12:00:00Z");
  const row = (status: "active" | "expired" | "revoked", expiresAt?: Date) => ({
    resolutionType: "temporary_grant" as const,
    resolutionTemporaryGrant: { id: "g", status, expiresAt },
  });

  it("holds only until the deadline", () => {
    expect(
      hasActiveTemporaryGrant(
        row("active", new Date("2026-11-12T13:00:00Z")),
        now,
      ),
    ).toBe(true);
    expect(
      hasActiveTemporaryGrant(
        row("active", new Date("2026-11-12T11:59:00Z")),
        now,
      ),
    ).toBe(false);
    expect(hasActiveTemporaryGrant(row("revoked"), now)).toBe(false);
    expect(
      hasActiveTemporaryGrant(
        { resolutionType: "dismissed", resolutionTemporaryGrant: undefined },
        now,
      ),
    ).toBe(false);
  });
});

describe("challengeAgentDisplay", () => {
  const agentId = "00000000-0000-4000-8000-0000000000a1";
  const workloadUrn = "workload:00000000-0000-4000-8000-0000000000b1:runner";
  const roster = new Map([[agentId, { name: "Release agent" }]]);

  it("names a workload after the agent the server resolved", () => {
    const workload = {
      principalType: "workload" as const,
      principalUrn: workloadUrn,
      agentId,
    };
    expect(challengeAgentId(workload)).toBe(agentId);
    expect(challengeAgentDisplay(workload, roster)).toEqual({
      agentId,
      label: "Release agent",
      readable: true,
    });
  });

  it("calls a workload without a live agent an unknown agent", () => {
    const workload = {
      principalType: "workload" as const,
      principalUrn: workloadUrn,
    };
    expect(challengeAgentId(workload)).toBeNull();
    expect(challengeAgentDisplay(workload, roster)).toEqual({
      agentId: null,
      label: "Unknown agent",
      readable: false,
    });
  });

  it("does not show a workload's agent the reader cannot see by id", () => {
    expect(
      challengeAgentDisplay(
        { principalType: "workload", principalUrn: workloadUrn, agentId },
        new Map(),
      ).label,
    ).toBe("Unknown agent");
  });

  it("names an agent from its own urn", () => {
    expect(
      challengeAgentDisplay(
        { principalType: "agent", principalUrn: `agent:${agentId}` },
        roster,
      ),
    ).toEqual({ agentId, label: "Release agent", readable: true });
  });

  it("has no agent for a person", () => {
    expect(
      challengeAgentId({ principalType: "user", principalUrn: "user:u1" }),
    ).toBeNull();
  });
});

describe("challengeAgentFilterLabel", () => {
  const roster = new Map([
    ["00000000-0000-4000-8000-0000000000a1", { name: "Release agent" }],
  ]);

  it("uses the agent's name when the reader can see it", () => {
    expect(
      challengeAgentFilterLabel(
        {
          principalType: "workload",
          principalUrn: "workload:00000000-0000-4000-8000-0000000000b1:ci",
          agentId: "00000000-0000-4000-8000-0000000000a1",
        },
        roster,
      ),
    ).toBe("Release agent");
  });

  it("tells unassigned workloads apart", () => {
    const first = challengeAgentFilterLabel(
      {
        principalType: "workload",
        principalUrn: "workload:00000000-0000-4000-8000-0000000000b1:first",
      },
      roster,
    );
    const second = challengeAgentFilterLabel(
      {
        principalType: "workload",
        principalUrn: "workload:00000000-0000-4000-8000-0000000000b1:second",
      },
      roster,
    );
    const otherIssuer = challengeAgentFilterLabel(
      {
        principalType: "workload",
        principalUrn: "workload:00000000-0000-4000-8000-0000000000b2:first",
      },
      roster,
    );
    expect(first).toMatch(/^Unknown agent \(workload .*:first\)$/);
    expect(new Set([first, second, otherIssuer]).size).toBe(3);
  });

  it("tells agents the reader cannot see apart", () => {
    // UUIDv7 ids created together share their leading digits.
    const first = challengeAgentFilterLabel(
      {
        principalType: "workload",
        principalUrn: "workload:00000000-0000-4000-8000-0000000000b1:ci",
        agentId: "01900000-0000-7000-8000-0000000000c1",
      },
      new Map(),
    );
    const second = challengeAgentFilterLabel(
      {
        principalType: "workload",
        principalUrn: "workload:00000000-0000-4000-8000-0000000000b1:cd",
        agentId: "01900000-0000-7000-8000-0000000000c2",
      },
      new Map(),
    );
    expect(first).toMatch(/^Unknown agent \(agent …/);
    expect(first).not.toBe(second);
  });
});
