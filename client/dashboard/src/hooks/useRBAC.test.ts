// @vitest-environment node
import { ListScopesResult$inboundSchema } from "@gram/client/models/components/listscopesresult.js";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import { listUserGrantsResultFromJSON } from "@gram/client/models/components/listusergrantsresult.js";
import { queryKeyGrants } from "@gram/client/react-query/grants.js";
import { describe, expect, it, vi } from "vitest";
import {
  canInGrants,
  exclusionScopesForScope,
  hasScopeInGrants,
  hasScopeInProject,
  resourceKindForScope,
  selectorMatches,
  selectorMatchesStrict,
  canWriteMCPServerInGrants,
  canWriteProjectMCPServersInGrants,
} from "./useRBAC";
import servedCatalogue from "../pages/access/listScopes.fixture.json";
import * as authz from "@/lib/authz.gen";

describe("Channels effective-grants contract", () => {
  const scopes = ["channels:connect", "channels:admin", "channels:read_all"];

  it("decodes successful grant responses containing Channels scopes", () => {
    // These are real scope slugs, not unknown values to discard: rejecting a
    // 200 response makes MembershipSyncGuard unmount the entire route outlet.
    const result = listUserGrantsResultFromJSON(
      JSON.stringify({
        grants: scopes.map((scope) => ({ scope, sub_scopes: [scope] })),
      }),
    );
    expect(result.ok).toBe(true);
    expect(result.value?.grants.map((grant) => grant.scope)).toEqual(scopes);
    expect(result.value?.grants.map((grant) => grant.subScopes)).toEqual(
      scopes.map((scope) => [scope]),
    );
  });

  it("preserves forward-compatible scopes without authorizing known permissions", () => {
    const result = listUserGrantsResultFromJSON(
      JSON.stringify({
        grants: [{ scope: "unknown:permission" }],
      }),
    );
    expect(result.ok).toBe(true);
    expect(
      hasScopeInGrants(result.value!.grants, "channels:connect", "*"),
    ).toBe(false);
    expect(hasScopeInGrants(result.value!.grants, "project:write", "*")).toBe(
      false,
    );
  });
});

describe("grants query key", () => {
  it("isolates effective grants by session", () => {
    const first = queryKeyGrants({ gramSession: "session-first" });
    const second = queryKeyGrants({ gramSession: "session-second" });

    expect(first).not.toEqual(second);
    expect(first.at(-1)).toEqual({ gramSession: "session-first" });
  });
});

describe("resourceKindForScope", () => {
  it("returns 'project' for project scopes", () => {
    expect(resourceKindForScope("project:read")).toBe("project");
    expect(resourceKindForScope("project:write")).toBe("project");
  });

  it("returns 'project' for log scopes, which are granted per project", () => {
    expect(resourceKindForScope("log:read")).toBe("project");
  });

  it("returns 'project' for memory scopes, granted per project", () => {
    expect(resourceKindForScope("memory:read")).toBe("project");
    expect(resourceKindForScope("memory:write")).toBe("project");
  });

  it("returns 'mcp' for mcp scopes", () => {
    expect(resourceKindForScope("mcp:read")).toBe("mcp");
    expect(resourceKindForScope("mcp:write")).toBe("mcp");
    expect(resourceKindForScope("mcp:connect")).toBe("mcp");
  });

  it("returns 'mcp' for remote-mcp scopes", () => {
    expect(resourceKindForScope("remote-mcp:read")).toBe("mcp");
    expect(resourceKindForScope("remote-mcp:write")).toBe("mcp");
    expect(resourceKindForScope("remote-mcp:connect")).toBe("mcp");
  });

  it("returns 'org' for org scopes", () => {
    expect(resourceKindForScope("org:read")).toBe("org");
    expect(resourceKindForScope("org:admin")).toBe("org");
  });

  it("returns 'environment' for environment scopes", () => {
    expect(resourceKindForScope("environment:read")).toBe("environment");
    expect(resourceKindForScope("environment:write")).toBe("environment");
  });

  it("returns 'skill' for skill scopes", () => {
    expect(resourceKindForScope("skill:read")).toBe("skill");
    expect(resourceKindForScope("skill:write")).toBe("skill");
  });

  it("returns 'assistant' for assistant scopes", () => {
    expect(resourceKindForScope("assistant:read")).toBe("assistant");
    expect(resourceKindForScope("assistant:write")).toBe("assistant");
  });

  it("returns 'risk_policy' for risk_policy scopes", () => {
    expect(resourceKindForScope("risk_policy:evaluate")).toBe("risk_policy");
    expect(resourceKindForScope("risk_policy:bypass")).toBe("risk_policy");
  });

  // Regression: a scope family missing from this function falls through to "*",
  // and a grant written with a concrete resource_kind then never matches the
  // check — selectorMatches requires the GRANT value to be "*", not the check's.
  // The page gate therefore denies a holder whose grant rows are correct, which
  // reads as a broken feature rather than a missing branch here.
  it("returns 'workload' for workload scopes", () => {
    expect(resourceKindForScope("workload:read")).toBe("workload");
    expect(resourceKindForScope("workload:write")).toBe("workload");
  });

  it("matches a wildcard workload grant against an unscoped check", () => {
    const grant = { resourceKind: "workload", resourceId: "*" };
    const check = { resourceKind: resourceKindForScope("workload:read") };
    expect(selectorMatches(grant, check)).toBe(true);
  });

  // Regression: chat scopes must map to "chat" so a restricted chat:read grant
  // (selector {resource_kind:"chat", resource_id:"*"}) matches the hasScope
  // check. When this returned "*" the check selector ({resource_kind:"*"}) never
  // matched the grant, so admins with chat:read still saw the "own sessions
  // only" banner.
  it("returns 'chat' for chat scopes", () => {
    expect(resourceKindForScope("chat:read")).toBe("chat");
  });

  it("returns 'agent' for agent scopes", () => {
    expect(resourceKindForScope("agent:read")).toBe("agent");
  });

  it("returns '*' for unknown scope families", () => {
    expect(resourceKindForScope("root")).toBe("*");
    expect(resourceKindForScope("unknown:thing")).toBe("*");
  });
});

describe("hasScopeInProject", () => {
  it("matches MCP grants constrained by the project selector", () => {
    expect(
      hasScopeInProject(
        [
          {
            scope: "mcp:read",
            selectors: [
              { resourceKind: "mcp", resourceId: "*", projectId: "project_a" },
            ],
          },
        ],
        "mcp:read",
        "project_a",
      ),
    ).toBe(true);
    expect(
      hasScopeInProject(
        [
          {
            scope: "mcp:read",
            selectors: [
              { resourceKind: "mcp", resourceId: "*", projectId: "project_a" },
            ],
          },
        ],
        "mcp:read",
        "project_b",
      ),
    ).toBe(false);
  });
});

describe("selectorMatches", () => {
  it("wildcard grant matches anything", () => {
    const grant = { resourceId: "*" };
    expect(selectorMatches(grant, { resourceId: "proj_123" })).toBe(true);
    expect(selectorMatches(grant, { resourceId: "anything" })).toBe(true);
  });

  it("empty grant matches anything", () => {
    expect(selectorMatches({}, { resourceId: "proj_123" })).toBe(true);
    expect(selectorMatches({}, {})).toBe(true);
  });

  it("exact key match", () => {
    const grant = { resourceId: "proj_123" };
    expect(selectorMatches(grant, { resourceId: "proj_123" })).toBe(true);
    expect(selectorMatches(grant, { resourceId: "proj_456" })).toBe(false);
  });

  it("grant key absent from check is skipped", () => {
    const grant = { resourceId: "proj_123" };
    expect(selectorMatches(grant, {})).toBe(true);
    expect(selectorMatches(grant, { otherKey: "val" })).toBe(true);
  });

  it("multiple keys must all match", () => {
    const grant = { resourceId: "proj_123", tool: "tool_abc" };
    expect(
      selectorMatches(grant, { resourceId: "proj_123", tool: "tool_abc" }),
    ).toBe(true);
    expect(
      selectorMatches(grant, { resourceId: "proj_123", tool: "tool_xyz" }),
    ).toBe(false);
    // check without tool — not constraining that dimension
    expect(selectorMatches(grant, { resourceId: "proj_123" })).toBe(true);
  });

  it("resourceKind mismatch fails", () => {
    const grant = { resourceKind: "project", resourceId: "proj_123" };
    expect(
      selectorMatches(grant, {
        resourceKind: "mcp",
        resourceId: "proj_123",
      }),
    ).toBe(false);
  });

  it("skill selectors match only the selected project", () => {
    const grant = { resourceKind: "skill", resourceId: "project_a" };
    expect(
      selectorMatches(grant, {
        resourceKind: "skill",
        resourceId: "project_a",
      }),
    ).toBe(true);
    expect(
      selectorMatches(grant, {
        resourceKind: "skill",
        resourceId: "project_b",
      }),
    ).toBe(false);
  });

  it("resourceKind wildcard matches any kind", () => {
    const grant = { resourceKind: "*", resourceId: "*" };
    expect(
      selectorMatches(grant, {
        resourceKind: "project",
        resourceId: "proj_123",
      }),
    ).toBe(true);
    expect(
      selectorMatches(grant, {
        resourceKind: "mcp",
        resourceId: "tool_a",
      }),
    ).toBe(true);
  });

  it("disposition grant matches connection check without disposition", () => {
    const grant = {
      resourceKind: "mcp",
      resourceId: "*",
      disposition: "read_only",
    };
    const check = { resourceKind: "mcp", resourceId: "toolsetA" };
    expect(selectorMatches(grant, check)).toBe(true);
  });

  it("disposition grant denies wrong disposition", () => {
    const grant = {
      resourceKind: "mcp",
      resourceId: "*",
      disposition: "read_only",
    };
    expect(
      selectorMatches(grant, {
        resourceKind: "mcp",
        resourceId: "toolsetA",
        disposition: "read_only",
      }),
    ).toBe(true);
    expect(
      selectorMatches(grant, {
        resourceKind: "mcp",
        resourceId: "toolsetA",
        disposition: "destructive",
      }),
    ).toBe(false);
  });
});

describe("selectorMatchesStrict", () => {
  it("requires every exclusion dimension in the check", () => {
    const exclusion = {
      resourceKind: "mcp",
      resourceId: "server_a",
      tool: "removeUser",
    };
    expect(
      selectorMatchesStrict(exclusion, {
        resourceKind: "mcp",
        resourceId: "server_a",
      }),
    ).toBe(false);
    expect(
      selectorMatchesStrict(exclusion, {
        resourceKind: "mcp",
        resourceId: "server_a",
        tool: "removeUser",
      }),
    ).toBe(true);
  });
});

describe("exclusionScopesForScope", () => {
  it("matches project, MCP, Skills, and Assistants exclusion expansions", () => {
    expect(exclusionScopesForScope("project:read")).toEqual([
      "project:blocked_read",
    ]);
    expect(exclusionScopesForScope("project:write")).toEqual([
      "project:blocked_write",
      "project:blocked_read",
    ]);
    // A block on read also takes write away; connect's block stands alone.
    expect(exclusionScopesForScope("mcp:read")).toEqual(["mcp:blocked_read"]);
    expect(exclusionScopesForScope("mcp:write")).toEqual([
      "mcp:blocked_write",
      "mcp:blocked_read",
    ]);
    expect(exclusionScopesForScope("mcp:connect")).toEqual([
      "mcp:blocked_connect",
    ]);
    expect(exclusionScopesForScope("skill:read")).toEqual([
      "skill:blocked_read",
    ]);
    expect(exclusionScopesForScope("skill:write")).toEqual([
      "skill:blocked_write",
      "skill:blocked_read",
    ]);
    expect(exclusionScopesForScope("assistant:read")).toEqual([
      "assistant:blocked_read",
    ]);
    expect(exclusionScopesForScope("assistant:write")).toEqual([
      "assistant:blocked_write",
      "assistant:blocked_read",
    ]);
    expect(exclusionScopesForScope("workload:read")).toEqual([
      "workload:blocked_read",
    ]);
    expect(exclusionScopesForScope("workload:write")).toEqual([
      "workload:blocked_write",
      "workload:blocked_read",
    ]);
  });

  // listScopes.fixture.json is written by the server's
  // TestListScopes_DashboardFixture, so a scope the server pairs with an
  // exclusion cannot be missing here.
  it("pairs every scope with the exclusion scope the server declares", () => {
    const served = ListScopesResult$inboundSchema.parse(servedCatalogue).scopes;
    const declared = served.filter((entry) => entry.exclusionScope);
    expect(declared.length).toBeGreaterThan(0);
    for (const entry of declared) {
      expect(
        exclusionScopesForScope(entry.slug as Scope),
        entry.slug,
      ).toContain(entry.exclusionScope);
    }
  });
});

describe("hasScopeInGrants", () => {
  it("accepts write on either ID of a hosted server and refuses a block on either", () => {
    const ids = ["toolset-1", "server-1"];
    const write = (resourceId: string) => ({
      scope: "mcp:write",
      selectors: [{ resourceKind: "mcp", resourceId }],
      directSelectors: [{ resourceKind: "mcp", resourceId }],
    });
    const block = (resourceId: string) => ({
      scope: "mcp:blocked_write",
      selectors: [{ resourceKind: "mcp", resourceId }],
      directSelectors: [{ resourceKind: "mcp", resourceId }],
    });

    expect(hasScopeInGrants([write("toolset-1")], "mcp:write", ids)).toBe(true);
    expect(hasScopeInGrants([write("server-1")], "mcp:write", ids)).toBe(true);
    expect(
      hasScopeInGrants(
        [write("server-1"), block("toolset-1")],
        "mcp:write",
        ids,
      ),
    ).toBe(false);
    expect(hasScopeInGrants([write("other")], "mcp:write", ids)).toBe(false);
  });

  it("withdraws workload access for a workload block", () => {
    const workloadWriter = {
      scope: "workload:write",
      selectors: [{ resourceKind: "workload", resourceId: "*" }],
      subScopes: ["workload:read"],
    };
    const blockedRead = {
      scope: "workload:blocked_read",
      selectors: [{ resourceKind: "workload", resourceId: "*" }],
    };
    const blockedWrite = {
      scope: "workload:blocked_write",
      selectors: [{ resourceKind: "workload", resourceId: "*" }],
    };

    expect(hasScopeInGrants([workloadWriter], "workload:write")).toBe(true);
    // A read block withdraws both, as the server's write check also
    // honours it.
    expect(
      hasScopeInGrants([workloadWriter, blockedRead], "workload:read"),
    ).toBe(false);
    expect(
      hasScopeInGrants([workloadWriter, blockedRead], "workload:write"),
    ).toBe(false);
    // A write block leaves read access in place.
    expect(
      hasScopeInGrants([workloadWriter, blockedWrite], "workload:write"),
    ).toBe(false);
    expect(
      hasScopeInGrants([workloadWriter, blockedWrite], "workload:read"),
    ).toBe(true);
  });

  const skillWildcard = {
    scope: "skill:write",
    selectors: [{ resourceKind: "skill", resourceId: "*" }],
    subScopes: ["skill:read"],
  };

  it("keeps assistant read, write, and project roles distinct", () => {
    const projectAssistants = {
      resourceKind: "assistant",
      resourceId: "*",
      projectId: "project_a",
    };
    const readOnly = [
      { scope: "assistant:read", selectors: [projectAssistants] },
    ];
    const writer = [
      {
        scope: "assistant:write",
        selectors: [projectAssistants],
        subScopes: ["assistant:read"],
      },
    ];
    const projectWriter = [
      {
        scope: "project:write",
        selectors: [{ resourceKind: "project", resourceId: "project_a" }],
        subScopes: ["project:read"],
      },
    ];

    expect(
      hasScopeInGrants(readOnly, "assistant:read", "a1", "project_a"),
    ).toBe(true);
    expect(
      hasScopeInGrants(readOnly, "assistant:write", "a1", "project_a"),
    ).toBe(false);
    expect(hasScopeInGrants(writer, "assistant:write", "a1", "project_a")).toBe(
      true,
    );
    expect(hasScopeInGrants(writer, "assistant:write", "a1", "project_b")).toBe(
      false,
    );
    expect(
      hasScopeInGrants(projectWriter, "assistant:read", "a1", "project_a"),
    ).toBe(false);
  });

  it("narrows an assistant grant to one assistant", () => {
    const grants = [
      {
        scope: "assistant:write",
        selectors: [{ resourceKind: "assistant", resourceId: "a1" }],
        subScopes: ["assistant:read"],
      },
    ];

    expect(hasScopeInGrants(grants, "assistant:write", "a1", "project_a")).toBe(
      true,
    );
    expect(hasScopeInGrants(grants, "assistant:write", "a2", "project_a")).toBe(
      false,
    );
    // Creating needs a project-wide grant: the check names the project.
    expect(
      hasScopeInGrants(grants, "assistant:write", "project_a", "project_a"),
    ).toBe(false);
    // Any assistant in the project opens the assistant pages.
    expect(
      hasScopeInGrants(grants, "assistant:read", undefined, "project_a"),
    ).toBe(true);
  });

  it("applies assistant exclusions to the assistant they name", () => {
    const grants = [
      {
        scope: "assistant:write",
        selectors: [{ resourceKind: "assistant", resourceId: "*" }],
        subScopes: ["assistant:read"],
      },
      {
        scope: "assistant:blocked_read",
        selectors: [{ resourceKind: "assistant", resourceId: "a1" }],
      },
    ];

    expect(hasScopeInGrants(grants, "assistant:read", "a1", "project_a")).toBe(
      false,
    );
    expect(hasScopeInGrants(grants, "assistant:write", "a1", "project_a")).toBe(
      false,
    );
    expect(hasScopeInGrants(grants, "assistant:read", "a2", "project_a")).toBe(
      true,
    );
  });

  it("applies an unrestricted exclusion to an unscoped check", () => {
    const grants = [
      skillWildcard,
      {
        scope: "skill:blocked_read",
        selectors: [{ resourceKind: "skill", resourceId: "*" }],
      },
    ];

    expect(hasScopeInGrants(grants, "skill:read")).toBe(false);
  });

  it("allows a specific resource grant to satisfy an unscoped check", () => {
    const grants = [
      {
        scope: "skill:read",
        selectors: [{ resourceKind: "skill", resourceId: "project_a" }],
      },
    ];

    expect(hasScopeInGrants(grants, "skill:read")).toBe(true);
  });

  it("limits a project-selected skill grant to that project", () => {
    const grants = [
      {
        scope: "skill:read",
        selectors: [{ resourceKind: "skill", resourceId: "project_a" }],
      },
    ];

    expect(hasScopeInGrants(grants, "skill:read", "project_a")).toBe(true);
    expect(hasScopeInGrants(grants, "skill:read", "project_b")).toBe(false);
  });

  it("does not let a specific exclusion erase unscoped access", () => {
    const grants = [
      skillWildcard,
      {
        scope: "skill:blocked_read",
        selectors: [{ resourceKind: "skill", resourceId: "project_a" }],
      },
    ];

    expect(hasScopeInGrants(grants, "skill:read")).toBe(true);
  });

  it("subtracts a project-specific skill write exclusion", () => {
    const grants = [
      skillWildcard,
      {
        scope: "skill:blocked_write",
        selectors: [{ resourceKind: "skill", resourceId: "project_a" }],
      },
    ];

    expect(hasScopeInGrants(grants, "skill:write", "project_a")).toBe(false);
    expect(hasScopeInGrants(grants, "skill:write", "project_b")).toBe(true);
    expect(hasScopeInGrants(grants, "skill:read", "project_a")).toBe(true);
  });

  it("applies skill read exclusions to read and write", () => {
    const grants = [
      skillWildcard,
      {
        scope: "skill:blocked_read",
        selectors: [{ resourceKind: "skill", resourceId: "project_a" }],
      },
    ];

    expect(hasScopeInGrants(grants, "skill:read", "project_a")).toBe(false);
    expect(hasScopeInGrants(grants, "skill:write", "project_a")).toBe(false);
    expect(hasScopeInGrants(grants, "skill:read", "project_b")).toBe(true);
  });

  it("does not broaden a dimension-specific exclusion", () => {
    const grants = [
      {
        scope: "mcp:connect",
        selectors: [{ resourceKind: "mcp", resourceId: "server_a" }],
      },
      {
        scope: "mcp:blocked_connect",
        selectors: [
          {
            resourceKind: "mcp",
            resourceId: "server_a",
            tool: "removeUser",
          },
        ],
      },
    ];

    expect(hasScopeInGrants(grants, "mcp:connect", "server_a")).toBe(true);
  });
});

describe("hasScopeInGrants principal precedence", () => {
  const lockedServer = { resourceKind: "mcp", resourceId: "server_locked" };
  const roleConnect = {
    scope: "mcp:connect",
    selectors: [{ resourceKind: "mcp", resourceId: "*" }, lockedServer],
    directSelectors: [lockedServer],
  };
  const roleBlock = {
    scope: "mcp:blocked_connect",
    selectors: [lockedServer],
  };

  it("lets a direct grant naming the server outrank a role block", () => {
    expect(
      hasScopeInGrants(
        [roleConnect, roleBlock],
        "mcp:connect",
        "server_locked",
      ),
    ).toBe(true);
  });

  it("keeps the role block without a direct grant", () => {
    const grants = [{ ...roleConnect, directSelectors: undefined }, roleBlock];

    expect(hasScopeInGrants(grants, "mcp:connect", "server_locked")).toBe(
      false,
    );
  });

  it("does not let a direct grant for another server outrank the block", () => {
    const grants = [
      {
        ...roleConnect,
        directSelectors: [{ resourceKind: "mcp", resourceId: "server_other" }],
      },
      roleBlock,
    ];

    expect(hasScopeInGrants(grants, "mcp:connect", "server_locked")).toBe(
      false,
    );
  });

  it("keeps the caller's own block", () => {
    const grants = [
      roleConnect,
      { ...roleBlock, directSelectors: [lockedServer] },
    ];

    expect(hasScopeInGrants(grants, "mcp:connect", "server_locked")).toBe(
      false,
    );
  });

  it("lets a direct write grant outrank a connect block", () => {
    const grants = [
      {
        scope: "mcp:write",
        selectors: [lockedServer],
        directSelectors: [lockedServer],
        subScopes: ["mcp:read", "mcp:connect"],
      },
      roleBlock,
    ];

    expect(hasScopeInGrants(grants, "mcp:connect", "server_locked")).toBe(true);
  });

  it("never lets a direct grant outrank a risk policy bypass", () => {
    const policy = { resourceKind: "risk_policy", resourceId: "policy_a" };
    const grants = [
      {
        scope: "risk_policy:evaluate",
        selectors: [policy],
        directSelectors: [policy],
      },
      { scope: "risk_policy:bypass", selectors: [policy] },
    ];

    expect(hasScopeInGrants(grants, "risk_policy:evaluate", "policy_a")).toBe(
      false,
    );
  });
});

describe("plugin scope isolation", () => {
  it("uses project selectors for plugin scopes", () => {
    expect(resourceKindForScope("plugin:write")).toBe("project");
    expect(resourceKindForScope("plugin:blocked_write")).toBe("project");
  });
  it("does not grant skill or MCP editing through plugin write", () => {
    const grants = [{ scope: "plugin:write" }];
    expect(hasScopeInGrants(grants, "skill:write", "project-a")).toBe(false);
    expect(hasScopeInGrants(grants, "mcp:write", "project-a")).toBe(false);
  });
});

describe("MCP server write in one of two projects", () => {
  const grants = [
    {
      scope: "mcp:write",
      selectors: [
        { resourceKind: "mcp", resourceId: "*", projectId: "project-a" },
      ],
    },
  ];

  it("allows editing a gateway only in the project the grant names", () => {
    expect(
      canWriteMCPServerInGrants(grants, {
        serverId: "gateway-a",
        projectId: "project-a",
      }),
    ).toBe(true);
    expect(
      canWriteMCPServerInGrants(grants, {
        serverId: "gateway-b",
        projectId: "project-b",
      }),
    ).toBe(false);
  });

  it("allows adding servers only in the project the grant names", () => {
    expect(canWriteProjectMCPServersInGrants(grants, "project-a")).toBe(true);
    expect(canWriteProjectMCPServersInGrants(grants, "project-b")).toBe(false);
  });
});

describe("canInGrants", () => {
  const writeInProjectA = [
    {
      scope: "mcp:write",
      subScopes: ["mcp:read"],
      selectors: [
        { resourceKind: "mcp", resourceId: "*", projectId: "project-a" },
      ],
    },
  ];

  it("allows a server only in the project the grant names", () => {
    expect(
      canInGrants(
        writeInProjectA,
        authz.mcpServer("gateway-a", "project-a").write(),
      ),
    ).toBe(true);
    expect(
      canInGrants(
        writeInProjectA,
        authz.mcpServer("gateway-b", "project-b").write(),
      ),
    ).toBe(false);
    expect(
      canInGrants(writeInProjectA, authz.mcpServers("project-b").write()),
    ).toBe(false);
  });

  it("answers a probe on a collection with any resource a grant reaches", () => {
    const oneServer = [
      {
        scope: "mcp:read",
        selectors: [
          {
            resourceKind: "mcp",
            resourceId: "server-1",
            projectId: "project-a",
          },
        ],
      },
    ];
    expect(canInGrants(oneServer, authz.mcpServers("project-a").read())).toBe(
      false,
    );
    expect(
      canInGrants(oneServer, authz.mcpServers("project-a").read().probe()),
    ).toBe(true);
    expect(
      canInGrants(oneServer, authz.mcpServers("project-b").read().probe()),
    ).toBe(false);
  });

  it("does not let write on some servers add servers or gateways to the project", () => {
    const someServers = [
      {
        scope: "mcp:write",
        selectors: [
          {
            resourceKind: "mcp",
            resourceId: "server-1",
            projectId: "project-a",
          },
        ],
      },
    ];
    expect(
      canInGrants(someServers, authz.mcpServers("project-a").write()),
    ).toBe(false);
  });

  it("refuses a check whose id cannot name a resource", () => {
    const consoleError = vi
      .spyOn(console, "error")
      .mockImplementation(() => {});
    const everything = [{ scope: "mcp:write", subScopes: ["mcp:read"] }];
    expect(canInGrants(everything, authz.mcpServer("s", "").write())).toBe(
      false,
    );
    expect(canInGrants(everything, authz.mcpServer("*", "p").write())).toBe(
      false,
    );
    expect(
      canInGrants(everything, authz.mcpServer("$marker", "p").write()),
    ).toBe(false);
    expect(
      canInGrants(everything, authz.mcpServer("has space", "p").write()),
    ).toBe(false);
    expect(
      canInGrants(everything, authz.mcpServer("next\u0085line", "p").write()),
    ).toBe(false);
    expect(canInGrants(everything, authz.mcpServer("s", "p").write())).toBe(
      true,
    );
    expect(consoleError).toHaveBeenCalledTimes(5);
    consoleError.mockRestore();
  });
});
