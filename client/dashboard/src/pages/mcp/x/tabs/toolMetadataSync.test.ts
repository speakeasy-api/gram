// @vitest-environment node
import type { ProxiedMcpTool } from "@/hooks/useProxiedMcpTools";
import type { ToolMetadata } from "@gram/client/models/components/toolmetadata.js";
import { describe, expect, it } from "vitest";
import { computeDrift, newToolsBatch, syncBatch } from "./toolMetadataSync";
import type { ToolMetadataByName } from "@/hooks/useToolMetadata";

function live(
  ...tools: Array<[string, ProxiedMcpTool["annotations"]]>
): Record<string, ProxiedMcpTool> {
  return Object.fromEntries(
    tools.map(([name, annotations]) => [name, { annotations }]),
  );
}

function stored(
  toolName: string,
  overrides: Partial<ToolMetadata> = {},
): ToolMetadata {
  return {
    mcpServerId: "server-1",
    toolName,
    createdAt: new Date("2026-01-01T00:00:00Z"),
    updatedAt: new Date("2026-01-01T00:00:00Z"),
    ...overrides,
  };
}

function byName(...entries: ToolMetadata[]): ToolMetadataByName {
  return Object.fromEntries(entries.map((e) => [e.toolName, e]));
}

describe("computeDrift", () => {
  it("treats unset and false as equal for hints that default to false", () => {
    const drift = computeDrift(
      live(["alpha", { readOnlyHint: false, idempotentHint: false }]),
      byName(stored("alpha")),
    );
    expect(drift).toEqual([]);
  });

  it("still reports unset and false as different for hints that default to true", () => {
    const drift = computeDrift(
      live(["alpha", { destructiveHint: false }]),
      byName(stored("alpha")),
    );
    expect(drift).toEqual([
      {
        kind: "changed",
        toolName: "alpha",
        changes: [
          { field: "destructiveHint", stored: undefined, advertised: false },
        ],
      },
    ]);
  });

  it("reports nothing when the stored set already mirrors the session", () => {
    const drift = computeDrift(
      live(["alpha", { readOnlyHint: true }]),
      byName(stored("alpha", { readOnlyHint: true })),
    );
    expect(drift).toEqual([]);
  });

  it("flags a tool the session advertises but Speakeasy has never stored", () => {
    const drift = computeDrift(
      live(["alpha", { readOnlyHint: true }]),
      byName(),
    );
    expect(drift).toEqual([
      { kind: "new", toolName: "alpha", advertised: { readOnlyHint: true } },
    ]);
  });

  it("flags a tool the session stopped advertising", () => {
    const drift = computeDrift(live(), byName(stored("gone")));
    expect(drift).toEqual([{ kind: "removed", toolName: "gone" }]);
  });

  it("reports the fields that disagree, stored value first", () => {
    const drift = computeDrift(
      live(["alpha", { destructiveHint: true, title: "Alpha" }]),
      byName(stored("alpha", { destructiveHint: false })),
    );

    expect(drift).toEqual([
      {
        kind: "changed",
        toolName: "alpha",
        changes: [
          { field: "title", stored: undefined, advertised: "Alpha" },
          { field: "destructiveHint", stored: false, advertised: true },
        ],
      },
    ]);
  });

  it("reports a stored tool named after an Object.prototype member as removed", () => {
    // Tool names are remote input. `"toString" in live` is true on any plain
    // object, so an inherited member must not make an absent tool look present.
    expect(computeDrift(live(), byName(stored("toString")))).toEqual([
      { kind: "removed", toolName: "toString" },
    ]);
  });

  it("treats a tool named after an Object.prototype member as new", () => {
    expect(computeDrift(live(["toString", {}]), byName())).toEqual([
      { kind: "new", toolName: "toString", advertised: {} },
    ]);
  });

  it("lets a sync move a stored false back to unset for hints that default to true", () => {
    const drift = computeDrift(
      live(["alpha", {}]),
      byName(stored("alpha", { destructiveHint: false })),
    );
    expect(drift).toEqual([
      {
        kind: "changed",
        toolName: "alpha",
        changes: [
          { field: "destructiveHint", stored: false, advertised: undefined },
        ],
      },
    ]);
  });
});

describe("newToolsBatch", () => {
  it("is null when every advertised tool is already stored", () => {
    expect(
      newToolsBatch(live(["alpha", {}]), byName(stored("alpha"))),
    ).toBeNull();
  });

  it("sends only the tools with no stored entry", () => {
    // addToolMetadataBatch is a strict insert — naming a tool that already has
    // an entry fails the whole batch with a 409.
    const batch = newToolsBatch(
      live(
        ["alpha", { readOnlyHint: false }],
        ["beta", { readOnlyHint: true }],
      ),
      byName(stored("alpha", { readOnlyHint: true })),
    );

    expect(batch).toEqual([
      {
        toolName: "beta",
        title: undefined,
        readOnlyHint: true,
        destructiveHint: undefined,
        idempotentHint: undefined,
        openWorldHint: undefined,
      },
    ]);
  });

  it("records a tool named after an Object.prototype member", () => {
    // `stored["toString"]` resolves to an inherited function on a plain object,
    // which would make this tool look already-recorded and skip it forever.
    const batch = newToolsBatch(live(["toString", {}]), byName());
    expect(batch?.map((f) => f.toolName)).toEqual(["toString"]);
  });

  it("never carries a stored tool the session no longer advertises", () => {
    // The additive pass cannot delete anything, and a stored entry is not ours
    // to resend — only an explicit sync touches those.
    const batch = newToolsBatch(
      live(["beta", {}]),
      byName(stored("vanished", { readOnlyHint: true })),
    );

    expect(batch?.map((f) => f.toolName)).toEqual(["beta"]);
  });
});

describe("syncBatch", () => {
  it("sends only listed tools and preserves unlisted metadata by default", () => {
    const batch = syncBatch(
      live(["alpha", { readOnlyHint: true, title: "Alpha" }]),
    );

    expect(batch.preserveUnlisted).toBe(true);
    expect(batch.tools).toEqual([
      {
        toolName: "alpha",
        title: "Alpha",
        readOnlyHint: true,
        destructiveHint: undefined,
        idempotentHint: undefined,
        openWorldHint: undefined,
      },
    ]);
  });

  it("only clears the collection on explicit removal with an empty listing", () => {
    expect(syncBatch(live())).toEqual({ tools: [], preserveUnlisted: true });
    expect(syncBatch(live(), true)).toEqual({
      tools: [],
      preserveUnlisted: false,
    });
  });
});
