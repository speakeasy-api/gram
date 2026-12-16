// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  catalogInstances,
  catalogServerInstallState,
  type CatalogInstallEvidence,
  type CatalogInstallReady,
} from "./catalogInstall";

const github = {
  registrySpecifier: "io.github.github/github-mcp-server",
  remotes: [{ url: "https://api.githubcopilot.com/mcp/" }],
};

const emptyEvidence: CatalogInstallEvidence = {
  remoteUrls: new Set(),
  unproxiedUrls: new Set(),
  originSpecifiers: new Set(),
};

const allReady: CatalogInstallReady = {
  remote: true,
  unproxied: true,
  servers: true,
};

function stateFor(
  evidence: Partial<CatalogInstallEvidence>,
  ready: Partial<CatalogInstallReady> = {},
) {
  return catalogServerInstallState(
    github,
    { ...emptyEvidence, ...evidence },
    { ...allReady, ...ready },
  );
}

describe("catalogServerInstallState", () => {
  it("matches a remote URL before the other lookups finish", () => {
    expect(
      stateFor(
        { remoteUrls: new Set(["https://api.githubcopilot.com/mcp"]) },
        { unproxied: false, servers: false },
      ),
    ).toBe("added");
  });

  it("stays added when any endpoint is still installed", () => {
    expect(
      catalogServerInstallState(
        {
          registrySpecifier: "com.example/multi",
          remotes: [
            { url: "https://mcp.example.com/a" },
            { url: "https://mcp.example.com/b" },
          ],
        },
        {
          ...emptyEvidence,
          remoteUrls: new Set(["https://mcp.example.com/b"]),
        },
        allReady,
      ),
    ).toBe("added");
  });

  it("matches an unproxied URL", () => {
    expect(
      stateFor(
        { unproxiedUrls: new Set(["https://api.githubcopilot.com/mcp"]) },
        { remote: false },
      ),
    ).toBe("added");
  });

  it("stays unknown until every lookup has data", () => {
    expect(stateFor({}, { remote: false })).toBe("unknown");
    expect(stateFor({}, { unproxied: false })).toBe("unknown");
    expect(stateFor({}, { servers: false })).toBe("unknown");
  });

  it("is not-added only after every lookup succeeded with no match", () => {
    expect(stateFor({})).toBe("not-added");
  });

  it("treats a server catalog origin as installed", () => {
    expect(
      stateFor(
        { originSpecifiers: new Set([github.registrySpecifier]) },
        { remote: false, unproxied: false },
      ),
    ).toBe("added");
  });

  it("does not match a different catalog entry", () => {
    expect(
      stateFor({
        remoteUrls: new Set(["https://mcp.other.example/mcp"]),
        originSpecifiers: new Set(["com.other/server"]),
      }),
    ).toBe("not-added");
  });
});

describe("catalogInstances", () => {
  const noUrls = new Map<string, string>();

  it("matches a remote server by endpoint URL", () => {
    const remote = { id: "a", remoteMcpServerId: "r1" };
    const other = { id: "b", remoteMcpServerId: "r2" };
    const urls = new Map([
      ["r1", "https://api.githubcopilot.com/mcp"],
      ["r2", "https://example.com/mcp"],
    ]);
    expect(catalogInstances(github, [remote, other], urls, noUrls)).toEqual([
      remote,
    ]);
  });

  it("matches an unproxied server by endpoint URL", () => {
    const unproxied = { id: "a", unproxiedMcpServerId: "u1" };
    const urls = new Map([["u1", "https://api.githubcopilot.com/mcp/"]]);
    expect(catalogInstances(github, [unproxied], noUrls, urls)).toEqual([
      unproxied,
    ]);
  });

  it("matches an older install by toolset origin", () => {
    const origin = {
      id: "a",
      toolset: { registrySpecifier: github.registrySpecifier },
    };
    const unrelated = { id: "b", toolset: { registrySpecifier: "other/mcp" } };
    expect(
      catalogInstances(github, [origin, unrelated], noUrls, noUrls),
    ).toEqual([origin]);
  });

  it("does not match a server whose remote is no longer listed", () => {
    const orphan = { id: "a", remoteMcpServerId: "gone" };
    expect(catalogInstances(github, [orphan], noUrls, noUrls)).toEqual([]);
  });
});

const accountTemplate = {
  registrySpecifier: "com.netsuite/mcp",
  remotes: [
    {
      url: "https://{account-id}.suitetalk.api.netsuite.com/services/mcp/v1/suiteapp/com.netsuite.mcpstandardtools",
      transportType: "streamable-http",
    },
  ],
};
const pendingNetSuite = "https://www.netsuite.com/speakeasy-mcp-setup";
const configuredNetSuite =
  "https://td12345678-sb.suitetalk.api.netsuite.com/services/mcp/v1/suiteapp/com.netsuite.mcpstandardtools";

const oktaTemplate = {
  registrySpecifier: "com.okta/managed-mcp",
  remotes: [
    {
      url: "https://{yourOktaDomain}/mcp",
      transportType: "streamable-http",
    },
  ],
};

it("uses the Okta URL parser for catalogue badges and instances", () => {
  const instance = { id: "server", remoteMcpServerId: "remote" };
  const unrelated = "https://mcp.intercom.com/mcp";
  const configured = "https://example.okta.com/mcp";

  expect(
    catalogServerInstallState(
      oktaTemplate,
      { ...emptyEvidence, remoteUrls: new Set([unrelated]) },
      allReady,
    ),
  ).toBe("not-added");
  expect(
    catalogInstances(
      oktaTemplate,
      [instance],
      new Map([["remote", unrelated]]),
      new Map(),
    ),
  ).toEqual([]);

  expect(
    catalogServerInstallState(
      oktaTemplate,
      { ...emptyEvidence, remoteUrls: new Set([configured]) },
      allReady,
    ),
  ).toBe("added");
  expect(
    catalogInstances(
      oktaTemplate,
      [instance],
      new Map([["remote", configured]]),
      new Map(),
    ),
  ).toEqual([instance]);
});

describe("account-template catalogue installs", () => {
  it.each([pendingNetSuite, configuredNetSuite])("marks %s as added", (url) => {
    expect(
      catalogServerInstallState(
        accountTemplate,
        { ...emptyEvidence, remoteUrls: new Set([url]) },
        allReady,
      ),
    ).toBe("added");
  });

  it.each([pendingNetSuite, configuredNetSuite])(
    "includes the instance at %s",
    (url) => {
      const instance = { id: "server", remoteMcpServerId: "remote" };
      expect(
        catalogInstances(
          accountTemplate,
          [instance],
          new Map([["remote", url]]),
          new Map(),
        ),
      ).toEqual([instance]);
    },
  );

  it.each([
    `${configuredNetSuite}.evil.test`,
    "https://account-id@evil.test.suitetalk.api.netsuite.com/services/mcp/v1/suiteapp/com.netsuite.mcpstandardtools",
  ])("does not match lookalike endpoint %s", (url) => {
    expect(
      catalogServerInstallState(
        accountTemplate,
        {
          ...emptyEvidence,
          remoteUrls: new Set([url]),
        },
        allReady,
      ),
    ).toBe("not-added");
  });
});
