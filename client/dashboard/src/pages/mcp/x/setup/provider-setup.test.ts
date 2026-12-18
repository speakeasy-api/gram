import { describe, expect, it, vi } from "vitest";
import { initialState } from "@/pages/catalog/provider-setup/state";
import {
  setupProviderFor,
  setupProviderForEntry,
  setupProviderForUrl,
  providerSetupInstallTarget,
  saveProviderProgress,
  loadProviderProgress,
  providerProgressKey,
  providerSourceFingerprint,
  guidedSetupStatus,
  catalogServerHasGuidedSetup,
} from "./provider-setup";

describe("Google Compute Engine setup routing", () => {
  it("recognizes the catalogue identity and exact fixed endpoint", () => {
    expect(setupProviderForEntry("com.googleapis.compute/mcp")).toBe(
      "compute-engine",
    );
    expect(setupProviderForUrl("https://compute.googleapis.com/mcp")).toBe(
      "compute-engine",
    );
    expect(
      setupProviderFor({
        catalogueEntry: "com.googleapis.compute/mcp",
        url: "https://replacement.example/mcp",
      }),
    ).toBe("compute-engine");
  });

  it.each([
    "http://compute.googleapis.com/mcp",
    "https://compute.googleapis.com.evil.test/mcp",
    "https://compute.googleapis.com/other",
    "https://compute.googleapis.com/mcp/",
    "https://compute.googleapis.com/mcp//",
    "https://compute.googleapis.com/mcp?project=example",
    "https://user@compute.googleapis.com/mcp",
    "https://compute.googleapis.com:444/mcp",
  ])("rejects a non-official endpoint: %s", (url) => {
    expect(setupProviderForUrl(url)).toBeNull();
  });
});

describe("Google BigQuery setup routing", () => {
  it("recognizes the catalogue identity and exact fixed endpoint", () => {
    expect(setupProviderForEntry("com.googleapis.bigquery/mcp")).toBe(
      "bigquery",
    );
    expect(setupProviderForUrl("https://bigquery.googleapis.com/mcp")).toBe(
      "bigquery",
    );
    expect(
      setupProviderFor({
        catalogueEntry: "com.googleapis.bigquery/mcp",
        url: "https://replacement.example/mcp",
      }),
    ).toBe("bigquery");
  });

  it.each([
    "http://bigquery.googleapis.com/mcp",
    "https://bigquery.googleapis.com.evil.test/mcp",
    "https://bigquery.googleapis.com/other",
    "https://bigquery.googleapis.com/mcp/",
    "https://bigquery.googleapis.com/mcp//",
    "https://bigquery.googleapis.com/mcp?project=example",
    "https://user@bigquery.googleapis.com/mcp",
    "https://bigquery.googleapis.com:444/mcp",
  ])("rejects a non-official endpoint: %s", (url) => {
    expect(setupProviderForUrl(url)).toBeNull();
  });
});

describe("BambooHR source-bound progress", () => {
  const source = { url: "https://example.bamboohr.com/api/mcp" };
  const baseline = providerSourceFingerprint("upstream", source);

  it("restores non-secret progress on credentials for the temporary source", () => {
    const temporary = {
      url: "https://www.bamboohr.com/speakeasy-mcp-setup",
    };
    const fingerprint = providerSourceFingerprint("upstream", temporary);
    const state = initialState("bamboohr");
    state.sourceFingerprint = fingerprint;
    state.values.bambooHRSubdomain = "example";
    state.values.bambooHREntityScopes = "employees time_off";
    state.values.clientId = "client-id";
    state.values.clientSecret = "never-persist-this";
    state.step = "credentials";
    saveProviderProgress("bamboohr-temporary-refresh", state);

    const restored = loadProviderProgress(
      "bamboohr",
      "bamboohr-temporary-refresh",
      undefined,
      fingerprint,
    );
    expect(restored).toMatchObject({
      sourceFingerprint: fingerprint,
      step: "credentials",
      values: {
        bambooHRSubdomain: "example",
        bambooHREntityScopes: "employees time_off",
        clientSecret: "",
      },
    });
  });

  it("restores a pending subdomain and entity-scope draft for the same source", () => {
    const state = initialState("bamboohr");
    state.configChanged = true;
    state.sourceFingerprint = baseline;
    state.values.bambooHRSubdomain = "draft";
    state.values.bambooHREntityScopes = "employees time_off";
    state.step = "app";
    saveProviderProgress("bamboohr-draft", state);

    const restored = loadProviderProgress(
      "bamboohr",
      "bamboohr-draft",
      { bambooHRSubdomain: "example" },
      baseline,
    );
    expect(restored).toMatchObject({
      configChanged: true,
      sourceFingerprint: baseline,
      step: "app",
      values: {
        bambooHRSubdomain: "draft",
        bambooHREntityScopes: "employees time_off",
      },
    });
  });

  it("uses a changed source while retaining the independent scope draft", () => {
    const state = initialState("bamboohr");
    state.configChanged = true;
    state.sourceFingerprint = baseline;
    state.values.bambooHRSubdomain = "draft";
    state.values.bambooHREntityScopes = "employees time_off";
    state.step = "credentials";
    state.done = ["begin", "enable", "organization", "app"];
    saveProviderProgress("bamboohr-changed", state);

    const replacement = providerSourceFingerprint("upstream", {
      url: "https://replacement.bamboohr.com/api/mcp",
    });
    const restored = loadProviderProgress(
      "bamboohr",
      "bamboohr-changed",
      { bambooHRSubdomain: "replacement" },
      replacement,
    );
    expect(restored).toMatchObject({
      configChanged: false,
      sourceFingerprint: replacement,
      step: "enable",
      done: [],
      values: {
        bambooHRSubdomain: "replacement",
        bambooHREntityScopes: "employees time_off",
      },
    });
  });
});

describe("Salesforce source-bound progress", () => {
  const source = {
    url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
    instanceUrl: "",
  };
  const baseline = providerSourceFingerprint("upstream", source);
  it("retains an intentional pending draft against the same source", () => {
    const state = initialState("salesforce");
    state.configChanged = true;
    state.sourceFingerprint = baseline;
    state.values.salesforceServer = "sobject-all";
    state.step = "credentials";
    saveProviderProgress("sf-draft", state);
    const restored = loadProviderProgress(
      "salesforce",
      "sf-draft",
      initialState("salesforce").values,
      baseline,
    );
    expect(restored.values.salesforceServer).toBe("sobject-all");
    expect(restored.configChanged).toBe(true);
    expect(restored.step).toBe("credentials");
  });
  it("retains the server and environment when only the saved domain is invalid", () => {
    const state = initialState("salesforce");
    state.configChanged = true;
    state.sourceFingerprint = baseline;
    Object.assign(state.values, {
      environment: "sandbox",
      salesforceServer: "data360",
      salesforceDomain: "example.my.salesforce.com",
    });
    saveProviderProgress("sf-invalid-domain", state);
    const restored = loadProviderProgress(
      "salesforce",
      "sf-invalid-domain",
      initialState("salesforce").values,
      baseline,
    );
    expect(restored.values.environment).toBe("sandbox");
    expect(restored.values.salesforceServer).toBe("data360");
    expect(restored.values.salesforceDomain).toBe("");
    expect(restored.saved).toBe(false);
  });
  it.each([false, true])(
    "uses the current source when its baseline changes (pending=%s)",
    (pending) => {
      const state = initialState("salesforce");
      state.configChanged = pending;
      state.sourceFingerprint = baseline;
      state.values.salesforceServer = "sobject-all";
      state.done = ["choices", "app"];
      state.step = "credentials";
      saveProviderProgress("sf-stale", state);
      const defaults = {
        ...state.values,
        salesforceServer: "sobject-mutations",
      };
      const restored = loadProviderProgress(
        "salesforce",
        "sf-stale",
        defaults,
        providerSourceFingerprint("replacement", source),
      );
      expect(restored.values.salesforceServer).toBe("sobject-mutations");
      expect(restored.step).toBe("choices");
      expect(restored.done).toEqual([]);
      expect(restored.configChanged).toBe(pending);
      expect(restored.saved).toBe(false);
    },
  );
  it("uses server values for a completed draft, even against the same baseline", () => {
    const state = initialState("salesforce");
    state.sourceFingerprint = baseline;
    state.values.salesforceServer = "sobject-all";
    saveProviderProgress("sf-completed", state);
    expect(
      loadProviderProgress(
        "salesforce",
        "sf-completed",
        initialState("salesforce").values,
        baseline,
      ).values.salesforceServer,
    ).toBe("sobject-reads");
  });
  it("retains pending configuration against the advanced source baseline", () => {
    const state = initialState("salesforce");
    const partial = {
      ...source,
      url: "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all",
    };
    const partialBaseline = providerSourceFingerprint("upstream", partial);
    Object.assign(state.values, {
      environment: "sandbox",
      salesforceServer: "sobject-all",
    });
    state.configChanged = true;
    state.sourceFingerprint = partialBaseline;
    saveProviderProgress("sf-partial", state);
    const restored = loadProviderProgress(
      "salesforce",
      "sf-partial",
      {
        ...initialState("salesforce").values,
        environment: "sandbox",
        salesforceServer: "sobject-all",
      },
      partialBaseline,
    );
    expect(restored.values.environment).toBe("sandbox");
    expect(restored.values.salesforceServer).toBe("sobject-all");
    expect(restored.configChanged).toBe(true);
    expect(restored.saved).toBe(false);
  });
  it.each([1, 2, 3])(
    "drops obsolete revision %s prototype branches instead of restoring them",
    (revision) => {
      sessionStorage.setItem(
        "sf-prototype",
        JSON.stringify({
          revision,
          step: "support",
          done: ["begin", "choices", "install"],
          values: {
            integration: "hosted",
            path: "support",
            appChoice: "existing",
            instanceUrl: "https://example.my.salesforce.com",
            salesforceServer: "data360",
            environment: "sandbox",
          },
        }),
      );
      const restored = loadProviderProgress("salesforce", "sf-prototype");
      expect(restored.values.integration).toBe("native");
      expect(restored.values).not.toHaveProperty("path");
      expect(restored.values.appChoice).toBe("new");
      expect(restored.values.instanceUrl).toBe("");
      expect(restored.values.salesforceServer).toBe("sobject-reads");
      expect(restored.saved || restored.authorized || restored.tested).toBe(
        false,
      );
      expect(["begin", "choices"]).toContain(restored.step);
      expect(restored.done).not.toContain("install");
    },
  );
  it("preserves compatible revision 4 choices but resets obsolete progress", () => {
    const fingerprint = "salesforce-source";
    sessionStorage.setItem(
      "sf-revision-4",
      JSON.stringify({
        revision: 4,
        step: "oauth",
        done: ["begin", "choices", "salesforce-org", "app"],
        values: {
          environment: "sandbox",
          salesforceServer: "sobject-all",
          salesforceDomain: "https://example--uat.sandbox.my.salesforce.com",
          path: "own",
          appChoice: "existing",
          configurationPending: true,
          sourceFingerprint: fingerprint,
        },
      }),
    );
    const restored = loadProviderProgress(
      "salesforce",
      "sf-revision-4",
      {
        ...initialState("salesforce").values,
        environment: "production",
        salesforceServer: "sobject-reads",
      },
      fingerprint,
    );
    expect(restored.values.environment).toBe("sandbox");
    expect(restored.values.salesforceServer).toBe("sobject-all");
    expect(restored.values.salesforceDomain).toBe(
      "https://example--uat.sandbox.my.salesforce.com",
    );
    expect(restored.values).not.toHaveProperty("path");
    expect(restored.values.appChoice).toBe("new");
    expect(restored.configChanged).toBe(true);
    expect(restored.saved || restored.authorized || restored.tested).toBe(
      false,
    );
    expect(restored.step).toBe("begin");
    expect(restored.done).toEqual([]);
  });
  it("preserves a clean revision 4 saved configuration while resetting its steps", () => {
    const fingerprint = "salesforce-source";
    sessionStorage.setItem(
      "sf-revision-4-clean",
      JSON.stringify({
        revision: 4,
        step: "test",
        done: ["begin", "choices", "credentials", "test"],
        values: {
          environment: "production",
          salesforceServer: "sobject-reads",
          salesforceDomain: "",
          configurationPending: false,
          sourceFingerprint: fingerprint,
        },
      }),
    );
    const restored = loadProviderProgress(
      "salesforce",
      "sf-revision-4-clean",
      initialState("salesforce").values,
      fingerprint,
    );
    expect(restored.configChanged).toBe(false);
    expect(restored.step).toBe("begin");
    expect(restored.done).toEqual([]);
    expect(restored.saved || restored.authorized || restored.tested).toBe(
      false,
    );
  });
  it("persists native Salesforce choices in revision 5", () => {
    const state = initialState("salesforce");
    Object.assign(state.values, {
      clientId: "private-id",
      clientSecret: "private-secret",
      integration: "hosted",
      instanceUrl: "https://example.my.salesforce.com",
      appChoice: "existing",
    });
    saveProviderProgress("sf-current", state);
    const saved = JSON.parse(sessionStorage.getItem("sf-current")!);
    expect(saved.revision).toBe(5);
    expect(saved.values).not.toHaveProperty("integration");
    expect(saved.values).not.toHaveProperty("path");
    expect(saved.values).not.toHaveProperty("instanceUrl");
    expect(saved.values).not.toHaveProperty("appChoice");
    expect(sessionStorage.getItem("sf-current")).not.toContain("private-");
  });
  it("normalizes obsolete branches in a revision 5 snapshot", () => {
    sessionStorage.setItem(
      "sf-injected",
      JSON.stringify({
        revision: 5,
        step: "support",
        done: ["install"],
        values: {
          integration: "hosted",
          path: "support",
          appChoice: "existing",
          instanceUrl: "https://example.my.salesforce.com",
          salesforceServer: "data360",
          environment: "sandbox",
        },
      }),
    );
    const state = loadProviderProgress("salesforce", "sf-injected");
    expect(state.values.integration).toBe("native");
    expect(state.values).not.toHaveProperty("path");
    expect(state.values.appChoice).toBe("new");
    expect(state.values.instanceUrl).toBe("");
    expect(state.values.salesforceServer).toBe("data360");
    expect(state.step).toBe("begin");
    expect(state.done).not.toContain("install");
  });
});

describe("Provider setup routing", () => {
  it("recognizes only the official Slack endpoint", () => {
    expect(setupProviderForUrl("https://mcp.slack.com/mcp/")).toBe("slack");
    for (const url of [
      "https://mcp.slack.com.evil.test/mcp",
      "http://mcp.slack.com/mcp",
      "https://mcp.slack.com/other",
      "https://mcp.slack.com/mcp?other=1",
      "https://user@mcp.slack.com/mcp",
      "not a URL",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
  it.each(["https://example.test/mcp"])(
    "leaves other providers on their existing path: %s",
    (url) => {
      expect(setupProviderForUrl(url)).toBeNull();
      expect(
        providerSetupInstallTarget(
          [{ remotes: [{ url }] }],
          [
            {
              status: "completed",
              key: "server",
              name: "Server",
              identityMode: "user",
              remoteUrl: url,
              mcpServerId: "id",
              mcpServerParam: "server",
            },
          ],
        ),
      ).toBeNull();
    },
  );
  it("checks the installed remote rather than another endpoint offered by the catalog entry", () => {
    const servers = [
      {
        remotes: [
          { url: "https://mcp.slack.com/mcp" },
          { url: "https://other.example/mcp" },
        ],
      },
    ];
    const status = {
      status: "completed" as const,
      key: "selected",
      name: "Selected",
      identityMode: "user" as const,
      mcpServerId: "id",
      mcpServerParam: "selected",
      remoteUrl: "https://other.example/mcp",
    };
    expect(providerSetupInstallTarget(servers, [status])).toBeNull();
    expect(
      providerSetupInstallTarget(servers, [
        { ...status, remoteUrl: "https://mcp.slack.com/mcp" },
      ]),
    ).toBe("selected");
  });
  it("opens Slack setup only for User Identity", () => {
    const servers = [{ remotes: [{ url: "https://mcp.slack.com/mcp" }] }];
    const status = {
      status: "completed" as const,
      key: "slack",
      remoteUrl: "https://mcp.slack.com/mcp",
      name: "Slack",
      mcpServerId: "id",
      mcpServerParam: "installed",
    };
    expect(
      providerSetupInstallTarget(servers, [
        { ...status, identityMode: "user" },
      ]),
    ).toBe("installed");
    for (const identityMode of ["agent", "none", undefined] as const)
      expect(
        providerSetupInstallTarget(servers, [{ ...status, identityMode }]),
      ).toBeNull();
    expect(
      providerSetupInstallTarget(servers, [
        {
          ...status,
          identityMode: "user",
          status: "failed",
          setupRequired: "Configure identity",
        },
      ]),
    ).toBe("installed");
    expect(
      providerSetupInstallTarget(servers, [
        { ...status, identityMode: "user", status: "failed" },
      ]),
    ).toBeNull();
    expect(
      providerSetupInstallTarget(servers, [
        { ...status, identityMode: "user", mcpServerId: undefined },
      ]),
    ).toBeNull();
    expect(
      providerSetupInstallTarget(
        [...servers, ...servers],
        [{ ...status, identityMode: "user" }],
      ),
    ).toBeNull();
  });
});
describe("Slack progress", () => {
  it("retains choices without credentials, authorization, test passes or completion", () => {
    const key = providerProgressKey(
        "slack",
        "user",
        "org",
        "project",
        "server",
      ),
      state = initialState("slack");
    saveProviderProgress(key, {
      ...state,
      step: "test",
      accessChosen: true,
      saved: true,
      authorized: true,
      tested: true,
      done: ["begin", "app", "credentials", "test"],
      values: {
        ...state.values,
        appChoice: "existing",
        access: "read",
        clientId: "private-id",
        clientSecret: "private-secret",
      },
    });
    expect(sessionStorage.getItem(key)).not.toContain("private-");
    expect(JSON.parse(sessionStorage.getItem(key)!)).toEqual({
      revision: 2,
      step: "test",
      done: ["begin", "app"],
      values: { appChoice: "existing", access: "read" },
    });
    const restored = loadProviderProgress("slack", key);
    expect(restored.values.appChoice).toBe("existing");
    expect(restored.values.access).toBe("read");
    expect(restored.accessChosen).toBe(true);
    expect(restored.values.clientId).toBe("");
    expect(restored.values.clientSecret).toBe("");
    expect([restored.saved, restored.authorized, restored.tested]).toEqual([
      false,
      false,
      false,
    ]);
    expect(restored.done).toEqual(["begin", "app"]);
    expect(restored.screen).toBe("setup");
    expect(
      loadProviderProgress(
        "slack",
        providerProgressKey("slack", "other-user", "org", "project", "server"),
      ).step,
    ).toBe("begin");
    expect(
      loadProviderProgress(
        "slack",
        providerProgressKey("slack", "user", "org", "project", "other-server"),
      ).step,
    ).toBe("begin");
  });
  it("ignores untrusted credential/test markers in a choice snapshot", () => {
    sessionStorage.setItem(
      "legacy",
      JSON.stringify({
        revision: 1,
        done: ["begin", "app", "credentials", "test"],
        values: { appChoice: "existing", access: "read" },
      }),
    );
    const state = loadProviderProgress("slack", "legacy");
    expect(state.screen).toBe("setup");
    expect(state.done).toEqual(["begin", "app"]);
    expect(state.values.access).toBe("read");
  });
  it("handles corrupt browser storage", () => {
    sessionStorage.setItem("broken", "invalid");
    expect(loadProviderProgress("slack", "broken").step).toBe("begin");
  });
  it("continues in memory when browser storage is unavailable", () => {
    const get = vi
      .spyOn(Storage.prototype, "getItem")
      .mockImplementation(() => {
        throw new Error("Unavailable");
      });
    const set = vi
      .spyOn(Storage.prototype, "setItem")
      .mockImplementation(() => {
        throw new Error("Unavailable");
      });
    try {
      expect(loadProviderProgress("slack", "disabled").step).toBe("begin");
      expect(() =>
        saveProviderProgress("disabled", initialState("slack")),
      ).not.toThrow();
    } finally {
      get.mockRestore();
      set.mockRestore();
    }
  });
});

describe("GitHub setup routing and browser progress", () => {
  it("recognizes only the official GitHub MCP endpoint", () => {
    expect(setupProviderForUrl("https://api.githubcopilot.com/mcp/")).toBe(
      "github",
    );
    for (const url of [
      "http://api.githubcopilot.com/mcp",
      "https://api.githubcopilot.com.evil.test/mcp",
      "https://api.githubcopilot.com/other",
      "https://api.githubcopilot.com/mcp?x=1",
      "https://user@api.githubcopilot.com/mcp",
      "https://api.githubcopilot.com:444/mcp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
  it.each(["user", "agent", "none"] as const)(
    "hands off only User Identity (%s)",
    (identityMode) => {
      expect(
        providerSetupInstallTarget(
          [{}],
          [
            {
              status: "completed",
              key: "github",
              name: "GitHub",
              remoteUrl: "https://api.githubcopilot.com/mcp",
              mcpServerId: "id",
              mcpServerParam: "installed",
              identityMode,
            },
          ],
        ),
      ).toBe(identityMode === "user" ? "installed" : null);
    },
  );
  it("restores organization and app choice without credentials or verified results", () => {
    const state = initialState("github");
    saveProviderProgress("github-test", {
      ...state,
      step: "app",
      saved: true,
      authorized: true,
      tested: true,
      values: {
        ...state.values,
        org: "example-org",
        appChoice: "existing",
        clientId: "private-id",
        clientSecret: "private-secret",
      },
    });
    const restored = loadProviderProgress("github", "github-test");
    expect(restored.step).toBe("app");
    expect(restored.values.org).toBe("example-org");
    expect(restored.values.appChoice).toBe("existing");
    expect(restored.values.clientId).toBe("");
    expect(restored.values.clientSecret).toBe("");
    expect(sessionStorage.getItem("github-test")).not.toContain("private-");
    expect([restored.saved, restored.authorized, restored.tested]).toEqual([
      false,
      false,
      false,
    ]);
  });
});

it("does not restore an unconfirmed default as an explicit permission choice", () => {
  const key = "unconfirmed-permissions";
  saveProviderProgress(key, initialState("slack"));
  expect(JSON.parse(sessionStorage.getItem(key)!).values).not.toHaveProperty(
    "access",
  );
  expect(loadProviderProgress("slack", key).accessChosen).toBe(false);
  sessionStorage.removeItem(key);
});

it.each(["all", "read"])(
  "restores legacy %s access conservatively",
  (access) => {
    const key = "legacy-access";
    sessionStorage.setItem(
      key,
      JSON.stringify({
        revision: 1,
        values: { appChoice: "existing", access },
      }),
    );
    const restored = loadProviderProgress("slack", key);
    expect(restored.values.appChoice).toBe("existing");
    expect(restored.accessChosen).toBe(access === "read");
    expect(restored.values.access).toBe(access);
    sessionStorage.removeItem(key);
  },
);

it.each([
  "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
  "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all",
  "https://api.salesforce.com/platform/mcp/v1/data/data360",
  "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/headless-360",
  "https://api.salesforce.com/platform/mcp/v1/analytics/tableau-next",
])("hands off only User Identity Salesforce installs: %s", (url) => {
  const servers = [{ remotes: [{ url }] }];
  const status = {
    status: "completed" as const,
    key: "sf",
    name: "Salesforce",
    remoteUrl: url,
    mcpServerId: "id",
    mcpServerParam: "installed",
  };
  expect(
    providerSetupInstallTarget(servers, [{ ...status, identityMode: "user" }]),
  ).toBe("installed");
  expect(
    providerSetupInstallTarget(servers, [{ ...status, identityMode: "agent" }]),
  ).toBeNull();
  expect(
    providerSetupInstallTarget(servers, [{ ...status, identityMode: "none" }]),
  ).toBeNull();
});

it.each([
  "https://app.getgram.ai/mcp/speakeasy-team-salesforce",
  "https://api.salesforce.com/platform/mcp/v1/sandbox/data/data360",
  "https://api.salesforce.com/platform/mcp/v1/platform/unknown",
])(
  "does not hand an undocumented Salesforce catalog endpoint into guided setup: %s",
  (url) => {
    expect(
      providerSetupInstallTarget(
        [{ remotes: [{ url }] }],
        [
          {
            status: "completed",
            key: "sf",
            name: "Salesforce",
            identityMode: "user",
            remoteUrl: url,
            mcpServerId: "id",
            mcpServerParam: "installed",
          },
        ],
      ),
    ).toBeNull();
  },
);

it("recognizes native Snowflake but excludes the older hosted integration", () => {
  expect(
    setupProviderForUrl(
      "https://example.snowflakecomputing.com/api/v2/databases/A/schemas/B/mcp-servers/C",
    ),
  ).toBe("snowflake");
  expect(
    setupProviderForUrl("https://app.getgram.ai/mcp/speakeasy-team-snowflake"),
  ).toBeNull();
});

describe("Snowflake source-bound progress", () => {
  it("restores pending drafts without credentials and resets after an external edit", () => {
    const state = initialState("snowflake");
    const source = {
      url: "https://example.snowflakecomputing.com/api/v2/databases/APP/schemas/PUBLIC/mcp-servers/MCP",
    };
    const baseline = providerSourceFingerprint("upstream", source);
    Object.assign(state.values, {
      host: "example.snowflakecomputing.com",
      database: "DRAFT",
      schema: "PUBLIC",
      serverName: "MCP",
      agent: "APP.PUBLIC.AGENT",
      clientId: "id",
      clientSecret: "secret",
    });
    state.configChanged = true;
    state.sourceFingerprint = baseline;
    state.step = "credentials";
    saveProviderProgress("snowflake-draft", state);
    const defaults = {
      host: "example.snowflakecomputing.com",
      database: "APP",
      schema: "PUBLIC",
      serverName: "MCP",
    };
    const restored = loadProviderProgress(
      "snowflake",
      "snowflake-draft",
      defaults,
      baseline,
    );
    expect(restored.values.database).toBe("DRAFT");
    expect(restored.values.clientId).toBe("");
    expect(restored.values.clientSecret).toBe("");
    expect(restored.saved).toBe(false);
    expect(restored.configChanged).toBe(true);
    const changed = loadProviderProgress(
      "snowflake",
      "snowflake-draft",
      { ...defaults, database: "OTHER" },
      providerSourceFingerprint("upstream", {
        url: source.url.replace("/APP/", "/OTHER/"),
      }),
    );
    expect(changed.values.database).toBe("OTHER");
    expect(changed.values.agent).toBe("");
    expect(changed.step).toBe("account");
  });
});

it("restores the Snowflake SQL workspace step after reload", () => {
  const state = initialState("snowflake");
  state.step = "workspace";
  state.values.host = "example.snowflakecomputing.com";
  saveProviderProgress("snowflake-workspace", state);
  const restored = loadProviderProgress("snowflake", "snowflake-workspace");
  expect(restored.step).toBe("workspace");
  expect(restored.values.host).toBe("example.snowflakecomputing.com");
});

it("prefills a new Snowflake server name and retains a chosen name after reload", () => {
  const key = "snowflake-server-name";
  sessionStorage.removeItem(key);
  expect(loadProviderProgress("snowflake", key).values.serverName).toBe(
    "SPEAKEASY_MCP",
  );
  const state = initialState("snowflake");
  state.values.serverName = "";
  saveProviderProgress(key, state);
  expect(loadProviderProgress("snowflake", key).values.serverName).toBe(
    "SPEAKEASY_MCP",
  );
  state.values.serverName = "CUSTOM_MCP";
  saveProviderProgress(key, state);
  expect(loadProviderProgress("snowflake", key).values.serverName).toBe(
    "CUSTOM_MCP",
  );
});

it.each([
  "https://app.getgram.ai/mcp/speakeasy-team-salesforce",
  "https://api.salesforce.com/platform/mcp/v1/sandbox/data/data360",
  "https://api.salesforce.com/platform/mcp/v1/platform/unknown",
])(
  "does not hand an undocumented Salesforce catalog endpoint into guided setup: %s",
  (url) => {
    expect(
      providerSetupInstallTarget(
        [{ remotes: [{ url }] }],
        [
          {
            status: "completed",
            key: "sf",
            name: "Salesforce",
            identityMode: "user",
            remoteUrl: url,
            mcpServerId: "id",
            mcpServerParam: "installed",
          },
        ],
      ),
    ).toBeNull();
  },
);

describe("Okta source-bound progress", () => {
  it("keeps only non-secret configuration and resets stale org/app choices", () => {
    const s = initialState("okta");
    Object.assign(s.values, {
      oktaOrg: "https://example.okta.com",
      oktaAppType: "native",
      clientId: "example-client",
      clientSecret: "example-secret",
    });
    s.sourceFingerprint = "source-one";
    s.step = "credentials";
    s.configChanged = true;
    saveProviderProgress("okta-progress", s);
    const raw = sessionStorage.getItem("okta-progress")!;
    expect(raw).not.toContain("oktaScopes");
    expect(raw).not.toContain("example-secret");
    expect(raw).not.toContain("example-client");
    const restored = loadProviderProgress(
      "okta",
      "okta-progress",
      { oktaOrg: "https://example.okta.com" },
      "source-one",
    );
    expect(restored.values.oktaAppType).toBe("native");
    expect(restored.step).toBe("credentials");
    expect(restored.saved).toBe(false);
    const changed = loadProviderProgress(
      "okta",
      "okta-progress",
      { oktaOrg: "https://other.okta.com" },
      "source-two",
    );
    expect(changed.values.oktaOrg).toBe("https://other.okta.com");
    expect(changed.values.oktaAppType).toBe("web");
    expect(changed.step).toBe("enable");
    expect(changed.tested).toBe(false);
  });
});

describe("guided setup status", () => {
  const slack = "https://mcp.slack.com/mcp";
  it.each([
    ["no server", undefined, slack, "unavailable"],
    [
      "a non-remote server",
      { remoteMcpServerId: undefined },
      slack,
      "unavailable",
    ],
    [
      "an unsupported provider",
      { remoteMcpServerId: "remote" },
      "https://other.example/mcp",
      "unavailable",
    ],
    [
      "no upstream URL yet",
      { remoteMcpServerId: "remote" },
      undefined,
      "unavailable",
    ],
    [
      "a guided server not marked done",
      { remoteMcpServerId: "remote" },
      slack,
      "pending",
    ],
    [
      "a guided server marked done",
      { remoteMcpServerId: "remote", setupGuideCompletedAt: new Date() },
      slack,
      "done",
    ],
    [
      "a catalogue install whose URL changed",
      { remoteMcpServerId: "remote" },
      { url: "https://mcp.slack.com/v2/mcp", catalogueEntry: "com.slack/mcp" },
      "pending",
    ],
  ] as const)("reports %s", (_case, server, remote, status) => {
    expect(
      guidedSetupStatus(
        server,
        typeof remote === "string" || remote === undefined
          ? { url: remote }
          : remote,
      ),
    ).toBe(status);
  });
});

describe("Lattice guided setup routing", () => {
  it("matches the catalogue entry and only the exact official endpoint", () => {
    expect(setupProviderForEntry("com.latticehq/mcp")).toBe("lattice");
    expect(setupProviderForUrl("https://api.latticehq.com/mcp")).toBe(
      "lattice",
    );
    expect(setupProviderForUrl("https://api.latticehq.com/mcp/")).toBeNull();
    expect(setupProviderForUrl("https://api.latticehq.com/other")).toBeNull();
    expect(setupProviderForUrl("https://api.latticehq.com/mcp?x=1")).toBeNull();
    expect(
      setupProviderForUrl("https://evil.example/api.latticehq.com/mcp"),
    ).toBeNull();
  });

  it("keeps progress isolated from other providers", () => {
    const lattice = providerProgressKey("lattice", "u", "o", "p", "s");
    const slack = providerProgressKey("slack", "u", "o", "p", "s");
    expect(lattice).not.toBe(slack);
  });
});

describe("guided setup by catalogue entry", () => {
  it("matches a recorded entry even when the URL no longer does", () => {
    const moved = "https://api.githubcopilot.com/v2/mcp";
    expect(setupProviderForUrl(moved)).toBeNull();
    expect(
      setupProviderFor({ url: moved, catalogueEntry: "com.github/mcp" }),
    ).toBe("github");
    expect(setupProviderForEntry("com.salesforce/hosted-mcp")).toBe(
      "salesforce",
    );
  });
  it("falls back to the URL when no entry is recorded or the entry has no guided setup", () => {
    expect(setupProviderFor({ url: "https://mcp.slack.com/mcp" })).toBe(
      "slack",
    );
    expect(
      setupProviderFor({
        url: "https://mcp.slack.com/mcp",
        catalogueEntry: "com.example/mcp",
      }),
    ).toBe("slack");
    expect(
      setupProviderFor({
        url: "https://other.example/mcp",
        catalogueEntry: "com.example/mcp",
      }),
    ).toBeNull();
    expect(setupProviderFor(undefined)).toBeNull();
  });
});

describe("HackerRank guided setup routing", () => {
  it("matches the catalogue entry and only the official endpoint", () => {
    expect(setupProviderForEntry("com.hackerrank/mcp")).toBe("hackerrank");
    expect(setupProviderForUrl("https://www.hackerrank.com/work/mcp")).toBe(
      "hackerrank",
    );
    expect(setupProviderForUrl("https://www.hackerrank.com/work/mcp/")).toBe(
      "hackerrank",
    );
    for (const url of [
      "https://www.hackerrank.com/work/other",
      "https://www.hackerrank.com/work/mcp?x=1",
      "http://www.hackerrank.com/work/mcp",
      "https://evil.example/work/mcp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
});

describe("Airtable guided setup routing", () => {
  it("matches the Add flow entry and only the official endpoint", () => {
    expect(setupProviderForEntry("com.airtable/mcp")).toBe("airtable");
    expect(setupProviderForUrl("https://mcp.airtable.com/mcp")).toBe(
      "airtable",
    );
    expect(setupProviderForUrl("https://mcp.airtable.com/mcp/")).toBe(
      "airtable",
    );
    for (const url of [
      "https://mcp.airtable.com/other",
      "https://mcp.airtable.com/mcp?x=1",
      "http://mcp.airtable.com/mcp",
      "https://evil.example/mcp.airtable.com/mcp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });

  it("keeps progress isolated from other providers", () => {
    const airtable = providerProgressKey("airtable", "u", "o", "p", "s");
    const slack = providerProgressKey("slack", "u", "o", "p", "s");
    expect(airtable).not.toBe(slack);
  });
});

describe("Pendo source-bound progress", () => {
  const us = { url: "https://app.pendo.io/mcp/v0/shttp" };
  const baseline = providerSourceFingerprint("upstream", us);

  it("retains a pending regional choice for the same source", () => {
    const state = initialState("pendo");
    state.sourceFingerprint = baseline;
    state.values.pendoRegion = "eu";
    state.configChanged = true;
    state.step = "access";
    saveProviderProgress("pendo-pending", state);

    const restored = loadProviderProgress(
      "pendo",
      "pendo-pending",
      { pendoRegion: "us" },
      baseline,
    );
    expect(restored.values.pendoRegion).toBe("eu");
    expect(restored.step).toBe("access");
    expect(restored.configChanged).toBe(true);
  });

  it("uses the current region when the source changes outside setup", () => {
    const state = initialState("pendo");
    state.sourceFingerprint = baseline;
    state.values.pendoRegion = "eu";
    state.configChanged = true;
    state.step = "access";
    saveProviderProgress("pendo-stale", state);

    const australia = { url: "https://app.au.pendo.io/mcp/v0/shttp" };
    const restored = loadProviderProgress(
      "pendo",
      "pendo-stale",
      { pendoRegion: "australia" },
      providerSourceFingerprint("upstream", australia),
    );
    expect(restored.values.pendoRegion).toBe("australia");
    expect(restored.step).toBe("region");
    expect(restored.done).toEqual([]);
  });
});

describe("Pigment source-bound progress", () => {
  const workspace = "https://pigment.app/api/mcp/public/workspace-id";
  const callback = "https://platform.example/callback";
  const source = { url: workspace };
  const baseline = providerSourceFingerprint("upstream", source);

  it("restores the workspace and callback confirmation for the same source", () => {
    const state = initialState("pigment");
    state.sourceFingerprint = baseline;
    state.values.pigmentWorkspaceUrl = workspace;
    state.values.pigmentCallbackUrl = callback;
    state.values.pigmentCallbackAllowed = "confirmed";
    state.configChanged = true;
    state.step = "client";
    saveProviderProgress("pigment-pending", state);

    const restored = loadProviderProgress(
      "pigment",
      "pigment-pending",
      { pigmentWorkspaceUrl: workspace },
      baseline,
    );

    expect(restored.values.pigmentWorkspaceUrl).toBe(workspace);
    expect(restored.values.pigmentCallbackUrl).toBe(callback);
    expect(restored.values.pigmentCallbackAllowed).toBe("confirmed");
    expect(restored.step).toBe("client");
    expect(restored.configChanged).toBe(true);
  });

  it("uses the installed workspace and clears confirmation when the source changes", () => {
    const state = initialState("pigment");
    state.sourceFingerprint = baseline;
    state.values.pigmentWorkspaceUrl = workspace;
    state.values.pigmentCallbackUrl = callback;
    state.values.pigmentCallbackAllowed = "confirmed";
    state.configChanged = true;
    state.step = "test";
    state.done = ["enable", "workspace", "client"];
    saveProviderProgress("pigment-stale", state);

    const replacement = "https://pigment.app/api/mcp/public/replacement";
    const restored = loadProviderProgress(
      "pigment",
      "pigment-stale",
      { pigmentWorkspaceUrl: replacement },
      providerSourceFingerprint("upstream", { url: replacement }),
    );

    expect(restored.values.pigmentWorkspaceUrl).toBe(replacement);
    expect(restored.values.pigmentCallbackAllowed).toBe("");
    expect(restored.step).toBe("client");
    expect(restored.done).toEqual([]);
  });

  it("resumes at the first missing Pigment prerequisite", () => {
    const missingWorkspace = initialState("pigment");
    missingWorkspace.sourceFingerprint = baseline;
    missingWorkspace.step = "test";
    saveProviderProgress("pigment-no-workspace", missingWorkspace);

    expect(
      loadProviderProgress(
        "pigment",
        "pigment-no-workspace",
        undefined,
        baseline,
      ).step,
    ).toBe("workspace");

    const missingCallback = initialState("pigment");
    missingCallback.sourceFingerprint = baseline;
    missingCallback.values.pigmentWorkspaceUrl = workspace;
    missingCallback.step = "test";
    saveProviderProgress("pigment-no-callback", missingCallback);

    expect(
      loadProviderProgress(
        "pigment",
        "pigment-no-callback",
        { pigmentWorkspaceUrl: workspace },
        baseline,
      ).step,
    ).toBe("client");
  });
});

describe("Pendo guided setup routing", () => {
  it("keeps a single Pendo region available to the catalogue guided install", () => {
    const server = {
      registrySpecifier: "io.pendo/mcp",
      remotes: [
        {
          url: "https://app.eu.pendo.io/mcp/v0/shttp",
          transportType: "streamable-http",
        },
      ],
    } as Parameters<typeof catalogServerHasGuidedSetup>[0];

    expect(catalogServerHasGuidedSetup(server)).toBe(true);
  });

  it("matches the catalogue entry and all exact regional endpoints", () => {
    expect(setupProviderForEntry("io.pendo/mcp")).toBe("pendo");
    for (const url of [
      "https://app.pendo.io/mcp/v0/shttp",
      "https://us1.app.pendo.io/mcp/v0/shttp",
      "https://app.eu.pendo.io/mcp/v0/shttp",
      "https://app.jpn.pendo.io/mcp/v0/shttp",
      "https://app.au.pendo.io/mcp/v0/shttp",
    ])
      expect(setupProviderForUrl(url)).toBe("pendo");
    for (const url of [
      "https://app.pendo.io/mcp/v0/shttp/",
      "https://app.pendo.io/mcp/v0/shttp?x=1",
      "http://app.pendo.io/mcp/v0/shttp",
      "https://evil.example/mcp/v0/shttp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
});

describe("Omni guided setup routing", () => {
  it("matches the catalogue entry and only the exact official endpoint", () => {
    expect(setupProviderForEntry("co.omni/mcp")).toBe("omni");
    expect(
      setupProviderForUrl("https://callbacks.omniapp.co/callback/mcp"),
    ).toBe("omni");
    for (const url of [
      "https://callbacks.omniapp.co/callback/mcp/other",
      "https://callbacks.omniapp.co/callback/mcp?x=1",
      "http://callbacks.omniapp.co/callback/mcp",
      "https://evil.example/callbacks.omniapp.co/callback/mcp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
});

describe("Greenhouse guided setup routing", () => {
  it("matches the catalogue entry and only the exact official endpoint", () => {
    expect(setupProviderForEntry("com.greenhouse/mcp")).toBe("greenhouse");
    expect(setupProviderForUrl("https://mcp.greenhouse.io/mcp")).toBe(
      "greenhouse",
    );
    for (const url of [
      "https://mcp.greenhouse.io/mcp/",
      "https://mcp.greenhouse.io/other",
      "https://mcp.greenhouse.io/mcp?scope=read",
      "https://evil.example/mcp.greenhouse.io/mcp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
});

describe("Clay guided setup routing", () => {
  it("matches the catalogue entry and only the exact official endpoint", () => {
    expect(setupProviderForEntry("com.clay/mcp")).toBe("clay");
    expect(setupProviderForUrl("https://api.clay.com/v3/mcp")).toBe("clay");
    for (const url of [
      "https://api.clay.com/v3/mcp/",
      "https://api.clay.com/v3/other",
      "https://api.clay.com/v3/mcp?x=1",
      "http://api.clay.com/v3/mcp",
      "https://evil.example/api.clay.com/v3/mcp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
});

describe("ThoughtSpot guided setup routing", () => {
  it("matches the catalogue entry and only the exact hosted MCP endpoint", () => {
    expect(setupProviderForEntry("com.thoughtspot/mcp")).toBe("thoughtspot");
    expect(setupProviderForUrl("https://agent.thoughtspot.app/mcp")).toBe(
      "thoughtspot",
    );
    expect(setupProviderForUrl("https://agent.thoughtspot.app/mcp/")).toBe(
      "thoughtspot",
    );
    for (const url of [
      "https://agent.thoughtspot.app/other",
      "https://agent.thoughtspot.app/mcp?instance=example",
      "http://agent.thoughtspot.app/mcp",
      "https://evil.example/agent.thoughtspot.app/mcp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
});
describe("GC AI guided setup routing", () => {
  it("matches the catalogue entry and only the exact official endpoint", () => {
    expect(setupProviderForEntry("ai.gc/mcp")).toBe("gc-ai");
    expect(setupProviderForUrl("https://app.gc.ai/api/mcp")).toBe("gc-ai");
    for (const url of [
      "https://app.gc.ai/api/mcp/",
      "https://app.gc.ai/api/other",
      "https://app.gc.ai/api/mcp?x=1",
      "http://app.gc.ai/api/mcp",
      "https://evil.example/app.gc.ai/api/mcp",
    ])
      expect(setupProviderForUrl(url)).toBeNull();
  });
});
