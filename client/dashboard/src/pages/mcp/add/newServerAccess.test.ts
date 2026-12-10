import type { ResourceAudienceEntry } from "@gram/client/models/components/resourceaudienceentry.js";
import { describe, expect, it } from "vitest";
import {
  accessPicks,
  agentPickerLimits,
  agentsUsingEveryServer,
  audienceAfterCreate,
  everyServerRows,
  everyServerRulesWithoutAgentUse,
  nobodyCanConnect,
  type NewServerAccessPick,
} from "./newServerAccess";

function rule(
  principalUrn: string,
  level: ResourceAudienceEntry["level"],
  extra: Partial<ResourceAudienceEntry> = {},
): ResourceAudienceEntry {
  return {
    principalUrn,
    level,
    appliesTo: "all_resources",
    displayName: principalUrn,
    kind: "role",
    ...extra,
  };
}

describe("everyServerRows", () => {
  it("joins one principal's every-server rules into one row", () => {
    expect(
      everyServerRows([rule("role:a", "manage"), rule("role:a", "use")]),
    ).toEqual([
      {
        key: "role:a",
        name: "role:a",
        kind: "role",
        level: "Manage and use",
        narrowed: false,
      },
    ]);
  });

  it("leaves out rules that name one server", () => {
    expect(
      everyServerRows([rule("role:a", "use", { appliesTo: "resource" })]),
    ).toEqual([]);
  });

  it("takes away what an every-server block takes", () => {
    expect(
      everyServerRows([
        rule("role:a", "manage"),
        rule("role:a", "use"),
        rule("role:a", "blocked"),
        rule("role:b", "manage"),
        rule("role:b", "blocked_view"),
      ]).map((row) => [row.key, row.level]),
    ).toEqual([["role:a", "Manage"]]);
  });

  it("takes what everyone is blocked from away from every row", () => {
    expect(
      everyServerRows([
        rule("role:a", "use"),
        rule("user:all", "blocked", { kind: "everyone" }),
      ]),
    ).toEqual([]);
  });

  it("leaves View when managing is blocked", () => {
    expect(
      everyServerRows([
        rule("role:a", "manage"),
        rule("role:a", "blocked_manage"),
      ]).map((row) => row.level),
    ).toEqual(["View"]);
  });

  it("marks Use that a block on some tools narrows", () => {
    expect(
      everyServerRows([
        rule("role:a", "use"),
        rule("user:all", "blocked", { kind: "everyone", tools: ["delete"] }),
      ])[0]?.narrowed,
    ).toBe(true);
  });

  it("marks connect that reaches only some tools", () => {
    expect(
      everyServerRows([rule("role:a", "use", { tools: ["search"] })])[0]
        ?.narrowed,
    ).toBe(true);
  });
});

describe("audienceAfterCreate", () => {
  it("keeps the rules already naming the server and adds one per level", () => {
    const entries = audienceAfterCreate(
      [{ principalUrn: "user:creator", level: "manage" }],
      [
        { key: "role:a", kind: "role", levels: ["manage", "use"] },
        { key: "user:b", kind: "user", levels: ["view"] },
      ],
    );
    expect(entries.map((entry) => [entry.principalUrn, entry.level])).toEqual([
      ["user:creator", "manage"],
      ["role:a", "manage"],
      ["role:a", "use"],
      ["user:b", "view"],
    ]);
  });
});

describe("accessPicks", () => {
  it("joins each principal's boxes and leaves out the creator", () => {
    expect(
      accessPicks(
        {
          use: ["user:creator", "role:a", "agent:x"],
          view: ["user:b"],
          manage: ["role:a", "user:creator"],
        },
        "user:creator",
      ),
    ).toEqual([
      { key: "role:a", kind: "role", levels: ["use", "manage"] },
      { key: "agent:x", kind: "agent", levels: ["use"] },
      { key: "user:b", kind: "user", levels: ["view"] },
    ]);
  });
});

describe("nobodyCanConnect", () => {
  const role: NewServerAccessPick = {
    key: "role:a",
    kind: "role",
    levels: ["use"],
  };
  const person: NewServerAccessPick = {
    key: "user:b",
    kind: "user",
    levels: ["use"],
  };
  const everyoneBlocked = rule("user:all", "blocked", { kind: "everyone" });

  it("is true with no Use anywhere", () => {
    expect(nobodyCanConnect([], [], false)).toBe(true);
  });

  it("is false once the creator uses it", () => {
    expect(nobodyCanConnect([], [], true)).toBe(false);
  });

  it("does not count a role picked only to manage or view", () => {
    expect(
      nobodyCanConnect([], [{ ...role, levels: ["manage", "view"] }], false),
    ).toBe(true);
  });

  it("does not count a role added here past a block on everyone", () => {
    expect(nobodyCanConnect([everyoneBlocked], [role], false)).toBe(true);
  });

  it("does not count a role added here past its own block", () => {
    expect(nobodyCanConnect([rule("role:a", "blocked")], [role], false)).toBe(
      true,
    );
  });

  it("counts a person added here past a block on everyone", () => {
    expect(nobodyCanConnect([everyoneBlocked], [person], false)).toBe(false);
  });

  it("does not count an agent's rule on every server", () => {
    expect(
      nobodyCanConnect([rule("agent:x", "use", { kind: "agent" })], [], false),
    ).toBe(true);
  });

  it("does not count an agent added here", () => {
    expect(
      nobodyCanConnect([], [{ ...role, key: "agent:x", kind: "agent" }], false),
    ).toBe(true);
  });

  it("does not count a person added here past their own block", () => {
    expect(
      nobodyCanConnect(
        [rule("user:b", "blocked", { kind: "user" })],
        [person],
        false,
      ),
    ).toBe(true);
  });
});

describe("agentsUsingEveryServer", () => {
  const agent = (id: string) =>
    rule(`agent:${id}`, "use", { kind: "agent", displayName: id });

  it("names agents whose own rule on every server gives Use", () => {
    expect(
      agentsUsingEveryServer([agent("x"), rule("role:a", "use")]).map(
        (row) => row.key,
      ),
    ).toEqual(["agent:x"]);
  });

  it("leaves out an agent a role's block on every server stops", () => {
    expect(
      agentsUsingEveryServer([
        agent("x"),
        agent("y"),
        rule("role:a", "blocked", { agentIds: ["x"] }),
      ]).map((row) => row.key),
    ).toEqual(["agent:y"]);
  });
});

describe("agentPickerLimits", () => {
  it("withholds agents a block on every server stops, and only agents", () => {
    const limits = agentPickerLimits([
      rule("role:a", "blocked", {
        displayName: "Contractors",
        agentIds: ["x"],
      }),
    ]);
    expect(limits.blockedReason("agent:x")).toBe(
      "Blocked by Contractors on every server",
    );
    expect(limits.blockedReason("agent:y")).toBeUndefined();
    expect(limits.blockedReason("role:a")).toBeUndefined();
  });

  it("marks agents that can already use every server", () => {
    const limits = agentPickerLimits([
      rule("agent:x", "use", { kind: "agent" }),
      rule("agent:y", "use", { kind: "agent", tools: ["search"] }),
    ]);
    expect(limits.alreadyReaches).toEqual([
      {
        principalUrn: "agent:x",
        reason: "Already can use every server in this project",
      },
    ]);
  });
});

describe("everyServerRulesWithoutAgentUse", () => {
  it("keeps an agent's Manage as a row and drops its Use", () => {
    expect(
      everyServerRulesWithoutAgentUse([
        rule("agent:x", "manage", { kind: "agent" }),
        rule("agent:x", "use", { kind: "agent" }),
        rule("agent:y", "use", { kind: "agent" }),
        rule("role:a", "use"),
      ]).map((row) => [row.key, row.level]),
    ).toEqual([
      ["agent:x", "Manage"],
      ["role:a", "Use"],
    ]);
  });
});
