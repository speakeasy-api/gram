import type { ResourceAudienceEntry } from "@gram/client/models/components/resourceaudienceentry.js";
import { describe, expect, it } from "vitest";
import {
  audienceAfterCreate,
  everyServerRows,
  nobodyCanConnect,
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
        { key: "role:a", name: "A", kind: "role", level: "Manage and use" },
        { key: "user:b", name: "B", kind: "user", level: "View" },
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

describe("nobodyCanConnect", () => {
  const role = {
    key: "role:a",
    name: "A",
    kind: "role",
    level: "Use",
  } as const;
  const person = {
    key: "user:b",
    name: "B",
    kind: "user",
    level: "Use",
  } as const;
  const everyoneBlocked = rule("user:all", "blocked", { kind: "everyone" });

  it("is true with no Use anywhere", () => {
    expect(nobodyCanConnect([], [], false)).toBe(true);
  });

  it("is false once the creator uses it", () => {
    expect(nobodyCanConnect([], [], true)).toBe(false);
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
