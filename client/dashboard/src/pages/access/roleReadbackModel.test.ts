import { describe, expect, it } from "vitest";
import type { ScopeDefinition } from "@gram/client/models/components/scopedefinition.js";

import type { CredentialRef } from "./credentialAccessModel";
import {
  limitMcpUse,
  mcpRowViews,
  platformAreas,
  roleDenies,
  setMcpAllow,
  setMcpBlock,
  setMcpToolBlocked,
  setMcpToolLimit,
  setPlatformAllow,
  setPlatformLevel,
  viewOnlyRows,
} from "./roleMatrixModel";
import type { Grants } from "./roleMatrixParts";
import { buildRoleReadback, mcpAccessSummary } from "./roleReadbackModel";

function def(
  partial: Partial<ScopeDefinition> &
    Pick<ScopeDefinition, "slug" | "resourceType" | "category" | "label">,
): ScopeDefinition {
  return {
    agentEligible: true,
    description: "",
    sensitive: false,
    subScopes: [],
    temporaryGrantable: false,
    visibility: "user_visible",
    ...partial,
  };
}

const SCOPES: ScopeDefinition[] = [
  def({
    slug: "org:read",
    resourceType: "org",
    category: "org",
    label: "Read organization",
    description: "View organization settings and members.",
  }),
  def({
    slug: "org:admin",
    resourceType: "org",
    category: "org",
    label: "Manage organization",
    description: "Change organization settings, members, roles and access.",
    sensitive: true,
    subScopes: ["org:read"],
  }),
  def({
    slug: "skill:read",
    resourceType: "skill",
    category: "skill",
    label: "Read skills",
    description: "See skills.",
  }),
  def({
    slug: "skill:write",
    resourceType: "skill",
    category: "skill",
    label: "Manage skills",
    description: "Create and change skills.",
    subScopes: ["skill:read"],
  }),
  def({
    slug: "mcp:create",
    resourceType: "mcp",
    category: "mcp",
    label: "Create MCP servers",
    description: "Create new MCP servers in a project.",
  }),
  def({
    slug: "log:read",
    resourceType: "project",
    category: "log",
    label: "View tool logs",
    description: "Read tool-call logs.",
    sensitive: true,
  }),
  def({
    slug: "mcp:connect",
    resourceType: "mcp",
    category: "mcp",
    label: "Connect",
    exclusionScope: "mcp:blocked_connect",
  }),
  def({
    slug: "mcp:read",
    resourceType: "mcp",
    category: "mcp",
    label: "View",
    exclusionScope: "mcp:blocked_read",
  }),
  def({
    slug: "mcp:write",
    resourceType: "mcp",
    category: "mcp",
    label: "Manage",
    exclusionScope: "mcp:blocked_write",
    subScopes: ["mcp:read"],
  }),
];

const PROJECTS = [{ id: "proj-default", name: "Default" }];
const GROUPS = [
  {
    projectId: "proj-default",
    projectName: "Default",
    servers: [
      {
        id: "srv-gh",
        name: "GitHub",
        slug: "github",
        tools: [],
        dynamicTools: false,
        remoteBacked: false,
      },
      {
        id: "srv-sf",
        name: "Snowflake",
        slug: "snowflake",
        tools: [],
        dynamicTools: false,
        remoteBacked: false,
      },
    ],
  },
];
const CLIENTS: CredentialRef[] = [
  {
    id: "cred-sf",
    name: "sf-analytics",
    clientType: "service_account",
    enabled: true,
    servers: [{ id: "srv-sf", projectId: "proj-default", name: "Snowflake" }],
  },
];

describe("buildRoleReadback", () => {
  const areas = platformAreas(SCOPES);
  const rows = mcpRowViews(GROUPS, PROJECTS);
  const viewOnly = viewOnlyRows(rows);

  it("lists MCP, platform and exclusion changes, and warns where sign-in will fail", () => {
    const ghRow = {
      kind: "server" as const,
      projectId: "proj-default",
      serverId: "srv-gh",
    };
    const sfRow = {
      kind: "server" as const,
      projectId: "proj-default",
      serverId: "srv-sf",
    };

    let baseline: Grants = {};
    baseline = setMcpAllow(baseline, ghRow, "use", true);
    baseline = setPlatformLevel(
      baseline,
      areas.find((a) => a.category === "org")!,
      "view",
    );

    let next: Grants = baseline;
    const serverRows = rows.flatMap((v) =>
      v.row.kind === "server" ? [v.row] : [],
    );
    next = limitMcpUse(
      next,
      ghRow,
      {
        kind: "annotations",
        dispositions: ["read_only"],
      },
      serverRows,
    );
    next = setMcpAllow(next, sfRow, "use", true);
    next = setPlatformLevel(
      next,
      areas.find((a) => a.category === "skill")!,
      "manage",
    );
    next = setPlatformAllow(next, "mcp:create", true);
    next = setMcpToolBlocked(next, ghRow, "merge_pull_request", true);

    const denies = roleDenies(
      next,
      rows.map((v) => v.row),
      areas,
      viewOnly,
    );
    const baselineDenies = roleDenies(
      baseline,
      rows.map((v) => v.row),
      areas,
      viewOnly,
    );

    const readback = buildRoleReadback({
      grants: next,
      baselineGrants: baseline,
      credentialRules: [],
      areas,
      rowViews: rows,
      projects: PROJECTS,
      clients: CLIENTS,
      denies,
      baselineDenies,
    });

    expect(readback.warnings).toEqual([
      "Snowflake: the role can connect, but no credential is allowed, so sign-in will fail.",
    ]);
    const lines = readback.changes.map((c) => `${c.kind} ${c.text}`);
    expect(lines).toEqual(
      expect.arrayContaining([
        "add Connect to Snowflake: every tool",
        "add Manage Skills in every project",
        "add Add MCP servers in every project",
        "add Exclude Tool merge_pull_request on GitHub",
      ]),
    );
    // Organization is the same on both sides, so it is not a change.
    expect(lines.join()).not.toContain("Organization");
  });

  it("applies Connect-only exclusions before warning about sign-in or counting reachable servers", () => {
    const projRow = { kind: "project" as const, projectId: "proj-default" };
    let grants: Grants = setMcpAllow({}, projRow, "use", true);
    grants = setMcpBlock(grants, projRow, "use", true);

    const readback = buildRoleReadback({
      grants,
      baselineGrants: {},
      credentialRules: [],
      areas,
      rowViews: rows,
      projects: PROJECTS,
      clients: CLIENTS,
      denies: roleDenies(
        grants,
        rows.map((v) => v.row),
        areas,
      ),
    });
    expect(readback.warnings).toEqual([]);
    expect(
      mcpAccessSummary(grants, rows, { rules: [], clients: CLIENTS })
        .reachableCount,
    ).toBe(0);
  });

  it("surfaces a project All-tools Connect grant added on top of an org Read-only grant", () => {
    const projRow = { kind: "project" as const, projectId: "proj-default" };
    const baselineGrants = setMcpToolLimit(
      {},
      { kind: "all" },
      { kind: "annotations", dispositions: ["read_only"] },
    );
    const grants = setMcpAllow(baselineGrants, projRow, "use", true);

    const readback = buildRoleReadback({
      grants,
      baselineGrants,
      credentialRules: [],
      areas,
      rowViews: rows,
      projects: PROJECTS,
      clients: [],
      denies: [],
      baselineDenies: [],
    });
    expect(readback.changes).toContainEqual(
      expect.objectContaining({
        kind: "add",
        text: expect.stringMatching(/every server in Default: every tool/i),
      }),
    );
  });

  it("detects swapping equal-sized project sets on a platform grant and names added and removed targets", () => {
    const areas = platformAreas(SCOPES);
    const rows = mcpRowViews(GROUPS, PROJECTS);
    const threeProjects = [
      { id: "p-a", name: "Project A" },
      { id: "p-b", name: "Project B" },
      { id: "p-c", name: "Project C" },
    ];
    const baselineGrants: Grants = {
      "skill:read": {
        scope: "skill:read",
        rules: [
          {
            id: "r1",
            effect: "allow",
            selectors: [
              { resourceKind: "skill", resourceId: "p-a" },
              { resourceKind: "skill", resourceId: "p-b" },
            ],
          },
        ],
      },
    };
    const grants: Grants = {
      "skill:read": {
        scope: "skill:read",
        rules: [
          {
            id: "r2",
            effect: "allow",
            selectors: [
              { resourceKind: "skill", resourceId: "p-a" },
              { resourceKind: "skill", resourceId: "p-c" },
            ],
          },
        ],
      },
    };

    const readback = buildRoleReadback({
      grants,
      baselineGrants,
      credentialRules: [],
      areas,
      rowViews: rows,
      projects: threeProjects,
      clients: [],
      denies: [],
      baselineDenies: [],
    });
    const text = readback.changes.map((c) => c.text).join(" ");
    expect(text).toMatch(/Project B.*Project C|Project C.*Project B/);
  });

  it("names tools added and removed when replacing a named tool selection", () => {
    const areas = platformAreas(SCOPES);
    const rows = mcpRowViews(GROUPS, PROJECTS);
    const ghRow = {
      kind: "server" as const,
      serverId: "srv-gh",
      projectId: "proj-default",
    };
    const baselineGrants = setMcpToolLimit({}, ghRow, {
      kind: "tools",
      tools: ["list", "read"],
    });
    const grants = setMcpToolLimit({}, ghRow, {
      kind: "tools",
      tools: ["list", "publish"],
    });

    const readback = buildRoleReadback({
      grants,
      baselineGrants,
      credentialRules: [],
      areas,
      rowViews: rows,
      projects: PROJECTS,
      clients: [],
      denies: [],
      baselineDenies: [],
    });
    expect(readback.changes).toContainEqual(
      expect.objectContaining({
        kind: "add",
        text: expect.stringMatching(/publish/),
      }),
    );
    expect(readback.changes).toContainEqual(
      expect.objectContaining({
        kind: "remove",
        text: expect.stringMatching(/read/),
      }),
    );
  });

  it("diffs same-name server exclusions in different projects by selector identity", () => {
    const areas = platformAreas(SCOPES);
    const twoProjects = [
      { id: "p-a", name: "Project A" },
      { id: "p-b", name: "Project B" },
    ];
    const twoGroups = [
      {
        projectId: "p-a",
        projectName: "Project A",
        servers: [
          {
            id: "gh-a",
            name: "GitHub",
            slug: "gh-a",
            tools: [],
            dynamicTools: false,
            remoteBacked: false,
          },
        ],
      },
      {
        projectId: "p-b",
        projectName: "Project B",
        servers: [
          {
            id: "gh-b",
            name: "GitHub",
            slug: "gh-b",
            tools: [],
            dynamicTools: false,
            remoteBacked: false,
          },
        ],
      },
    ];
    const rows = mcpRowViews(twoGroups, twoProjects);
    let baseline: Grants = setMcpBlock(
      {},
      { kind: "server", serverId: "gh-a", projectId: "p-a" },
      "use",
      true,
    );
    baseline = setMcpBlock(
      baseline,
      { kind: "server", serverId: "gh-b", projectId: "p-b" },
      "use",
      true,
    );
    const grants = setMcpBlock(
      baseline,
      { kind: "server", serverId: "gh-a", projectId: "p-a" },
      "use",
      false,
    );
    const readback = buildRoleReadback({
      grants,
      baselineGrants: baseline,
      credentialRules: [],
      areas,
      rowViews: rows,
      projects: twoProjects,
      clients: [],
      denies: roleDenies(
        grants,
        rows.map((v) => v.row),
        areas,
      ),
      baselineDenies: roleDenies(
        baseline,
        rows.map((v) => v.row),
        areas,
      ),
    });
    expect(readback.changes).toContainEqual(
      expect.objectContaining({
        kind: "remove",
        text: expect.stringMatching(/Remove exclusion:.*Project A/),
      }),
    );
  });

  it("says so when View reaches further than Manage, and when it stops", () => {
    const inDefault: Grants[string]["rules"] = [
      {
        id: "r1",
        effect: "allow",
        selectors: [{ resourceKind: "skill", resourceId: "proj-default" }],
      },
    ];
    const manageOnly: Grants = {
      "skill:write": { scope: "skill:write", rules: inDefault },
    };
    const wider = setPlatformAllow(manageOnly, "skill:read", true);
    const read = (grants: Grants, baselineGrants: Grants) =>
      buildRoleReadback({
        grants,
        baselineGrants,
        credentialRules: [],
        areas,
        rowViews: rows,
        projects: PROJECTS,
        clients: CLIENTS,
        denies: [],
        baselineDenies: [],
      });
    const lines = (r: ReturnType<typeof read>) =>
      r.changes.map((c) => `${c.kind} ${c.text}`);

    expect(lines(read(wider, manageOnly))).toEqual([
      "add View Skills in every project",
    ]);
    expect(lines(read(manageOnly, wider))).toEqual([
      "remove View Skills in every project",
    ]);
    // Manage everywhere covers it, so View is not listed as lost.
    const managed = setPlatformAllow(wider, "skill:write", true);
    expect(lines(read(managed, wider)).join()).not.toContain("View");
  });

  it("does not report removed MCP project or server View when Manage covers it", () => {
    const projRow = { kind: "project" as const, projectId: "proj-default" };
    const ghRow = {
      kind: "server" as const,
      projectId: "proj-default",
      serverId: "srv-gh",
    };
    const baseline = setMcpAllow(
      setMcpAllow(
        setMcpAllow(
          setMcpAllow({}, projRow, "view", true),
          projRow,
          "manage",
          true,
        ),
        ghRow,
        "view",
        true,
      ),
      ghRow,
      "manage",
      true,
    );
    const next = setMcpAllow(
      setMcpAllow({}, projRow, "manage", true),
      ghRow,
      "manage",
      true,
    );
    const readback = buildRoleReadback({
      grants: next,
      baselineGrants: baseline,
      credentialRules: [],
      areas,
      rowViews: rows,
      projects: PROJECTS,
      clients: CLIENTS,
      denies: [],
      baselineDenies: [],
    });
    expect(readback.changes).toEqual([]);
  });
});
