// @vitest-environment node
import type { ExternalMCPRemote } from "@gram/client/models/components/externalmcpremote.js";
import { describe, expect, it } from "vitest";
import {
  catalogHeadersForRemoteUrl,
  collectibleHeaders,
  dedupeRemotesByUrl,
  filterToHttpRemotes,
  getAutomaticRemotes,
  getDefaultRemoteUrls,
  isFigmaCatalogServer,
  normalizeRemoteUrl,
  getRemoteDisplayInfo,
} from "./remotes";
import type { CatalogServer } from "./hooks";

function remote(
  url: string,
  transportType: ExternalMCPRemote["transportType"] = "streamable-http",
  headerNames: string[] = [],
): ExternalMCPRemote {
  return {
    url,
    transportType,
    headers: headerNames.length
      ? headerNames.map((name) => ({
          name,
          isSecret: true,
          isRequired: true,
        }))
      : undefined,
  };
}

function server(
  remotes: ExternalMCPRemote[],
  registrySpecifier = "test/server",
): CatalogServer {
  return {
    description: "test",
    registrySpecifier,
    version: "0.1.0",
    meta: {},
    toolCount: 0,
    isReadOnly: false,
    supportsDcr: false,
    remotes,
  };
}

describe("dedupeRemotesByUrl", () => {
  it("returns input unchanged when all URLs are unique", () => {
    const a = remote("https://a.example/mcp");
    const b = remote("https://b.example/mcp");
    expect(dedupeRemotesByUrl([a, b])).toEqual([a, b]);
  });

  it("keeps the first occurrence of each duplicate URL", () => {
    const first = remote(
      "https://mcp.datadoghq.com/v1/mcp?{TOOLSETS}",
      "streamable-http",
      [],
    );
    const second = remote(
      "https://mcp.datadoghq.com/v1/mcp?{TOOLSETS}",
      "streamable-http",
      ["DD_API_KEY", "DD_APPLICATION_KEY"],
    );
    const result = dedupeRemotesByUrl([first, second]);
    expect(result).toEqual([first]);
  });

  it("preserves order of first appearances across mixed duplicates", () => {
    const a1 = remote("https://a.example/mcp", "streamable-http", []);
    const b = remote("https://b.example/mcp");
    const a2 = remote("https://a.example/mcp", "streamable-http", [
      "Authorization",
    ]);
    expect(dedupeRemotesByUrl([a1, b, a2])).toEqual([a1, b]);
  });

  it("handles an empty list", () => {
    expect(dedupeRemotesByUrl([])).toEqual([]);
  });
});

describe("isFigmaCatalogServer", () => {
  it("returns true for Figma's registry specifier", () => {
    expect(isFigmaCatalogServer(server([], "com.figma.mcp/mcp"))).toBe(true);
  });

  it("returns false for a non-Figma server", () => {
    expect(isFigmaCatalogServer(server([], "test/server"))).toBe(false);
  });
});

describe("filterToHttpRemotes", () => {
  it("drops non-streamable-http remotes", () => {
    const http = remote("https://x.example/mcp", "streamable-http");
    const sse = remote("https://x.example/sse", "sse");
    const result = filterToHttpRemotes(server([http, sse]));
    expect(result.remotes).toEqual([http]);
  });

  it("drops insecure streamable-http remotes", () => {
    const insecure = remote("http://x.example/mcp", "streamable-http");
    expect(filterToHttpRemotes(server([insecure])).remotes).toEqual([]);
  });

  it("collapses duplicate URLs after filtering", () => {
    const first = remote(
      "https://mcp.cloudflare.com/mcp",
      "streamable-http",
      [],
    );
    const second = remote("https://mcp.cloudflare.com/mcp", "streamable-http", [
      "Authorization",
    ]);
    const result = filterToHttpRemotes(server([first, second]));
    expect(result.remotes).toEqual([first]);
  });

  it("preserves a single streamable-http remote unchanged", () => {
    const only = remote("https://solo.example/mcp");
    const result = filterToHttpRemotes(server([only]));
    expect(result.remotes).toEqual([only]);
  });

  it("preserves all distinct streamable-http URLs (e.g. Postman regions)", () => {
    const remotes = [
      remote("https://mcp.postman.com/mcp", "streamable-http", [
        "Authorization",
      ]),
      remote("https://mcp.postman.com/minimal", "streamable-http", [
        "Authorization",
      ]),
      remote("https://mcp.eu.postman.com/mcp", "streamable-http", [
        "Authorization",
      ]),
      remote("https://mcp.eu.postman.com/minimal", "streamable-http", [
        "Authorization",
      ]),
    ];
    const result = filterToHttpRemotes(server(remotes));
    expect(result.remotes).toEqual(remotes);
  });

  it("returns undefined remotes when server has no remotes", () => {
    const result = filterToHttpRemotes(server([]));
    expect(result.remotes).toEqual([]);
  });
});

describe("collectibleHeaders", () => {
  it("always drops the Authorization header", () => {
    const r = remote("https://x.example/mcp", "streamable-http", [
      "Authorization",
      "X-API-Key",
    ]);
    expect(collectibleHeaders(r).map((h) => h.name)).toEqual(["X-API-Key"]);
  });

  it("matches the Authorization header case-insensitively", () => {
    const r = remote("https://x.example/mcp", "streamable-http", [
      "authorization",
    ]);
    expect(collectibleHeaders(r)).toEqual([]);
  });

  it("returns an empty list for a remote without headers", () => {
    const r = remote("https://x.example/mcp");
    expect(collectibleHeaders(r)).toEqual([]);
  });
});

describe("normalizeRemoteUrl", () => {
  it("strips trailing slashes", () => {
    expect(normalizeRemoteUrl("https://x.example/mcp/")).toBe(
      "https://x.example/mcp",
    );
    expect(normalizeRemoteUrl("https://x.example/mcp///")).toBe(
      "https://x.example/mcp",
    );
  });

  it("leaves canonical URLs unchanged", () => {
    expect(normalizeRemoteUrl("https://x.example/mcp")).toBe(
      "https://x.example/mcp",
    );
  });
});

describe("catalogHeadersForRemoteUrl", () => {
  it("finds headers for a matching URL across servers", () => {
    const servers = [
      server([remote("https://a.example/mcp")]),
      server([
        remote("https://b.example/mcp", "streamable-http", ["X-API-Key"]),
      ]),
    ];
    expect(
      catalogHeadersForRemoteUrl(servers, "https://b.example/mcp").map(
        (h) => h.name,
      ),
    ).toEqual(["X-API-Key"]);
  });

  it("matches URLs regardless of trailing slashes", () => {
    const servers = [
      server([remote("https://a.example/mcp/", "streamable-http", ["X-Key"])]),
    ];
    expect(
      catalogHeadersForRemoteUrl(servers, "https://a.example/mcp"),
    ).toHaveLength(1);
  });

  it("prefers the first same-URL variant that carries headers", () => {
    const bare = remote("https://a.example/mcp");
    const withHeaders = remote("https://a.example/mcp", "streamable-http", [
      "X-API-Key",
    ]);
    const servers = [server([bare]), server([withHeaders])];
    expect(
      catalogHeadersForRemoteUrl(servers, "https://a.example/mcp"),
    ).toHaveLength(1);
  });

  it("excludes the Authorization header regardless of DCR support", () => {
    const r = remote("https://a.example/mcp", "streamable-http", [
      "Authorization",
    ]);
    const servers = [server([r]), { ...server([r]), supportsDcr: true }];
    expect(
      catalogHeadersForRemoteUrl(servers, "https://a.example/mcp"),
    ).toEqual([]);
  });

  it("returns an empty list when nothing matches", () => {
    expect(
      catalogHeadersForRemoteUrl(
        [server([remote("https://a.example/mcp")])],
        "https://other.example/mcp",
      ),
    ).toEqual([]);
  });
});

describe("ModernLoop endpoint choices", () => {
  it("selects only Read-only for automatic installs", () => {
    const readOnly = remote("https://api.modernloop.io/mcp/readonly");
    const writeCapable = remote("https://api.modernloop.io/mcp");

    expect(getAutomaticRemotes([readOnly, writeCapable])).toEqual([readOnly]);
  });

  it.each([
    [
      "https://api.modernloop.io/mcp/readonly",
      "Read-only",
      "Read access to ModernLoop recruiting data",
    ],
    [
      "https://api.modernloop.io/mcp",
      "Write-capable",
      "Read and write access to ModernLoop recruiting data",
    ],
  ])("labels %s by access level", (url, name, description) => {
    expect(getRemoteDisplayInfo(url)).toEqual({ name, description });
  });
});

describe("Postman endpoint choices", () => {
  const minimal = remote("https://mcp.postman.com/minimal");
  const full = remote("https://mcp.postman.com/mcp");

  it("defaults to US Minimal without selecting Full", () => {
    expect(getDefaultRemoteUrls([minimal, full])).toEqual(
      new Set([minimal.url]),
    );
  });

  it("leaves unrelated multi-remote servers unselected", () => {
    expect(
      getDefaultRemoteUrls([
        remote("https://example.test/first"),
        remote("https://example.test/second"),
      ]),
    ).toEqual(new Set());
  });

  it.each([
    [
      minimal.url,
      "US · Minimal (recommended)",
      "Essential Postman tools with per-user OAuth",
    ],
    [full.url, "US · Full", "All Postman API tools with per-user OAuth"],
  ])(
    "labels %s with region, toolset, and authentication",
    (url, name, description) => {
      expect(getRemoteDisplayInfo(url)).toEqual({ name, description });
    },
  );
});

describe("Salesforce endpoint environment labels", () => {
  it.each([
    ["platform/sobject-reads", "SObject Reads · Production"],
    ["sandbox/platform/sobject-reads", "SObject Reads · Sandbox"],
    ["data/data360", "Data360 · Production"],
    ["data/sandbox/data360", "Data360 · Sandbox"],
    ["platform/headless-360", "Headless 360 · Production"],
    ["sandbox/analytics/tableau-next", "Tableau Next · Sandbox"],
  ])("identifies the environment for %s", (path, name) => {
    expect(
      getRemoteDisplayInfo(`https://api.salesforce.com/platform/mcp/v1/${path}`)
        .name,
    ).toBe(name);
  });
  it("preserves unrelated remote labels", () => {
    expect(
      getRemoteDisplayInfo("https://example.test/platform/sobject-reads").name,
    ).toBe("SObject Reads");
  });
});
