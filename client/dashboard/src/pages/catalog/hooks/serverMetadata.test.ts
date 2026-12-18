// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { FilterValues } from "../filter-defaults";
import type { CatalogServer } from "../hooks";
import type { FilterState } from "./useFilterState";
import {
  filterAndSortServers,
  requiresManualSetup,
  serverSetupType,
  extractAuthType,
  parseServerMetadata,
} from "./serverMetadata";

function server(
  registrySpecifier: string,
  supportsDcr: boolean,
): CatalogServer {
  return {
    description: "test",
    registrySpecifier,
    version: "1.0.0",
    meta: {},
    supportsDcr,
  };
}

const NO_FILTERS: FilterValues = {
  authTypes: [],
  updatedRange: "any",
  setupTypes: [],
};

function filterState(filters: Partial<FilterValues>): FilterState {
  return {
    sort: "alphabetical",
    filters: { ...NO_FILTERS, ...filters },
  };
}

describe("requiresManualSetup", () => {
  it("treats DCR-capable servers as automatic", () => {
    expect(requiresManualSetup(server("auto/server", true))).toBe(false);
  });

  it("requires evidence before classifying a server as manual", () => {
    expect(serverSetupType(server("unknown/server", false))).toBe("unknown");
    expect(
      requiresManualSetup({
        ...server("manual/server", false),
        authSetup: "manual",
      }),
    ).toBe(true);
  });

  it.each(["com.airtable/mcp", "com.gem/mcp", "com.vanta/mcp"])(
    "treats %s as automatic despite unprojectable resource metadata",
    (registrySpecifier) => {
      const catalogServer = server(registrySpecifier, false);
      expect(serverSetupType(catalogServer)).toBe("auto");
      expect(extractAuthType(catalogServer)).toBe("oauth");
    },
  );

  it("recognizes CIMD and explicit no-auth endpoints as automatic", () => {
    const cimd = { ...server("cimd/server", false), supportsCimd: true };
    expect(serverSetupType(cimd)).toBe("auto");
    expect(extractAuthType(cimd)).toBe("oauth");
    expect(
      serverSetupType({ ...server("public/server", false), authSetup: "none" }),
    ).toBe("auto");
  });

  it("ignores legacy auth metadata when native evidence is unknown", () => {
    const legacy = {
      ...server("legacy/server", false),
      authSetup: "unknown" as const,
      meta: {
        "com.pulsemcp/server-version": {
          "remotes[0]": { authOptions: [{ type: "api_key" }] },
        },
      },
    };
    expect(serverSetupType(legacy)).toBe("unknown");
    expect(extractAuthType(legacy)).toBe("unknown");
    legacy.meta["com.pulsemcp/server-version"][
      "remotes[0]"
    ].authOptions[0]!.type = "none";
    expect(serverSetupType(legacy)).toBe("unknown");
  });

  it("does not label unknown authentication as no-auth", () => {
    expect(
      extractAuthType({
        ...server("unknown/server", false),
        authSetup: "unknown",
      }),
    ).toBe("unknown");
  });
});

describe("filterAndSortServers setup filter", () => {
  const servers: CatalogServer[] = [
    server("auto/server", true),
    { ...server("manual/server", false), authSetup: "manual" },
    server("unknown/server", false),
  ];

  it("returns all servers when no setup filter is active", () => {
    const result = filterAndSortServers(servers, filterState({}));
    expect(result.map((s) => s.registrySpecifier)).toEqual([
      "auto/server",
      "manual/server",
      "unknown/server",
    ]);
  });

  it("keeps only manual servers when filtering by manual", () => {
    const result = filterAndSortServers(
      servers,
      filterState({ setupTypes: ["manual"] }),
    );
    expect(result.map((s) => s.registrySpecifier)).toEqual(["manual/server"]);
  });

  it("keeps only automatic servers when filtering by auto", () => {
    const result = filterAndSortServers(
      servers,
      filterState({ setupTypes: ["auto"] }),
    );
    expect(result.map((s) => s.registrySpecifier)).toEqual(["auto/server"]);
  });

  it("can show only entries with unknown setup", () => {
    expect(
      filterAndSortServers(
        servers,
        filterState({ setupTypes: ["unknown"] }),
      ).map((s) => s.registrySpecifier),
    ).toEqual(["unknown/server"]);
  });

  it("keeps both when both setup types are selected", () => {
    const result = filterAndSortServers(
      servers,
      filterState({ setupTypes: ["auto", "manual"] }),
    );
    expect(result).toHaveLength(2);
  });
});

describe("native catalog metadata", () => {
  it("keeps sparse records unknown without fabricated tool or popularity evidence", () => {
    const sparse = { ...server("example/sparse", false), meta: undefined };
    expect(parseServerMetadata(sparse)).toEqual({
      authType: "unknown",
      authTypeDisplay: "Unknown",
      setupType: "unknown",
      status: undefined,
      publishedAt: undefined,
      updatedAt: undefined,
    });
    expect(
      filterAndSortServers([sparse], filterState({ updatedRange: "week" })),
    ).toEqual([]);
  });

  it("reads projected auth capabilities and standard lifecycle, not vendor verification", () => {
    const native = {
      ...server("example/native", false),
      supportsCimd: true,
      authSetup: "cimd" as const,
      meta: {
        "io.modelcontextprotocol.registry/official": {
          status: "active",
          updatedAt: "2026-10-01T00:00:00Z",
        },
      },
    };
    expect(parseServerMetadata(native)).toMatchObject({
      authType: "oauth",
      setupType: "auto",
      status: "active",
      updatedAt: new Date("2026-10-01T00:00:00Z"),
    });
    expect(parseServerMetadata(native)).not.toHaveProperty("isOfficial");
    expect(parseServerMetadata(native).publishedAt).toBeUndefined();
  });

  it("accepts explicit native no-auth but not unavailable discovery", () => {
    const native = server("example/native", false);
    expect(extractAuthType({ ...native, authSetup: "none" })).toBe("none");
    expect(
      extractAuthType({
        ...native,
        supportsCimd: false,
        authSetup: "unknown",
      }),
    ).toBe("unknown");
  });

  it("prefers the registry publication time, then the backend-owned one", () => {
    const native = server("example/native", false);
    const owned = {
      "com.speakeasy.ai/registry": { publishedAt: "2026-09-01T00:00:00Z" },
    };
    expect(parseServerMetadata({ ...native, meta: owned }).publishedAt).toEqual(
      new Date("2026-09-01T00:00:00Z"),
    );
    expect(
      parseServerMetadata({
        ...native,
        meta: {
          ...owned,
          "io.modelcontextprotocol.registry/official": {
            publishedAt: "2026-10-01T00:00:00Z",
          },
        },
      }).publishedAt,
    ).toEqual(new Date("2026-10-01T00:00:00Z"));
    expect(
      parseServerMetadata({
        ...native,
        meta: {
          ...owned,
          "io.modelcontextprotocol.registry/official": {
            publishedAt: "not a date",
          },
        },
      }).publishedAt,
    ).toEqual(new Date("2026-09-01T00:00:00Z"));
  });
});

it.each([false, true])(
  "ignores upstream isLatest=%s in catalog facts",
  (isLatest) => {
    const native = server("example/native", false);
    const lifecycle = { status: "active", updatedAt: "2026-10-01T00:00:00Z" };
    const baseline = {
      ...native,
      meta: { "io.modelcontextprotocol.registry/official": lifecycle },
    };
    const upstream = {
      ...native,
      meta: {
        "io.modelcontextprotocol.registry/official": { ...lifecycle, isLatest },
      },
    };
    expect(parseServerMetadata(upstream)).toEqual(
      parseServerMetadata(baseline),
    );
  },
);

describe("filterAndSortServers team usage sort", () => {
  const servers: CatalogServer[] = [
    server("a/alpha", true),
    server("b/bravo", true),
    server("c/charlie", true),
    server("d/delta", true),
  ];
  const sort = { sort: "team-usage", filters: NO_FILTERS } as const;

  it("puts the most called servers first, then A to Z", () => {
    const usage = new Map([
      ["c/charlie", { userCount: 2, callCount: 40 }],
      ["b/bravo", { userCount: 5, callCount: 40 }],
      ["d/delta", { userCount: 1, callCount: 3 }],
    ]);
    expect(
      filterAndSortServers(servers, sort, undefined, usage).map(
        (s) => s.registrySpecifier,
      ),
    ).toEqual(["b/bravo", "c/charlie", "d/delta", "a/alpha"]);
  });

  it("keeps A to Z order while usage is still loading", () => {
    expect(
      filterAndSortServers([...servers].reverse(), sort).map(
        (s) => s.registrySpecifier,
      ),
    ).toEqual(["a/alpha", "b/bravo", "c/charlie", "d/delta"]);
  });
});
